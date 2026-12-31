package shim

import (
	"log"
	"net"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type outbox struct {
	mu      sync.Mutex
	conn    net.Conn
	w       *shimwire.Writer
	backlog []queued
	dropped bool
	log     *log.Logger
	kept    int
	unacked []queued
}

type queued struct {
	lines   [][]byte
	turnEnd uint64
}

func (o *outbox) send(frames ...[][]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sendFrames(frames)
}

func (o *outbox) sendTurnStart(frames ...[][]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.unacked = nil
	o.sendFrames(frames)
}

func (o *outbox) sendTurnEnd(turnEnd uint64, end []byte, frames ...[][]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.write(queued{lines: [][]byte{end}, turnEnd: turnEnd})
	o.sendFrames(frames)
}

func (o *outbox) sendFrames(frames [][][]byte) {
	for _, frame := range frames {
		if len(frame) > 0 {
			o.write(queued{lines: frame})
		}
	}
}

func (o *outbox) write(frame queued) {
	if o.w != nil {
		if writeLines(o.w, frame.lines) == nil {
			o.wrote(frame)
			return
		}
		_ = o.conn.Close()
		o.conn, o.w = nil, nil
	}
	o.backlog = append(o.backlog, frame)
	o.kept += len(frame.lines)
	o.trim()
}

func (o *outbox) wrote(frame queued) {
	if frame.turnEnd != 0 {
		o.unacked = append(o.unacked, frame)
	}
}

func (o *outbox) acknowledged(turnEnd uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.unacked = slices.DeleteFunc(o.unacked, func(frame queued) bool { return frame.turnEnd <= turnEnd })
}

func (o *outbox) trim() {
	for o.kept > backlogLimit && len(o.backlog) > 1 {
		i := slices.IndexFunc(o.backlog[:len(o.backlog)-1], func(frame queued) bool { return frame.turnEnd == 0 })
		if i < 0 {
			return
		}
		o.drop(i)
		if !o.dropped {
			o.dropped = true
			o.log.Printf("[worker-shim] the oldest frames beyond the newest %d lines that wait for the daemon are dropped", backlogLimit)
		}
	}
}

func (o *outbox) drop(i int) {
	o.kept -= len(o.backlog[i].lines)
	o.backlog = slices.Delete(o.backlog, i, i+1)
}

func writeLines(w *shimwire.Writer, lines [][]byte) error {
	for _, line := range lines {
		if err := w.WriteLine(line); err != nil {
			return err
		}
	}
	return nil
}

func (o *outbox) attach(conn net.Conn, w *shimwire.Writer, turnEndAcks bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if turnEndAcks {
		for _, frame := range o.unacked {
			if writeLines(w, frame.lines) != nil {
				_ = conn.Close()
				return
			}
		}
		if n := len(o.unacked); n > 0 {
			o.log.Printf("[worker-shim] sent again the %d turn end(s) the daemon had not acknowledged", n)
		}
	}
	for len(o.backlog) > 0 {
		frame := o.backlog[0]
		if writeLines(w, frame.lines) != nil {
			_ = conn.Close()
			return
		}
		o.wrote(frame)
		o.drop(0)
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

func (o *outbox) reconnect() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.conn != nil {
		_ = o.conn.Close()
	}
}
