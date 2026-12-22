package domain

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/store"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

// Kg converts a weight that a person entered in the unit of a scale.
func Kg(v float64, unit string) float64 {
	kg, _ := scale.ToKg(v, unit)
	return math.Round(kg*1e9) / 1e9
}

// Bench is what the operator sees before a weight is recorded.
type Bench struct {
	Row    LineRow
	Output bool // finished product instead of an ingredient
	Scale  Scale
	Live   Live
	Block  string
	Stale  bool
	Net    float64 // kilograms after the chosen tare
	After  float64 // total of the line if the weight is recorded
}

// Shown reports whether there is a weight to show.
func (w Bench) Shown() bool {
	return w.Scale.ID != 0 && w.Live.Known() && !w.Stale && w.Live.Problem == "" && !w.Live.Reading.Over && !w.Live.Reading.Under
}

// State compares the total with the limits: "low", "good" or "high".
func (w Bench) State() string {
	switch {
	case !w.Shown() || w.Output:
		return ""
	case w.After > w.Row.HighKg+tiny:
		return "high"
	case w.After >= w.Row.LowKg-tiny:
		return "good"
	}
	return "low"
}

// Coarse warns before the weighing that the scale cannot resolve the
// tolerance.
func (w Bench) Coarse(divisions float64) bool {
	return !w.Output && w.Scale.ID != 0 && !w.Scale.fits(w.Row.Line, divisions)
}

// at places a weight on the bar, which ends a fifth above the upper limit.
func (w Bench) at(kg float64) float64 {
	if w.Row.HighKg <= 0 {
		return 0
	}
	return math.Max(0, math.Min(100, kg/(w.Row.HighKg*1.2)*100))
}

// Fill is the length of the bar in percent.
func (w Bench) Fill() float64 { return w.at(w.After) }

// BandStart is where the allowed range begins, in percent.
func (w Bench) BandStart() float64 { return w.at(w.Row.LowKg) }

// BandWidth is the width of the allowed range, at least visible.
func (w Bench) BandWidth() float64 { return math.Max(0.6, w.at(w.Row.HighKg)-w.at(w.Row.LowKg)) }

// old reports whether the last weight is too old to be recorded.
func (s Scale) old(l Live, now time.Time) bool {
	return !l.Known() || now.Sub(l.At) > time.Duration(s.MaxAgeSec)*time.Second
}

func (s Scale) fits(l Line, divisions float64) bool {
	return (l.HighKg-l.LowKg)/2 >= s.DivisionKg*divisions-tiny
}

// Weighing prepares the weighing of a line, or of finished product when line
// is 0. With scale 0 it chooses the smallest usable scale that carries the
// rest of the line, is fine enough for its tolerance and sends weights. For
// finished product it chooses the largest.
func (s *Service) Weighing(v OrderView, line, scaleID int64, tare string, containerID int64) (Bench, error) {
	w := Bench{Output: line == 0}
	for _, l := range v.Lines {
		if l.ID == line {
			w.Row = l
		}
	}
	if !w.Output && w.Row.ID == 0 {
		return w, store.ErrNotFound
	}
	set, err := s.Settings()
	if err != nil {
		return w, err
	}
	list, err := s.Scales(true)
	if err != nil {
		return w, err
	}
	now := time.Now()
	sending := false // the scale chosen so far delivers weights
	for _, x := range list {
		if x.ID == scaleID {
			w.Scale = x
			break
		}
		if scaleID != 0 || x.Block(now) != "" || !w.Output && (x.CapacityKg < w.Row.TargetKg-w.Row.SumKg || !x.fits(w.Row.Line, set.MinDivisions)) {
			continue
		}
		l := s.Live(x.ID)
		ok := l.Problem == "" && !x.old(l, now)
		smaller := x.CapacityKg < w.Scale.CapacityKg
		if w.Scale.ID == 0 || ok && !sending || ok == sending && smaller != w.Output && x.CapacityKg != w.Scale.CapacityKg {
			w.Scale, sending = x, ok
		}
	}
	if w.Scale.ID == 0 {
		return w, nil
	}
	w.Live, w.Block = s.Live(w.Scale.ID), w.Scale.Block(now)
	w.Stale = w.Scale.old(w.Live, now)
	w.Net = w.Live.Reading.Kg
	switch {
	case w.Live.Reading.Net:
	case tare == TareScale:
		w.Net -= w.Scale.TareKg
	case tare == TareContainer:
		c, err := s.Container(containerID)
		if err != nil {
			return w, err
		}
		w.Net -= c.TareKg
	}
	w.Net = roundKg(w.Net)
	w.After = roundKg(w.Row.SumKg + math.Max(0, w.Net))
	return w, nil
}

// Weight loads one record.
func (s *Service) Weight(id int64) (WeightRow, error) {
	var r WeightRow
	err := s.db.View(func(tx *store.Tx) error {
		w, err := s.weights.Get(tx, id)
		if err != nil {
			return err
		}
		r = s.weightRow(tx, w)
		return nil
	})
	return r, err
}

// ImportMaterials reads "code, name, lot needed" lines. One wrong line stops
// the whole import. A code that exists is changed.
func (s *Service) ImportMaterials(actor, text string) (added, changed int, err error) {
	text = strings.TrimPrefix(text, "\ufeff")
	first, _, _ := strings.Cut(text, "\n")
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	if strings.Count(first, ";") > strings.Count(first, ",") {
		r.Comma = ';'
	}
	var list []Material
	seen := map[string]bool{}
	for n := 1; ; n++ {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, 0, fault.Invalid("text", "The list cannot be read: %v", err)
		}
		if n == 1 && same(rec[0], "code") {
			continue
		}
		if len(rec) < 2 || len(rec) > 3 {
			return 0, 0, fault.Invalid("text", "Line %d has %d columns. Two or three are needed.", n, len(rec))
		}
		m := Material{Code: strings.TrimSpace(rec[0]), Name: strings.TrimSpace(rec[1]), Active: true}
		if m.Code == "" || m.Name == "" || len([]rune(m.Code)) > 30 || len([]rune(m.Name)) > 80 {
			return 0, 0, fault.Invalid("text", "Line %d: a code of at most 30 and a name of at most 80 characters are needed.", n)
		}
		if len(rec) == 3 {
			switch strings.ToLower(strings.TrimSpace(rec[2])) {
			case "yes", "y", "1", "true":
				m.NeedLot = true
			case "", "no", "n", "0", "false":
			default:
				return 0, 0, fault.Invalid("text", "Line %d: write yes or no for the lot, not %q.", n, rec[2])
			}
		}
		if seen[strings.ToLower(m.Code)] {
			return 0, 0, fault.Invalid("text", "Line %d repeats the code %s.", n, m.Code)
		}
		seen[strings.ToLower(m.Code)] = true
		list = append(list, m)
	}
	if len(list) == 0 {
		return 0, 0, fault.Invalid("text", "The list has no materials.")
	}
	err = s.db.Update(func(tx *store.Tx) error {
		added, changed = 0, 0
		for _, m := range list {
			old, ok := s.materials.First(tx, func(x Material) bool { return same(x.Code, m.Code) })
			var err error
			if ok {
				old.Name, old.NeedLot = m.Name, m.NeedLot
				err = s.materials.Update(tx, &old)
				changed++
			} else {
				err = s.materials.Insert(tx, &m)
				added++
			}
			if err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "imported", "material", 0, fmt.Sprintf("%d added, %d changed", added, changed))
	})
	return added, changed, err
}
