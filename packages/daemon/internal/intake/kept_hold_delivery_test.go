package intake

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// holdDeliveryHandler gives ApplyFact a real kept-review resolver and a controllable apply window.
// It stops or crashes a delivery only after the review has actually been kept.
type holdDeliveryHandler struct {
	fail   bool
	cancel context.CancelFunc
	crash  bool
	reads  int
}

func (h *holdDeliveryHandler) Apply(context.Context, pgx.Tx, Fact) (Result, error) {
	if h.crash {
		panic("the apply window crashed")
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
func (h *holdDeliveryHandler) GiveUpGoneReview(context.Context, pgx.Tx, int64, string) (record.IntakeFailure, bool, error) {
	return record.IntakeFailure{}, false, errors.New("unexpected gone review")
}
func (h *holdDeliveryHandler) Logger() *slog.Logger { return slog.Default() }

// A held recorder stays retryable after a stop or a crash in its next read. The review resolver
// fails before ApplyFact opens its transaction; the test stops the first held read, stops a later
// one, or simulates a crash after redelivery was noted. A later delivery must retry. Removing the
// marker lookup makes the crash cases give up; omitting the stop-time write loses the first hold.
// The expired review, deleted review and crash after successful reads must still give up.
func TestAHeldRecorderSurvivesAStoppedOrCrashedDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                          string
		firstStop, stop, expired, deleted, applyCrash bool
	}{
		{name: "stop during the first held read", firstStop: true},
		{name: "stop during the read", stop: true},
		{name: "crash during the read"},
		{name: "the review passed its bound", expired: true},
		{name: "the kept review is deleted", deleted: true},
		{name: "crash after the reads succeeded", applyCrash: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
			consumer := githubConsumerName("CAPTURE")
			const subject = "notifications.github.sjawhar.legion.pr.42"
			data := envelopeWithID(t, capturedGitHubEnvelope(t, "pr-opened.json"), "held-opened")
			message := record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject, StreamSeq: 100, StoredAt: now, Payload: data, EventSource: "github", EventID: "held-opened"}
			review, err := json.Marshal(PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 10, Author: "writer"})
			if err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
				return record.KeepPullRequestFact(context.Background(), tx, record.KeptPullRequestFact{Project: "CAPTURE", Repo: "sjawhar/legion", Number: 42,
					Kind: "review", Source: "github", EventID: "kept-review", StreamCreated: now.Add(-time.Hour), StreamSeq: 1, Fact: review, KeptAt: now}, message)
			}); err != nil {
				t.Fatal(err)
			}
			seedFailure(t, pool, message, 28, 28, now.Add(-3*time.Hour))
			run := productionRun(t, pool, &lockedBuffer{}, func() time.Time { return now })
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
			second := first.deliveredAgain(30)
			if tc.stop || tc.applyCrash {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tc.stop {
					h.cancel = cancel
				}
				if tc.applyCrash {
					h.fail, h.crash = false, true
				}
				crashed := false
				func() { defer func() { crashed = recover() != nil }(); consumeDelivery(ctx, second, run, h) }()
				if tc.applyCrash && !crashed {
					t.Fatal("the apply window was not reached")
				}
				h.cancel, h.crash, h.fail = nil, false, true
			} else {
				decoded, err := decodeMessage(subject, "CAPTURE", run.repositories, run.links, data, run.spec.RankWatch)
				if err != nil {
					t.Fatal(err)
				}
				metadata, _ := second.Metadata()
				if decided, _ := run.noteRedelivery(context.Background(), second, metadata, decoded); decided {
					t.Fatal("the 30th delivery was given up before the simulated crash")
				}
			}
			third := first.deliveredAgain(31)
			consumeDelivery(context.Background(), third, run, h)
			_, terms, naks := third.asked()
			got, found := intakeRecordOf(t, pool, consumer, 100)
			if tc.expired || tc.deleted || tc.applyCrash {
				if !found || !got.GivenUp() || got.GiveUpReason != record.GiveUpDidNotEnd || terms != 1 {
					t.Fatalf("unheld delivery: found=%t given=%t reason=%q terms=%d naks=%v", found, got.GivenUp(), got.GiveUpReason, terms, naks)
				}
			} else if !found || got.GivenUp() || terms != 0 || len(naks) != 1 || h.reads < 2 {
				t.Fatalf("held delivery: found=%t given=%t reason=%q reads=%d terms=%d naks=%v; want retry", found, got.GivenUp(), got.GiveUpReason, h.reads, terms, naks)
			}
		})
	}
}
