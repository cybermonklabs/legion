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
// the bytes they hold, is lost, and its number is a gap. A line takes at most the first 4 KiB of each
// text into the queue (logging.BoundText), so a caller whose text a line holds cannot fill it.
//
// Every line goes through internal/logging's NewCloudHandler: one JSON object a line, at INFO, in
// the form Cloud Logging reads, whatever handler the program writes its other logs with. The
// listener, the intake receiver and the daemon write their other logs with level and msg, so the
// lines do not go through the handlers of those logs.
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

	"github.com/sjawhar/envoy/internal/logging"
)

// Program is a program that writes lines, as the stamp names it.
type Program string

const (
	Listener       Program = "listener"
	Dispatch       Program = "dispatch"
	IntakeReceiver Program = "intake-receiver"
	RoleService    Program = "role-service"
	Daemon         Program = "daemon"
)

// Option sets how a Log marks.
type Option func(*options)

type options struct {
	markEvery time.Duration
}

// MarkEvery sets the interval between a Log's marks, defaultMarkEvery where no option sets it.
func MarkEvery(interval time.Duration) Option {
	return func(o *options) { o.markEvery = interval }
}

const defaultMarkEvery = 60 * time.Second

const queueLength = 4096

const queueBytes = 4 << 20

const drainWait = 5 * time.Second

// Log is a process's one lifetime of lines: the stamp every line carries, the line sequence, the
// queue and its writer, and the mark loop. Start makes the process's Log; every write goes
// through it.
type Log struct {
	handler slog.Handler

	queueMu     sync.Mutex
	issued      uint64
	queue       chan queued
	queuedBytes atomic.Int64

	endMarks func()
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
// goes unwritten. A process has one lifetime, so a second Start panics. The Log writes its first
// mark now and then one each interval.
func Start(program Program, replica string, opts ...Option) *Log {
	if !started.CompareAndSwap(false, true) {
		panic("eventline: Start called a second time in one process, which has one lifetime")
	}
	l := newLog(program, replica, os.Stderr, opts)
	installed.Store(l)
	return l
}

func newLog(program Program, replica string, w io.Writer, opts []Option) *Log {
	o := options{markEvery: defaultMarkEvery}
	for _, opt := range opts {
		opt(&o)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	l := &Log{queue: make(chan queued, queueLength)}
	l.handler = logging.NewCloudHandler(w).WithAttrs([]slog.Attr{
		slog.String("program", string(program)),
		slog.String("replica", replica),
		slog.String("lifetime_id", hex.EncodeToString(id)),
		slog.String("lifetime_start", time.Now().UTC().Format(time.RFC3339)),
	})
	go l.writeQueued()
	l.endMarks = l.startMarking(o.markEvery)
	return l
}

// StopBy ends the process's Log's marks and waits, until deadline at the latest, for its writer to
// write every line and record queued before the call; what is not written by then is lost when the
// program exits. A program calls it, or its StopWindow's StopLog, right before an exit after Start
// whose lines it must keep, with a deadline inside the stop's own budget, so a clean stop loses
// nothing it wrote: Dispatch, the intake receiver, the role service and the daemon before each exit
// through their windows, the listener before the exit of its ordered stop. The Log goes on taking lines after it,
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
	l.endMarks()
	l.flush(done)
}

// Stop is StopBy with a deadline drainWait from now.
func Stop() {
	StopBy(time.Now().Add(drainWait))
}

// Hand queues r for the process's Log's writer, which writes it through h in its turn among the
// lines, so a record that must not wait for standard error either takes the lines' path: the
// intake receiver's records of its answers and of its queue. A record the queue has no room for is lost, which a record of a
// sequence of its own shows as a gap there. The queue keeps a copy of r with its message and each
// string value copied, and bounded as in a line (ownedAttr). Before Start, h writes r at once.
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
	l.enqueueLocked(queued{handler: h, record: kept})
}

func (l *Log) flush(done <-chan struct{}) {
	flushed := make(chan struct{})
	select {
	case l.queue <- queued{flushed: flushed}:
	case <-done:
		return
	}
	select {
	case <-flushed:
	case <-done:
	}
}

func (l *Log) startMarking(every time.Duration) (end func()) {
	quit := make(chan struct{})
	var loop sync.WaitGroup
	ticker := time.NewTicker(every)
	l.mark()
	loop.Go(func() {
		defer ticker.Stop()
		for {
			select {
			case <-quit:
				return
			case <-ticker.C:
				l.mark()
			}
		}
	})
	return sync.OnceFunc(func() {
		close(quit)
		loop.Wait()
	})
}

func (l *Log) writeQueued() {
	for entry := range l.queue {
		l.writeEntry(entry)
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
	l.queueMu.Lock()
	defer l.queueMu.Unlock()
	m := Mark{lastLine: l.issued}
	l.issued++
	l.enqueueLocked(queued{handler: l.handler, record: lineRecord(eventMark, l.issued, m.attrs())})
}

func (l *Log) write(event string, attrs ...slog.Attr) {
	for i, a := range attrs {
		attrs[i] = ownedAttr(a)
	}
	l.queueMu.Lock()
	defer l.queueMu.Unlock()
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
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(strings.Clone(logging.BoundText(a.Value.String())))
	case slog.KindGroup:
		members := slices.Clone(a.Value.Group())
		for i, member := range members {
			members[i] = ownedAttr(member)
		}
		a.Value = slog.GroupValue(members...)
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
	}
	return n
}
