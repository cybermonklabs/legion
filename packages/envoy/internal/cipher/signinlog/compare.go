package signinlog

import (
	"cmp"
	"io"
	"time"
)

// The programs that write a Line.
const (
	Cipher = "cipher"
	Judge  = "envoy-login"
)

// The exit codes of a comparison.
const (
	ExitSame      = 0
	ExitDifferent = 1
	ExitUnread    = 2
	ExitTooLittle = 3
)

// Log is what one program wrote about its sign-ins.
type Log struct {
	Lines       []Line
	WithoutLine []WithoutLine
	PassedOver  int // lines of anything else
}

// WithoutLine counts the sign-ins since a program's last report that have no Line.
type WithoutLine struct {
	At             time.Time
	LetIn, Refused int64
}

// ReadLog reads nothing.
func ReadLog(io.Reader, string) (Log, error) { return Log{}, nil }

// Who is a connection's name with its user.
type Who struct{ Name, User string }

// SessionOn stands for every session on a path, legacy where the path is empty.
func SessionOn(path string) Who { return Who{Name: "session/" + cmp.Or(path, "legacy")} }

// Comparison is what the logs of two programs say about the sign-ins of the time that both cover.
type Comparison struct {
	From, To    time.Time
	Programs    [2]Program
	Rows        []Row
	Undecided   []Undecided
	Differences []Difference
	NotCompared []Who // expected, and never compared with a yes of both
	LetIn       int64 // the sign-ins that one of the two let in
	Holes       int64 // those of them that were not compared
}

// Program is one program's log within the time compared, but for PassedOver, which counts the whole log.
type Program struct {
	Name                    string
	Lines, PassedOver       int
	LetIn, Refused          int64 // sign-ins without a line
	MedianTook, LongestTook int64
}

// Row counts the sign-ins of one name, or those refused for one reason, at one set of servers.
type Row struct {
	Hub, Name, User, Refusal                      string
	Same, Different, Undecided, NoCipher, NoJudge int
}

// Undecided counts the sign-ins that were not compared because one program could not decide or read.
type Undecided struct {
	Program, Label string
	Count          int
}

// Difference is a group of sign-ins at which two lines differ in the same fields. Both lines are of one
// program where that program decided a sign-in twice.
type Difference struct {
	Fields             string
	Programs, Releases [2]string
	Count              int
	First              [][2]Line
}

// Compare compares nothing.
func Compare(Log, Log, []Who, time.Duration) (Comparison, error) { return Comparison{}, nil }

// Code is no exit code.
func (c Comparison) Code() int { return -1 }

// Text is empty.
func (c Comparison) Text() string { return "" }
