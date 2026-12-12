package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// brokenLog is a fake Dispatch global log that answers every read but one whose window holds an id
// of its broken range (from through to, inclusive): a read after an id below `to` that asks for
// events reaching `from` fails, as a log that cannot serve those events does, whether or not it
// holds them.
type brokenLog struct {
	h        *dispatchHistory
	from, to int64
}

func (b *brokenLog) read(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
	if after < b.to && after+int64(limit) >= b.from {
		return nil, fmt.Errorf("Dispatch answered 500 for a page of its log holding events %d to %d", b.from, b.to)
	}
	return b.h.log(ctx, after, limit)
}

// runRecords are the consumer's repair records of runs of Dispatch's global log that could not be
// read (unreadableRunMessage), by subject, with whether each is given up.
func runRecords(t *testing.T, r *lossRig) map[string]bool {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select subject, given_up_at is not null from intake_failures
		where consumer = $1 and origin = 'repair' and stored_at = $2 order by stream_seq`, r.name, unreadAt)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	records := map[string]bool{}
	for rows.Next() {
		var subject []byte
		var given bool
		if err := rows.Scan(&subject, &given); err != nil {
			t.Fatal(err)
		}
		records[string(subject)] = given
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

// runGiveUpID is the id of the given-up record of the run subject names.
func runGiveUpID(t *testing.T, r *lossRig, subject string) int64 {
	t.Helper()
	var id int64
	if err := r.pool.QueryRow(t.Context(), `select id from intake_failures
		where consumer = $1 and origin = 'repair' and subject = $2 and given_up_at is not null`, r.name, []byte(subject)).Scan(&id); err != nil {
		t.Fatalf("read the given-up record of %s: %v", subject, err)
	}
	return id
}

// losePastThree checks events 1 to 3 in, then loses the durable and the stream's messages 4 to 9,
// as every repair test of a Dispatch gap does.
func losePastThree(t *testing.T, r *lossRig, handler Handler) {
	t.Helper()
	r.checkpoint(t, r.name, handler, func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	r.lose(t, r.name, func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 4, 8)
		return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
	})
}

// A replay of a run reads the run alone, so an event past it that the log still cannot read does
// not fail the replay: with events 5 and 9 unreadable, the repair gives up each as its own run;
// event 5 then reads again while event 9 does not, and a replay of event 5's run applies it.
func TestAReplayOfARunReadsOnlyTheRun(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 2, time.Second
	losePastThree(t, r, seqWrites())
	five, nine := &brokenLog{h: r.h, from: 5, to: 5}, &brokenLog{h: r.h, from: 9, to: 9}
	r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if _, err := five.read(ctx, after, limit); err != nil {
			return nil, err
		}
		return nine.read(ctx, after, limit)
	}
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	if got, want := runRecords(t, r), map[string]bool{"dispatch-log:5": true, "dispatch-log:9": true}; !equalRecords(got, want) {
		t.Fatalf("run records = %v, want %v: each unreadable event is its own run", got, want)
	}
	five.from, five.to = 0, 0
	answer, err := giveUpsOf(t, r.pool, r.spec, seqWrites()).Replay(t.Context(), record.IntakeSelector{ID: runGiveUpID(t, r, "dispatch-log:5")}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
		t.Fatalf("the replay of event 5's run answered %+v (%v), want it applied: a replay reads its own run alone, and event 9 is past it", answer, err)
	}
	if got := writeHandlers(t, r.pool); !slices.Contains(got, "5") {
		t.Fatalf("applied %v, want event 5 among them", got)
	}
}

// A replay of a run applies no issue event older than an issue event of its issue the daemon
// applied, as the repair applies none (repairItem.superseded): event 4 of CAPTURE-3, at sequence 4,
// is unreadable while event 5 of the same issue applies, so the replay of event 4's run skips it
// and closes its record with nothing applied.
func TestAReplayOfARunSkipsAnEventOlderThanAnAppliedEventOfItsIssue(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 2, time.Second
	r.checkpoint(t, r.name, mirroredSeqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	r.lose(t, r.name, func() uint64 {
		r.publishEvents(t, "CAPTURE-3", 4, 8)
		return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
	})
	broken := &brokenLog{h: r.h, from: 4, to: 4}
	r.spec.ReadDispatchLog = broken.read
	defer runConsumers(t, r.open(t), mirroredSeqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	id := runGiveUpID(t, r, "dispatch-log:4")
	broken.from, broken.to = 0, 0
	answer, err := giveUpsOf(t, r.pool, r.spec, mirroredSeqWrites()).Replay(t.Context(), record.IntakeSelector{ID: id}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayNoFact {
		t.Fatalf("the replay of event 4's run answered %+v (%v), want no fact: event 4 is older than event 5 of its issue, which applied", answer, err)
	}
	if got := writeHandlers(t, r.pool); slices.Contains(got, "4") {
		t.Fatalf("applied %v, want event 4 left out: it is older than an applied issue event of its issue", got)
	}
}

// An own-project event of a run that does not decode is given up at the bound as a failing event
// is, and the replay goes on past it: with events 5 and 6 unreadable and event 5 undecodable once
// the log answers, the replay of the run gives event 5 up with a record of its own and applies
// event 6.
func TestAReplayOfARunGivesUpAnEventThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
	losePastThree(t, r, seqWrites())
	broken := &brokenLog{h: r.h, from: 5, to: 6}
	r.spec.ReadDispatchLog = broken.read
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	id := runGiveUpID(t, r, "dispatch-log:5-6")
	// Event 5 now reads, and is of this project, and does not decode.
	r.h.put(5, "CAPTURE-3", json.RawMessage(`{"id":5,"issue_key":"CAPTURE-3","project":"CAPTURE","seq":5,"type":"issue.updated","created_at":"`+nowStamp()+`","payload":"not an object"}`))
	broken.from, broken.to = 0, 0
	answer, err := giveUpsOf(t, r.pool, r.spec, seqWrites()).Replay(t.Context(), record.IntakeSelector{ID: id}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
		t.Fatalf("the replay of the run answered %+v (%v), want it applied: event 5 is given up and event 6 applies", answer, err)
	}
	if got := writeHandlers(t, r.pool); !slices.Contains(got, "6") || slices.Contains(got, "5") {
		t.Fatalf("applied %v, want event 6 among them and event 5 left out", got)
	}
	var reason string
	if err := r.pool.QueryRow(t.Context(), `select coalesce(give_up_reason, '') from intake_failures
		where consumer = $1 and origin = 'repair' and stream_seq = 5 and stored_at <> $2`, r.name, unreadAt).Scan(&reason); err != nil || reason != "bound" {
		t.Fatalf("event 5's own record holds give-up %q, %v; want it given up at the bound", reason, err)
	}
}

// An own-project event that does not decode is given up on its own record wherever it sits in the
// run, the run's last event among them, and the run's record is closed in that same replay: with
// events 5 and 6 unreadable and event 6 undecodable once the log answers, one replay applies event
// 5, gives event 6 up and leaves no open record of the run behind.
func TestAReplayOfARunGivesUpItsLastEventThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
	losePastThree(t, r, seqWrites())
	broken := &brokenLog{h: r.h, from: 5, to: 6}
	r.spec.ReadDispatchLog = broken.read
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	id := runGiveUpID(t, r, "dispatch-log:5-6")
	// Event 6, the run's last, now reads, and is of this project, and does not decode.
	r.h.put(6, "CAPTURE-3", json.RawMessage(`{"id":6,"issue_key":"CAPTURE-3","project":"CAPTURE","seq":6,"type":"issue.updated","created_at":"`+nowStamp()+`","payload":"not an object"}`))
	broken.from, broken.to = 0, 0
	answer, err := giveUpsOf(t, r.pool, r.spec, seqWrites()).Replay(t.Context(), record.IntakeSelector{ID: id}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
		t.Fatalf("the replay of the run answered %+v (%v), want it applied: event 5 applies and event 6 is given up", answer, err)
	}
	var closed bool
	if err := r.pool.QueryRow(t.Context(), `select closed_at is not null from intake_failures where id = $1`, id).Scan(&closed); err != nil || !closed {
		t.Fatalf("the run's record is closed = %t, %v; want it closed by the same replay that gave its last event up", closed, err)
	}
	if got := writeHandlers(t, r.pool); !slices.Contains(got, "5") || slices.Contains(got, "6") {
		t.Fatalf("applied %v, want event 5 among them and event 6 left out", got)
	}
	var reason string
	if err := r.pool.QueryRow(t.Context(), `select coalesce(give_up_reason, '') from intake_failures
		where consumer = $1 and origin = 'repair' and stream_seq = 6 and stored_at <> $2`, r.name, unreadAt).Scan(&reason); err != nil || reason != "bound" {
		t.Fatalf("event 6's own record holds give-up %q, %v; want it given up at the bound", reason, err)
	}
}

// A run's record closes once the run is read again: with events 5 and 6 unreadable, a daemon leaves
// the run's record open at one try; event 6 then reads, so the run is event 5 alone, which gets its
// own record and is given up, and the old record of the longer run is closed, leaving no open row
// behind.
func TestARunRecordClosesWhenItsRunIsMeasuredAgain(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 2, time.Second
	losePastThree(t, r, seqWrites())
	earlier := unreadableRunMessage(r.spec.Project, r.name, unreadableRun{after: 4, through: 6})
	if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().NoteFailure(t.Context(), tx, earlier, 1, "an earlier daemon's try of the run 5-6", time.Now())
		return err
	}); err != nil {
		t.Fatalf("record the earlier daemon's try: %v", err)
	}
	broken := &brokenLog{h: r.h, from: 5, to: 5}
	r.spec.ReadDispatchLog = broken.read
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	if got, want := runRecords(t, r), map[string]bool{"dispatch-log:5": true}; !equalRecords(got, want) {
		t.Fatalf("run records = %v, want %v: the record of the run 5-6, read again as event 5 alone, is closed", got, want)
	}
}

// A run longer than the search reaches is given up in parts, so the repair goes on instead of
// holding the gap with no bound while Dispatch answers its other reads: with events 5 to 1100
// unreadable, the first part is the search's own reach, and the second is the rest of the run.
func TestARunLongerThanTheSearchIsGivenUpInParts(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
	losePastThree(t, r, seqWrites())
	for id := int64(1101); id <= 1105; id++ {
		r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
	}
	broken := &brokenLog{h: r.h, from: 5, to: 1100}
	r.spec.ReadDispatchLog = broken.read
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, 10*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	capped := fmt.Sprintf("dispatch-log:5-%d", 4+repairPage)
	want := map[string]bool{capped: true, fmt.Sprintf("dispatch-log:%d-1100", 5+repairPage): true}
	if got := runRecords(t, r); !equalRecords(got, want) {
		t.Fatalf("run records = %v, want %v: the run is given up in parts, the first the search's own reach", got, want)
	}
	applied := writeHandlers(t, r.pool)
	for id := 1101; id <= 1105; id++ {
		if !slices.Contains(applied, strconv.Itoa(id)) {
			t.Fatalf("applied %v, want every event after the run (1101 to 1105) among them", applied)
		}
	}
	if note, givenUp := latestGap(t, r.pool, r.name); !givenUp || !strings.Contains(note, "2 given up") {
		t.Fatalf("the gap closed with note %q, given up %t; want it given up, its note counting both parts of the run", note, givenUp)
	}
}

// equalRecords says whether two maps of run records hold the same subjects with the same give-ups.
func equalRecords(got, want map[string]bool) bool {
	if len(got) != len(want) {
		return false
	}
	for subject, given := range want {
		if other, ok := got[subject]; !ok || other != given {
			return false
		}
	}
	return true
}
