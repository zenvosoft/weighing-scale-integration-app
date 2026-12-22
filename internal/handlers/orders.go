package handlers

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	"zenvosoft.com/weighing-scale-integration-app/internal/domain"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/web"
)

var orderStates = []web.Option{{Value: "running", Label: "All running"}, {Value: domain.Open, Label: "Open"}, {Value: domain.Weighing, Label: "Weighing"},
	{Value: domain.Weighed, Label: "Weighed"}, {Value: domain.Closed, Label: "Closed"}, {Value: domain.Cancelled, Label: "Cancelled"}}

type ordersData struct {
	Orders []domain.OrderView
	Pager  web.Pager
	Q      string
	Status string
	States []web.Option
}

func (h *handler) orders(c *web.Ctx) error {
	d := ordersData{Q: c.Query("q"), Status: c.Query("status"), States: orderStates}
	list, err := h.svc.Orders(d.Q, d.Status)
	if err != nil {
		return err
	}
	d.Orders, d.Pager = web.Paginate(c, list, 25)
	if err := h.svc.Fill(d.Orders); err != nil {
		return err
	}
	return c.Render("orders", "Orders", d)
}

type orderFormData struct {
	F       *web.Form
	Recipes []web.Option
}

func (h *handler) orderPage(c *web.Ctx, f *web.Form, invalid bool) error {
	list, err := h.svc.Recipes(true)
	if err != nil {
		return err
	}
	d := orderFormData{F: f}
	for _, r := range list {
		d.Recipes = append(d.Recipes, web.Option{Value: web.IDString(r.ID), Label: r.Label() + ", " + web.FormatFloat(r.BatchKg) + " kg"})
	}
	if invalid {
		return c.RenderInvalid("order_form", "New order", d)
	}
	return c.Render("order_form", "New order", d)
}

func (h *handler) orderForm(c *web.Ctx) error {
	return h.orderPage(c, web.NewForm(map[string]string{"recipe_id": c.Query("recipe")}), false)
}

func (h *handler) orderSave(c *web.Ctx) error {
	f := c.Form()
	o := domain.Order{Number: f.Text("number", "Number", 20, false), RecipeID: f.ID("recipe_id", "Recipe", true),
		BatchKg: f.Float("batch_kg", "Batch size", 0.000001, 1e6, true), DueOn: f.Date("due_on", "Due date", false), Note: f.Text("note", "Note", 200, false)}
	if f.OK() {
		id, err := h.svc.NewOrder(c.Actor(), o)
		if err == nil {
			return c.Redirect(fmt.Sprintf("/orders/%d", id), "ok", "Order planned.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.orderPage(c, f, true)
}

type orderData struct {
	domain.OrderView
	Panel   bool // something can be weighed
	W       domain.Bench
	Coarse  bool
	Manual  bool
	Tare    string
	Scales  []web.Option
	Tares   []web.Option
	Choices []web.Option // lines
}

// tareChoice splits "none", "scale" or "c12" into the kind and the container.
func tareChoice(v string) (kind string, container int64) {
	if id, ok := strings.CutPrefix(v, "c"); ok {
		n, _ := strconv.ParseInt(id, 10, 64) // 0 is refused as an unknown container
		return domain.TareContainer, n
	}
	return v, 0
}

func (h *handler) order(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Order(id)
	if err != nil {
		return err
	}
	d := orderData{OrderView: v, Tare: c.Query("tare")}
	if !v.Order.Running() {
		return c.Render("order", v.Order.Label(), d)
	}
	set, err := h.svc.Settings()
	if err != nil {
		return err
	}
	d.Panel, d.Manual = true, set.AllowManual
	// The chosen line, or the first one that is not complete, or the
	// finished product when all are.
	line := int64(0)
	for _, l := range v.Lines {
		if !l.Done {
			d.Choices = append(d.Choices, web.Option{Value: web.IDString(l.ID), Label: fmt.Sprintf("%d. %s", l.Pos, l.Material.Label())})
			if line == 0 || l.ID == queryID(c, "line") {
				line = l.ID
			}
		}
	}
	kind, container := tareChoice(d.Tare)
	if d.W, err = h.svc.Weighing(v, line, queryID(c, "scale"), kind, container); err != nil {
		return err
	}
	d.Coarse = d.W.Coarse(set.MinDivisions)
	scales, err := h.svc.Scales(true)
	if err != nil {
		return err
	}
	for _, x := range scales {
		d.Scales = append(d.Scales, web.Option{Value: web.IDString(x.ID), Label: x.Label() + ", " + x.Capacity() + " / " + x.Division()})
	}
	d.Tares = []web.Option{{Value: domain.TareNone, Label: "No container"}}
	if d.W.Scale.TareKg > 0 {
		d.Tares = append(d.Tares, web.Option{Value: domain.TareScale, Label: "Tare taken on " + d.W.Scale.Code + ": " + d.W.Scale.Show(d.W.Scale.TareKg)})
	}
	containers, err := h.svc.Containers(true)
	if err != nil {
		return err
	}
	for _, x := range containers {
		d.Tares = append(d.Tares, web.Option{Value: "c" + web.IDString(x.ID), Label: x.Label() + ": " + web.FormatFloat(x.TareKg) + " kg"})
	}
	return c.Render("order", v.Order.Label(), d)
}

func (h *handler) weigh(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	kind, container := tareChoice(f.Text("tare", "Tare", 20, false))
	q := domain.Request{OrderID: id, LineID: f.Int("line_id", "Line", 0, math.MaxInt64, false), ScaleID: f.ID("scale_id", "Scale", true), Tare: kind, ContainerID: container,
		Lot: f.Text("lot", "Lot", 40, false), Note: f.Text("note", "Reason", 200, false), Accept: f.Bool("accept")}
	return h.record(c, f, q)
}

// typed records a weight that a person read from a scale without connection.
func (h *handler) typed(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	kind, container := tareChoice(f.Text("tare", "Tare", 20, false))
	q := domain.Request{OrderID: id, LineID: f.Int("line_id", "Line", 0, math.MaxInt64, false), ScaleID: f.ID("scale_id", "Scale", false), Tare: kind, ContainerID: container, Manual: true,
		GrossKg: f.Float("gross", "Gross weight", 0.000001, 1e6, true), Lot: f.Text("lot", "Lot", 40, false), Note: f.Text("note", "Reason", 200, true), Accept: f.Bool("accept")}
	return h.record(c, f, q)
}

func (h *handler) record(c *web.Ctx, f *web.Form, q domain.Request) error {
	if !f.OK() {
		return formFault(f)
	}
	r, err := h.svc.Record(actor(c), q)
	if err != nil {
		return err
	}
	// Stay on the scale, and on the line until it is complete.
	v := url.Values{}
	if q.ScaleID != 0 && (q.LineID == 0 || !r.Done) {
		v.Set("scale", web.IDString(q.ScaleID))
	}
	if q.LineID != 0 && !r.Done {
		v.Set("line", web.IDString(q.LineID))
	}
	if t := f.Get("tare"); t != "" && t != domain.TareNone {
		v.Set("tare", t)
	}
	to := fmt.Sprintf("/orders/%d", q.OrderID)
	if len(v) > 0 {
		to += "?" + v.Encode()
	}
	return c.Redirect(to, "ok", r.Text)
}

func (h *handler) orderCancel(c *web.Ctx) error {
	return act(c, func(id int64) error { return h.svc.CancelOrder(c.Actor(), id) }, "/orders/%d", "Order cancelled.")
}

func (h *handler) orderClose(c *web.Ctx) error {
	note, err := text(c, "note", "Note", false)
	if err != nil {
		return err
	}
	return act(c, func(id int64) error { return h.svc.CloseOrder(c.Actor(), id, note) }, "/orders/%d", "Order closed.")
}

func (h *handler) orderReopen(c *web.Ctx) error {
	reason, err := text(c, "reason", "Reason", true)
	if err != nil {
		return err
	}
	return act(c, func(id int64) error { return h.svc.ReopenOrder(c.Actor(), id, reason) }, "/orders/%d", "Order opened again.")
}

func (h *handler) lineAccept(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	reason, err := text(c, "reason", "Reason", true)
	if err != nil {
		return err
	}
	order, err := h.svc.AcceptShort(actor(c), id, reason)
	if err != nil {
		return err
	}
	return c.Redirect(fmt.Sprintf("/orders/%d", order), "ok", "The line is accepted as it is.")
}

type weightsData struct {
	Weights []domain.WeightRow
	Pager   web.Pager
	Filter  domain.WeightFilter
	F       *web.Form
	States  []web.Option
	Scales  []web.Option
	Export  string
}

// weightFilter reads the filters. Dates are optional and the end is included.
func weightFilter(c *web.Ctx) (domain.WeightFilter, *web.Form, error) {
	f := web.NewForm(map[string]string{"from": c.Query("from"), "to": c.Query("to")})
	w := domain.WeightFilter{Search: c.Query("q"), State: c.Query("state"), ScaleID: queryID(c, "scale"), From: f.Date("from", "From", false), To: f.Date("to", "To", false)}
	if !f.OK() {
		return w, f, formFault(f)
	}
	if !w.To.IsZero() {
		w.To = w.To.AddDate(0, 0, 1)
	}
	return w, f, nil
}

func (h *handler) weights(c *web.Ctx) error {
	w, f, err := weightFilter(c)
	if err != nil {
		return err
	}
	d := weightsData{Filter: w, F: f, States: []web.Option{{Value: "valid", Label: "Valid"}, {Value: "void", Label: "Void"}, {Value: "typed", Label: "Typed by hand"}}}
	list, err := h.svc.Weights(w)
	if err != nil {
		return err
	}
	d.Weights, d.Pager = web.Paginate(c, list, 50)
	scales, err := h.svc.Scales(false)
	if err != nil {
		return err
	}
	for _, x := range scales {
		d.Scales = append(d.Scales, web.Option{Value: web.IDString(x.ID), Label: x.Label()})
	}
	d.Export = "/weights.csv?" + url.Values{"q": {w.Search}, "state": {w.State}, "scale": {c.Query("scale")}, "from": {f.Get("from")}, "to": {f.Get("to")}}.Encode()
	return c.Render("weights", "Weights", d)
}

func (h *handler) weightsCSV(c *web.Ctx) error {
	w, _, err := weightFilter(c)
	if err != nil {
		return err
	}
	list, err := h.svc.Weights(w)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		state := "valid"
		if !r.Valid() {
			state = "void"
		}
		source := "scale"
		if r.Manual {
			source = "typed"
		}
		rows = append(rows, []string{web.IDString(r.ID), web.FormatDateTime(r.CreatedAt), r.Order.Number, r.Order.Product, r.What(), r.Lot, r.Scale.Code, web.FormatFloat(r.GrossKg),
			web.FormatFloat(r.TareKg), web.FormatFloat(r.NetKg), r.TareFrom, r.Container.Code, source, r.By, state, r.VoidReason, r.Note, r.Raw})
	}
	return c.CSV("weights.csv", []string{"Record", "Time", "Order", "Product", "Material", "Lot or container", "Scale", "Gross kg", "Tare kg", "Net kg", "Tare from", "Container", "Source", "By", "State", "Void reason", "Note", "Text from the scale"}, rows)
}

func (h *handler) weight(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	r, err := h.svc.Weight(id)
	if err != nil {
		return err
	}
	return c.Render("weight", "Weight "+web.IDString(id), r)
}

func (h *handler) weightVoid(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	reason, err := text(c, "reason", "Reason", true)
	if err != nil {
		return err
	}
	order, err := h.svc.VoidWeight(actor(c), id, reason)
	if err != nil {
		return err
	}
	return c.Redirect(fmt.Sprintf("/orders/%d", order), "ok", "The weight is void and no longer counts.")
}

type recipesData struct {
	Recipes []domain.Recipe
	All     bool
}

func (h *handler) recipes(c *web.Ctx) error {
	d := recipesData{All: c.Query("all") == "1"}
	var err error
	if d.Recipes, err = h.svc.Recipes(!d.All); err != nil {
		return err
	}
	return c.Render("recipes", "Recipes", d)
}

func (h *handler) recipe(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Recipe(id)
	if err != nil {
		return err
	}
	return c.Render("recipe", v.Recipe.Label(), v)
}

type recipeFormData struct {
	F         *web.Form
	Title     string
	Back      string
	Known     bool
	Materials []domain.Material
}

func (h *handler) recipePage(c *web.Ctx, f *web.Form, known domain.Recipe, invalid bool) error {
	d := recipeFormData{F: f, Title: "New recipe", Back: "/recipes"}
	if known.ID != 0 {
		d.Title, d.Back, d.Known = "New version of "+known.Product, fmt.Sprintf("/recipes/%d", known.ID), true
	}
	var err error
	if d.Materials, err = h.svc.Materials("", true); err != nil {
		return err
	}
	if invalid {
		return c.RenderInvalid("recipe_form", d.Title, d)
	}
	return c.Render("recipe_form", d.Title, d)
}

// pathRecipe loads the recipe in the path; the zero value on the new page.
func (h *handler) pathRecipe(c *web.Ctx) (domain.RecipeView, error) {
	if c.R.PathValue("id") == "" {
		return domain.RecipeView{}, nil
	}
	id, err := c.PathID()
	if err != nil {
		return domain.RecipeView{}, err
	}
	return h.svc.Recipe(id)
}

func (h *handler) recipeForm(c *web.Ctx) error {
	v, err := h.pathRecipe(c)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, r := range v.Rows {
		fmt.Fprintf(&b, "%s; %s; %s; %s; %s\n", r.Material.Code, web.FormatFloat(r.Qty), r.Unit, web.FormatFloat(r.Minus), web.FormatFloat(r.Plus))
	}
	return h.recipePage(c, web.NewForm(map[string]string{"product": v.Recipe.Product, "name": v.Recipe.Name, "batch_kg": number(v.Recipe.BatchKg), "lines": b.String()}), v.Recipe, false)
}

// recipeLines reads "material; quantity; unit; minus %; plus %". Commas work
// too when the numbers have decimal points.
func (h *handler) recipeLines(in string) ([]domain.RecipeLine, error) {
	list, err := h.svc.Materials("", true)
	if err != nil {
		return nil, err
	}
	codes := map[string]int64{}
	for _, m := range list {
		codes[strings.ToLower(m.Code)] = m.ID
	}
	var out []domain.RecipeLine
	for i, row := range strings.Split(in, "\n") {
		if row = strings.TrimSpace(row); row == "" {
			continue
		}
		sep := ","
		if strings.Contains(row, ";") {
			sep = ";"
		}
		p := strings.Split(row, sep)
		if len(p) != 5 {
			return nil, fault.Invalid("lines", "Line %d needs five parts: material, quantity, unit, minus and plus.", i+1)
		}
		id := codes[strings.ToLower(strings.TrimSpace(p[0]))]
		if id == 0 {
			return nil, fault.Invalid("lines", "Line %d: there is no material %q in use.", i+1, strings.TrimSpace(p[0]))
		}
		var n [3]float64
		for k, s := range []string{p[1], p[3], p[4]} {
			v, err := strconv.ParseFloat(strings.Replace(strings.TrimSuffix(strings.TrimSpace(s), "%"), ",", ".", 1), 64)
			if err != nil || v != v || v < 0 || v > 1e9 {
				return nil, fault.Invalid("lines", "Line %d: %q is not a usable number.", i+1, strings.TrimSpace(s))
			}
			n[k] = v
		}
		out = append(out, domain.RecipeLine{MaterialID: id, Qty: n[0], Unit: strings.ToLower(strings.TrimSpace(p[2])), Minus: n[1], Plus: n[2]})
	}
	return out, nil
}

func (h *handler) recipeSave(c *web.Ctx) error {
	old, err := h.pathRecipe(c)
	if err != nil {
		return err
	}
	f := c.Form()
	r := domain.Recipe{Product: old.Recipe.Product, Name: f.Text("name", "Name", 80, true), BatchKg: f.Float("batch_kg", "Batch size", 0.000001, 1e6, true)}
	r.ID = old.Recipe.ID
	if r.ID == 0 {
		r.Product = f.Text("product", "Product code", 30, true)
	}
	in := f.Text("lines", "Ingredients", 10000, true)
	if f.OK() {
		r.Lines, err = h.recipeLines(in)
		var id int64
		if err == nil {
			id, err = h.svc.SaveRecipe(c.Actor(), r)
		}
		if err == nil {
			return c.Redirect(fmt.Sprintf("/recipes/%d", id), "ok", "Recipe saved. New orders use this version.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.recipePage(c, f, old.Recipe, true)
}

func (h *handler) recipeRetire(c *web.Ctx) error {
	return act(c, func(id int64) error { return h.svc.RetireRecipe(c.Actor(), id) }, "/recipes/%d", "The recipe is out of use.")
}
