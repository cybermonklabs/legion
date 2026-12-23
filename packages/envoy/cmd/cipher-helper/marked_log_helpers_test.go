//go:build linux

package main

import "github.com/sjawhar/envoy/internal/logtest"

type markedLog struct {
	logtest.Buffer
	from int
}

// Reset marks the current end of the log, so String and Len read only what is logged after it.
func (l *markedLog) Reset() { l.from = l.Buffer.Len() }

// String is what was logged since the log was made or last Reset.
func (l *markedLog) String() string { return l.Buffer.String()[l.from:] }

// Len is how many bytes were logged since the log was made or last Reset.
func (l *markedLog) Len() int { return l.Buffer.Len() - l.from }
