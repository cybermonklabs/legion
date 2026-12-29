package main

import (
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type markedLog struct {
	logtest.Buffer
	from int
}

func (l *markedLog) Reset() { l.from = l.Buffer.Len() }

func (l *markedLog) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	unread := l.Buffer.String()[l.from:]
	if unread == "" {
		return 0, io.EOF
	}
	n := copy(p, unread)
	l.from += n
	return n, nil
}

func (l *markedLog) String() string { return l.Buffer.String()[l.from:] }

func (l *markedLog) Len() int { return l.Buffer.Len() - l.from }
