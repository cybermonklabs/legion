package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Dispatch durable checkpoints events 1 to 3, is lost, and the stream's retention takes events 4
// to 8 before it is made again: the new durable records the loss as a gap, its fetch waits while
// the repair re-reads the global log, and every event applies once, in order (runRetentionCase).
// The subtests vary one thing each; aa, e and f are a durable of another kind or shape.
func TestRetentionPastTheConsumerRecordsALossAndRepairs(t *testing.T) {
	t.Parallel()
	for _, tc := range retentionCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runRetentionCase(t, tc)
		})
	}
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"aa-idle-gap-fence", testGapBlocksIdleFence},
		{"e-github-max-age", testGitHubRetentionExpiry},
		{"f-wake-gap", testWakeRetentionGap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

// retentionCase is one subtest of TestRetentionPastTheConsumerRecordsALossAndRepairs that loses
// events 4 to 8 of nine Dispatch events, every hook nil when the case does not use it.
type retentionCase struct {
	name string
	// spec changes the consumers' spec.
	spec func(spec *ConsumerSpec)
	// event is Dispatch's event n as it stores and publishes it, given the default: an issue event
	// of CAPTURE-3 on its subject, created now. It answers the subject, the key whose read-back
	// reads it ("" for none) and the event.
	event func(t *testing.T, n int64, subject, key string, raw json.RawMessage) (string, string, json.RawMessage)
	// fail is the error the apply of Dispatch issue seq answers, nil for none.
	fail func(seq int64) error
	// checkpointed runs once events 1 to 3 are checkpointed, while the first consumers still run.
	checkpointed func(t *testing.T, r *lossRig, consumers *Consumers)
	// lost runs once the durable is gone and the stream has dropped events 4 to 8.
	lost func(t *testing.T, r *lossRig, events []retentionEvent)
	// failRead and holdRead decide the repair's reads of the global log (logGate); whileHeld runs
	// while the held read waits, and reads is how many reads the case makes, 0 for any number.
	failRead  func(read int) error
	holdRead  int
	whileHeld func(t *testing.T, r *lossRig, consumers *Consumers)
	reads     int
	// broken is why the run has already failed, checked while the repair runs; "" while it has not.
	broken func(t *testing.T, r *lossRig) string
	// want is what applies, in order; nil is events 1 to 9.
	want []string
	// check checks the case's own outcome once the gap resolved and every event applied.
	check func(t *testing.T, r *lossRig, consumers *Consumers, events []retentionEvent)
}

// retentionEvent is one of a retention case's events, as the stream carries it.
type retentionEvent struct {
	subject  string
	raw      json.RawMessage
	envelope []byte
}

func retentionCases() []retentionCase {
	return []retentionCase{
		{
			name:     "a-retention-repair",
			holdRead: 1,
			whileHeld: func(t *testing.T, r *lossRig, consumers *Consumers) {
				position, err := consumers.DispatchPosition(t.Context())
				if err != nil || !position.Gap || position.Reached(9) || position.Reached(0) {
					t.Fatalf("position with unresolved gap = %+v, %v; want gap and neither Reached(9) nor Reached(0)", position, err)
				}
				var from, to int64
				var reason string
				if err := r.pool.QueryRow(t.Context(), `select gap_from, gap_to, gap_reason from intake_epochs where consumer = $1 order by epoch desc limit 1`,
					r.name).Scan(&from, &to, &reason); err != nil || from != 4 || to != 8 || reason != "retention" {
					t.Fatalf("gap = %d–%d %q, %v; want retention 4–8", from, to, reason, err)
				}
				current, err := r.stream.Consumer(t.Context(), r.name)
				if err != nil {
					t.Fatal(err)
				}
				if info := current.CachedInfo(); info.Delivered.Stream >= 9 {
					t.Fatalf("retained event 9 was fetched during repair: delivered=%d", info.Delivered.Stream)
				}
			},
		},
		foreignDedupeCase(),
		issuePreparationCase(),
		{
			name: "d-log-retries",
			failRead: func(read int) error {
				if read <= 2 {
					return errors.New("Dispatch log is temporarily unavailable")
				}
				return nil
			},
			holdRead: 3,
			whileHeld: func(t *testing.T, r *lossRig, consumers *Consumers) {
				position, err := consumers.DispatchPosition(t.Context())
				if err != nil || !position.Gap || position.Reached(9) {
					t.Fatalf("after two failed reads position=%+v err=%v, want unresolved gap", position, err)
				}
			},
			reads: 3,
		},
		repairGiveUpCase(),
		{
			name: "h-invalid-foreign",
			event: func(t *testing.T, n int64, subject, key string, raw json.RawMessage) (string, string, json.RawMessage) {
				if n != 8 {
					return subject, key, raw
				}
				return "notifications.dispatch.issue.OTHER.OTHER-8.issue.updated", "OTHER-8", json.RawMessage(
					`{"id":8,"issue_key":"OTHER-8","project":"OTHER","seq":8,"type":"issue.updated","created_at":"` + nowStamp() + `","payload":"not an object"}`)
			},
			broken: func(t *testing.T, r *lossRig) string {
				if count := repairFailures(t, r, 8); count != 0 {
					return fmt.Sprintf("invalid foreign event recorded %d repair failures, want none", count)
				}
				return ""
			},
			want: slices.Delete(numbers(1, 9), 7, 8),
			check: func(t *testing.T, r *lossRig, _ *Consumers, _ []retentionEvent) {
				if count := repairFailures(t, r, 8); count != 0 {
					t.Fatalf("invalid foreign event failures = %d; want zero", count)
				}
			},
		},
		{
			name: "i-lost-filters",
			event: func(t *testing.T, n int64, subject, key string, raw json.RawMessage) (string, string, json.RawMessage) {
				if n != 5 {
					return subject, key, raw
				}
				return projectEventSubject("OTH", "project.updated"), "", json.RawMessage(`{"id":5,"project":"OTH","seq":5,"type":"project.updated","created_at":"` + nowStamp() + `","payload":{}}`)
			},
			checkpointed: func(t *testing.T, _ *lossRig, consumers *Consumers) {
				if err := consumers.SetRankProjects(t.Context(), []string{"OTH"}); err != nil {
					t.Fatal(err)
				}
			},
			want: slices.Replace(numbers(1, 9), 4, 5, "project-5"),
			check: func(t *testing.T, r *lossRig, _ *Consumers, _ []retentionEvent) {
				if marked := processedMark(t, r, rankEventID(r.spec.Project, "dispatch-5")); !marked {
					t.Fatal("the lost project update under the old filters has no rank mark")
				}
			},
		},
		originFailureCleanupCase(),
	}
}

// runRetentionCase runs one retentionCase (TestRetentionPastTheConsumerRecordsALossAndRepairs).
func runRetentionCase(t *testing.T, tc retentionCase) {
	t.Helper()
	r := newLossRig(t)
	r.spec.NakDelayCap = 100 * time.Millisecond
	r.spec.RankWatch = func(string, []string) bool { return true }
	if tc.spec != nil {
		tc.spec(&r.spec)
	}
	handler := failingSeqWrites(tc.fail)
	initial := r.open(t)
	stop := runConsumers(t, initial, handler)
	events := make([]retentionEvent, 9)
	for n := int64(1); n <= 9; n++ {
		subject, key, raw := issueSubject("CAPTURE-3"), "CAPTURE-3", r.h.issueEvent(n, "CAPTURE-3", time.Now())
		if tc.event != nil {
			subject, key, raw = tc.event(t, n, subject, key, raw)
		}
		events[n-1] = retentionEvent{subject: subject, raw: raw, envelope: r.h.put(n, key, raw)}
	}
	for _, event := range events[:3] {
		publish(t, r.js, event.subject, event.envelope)
	}
	waitDelivered(t, r.stream, r.name)
	testwait.Eventually(t, "the first three events were checkpointed", func() bool { return storedStreamSeq(t, r.pool, r.name) == 3 })
	if tc.checkpointed != nil {
		tc.checkpointed(t, r, initial)
	}
	stop()
	r.lose(t, r.name, func() uint64 {
		for _, event := range events[3:] {
			publish(t, r.js, event.subject, event.envelope)
		}
		return 9
	})
	if tc.lost != nil {
		tc.lost(t, r, events)
	}
	gate := r.h.gate(tc.failRead, tc.holdRead)
	r.spec.ReadDispatchLog = gate.read
	reopened := r.open(t)
	defer runConsumers(t, reopened, handler)()
	defer gate.open()
	if tc.holdRead != 0 {
		gate.waitHeld(t)
		if tc.whileHeld != nil {
			tc.whileHeld(t, r, reopened)
		}
		gate.open()
	}
	testwait.Eventually(t, "the gap resolved and its events were applied", func() bool {
		if tc.broken != nil {
			if why := tc.broken(t, r); why != "" {
				t.Fatal(why)
			}
		}
		position, err := reopened.DispatchPosition(t.Context())
		return err == nil && !position.Gap && position.Reached(9)
	})
	waitDelivered(t, r.stream, r.name)
	want := tc.want
	if want == nil {
		want = numbers(1, 9)
	}
	if got := writeHandlers(t, r.pool); !slices.Equal(got, want) {
		t.Fatalf("applied %v, want %v", got, want)
	}
	if reads := len(gate.times()); tc.reads != 0 && reads != tc.reads {
		t.Fatalf("log reads = %d, want %d", reads, tc.reads)
	}
	if tc.check != nil {
		tc.check(t, r, reopened, events)
	}
	if !strings.Contains(r.logs.String(), "consumer lost a stream range") {
		t.Fatalf("no coverage-loss warning: %s", r.logs.String())
	}
}

// Event 5 is another project's issue event, a rank cue: its repair writes the rank mark the live
// path writes, so its later stream delivery is acknowledged and not applied again.
func foreignDedupeCase() retentionCase {
	return retentionCase{
		name: "b-foreign-dedupe",
		event: func(t *testing.T, n int64, subject, key string, raw json.RawMessage) (string, string, json.RawMessage) {
			if n != 5 {
				return subject, key, raw
			}
			return "notifications.dispatch.issue.OTHER.OTHER-7.issue.updated", "OTHER-7", json.RawMessage(
				`{"id":5,"issue_key":"OTHER-7","project":"OTHER","seq":5,"type":"issue.updated","created_at":"` + nowStamp() + `","payload":{"key":"OTHER-7","status":"todo","blocked_by":["CAPTURE-3"]}}`)
		},
		want: slices.Replace(numbers(1, 9), 4, 5, "foreign-5"),
		check: func(t *testing.T, r *lossRig, _ *Consumers, events []retentionEvent) {
			mark := rankEventID(r.spec.Project, "dispatch-5")
			if !processedMark(t, r, mark) {
				t.Fatalf("the repaired foreign event's mark %s does not exist; want the rank mark the live path writes", mark)
			}
			seq := publish(t, r.js, events[4].subject, events[4].envelope).Sequence
			waitDelivered(t, r.stream, r.name)
			info, err := r.stream.Consumer(t.Context(), r.name)
			if err != nil || info.CachedInfo().AckFloor.Stream < seq {
				t.Fatalf("foreign redelivery was not acknowledged: %v", err)
			}
			if got, want := writeHandlers(t, r.pool), slices.Replace(numbers(1, 9), 4, 5, "foreign-5"); !slices.Equal(got, want) {
				t.Fatalf("foreign event applied twice: %v", got)
			}
		},
	}
}

// Event 6 is an issue the live path prepares before it applies (PrepareRepository): its repair
// prepares it once, before the apply.
func issuePreparationCase() retentionCase {
	var preparations atomic.Int32
	var unprepared atomic.Bool
	return retentionCase{
		name: "c-issue-preparation",
		spec: func(spec *ConsumerSpec) {
			spec.PrepareRepository = func(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
				if issue.Seq == 6 {
					preparations.Add(1)
				}
				return issue, nil
			}
		},
		event: func(t *testing.T, n int64, subject, key string, raw json.RawMessage) (string, string, json.RawMessage) {
			if n != 6 {
				return subject, key, raw
			}
			return subject, key, editedJSON(t, raw, func(fields map[string]any) {
				payload := fields["payload"].(map[string]any)
				payload["status"], payload["labels"], payload["parent"] = "triage", []string{"legion"}, nil
			})
		},
		fail: func(seq int64) error {
			if seq == 6 && preparations.Load() != 1 {
				unprepared.Store(true)
				return errors.New("event 6 was applied before preparation")
			}
			return nil
		},
		broken: func(*testing.T, *lossRig) string {
			if unprepared.Load() {
				return "event 6 was applied before preparation"
			}
			return ""
		},
		check: func(t *testing.T, _ *lossRig, _ *Consumers, _ []retentionEvent) {
			if got := preparations.Load(); got != 1 {
				t.Fatalf("event 6 preparations = %d, want one", got)
			}
		},
	}
}

// Event 7 always fails: the repair gives it up alone at the bound, with its own record, and the
// gap resolves as given up, its note counting it, which the state shows (ConsumerLag.GivenUpGap).
func repairGiveUpCase() retentionCase {
	var deadline time.Time
	return retentionCase{
		name: "g-repair-give-up",
		spec: func(spec *ConsumerSpec) {
			spec.GiveUpDeliveries, spec.GiveUpAfter = 2, time.Second
		},
		fail: func(seq int64) error {
			if seq == 7 {
				return errors.New("event 7 always fails")
			}
			return nil
		},
		broken: func(*testing.T, *lossRig) string {
			if deadline.IsZero() {
				deadline = time.Now().Add(15 * time.Second)
			}
			if time.Now().After(deadline) {
				return "event 7 did not reach its give-up bound and the gap did not resolve"
			}
			return ""
		},
		want: slices.Delete(numbers(1, 9), 6, 7),
		check: func(t *testing.T, r *lossRig, consumers *Consumers, _ []retentionEvent) {
			var reason string
			if err := r.pool.QueryRow(t.Context(), `select give_up_reason from intake_failures where consumer = $1 and origin = 'repair' and stream_seq = 7`,
				r.name).Scan(&reason); err != nil || reason != "bound" {
				t.Fatalf("event 7 give-up reason = %q, %v; want bound", reason, err)
			}
			note, givenUp := latestGap(t, r.pool, r.name)
			if !givenUp || !strings.Contains(note, "1 given up") {
				t.Fatalf("the gap closed with note %q, given up %t; want it given up, its note counting event 7", note, givenUp)
			}
			lag := consumers.Lag(t.Context())[dispatchDurable]
			if lag.GivenUpGap == nil || lag.GivenUpGap.From != 4 || lag.GivenUpGap.To != 8 || lag.GivenUpGap.Note != note {
				t.Fatalf("the state's given-up gap = %+v, want stream 4–8 with note %q", lag.GivenUpGap, note)
			}
		},
	}
}

// Event 4 fails once in the repair, while a failure of the same event from the stream is open: the
// repair's success clears its own failure and leaves the stream's.
func originFailureCleanupCase() retentionCase {
	var attempts atomic.Int32
	return retentionCase{
		name: "j-origin-failure-cleanup",
		fail: func(seq int64) error {
			if seq == 4 && attempts.Add(1) == 1 {
				return errors.New("event 4 fails once")
			}
			return nil
		},
		lost: func(t *testing.T, r *lossRig, events []retentionEvent) {
			var event repairEvent
			if err := json.Unmarshal(events[3].raw, &event); err != nil {
				t.Fatal(err)
			}
			tx, err := r.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			message := record.IntakeMessage{Project: r.spec.Project, Consumer: r.name, Origin: record.IntakeOriginStream,
				Subject: events[3].subject, StreamSeq: 4, StoredAt: event.CreatedAt, Payload: events[3].raw}
			if _, err := record.NewStore().NoteFailure(t.Context(), tx, message, 1, "unrelated stream failure", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
		},
		check: func(t *testing.T, r *lossRig, _ *Consumers, _ []retentionEvent) {
			var repair, stream int
			if err := r.pool.QueryRow(t.Context(), `select count(*) filter (where origin = 'repair'), count(*) filter (where origin = 'stream')
				from intake_failures where consumer = $1 and stream_seq = 4`, r.name).Scan(&repair, &stream); err != nil || repair != 0 || stream != 1 {
				t.Fatalf("event 4 failures: repair=%d stream=%d err=%v, want 0 and 1", repair, stream, err)
			}
		},
	}
}

// repairFailures counts the Dispatch durable's repair failures of event id.
func repairFailures(t *testing.T, r *lossRig, id int64) int {
	t.Helper()
	var count int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from intake_failures where consumer = $1 and origin = 'repair' and stream_seq = $2`,
		r.name, id).Scan(&count); err != nil {
		t.Fatalf("read event %d's repair failures: %v", id, err)
	}
	return count
}

// processedMark says whether processed_events holds Dispatch's mark id.
func processedMark(t *testing.T, r *lossRig, id string) bool {
	t.Helper()
	var marked bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`, id).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	return marked
}
