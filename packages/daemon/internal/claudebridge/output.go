package claudebridge

import (
	"io"
	"log"
)

const (
	framesHighWater   = 64
	claudeQueueLength = 1000
)

type output struct {
	reader  string
	pending []line
	writing bool
	next    chan line
	wrote   chan struct{}
	log     *log.Logger
	limit   int
	full    func()
	stalled bool
	closed  bool
	after   func()
	current line
}

type line struct {
	data  []byte
	frame string
	done  func()
}

func newOutput(reader string, w io.Writer, stop <-chan struct{}, logger *log.Logger) *output {
	o := &output{reader: reader, next: make(chan line, 1), wrote: make(chan struct{}), log: logger}
	go func() {
		for {
			var l line
			select {
			case l = <-o.next:
			case <-stop:
				return
			}
			if _, err := w.Write(l.data); err != nil {
				if l.frame != "" {
					logger.Printf("could not write a %s frame to %s: %v", l.frame, reader, err)
				} else {
					logger.Printf("could not write to %s: %v", reader, err)
				}
			}
			select {
			case o.wrote <- struct{}{}:
			case <-stop:
				return
			}
		}
	}()
	return o
}

func (o *output) put(data []byte, frame string) {
	o.putThen(data, frame, nil)
}

func (o *output) putThen(data []byte, frame string, done func()) {
	switch {
	case o.stalled:
		if done != nil {
			done()
		}
		return
	case o.closed:
		o.log.Printf("could not write to %s: its input is closed", o.reader)
		if done != nil {
			done()
		}
		return
	case o.limit > 0 && o.waiting() >= o.limit:
		o.stalled = true
		o.log.Printf("%s has left %d lines unread; ending Claude Code, and this line and every later one to %s are not written",
			o.reader, o.limit, o.reader)
		o.full()
		if done != nil {
			done()
		}
		return
	}
	o.pending = append(o.pending, line{data: data, frame: frame, done: done})
	o.hand()
}

func (o *output) hand() {
	switch {
	case o.writing:
	case len(o.pending) > 0:
		o.current = o.pending[0]
		o.next <- o.current
		o.pending[0] = line{}
		o.pending = o.pending[1:]
		o.writing = true
	case o.closed && o.after != nil:
		o.after()
		o.after = nil
	}
}

func (o *output) written() {
	o.writing = false
	if done := o.current.done; done != nil {
		done()
	}
	o.current = line{}
	o.hand()
}

func (o *output) waiting() int {
	if o.writing {
		return len(o.pending) + 1
	}
	return len(o.pending)
}

func (o *output) close(after func()) {
	o.closed, o.after = true, after
	o.hand()
}
