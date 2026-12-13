package intake

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// storedAtStream is a stream whose messages read as stored at the time stored names for their
// sequence, so a test lays out days of the stream's history in a moment. It counts its message
// reads, and runs before, when set, ahead of each read with the number of that read; an error from
// before is the read's.
type storedAtStream struct {
	jetstream.Stream
	stored map[uint64]time.Time
	before func(read int64) error
	reads  *atomic.Int64
}

func (s storedAtStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if err := s.counted(); err != nil {
		return nil, err
	}
	return s.restamped(s.Stream.GetMsg(ctx, seq, opts...))
}

func (s storedAtStream) GetLastMsgForSubject(ctx context.Context, subject string) (*jetstream.RawStreamMsg, error) {
	if err := s.counted(); err != nil {
		return nil, err
	}
	return s.restamped(s.Stream.GetLastMsgForSubject(ctx, subject))
}

func (s storedAtStream) counted() error {
	read := s.reads.Add(1)
	if s.before != nil {
		return s.before(read)
	}
	return nil
}

func (s storedAtStream) restamped(message *jetstream.RawStreamMsg, err error) (*jetstream.RawStreamMsg, error) {
	if err != nil {
		return nil, err
	}
	restamped := *message
	restamped.Time = s.stored[message.Sequence]
	return &restamped, nil
}

// newestRig is a stream of Dispatch and GitHub messages, each stored at the time the test gives
// it (storedAtStream), whose newest Dispatch event past a gap the repair reads (newestPastGap).
type newestRig struct {
	t      *testing.T
	js     jetstream.JetStream
	stream jetstream.Stream
	stored map[uint64]time.Time
	// dispatched is every Dispatch message published, by its stream sequence: its event id, 0 for
	// one that names none.
	dispatched map[uint64]int64
	last       uint64
}

func newNewestRig(t *testing.T) *newestRig {
	t.Helper()
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return &newestRig{t: t, js: js, stream: stream, stored: map[uint64]time.Time{}, dispatched: map[uint64]int64{}}
}

func (r *newestRig) publish(subject string, data []byte, at time.Time) uint64 {
	r.t.Helper()
	seq := publish(r.t, r.js, subject, data).Sequence
	r.stored[seq], r.last = at, seq
	return seq
}

// dispatch publishes the envelope of Dispatch event id, stored at at.
func (r *newestRig) dispatch(id int64, at time.Time) uint64 {
	r.t.Helper()
	seq := r.publish(issueSubject("CAPTURE-3"), fmt.Appendf(nil, `{"event_id":"dispatch-%d"}`, id), at)
	r.dispatched[seq] = id
	return seq
}

// serverStarted publishes Dispatch's announcement of a fleet start, a Dispatch message that names
// no event (startup.Subject, whose event_id is dispatch-server-started-<commit>-<seq>), stored at
// at.
func (r *newestRig) serverStarted(at time.Time) uint64 {
	r.t.Helper()
	seq := r.publish("notifications.dispatch.server.started", fmt.Appendf(nil, `{"event_id":"dispatch-server-started-0123abc-%d"}`, len(r.dispatched)), at)
	r.dispatched[seq] = 0
	return seq
}

// github publishes a GitHub message, stored at at.
func (r *newestRig) github(at time.Time) uint64 {
	r.t.Helper()
	return r.publish("notifications.github.pull_request", []byte(`{"action":"opened"}`), at)
}

// newest reads the newest Dispatch event past a gap whose durable starts at stream sequence start,
// with progress as the repair keeps it, and answers it, the error, and how many message reads it
// made.
func (r *newestRig) newest(start uint64, progress *repairProgress, before func(read int64) error) (int64, int64, error) {
	r.t.Helper()
	reads := &atomic.Int64{}
	consumers := &Consumers{stream: storedAtStream{Stream: r.stream, stored: r.stored, before: before, reads: reads}}
	newest, err := consumers.newestPastGap(r.t.Context(), record.IntakeEpoch{StartSeq: start}, progress)
	return newest, reads.Load(), err
}

// largest is the largest event id among the Dispatch messages from stream sequence start on.
func (r *newestRig) largest(start uint64) int64 {
	var largest int64
	for seq, id := range r.dispatched {
		if seq >= start {
			largest = max(largest, id)
		}
	}
	return largest
}

// The read of the newest Dispatch event past a gap costs one reorder window of messages, however
// old the gap is and however often the daemon restarts: Dispatch publishes out of id order only
// within dispatchReorderWindow, so the largest id lies among the Dispatch messages stored in the
// window before the stream's last Dispatch message that names an event. The stream holds 72
// hours, a message every two minutes, every third a GitHub message, each pair of Dispatch events
// published out of id order; the gap's durable starts 24 hours before the last message. A first
// read, and the read of a daemon restarted (whose progress starts empty), each find the largest id
// with at most the window's Dispatch messages, the search for where the window starts (about log2
// of the messages past the gap) and two reads more. So does a read once Dispatch's announcement of
// a fleet start, which names no event, ends the stream two hours after the last event, with one
// search more for the last message before it that names one.
func TestTheNewestReadOfADayOldGapReadsOneReorderWindow(t *testing.T) {
	t.Parallel()
	r := newNewestRig(t)
	const step = 2 * time.Minute
	first := time.Now().Add(-72 * time.Hour)
	var at, lastDispatch time.Time
	var events int64
	for k := range int64(72 * time.Hour / step) {
		at = first.Add(time.Duration(k) * step)
		if k%3 == 2 {
			r.github(at)
			continue
		}
		events++
		id := 1000 + events + 1
		if events%2 == 0 {
			id = 1000 + events - 1
		}
		r.dispatch(id, at)
		lastDispatch = at
	}
	var start uint64
	for seq := uint64(1); seq <= r.last; seq++ {
		if !r.stored[seq].Before(at.Add(-24 * time.Hour)) {
			start = seq
			break
		}
	}
	var past, window int64
	for seq := range r.dispatched {
		if seq >= start {
			past++
			if !r.stored[seq].Before(lastDispatch.Add(-dispatchReorderWindow)) {
				window++
			}
		}
	}
	bound := window + int64(bits.Len64(r.last-start+1)) + 2
	want := r.largest(start)
	check := func(read string, bound int64) {
		t.Helper()
		newest, reads, err := r.newest(start, &repairProgress{}, nil)
		if err != nil || newest != want {
			t.Fatalf("%s answered %d, %v; want %d", read, newest, err, want)
		}
		t.Logf("%s made %d reads of the stream's messages: %d Dispatch messages past the gap, %d of them in the window, a bound of %d", read, reads, past, window, bound)
		if reads > bound {
			t.Errorf("%s made %d reads of the stream's messages, want at most %d: one reorder window (%d Dispatch messages) of the %d Dispatch messages past a gap a day old, and the search for where it starts",
				read, reads, bound, window, past)
		}
	}
	check("the first read", bound)
	check("the read after a restart", bound)
	r.serverStarted(lastDispatch.Add(2 * time.Hour))
	check("the read after a fleet start's announcement", bound+int64(bits.Len64(r.last-start+1))+1)
}

// The read of the newest Dispatch event past a gap answers the largest id the full read of every
// message past the gap answers, under the reorder window's assumption, and never 0 while the
// stream holds a Dispatch event past the gap: on a stream quiet for days; with the largest id inside
// the window before the last message, or one window before it; when Dispatch's announcements of a
// fleet start, which name no event, end the stream, for less than a window or for more; and while
// the stream's oldest messages expire. With no Dispatch event past the gap it answers 0, and a read
// that fails is its error.
func TestTheNewestReadFindsTheLargestIDPastTheGap(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, row := range []struct {
		name string
		// lay publishes the stream's messages and answers the stream sequence the gap's durable
		// starts at.
		lay func(r *newestRig) (start uint64)
		// want is the newest the read answers, from the stream laid out; -1 is the largest id
		// past the gap.
		want    int64
		before  func(r *newestRig) func(read int64) error
		wantErr []string
	}{
		{name: "a stream quiet for days, its largest id not its last message's", want: -1,
			lay: func(r *newestRig) uint64 {
				quiet := now.Add(-50 * time.Hour)
				r.dispatch(1, quiet)
				start := r.github(quiet.Add(time.Minute))
				for i, id := range []int64{2, 3, 9, 4, 5} {
					r.dispatch(id, quiet.Add(time.Duration(2+i)*time.Minute))
				}
				return start
			}},
		{name: "no Dispatch event past the gap", want: 0,
			lay: func(r *newestRig) uint64 {
				for id := int64(1); id <= 5; id++ {
					r.dispatch(id, now.Add(time.Duration(id-10)*time.Minute))
				}
				start := r.github(now.Add(-4 * time.Minute))
				r.github(now.Add(-2 * time.Minute))
				return start
			}},
		{name: "an out-of-order tail inside the window", want: 100,
			lay: func(r *newestRig) uint64 {
				start := r.dispatch(50, now.Add(-3*time.Hour))
				r.dispatch(90, now.Add(-65*time.Minute))
				r.dispatch(100, now.Add(-50*time.Minute))
				for i, id := range []int64{60, 70, 80} {
					r.github(now.Add(time.Duration(-40+20*i)*time.Minute - time.Second))
					r.dispatch(id, now.Add(time.Duration(-40+20*i)*time.Minute))
				}
				return start
			}},
		{name: "the largest id stored one window before the last message", want: 100,
			lay: func(r *newestRig) uint64 {
				start := r.dispatch(10, now.Add(-2*time.Hour))
				r.dispatch(100, now.Add(-dispatchReorderWindow))
				r.dispatch(90, now)
				return start
			}},
		{name: "a fleet start's announcement ends the stream, half a window after the last event", want: 400,
			lay: func(r *newestRig) uint64 {
				start := r.dispatch(10, now.Add(-3*time.Hour))
				r.dispatch(400, now.Add(-50*time.Minute))
				r.dispatch(300, now)
				r.serverStarted(now.Add(30 * time.Minute))
				return start
			}},
		{name: "fleet starts' announcements end the stream for more than a window", want: 500,
			lay: func(r *newestRig) uint64 {
				start := r.dispatch(10, now.Add(-3*time.Hour))
				r.dispatch(500, now.Add(-2*time.Hour))
				r.serverStarted(now)
				r.serverStarted(now.Add(10 * time.Minute))
				return start
			}},
		{name: "the stream's oldest messages expire mid-read", want: -1,
			lay: func(r *newestRig) uint64 {
				for i := range int64(200) {
					id := 1000 + i
					if i == 170 {
						id = 5000
					}
					r.dispatch(id, now.Add(time.Duration(i-199)*time.Minute))
				}
				return 1
			},
			// The third read is the first of the search for where the window starts; the
			// window holds the last 61 messages, from stream sequence 140.
			before: func(r *newestRig) func(int64) error {
				return func(read int64) error {
					if read == 3 {
						return r.stream.Purge(r.t.Context(), jetstream.WithPurgeSequence(121))
					}
					return nil
				}
			}},
		{name: "a read that fails", wantErr: []string{"read the Dispatch messages the stream holds past the gap", "nats: timeout"},
			lay: func(r *newestRig) uint64 {
				for i := range int64(50) {
					r.dispatch(100+i, now.Add(time.Duration(i-49)*time.Minute))
				}
				return 1
			},
			before: func(*newestRig) func(int64) error {
				return func(read int64) error {
					if read == 3 {
						return errors.New("nats: timeout")
					}
					return nil
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newNewestRig(t)
			start := row.lay(r)
			want := row.want
			if want == -1 {
				want = r.largest(start)
			}
			var before func(int64) error
			if row.before != nil {
				before = row.before(r)
			}
			newest, _, err := r.newest(start, &repairProgress{}, before)
			if row.wantErr != nil {
				if err == nil || !containsAll(err.Error(), row.wantErr) {
					t.Fatalf("the read answered %d, %v; want an error naming %q", newest, err, row.wantErr)
				}
				return
			}
			if err != nil || newest != want {
				t.Fatalf("the read answered %d, %v; want %d", newest, err, want)
			}
		})
	}
}

func containsAll(text string, parts []string) bool {
	for _, part := range parts {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}

// A consumer's first epoch takes as its cursor the id of the last Dispatch message the stream holds
// that names an event, not 0 when Dispatch's announcement of a fleet start, which names none, ends
// the stream: with 0 the epoch would take the no-cursor path (the boot's listing and catch-up) if
// it lost its durable before its first checkpoint. Events 1 to 3 reach the stream, then two
// announcements, before the consumer is first made; its first epoch's cursor is event 3.
func TestAConsumersFirstCursorIsTheLastEventBeforeAFleetStartsAnnouncement(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.publishEvents(t, "CAPTURE-3", 1, 3)
	for n := range 2 {
		publish(t, r.js, "notifications.dispatch.server.started", fmt.Appendf(nil, `{"event_id":"dispatch-server-started-0123abc-%d"}`, n))
	}
	r.open(t)
	var epochs int
	var cursor *int64
	testwait.Eventually(t, "the consumer's first epoch is recorded", func() bool {
		err := r.pool.QueryRow(t.Context(), `select count(*) over (), checkpoint_dispatch_id from intake_epochs where consumer = $1 order by epoch desc limit 1`,
			r.name).Scan(&epochs, &cursor)
		return err == nil
	})
	if epochs != 1 || cursor == nil || *cursor != 3 {
		got := "none"
		if cursor != nil {
			got = fmt.Sprint(*cursor)
		}
		t.Fatalf("the consumer has %d epochs, the first's cursor %s; want one, its cursor event 3, the last before the announcements", epochs, got)
	}
}
