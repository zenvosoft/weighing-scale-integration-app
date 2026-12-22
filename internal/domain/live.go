package domain

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/store"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

// Live is the last weight of a scale. It is kept in memory only.
type Live struct {
	Reading scale.Reading
	At      time.Time // when a reading last arrived
	Problem string    // why there is no reading now
	Steady  int       // readings in a row that differ by one division at most
	Emptied bool      // the scale was seen empty since the last record
}

// Known reports whether any reading ever arrived.
func (l Live) Known() bool { return !l.At.IsZero() }

type feed struct {
	live   Live
	tareKg float64 // of the stored container
	link   *scale.Link
	cancel context.CancelFunc
}

// Start connects the scales and opens the practice scale.
func (s *Service) Start(ctx context.Context) error {
	set, err := s.Settings()
	if err != nil {
		return err
	}
	_ = s.startPractice(set.PracticePort) // a taken port must not keep the real scales from working
	s.mu.Lock()
	s.root = ctx
	s.mu.Unlock()
	list, err := s.Scales(false)
	if err != nil {
		return err
	}
	for _, x := range list {
		s.connect(x)
	}
	go func() {
		<-ctx.Done()
		_ = s.startPractice(0)
	}()
	return nil
}

func (s *Service) startPractice(port int) error {
	var next *scale.Practice
	if port != 0 {
		var err error
		if next, err = scale.StartPractice(port); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.practice != nil {
		s.practice.Close()
	}
	s.practice = next
	return nil
}

// Practice returns the practice scale, or nil when it is off.
func (s *Service) Practice() *scale.Practice {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.practice
}

// connect starts or restarts the background reading of a scale.
func (s *Service) connect(x Scale) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.feeds[x.ID]
	if f == nil {
		f = &feed{live: Live{Emptied: true}}
		s.feeds[x.ID] = f
	}
	if f.cancel != nil {
		f.cancel()
		f.cancel, f.link = nil, nil
	}
	f.live.Problem, f.live.Steady, f.tareKg = "", 0, x.TareKg
	if x.Link == LinkPush || !x.Active || s.root == nil {
		return
	}
	link := &scale.Link{Address: fmt.Sprintf("%s:%d", x.Host, x.Port), Format: x.Format, Unit: x.Unit, Command: x.Command,
		Stream: x.Link == LinkStream, Timeout: time.Duration(x.TimeoutMS) * time.Millisecond}
	ctx, cancel := context.WithCancel(s.root)
	f.link, f.cancel = link, cancel
	go s.follow(ctx, x, link)
}

// follow reads one scale until ctx ends.
func (s *Service) follow(ctx context.Context, x Scale, link *scale.Link) {
	defer link.Close()
	wait := time.Duration(x.PollMS) * time.Millisecond
	for ctx.Err() == nil {
		r, err := link.Read()
		if ctx.Err() != nil {
			return
		}
		s.note(x, r, err, time.Now().UTC())
		pause := time.Duration(0) // a streaming scale sets the pace itself
		if err != nil {
			pause = 2 * time.Second
		} else if x.Link == LinkPoll {
			pause = wait
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// note stores a reading as the live weight.
func (s *Service) note(x Scale, r scale.Reading, err error, at time.Time) Live {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.feeds[x.ID]
	if f == nil {
		f = &feed{live: Live{Emptied: true}}
		s.feeds[x.ID] = f
	}
	if err != nil {
		f.live.Problem, f.live.Steady = sentence(err), 0
		return f.live
	}
	if f.live.Known() && !r.Over && !r.Under && math.Abs(r.Kg-f.live.Reading.Kg) <= x.DivisionKg+tiny {
		f.live.Steady++
	} else {
		f.live.Steady = 1
	}
	if x.Steady > 0 {
		r.Stable = r.Stable && f.live.Steady >= x.Steady
	}
	f.live.Reading, f.live.At, f.live.Problem = r, at, ""
	// "Empty" allows for a container that stays on the scale after its tare
	// was taken, and for a few divisions of drift.
	if !r.Over && !r.Under && r.Kg <= max(x.MinLoadKg, 2*x.DivisionKg)+f.tareKg+tiny {
		f.live.Emptied = true
	}
	return f.live
}

func sentence(err error) string {
	m := err.Error()
	return strings.ToUpper(m[:1]) + m[1:] + "."
}

// Live returns the last weight of a scale.
func (s *Service) Live(id int64) Live {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.feeds[id]; f != nil {
		return f.live
	}
	return Live{Emptied: true}
}

// ReadNow returns a fresh weight: a scale that is asked is asked again, any
// other gives its last weight if that is recent.
func (s *Service) ReadNow(id int64) (Scale, Live, error) {
	x, err := s.Scale(id)
	if err != nil {
		return x, Live{}, err
	}
	s.mu.Lock()
	var link *scale.Link
	if f := s.feeds[id]; f != nil {
		link = f.link
	}
	s.mu.Unlock()
	live := s.Live(id)
	if x.Link == LinkPoll && link != nil {
		r, err := link.Read()
		live = s.note(x, r, err, time.Now().UTC())
	}
	switch {
	case live.Problem != "":
		return x, live, fault.Invalid("", "Scale %s: %s", x.Code, live.Problem)
	case !live.Known():
		return x, live, fault.Invalid("", "Scale %s has not sent a weight yet.", x.Code)
	case time.Since(live.At) > time.Duration(x.MaxAgeSec)*time.Second:
		return x, live, fault.Invalid("", "The last weight of scale %s is %d seconds old. Check the connection.", x.Code, int(time.Since(live.At).Seconds()))
	}
	return x, live, nil
}

// usable tests a reading before it is stored anywhere.
func usable(x Scale, l Live) error {
	r := l.Reading
	switch {
	case r.Over:
		return fault.Invalid("", "Scale %s is overloaded. Take the load off.", x.Code)
	case r.Under:
		return fault.Invalid("", "Scale %s shows less than zero. Empty it and set it to zero.", x.Code)
	case !r.Stable:
		return fault.Invalid("", "The weight on %s is still moving. Wait until it stands still.", x.Code)
	case r.Kg > x.CapacityKg+tiny:
		return fault.Invalid("", "%s is more than the capacity of %s, %s.", x.Show(r.Kg), x.Code, x.Capacity())
	}
	return nil
}

// Push takes a weight that another program read from a scale.
func (s *Service) Push(code, raw string, r scale.Reading) (Scale, Live, error) {
	var x Scale
	err := s.db.View(func(tx *store.Tx) error {
		var ok bool
		if x, ok = s.scales.First(tx, func(v Scale) bool { return same(v.Code, code) }); !ok {
			return store.ErrNotFound
		}
		return nil
	})
	if err != nil {
		return x, Live{}, err
	}
	if x.Link != LinkPush {
		return x, Live{}, fault.Invalid("", "The application reads scale %s itself. It does not take weights through the API.", x.Code)
	}
	if !x.Active {
		return x, Live{}, fault.Invalid("", "Scale %s is not in use.", x.Code)
	}
	if raw != "" {
		var err error
		if r, err = scale.Parse(x.Format, raw, x.Unit); err != nil {
			return x, s.note(x, r, err, time.Now().UTC()), fault.Invalid("raw", "%s", sentence(err))
		}
	}
	return x, s.note(x, r, nil, time.Now().UTC()), nil
}

// setTare tells the live reading which container may stay on the scale.
func (s *Service) setTare(id int64, kg float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.feeds[id]; f != nil {
		f.tareKg = kg
		f.live.Emptied = true
	}
}

// used marks that the load on the scale is recorded.
func (s *Service) used(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.feeds[id]; f != nil {
		f.live.Emptied = false
	}
}

// TakeTare stores the weight on the scale as the empty container.
func (s *Service) TakeTare(actor string, id int64) (string, error) {
	x, live, err := s.ReadNow(id)
	if err != nil {
		return "", err
	}
	if err := usable(x, live); err != nil {
		return "", err
	}
	if live.Reading.Net {
		return "", fault.Invalid("", "The scale sends net weights. Clear the tare on the scale first.")
	}
	if live.Reading.Kg <= 0 {
		return "", fault.Invalid("", "Put the empty container on the scale.")
	}
	kg := roundKg(live.Reading.Kg)
	err = s.db.Update(func(tx *store.Tx) error {
		x, err := s.scales.Get(tx, id)
		if err != nil {
			return err
		}
		x.TareKg, x.TareAt, x.TareBy = kg, time.Now().UTC(), actor
		if err := s.scales.Update(tx, &x); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "took tare", "scale", id, x.Code+": "+x.Show(kg))
	})
	if err == nil {
		s.setTare(id, kg)
	}
	return x.Show(kg), err
}

// ClearTare forgets the stored container.
func (s *Service) ClearTare(actor string, id int64) error {
	err := s.db.Update(func(tx *store.Tx) error {
		x, err := s.scales.Get(tx, id)
		if err != nil {
			return err
		}
		if x.TareKg == 0 {
			return fault.Invalid("", "No tare is stored on this scale.")
		}
		x.TareKg, x.TareAt, x.TareBy = 0, time.Time{}, ""
		if err := s.scales.Update(tx, &x); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cleared tare", "scale", id, x.Code)
	})
	if err == nil {
		s.mu.Lock()
		if f := s.feeds[id]; f != nil {
			f.tareKg = 0
		}
		s.mu.Unlock()
	}
	return err
}

// CheckScale compares the scale with its test weight and stores the result.
// It works on a blocked scale: that is how the scale is released again.
func (s *Service) CheckScale(actor string, id int64, note string) (Check, error) {
	x, live, err := s.ReadNow(id)
	if err != nil {
		return Check{}, err
	}
	if x.TestKg <= 0 {
		return Check{}, fault.Invalid("", "No test weight is set for %s.", x.Code)
	}
	if live.Reading.Net {
		return Check{}, fault.Invalid("", "The scale sends net weights. Clear the tare on the scale first.")
	}
	if err := usable(x, live); err != nil {
		return Check{}, err
	}
	c := Check{ScaleID: id, NominalKg: x.TestKg, ReadingKg: roundKg(live.Reading.Kg), TolKg: x.TestTolKg, By: actor, Note: note}
	c.Passed = math.Abs(c.ErrorKg()) <= c.TolKg+tiny
	err = s.db.Update(func(tx *store.Tx) error {
		x, err := s.scales.Get(tx, id)
		if err != nil {
			return err
		}
		if err := s.checks.Insert(tx, &c); err != nil {
			return err
		}
		x.LastCheck, x.CheckOK = c.CreatedAt, c.Passed
		if err := s.scales.Update(tx, &x); err != nil {
			return err
		}
		result := "passed"
		if !c.Passed {
			result = "failed"
		}
		return s.log.Add(tx, actor, "check "+result, "scale", id, fmt.Sprintf("%s: test weight %s, display %s", x.Code, x.Show(c.NominalKg), x.Show(c.ReadingKg)))
	})
	return c, err
}
