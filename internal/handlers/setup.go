package handlers

import (
	"fmt"
	"math"

	"zenvosoft.com/weighing-scale-integration-app/internal/domain"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/web"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

func (h *handler) scales(c *web.Ctx) error {
	list, err := h.svc.Overview(false)
	if err != nil {
		return err
	}
	return c.Render("scales", "Scales", list)
}

type scaleData struct {
	domain.ScaleView
	Row domain.ScaleRow
}

func (h *handler) scale(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.ScaleDetail(id)
	if err != nil {
		return err
	}
	d := scaleData{ScaleView: v}
	list, err := h.svc.Overview(false)
	if err != nil {
		return err
	}
	for _, r := range list {
		if r.Scale.ID == id {
			d.Row = r
		}
	}
	return c.Render("scale", v.Scale.Label(), d)
}

var (
	unitOptions = options("kg", "g", "t", "lb", "oz")
	linkOptions = []web.Option{{Value: domain.LinkPoll, Label: "Ask the scale (network or serial device server)"}, {Value: domain.LinkStream, Label: "The scale sends by itself"}, {Value: domain.LinkPush, Label: "Another program sends weights to the API"}}
	formats     = []web.Option{{Value: scale.SICS, Label: "SICS: S S 100.00 g"}, {Value: scale.Comma, Label: "Comma: ST,GS,+0012.345kg"}, {Value: scale.Plain, Label: "Number and unit: 12.345 kg"}}
)

type scaleFormData struct {
	F       *web.Form
	Title   string
	Back    string
	ID      int64
	Units   []web.Option
	Links   []web.Option
	Formats []web.Option
}

func (h *handler) scalePage(c *web.Ctx, f *web.Form, id int64, invalid bool) error {
	d := scaleFormData{F: f, Title: "Add scale", Back: "/scales", ID: id, Units: unitOptions, Links: linkOptions, Formats: formats}
	if id != 0 {
		d.Title, d.Back = "Edit scale", fmt.Sprintf("/scales/%d", id)
	}
	if invalid {
		return c.RenderInvalid("scale_form", d.Title, d)
	}
	return c.Render("scale_form", d.Title, d)
}

func (h *handler) scaleForm(c *web.Ctx) error {
	x := domain.Scale{Unit: "kg", Link: domain.LinkPoll, Format: scale.SICS, Command: "SI", TimeoutMS: 2000, PollMS: 1000, MaxAgeSec: 10, EmptyFirst: true}
	if c.R.PathValue("id") != "" {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		if x, err = h.svc.Scale(id); err != nil {
			return err
		}
	}
	in := func(kg float64) string { return number(scale.FromKg(kg, x.Unit)) }
	return h.scalePage(c, web.NewForm(map[string]string{
		"code": x.Code, "name": x.Name, "area": x.Area, "unit": x.Unit, "capacity": in(x.CapacityKg), "division": in(x.DivisionKg), "min_load": in(x.MinLoadKg),
		"link": x.Link, "format": x.Format, "host": x.Host, "port": whole(x.Port), "command": x.Command, "timeout_ms": whole(x.TimeoutMS), "poll_ms": whole(x.PollMS),
		"max_age": whole(x.MaxAgeSec), "steady": whole(x.Steady), "empty_first": web.Checked(x.EmptyFirst), "check_hours": whole(x.CheckHours), "test": in(x.TestKg),
		"test_tol": in(x.TestTolKg), "calibrated": web.FormatDate(x.Calibrated), "cal_due": web.FormatDate(x.CalDue), "active": web.Checked(x.Active),
	}), x.ID, false)
}

func (h *handler) scaleSave(c *web.Ctx) error {
	var id int64
	if c.R.PathValue("id") != "" {
		var err error
		if id, err = c.PathID(); err != nil {
			return err
		}
	}
	f := c.Form()
	unit := f.Choice("unit", "Unit", unitOptions, true)
	kg := func(name, label string, required bool) float64 {
		return domain.Kg(f.Float(name, label, 0, 1e6, required), unit)
	}
	x := domain.Scale{
		Code: f.Text("code", "Code", 20, true), Name: f.Text("name", "Name", 60, false), Area: f.Text("area", "Area", 60, false), Unit: unit,
		CapacityKg: kg("capacity", "Capacity", true), DivisionKg: kg("division", "Division", true), MinLoadKg: kg("min_load", "Smallest net weight", false),
		Link: f.Choice("link", "Connection", linkOptions, true), Format: f.Choice("format", "Format", formats, true), Host: f.Text("host", "Address", 100, false),
		Port: int(f.Int("port", "Port", 1, 65535, false)), Command: f.Text("command", "Command", 20, false),
		TimeoutMS: int(f.Int("timeout_ms", "Longest wait", 100, 10000, true)), PollMS: int(f.Int("poll_ms", "Time between questions", 100, 60000, true)),
		MaxAgeSec: int(f.Int("max_age", "Oldest weight", 1, 600, true)), Steady: int(f.Int("steady", "Equal readings", 0, 50, false)), EmptyFirst: f.Bool("empty_first"),
		CheckHours: int(f.Int("check_hours", "Hours between checks", 0, 8760, false)), TestKg: kg("test", "Test weight", false), TestTolKg: kg("test_tol", "Allowed difference", false),
		Calibrated: f.Date("calibrated", "Calibrated on", false), CalDue: f.Date("cal_due", "Calibration valid until", false), Active: f.Bool("active"),
	}
	x.ID = id
	if f.OK() {
		saved, err := h.svc.SaveScale(c.Actor(), x)
		if err == nil {
			return c.Redirect(fmt.Sprintf("/scales/%d", saved), "ok", "Scale saved. The connection starts again.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.scalePage(c, f, id, true)
}

func (h *handler) tareTake(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	kg, err := h.svc.TakeTare(c.Actor(), id)
	if err != nil {
		return err
	}
	// The button is also on the order page; go back to where it was pressed.
	to := fmt.Sprintf("/scales/%d", id)
	if order := c.Form().ID("order", "Order", false); order != 0 {
		to = fmt.Sprintf("/orders/%d?scale=%d&tare=%s&line=%d", order, id, domain.TareScale, c.Form().Int("line", "Line", 0, math.MaxInt64, false))
	}
	return c.Redirect(to, "ok", "Tare "+kg+" stored.")
}

func (h *handler) tareClear(c *web.Ctx) error {
	return act(c, func(id int64) error { return h.svc.ClearTare(c.Actor(), id) }, "/scales/%d", "Tare cleared.")
}

func (h *handler) scaleCheck(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	note, err := text(c, "note", "Remark", false)
	if err != nil {
		return err
	}
	r, err := h.svc.CheckScale(c.Actor(), id, note)
	if err != nil {
		return err
	}
	x, err := h.svc.Scale(id)
	if err != nil {
		return err
	}
	to := fmt.Sprintf("/scales/%d", id)
	if r.Passed {
		return c.Redirect(to, "ok", "Check passed. Difference "+x.Show(r.ErrorKg())+".")
	}
	return c.Redirect(to, "ok", "Check failed, difference "+x.Show(r.ErrorKg())+". The scale is blocked until a check passes.")
}

type materialsData struct {
	Materials []domain.Material
	Pager     web.Pager
	Q         string
}

func (h *handler) materials(c *web.Ctx) error {
	d := materialsData{Q: c.Query("q")}
	list, err := h.svc.Materials(d.Q, false)
	if err != nil {
		return err
	}
	d.Materials, d.Pager = web.Paginate(c, list, 25)
	return c.Render("materials", "Materials", d)
}

type editData struct {
	F     *web.Form
	Title string
	ID    int64
}

func (h *handler) edit(c *web.Ctx, page, thing string, f *web.Form, id int64, invalid bool) error {
	d := editData{F: f, Title: "Add " + thing, ID: id}
	if id != 0 {
		d.Title = "Edit " + thing
	}
	if invalid {
		return c.RenderInvalid(page, d.Title, d)
	}
	return c.Render(page, d.Title, d)
}

func (h *handler) pathMaterial(c *web.Ctx) (domain.Material, error) {
	if c.R.PathValue("id") == "" {
		return domain.Material{NeedLot: true}, nil
	}
	id, err := c.PathID()
	if err != nil {
		return domain.Material{}, err
	}
	return h.svc.Material(id)
}

func (h *handler) materialForm(c *web.Ctx) error {
	m, err := h.pathMaterial(c)
	if err != nil {
		return err
	}
	return h.edit(c, "material_form", "material", web.NewForm(map[string]string{"code": m.Code, "name": m.Name, "need_lot": web.Checked(m.NeedLot), "active": web.Checked(m.Active)}), m.ID, false)
}

func (h *handler) materialSave(c *web.Ctx) error {
	old, err := h.pathMaterial(c)
	if err != nil {
		return err
	}
	f := c.Form()
	m := domain.Material{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, true), NeedLot: f.Bool("need_lot"), Active: f.Bool("active")}
	m.ID = old.ID
	if f.OK() {
		err := h.svc.SaveMaterial(c.Actor(), m)
		if err == nil {
			return c.Redirect("/materials", "ok", "Material "+m.Code+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.edit(c, "material_form", "material", f, old.ID, true)
}

func (h *handler) importForm(c *web.Ctx) error {
	return c.Render("material_import", "Import materials", web.NewForm(nil))
}

func (h *handler) importSave(c *web.Ctx) error {
	f := c.Form()
	list := f.Get("text")
	if raw, err := c.Upload("file"); err == nil && len(raw) > 0 {
		list = string(raw)
	}
	if list == "" {
		f.Fail("text", "Choose a file or paste the list.")
	}
	if f.OK() {
		added, changed, err := h.svc.ImportMaterials(c.Actor(), list)
		if err == nil {
			return c.Redirect("/materials", "ok", fmt.Sprintf("%d materials added, %d changed.", added, changed))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("material_import", "Import materials", f)
}

func (h *handler) containers(c *web.Ctx) error {
	list, err := h.svc.Containers(false)
	if err != nil {
		return err
	}
	return c.Render("containers", "Containers", list)
}

func (h *handler) pathContainer(c *web.Ctx) (domain.Container, error) {
	if c.R.PathValue("id") == "" {
		return domain.Container{}, nil
	}
	id, err := c.PathID()
	if err != nil {
		return domain.Container{}, err
	}
	return h.svc.Container(id)
}

func (h *handler) containerForm(c *web.Ctx) error {
	x, err := h.pathContainer(c)
	if err != nil {
		return err
	}
	return h.edit(c, "container_form", "container", web.NewForm(map[string]string{"code": x.Code, "name": x.Name, "tare_kg": number(x.TareKg), "active": web.Checked(x.Active)}), x.ID, false)
}

func (h *handler) containerSave(c *web.Ctx) error {
	old, err := h.pathContainer(c)
	if err != nil {
		return err
	}
	f := c.Form()
	x := domain.Container{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 60, false), TareKg: f.Float("tare_kg", "Empty weight", 0.000001, 1e5, true), Active: f.Bool("active")}
	x.ID = old.ID
	if f.OK() {
		err := h.svc.SaveContainer(c.Actor(), x)
		if err == nil {
			return c.Redirect("/containers", "ok", "Container "+x.Code+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.edit(c, "container_form", "container", f, old.ID, true)
}
