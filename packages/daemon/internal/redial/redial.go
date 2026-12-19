// Package redial decides which failures of a connection that a process dials again, each time it
// fails or ends, reach that process's log. A process that logged every failed dial would write a
// line at each dial for as long as its far side is away: every role's launcher of every issue pod,
// a line each, while the project's daemon is down. A Log has its caller write the first failure
// since its start or its last connection and each failure whose text differs from the one before
// it, and otherwise at most one line in StillInterval that says the failures go on, so an outage
// costs its log a line a minute however often the process dials. The caller writes the line of a
// connection made again itself.
package redial

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// StillInterval is the least time between two lines of failures whose text does not change.
const StillInterval = time.Minute

// Line is the line Failed asks its caller to write.
type Line int

const (
	// Quiet is no line: the failure reads as the one before it, and a line was asked for within
	// StillInterval.
	Quiet Line = iota
	// Failure is the failure itself: the first since the start or the last connection, or one
	// whose text differs from the failure before it.
	Failure
	// Still is a line that the failures go on: Failures says how many there have been and Since
	// when the first was, and the failure's own error says what they are now.
	Still
)

// Log is one dialler's count of its failures since its start or its last connection. The zero
// Log has counted none.
type Log struct {
	failures int
	// since is when the first of the failures was counted, logged the time of the last line
	// asked for, and text the last failure's text as textOf reads it.
	since, logged time.Time
	text          string
}

// Failed counts a failure at now and answers the line its caller writes for it.
func (l *Log) Failed(now time.Time, err error) Line {
	text := textOf(err)
	l.failures++
	if l.failures == 1 {
		l.since = now
	}
	if l.failures == 1 || text != l.text {
		l.text, l.logged = text, now
		return Failure
	}
	if now.Sub(l.logged) < StillInterval {
		return Quiet
	}
	l.logged = now
	return Still
}

// Connected records a connection the far side accepted: the count starts again, and the next
// failure is logged as the first.
func (l *Log) Connected() { *l = Log{} }

// Failures is how many failures Failed has counted since the start or the last connection.
func (l *Log) Failures() int { return l.failures }

// Since is when the first of those failures was counted.
func (l *Log) Since() time.Time { return l.since }

// textOf is err's text less the local address of the socket it names, which is new at each dial:
// two connections the far side refused or reset alike read alike, so the second is no change.
func textOf(err error) string {
	text := fmt.Sprint(err)
	var op *net.OpError
	if errors.As(err, &op) && op.Source != nil && op.Addr != nil {
		text = strings.Replace(text, op.Source.String()+"->", "", 1)
	}
	return text
}
