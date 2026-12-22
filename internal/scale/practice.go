package scale

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Load is what lies on the practice scale.
type Load struct {
	Kg     float64
	Moving bool
	Over   bool
}

// Practice behaves like an indicator with a network port. It answers S, SI
// and P, and with the command C it sends a line four times a second until the
// connection ends.
type Practice struct {
	listener net.Listener
	mu       sync.Mutex
	load     Load
	clients  map[net.Conn]bool
	closed   bool
}

// StartPractice listens on this computer only.
func StartPractice(port int) (*Practice, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	p := &Practice{listener: ln, clients: map[net.Conn]bool{}}
	go p.accept()
	return p, nil
}

// Address is where the practice scale listens.
func (p *Practice) Address() string { return p.listener.Addr().String() }

// Set changes the load.
func (p *Practice) Set(l Load) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load = l
}

// Get returns the load.
func (p *Practice) Get() Load {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.load
}

// Close stops the practice scale.
func (p *Practice) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for c := range p.clients {
		_ = c.Close()
	}
	_ = p.listener.Close()
}

func (p *Practice) accept() {
	for {
		c, err := p.listener.Accept()
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			if err == nil {
				_ = c.Close()
			}
			return
		}
		if err != nil {
			p.mu.Unlock()
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if len(p.clients) >= 16 {
			p.mu.Unlock()
			_ = c.Close()
			continue
		}
		p.clients[c] = true
		p.mu.Unlock()
		go p.serve(c)
	}
}

// line writes the load as SICS, or in the comma format for the command P.
func (p *Practice) line(command string) string {
	l := p.Get()
	if command == "P" {
		switch {
		case l.Over:
			return "OL,GS,+9999.999kg\r\n"
		case l.Moving:
			return fmt.Sprintf("US,GS,%+09.3fkg\r\n", l.Kg)
		}
		return fmt.Sprintf("ST,GS,%+09.3fkg\r\n", l.Kg)
	}
	switch {
	case l.Over:
		return "S +\r\n"
	case l.Moving:
		return fmt.Sprintf("S D %10.3f kg\r\n", l.Kg)
	}
	return fmt.Sprintf("S S %10.3f kg\r\n", l.Kg)
}

func (p *Practice) serve(c net.Conn) {
	defer func() {
		_ = c.Close()
		p.mu.Lock()
		delete(p.clients, c)
		p.mu.Unlock()
	}()
	r := bufio.NewReaderSize(c, 64)
	for {
		if err := c.SetDeadline(time.Now().Add(5 * time.Minute)); err != nil {
			return
		}
		raw, err := r.ReadSlice('\n')
		if err != nil {
			return
		}
		command := strings.ToUpper(strings.TrimSpace(string(raw)))
		answer := "ES\r\n"
		switch command {
		case "S", "SI", "P":
			answer = p.line(command)
		case "C":
			for {
				if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					return
				}
				if _, err := c.Write([]byte(p.line("P"))); err != nil {
					return
				}
				time.Sleep(250 * time.Millisecond)
			}
		}
		if _, err := c.Write([]byte(answer)); err != nil {
			return
		}
	}
}
