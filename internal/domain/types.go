// Package domain records weights against production orders and decides whether
// a weight may be used at all.
package domain

import (
	"math"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/platform/store"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

// How the weights of a scale arrive.
const (
	LinkPoll   = "poll"   // the application asks for each weight
	LinkStream = "stream" // the scale sends by itself
	LinkPush   = "push"   // another program delivers weights through the API
)

// Settings of the site. There is one record.
type Settings struct {
	store.Meta
	PracticePort int     `json:"practice_port"` // 0 is off
	MinDivisions float64 `json:"min_divisions"` // scale divisions that must fit in the tolerance on one side
	AllowManual  bool    `json:"allow_manual"`  // supervisors may type a weight when a scale is down
}

// Scale is one weighing instrument. Weights are stored in kilograms; Unit is
// what the display shows.
type Scale struct {
	store.Meta
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	Area       string    `json:"area"`
	Unit       string    `json:"unit"`
	CapacityKg float64   `json:"capacity_kg"`
	DivisionKg float64   `json:"division_kg"` // smallest step of the display
	MinLoadKg  float64   `json:"min_load_kg"` // smallest net weight that may be recorded
	Link       string    `json:"link"`
	Format     string    `json:"format"`
	Host       string    `json:"host"`
	Port       int       `json:"port"`
	Command    string    `json:"command"`
	TimeoutMS  int       `json:"timeout_ms"`
	PollMS     int       `json:"poll_ms"`
	MaxAgeSec  int       `json:"max_age_sec"`  // a weight older than this is not recorded
	Steady     int       `json:"steady"`       // equal readings in a row that count as stable; 0 trusts the scale
	EmptyFirst bool      `json:"empty_first"`  // the scale must be empty between two records
	CheckHours int       `json:"check_hours"`  // time between test weight checks; 0 is no check
	TestKg     float64   `json:"test_kg"`      // nominal test weight
	TestTolKg  float64   `json:"test_tol_kg"`  // allowed difference
	Calibrated time.Time `json:"calibrated"`   // date on the last certificate
	CalDue     time.Time `json:"cal_due"`      // last day of validity; zero is not tracked
	Active     bool      `json:"active"`       //
	TareKg     float64   `json:"tare_kg"`      // container weighed on this scale
	TareAt     time.Time `json:"tare_at"`      //
	TareBy     string    `json:"tare_by"`      //
	LastCheck  time.Time `json:"last_check"`   //
	CheckOK    bool      `json:"check_passed"` // result of the last check
}

// Label is the code and name together.
func (s Scale) Label() string { return strings.TrimSpace(s.Code + " " + s.Name) }

// Show writes a weight in the unit and with the decimals of the display.
func (s Scale) Show(kg float64) string {
	step := scale.FromKg(s.DivisionKg, s.Unit)
	decimals := 0
	for d := step; decimals < 6 && math.Abs(d-math.Round(d)) > 1e-6; decimals++ {
		d *= 10
	}
	return strconv.FormatFloat(scale.FromKg(kg, s.Unit)+0, 'f', decimals, 64) + " " + s.Unit
}

// Capacity is the largest load in the display unit.
func (s Scale) Capacity() string { return s.Show(s.CapacityKg) }

// Division is the smallest step in the display unit.
func (s Scale) Division() string { return s.Show(s.DivisionKg) }

// Block says why the scale may not be used for records now, or "".
func (s Scale) Block(now time.Time) string {
	switch {
	case !s.Active:
		return "The scale is not in use."
	case !s.CalDue.IsZero() && !now.Before(s.CalDue.Local().AddDate(0, 0, 1)):
		return "The calibration ended on " + s.CalDue.Local().Format("2 Jan 2006") + "."
	case s.CheckHours == 0:
		return ""
	case s.LastCheck.IsZero():
		return "The scale was never checked with a test weight."
	case !s.CheckOK:
		return "The last check with a test weight failed."
	case now.Sub(s.LastCheck) > time.Duration(s.CheckHours)*time.Hour:
		return "The check with a test weight is due."
	}
	return ""
}

// Check is one comparison with a test weight.
type Check struct {
	store.Meta
	ScaleID   int64   `json:"scale_id"`
	NominalKg float64 `json:"nominal_kg"`
	ReadingKg float64 `json:"reading_kg"`
	TolKg     float64 `json:"tol_kg"`
	Passed    bool    `json:"passed"`
	By        string  `json:"by"`
	Note      string  `json:"note"`
}

// ErrorKg is the difference between display and test weight.
func (c Check) ErrorKg() float64 { return roundKg(c.ReadingKg - c.NominalKg) }

// Material is something that is weighed into a batch.
type Material struct {
	store.Meta
	Code    string `json:"code"`
	Name    string `json:"name"`
	NeedLot bool   `json:"need_lot"`
	Active  bool   `json:"active"`
}

// Label is the code and name together.
func (m Material) Label() string { return m.Code + " " + m.Name }

// Container is a vessel with a known empty weight.
type Container struct {
	store.Meta
	Code   string    `json:"code"`
	Name   string    `json:"name"`
	TareKg float64   `json:"tare_kg"`
	SetAt  time.Time `json:"set_at"` // when the empty weight was entered
	Active bool      `json:"active"`
}

// Label is the code and name together.
func (c Container) Label() string { return strings.TrimSpace(c.Code + " " + c.Name) }

// Recipe describes how a product is made in one batch size. A new version is
// a new record; orders keep a copy of the lines.
type Recipe struct {
	store.Meta
	Product  string       `json:"product"`
	Name     string       `json:"name"`
	Revision int          `json:"revision"`
	BatchKg  float64      `json:"batch_kg"` // amount that the quantities below make
	Lines    []RecipeLine `json:"lines"`    // replaced whole
	Active   bool         `json:"active"`
}

// Label is the product with its name and version.
func (r Recipe) Label() string { return r.Product + " " + r.Name + " v" + strconv.Itoa(r.Revision) }

// RecipeLine is one ingredient.
type RecipeLine struct {
	MaterialID int64   `json:"material_id"`
	Qty        float64 `json:"qty"` // in Unit
	Unit       string  `json:"unit"`
	Minus      float64 `json:"minus"` // percent below the quantity
	Plus       float64 `json:"plus"`  // percent above the quantity
}

// Order states.
//
//	open -> weighing -> weighed -> closed -> weighing or weighed (reopened)
//	open -> cancelled
const (
	Open      = "open"
	Weighing  = "weighing"
	Weighed   = "weighed"
	Closed    = "closed"
	Cancelled = "cancelled"
)

// Order is one batch to make.
type Order struct {
	store.Meta
	Number   string    `json:"number"`
	RecipeID int64     `json:"recipe_id"`
	Product  string    `json:"product"`
	Name     string    `json:"name"`
	BatchKg  float64   `json:"batch_kg"`
	DueOn    time.Time `json:"due_on"`
	Status   string    `json:"status"`
	ClosedAt time.Time `json:"closed_at"`
	ClosedBy string    `json:"closed_by"`
	Note     string    `json:"note"`
}

// Label is the number and product together.
func (o Order) Label() string { return o.Number + " " + o.Product + " " + o.Name }

// Running reports whether weights can be recorded.
func (o Order) Running() bool {
	return o.Status == Open || o.Status == Weighing || o.Status == Weighed
}

// Line is one ingredient of an order with its limits in kilograms.
type Line struct {
	store.Meta
	OrderID    int64   `json:"order_id"`
	Pos        int     `json:"pos"`
	MaterialID int64   `json:"material_id"`
	TargetKg   float64 `json:"target_kg"`
	LowKg      float64 `json:"low_kg"`
	HighKg     float64 `json:"high_kg"`
	Unit       string  `json:"unit"`
	AcceptedBy string  `json:"accepted_by"` // who allowed a total outside the limits
	Reason     string  `json:"reason"`
}

// Show writes a weight in the unit of the line.
func (l Line) Show(kg float64) string {
	return strconv.FormatFloat(math.Round(scale.FromKg(kg, l.Unit)*1e4)/1e4+0, 'f', -1, 64) + " " + l.Unit
}

// Where the tare of a record came from.
const (
	TareNone      = "none"
	TareContainer = "container"
	TareScale     = "scale"
	TareIndicator = "indicator"
)

// Weight is one recorded weight. It is never changed; a wrong one is made
// void with a reason.
type Weight struct {
	store.Meta
	OrderID     int64     `json:"order_id"`
	LineID      int64     `json:"line_id"` // 0 is a finished product
	ScaleID     int64     `json:"scale_id"`
	GrossKg     float64   `json:"gross_kg"`
	TareKg      float64   `json:"tare_kg"`
	NetKg       float64   `json:"net_kg"`
	TareFrom    string    `json:"tare_from"`
	ContainerID int64     `json:"container_id"`
	Lot         string    `json:"lot"` // lot of the material, or number of the finished container
	Raw         string    `json:"raw"` // text of the scale
	ReadAt      time.Time `json:"read_at"`
	Manual      bool      `json:"manual"`
	By          string    `json:"by"`
	Note        string    `json:"note"`
	VoidBy      string    `json:"void_by"`
	VoidAt      time.Time `json:"void_at"`
	VoidReason  string    `json:"void_reason"`
}

// Valid reports whether the record counts.
func (w Weight) Valid() bool { return w.VoidAt.IsZero() }

// roundKg keeps milligrams and removes noise of floating point sums.
func roundKg(v float64) float64 { return math.Round(v*1e6)/1e6 + 0 }

const tiny = 5e-7 // half a milligram, below any rounding

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }
