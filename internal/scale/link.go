package scale

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

const maxLine = 256

// Link is one connection to an indicator. It is safe for concurrent use: a
// device server often allows a single connection, so the page and the
// background reader share it.
type Link struct {
	Address string
	Format  string
	Unit    string
	Command string // sent before each reading, or once when Stream is set
	Stream  bool   // the scale sends by itself
	Timeout time.Duration

	mu     sync.Mutex
	conn   net.Conn
	reader *bufio.Reader
	closed bool
}

func (l *Link) open() error {
	if l.closed {
		return fmt.Errorf("the connection was ended")
	}
	if l.conn != nil {
		return nil
	}
	c, err := net.DialTimeout("tcp", l.Address, l.Timeout)
	if err != nil {
		return fmt.Errorf("no connection to %s", l.Address)
	}
	l.conn, l.reader = c, bufio.NewReaderSize(c, maxLine)
	if l.Stream && l.Command != "" {
		_ = c.SetWriteDeadline(time.Now().Add(l.Timeout))
		if _, err := c.Write([]byte(l.Command + "\r\n")); err != nil {
			l.drop()
			return fmt.Errorf("the connection to %s broke", l.Address)
		}
	}
	return nil
}

func (l *Link) drop() {
	if l.conn != nil {
		_ = l.conn.Close()
		l.conn, l.reader = nil, nil
	}
}

// Read returns the next weight. After an error on the line the connection is
// opened again at the next call.
func (l *Link) Read() (Reading, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.open(); err != nil {
		return Reading{}, err
	}
	if err := l.conn.SetDeadline(time.Now().Add(l.Timeout)); err != nil {
		l.drop()
		return Reading{}, err
	}
	if l.Command != "" && !l.Stream {
		// Whatever arrived before the question is an answer to nobody.
		_, _ = l.reader.Discard(l.reader.Buffered())
		if _, err := l.conn.Write([]byte(l.Command + "\r\n")); err != nil {
			l.drop()
			return Reading{}, fmt.Errorf("the connection to %s broke", l.Address)
		}
	}
	for tries := 0; tries < 5; tries++ {
		line, err := l.reader.ReadString('\n')
		if err != nil {
			l.drop()
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return Reading{}, fmt.Errorf("the scale sent nothing for %v", l.Timeout)
			}
			return Reading{}, fmt.Errorf("the connection to %s broke", l.Address)
		}
		if len(line) > maxLine {
			l.drop()
			return Reading{}, fmt.Errorf("the scale sends lines that are too long")
		}
		if strings.TrimSpace(line) != "" { // some indicators end a line with CR LF CR LF
			return Parse(l.Format, line, l.Unit)
		}
	}
	return Reading{}, fmt.Errorf("the scale sends empty lines only")
}

// Close ends the connection for good, after a reading that is under way.
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	l.drop()
	l.mu.Unlock()
}
