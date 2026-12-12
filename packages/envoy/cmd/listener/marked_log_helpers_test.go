package main

import (
	"io"

	"github.com/sjawhar/envoy/internal/logtest"
)

// markedLog is a log a test reads from a mark: Reset marks the end of what is logged so far, Read
// reads on from the mark and moves it past what it read, and String and Len read only what is
// logged after it. Writes share the embedded logtest.Buffer's mutex; Reset, Read, String and Len
// are called on the test goroutine alone.
type markedLog struct {
	logtest.Buffer
	from int
}

// Reset marks the current end of the log, so String and Len read only what is logged after it.
func (l *markedLog) Reset() { l.from = l.Buffer.Len() }

// Read reads the log on from the mark and moves the mark past what it read. It answers io.EOF
// when nothing is logged past the mark, and a Read after a later write reads that write.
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

// String is what is logged past the mark.
func (l *markedLog) String() string { return l.Buffer.String()[l.from:] }

// Len is how many bytes are logged past the mark.
func (l *markedLog) Len() int { return l.Buffer.Len() - l.from }
