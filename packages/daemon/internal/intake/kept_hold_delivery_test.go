package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// holdDeliveryHandler gives ApplyFact a real kept-review resolver and a controllable apply window.
// It stops or crashes a delivery only after the review has actually been kept: in the read
// (cancel), or in the apply's transaction once the reads succeeded (stopApply, crash). wait ends
// the apply as a wait for the pull request's recording (recordingWait).
type holdDeliveryHandler struct {
	fail      bool
	cancel    context.CancelFunc
	stopApply context.CancelFunc
	crash     bool
	wait      bool
	reads     int
}

func (h *holdDeliveryHandler) Apply(context.Context, pgx.Tx, Fact) (Result, error) {
	if h.crash {
		panic("the apply window crashed")
	}
	if h.stopApply != nil {
		h.stopApply()
		return Result{}, context.Canceled
	}
	if h.wait {
		return Result{}, recordingWait("the test's wait")
	}
	return Result{}, nil
}
func (h *holdDeliveryHandler) ResolveKeptReview(_ context.Context, review PullRequestReview) (PullRequestReview, error) {
	h.reads++
	if h.cancel != nil {
		h.cancel()
	}
	if h.fail {
		return review, errors.New("GitHub answered 502")
	}
	return review, nil
}
func (h *holdDeliveryHandler) PullRequestNames(repo string) []string { return []string{repo} }
func (h *holdDeliveryHandler) Project() string                       { return "CAPTURE" }
func (h *holdDeliveryHandler) GiveUpGoneReview(context.Context, pgx.Tx, string, int64, string) (record.IntakeFailure, bool, error) {
	return record.IntakeFailure{}, false, errors.New("unexpected gone review")
}
func (h *holdDeliveryHandler) Logger() *slog.Logger { return slog.Default() }

// keepReviewRow keeps a person's review of sjawhar/legion#42 for CAPTURE under eventID, as the
// consumer keeps one delivered by message, kept at now, and answers its row's id.
func keepReviewRow(t *testing.T, pool *pgxpool.Pool, message record.IntakeMessage, eventID string, now time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	review, err := json.Marshal(PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 10, Author: "writer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return record.KeepPullRequestFact(ctx, tx, record.KeptPullRequestFact{Project: "CAPTURE", Repo: "sjawhar/legion", Number: 42,
			Kind: "review", Source: "github", EventID: eventID, StreamCreated: now.Add(-time.Hour), StreamSeq: 1, Fact: review, KeptAt: now}, message)
	}); err != nil {
		t.Fatalf("keep the review %s: %v", eventID, err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `select id from kept_pull_request_facts where event_id = $1`, eventID).Scan(&id); err != nil {
		t.Fatalf("read the kept review %s: %v", eventID, err)
	}
	return id
}

// An interruption of a held recorder's delivery after its hold was recorded, as the test plays it:
// a crash in the read (the delivery noted and never handled), a stop in the read, and a crash or a
// stop in the apply's transaction once the reads succeeded.
type holdInterruption int

const (
	crashInRead holdInterruption = iota
	stopInRead
	crashInApply
	stopInApply
)

// A held recorder stays retryable after one delivery a stop or a crash interrupted, wherever it
// lands: in its first held read, in a later read, or in the apply's transaction after the reads
// succeeded, where the hold stays until that transaction commits and deletes the open failure. The
// delivery after it must retry. It is given up as did-not-end where the review passed its bound,
// where the review was deleted, and at a second delivery in a row that did not end, in the read or
// in the apply (the deep audit's Minors at 8732f79d and 1c66a50f,
// https://github.com/cybermonklabs/legion/pull/9402#issuecomment-7722502154 and
// #issuecomment-7725125650).
//
// Controls: remove the marker lookup, and the crash and first-stop runs give up; omit the
// stop-time write, and the first stop's hold is lost; exempt every delivery that did not end while
// the hold stands (no gap rule in noteRedelivery), and both crash loops retry; clear the hold in a
// transaction of its own once the reads succeed (c15ddf9c's clearHold), and the stop in the apply
// gives the recorder up.
func TestAHeldRecorderSurvivesAStoppedOrCrashedDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                        string
		firstStop, expired, deleted bool
		interrupted                 []holdInterruption
		givenUp                     bool
	}{
		{name: "stop during the first held read", firstStop: true, interrupted: []holdInterruption{crashInRead}},
		{name: "stop during the read", interrupted: []holdInterruption{stopInRead}},
		{name: "crash during the read", interrupted: []holdInterruption{crashInRead}},
		{name: "a crash loop during held reads", interrupted: []holdInterruption{crashInRead, crashInRead}, givenUp: true},
		{name: "the review passed its bound", expired: true, interrupted: []holdInterruption{crashInRead}, givenUp: true},
		{name: "the kept review is deleted", deleted: true, interrupted: []holdInterruption{crashInRead}, givenUp: true},
		{name: "crash in the apply after the reads succeeded", interrupted: []holdInterruption{crashInApply}},
		{name: "stop in the apply after the reads succeeded", interrupted: []holdInterruption{stopInApply}},
		{name: "a crash loop in the apply", interrupted: []holdInterruption{crashInApply, crashInApply}, givenUp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedOwnedIntakeIssue(t, pool, "CAPTURE-208")
			now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
			consumer := githubConsumerName("CAPTURE")
			const subject = "notifications.github.sjawhar.legion.pr.42"
			data := envelopeWithID(t, bytes.ReplaceAll(capturedGitHubEnvelope(t, "pr-opened.json"), []byte("LEGION-208"), []byte("CAPTURE-208")), "held-opened")
			message := record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject, StreamSeq: 100, StoredAt: now, Payload: data, EventSource: "github", EventID: "held-opened"}
			keepReviewRow(t, pool, message, "kept-review", now)
			seedFailure(t, pool, message, 28, 28, now.Add(-3*time.Hour))
			run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			run.spec.ReadGitHubFailureOwner = func(_ context.Context, sequence uint64, id string) (dispatchwire.IntakeOwner, error) {
				if sequence != 100 || id != "held-opened" {
					t.Fatalf("owner read = (%d, %q); want (100, held-opened)", sequence, id)
				}
				return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerIssue, Issue: "CAPTURE-208"}, nil
			}
			h := &holdDeliveryHandler{fail: true}
			first := newDelivery(t, consumer, subject, data, 100, now).deliveredAgain(29)
			firstCtx, cancelFirst := context.WithCancel(context.Background())
			defer cancelFirst()
			if tc.firstStop {
				h.cancel = cancelFirst
			}
			consumeDelivery(firstCtx, first, run, h)
			h.cancel = nil
			if _, terms, naks := first.asked(); terms != 0 || len(naks) != 1 || h.reads != 1 {
				t.Fatalf("first hold: reads=%d terms=%d naks=%v", h.reads, terms, naks)
			}
			var marked bool
			if err := pool.QueryRow(context.Background(), `select held_review_id is not null from intake_failures
				where consumer = $1 and stream_seq = 100`, consumer).Scan(&marked); err != nil || !marked {
				t.Fatalf("the held read recorded its marker = %t, error %v", marked, err)
			}
			if tc.expired {
				if _, err := pool.Exec(context.Background(), `update kept_pull_request_facts set kept_at = $1 where event_id = 'kept-review'`, now.Add(-73*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.deleted {
				if _, err := pool.Exec(context.Background(), `delete from kept_pull_request_facts where event_id = 'kept-review'`); err != nil {
					t.Fatal(err)
				}
				var cleared bool
				if err := pool.QueryRow(context.Background(), `select held_review_id is null from intake_failures
					where consumer = $1 and stream_seq = 100`, consumer).Scan(&cleared); err != nil || !cleared {
					t.Fatalf("deleting the kept review cleared its hold = %t, error %v", cleared, err)
				}
			}
			decoded, err := decodeMessage(subject, "CAPTURE", run.repositories, run.links, data, run.spec.RankWatch)
			if err != nil {
				t.Fatal(err)
			}
			delivered := uint64(30)
			for _, interruption := range tc.interrupted {
				d := first.deliveredAgain(delivered)
				if interruption == crashInRead {
					metadata, _ := d.Metadata()
					if decided, _ := run.noteRedelivery(context.Background(), d, metadata, decoded); decided {
						t.Fatalf("delivery %d was given up before its simulated crash", delivered)
					}
				} else {
					ctx, cancel := context.WithCancel(context.Background())
					switch interruption {
					case stopInRead:
						h.cancel = cancel
					case crashInApply:
						h.fail, h.crash = false, true
					case stopInApply:
						h.fail, h.stopApply = false, cancel
					}
					crashed := false
					func() { defer func() { crashed = recover() != nil }(); consumeDelivery(ctx, d, run, h) }()
					cancel()
					if (interruption == crashInApply) != crashed {
						t.Fatalf("delivery %d crashed %t, want %t", delivered, crashed, interruption == crashInApply)
					}
					if _, terms, _ := d.asked(); terms != 0 {
						t.Fatalf("delivery %d was terminated; want it interrupted", delivered)
					}
					h.cancel, h.stopApply, h.crash, h.fail = nil, nil, false, true
				}
				delivered++
			}
			last := first.deliveredAgain(delivered)
			consumeDelivery(context.Background(), last, run, h)
			_, terms, naks := last.asked()
			got, found := intakeRecordOf(t, pool, consumer, 100)
			if tc.givenUp {
				if !found || !got.GivenUp() || got.GiveUpReason != record.GiveUpDidNotEnd || terms != 1 {
					t.Fatalf("delivery %d: found=%t given=%t reason=%q terms=%d naks=%v; want it given up as did not end", delivered, found, got.GivenUp(),
						got.GiveUpReason, terms, naks)
				}
			} else if !found || got.GivenUp() || terms != 0 || len(naks) != 1 || h.reads < 2 {
				t.Fatalf("delivery %d: found=%t given=%t reason=%q reads=%d terms=%d naks=%v; want retry", delivered, found, got.GivenUp(), got.GiveUpReason,
					h.reads, terms, naks)
			}
		})
	}
}

// A delivery that ends as a wait (waitsForRecording: a review whose pull request was recorded after
// the consumer looked, a recorder whose kept reviews kept changing) is a delivery that ended: its
// end is recorded as a held read's failure is, and it is never given up at the bound (the deep
// audit's Minor at c0ac0841, https://github.com/cybermonklabs/legion/pull/9402#issuecomment-7728664928).
// A held recorder past the bound waits twice in a row, and a recorder past the bound with no hold
// (it failed 29 times for another reason) waits once; the delivery after the waits is handled and
// applies.
//
// Control: nak a wait with no write (consumeMessage's wait branch at c0ac0841), and the next
// delivery reads it as one that did not end: the held recorder is given up after its second wait,
// the other after its one.
func TestADeliveryThatEndsAsAWaitIsOneThatEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		held  bool
		waits int
	}{
		{name: "a held recorder past the bound waits twice", held: true, waits: 2},
		{name: "a recorder past the bound with no hold waits once", waits: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedOwnedIntakeIssue(t, pool, "CAPTURE-208")
			now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
			consumer := githubConsumerName("CAPTURE")
			const subject = "notifications.github.sjawhar.legion.pr.42"
			data := envelopeWithID(t, bytes.ReplaceAll(capturedGitHubEnvelope(t, "pr-opened.json"), []byte("LEGION-208"), []byte("CAPTURE-208")), "waiting-opened")
			message := record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject, StreamSeq: 100, StoredAt: now, Payload: data, EventSource: "github", EventID: "waiting-opened"}
			run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			h := &holdDeliveryHandler{}
			base := newDelivery(t, consumer, subject, data, 100, now)
			delivered := uint64(30)
			if tc.held {
				keepReviewRow(t, pool, message, "kept-review", now)
				seedFailure(t, pool, message, 28, 28, now.Add(-3*time.Hour))
				h.fail = true
				consumeDelivery(context.Background(), base.deliveredAgain(29), run, h)
				h.fail = false
			} else {
				seedFailure(t, pool, message, 29, 29, now.Add(-3*time.Hour))
			}
			h.wait = true
			for range tc.waits {
				d := base.deliveredAgain(delivered)
				consumeDelivery(context.Background(), d, run, h)
				if acks, terms, naks := d.asked(); acks != 0 || terms != 0 || len(naks) != 1 {
					t.Fatalf("the wait at delivery %d asked %d acks, %d terms and naks %v; want one nak", delivered, acks, terms, naks)
				}
				got, found := intakeRecordOf(t, pool, consumer, 100)
				if !found || got.GivenUp() || got.EndedDelivery != int(delivered) {
					t.Errorf("after the wait at delivery %d: found=%t given=%t ended=%d; want an open failure ended at %d", delivered, found, got.GivenUp(),
						got.EndedDelivery, delivered)
				}
				delivered++
			}
			h.wait = false
			last := base.deliveredAgain(delivered)
			consumeDelivery(context.Background(), last, run, h)
			acks, terms, naks := last.asked()
			got, found := intakeRecordOf(t, pool, consumer, 100)
			if acks != 1 || terms != 0 || len(naks) != 0 || found {
				t.Fatalf("delivery %d: %d acks, %d terms, naks %v; record found=%t given=%t reason=%q; want it applied and its failure deleted", delivered, acks,
					terms, naks, found, got.GivenUp(), got.GiveUpReason)
			}
		})
	}
}

func TestAnUnownedRecorderWithAFailedKeptReviewReadIsTerminated(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Now().UTC()
	consumer := githubConsumerName("CAPTURE")
	const subject = "notifications.github.sjawhar.legion.pr.42"
	data := envelopeWithID(t, capturedGitHubEnvelope(t, "pr-opened.json"), "unowned-held-opened")
	keepReviewRow(t, pool, record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject,
		StreamSeq: 5, StoredAt: now.Add(-time.Minute), Payload: data}, "unowned-kept-review", now)
	logs := &lockedBuffer{}
	run := productionRun(t, pool, logs, clocktest.New(now))
	run.spec.ReadGitHubFailureOwner = func(_ context.Context, sequence uint64, id string) (dispatchwire.IntakeOwner, error) {
		if sequence != 100 || id != "unowned-held-opened" {
			t.Fatalf("owner read = (%d, %q); want (100, unowned-held-opened)", sequence, id)
		}
		return dispatchwire.IntakeOwner{Kind: dispatchwire.IntakeOwnerUnowned}, nil
	}
	delivery := newDelivery(t, consumer, subject, data, 100, now)
	handler := &holdDeliveryHandler{fail: true}
	consumeDelivery(context.Background(), delivery, run, handler)
	if handler.reads != 1 {
		t.Fatalf("read the kept review %d times, want its failing read to run before checking the owner", handler.reads)
	}
	if acks, terms, naks := delivery.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
		t.Fatalf("settlement = %d acknowledgements, %d terminations, naks %v; want one termination", acks, terms, naks)
	}
	if failures, notices := intakeRecords(t, pool), readFailureRecipientNotices(t, pool); len(failures) != 0 || len(notices) != 0 || strings.Contains(logs.String(), giveUpLine) {
		t.Fatalf("the unowned failed read left records %+v or notices %+v, or logged a give-up:\n%s", failures, notices, logs)
	}
}

// A held recorder's failure write and a delete of its kept review, at once, both commit (the
// reviewer's P3 at 8732f79d). The failure already names the review, from an earlier held delivery,
// so the delete's on delete set null takes the failure's row after the review's. The test plays the
// delete: it takes the review's row, as a delete does first, and holds it while the failure write
// of the next held delivery runs; once that write waits, the delete runs and commits. The write
// then commits too, recording the delivery with no hold left. Control: take the failure's row before
// the review's (recordFailure's order at 8732f79d), and PostgreSQL aborts one of the two as a
// deadlock (40P01): the delete fails, or the delivery is never recorded.
func TestAHeldFailureWriteAndADeleteOfItsReviewBothCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	seedOwnedIntakeIssue(t, pool, "CAPTURE-208")
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := githubConsumerName("CAPTURE")
	const subject = "notifications.github.sjawhar.legion.pr.42"
	data := envelopeWithID(t, bytes.ReplaceAll(capturedGitHubEnvelope(t, "pr-opened.json"), []byte("LEGION-208"), []byte("CAPTURE-208")), "held-opened")
	message := record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject, StreamSeq: 100, StoredAt: now, Payload: data, EventSource: "github", EventID: "held-opened"}
	reviewID := keepReviewRow(t, pool, message, "kept-review", now)
	seedFailure(t, pool, message, 29, 29, now.Add(-3*time.Hour))
	if _, err := pool.Exec(ctx, `update intake_failures set held_review_id = $1 where consumer = $2 and stream_seq = 100`, reviewID, consumer); err != nil {
		t.Fatalf("mark the failure held by the review: %v", err)
	}
	run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
	delivery := newDelivery(t, consumer, subject, data, 100, now).deliveredAgain(30)
	metadata, _ := delivery.Metadata()
	decoded, err := decodeMessage(subject, "CAPTURE", run.repositories, run.links, data, run.spec.RankWatch)
	if err != nil {
		t.Fatal(err)
	}
	deleter, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deleter.Rollback(ctx) }()
	if _, err := deleter.Exec(ctx, `select 1 from kept_pull_request_facts where id = $1 for update`, reviewID); err != nil {
		t.Fatalf("take the review's row as its delete does: %v", err)
	}
	hold := &KeptReviewHold{PullRequest: PullRequestLink{Repo: "sjawhar/legion", Number: 42}, Source: "github", EventID: "kept-review",
		Err: errors.New("GitHub answered 502"), rowID: reviewID}
	written := make(chan struct{})
	go func() {
		defer close(written)
		run.failed(ctx, delivery, metadata, decoded, nakOutcome("apply the opened", "nak the opened", hold))
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the failure write never waited on the review's row")
		}
	}
	if _, err := deleter.Exec(ctx, `delete from kept_pull_request_facts where id = $1`, reviewID); err != nil {
		t.Fatalf("the review's delete while the failure write waits: %v; want it run", err)
	}
	if err := deleter.Commit(ctx); err != nil {
		t.Fatalf("commit the review's delete: %v", err)
	}
	select {
	case <-written:
	case <-time.After(20 * time.Second):
		t.Fatal("the failure write did not end")
	}
	got, found := intakeRecordOf(t, pool, consumer, 100)
	if !found || got.GivenUp() || got.EndedDelivery != 30 {
		t.Fatalf("the record: found %t, given up %t, ended at delivery %d; want delivery 30 recorded: the failure write committed", found, got.GivenUp(), got.EndedDelivery)
	}
	var cleared bool
	if err := pool.QueryRow(ctx, `select held_review_id is null from intake_failures where consumer = $1 and stream_seq = 100`, consumer).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("the hold after its review's delete is cleared = %t, error %v", cleared, err)
	}
}
