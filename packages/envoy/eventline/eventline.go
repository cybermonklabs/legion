// Package eventline writes one structured line to standard error for each measured event of an
// Envoy program or the Legion daemon, through the process's one Log. Each line carries its event
// name, the keys of its kind (lines.go) and the process's stamp: the program, the replica, the
// lifetime id and start, and the next number of the lifetime's one line sequence, which every kind
// of line and every mark takes its number from. A reader finds a lost line as a gap in that
// sequence, and the mark the Log writes each interval names the number issued before it, so a
// line lost after the last line also leaves a gap.
//
// The package imports no package of this module, since the daemon, a Go module of its own,
// imports it.
package eventline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Program is a program that writes lines, as the stamp names it.
type Program string

const (
	Listener       Program = "listener"
	Dispatch       Program = "dispatch"
	IntakeReceiver Program = "intake-receiver"
	Daemon         Program = "daemon"
)

// Option sets how a Log marks.
type Option func(*options)

type options struct {
	markEvery      time.Duration
	awaitRolesHeld bool
}

// MarkEvery sets the interval between a Log's marks, 60 seconds where no option sets it.
func MarkEvery(interval time.Duration) Option {
	return func(o *options) { o.markEvery = interval }
}

// AwaitRolesHeld says the program registers its count of roles held (RegisterRolesHeld), as the
// listener does. The Log then writes its first mark, and starts its mark loop, at that
// registration rather than at its start, so every mark it writes carries roles_held.
func AwaitRolesHeld() Option {
	return func(o *options) { o.awaitRolesHeld = true }
}

// RolesHeld counts the roles the program holds, as its copy of the role claims stands. The Log
// calls it for each mark, from its mark loop's goroutine.
type RolesHeld func() int

// Log is a process's one lifetime of lines: the stamp every line carries, the line sequence, and
// the mark loop. Start makes the process's Log; every write goes through it.
type Log struct {
	handler        slog.Handler
	lifetimeID     string
	lifetimeStart  time.Time
	issued         atomic.Uint64
	markEvery      time.Duration
	awaitRolesHeld bool

	mu        sync.Mutex
	marking   bool
	stopped   bool
	rolesHeld RolesHeld
	quit      chan struct{}
	loop      sync.WaitGroup
}

var (
	// installed is the process's Log, nil before Start and in a program that never calls it,
	// where every write does nothing.
	installed atomic.Pointer[Log]
	started   atomic.Bool
)

// Start makes the process's Log for program and replica, writing to standard error, and installs
// it. A program calls it once, before its first NATS connection, so that no answer of its start
// goes unwritten. A process has one lifetime, so a second Start panics. Unless the program awaits
// its roles held (AwaitRolesHeld), the Log writes its first mark now and then one each interval.
func Start(program Program, replica string, opts ...Option) *Log {
	if !started.CompareAndSwap(false, true) {
		panic("eventline: Start called a second time in one process, which has one lifetime")
	}
	l := newLog(program, replica, os.Stderr, opts)
	installed.Store(l)
	return l
}

// InstallForTest installs a Log as Start does, writing to w and with no check that it is the
// process's first, and answers the function that stops its mark loop and installs again the Log
// installed before it. It is eventlinetest's; a program calls Start.
func InstallForTest(program Program, replica string, w io.Writer, opts ...Option) (restore func()) {
	l := newLog(program, replica, w, opts)
	previous := installed.Swap(l)
	return func() {
		installed.Store(previous)
		l.stop()
	}
}

func newLog(program Program, replica string, w io.Writer, opts []Option) *Log {
	o := options{markEvery: 60 * time.Second}
	for _, opt := range opts {
		opt(&o)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	l := &Log{
		lifetimeID: hex.EncodeToString(id),
		// Whole seconds, so the start reads the same in RFC 3339 with a fraction or without, as
		// each writer of the stamp may write it.
		lifetimeStart:  time.Now().UTC().Truncate(time.Second),
		markEvery:      o.markEvery,
		awaitRolesHeld: o.awaitRolesHeld,
		quit:           make(chan struct{}),
	}
	l.handler = NewHandler(w).WithAttrs([]slog.Attr{
		slog.String("program", string(program)),
		slog.String("replica", replica),
		slog.String("lifetime_id", l.lifetimeID),
		slog.String("lifetime_start", l.lifetimeStart.Format(time.RFC3339)),
	})
	if !o.awaitRolesHeld {
		l.startMarking(nil)
	}
	return l
}

// LifetimeID is the id of the Log's lifetime, 32 lower-case hexadecimal digits, the form
// internal/metrics' ProcessStamp.Lifetime takes.
func (l *Log) LifetimeID() string { return l.lifetimeID }

// LifetimeStart is when the Log's lifetime started, in UTC, to the second.
func (l *Log) LifetimeStart() time.Time { return l.lifetimeStart }

// RegisterRolesHeld registers count with the process's Log, which writes its first mark at once,
// with roles_held, and then one each interval. It panics where the Log's start did not await it
// (AwaitRolesHeld), since that Log already marks without roles_held, and at a second registration.
// Before Start it does nothing.
func RegisterRolesHeld(count RolesHeld) {
	l := installed.Load()
	if l == nil {
		return
	}
	if !l.awaitRolesHeld {
		panic("eventline: RegisterRolesHeld with a Log whose start did not await it (AwaitRolesHeld)")
	}
	l.startMarking(count)
}

// startMarking writes the Log's first mark and starts its mark loop, each mark with the roles
// count holds where count is not nil.
func (l *Log) startMarking(count RolesHeld) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.marking {
		panic("eventline: RegisterRolesHeld called a second time")
	}
	l.marking = true
	if l.stopped {
		return
	}
	l.rolesHeld = count
	ticker := time.NewTicker(l.markEvery)
	l.mark()
	l.loop.Add(1)
	go func() {
		defer l.loop.Done()
		defer ticker.Stop()
		for {
			select {
			case <-l.quit:
				return
			case <-ticker.C:
				l.mark()
			}
		}
	}()
}

// stop ends the mark loop and returns once it has written its last mark.
func (l *Log) stop() {
	l.mu.Lock()
	if !l.stopped {
		l.stopped = true
		close(l.quit)
	}
	l.mu.Unlock()
	l.loop.Wait()
}

// mark writes a Mark. It issues its own number and names the one before it in the same step, so
// no line takes a number between the two.
func (l *Log) mark() {
	line := l.issued.Add(1)
	m := Mark{lastLine: line - 1}
	if l.rolesHeld != nil {
		m.rolesHeld, m.holdsRoles = l.rolesHeld(), true
	}
	l.emit(eventMark, line, m.attrs()...)
}

// write writes one line of event with attrs, on the next number of the sequence.
func (l *Log) write(event string, attrs ...slog.Attr) {
	l.emit(event, l.issued.Add(1), attrs...)
}

func (l *Log) emit(event string, line uint64, attrs ...slog.Attr) {
	record := slog.NewRecord(time.Now(), slog.LevelInfo, event, 0)
	record.AddAttrs(slog.String("event", event), slog.Uint64("line", line))
	record.AddAttrs(attrs...)
	// A line the handler could not write is lost, and the gap it leaves in the sequence is how a
	// reader finds it.
	_ = l.handler.Handle(context.Background(), record)
}

// NewHandler is the handler every line is written through: one JSON object a line, at INFO, in
// the form internal/logging's NewCloudHandler writes for Cloud Logging, whatever handler the
// program writes its other logs with. Of slog's built-in keys, time is written in UTC with its
// nanoseconds, level as severity in Cloud Logging's names, and msg as message. No line carries a
// duration, so unlike NewCloudHandler it writes a time.Duration as slog does.
func NewHandler(w io.Writer) slog.Handler {
	return slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: cloudAttr})
}

func cloudAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.TimeKey:
		if a.Value.Kind() == slog.KindTime {
			a.Value = slog.TimeValue(a.Value.Time().UTC())
		}
	case slog.LevelKey:
		if level, ok := a.Value.Any().(slog.Level); ok {
			return slog.String("severity", cloudSeverity(level))
		}
	case slog.MessageKey:
		return slog.Attr{Key: "message", Value: a.Value}
	}
	return a
}

// cloudSeverity is the LogSeverity name of a slog level, a level between two of slog's taking the
// name of the one below it, as NewCloudHandler writes it.
func cloudSeverity(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "DEBUG"
	case level < slog.LevelWarn:
		return "INFO"
	case level < slog.LevelError:
		return "WARNING"
	default:
		return "ERROR"
	}
}
