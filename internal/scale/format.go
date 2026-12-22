// Package scale reads the text that weighing indicators send and talks to
// them over TCP, directly or through a serial device server.
package scale

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Formats of the text lines.
const (
	SICS  = "sics"  // "S S     100.00 g", as answered to S and SI
	Comma = "comma" // "ST,GS,+0012.345kg"
	Plain = "plain" // "12.345 kg", a question mark means motion
)

// Reading is one weight as the indicator showed it.
type Reading struct {
	Value  float64 // in Unit
	Unit   string
	Kg     float64
	Stable bool
	Net    bool   // the indicator says that it already subtracted a tare
	Over   bool   // above the capacity
	Under  bool   // below zero by more than the scale can show
	Raw    string // the line as received
}

// kilograms per unit; the pound and the ounce are exact by definition.
var kilograms = map[string]float64{"kg": 1, "g": 0.001, "mg": 0.000001, "t": 1000, "lb": 0.45359237, "oz": 0.028349523125}

// ToKg converts a value; ok is false for an unknown unit.
func ToKg(v float64, unit string) (float64, bool) {
	f, ok := kilograms[strings.ToLower(unit)]
	return v * f, ok
}

// FromKg converts kilograms into a unit.
func FromKg(kg float64, unit string) float64 {
	if f, ok := kilograms[strings.ToLower(unit)]; ok {
		return kg / f
	}
	return kg
}

var reWeight = regexp.MustCompile(`([+-]?)\s*(\d+(?:[.,]\d+)?|[.,]\d+)\s*([A-Za-z]*)`)

// weight finds the number and the unit in a piece of text. fallback is used
// when the text names no unit.
func weight(text, fallback string) (Reading, error) {
	m := reWeight.FindStringSubmatch(text)
	if m == nil {
		return Reading{}, fmt.Errorf("there is no number in %q", clip(text))
	}
	v, err := strconv.ParseFloat(strings.Replace(m[2], ",", ".", 1), 64)
	if err != nil {
		return Reading{}, fmt.Errorf("%q is not a number", m[2])
	}
	if m[1] == "-" {
		v = -v
	}
	r := Reading{Value: v, Unit: strings.ToLower(m[3])}
	if r.Unit == "" {
		r.Unit = fallback
	}
	kg, ok := ToKg(v, r.Unit)
	if !ok {
		return Reading{}, fmt.Errorf("the unit %q is not known", m[3])
	}
	r.Kg = kg
	return r, nil
}

// Parse reads one line. unit is the unit of the scale, for lines without one.
func Parse(format, line, unit string) (Reading, error) {
	raw := strings.TrimSpace(strings.Trim(line, "\x02\x03\r\n"))
	if raw == "" {
		return Reading{}, fmt.Errorf("the line is empty")
	}
	var (
		r   Reading
		err error
	)
	switch format {
	case SICS:
		r, err = parseSICS(raw, unit)
	case Comma:
		r, err = parseComma(raw, unit)
	case Plain:
		if r, err = weight(raw, unit); err == nil {
			r.Stable = !strings.Contains(raw, "?")
		}
	default:
		err = fmt.Errorf("the format %q is not known", format)
	}
	r.Raw = raw
	return r, err
}

// parseSICS reads "S S value unit" (stable), "S D value unit" (moving),
// "S +" (overload), "S -" (underload) and "S I" (cannot answer now).
func parseSICS(raw, unit string) (Reading, error) {
	f := strings.Fields(raw)
	if len(f) < 2 || (f[0] != "S" && f[0] != "SI") {
		if len(f) == 1 && (f[0] == "ES" || f[0] == "EL" || f[0] == "ET") {
			return Reading{}, fmt.Errorf("the scale did not understand the command (%s)", f[0])
		}
		return Reading{}, fmt.Errorf("%q is not a weight in SICS format", clip(raw))
	}
	switch f[1] {
	case "+":
		return Reading{Over: true, Unit: unit}, nil
	case "-":
		return Reading{Under: true, Unit: unit}, nil
	case "I":
		return Reading{}, fmt.Errorf("the scale is busy")
	case "S", "D":
		if len(f) < 3 {
			break
		}
		r, err := weight(strings.Join(f[2:], " "), unit)
		r.Stable = f[1] == "S"
		return r, err
	}
	return Reading{}, fmt.Errorf("%q is not a weight in SICS format", clip(raw))
}

// parseComma reads "ST,GS,+0012.345kg": ST stable, US moving, OL overload;
// GS gross, NT net. The second part may be missing.
func parseComma(raw, unit string) (Reading, error) {
	parts := strings.SplitN(raw, ",", 3)
	state := strings.ToUpper(strings.TrimSpace(parts[0]))
	if state == "OL" {
		return Reading{Over: true, Unit: unit}, nil
	}
	if len(parts) < 2 || (state != "ST" && state != "US") {
		return Reading{}, fmt.Errorf("%q does not start with ST, US or OL", clip(raw))
	}
	mode := strings.ToUpper(strings.TrimSpace(parts[1]))
	text := strings.Join(parts[1:], ",")
	if mode == "GS" || mode == "NT" || mode == "TR" {
		if len(parts) < 3 {
			return Reading{}, fmt.Errorf("%q has no weight", clip(raw))
		}
		text = parts[2]
	}
	if mode == "TR" {
		return Reading{}, fmt.Errorf("the line holds a tare, not a weight")
	}
	r, err := weight(text, unit)
	r.Stable, r.Net = state == "ST", mode == "NT"
	return r, err
}

func clip(s string) string {
	if len(s) > 40 {
		return s[:40]
	}
	return s
}
