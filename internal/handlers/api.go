package handlers

import (
	"math"
	"net/http"
	"strings"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/domain"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/auth"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/web"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("GET /api/v1/scales/{code}", auth.Viewer, h.apiScale)
	app.API("POST /api/v1/scales/{code}/reading", auth.Operator, h.apiReading)
	app.API("POST /api/v1/orders", auth.Operator, h.apiOrderNew)
	app.API("GET /api/v1/orders/{number}", auth.Viewer, h.apiOrder)
	app.API("POST /api/v1/orders/{number}/weights", auth.Operator, h.apiWeigh)
	app.API("GET /api/v1/weights", auth.Viewer, h.apiWeights)
}

func scaleJSON(x domain.Scale, l domain.Live) map[string]any {
	out := map[string]any{"scale": x.Code, "unit": x.Unit, "blocked": x.Block(time.Now()), "problem": l.Problem, "tare_kg": x.TareKg}
	if l.Known() {
		r := l.Reading
		out["reading"] = map[string]any{"kg": r.Kg, "stable": r.Stable, "net": r.Net, "overload": r.Over, "underload": r.Under, "at": l.At, "text": r.Raw}
	}
	return out
}

func (h *handler) scaleByCode(code string) (domain.Scale, error) {
	list, err := h.svc.Scales(false)
	if err != nil {
		return domain.Scale{}, err
	}
	for _, x := range list {
		if strings.EqualFold(x.Code, strings.TrimSpace(code)) {
			return x, nil
		}
	}
	return domain.Scale{}, fault.Invalid("scale", "There is no scale %q.", code)
}

func (h *handler) apiScale(c *web.Ctx) error {
	x, err := h.scaleByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, scaleJSON(x, h.svc.Live(x.ID)))
}

// apiReading takes the line of an indicator as text, or a value.
func (h *handler) apiReading(c *web.Ctx) error {
	var in struct {
		Raw    string   `json:"raw"`
		Value  *float64 `json:"value"`
		Unit   string   `json:"unit"`
		Stable bool     `json:"stable"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if len(in.Raw) > 200 {
		return fault.Invalid("raw", "The text is longer than 200 characters.")
	}
	var r scale.Reading
	if in.Raw == "" {
		if in.Value == nil || math.Abs(*in.Value) > 1e9 {
			return fault.Invalid("value", "Give raw, or value with unit.")
		}
		kg, ok := scale.ToKg(*in.Value, in.Unit)
		if !ok {
			return fault.Invalid("unit", "The unit must be kg, g, mg, t, lb or oz.")
		}
		r = scale.Reading{Value: *in.Value, Unit: strings.ToLower(in.Unit), Kg: kg, Stable: in.Stable, Raw: web.FormatFloat(*in.Value) + " " + in.Unit}
	}
	x, l, err := h.svc.Push(c.R.PathValue("code"), in.Raw, r)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, scaleJSON(x, l))
}

func orderJSON(v domain.OrderView) map[string]any {
	lines := []map[string]any{}
	for _, l := range v.Lines {
		lines = append(lines, map[string]any{"position": l.Pos, "material": l.Material.Code, "target_kg": l.TargetKg, "low_kg": l.LowKg, "high_kg": l.HighKg,
			"weighed_kg": l.SumKg, "complete": l.Done, "accepted_by": l.AcceptedBy})
	}
	return map[string]any{"number": v.Order.Number, "product": v.Order.Product, "batch_kg": v.Order.BatchKg, "status": v.Order.Status, "lines": lines,
		"ingredients_kg": v.InKg, "finished_kg": v.OutKg, "finished_containers": v.Outputs}
}

func (h *handler) apiOrder(c *web.Ctx) error {
	v, err := h.svc.OrderByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, orderJSON(v))
}

func (h *handler) apiOrderNew(c *web.Ctx) error {
	var in struct {
		Number  string  `json:"number"`
		Product string  `json:"product"`
		BatchKg float64 `json:"batch_kg"`
		DueOn   string  `json:"due_on"`
		Note    string  `json:"note"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	o := domain.Order{Number: strings.TrimSpace(in.Number), BatchKg: in.BatchKg, Note: in.Note}
	if len([]rune(o.Number)) > 20 || len([]rune(o.Note)) > 200 || in.BatchKg > 1e6 {
		return fault.Invalid("", "The number has at most 20 and the note at most 200 characters, and a batch at most 1000000 kg.")
	}
	var err error
	if in.DueOn != "" {
		if o.DueOn, err = time.ParseInLocation("2006-01-02", in.DueOn, time.Local); err != nil {
			return fault.Invalid("due_on", "due_on must be a date such as 2026-01-31.")
		}
	}
	list, err := h.svc.Recipes(true)
	if err != nil {
		return err
	}
	for _, r := range list {
		if strings.EqualFold(r.Product, strings.TrimSpace(in.Product)) {
			o.RecipeID = r.ID
		}
	}
	if o.RecipeID == 0 {
		return fault.Invalid("product", "There is no current recipe for %q.", in.Product)
	}
	id, err := h.svc.NewOrder(c.Actor(), o)
	if err != nil {
		return err
	}
	v, err := h.svc.Order(id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, orderJSON(v))
}

func weightJSON(w domain.WeightRow) map[string]any {
	out := map[string]any{"id": w.ID, "order": w.Order.Number, "product": w.Order.Product, "finished": w.LineID == 0, "material": w.Material.Code, "lot": w.Lot, "scale": w.Scale.Code,
		"gross_kg": w.GrossKg, "tare_kg": w.TareKg, "net_kg": w.NetKg, "typed": w.Manual, "by": w.By, "at": w.CreatedAt, "valid": w.Valid()}
	if !w.Valid() {
		out["void_at"], out["void_reason"] = w.VoidAt, w.VoidReason
	}
	return out
}

// apiWeigh records the weight that is on a scale now, for a button or a
// scanner at the scale. The weight itself never comes from the request.
func (h *handler) apiWeigh(c *web.Ctx) error {
	var in struct {
		Material  string `json:"material"`
		Finished  bool   `json:"finished"`
		Scale     string `json:"scale"`
		UseTare   bool   `json:"use_tare"`
		Container string `json:"container"`
		Lot       string `json:"lot"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if len([]rune(in.Lot)) > 40 {
		return fault.Invalid("lot", "The lot has at most 40 characters.")
	}
	v, err := h.svc.OrderByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	x, err := h.scaleByCode(in.Scale)
	if err != nil {
		return err
	}
	q := domain.Request{OrderID: v.Order.ID, ScaleID: x.ID, Tare: domain.TareNone, Lot: in.Lot}
	for _, l := range v.Lines {
		if strings.EqualFold(l.Material.Code, strings.TrimSpace(in.Material)) {
			q.LineID = l.ID
		}
	}
	if in.Finished == (in.Material != "") || !in.Finished && q.LineID == 0 {
		return fault.Invalid("material", "Give a material of this order, or finished: true.")
	}
	switch {
	case in.UseTare && in.Container != "":
		return fault.Invalid("container", "Give use_tare or container, not both.")
	case in.UseTare:
		q.Tare = domain.TareScale
	case in.Container != "":
		q.Tare = domain.TareContainer
		list, err := h.svc.Containers(true)
		if err != nil {
			return err
		}
		for _, k := range list {
			if strings.EqualFold(k.Code, strings.TrimSpace(in.Container)) {
				q.ContainerID = k.ID
			}
		}
	}
	r, err := h.svc.Record(actor(c), q)
	if err != nil {
		return err
	}
	w, err := h.svc.Weight(r.Weight.ID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, map[string]any{"weight": weightJSON(w), "line_complete": r.Done, "message": r.Text})
}

// apiWeights hands records to an ERP system in the order they were made. The
// caller keeps the last id and asks for what came after it. void_since finds
// records that were made void after the caller had fetched them.
func (h *handler) apiWeights(c *web.Ctx) error {
	f := domain.WeightFilter{AfterID: queryID(c, "after_id")}
	if s := c.Query("void_since"); s != "" {
		var err error
		if f.VoidSince, err = time.Parse(time.RFC3339, s); err != nil {
			return fault.Invalid("void_since", "void_since must be a time such as 2026-01-31T06:00:00Z.")
		}
	}
	list, err := h.svc.Weights(f)
	if err != nil {
		return err
	}
	const most = 500
	out := []map[string]any{}
	for i := len(list) - 1; i >= 0 && len(out) < most; i-- {
		out = append(out, weightJSON(list[i]))
	}
	return c.JSON(http.StatusOK, map[string]any{"weights": out, "more": len(list) > most})
}
