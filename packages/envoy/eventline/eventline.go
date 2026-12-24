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

// defaultMarkEvery is the interval between a Log's marks where no option sets one.
const defaultMarkEvery = 60 * time.Second

// queueLength is how many lines, and records handed to the Log (Hand), its queue holds for its
// writer: at production's rates, tens of seconds of a standard error that takes nothing before a
// line is lost.
const queueLength = 4096

// queueBytes is how many bytes the entries of the queue hold at most, as entryBytes counts them,
// so that records holding strings a client supplied cannot make a Log whose standard error takes
// nothing hold more memory than this. It is 1 KiB for each of the queueLength entries, where a
// census registration record of usual values holds under 400 and a line under 200, so the count
// bounds the queue first unless entries hold strings far larger than those.
const queueBytes = 4 << 20

// drainWait is how long Stop, and InstallForTest's restore, wait for the writer to write what was
// queued before them; what is left after it is lost, so a stop never waits on a standard error
// that takes nothing.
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

	// queueMu makes a line's number, its time and its place in the queue one step, so the writer
	// writes the lines in the order of their numbers, with their times in the same order. Nothing
	// holds it while it waits for the output.
	queueMu sync.Mutex
	issued  uint64
	closed  bool
	queue   chan queued
	// queuedBytes is the bytes (entryBytes) of the entries queued and of the one the writer is
	// writing: enqueueLocked adds an entry's under queueMu, and the writer takes them away once it
	// has written it.
	queuedBytes atomic.Int64
	// ended is closed once the Log takes no more lines (InstallForTest's restore): the writer then
	// writes what is queued and ends. It is apart from the queue, so a full queue cannot keep the
	// end from the writer.
	ended chan struct{}
	// written is closed once the writer has written all it will.
	written chan struct{}

	mu        sync.Mutex
	marking   bool
	stopped   bool
	rolesHeld RolesHeld
	quit      chan struct{}
	loop      sync.WaitGroup
}

// queued is one entry of a Log's queue: a record to write through handler, holding bytes as
// entryBytes counts them, or a Flush's marker, which the writer closes once it reaches it.
type queued struct {
	handler slog.Handler
	record  slog.Record
	bytes   int64
	flushed chan struct{}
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
		lifetimeID: hex.EncodeToString(id),
		// Whole seconds, so the start reads the same in RFC 3339 with a fraction or without, as
		// each writer of the stamp may write it.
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

// stopUntil is StopBy's wait, which ends once done is closed.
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
// sequence of its own shows as a gap there. The queue keeps a copy of r with its message and each
// string value copied (ownedAttr). Before Start, h writes r at once.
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

// flush returns once the writer has written every entry queued before the call, once the writer
// has ended, or once done is closed where done is not nil.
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

// startMarking writes the Log's first mark and starts its mark loop, each mark with the roles
// count holds where count is not nil.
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
	// The first mark is the loop's, so a stop waits for it by its deadline as for any other, and
	// it is written with mu released: it waits on the program's roles held, and endMarks takes mu
	// before it waits by its deadline.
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

// endMarks ends the mark loop and returns once it has queued its last mark, or once done is
// closed: a mark asks the program for its roles held, which a stop's deadline does not wait on.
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

// stop ends the Log: it ends the mark loop, closes the queue to every later line, ends the writer
// once it has written what was queued, and waits at most drainWait for that.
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

// writeQueued writes the queue in its order until the Log has ended and nothing queued is left.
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
	// A record the handler could not write is lost, as one the queue had no room for.
	_ = entry.handler.Handle(context.Background(), entry.record)
	l.queuedBytes.Add(-entry.bytes)
}

// mark queues a Mark. It issues its own number and names the one before it in one step under
// queueMu, so no line takes a number between the two.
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

// write queues one line of event with attrs, on the next number of the sequence. attrs is the
// line's own slice, which every caller builds for the call, so their copies (ownedAttr) replace
// them in place.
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

// ownedAttr is a with its string value copied, and each string of a group's members: a value can
// be a substring of a larger allocation, such as a request's body or line, which a queued record
// would keep alive while the queue charges it only the value's length (entryBytes). A key is the
// program's own name of a field, and is not copied.
func ownedAttr(a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(strings.Clone(a.Value.String()))
	case slog.KindGroup:
		members := slices.Clone(a.Value.Group())
		for i, member := range members {
			members[i] = ownedAttr(member)
		}
		a.Value = slog.GroupValue(members...)
	}
	return a
}

// enqueueLocked puts entry in the queue, or drops it where the queue has no room for it, by its
// count of entries or by its bytes (queueBytes): a dropped line's number is a gap, which is how a
// reader finds the loss.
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

// entryBytes is what the queue counts of a record against queueBytes: its message and its
// attributes' keys and string values, a group's members' among them, the strings a writer of a
// line or a record can make large. Every other value is a number or a bool, held in the record
// itself, or one the program picks rather than a client.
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
