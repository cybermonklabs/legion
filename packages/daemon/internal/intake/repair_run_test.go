package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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

func TestAReplayOfAHeldRepairRecordWaitsForRelease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  bool
		held string
	}{
		{"single event", false, "CAPTURE-3"},
		{"first event of a run", true, "CAPTURE-3"},
		{"last event of a run", true, "CAPTURE-4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLossRig(t)
			ctx := t.Context()
			const issue = "CAPTURE-3"
			at := time.Now()
			event := r.h.issueEvent(5, issue, at)
			r.h.put(5, issue, event)
			msg := repairEventMessage(r.spec.Project, r.name, repairItemOf(r.spec, repairEvent{ID: 5, Issue: issue, Type: "issue.updated", CreatedAt: at}, event))
			want := []string{"5"}
			if tc.run {
				const later = "CAPTURE-4"
				r.h.put(6, later, r.h.issueEvent(6, later, at))
				msg = unreadableRunMessage(r.spec.Project, r.name, unreadableRun{after: 4, through: 6})
				want = append(want, "6")
			}
			var given record.IntakeFailure
			if err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				failed, err := records.NoteFailure(ctx, tx, msg, 2, "the original repair failed", at)
				if err != nil {
					return err
				}
				var gaveUp bool
				given, gaveUp, err = records.GiveUpIntakeMessage(ctx, tx, r.spec.Project, failed.ID, record.GiveUpBound, "the original repair failed", at)
				if err == nil && !gaveUp {
					return fmt.Errorf("repair failure %d was not given up", failed.ID)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}

			replay := giveUpsOf(t, r.pool, r.spec, seqWrites())
			replay.held = func(key string) bool { return key == tc.held }
			selector := record.IntakeSelector{ID: given.ID}
			answer, err := replay.Replay(ctx, selector, "operator")
			if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayFailed || answer.Remaining != 1 ||
				!strings.Contains(answer.Replayed[0].Error, (&ReplayHeldError{Issue: tc.held}).Error()) {
				t.Errorf("replay with admission holding %s = %+v, %v; want it refused and its record still open", tc.held, answer, err)
			}
			if applied := writeHandlers(t, r.pool); len(applied) != 0 {
				t.Errorf("replay applied %v before the hold was released; want none", applied)
			}
			var records int
			if err := r.pool.QueryRow(ctx, `select count(*) from intake_failures where project = $1 and origin = 'repair'`, r.spec.Project).Scan(&records); err != nil || records != 1 {
				t.Fatalf("repair records during the hold = %d, %v; want only the original record", records, err)
			}
			replay.held = func(string) bool { return false }
			answer, err = replay.Replay(ctx, selector, "operator")
			if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied || answer.Remaining != 0 {
				t.Fatalf("replay after release = %+v, %v; want it applied and its record closed", answer, err)
			}
			if applied := writeHandlers(t, r.pool); !slices.Equal(applied, want) {
				t.Fatalf("after release replay applied %v, want %v", applied, want)
			}
		})
	}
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

// An own-project event of a run that does not decode is given up at once, whatever the bound, since
// no later try of its bytes decodes, and the replay goes on past it: with events 5 and 6 unreadable
// and event 5 undecodable once the log answers, one replay under the production bound gives event 5
// up with a record of its own and applies event 6.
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
	r.h.put(5, "CAPTURE-3", undecodableIssueEvent(5))
	broken.from, broken.to = 0, 0
	answer, err := giveUpsOf(t, r.pool, productionBound(r.spec), seqWrites()).Replay(t.Context(), record.IntakeSelector{ID: id}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
		t.Fatalf("the replay of the run answered %+v (%v), want it applied: event 5 is given up and event 6 applies", answer, err)
	}
	if got := writeHandlers(t, r.pool); !slices.Contains(got, "6") || slices.Contains(got, "5") {
		t.Fatalf("applied %v, want event 6 among them and event 5 left out", got)
	}
	if reason, tries := repairRecordOf(t, r, 5); reason != string(record.GiveUpUndecodable) || tries != 1 {
		t.Fatalf("event 5's own record holds give-up %q after %d tries; want it given up as undecodable at its first", reason, tries)
	}
}

// An own-project event that does not decode is given up on its own record at once wherever it sits
// in the run, the run's last event among them, and the run's record is closed in that same replay:
// with events 5 and 6 unreadable and event 6 undecodable once the log answers, one replay under the
// production bound (21 tries and an hour) applies event 5, gives event 6 up and leaves no open
// record of the run behind.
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
	r.h.put(6, "CAPTURE-3", undecodableIssueEvent(6))
	broken.from, broken.to = 0, 0
	answer, err := giveUpsOf(t, r.pool, productionBound(r.spec), seqWrites()).Replay(t.Context(), record.IntakeSelector{ID: id}, "operator")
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
	if reason, tries := repairRecordOf(t, r, 6); reason != string(record.GiveUpUndecodable) || tries != 1 {
		t.Fatalf("event 6's own record holds give-up %q after %d tries; want it given up as undecodable at its first", reason, tries)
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

// A run longer than a page, the most one read of the log serves, is given up in parts of a page,
// so the repair goes on instead of holding the gap while Dispatch answers a read past the run,
// whatever the log's first event does: with events 5 to 1100 unreadable, the repair gives up 5-1004
// and then 1005-1100, the first part starting below event 9, the first event the stream holds past
// the gap, and applies the events after the run. With event 1, the log's first, unreadable too, it
// gives event 1 up alone first. The gap's end is the first message past the gap that names a
// Dispatch event, so one that names none ahead of event 9 (the live path gives it up as
// undecodable) does not hide it.
func TestARunLongerThanAPageIsGivenUpInParts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// first is whether event 1, the log's first, cannot be read either.
		first bool
		// poison is whether a message that names no Dispatch event comes first past the gap.
		poison bool
	}{
		{name: "events 5 to 1100 cannot be read"},
		{name: "event 1, the log's first, cannot be read either", first: true},
		{name: "a message that names no event comes first past the gap", first: true, poison: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLossRig(t)
			r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
			r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
			r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
			r.lose(t, r.name, func() uint64 {
				r.publishEvents(t, "CAPTURE-3", 4, 8)
				nine := func() uint64 { return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence }
				if !row.poison {
					return nine()
				}
				keep := publish(t, r.js, issueSubject("CAPTURE-3"), []byte(`{`)).Sequence
				nine()
				return keep
			})
			for id := int64(1101); id <= 1105; id++ {
				r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
			}
			run := &brokenLog{h: r.h, from: 5, to: 1100}
			r.spec.ReadDispatchLog = run.read
			want := map[string]bool{fmt.Sprintf("dispatch-log:5-%d", 4+repairPage): true, fmt.Sprintf("dispatch-log:%d-1100", 5+repairPage): true}
			if row.first {
				first := &brokenLog{h: r.h, from: 1, to: 1}
				r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
					if _, err := first.read(ctx, after, limit); err != nil {
						return nil, err
					}
					return run.read(ctx, after, limit)
				}
				want["dispatch-log:1"] = true
			}
			defer runConsumers(t, r.open(t), seqWrites())()
			closed := testwait.Holds(testwait.Bounded(t, 30*time.Second, 10*time.Second), 50*time.Millisecond, func() bool {
				return openGaps(t, r.pool, r.name) == 0
			})
			if got := runRecords(t, r); !closed || !equalRecords(got, want) {
				t.Fatalf("gap closed %t, run records %v; want it closed with %v: the run given up a page at a time", closed, got, want)
			}
			applied := writeHandlers(t, r.pool)
			for id := 1101; id <= 1105; id++ {
				if !slices.Contains(applied, strconv.Itoa(id)) {
					t.Fatalf("applied %v, want every event after the run (1101 to 1105) among them", applied)
				}
			}
			if note, givenUp := latestGap(t, r.pool, r.name); !givenUp || !strings.Contains(note, fmt.Sprintf("%d given up", len(want))) {
				t.Fatalf("the gap closed with note %q, given up %t; want it given up, its note counting the %d records", note, givenUp, len(want))
			}
		})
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

// undecodableIssueEvent is issue event id of CAPTURE-3 as the log holds it, created now, whose
// payload is no object, so it does not decode as an event of this project.
func undecodableIssueEvent(id int64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":"CAPTURE-3","project":"CAPTURE","seq":%d,"type":"issue.updated","created_at":"%s","payload":"not an object"}`,
		id, id, nowStamp()))
}

// productionBound is spec with the bound a failed message is given up at in production (21 tries
// and an hour), which a give-up at once must not wait for.
func productionBound(spec ConsumerSpec) ConsumerSpec {
	spec.GiveUpDeliveries, spec.GiveUpAfter = defaultGiveUpDeliveries, defaultGiveUpAfter
	return spec
}

// repairRecordOf is the reason and try count of the repair record of event id itself, not of a run
// holding it (unreadAt).
func repairRecordOf(t *testing.T, r *lossRig, id int64) (reason string, tries int) {
	t.Helper()
	if err := r.pool.QueryRow(t.Context(), `select coalesce(give_up_reason, ''), deliveries from intake_failures
		where consumer = $1 and origin = 'repair' and stream_seq = $2 and stored_at <> $3`, r.name, id, unreadAt).Scan(&reason, &tries); err != nil {
		t.Fatalf("read the repair record of event %d: %v", id, err)
	}
	return reason, tries
}

// A log that answers only reads near its start is down as far as the repair can tell, however its
// first event reads: the gap is kept with no record, the failure named at each try, and it closes
// once the log answers. Dispatch answers every read of events 1 to 4 and fails every read reaching
// past event 4, past the log's end among them; once it answers again, the repair applies events 5
// to 8 and gives nothing up. A repair that judged the log by its first event gave up part after
// part of ids past the log's end.
func TestALogThatAnswersOnlyNearItsStartKeepsTheGapWithNoRecord(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
	losePastThree(t, r, seqWrites())
	var answering atomic.Bool
	r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if !answering.Load() && after+int64(limit) > 4 {
			return nil, fmt.Errorf("Dispatch answered 503 for the page of its log after event %d", after)
		}
		return r.h.log(ctx, after, limit)
	}
	defer runConsumers(t, r.open(t), seqWrites())()
	const failed = "intake: coverage repair failed; the gap remains open and the repair is tried again"
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 20*time.Millisecond, "three tries of the repair, or a record", func() bool {
		return strings.Count(r.logs.String(), failed) >= 3 || len(runRecords(t, r)) != 0
	})
	if got := runRecords(t, r); len(got) != 0 {
		t.Fatalf("run records = %v, want none: no read past event 4 answers, so the log is down as far as the repair can tell", got)
	}
	if open := openGaps(t, r.pool, r.name); open != 1 {
		t.Fatalf("open gaps = %d, want the gap kept while the log answers no read past event 4", open)
	}
	answering.Store(true)
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	if got := runRecords(t, r); len(got) != 0 {
		t.Fatalf("run records = %v, want none once the log answers", got)
	}
	if note, givenUp := latestGap(t, r.pool, r.name); givenUp {
		t.Fatalf("the gap closed as given up, note %q; want it closed with every lost event applied", note)
	}
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want events 1 to 9", got)
	}
}

// Every run record holds a run one read of the log serves: a replay reads its run in one read, and
// Dispatch serves at most a page (dispatch.HTTPClient.EventLogPage refuses more). Events 5 to 1010
// are unreadable, a run the search measures longer than a page: the repair gives it up as 5-1004
// and 1005-1010, and once the log answers, a replay of each ends without failing, event 5 to 8
// applied.
func TestEveryRunRecordHoldsARunOneReadServes(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
	losePastThree(t, r, seqWrites())
	for id := int64(1011); id <= 1015; id++ {
		r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
	}
	broken := &brokenLog{h: r.h, from: 5, to: 1010}
	r.spec.ReadDispatchLog = broken.read
	stop := runConsumers(t, r.open(t), seqWrites())
	closed := testwait.Holds(testwait.Bounded(t, 30*time.Second, 10*time.Second), 50*time.Millisecond, func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	stop()
	want := map[string]bool{fmt.Sprintf("dispatch-log:5-%d", 4+repairPage): true, fmt.Sprintf("dispatch-log:%d-1010", 5+repairPage): true}
	if got := runRecords(t, r); !closed || !equalRecords(got, want) {
		t.Fatalf("gap closed %t, run records %v; want it closed with %v: a run is given up a page at a time", closed, got, want)
	}
	broken.from, broken.to = 0, 0
	for subject := range want {
		answer, err := giveUpsOf(t, r.pool, r.spec, seqWrites()).Replay(t.Context(), record.IntakeSelector{ID: runGiveUpID(t, r, subject)}, "operator")
		if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome == ReplayFailed {
			t.Fatalf("the replay of %s answered %+v (%v), want it to end: its run is one read of the log", subject, answer, err)
		}
	}
	if got := sortedWrites(t, r.pool); len(got) < 9 || !slices.Equal(got[:9], numbers(1, 9)) {
		t.Fatalf("applied %v, want events 1 to 9 first, events 5 to 8 by the replay", got)
	}
}

// No part of a run whose end only an empty page marks starts past the first event the stream holds
// past the gap: an empty page is a read past the log's end, so the run may run on through ids the
// log never held, and beyond the gap's end the repair reads only for an event Dispatch published
// late. The log holds events to 2600, the stream holds event 9 first past the gap and event 2600,
// published live, last, and events 5 to 2600 cannot be read: the repair gives up the part 5-1004,
// which starts below event 9, and then keeps the gap, saying why, rather than give up a part past
// it.
func TestNoPartOfARunStartsPastTheGapsEnd(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
	losePastThree(t, r, seqWrites())
	for id := int64(10); id < 2600; id++ {
		r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
	}
	r.h.publish(r.js, 2600, "CAPTURE-3")
	broken := &brokenLog{h: r.h, from: 5, to: 2600}
	r.spec.ReadDispatchLog = broken.read
	defer runConsumers(t, r.open(t), seqWrites())()
	const kept = "event 9 is the first event the stream holds past the gap"
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 20*time.Millisecond, "two tries kept the gap, or a second part", func() bool {
		return strings.Count(r.logs.String(), kept) >= 2 || len(runRecords(t, r)) > 1
	})
	want := map[string]bool{fmt.Sprintf("dispatch-log:5-%d", 4+repairPage): true}
	if got := runRecords(t, r); !equalRecords(got, want) {
		t.Fatalf("run records = %v, want %v: no part starts past event 9", got, want)
	}
	if open := openGaps(t, r.pool, r.name); open != 1 {
		t.Fatalf("open gaps = %d, want the gap kept", open)
	}
	requireLogLine(t, r.logs, "intake: coverage repair failed; the gap remains open and the repair is tried again", kept)
}

// A run a read past it answers with an event is real, so it is given up in parts wherever they
// start, the gap's end no bound to them: in a log of 2,500 events whose stream holds event 9 first
// past the gap, a run of events 10 to 1510, all past the gap's end, is given up as 10-1009 and
// 1010-1510, and a run of events 5 to 2100, across it, as 5-1004, 1005-2004 and 2005-2100. The gap
// closes, and event 9, which the stream holds, and event 2500, published live once the repair
// began, apply.
func TestARunAReadPastItAnswersIsGivenUpInPartsPastTheGapsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		from, to int64
		want     []string
	}{
		{name: "past the gap's end", from: 10, to: 1510, want: []string{"dispatch-log:10-1009", "dispatch-log:1010-1510"}},
		{name: "across the gap's end", from: 5, to: 2100, want: []string{"dispatch-log:5-1004", "dispatch-log:1005-2004", "dispatch-log:2005-2100"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLossRig(t)
			r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
			r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
			losePastThree(t, r, seqWrites())
			for id := int64(10); id < 2500; id++ {
				r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
			}
			broken := &brokenLog{h: r.h, from: row.from, to: row.to}
			r.spec.ReadDispatchLog = broken.read
			defer runConsumers(t, r.open(t), seqWrites())()
			r.h.publish(r.js, 2500, "CAPTURE-3")
			closed := testwait.Holds(testwait.Bounded(t, 60*time.Second, 10*time.Second), 50*time.Millisecond, func() bool {
				return openGaps(t, r.pool, r.name) == 0
			})
			want := map[string]bool{}
			for _, subject := range row.want {
				want[subject] = true
			}
			if got := runRecords(t, r); !closed || !equalRecords(got, want) {
				t.Fatalf("gap closed %t, run records %v; want it closed with %v: a read past the run answered an event, so the run is real", closed, got, want)
			}
			testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "events 9 and 2500 applied", func() bool {
				applied := writeHandlers(t, r.pool)
				return slices.Contains(applied, "9") && slices.Contains(applied, "2500")
			})
		})
	}
}

// A repair gives up at once an event of this project that does not decode, rather than holding the
// gap, and Dispatch's fetch with it, until the bound: its bytes are what every try reads. Under the
// production bound, with event 6 undecodable as the log holds it, the gap closes with event 6 given
// up as undecodable on its own record and events 4, 5, 7 and 8 applied.
func TestARepairGivesUpAtOnceAnEventThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 50*time.Millisecond, 200*time.Millisecond
	r.spec = productionBound(r.spec)
	losePastThree(t, r, seqWrites())
	r.h.put(6, "CAPTURE-3", undecodableIssueEvent(6))
	defer runConsumers(t, r.open(t), seqWrites())()
	if !testwait.Holds(testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, func() bool {
		return openGaps(t, r.pool, r.name) == 0
	}) {
		t.Fatalf("the gap is still open, want it closed with event 6 given up at once; logs:\n%s", r.logs)
	}
	if reason, tries := repairRecordOf(t, r, 6); reason != string(record.GiveUpUndecodable) || tries != 1 {
		t.Fatalf("event 6's record holds give-up %q after %d tries; want it given up as undecodable at its first", reason, tries)
	}
	if got := sortedWrites(t, r.pool); !slices.Equal(got, []string{"1", "2", "3", "4", "5", "7", "8", "9"}) {
		t.Fatalf("applied %v, want events 1 to 9 but event 6", got)
	}
}
