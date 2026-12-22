// Package handlers connects HTTP routes to the weighing service.
package handlers

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/domain"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/auth"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/web"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

type handler struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, h.dashboard)

	app.Page("GET /orders", auth.Viewer, h.orders)
	app.Page("GET /orders/new", auth.Operator, h.orderForm)
	app.Page("POST /orders/new", auth.Operator, h.orderSave)
	app.Page("GET /orders/{id}", auth.Viewer, h.order)
	app.Page("POST /orders/{id}/weigh", auth.Operator, h.weigh)
	app.Page("POST /orders/{id}/typed", auth.Supervisor, h.typed)
	app.Page("POST /orders/{id}/cancel", auth.Operator, h.orderCancel)
	app.Page("POST /orders/{id}/close", auth.Operator, h.orderClose)
	app.Page("POST /orders/{id}/reopen", auth.Supervisor, h.orderReopen)
	app.Page("POST /lines/{id}/accept", auth.Supervisor, h.lineAccept)

	app.Page("GET /weights", auth.Viewer, h.weights)
	app.Page("GET /weights.csv", auth.Viewer, h.weightsCSV)
	app.Page("GET /weights/{id}", auth.Viewer, h.weight)
	app.Page("POST /weights/{id}/void", auth.Operator, h.weightVoid)

	app.Page("GET /scales", auth.Viewer, h.scales)
	app.Page("GET /scales/new", auth.Supervisor, h.scaleForm)
	app.Page("POST /scales/new", auth.Supervisor, h.scaleSave)
	app.Page("GET /scales/{id}", auth.Viewer, h.scale)
	app.Page("GET /scales/{id}/edit", auth.Supervisor, h.scaleForm)
	app.Page("POST /scales/{id}/edit", auth.Supervisor, h.scaleSave)
	app.Page("POST /scales/{id}/tare", auth.Operator, h.tareTake)
	app.Page("POST /scales/{id}/tare/clear", auth.Operator, h.tareClear)
	app.Page("POST /scales/{id}/check", auth.Operator, h.scaleCheck)

	app.Page("GET /recipes", auth.Viewer, h.recipes)
	app.Page("GET /recipes/new", auth.Supervisor, h.recipeForm)
	app.Page("POST /recipes/new", auth.Supervisor, h.recipeSave)
	app.Page("GET /recipes/{id}", auth.Viewer, h.recipe)
	app.Page("GET /recipes/{id}/edit", auth.Supervisor, h.recipeForm)
	app.Page("POST /recipes/{id}/edit", auth.Supervisor, h.recipeSave)
	app.Page("POST /recipes/{id}/retire", auth.Supervisor, h.recipeRetire)

	app.Page("GET /materials", auth.Viewer, h.materials)
	app.Page("GET /materials/new", auth.Supervisor, h.materialForm)
	app.Page("POST /materials/new", auth.Supervisor, h.materialSave)
	app.Page("GET /materials/{id}/edit", auth.Supervisor, h.materialForm)
	app.Page("POST /materials/{id}/edit", auth.Supervisor, h.materialSave)
	app.Page("GET /materials/import", auth.Supervisor, h.importForm)
	app.Page("POST /materials/import", auth.Supervisor, h.importSave)

	app.Page("GET /containers", auth.Viewer, h.containers)
	app.Page("GET /containers/new", auth.Supervisor, h.containerForm)
	app.Page("POST /containers/new", auth.Supervisor, h.containerSave)
	app.Page("GET /containers/{id}/edit", auth.Supervisor, h.containerForm)
	app.Page("POST /containers/{id}/edit", auth.Supervisor, h.containerSave)

	app.Page("GET /practice", auth.Viewer, h.practice)
	app.Page("POST /practice", auth.Operator, h.practiceSet)
	app.Page("GET /reports", auth.Viewer, h.reports)
	app.Page("GET /reports/materials.csv", auth.Viewer, h.materialsCSV)
	app.Page("GET /settings", auth.Supervisor, h.settings)
	app.Page("POST /settings", auth.Supervisor, h.settingsSave)

	h.registerAPI(app)
}

func actor(c *web.Ctx) domain.Actor {
	return domain.Actor{Name: c.Actor(), Lead: c.User.Can(auth.Supervisor)}
}

// formFault turns the errors of a small form into one message, for forms that
// have no page of their own to show again.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func options(values ...string) []web.Option {
	out := make([]web.Option, 0, len(values))
	for _, v := range values {
		out = append(out, web.Option{Value: v, Label: v})
	}
	return out
}

// number fills a form field; zero is left empty. It removes the noise of unit
// conversion.
func number(v float64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatFloat(v, 'g', 10, 64)
}

func whole(v int) string {
	if v == 0 {
		return ""
	}
	return strconv.Itoa(v)
}

func queryID(c *web.Ctx, name string) int64 {
	n, _ := strconv.ParseInt(c.Query(name), 10, 64) // a bad value means no filter
	return n
}

// text reads one field of a small form.
func text(c *web.Ctx, name, label string, required bool) (string, error) {
	f := c.Form()
	v := f.Text(name, label, 200, required)
	if !f.OK() {
		return "", formFault(f)
	}
	return v, nil
}

// act runs a button for the record in the path and goes to a page.
func act(c *web.Ctx, do func(id int64) error, to, message string) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := do(id); err != nil {
		return err
	}
	return c.Redirect(fmt.Sprintf(to, id), "ok", message)
}

func (h *handler) dashboard(c *web.Ctx) error {
	d, err := h.svc.Dashboard()
	if err != nil {
		return err
	}
	return c.Render("dashboard", "Dashboard", d)
}

type practiceData struct {
	On      bool
	Address string
	Load    scale.Load
	F       *web.Form
}

func (h *handler) practice(c *web.Ctx) error {
	d := practiceData{F: web.NewForm(nil)}
	if p := h.svc.Practice(); p != nil {
		d.On, d.Address, d.Load = true, p.Address(), p.Get()
		d.F = web.NewForm(map[string]string{"kg": web.FormatFloat(d.Load.Kg), "moving": web.Checked(d.Load.Moving), "over": web.Checked(d.Load.Over)})
	}
	return c.Render("practice", "Practice scale", d)
}

func (h *handler) practiceSet(c *web.Ctx) error {
	p := h.svc.Practice()
	if p == nil {
		return fault.Invalid("", "The practice scale is off. A production lead can give it a port in the settings.")
	}
	f := c.Form()
	l := scale.Load{Kg: f.Float("kg", "Load", -100, 100000, true), Moving: f.Bool("moving"), Over: f.Bool("over")}
	if !f.OK() {
		return formFault(f)
	}
	p.Set(l)
	return c.Redirect("/practice", "ok", "The load is on the practice scale.")
}

func (h *handler) settings(c *web.Ctx) error {
	s, err := h.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Settings", web.NewForm(map[string]string{
		"practice_port": whole(s.PracticePort), "min_divisions": number(s.MinDivisions), "allow_manual": web.Checked(s.AllowManual),
	}))
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	v := domain.Settings{
		PracticePort: int(f.Int("practice_port", "Practice scale port", 1024, 65535, false)),
		MinDivisions: f.Float("min_divisions", "Divisions in the tolerance", 0, 1000, false),
		AllowManual:  f.Bool("allow_manual"),
	}
	if f.OK() {
		err := h.svc.SaveSettings(c.Actor(), v)
		if err == nil {
			return c.Redirect("/settings", "ok", "Settings saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("settings", "Settings", f)
}

type reportData struct {
	F      *web.Form
	Report domain.Report
	Export string
}

// period reads from and to dates; the default is the last seven days. The
// end date is included.
func period(c *web.Ctx) (from, to time.Time, f *web.Form) {
	now := time.Now()
	f = web.NewForm(map[string]string{"from": c.Query("from"), "to": c.Query("to")})
	if f.Get("from") == "" {
		f.Values.Set("from", web.FormatDate(now.AddDate(0, 0, -6)))
	}
	if f.Get("to") == "" {
		f.Values.Set("to", web.FormatDate(now))
	}
	from, to = f.Date("from", "From", true), f.Date("to", "To", true)
	if f.OK() && to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	return from, to.AddDate(0, 0, 1), f
}

func (h *handler) reports(c *web.Ctx) error {
	from, to, f := period(c)
	d := reportData{F: f}
	if !f.OK() {
		return c.RenderInvalid("reports", "Reports", d)
	}
	var err error
	if d.Report, err = h.svc.Report(from, to); err != nil {
		return err
	}
	d.Export = "/reports/materials.csv?" + url.Values{"from": {f.Get("from")}, "to": {f.Get("to")}}.Encode()
	return c.Render("reports", "Reports", d)
}

func (h *handler) materialsCSV(c *web.Ctx) error {
	from, to, f := period(c)
	if !f.OK() {
		return formFault(f)
	}
	r, err := h.svc.Report(from, to)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(r.Materials))
	for _, m := range r.Materials {
		rows = append(rows, []string{m.Material.Code, m.Material.Name, strconv.Itoa(m.Lines), web.FormatFloat(m.TargetKg), web.FormatFloat(m.UsedKg),
			web.FormatFloat(m.OverKg()), fmt.Sprintf("%.2f", m.Percent()), strconv.Itoa(m.Outside)})
	}
	return c.CSV("material-use.csv", []string{"Material", "Name", "Batches", "Target kg", "Weighed kg", "Difference kg", "Difference %", "Outside limits"}, rows)
}
