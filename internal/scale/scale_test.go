package scale

import (
	"math"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	cases := []struct {
		format, line string
		kg           float64
		stable, net  bool
		over         bool
	}{
		{SICS, "S S     100.00 g\r\n", 0.1, true, false, false},
		{SICS, "S D    -12.5 kg", -12.5, false, false, false},
		{SICS, "S +", 0, false, false, true},
		{Comma, "ST,GS,+0012.345kg\r\n", 12.345, true, false, false},
		{Comma, "US,NT,-  0.250 kg", -0.25, false, true, false},
		{Comma, "ST,+00123.45  g", 0.12345, true, false, false},
		{Comma, "OL,GS,+9999", 0, false, false, true},
		{Comma, "ST,GS,  1,25 kg", 1.25, true, false, false},
		{Plain, "  \x0212.5\x03", 12.5, true, false, false},
		{Plain, "10 lb ?", 4.5359237, false, false, false},
	}
	for _, c := range cases {
		r, err := Parse(c.format, c.line, "kg")
		if err != nil || math.Abs(r.Kg-c.kg) > 1e-9 || r.Stable != c.stable || r.Net != c.net || r.Over != c.over {
			t.Errorf("%q: %+v %v", c.line, r, err)
		}
	}
	for _, bad := range [][2]string{{SICS, "S I"}, {SICS, "ES"}, {SICS, "S S"}, {Comma, "XX,1"}, {Comma, "ST,GS"}, {Comma, "ST,TR,+1 kg"}, {Plain, "abc"}, {Plain, "5 stone"}, {"other", "5"}, {Plain, " "}} {
		if r, err := Parse(bad[0], bad[1], "kg"); err == nil {
			t.Errorf("%q accepted: %+v", bad[1], r)
		}
	}
}

func TestLink(t *testing.T) {
	p, err := StartPractice(0)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.Set(Load{Kg: 7.5})
	for _, x := range [][2]string{{SICS, "SI"}, {Comma, "P"}} {
		l := &Link{Address: p.Address(), Format: x[0], Unit: "kg", Command: x[1], Timeout: time.Second}
		for i := 0; i < 3; i++ {
			if r, err := l.Read(); err != nil || r.Kg != 7.5 || !r.Stable {
				t.Error(r, err)
			}
		}
		l.Close()
		if _, err := l.Read(); err == nil {
			t.Error("a closed link still reads")
		}
	}
	s := &Link{Address: p.Address(), Format: Comma, Unit: "kg", Command: "C", Stream: true, Timeout: time.Second}
	defer s.Close()
	for i := 0; i < 3; i++ {
		if r, err := s.Read(); err != nil || r.Kg != 7.5 {
			t.Error(r, err)
		}
	}
	p.Set(Load{Kg: 1, Moving: true})
	l := &Link{Address: p.Address(), Format: SICS, Unit: "kg", Command: "S", Timeout: time.Second}
	defer l.Close()
	if r, err := l.Read(); err != nil || r.Stable {
		t.Error(r, err)
	}
	l2 := &Link{Address: p.Address(), Format: SICS, Unit: "kg", Command: "NONSENSE", Timeout: time.Second}
	defer l2.Close()
	if _, err := l2.Read(); err == nil {
		t.Error("an error answer was accepted")
	}
}
