package domain

import (
	"math"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/platform/audit"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/store"
)

// WeightRow is a record with what it belongs to.
type WeightRow struct {
	Weight
	Order     Order
	Line      Line // zero for finished product
	Material  Material
	Scale     Scale
	Container Container
}

// What names the material, or the finished product.
func (w WeightRow) What() string {
	if w.LineID == 0 {
		return "Finished product"
	}
	return w.Material.Label()
}

// Show writes a weight in the unit of the line, or in kilograms.
func (w WeightRow) Show(kg float64) string {
	if w.LineID != 0 {
		return w.Line.Show(kg)
	}
	return showKg(kg)
}

func (s *Service) weightRow(tx *store.Tx, w Weight) WeightRow {
	r := WeightRow{Weight: w}
	// Nothing a record refers to is ever deleted.
	r.Order, _ = s.orders.Get(tx, w.OrderID)
	if w.LineID != 0 {
		r.Line, _ = s.lines.Get(tx, w.LineID)
		r.Material, _ = s.materials.Get(tx, r.Line.MaterialID)
	}
	if w.ScaleID != 0 {
		r.Scale, _ = s.scales.Get(tx, w.ScaleID)
	}
	if w.ContainerID != 0 {
		r.Container, _ = s.containers.Get(tx, w.ContainerID)
	}
	return r
}

// LineRow is an ingredient of an order with its progress.
type LineRow struct {
	Line
	Material Material
	SumKg    float64
	Records  int
	Done     bool
}

// Rest is what is missing to the target.
func (l LineRow) Rest() string { return l.Show(math.Max(0, l.TargetKg-l.SumKg)) }

// Sum is the total in the unit of the line.
func (l LineRow) Sum() string { return l.Show(l.SumKg) }

// Target is the wanted quantity in the unit of the line.
func (l LineRow) Target() string { return l.Show(l.TargetKg) }

// Limits is the allowed range in the unit of the line.
func (l LineRow) Limits() string { return l.Show(l.LowKg) + " to " + l.Show(l.HighKg) }

// Deviation is (total - target) / target * 100.
func (l LineRow) Deviation() float64 {
	if l.TargetKg == 0 {
		return 0
	}
	return (l.SumKg - l.TargetKg) / l.TargetKg * 100
}

// Outside reports whether the total was accepted outside the limits.
func (l LineRow) Outside() bool { return l.AcceptedBy != "" }

// OrderView is everything on an order page.
type OrderView struct {
	Order   Order
	Lines   []LineRow
	Weights []WeightRow // valid and void, oldest first
	InKg    float64
	OutKg   float64
	Outputs int
	History []audit.Entry
}

// Yield is finished product / ingredients * 100.
func (v OrderView) Yield() float64 {
	if v.InKg == 0 {
		return 0
	}
	return v.OutKg / v.InKg * 100
}

// Complete counts finished lines.
func (v OrderView) Complete() int {
	n := 0
	for _, l := range v.Lines {
		if l.Done {
			n++
		}
	}
	return n
}

func (s *Service) order(tx *store.Tx, o Order) OrderView {
	v := OrderView{Order: o}
	index := map[int64]int{}
	for i, l := range s.lines.List(tx, func(l Line) bool { return l.OrderID == o.ID }) {
		m, _ := s.materials.Get(tx, l.MaterialID)
		v.Lines = append(v.Lines, LineRow{Line: l, Material: m})
		index[l.ID] = i
	}
	for _, w := range s.weights.List(tx, func(w Weight) bool { return w.OrderID == o.ID }) {
		v.Weights = append(v.Weights, s.weightRow(tx, w))
		if !w.Valid() {
			continue
		}
		if w.LineID == 0 {
			v.OutKg += w.NetKg
			v.Outputs++
			continue
		}
		v.InKg += w.NetKg
		l := &v.Lines[index[w.LineID]]
		l.SumKg = roundKg(l.SumKg + w.NetKg)
		l.Records++
	}
	for i := range v.Lines {
		v.Lines[i].Done = v.Lines[i].done(v.Lines[i].SumKg)
	}
	v.InKg, v.OutKg = roundKg(v.InKg), roundKg(v.OutKg)
	return v
}

// Order loads one order.
func (s *Service) Order(id int64) (OrderView, error) {
	var v OrderView
	err := s.db.View(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		v = s.order(tx, o)
		v.History = s.log.For(tx, "order", id)
		return nil
	})
	return v, err
}

// OrderByNumber finds an order for the API.
func (s *Service) OrderByNumber(number string) (OrderView, error) {
	var v OrderView
	err := s.db.View(func(tx *store.Tx) error {
		o, ok := s.orders.First(tx, func(x Order) bool { return same(x.Number, number) })
		if !ok {
			return store.ErrNotFound
		}
		v = s.order(tx, o)
		return nil
	})
	return v, err
}

// Orders lists orders, newest first. status "running" means every state in
// which weights can be recorded.
func (s *Service) Orders(search, status string) ([]OrderView, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	var out []OrderView
	err := s.db.View(func(tx *store.Tx) error {
		for _, o := range s.orders.List(tx, func(o Order) bool {
			return (status == "" || o.Status == status || status == "running" && o.Running()) && strings.Contains(strings.ToLower(o.Label()), search)
		}) {
			out = append(out, OrderView{Order: o})
		}
		return nil
	})
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

// Fill loads the progress of the orders of one page.
func (s *Service) Fill(list []OrderView) error {
	return s.db.View(func(tx *store.Tx) error {
		for i := range list {
			list[i] = s.order(tx, list[i].Order)
		}
		return nil
	})
}

// WeightFilter narrows the list of records.
type WeightFilter struct {
	Search    string
	State     string // "", "valid", "void" or "typed"
	ScaleID   int64
	From      time.Time
	To        time.Time // not included
	AfterID   int64
	VoidSince time.Time // only records made void at or after this time
}

// Weights lists records, newest first.
func (s *Service) Weights(f WeightFilter) ([]WeightRow, error) {
	search := strings.ToLower(strings.TrimSpace(f.Search))
	var out []WeightRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, w := range s.weights.List(tx, func(w Weight) bool {
			return w.ID > f.AfterID && (f.VoidSince.IsZero() || !w.VoidAt.Before(f.VoidSince)) && (f.ScaleID == 0 || w.ScaleID == f.ScaleID) && (f.From.IsZero() || !w.CreatedAt.Before(f.From)) && (f.To.IsZero() || w.CreatedAt.Before(f.To)) &&
				(f.State == "" || f.State == "valid" && w.Valid() || f.State == "void" && !w.Valid() || f.State == "typed" && w.Manual)
		}) {
			r := s.weightRow(tx, w)
			if strings.Contains(strings.ToLower(strings.Join([]string{r.Order.Label(), r.What(), w.Lot, w.By}, " ")), search) {
				out = append(out, r)
			}
		}
		return nil
	})
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

// ScaleRow is a scale on the overview.
type ScaleRow struct {
	Scale Scale
	Live  Live
	Block string
	Stale bool
}

// Kind is the badge colour.
func (r ScaleRow) Kind() string {
	switch {
	case !r.Scale.Active:
		return "muted"
	case r.Block != "":
		return "bad"
	case r.Live.Problem != "" || r.Stale:
		return "warn"
	}
	return "good"
}

// State is the state in words.
func (r ScaleRow) State() string {
	switch {
	case !r.Scale.Active:
		return "Not in use"
	case r.Block != "":
		return "Blocked"
	case r.Live.Problem != "" || r.Stale:
		return "No weight"
	}
	return "Ready"
}

// Overview lists the scales with their last weights.
func (s *Service) Overview(activeOnly bool) ([]ScaleRow, error) {
	list, err := s.Scales(activeOnly)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]ScaleRow, 0, len(list))
	for _, x := range list {
		l := s.Live(x.ID)
		out = append(out, ScaleRow{x, l, x.Block(now), x.old(l, now)})
	}
	return out, nil
}

// Dashboard is the overview page.
type Dashboard struct {
	Scales   []ScaleRow
	Orders   []OrderView
	Running  int
	Today    int
	Void     int
	Typed    int
	Accepted int
	CalSoon  []Scale // calibration ends within 30 days or has ended
	Recipes  int
}

// Dashboard loads the overview page.
func (s *Service) Dashboard() (Dashboard, error) {
	var d Dashboard
	var err error
	if d.Scales, err = s.Overview(true); err != nil {
		return d, err
	}
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for _, x := range d.Scales {
		if !x.Scale.CalDue.IsZero() && x.Scale.CalDue.Before(now.AddDate(0, 0, 30)) {
			d.CalSoon = append(d.CalSoon, x.Scale)
		}
	}
	err = s.db.View(func(tx *store.Tx) error {
		running := s.orders.List(tx, func(o Order) bool { return o.Running() })
		sort.SliceStable(running, func(i, j int) bool { // by due date, without one last
			a, b := running[i].DueOn, running[j].DueOn
			if a.IsZero() != b.IsZero() {
				return b.IsZero()
			}
			return a.Before(b)
		})
		d.Running = len(running)
		for i, o := range running {
			if i == 8 {
				break
			}
			d.Orders = append(d.Orders, s.order(tx, o))
		}
		for _, w := range s.weights.List(tx, func(w Weight) bool { return !w.CreatedAt.Before(midnight) }) {
			d.Today++
			if !w.Valid() {
				d.Void++
			}
			if w.Manual {
				d.Typed++
			}
		}
		d.Accepted = s.lines.Count(tx, func(l Line) bool { return l.AcceptedBy != "" && !l.UpdatedAt.Before(midnight) })
		d.Recipes = s.recipes.Count(tx, nil)
		return nil
	})
	return d, err
}

// MaterialSum is the use of one material in a period.
type MaterialSum struct {
	Material Material
	TargetKg float64
	UsedKg   float64
	Lines    int
	Outside  int // lines accepted outside the limits
}

// OverKg is used less target.
func (m MaterialSum) OverKg() float64 { return roundKg(m.UsedKg - m.TargetKg) }

// Percent is (used - target) / target * 100.
func (m MaterialSum) Percent() float64 {
	if m.TargetKg == 0 {
		return 0
	}
	return (m.UsedKg - m.TargetKg) / m.TargetKg * 100
}

// ScaleSum is the work of one scale in a period.
type ScaleSum struct {
	Scale   Scale
	Records int
	Void    int
	Checks  int
	Failed  int
	MeanKg  float64 // mean difference of the checks
}

// Mean writes the mean difference with one more digit than the display.
func (s ScaleSum) Mean() string {
	x := s.Scale
	x.DivisionKg /= 10
	return x.Show(s.MeanKg)
}

// Report covers the orders closed and the records made in a period.
type Report struct {
	Orders    []OrderView
	Materials []MaterialSum
	Scales    []ScaleSum
	InKg      float64
	OutKg     float64
	Records   int
	Typed     int
}

// Yield is finished product / ingredients * 100 over all orders.
func (r Report) Yield() float64 {
	if r.InKg == 0 {
		return 0
	}
	return r.OutKg / r.InKg * 100
}

// Report sums a period up. Orders without finished product take no part in
// the yield.
func (s *Service) Report(from, to time.Time) (Report, error) {
	var r Report
	if !to.After(from) {
		return r, fault.Invalid("to", "The end is before the start.")
	}
	in := func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	err := s.db.View(func(tx *store.Tx) error {
		materials, scales := map[int64]*MaterialSum{}, map[int64]*ScaleSum{}
		for _, o := range s.orders.List(tx, func(o Order) bool { return o.Status == Closed && in(o.ClosedAt) }) {
			v := s.order(tx, o)
			r.Orders = append(r.Orders, v)
			if v.Outputs > 0 {
				r.InKg += v.InKg
				r.OutKg += v.OutKg
			}
			for _, l := range v.Lines {
				m := materials[l.MaterialID]
				if m == nil {
					m = &MaterialSum{Material: l.Material}
					materials[l.MaterialID] = m
				}
				m.Lines++
				m.TargetKg = roundKg(m.TargetKg + l.TargetKg)
				m.UsedKg = roundKg(m.UsedKg + l.SumKg)
				if l.Outside() {
					m.Outside++
				}
			}
		}
		of := func(id int64) *ScaleSum {
			if scales[id] == nil {
				x, _ := s.scales.Get(tx, id)
				scales[id] = &ScaleSum{Scale: x}
			}
			return scales[id]
		}
		for _, w := range s.weights.List(tx, func(w Weight) bool { return in(w.CreatedAt) }) {
			r.Records++
			if w.Manual {
				r.Typed++
			}
			if w.ScaleID != 0 {
				of(w.ScaleID).Records++
				if !w.Valid() {
					of(w.ScaleID).Void++
				}
			}
		}
		for _, c := range s.checks.List(tx, func(c Check) bool { return in(c.CreatedAt) }) {
			x := of(c.ScaleID)
			x.MeanKg = (x.MeanKg*float64(x.Checks) + c.ErrorKg()) / float64(x.Checks+1)
			x.Checks++
			if !c.Passed {
				x.Failed++
			}
		}
		for _, m := range materials {
			r.Materials = append(r.Materials, *m)
		}
		for _, x := range scales {
			r.Scales = append(r.Scales, *x)
		}
		return nil
	})
	r.InKg, r.OutKg = roundKg(r.InKg), roundKg(r.OutKg)
	sort.Slice(r.Materials, func(i, j int) bool { return r.Materials[i].Material.Code < r.Materials[j].Material.Code })
	sort.Slice(r.Scales, func(i, j int) bool { return r.Scales[i].Scale.Code < r.Scales[j].Scale.Code })
	return r, err
}
