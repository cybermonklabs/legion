package toolwrap

import (
	"errors"
	"io"
	"os"
	"sync/atomic"
	"time"
)

const outputDrain = 100 * time.Millisecond

type outputCapture struct {
	read, write, spool *os.File
	forms              []maskForm
	done               chan error
	keep               chan bool
	normalDrain        atomic.Bool
	stopped            atomic.Bool
}

func captureOutput(spool *os.File, forms []maskForm) (*outputCapture, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &outputCapture{read: r, write: w, spool: spool, forms: forms, done: make(chan error, 1), keep: make(chan bool, 1)}, nil
}

func (c *outputCapture) abort() {
	_ = c.read.Close()
	_ = c.write.Close()
}

func (c *outputCapture) start() {
	_ = c.write.Close()
	go func() {
		err := maskOutput(c.spool, c, c.forms)
		c.done <- errors.Join(err, c.spool.Close())
		if <-c.keep {
			_ = c.read.SetReadDeadline(time.Time{})
			_, _ = io.Copy(io.Discard, c.read)
		}
		_ = c.read.Close()
	}()
}

func (c *outputCapture) Read(p []byte) (int, error) {
	n, err := c.read.Read(p)
	switch {
	case err == io.EOF && c.stopped.Load():
		return n, errOutputCut
	case errors.Is(err, os.ErrDeadlineExceeded) && c.normalDrain.Load():
		return n, errOutputCut
	}
	return n, err
}

func (c *outputCapture) stop() {
	if c != nil {
		c.stopped.Store(true)
	}
}

func (w *wrapped) finishCapture() {
	w.completeCapture(false)
}

func (w *wrapped) completeCapture(keep bool) {
	if w.capture == nil {
		return
	}
	if w.rec.State == StateRunning && w.rec.Ended == "" && w.cmd.ProcessState != nil {
		w.capture.normalDrain.Store(true)
	}
	if err := w.capture.read.SetReadDeadline(time.Now().Add(outputDrain)); err != nil && !errors.Is(err, os.ErrClosed) {
		_ = w.capture.read.Close()
	}
	w.rec.OutputIncomplete = <-w.capture.done != nil
	w.capture.keep <- keep
}
