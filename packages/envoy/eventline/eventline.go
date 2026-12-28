// Package eventline writes one structured line to standard error for each measured event of an
// Envoy program or the Legion daemon, through the process's one Log. Each line carries its event
// name, the keys of its kind (lines.go) and the process's stamp: the program, the replica, the
// lifetime id and start, and the next number of the lifetime's one line sequence, which every kind
// of line and every mark takes its number from. A reader finds a lost line as a gap in that
// sequence, and the mark the Log writes each interval names the number issued before it, so a
// line lost after the last line also leaves a gap.
//
// A write waits for no output: the Log queues the line, and one goroutine writes the queue to
// standard error in the order of the lines' numbers, so a standard error that takes nothing holds
// up no program that writes a line. A line that finds the queue full, by its count of entries or by
// the bytes they hold, is lost, and its number is a gap.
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
	"slices"
	"strings"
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

// Option sets how a Log marks and how many entries its queue holds.
type Option func(*options)

type options struct {
	markEvery      time.Duration
	awaitRolesHeld bool
	queueLength    int
}

// MarkEvery sets the interval between a Log's marks, defaultMarkEvery where no option sets it.
func MarkEvery(interval time.Duration) Option {
	return func(o *options) { o.markEvery = interval }
}

// QueueLength sets how many entries a Log's queue holds, queueLength where no option sets it: a
// test build's, so that a few lines fill the queue.
func QueueLength(entries int) Option {
	return func(o *options) { o.queueLength = entries }
}

const defaultMarkEvery = 60 * time.Second

const queueLength = 4096

const queueBytes = 4 << 20

const drainWait = 5 * time.Second

// AwaitRolesHeld says the program registers its count of roles held (RegisterRolesHeld), as the
// listener does. The Log then writes its first mark, and starts its mark loop, at that
// registration rather than at its start, so every mark it writes carries roles_held.
func AwaitRolesHeld() Option {
	return func(o *options) { o.awaitRolesHeld = true }
}

// RolesHeld counts the roles the program holds, as its copy of the role claims stands. The Log
// calls it for each mark, from its mark loop's goroutine.
type RolesHeld func() int

// Log is a process's one lifetime of lines: the stamp every line carries, the line sequence, the
// queue and its writer, and the mark loop. Start makes the process's Log; every write goes
// through it.
type Log struct {
	handler        slog.Handler
	lifetimeID     string
	lifetimeStart  time.Time
	markEvery      time.Duration
	awaitRolesHeld bool

	queueMu     sync.Mutex
	issued      uint64
	closed      bool
	queue       chan queued
	queuedBytes atomic.Int64
	ended       chan struct{}
	written     chan struct{}

	mu        sync.Mutex
	marking   bool
	stopped   bool
	rolesHeld RolesHeld
	quit      chan struct{}
	loop      sync.WaitGroup
}

type queued struct {
	handler slog.Handler
	record  slog.Record
	bytes   int64
	flushed chan struct{}
}

var (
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
// process's first, and answers it with the function that installs again the Log installed before
// it and ends this one: its marks stop, it takes no more lines, and its writer writes what was
// queued and ends, the function waiting for that at most drainWait. It is eventlinetest's; a
// program calls Start.
func InstallForTest(program Program, replica string, w io.Writer, opts ...Option) (log *Log, restore func()) {
	l := newLog(program, replica, w, opts)
	previous := installed.Swap(l)
	return l, func() {
		installed.Store(previous)
		l.stop()
	}
}

func newLog(program Program, replica string, w io.Writer, opts []Option) *Log {
	o := options{markEvery: defaultMarkEvery, queueLength: queueLength}
	for _, opt := range opts {
		opt(&o)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	l := &Log{
		lifetimeID:     hex.EncodeToString(id),
		lifetimeStart:  time.Now().UTC().Truncate(time.Second),
		markEvery:      o.markEvery,
		awaitRolesHeld: o.awaitRolesHeld,
		queue:          make(chan queued, o.queueLength),
		ended:          make(chan struct{}),
		written:        make(chan struct{}),
		quit:           make(chan struct{}),
	}
	l.handler = NewHandler(w).WithAttrs([]slog.Attr{
		slog.String("program", string(program)),
		slog.String("replica", replica),
		slog.String("lifetime_id", l.lifetimeID),
		slog.String("lifetime_start", l.lifetimeStart.Format(time.RFC3339)),
	})
	go l.writeQueued()
	if !o.awaitRolesHeld {
		l.startMarking(nil)
	}
	return l
}

// StopBy ends the process's Log's marks and waits, until deadline at the latest, for its writer to
// write every line and record queued before the call; what is not written by then is lost when the
// program exits. A program calls it, or its StopWindow's StopLog, right before an exit after Start
// whose lines it must keep, with a deadline inside the stop's own budget, so a clean stop loses
// nothing it wrote: Dispatch, the intake receiver and the daemon before each exit through their
// windows, the listener before the exit of its ordered stop. The Log goes on taking lines after it,
// each written in its turn, since a program can write one between its stop and its exit, and a
// later call waits for those by its own deadline. Before Start it does nothing.
func StopBy(deadline time.Time) {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	stopUntil(ctx.Done())
}

func stopUntil(done <-chan struct{}) {
	l := installed.Load()
	if l == nil {
		return
	}
	l.endMarks(done)
	l.flush(done)
}

// Stop is StopBy with a deadline drainWait from now.
func Stop() {
	StopBy(time.Now().Add(drainWait))
}

// Hand queues r for the process's Log's writer, which writes it through h in its turn among the
// lines, so a record that must not wait for standard error either takes the lines' path: the
// listener's census records. A record the queue has no room for is lost, which a record of a
// sequence of its own shows as a gap there. The queue keeps a copy of r that shares no memory with
// it and counts each of its strings: its message, a string value, the members of a group and of a
// []string, and the text of any other value that slog holds as any, which is all h then writes of
// that value (ownedAttr). Before Start, h writes r at once.
func Hand(h slog.Handler, r slog.Record) {
	l := installed.Load()
	if l == nil {
		_ = h.Handle(context.Background(), r)
		return
	}
	kept := slog.NewRecord(r.Time, r.Level, strings.Clone(r.Message), r.PC)
	attrs := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, ownedAttr(a))
		return true
	})
	kept.AddAttrs(attrs...)
	l.queueMu.Lock()
	defer l.queueMu.Unlock()
	if !l.closed {
		l.enqueueLocked(queued{handler: h, record: kept})
	}
}

// Flush returns once the writer has written every line and record queued before the call, and at
// once where the Log has ended (InstallForTest's restore). It is for a test that reads what the
// Log wrote.
func (l *Log) Flush() {
	l.queueMu.Lock()
	closed := l.closed
	l.queueMu.Unlock()
	if !closed {
		l.flush(nil)
	}
}

func (l *Log) flush(done <-chan struct{}) {
	flushed := make(chan struct{})
	select {
	case l.queue <- queued{flushed: flushed}:
	case <-l.written:
		return
	case <-done:
		return
	}
	select {
	case <-flushed:
	case <-l.written:
	case <-done:
	}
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

func (l *Log) startMarking(count RolesHeld) {
	l.mu.Lock()
	if l.marking {
		l.mu.Unlock()
		panic("eventline: RegisterRolesHeld called a second time")
	}
	l.marking = true
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.rolesHeld = count
	l.loop.Add(1)
	l.mu.Unlock()
	ticker := time.NewTicker(l.markEvery)
	l.mark()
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

func (l *Log) endMarks(done <-chan struct{}) {
	l.mu.Lock()
	if !l.stopped {
		l.stopped = true
		close(l.quit)
	}
	l.mu.Unlock()
	loopEnded := make(chan struct{})
	go func() {
		defer close(loopEnded)
		l.loop.Wait()
	}()
	select {
	case <-loopEnded:
	case <-done:
	}
}

func (l *Log) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), drainWait)
	defer cancel()
	l.endMarks(ctx.Done())
	l.queueMu.Lock()
	closing := !l.closed
	l.closed = true
	l.queueMu.Unlock()
	if !closing {
		return
	}
	close(l.ended)
	select {
	case <-l.written:
	case <-ctx.Done():
	}
}

func (l *Log) writeQueued() {
	defer close(l.written)
	for {
		select {
		case entry := <-l.queue:
			l.writeEntry(entry)
		case <-l.ended:
			for {
				select {
				case entry := <-l.queue:
					l.writeEntry(entry)
				default:
					return
				}
			}
		}
	}
}

func (l *Log) writeEntry(entry queued) {
	if entry.flushed != nil {
		close(entry.flushed)
		return
	}
	_ = entry.handler.Handle(context.Background(), entry.record)
	l.queuedBytes.Add(-entry.bytes)
}

func (l *Log) mark() {
	var m Mark
	if l.rolesHeld != nil {
		m.rolesHeld, m.holdsRoles = l.rolesHeld(), true
	}
	l.queueMu.Lock()
	defer l.queueMu.Unlock()
	if l.closed {
		return
	}
	l.issued++
	m.lastLine = l.issued - 1
	l.enqueueLocked(queued{handler: l.handler, record: lineRecord(eventMark, l.issued, m.attrs())})
}

func (l *Log) write(event string, attrs ...slog.Attr) {
	for i, a := range attrs {
		attrs[i] = ownedAttr(a)
	}
	l.queueMu.Lock()
	defer l.queueMu.Unlock()
	if l.closed {
		return
	}
	l.issued++
	l.enqueueLocked(queued{handler: l.handler, record: lineRecord(event, l.issued, attrs)})
}

func lineRecord(event string, line uint64, attrs []slog.Attr) slog.Record {
	record := slog.NewRecord(time.Now(), slog.LevelInfo, event, 0)
	record.AddAttrs(slog.String("event", event), slog.Uint64("line", line))
	record.AddAttrs(attrs...)
	return record
}

func ownedAttr(a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(strings.Clone(a.Value.String()))
	case slog.KindGroup:
		members := slices.Clone(a.Value.Group())
		for i, member := range members {
			members[i] = ownedAttr(member)
		}
		a.Value = slog.GroupValue(members...)
	case slog.KindAny:
		list, isList := a.Value.Any().([]string)
		if !isList {
			a.Value = slog.StringValue(a.Value.String())
			break
		}
		list = slices.Clone(list)
		for i, member := range list {
			list[i] = strings.Clone(member)
		}
		a.Value = slog.AnyValue(list)
	}
	return a
}

func (l *Log) enqueueLocked(entry queued) {
	entry.bytes = entryBytes(entry.record)
	if l.queuedBytes.Load()+entry.bytes > queueBytes {
		return
	}
	select {
	case l.queue <- entry:
		l.queuedBytes.Add(entry.bytes)
	default:
	}
}

func entryBytes(r slog.Record) int64 {
	n := int64(len(r.Message))
	r.Attrs(func(a slog.Attr) bool {
		n += attrBytes(a)
		return true
	})
	return n
}

func attrBytes(a slog.Attr) int64 {
	n := int64(len(a.Key))
	switch a.Value.Kind() {
	case slog.KindString:
		n += int64(len(a.Value.String()))
	case slog.KindGroup:
		for _, member := range a.Value.Group() {
			n += attrBytes(member)
		}
	case slog.KindAny:
		list, _ := a.Value.Any().([]string)
		for _, member := range list {
			n += int64(len(member))
		}
	}
	return n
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
