package domain

import (
	"fmt"
	"strings"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/store"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

// Actor is the person or program doing something.
type Actor struct {
	Name string
	Lead bool // production lead or administrator
}

// NewOrder plans a batch. The quantities of the recipe are scaled to the
// batch: target = recipe quantity * batch / recipe batch size.
func (s *Service) NewOrder(actor string, o Order) (int64, error) {
	if o.BatchKg <= 0 {
		return 0, fault.Invalid("batch_kg", "The batch size must be more than zero.")
	}
	if strings.ContainsAny(o.Number, " /?#%") {
		return 0, fault.Invalid("number", "The number must not contain spaces or / ? # %%, because programs use it in web addresses.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		r, err := s.recipes.Get(tx, o.RecipeID)
		if err != nil || !r.Active {
			return fault.Invalid("recipe_id", "Choose a current recipe.")
		}
		if o.Number == "" {
			n := s.orders.Count(tx, nil) + 1
			for ; ; n++ {
				o.Number = fmt.Sprintf("B%05d", n)
				if _, dup := s.orders.First(tx, func(x Order) bool { return same(x.Number, o.Number) }); !dup {
					break
				}
			}
		} else if _, dup := s.orders.First(tx, func(x Order) bool { return same(x.Number, o.Number) }); dup {
			return fault.Invalid("number", "Order %s already exists.", o.Number)
		}
		o.Product, o.Name, o.Status = r.Product, r.Name, Open
		if err := s.orders.Insert(tx, &o); err != nil {
			return err
		}
		for i, l := range r.Lines {
			kg, _ := scale.ToKg(l.Qty, l.Unit)
			kg *= o.BatchKg / r.BatchKg
			line := Line{OrderID: o.ID, Pos: i + 1, MaterialID: l.MaterialID, Unit: l.Unit,
				TargetKg: roundKg(kg), LowKg: roundKg(kg * (1 - l.Minus/100)), HighKg: roundKg(kg * (1 + l.Plus/100))}
			if line.TargetKg <= 0 || line.HighKg <= line.LowKg {
				return fault.Invalid("batch_kg", "The batch is too small: line %d would be less than a milligram.", i+1)
			}
			if err := s.lines.Insert(tx, &line); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "planned", "order", o.ID, fmt.Sprintf("%s, %g kg", o.Label(), o.BatchKg))
	})
	return o.ID, err
}

// CancelOrder gives up an order without records.
func (s *Service) CancelOrder(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if !o.Running() {
			return fault.Invalid("", "The order is %s.", o.Status)
		}
		if _, used := s.weights.First(tx, func(w Weight) bool { return w.OrderID == id && w.Valid() }); used {
			return fault.Invalid("", "The order has weights. Make them void first, or close it.")
		}
		o.Status, o.ClosedAt, o.ClosedBy = Cancelled, time.Now().UTC(), actor
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cancelled", "order", id, o.Number)
	})
}

// total is the valid net weight on a line; line 0 is the finished product.
func (s *Service) total(tx *store.Tx, order, line int64) float64 {
	sum := 0.0
	for _, w := range s.weights.List(tx, func(w Weight) bool { return w.OrderID == order && w.LineID == line && w.Valid() }) {
		sum += w.NetKg
	}
	return roundKg(sum)
}

// done reports whether a line needs no more material.
func (l Line) done(sum float64) bool {
	return l.AcceptedBy != "" || (sum >= l.LowKg-tiny && sum <= l.HighKg+tiny)
}

// refresh sets the state of a running order from its lines.
func (s *Service) refresh(tx *store.Tx, o *Order) error {
	all, any := true, false
	for _, l := range s.lines.List(tx, func(l Line) bool { return l.OrderID == o.ID }) {
		sum := s.total(tx, o.ID, l.ID)
		all = all && l.done(sum)
		any = any || sum > 0 || l.AcceptedBy != ""
	}
	switch {
	case all:
		o.Status = Weighed
	case any:
		o.Status = Weighing
	default:
		o.Status = Open
	}
	return s.orders.Update(tx, o)
}

// Request asks to record the weight that is on a scale now.
type Request struct {
	OrderID     int64
	LineID      int64 // 0 records finished product
	ScaleID     int64
	Tare        string // TareNone, TareContainer or TareScale
	ContainerID int64
	Lot         string
	Note        string
	Accept      bool // a lead accepts a total above the limit
	// A typed weight, when no scale can deliver one.
	Manual  bool
	GrossKg float64
}

// Result describes a stored weight.
type Result struct {
	Weight Weight
	Scale  Scale
	Done   bool // the line is complete
	Text   string
}

// Record stores a weight. Everything that could make it wrong is tested
// first: the state of the scale, movement, load left from the last record,
// tare, lot, and the limits of the line.
func (s *Service) Record(a Actor, q Request) (Result, error) {
	s.recording.Lock()
	defer s.recording.Unlock()
	var (
		out  Result
		live Live
		err  error
	)
	if q.Manual {
		if !a.Lead {
			return out, fault.Invalid("", "Only a production lead can type a weight.")
		}
		if q.Note == "" {
			return out, fault.Invalid("note", "Say why the weight is typed and where it comes from.")
		}
		if q.GrossKg <= 0 {
			return out, fault.Invalid("gross", "Enter the gross weight.")
		}
	} else {
		if out.Scale, live, err = s.ReadNow(q.ScaleID); err != nil {
			return out, err
		}
		if err := usable(out.Scale, live); err != nil {
			return out, err
		}
		if out.Scale.EmptyFirst && !live.Emptied {
			return out, fault.Invalid("", "The load on %s is already recorded. Take it off, wait for zero, and weigh the next one.", out.Scale.Code)
		}
	}
	err = s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, q.OrderID)
		if err != nil {
			return err
		}
		if !o.Running() {
			return fault.Invalid("", "Order %s is %s.", o.Number, o.Status)
		}
		set := s.config(tx)
		w := Weight{OrderID: o.ID, LineID: q.LineID, ScaleID: q.ScaleID, TareFrom: q.Tare, Lot: strings.TrimSpace(q.Lot), By: a.Name, Note: q.Note, Manual: q.Manual, ReadAt: live.At}
		x := out.Scale
		if q.Manual {
			if !set.AllowManual {
				return fault.Invalid("", "Typed weights are switched off in the settings.")
			}
			w.GrossKg, w.ReadAt = roundKg(q.GrossKg), time.Now().UTC()
			if q.ScaleID != 0 {
				if x, err = s.scales.Get(tx, q.ScaleID); err != nil {
					return err
				}
			}
		} else {
			if x, err = s.scales.Get(tx, q.ScaleID); err != nil {
				return err
			}
			if why := x.Block(time.Now()); why != "" {
				return fault.Invalid("", "Scale %s cannot be used for records. %s", x.Code, why)
			}
			w.GrossKg, w.Raw = roundKg(live.Reading.Kg), live.Reading.Raw
		}
		if err := s.tare(tx, &w, q, x, live.Reading.Net && !q.Manual); err != nil {
			return err
		}
		w.NetKg = roundKg(w.GrossKg - w.TareKg)
		if w.NetKg <= 0 {
			return fault.Invalid("", "Gross %s less tare %s leaves nothing. Is the right container chosen?", showKg(w.GrossKg), showKg(w.TareKg))
		}
		if !q.Manual && w.NetKg < x.MinLoadKg-tiny {
			return fault.Invalid("", "%s net is below the smallest load of %s, %s. Use a finer scale.", x.Show(w.NetKg), x.Code, x.Show(x.MinLoadKg))
		}
		if q.LineID == 0 {
			err = s.recordOutput(tx, a, &o, &w, &out)
		} else {
			err = s.recordLine(tx, a, &o, &w, q, x, set, &out)
		}
		if err != nil {
			return err
		}
		out.Weight, out.Scale = w, x
		return nil
	})
	if err == nil && !q.Manual {
		s.used(q.ScaleID)
	}
	return out, err
}

func showKg(kg float64) string { return fmt.Sprintf("%g kg", roundKg(kg)) }

func (s *Service) tare(tx *store.Tx, w *Weight, q Request, x Scale, net bool) error {
	if net {
		// The operator tared on the indicator, so a second tare would count
		// the container twice.
		if q.Tare == TareContainer || q.Tare == TareScale {
			return fault.Invalid("tare", "The scale already sends a net weight. Choose no container here, or clear the tare on the scale.")
		}
		w.TareFrom = TareIndicator
		return nil
	}
	switch q.Tare {
	case TareNone, "":
		w.TareFrom = TareNone
	case TareScale:
		if x.TareKg <= 0 {
			return fault.Invalid("tare", "No tare is stored on this scale. Put the empty container on it and take the tare first.")
		}
		w.TareKg = x.TareKg
	case TareContainer:
		c, err := s.containers.Get(tx, q.ContainerID)
		if err != nil || !c.Active {
			return fault.Invalid("tare", "Choose a container that is in use.")
		}
		w.TareKg, w.ContainerID = c.TareKg, c.ID
	default:
		return fault.Invalid("tare", "Choose where the tare comes from.")
	}
	return nil
}

func (s *Service) recordOutput(tx *store.Tx, a Actor, o *Order, w *Weight, out *Result) error {
	if o.Status != Weighed {
		return fault.Invalid("", "Finished product can be weighed when every ingredient is complete.")
	}
	if w.Lot == "" {
		return fault.Invalid("lot", "Enter the number of the finished container.")
	}
	if _, dup := s.weights.First(tx, func(x Weight) bool { return x.OrderID == o.ID && x.LineID == 0 && x.Valid() && same(x.Lot, w.Lot) }); dup {
		return fault.Invalid("lot", "Container %s is already recorded for this order.", w.Lot)
	}
	if err := s.weights.Insert(tx, w); err != nil {
		return err
	}
	out.Text = "Finished container " + w.Lot + ": " + showKg(w.NetKg) + " net."
	return s.log.Add(tx, a.Name, "recorded", "order", o.ID, o.Number+", "+out.Text)
}

func (s *Service) recordLine(tx *store.Tx, a Actor, o *Order, w *Weight, q Request, x Scale, set Settings, out *Result) error {
	l, err := s.lines.Get(tx, w.LineID)
	if err != nil || l.OrderID != o.ID {
		return fault.Invalid("", "The line does not belong to this order.")
	}
	m, err := s.materials.Get(tx, l.MaterialID)
	if err != nil {
		return err
	}
	if m.NeedLot && w.Lot == "" {
		return fault.Invalid("lot", "Enter the lot of %s.", m.Code)
	}
	before := s.total(tx, o.ID, l.ID)
	if l.done(before) {
		return fault.Invalid("", "%s is complete with %s.", m.Code, l.Show(before))
	}
	// The display step must be small against the tolerance, or the scale
	// cannot tell good from bad.
	if half := (l.HighKg - l.LowKg) / 2; !w.Manual && half < x.DivisionKg*set.MinDivisions-tiny {
		return fault.Invalid("", "%s is too coarse for %s: its division is %s and the tolerance is only %s to each side. Use a finer scale.", x.Code, m.Code, x.Division(), l.Show(half))
	}
	after := roundKg(before + w.NetKg)
	if after > l.HighKg+tiny {
		if !q.Accept {
			return fault.Invalid("", "%s would reach %s, above the limit of %s. Take %s out and weigh again, or have a production lead accept it.",
				m.Code, l.Show(after), l.Show(l.HighKg), l.Show(after-l.HighKg))
		}
		if !a.Lead {
			return fault.Invalid("", "Only a production lead can accept a weight above the limit.")
		}
		if q.Note == "" {
			return fault.Invalid("note", "Say why the weight above the limit is accepted.")
		}
		l.AcceptedBy, l.Reason = a.Name, q.Note
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
	}
	if err := s.weights.Insert(tx, w); err != nil {
		return err
	}
	out.Done = l.done(after)
	out.Text = fmt.Sprintf("%s: %s net recorded, total %s.", m.Code, l.Show(w.NetKg), l.Show(after))
	if !out.Done {
		out.Text += " Missing " + l.Show(l.LowKg-after) + " to the lower limit."
	}
	detail := fmt.Sprintf("%s, line %d, %s", o.Number, l.Pos, out.Text)
	if w.Manual {
		detail += " Typed: " + w.Note
	}
	if l.AcceptedBy != "" {
		detail += " Accepted above the limit: " + l.Reason
	}
	if err := s.log.Add(tx, a.Name, "recorded", "order", o.ID, detail); err != nil {
		return err
	}
	return s.refresh(tx, o)
}

// AcceptShort closes a line below its lower limit.
func (s *Service) AcceptShort(a Actor, line int64, reason string) (int64, error) {
	var order int64
	err := s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, line)
		if err != nil {
			return err
		}
		order = l.OrderID
		o, err := s.orders.Get(tx, l.OrderID)
		if err != nil {
			return err
		}
		if !o.Running() {
			return fault.Invalid("", "Order %s is %s.", o.Number, o.Status)
		}
		sum := s.total(tx, o.ID, l.ID)
		if l.done(sum) {
			return fault.Invalid("", "The line is already complete.")
		}
		l.AcceptedBy, l.Reason = a.Name, reason
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		if err := s.log.Add(tx, a.Name, "accepted short", "order", o.ID, fmt.Sprintf("line %d with %s of %s: %s", l.Pos, l.Show(sum), l.Show(l.TargetKg), reason)); err != nil {
			return err
		}
		return s.refresh(tx, &o)
	})
	return order, err
}

// VoidWeight takes a record out of the totals. The record stays visible.
func (s *Service) VoidWeight(a Actor, id int64, reason string) (int64, error) {
	var order int64
	err := s.db.Update(func(tx *store.Tx) error {
		w, err := s.weights.Get(tx, id)
		if err != nil {
			return err
		}
		order = w.OrderID
		o, err := s.orders.Get(tx, w.OrderID)
		if err != nil {
			return err
		}
		if !w.Valid() {
			return fault.Invalid("", "This weight is already void.")
		}
		if !o.Running() {
			return fault.Invalid("", "Order %s is %s. A production lead has to reopen it first.", o.Number, o.Status)
		}
		if w.By != a.Name && !a.Lead {
			return fault.Invalid("", "Only the person who recorded the weight or a production lead can make it void.")
		}
		if w.LineID != 0 {
			if _, output := s.weights.First(tx, func(x Weight) bool { return x.OrderID == o.ID && x.LineID == 0 && x.Valid() }); output {
				return fault.Invalid("", "Finished product of this batch is already weighed. Make those records void first.")
			}
		}
		w.VoidBy, w.VoidAt, w.VoidReason = a.Name, time.Now().UTC(), reason
		if err := s.weights.Update(tx, &w); err != nil {
			return err
		}
		if w.LineID != 0 {
			// A decision about the old total says nothing about the new one.
			l, err := s.lines.Get(tx, w.LineID)
			if err != nil {
				return err
			}
			if l.AcceptedBy != "" {
				l.AcceptedBy, l.Reason = "", ""
				if err := s.lines.Update(tx, &l); err != nil {
					return err
				}
			}
		}
		if err := s.log.Add(tx, a.Name, "made void", "order", o.ID, fmt.Sprintf("%s, %s net: %s", o.Number, showKg(w.NetKg), reason)); err != nil {
			return err
		}
		return s.refresh(tx, &o)
	})
	return order, err
}

// CloseOrder ends an order.
func (s *Service) CloseOrder(actor string, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.Status != Weighed {
			return fault.Invalid("", "The order can be closed when every ingredient is complete or accepted.")
		}
		out := s.total(tx, id, 0)
		if out == 0 && note == "" {
			return fault.Invalid("", "No finished product was weighed. Enter a note to close the order without it.")
		}
		o.Status, o.ClosedAt, o.ClosedBy, o.Note = Closed, time.Now().UTC(), actor, note
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "closed", "order", id, fmt.Sprintf("%s, finished %s. %s", o.Number, showKg(out), note))
	})
}

// ReopenOrder allows corrections in a closed order.
func (s *Service) ReopenOrder(actor string, id int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.Status != Closed {
			return fault.Invalid("", "Only a closed order can be opened again.")
		}
		o.ClosedAt, o.ClosedBy, o.Note = time.Time{}, "", ""
		if err := s.refresh(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "reopened", "order", id, o.Number+": "+reason)
	})
}
