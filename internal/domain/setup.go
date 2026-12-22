package domain

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"zenvosoft.com/weighing-scale-integration-app/internal/platform/audit"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/fault"
	"zenvosoft.com/weighing-scale-integration-app/internal/platform/store"
	"zenvosoft.com/weighing-scale-integration-app/internal/scale"
)

// Service is the entry point to all operations.
type Service struct {
	db         *store.DB
	log        *audit.Log
	settings   *store.Table[Settings, *Settings]
	scales     *store.Table[Scale, *Scale]
	checks     *store.Table[Check, *Check]
	materials  *store.Table[Material, *Material]
	containers *store.Table[Container, *Container]
	recipes    *store.Table[Recipe, *Recipe]
	orders     *store.Table[Order, *Order]
	lines      *store.Table[Line, *Line]
	weights    *store.Table[Weight, *Weight]

	recording sync.Mutex // one weight is recorded at a time

	mu       sync.Mutex // guards the fields below
	root     context.Context
	feeds    map[int64]*feed
	practice *scale.Practice
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log,
		settings:   store.NewTable[Settings](db, "settings"),
		scales:     store.NewTable[Scale](db, "scales"),
		checks:     store.NewTable[Check](db, "checks"),
		materials:  store.NewTable[Material](db, "materials"),
		containers: store.NewTable[Container](db, "containers"),
		recipes:    store.NewTable[Recipe](db, "recipes"),
		orders:     store.NewTable[Order](db, "orders"),
		lines:      store.NewTable[Line](db, "order_lines"),
		weights:    store.NewTable[Weight](db, "weights"),
		feeds:      map[int64]*feed{},
	}
}

func (s *Service) config(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil); ok {
		return v
	}
	return Settings{MinDivisions: 1, AllowManual: true}
}

// Settings returns the settings of the site.
func (s *Service) Settings() (Settings, error) {
	var v Settings
	err := s.db.View(func(tx *store.Tx) error { v = s.config(tx); return nil })
	return v, err
}

// SaveSettings changes the settings and restarts the practice scale when its
// port is new.
func (s *Service) SaveSettings(actor string, v Settings) error {
	old, err := s.Settings()
	if err != nil {
		return err
	}
	if v.PracticePort != old.PracticePort {
		if err := s.startPractice(v.PracticePort); err != nil {
			return fault.Invalid("practice_port", "The practice scale cannot use port %d: it is taken.", v.PracticePort)
		}
	}
	return s.db.Update(func(tx *store.Tx) error {
		v.Meta = s.config(tx).Meta
		var err error
		if v.ID == 0 {
			err = s.settings.Insert(tx, &v)
		} else {
			err = s.settings.Update(tx, &v)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "settings", v.ID, fmt.Sprintf("practice port %d, divisions in tolerance %g, typed weights %v", v.PracticePort, v.MinDivisions, v.AllowManual))
	})
}

// SaveScale adds or changes a scale and connects it again.
func (s *Service) SaveScale(actor string, v Scale) (int64, error) {
	if strings.ContainsAny(v.Code, " /?#%") {
		return 0, fault.Invalid("code", "The code must not contain spaces or / ? # %%, because programs use it in web addresses.")
	}
	switch {
	case v.DivisionKg <= 0:
		return 0, fault.Invalid("division", "The division must be more than zero.")
	case v.CapacityKg < v.DivisionKg*10:
		return 0, fault.Invalid("capacity", "The capacity must be at least ten divisions.")
	case v.MinLoadKg > v.CapacityKg:
		return 0, fault.Invalid("min_load", "The smallest load is above the capacity.")
	case v.TestKg > v.CapacityKg:
		return 0, fault.Invalid("test", "The test weight is above the capacity.")
	case v.CheckHours > 0 && v.TestKg <= 0:
		return 0, fault.Invalid("test", "Enter the test weight for the regular check.")
	case v.TestKg > 0 && v.TestTolKg < v.DivisionKg-tiny:
		return 0, fault.Invalid("test_tol", "The allowed difference must be at least one division.")
	case !v.CalDue.IsZero() && !v.Calibrated.IsZero() && v.CalDue.Before(v.Calibrated):
		return 0, fault.Invalid("cal_due", "The calibration ends before it was made.")
	}
	if v.Link != LinkPush {
		if v.Host == "" || strings.ContainsAny(v.Host, " /:@") {
			return 0, fault.Invalid("host", "Enter the address of the scale or its device server as a name or IPv4 address, without port.")
		}
		if v.Port == 0 {
			return 0, fault.Invalid("port", "Enter the port.")
		}
	}
	if v.Link == LinkPoll && v.Command == "" {
		return 0, fault.Invalid("command", "Enter the command that asks the scale for its weight, for example SI.")
	}
	for _, c := range v.Command {
		if c < 32 || c > 126 {
			return 0, fault.Invalid("command", "The command has printable characters only; the line end is added.")
		}
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.scales.First(tx, func(x Scale) bool { return x.ID != v.ID && same(x.Code, v.Code) }); dup {
			return fault.Invalid("code", "Scale %s already exists.", v.Code)
		}
		if v.ID == 0 {
			v.Active = true
			if err := s.scales.Insert(tx, &v); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "added", "scale", v.ID, v.Label())
		}
		old, err := s.scales.Get(tx, v.ID)
		if err != nil {
			return err
		}
		v.Meta, v.TareKg, v.TareAt, v.TareBy, v.LastCheck, v.CheckOK = old.Meta, old.TareKg, old.TareAt, old.TareBy, old.LastCheck, old.CheckOK
		if v.TestKg != old.TestKg || v.TestTolKg != old.TestTolKg || v.DivisionKg != old.DivisionKg {
			v.LastCheck, v.CheckOK = time.Time{}, false // the old check says nothing about the new limits
		}
		if err := s.scales.Update(tx, &v); err != nil {
			return err
		}
		detail := v.Label()
		if !v.CalDue.Equal(old.CalDue) && !v.CalDue.IsZero() {
			detail += ", calibration valid until " + v.CalDue.Local().Format("2 Jan 2006")
		}
		return s.log.Add(tx, actor, "changed", "scale", v.ID, detail)
	})
	if err == nil {
		s.connect(v)
	}
	return v.ID, err
}

// Scale returns one scale.
func (s *Service) Scale(id int64) (Scale, error) {
	var v Scale
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		v, err = s.scales.Get(tx, id)
		return err
	})
	return v, err
}

// Scales lists the scales by code.
func (s *Service) Scales(activeOnly bool) ([]Scale, error) {
	var out []Scale
	err := s.db.View(func(tx *store.Tx) error {
		out = s.scales.List(tx, func(x Scale) bool { return x.Active || !activeOnly })
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// ScaleView is everything on a scale page.
type ScaleView struct {
	Scale   Scale
	Live    Live
	Block   string
	Checks  []Check // newest first
	History []audit.Entry
}

// ScaleDetail loads one scale.
func (s *Service) ScaleDetail(id int64) (ScaleView, error) {
	v := ScaleView{Live: s.Live(id)}
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Scale, err = s.scales.Get(tx, id); err != nil {
			return err
		}
		v.Block = v.Scale.Block(time.Now())
		list := s.checks.List(tx, func(c Check) bool { return c.ScaleID == id })
		for i := len(list) - 1; i >= 0 && len(v.Checks) < 30; i-- {
			v.Checks = append(v.Checks, list[i])
		}
		v.History = s.log.For(tx, "scale", id)
		return nil
	})
	return v, err
}

// SaveMaterial adds or changes a material.
func (s *Service) SaveMaterial(actor string, v Material) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.materials.First(tx, func(x Material) bool { return x.ID != v.ID && same(x.Code, v.Code) }); dup {
			return fault.Invalid("code", "Material %s already exists.", v.Code)
		}
		if v.ID == 0 {
			v.Active = true
			if err := s.materials.Insert(tx, &v); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "added", "material", v.ID, v.Label())
		}
		old, err := s.materials.Get(tx, v.ID)
		if err != nil {
			return err
		}
		v.Meta = old.Meta
		if err := s.materials.Update(tx, &v); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "material", v.ID, v.Label())
	})
}

// Material returns one material.
func (s *Service) Material(id int64) (Material, error) {
	var v Material
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		v, err = s.materials.Get(tx, id)
		return err
	})
	return v, err
}

// Materials lists materials by code.
func (s *Service) Materials(search string, activeOnly bool) ([]Material, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	var out []Material
	err := s.db.View(func(tx *store.Tx) error {
		out = s.materials.List(tx, func(m Material) bool {
			return (m.Active || !activeOnly) && strings.Contains(strings.ToLower(m.Label()), search)
		})
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// SaveContainer adds or changes a container.
func (s *Service) SaveContainer(actor string, v Container) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.containers.First(tx, func(x Container) bool { return x.ID != v.ID && same(x.Code, v.Code) }); dup {
			return fault.Invalid("code", "Container %s already exists.", v.Code)
		}
		v.SetAt = time.Now().UTC()
		if v.ID == 0 {
			v.Active = true
			if err := s.containers.Insert(tx, &v); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "added", "container", v.ID, fmt.Sprintf("%s, empty %g kg", v.Label(), v.TareKg))
		}
		old, err := s.containers.Get(tx, v.ID)
		if err != nil {
			return err
		}
		v.Meta = old.Meta
		if v.TareKg == old.TareKg {
			v.SetAt = old.SetAt
		}
		if err := s.containers.Update(tx, &v); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "container", v.ID, fmt.Sprintf("%s, empty %g kg, before %g kg", v.Label(), v.TareKg, old.TareKg))
	})
}

// Container returns one container.
func (s *Service) Container(id int64) (Container, error) {
	var v Container
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		v, err = s.containers.Get(tx, id)
		return err
	})
	return v, err
}

// Containers lists containers by code.
func (s *Service) Containers(activeOnly bool) ([]Container, error) {
	var out []Container
	err := s.db.View(func(tx *store.Tx) error {
		out = s.containers.List(tx, func(x Container) bool { return x.Active || !activeOnly })
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// SaveRecipe stores a recipe. A change makes a new version and retires the
// one before it, so that old orders can be explained.
func (s *Service) SaveRecipe(actor string, v Recipe) (int64, error) {
	if v.BatchKg <= 0 {
		return 0, fault.Invalid("batch_kg", "The batch size must be more than zero.")
	}
	if len(v.Lines) == 0 {
		return 0, fault.Invalid("lines", "Enter at least one ingredient.")
	}
	seen := map[int64]bool{}
	for i, l := range v.Lines {
		kg, ok := scale.ToKg(l.Qty, l.Unit)
		switch {
		case !ok || (l.Unit != "kg" && l.Unit != "g"):
			return 0, fault.Invalid("lines", "Line %d: the unit is kg or g.", i+1)
		case kg < 1e-6 || kg > 1e6:
			return 0, fault.Invalid("lines", "Line %d: the quantity must be between 0.001 g and 1000 t.", i+1)
		case l.Minus < 0 || l.Minus > 50 || l.Plus < 0 || l.Plus > 50:
			return 0, fault.Invalid("lines", "Line %d: the tolerances are between 0 and 50 percent.", i+1)
		case l.Minus+l.Plus == 0:
			return 0, fault.Invalid("lines", "Line %d: a tolerance of zero can never be met. Enter what is allowed.", i+1)
		case seen[l.MaterialID]:
			return 0, fault.Invalid("lines", "Line %d repeats a material. Add the quantities together.", i+1)
		}
		seen[l.MaterialID] = true
	}
	err := s.db.Update(func(tx *store.Tx) error {
		for i, l := range v.Lines {
			if m, err := s.materials.Get(tx, l.MaterialID); err != nil || !m.Active {
				return fault.Invalid("lines", "Line %d: the material is not in use.", i+1)
			}
		}
		before := s.recipes.List(tx, func(r Recipe) bool { return same(r.Product, v.Product) })
		if v.ID != 0 {
			old, err := s.recipes.Get(tx, v.ID)
			if err != nil {
				return err
			}
			if !old.Active {
				return fault.Invalid("", "This version is not the current one.")
			}
			v.Product = old.Product
		} else {
			for _, r := range before {
				if r.Active {
					return fault.Invalid("product", "There is already a recipe for %s. Change that one.", r.Product)
				}
			}
		}
		v.Revision = 1
		for _, r := range before {
			v.Revision = max(v.Revision, r.Revision+1)
			if r.Active {
				r.Active = false
				if err := s.recipes.Update(tx, &r); err != nil {
					return err
				}
			}
		}
		v.Meta, v.Active = store.Meta{}, true
		if err := s.recipes.Insert(tx, &v); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "saved", "recipe", v.ID, fmt.Sprintf("%s, %d ingredients for %g kg", v.Label(), len(v.Lines), v.BatchKg))
	})
	return v.ID, err
}

// RetireRecipe takes the current version out of use without a new one.
func (s *Service) RetireRecipe(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		r, err := s.recipes.Get(tx, id)
		if err != nil {
			return err
		}
		if !r.Active {
			return fault.Invalid("", "This version is not in use.")
		}
		r.Active = false
		if err := s.recipes.Update(tx, &r); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "retired", "recipe", id, r.Label())
	})
}

// RecipeRow is an ingredient with its material.
type RecipeRow struct {
	RecipeLine
	Material Material
}

// RecipeView is everything on a recipe page.
type RecipeView struct {
	Recipe   Recipe
	Rows     []RecipeRow
	SumKg    float64
	Versions []Recipe
	History  []audit.Entry
}

// Recipe loads one version.
func (s *Service) Recipe(id int64) (RecipeView, error) {
	var v RecipeView
	err := s.db.View(func(tx *store.Tx) error {
		r, err := s.recipes.Get(tx, id)
		if err != nil {
			return err
		}
		v.Recipe = r
		for _, l := range r.Lines {
			m, err := s.materials.Get(tx, l.MaterialID)
			if err != nil {
				return err
			}
			kg, _ := scale.ToKg(l.Qty, l.Unit)
			v.SumKg += kg
			v.Rows = append(v.Rows, RecipeRow{l, m})
		}
		v.SumKg = roundKg(v.SumKg)
		v.Versions = s.recipes.List(tx, func(x Recipe) bool { return same(x.Product, r.Product) })
		v.History = s.log.For(tx, "recipe", id)
		return nil
	})
	return v, err
}

// Recipes lists the current versions by product, or all versions.
func (s *Service) Recipes(activeOnly bool) ([]Recipe, error) {
	var out []Recipe
	err := s.db.View(func(tx *store.Tx) error {
		out = s.recipes.List(tx, func(r Recipe) bool { return r.Active || !activeOnly })
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool {
		if !same(out[i].Product, out[j].Product) {
			return strings.ToLower(out[i].Product) < strings.ToLower(out[j].Product)
		}
		return out[i].Revision > out[j].Revision
	})
	return out, err
}
