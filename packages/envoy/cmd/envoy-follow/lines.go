package main

import (
	"bytes"
	"io"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	linesKept       = 1000
	lastLinesWithin = time.Second
)

type lines struct {
	clock         clock.Clock
	queue         chan []byte
	over, written chan struct{}
}

func newLines(to io.Writer, c clock.Clock) *lines {
	l := &lines{clock: c, queue: make(chan []byte, linesKept), over: make(chan struct{}), written: make(chan struct{})}
	go l.writesTo(to)
	return l
}

func (l *lines) writesTo(to io.Writer) {
	defer close(l.written)
	for {
		select {
		case line := <-l.queue:
			_, _ = to.Write(line)
			continue
		default:
		}
		select {
		case line := <-l.queue:
			_, _ = to.Write(line)
		case <-l.over:
			return
		}
	}
}

func (l *lines) Write(line []byte) (int, error) {
	select {
	case l.queue <- bytes.Clone(line):
	default:
	}
	return len(line), nil
}

func (l *lines) end() {
	close(l.over)
	last := l.clock.NewTimer(lastLinesWithin)
	defer last.Stop()
	select {
	case <-l.written:
	case <-last.C():
	}
}
