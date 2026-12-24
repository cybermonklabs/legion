package toolwrap

import (
	"errors"
	"os"
	"time"
)

const outputDrain = 100 * time.Millisecond

// outputCapture joins the tool's stdout and stderr in the kernel, before any
// raw bytes can reach a file. The supervisor is its only reader and spool writer.
type outputCapture struct {
	read, write, spool *os.File
	forms              []maskForm
	done               chan error
}

func captureOutput(spool *os.File, forms []maskForm) (*outputCapture, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &outputCapture{read: r, write: w, spool: spool, forms: forms, done: make(chan error, 1)}, nil
}

func (c *outputCapture) abort() {
	_ = c.read.Close()
	_ = c.write.Close()
}

func (c *outputCapture) start() {
	_ = c.write.Close()
	go func() {
		err := maskOutput(c.spool, c.read, c.forms)
		c.done <- errors.Join(err, c.spool.Close(), c.read.Close())
	}()
}

func (w *wrapped) finishCapture() {
	if w.capture == nil {
		return
	}
	// An escaped descendant can hold a pipe open even after the leader exits.
	// Give the reader a finite time to finish, then discard the undecided suffix.
	if err := w.capture.read.SetReadDeadline(time.Now().Add(outputDrain)); err != nil && !errors.Is(err, os.ErrClosed) {
		_ = w.capture.read.Close()
	}
	w.rec.OutputIncomplete = <-w.capture.done != nil
}
