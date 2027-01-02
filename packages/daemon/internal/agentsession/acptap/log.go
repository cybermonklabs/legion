package acptap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
	"unicode/utf8"
)

type tap struct {
	start time.Time

	mu     sync.Mutex
	log    *os.File
	buf    bytes.Buffer
	closed bool
	logErr error

	injMu   sync.Mutex
	injects []*pendingInject
}

func (t *tap) now() int64 { return time.Since(t.start).Nanoseconds() }

func (t *tap) logLine(at int64, dir string, line []byte) {
	r := Record{TNs: at, Dir: dir}
	if utf8.Valid(line) && json.Valid(line) {
		r.Frame = line
	} else {
		r.Bad = line
	}
	t.write(r, false)
}

func (t *tap) write(r Record, last bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = last
	t.buf.Reset()
	enc := json.NewEncoder(&t.buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(r)
	if err == nil {
		_, err = t.log.Write(t.buf.Bytes())
	}
	if err != nil && t.logErr == nil {
		t.logErr = fmt.Errorf("write the log: %w", err)
	}
}
