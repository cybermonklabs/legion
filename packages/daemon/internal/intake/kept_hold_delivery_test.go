package intake

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestAnInterruptedRecorderCanReplayItsStoredReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		delivered uint64
		age       time.Duration
		deleted   bool
		wantRead  bool
	}{
		{name: "valid hold", delivered: 31, wantRead: true},
		{name: "crash loop", delivered: 32},
		{name: "expired hold", delivered: 31, age: 73 * time.Hour},
		{name: "deleted review", delivered: 31, deleted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const project, key = "CAPTURE", "CAPTURE-1"
			const repo, number = "sjawhar/legion", 42
			const subject = "notifications.github.sjawhar.legion.pr.42"
			now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
			pool := migratedPool(t)
			ctx := t.Context()
			consumer := githubConsumerName(project)
			data := envelopeWithID(t, capturedGitHubEnvelope(t, "pr-opened.json"), "held-opened")
			message := record.IntakeMessage{Project: project, Consumer: consumer, Subject: subject, StreamSeq: 100,
				StoredAt: now, Payload: data, EventSource: "github", EventID: "held-opened"}
			seedFailure(t, pool, message, 29, tc.delivered-1, now.Add(-3*time.Hour))
			records := record.NewStore()
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: project,
					Title: key, Generation: 1, Repo: repo, GitHubRepo: repo, DefaultBranch: "main",
					Phase: phase.Implementing, Status: "in_progress", Rank: "U"}, phase.Implementing); err != nil {
					return err
				}
				if err := record.KeepPullRequestFact(ctx, tx, record.KeptPullRequestFact{Project: project, Repo: repo, Number: number,
					Kind: "review", Source: "github", EventID: "legacy-review", StreamCreated: now.Add(-time.Hour), StreamSeq: 1,
					Fact:   []byte(`{"Repo":"sjawhar/legion","Number":42,"HeadSHA":"reviewed-head","State":"approved","AuthorCanWrite":true}`),
					KeptAt: now.Add(-tc.age)}, message); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update intake_failures set held_review_id =
					(select id from kept_pull_request_facts where event_id = 'legacy-review') where consumer = $1 and stream_seq = 100`, consumer); err != nil {
					return err
				}
				if tc.deleted {
					_, err := tx.Exec(ctx, `delete from kept_pull_request_facts where event_id = 'legacy-review'`)
					return err
				}
				return nil
			}); err != nil {
				t.Fatalf("seed a recorder with a stored hold: %v", err)
			}

			var applied []Fact
			handler := applyFuncHandler(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
				applied = append(applied, fact)
				if _, ok := fact.(PullRequestOpened); ok {
					if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: repo, Number: number,
						Branch: "legion/" + key, HeadSHA: "current-head", State: record.PullRequestOpen, Generation: 1}); err != nil {
						return Result{}, err
					}
					return Result{}, NoteRecorded(ctx, tx, []string{repo}, number)
				}
				return Result{}, nil
			})
			run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			delivery := newDelivery(t, consumer, subject, data, 100, now).deliveredAgain(tc.delivered)
			consumeDelivery(ctx, delivery, run, handler)
			acks, terms, naks := delivery.asked()
			got, found := intakeRecordOf(t, pool, consumer, 100)
			if !tc.wantRead {
				if acks != 0 || terms != 1 || len(naks) != 0 || len(applied) != 0 || !found || got.GiveUpReason != record.GiveUpDidNotEnd {
					t.Fatalf("want a give-up without applying facts, got acks=%d terms=%d naks=%v applied=%+v open failure=%t reason=%q", acks, terms, naks, applied, found, got.GiveUpReason)
				}
				return
			}
			if acks != 1 || terms != 0 || len(naks) != 0 || found {
				t.Fatalf("want the old failure cleared and delivery acknowledged, got acks=%d terms=%d naks=%v open failure=%t", acks, terms, naks, found)
			}
			want := PullRequestReviewRequests{Repo: repo, Number: number, HeadSHA: "reviewed-head"}
			if len(applied) != 2 || applied[1] != want {
				t.Fatalf("applied %+v, want one pull request opened followed by a refresh request %+v", applied, want)
			}
		})
	}
}
