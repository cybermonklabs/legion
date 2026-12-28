package shim

import (
	"log"
	"net"
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

type outbox struct {
	mu      sync.Mutex
	conn    net.Conn
	w       *shimwire.Writer
	backlog [][][]byte
	dropped bool
	log     *log.Logger
	kept    int
}

func (o *outbox) send(frames ...[][]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, frame := range frames {
		if len(frame) > 0 {
			o.write(frame)
		}
	}
}

func (o *outbox) write(frame [][]byte) {
	if o.w != nil {
		if writeLines(o.w, frame) == nil {
			return
		}
		_ = o.conn.Close()
		o.conn, o.w = nil, nil
	}
	o.backlog = append(o.backlog, frame)
	o.kept += len(frame)
	o.trim()
}

func (o *outbox) trim() {
	for o.kept > backlogLimit && len(o.backlog) > 1 {
		o.dropOldest()
		if !o.dropped {
			o.dropped = true
			o.log.Printf("[worker-shim] the oldest frames beyond the newest %d lines that wait for the daemon are dropped", backlogLimit)
		}
	}
}

func (o *outbox) dropOldest() {
	o.kept -= len(o.backlog[0])
	o.backlog[0] = nil
	o.backlog = o.backlog[1:]
}

func writeLines(w *shimwire.Writer, lines [][]byte) error {
	for _, line := range lines {
		if err := w.WriteLine(line); err != nil {
			return err
		}
	}
	return nil
}

func (o *outbox) attach(conn net.Conn, w *shimwire.Writer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for len(o.backlog) > 0 {
		if writeLines(w, o.backlog[0]) != nil {
			_ = conn.Close()
			return
		}
		o.dropOldest()
	}
	o.backlog = nil
	o.conn, o.w = conn, w
}

func (o *outbox) detach(conn net.Conn) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.conn == conn {
		o.conn, o.w = nil, nil
	}
}
