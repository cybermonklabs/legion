package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineRequestKeepsOneOutboxRowAndOneAnswer(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := time.Now().UTC()
	records := NewStore()
	const issue = "TEST-1"
	const id = "00000000-0000-4000-8000-000000000009"
	wire := []byte(`{"request_id":"00000000-0000-4000-8000-000000000009","run_epoch":2,"mode_epoch":3,"expected_revision":4,"authority_epoch":1,"session_attempt":"00000000-0000-4000-8000-000000000008"}`)
	request := EngineRequest{ID: id, Issue: issue, Kind: "architect_authority", RunEpoch: 2, ModeEpoch: 3, ExpectedRevision: 4, Body: wire}
	queue := func(end error) (int64, error) {
		t.Helper()
		var row int64
		err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row, err = QueueEngineRequest(ctx, tx, records, request, now)
			if err != nil {
				return err
			}
			return end
		})
		return row, err
	}
	counts := func(want int) {
		t.Helper()
		var requests, posts int
		err := pool.QueryRow(ctx, `select (select count(*) from engine_requests where issue_key = $1),
			(select count(*) from outbox where issue = $1 and kind = 'engine_request')`, issue).Scan(&requests, &posts)
		if err != nil || requests != want || posts != want {
			t.Fatalf("requests = %d, posts = %d, error %v; want %d of each", requests, posts, err, want)
		}
	}
	rollback := errors.New("fixture aborts the caller's transaction")
	if _, err := queue(rollback); !errors.Is(err, rollback) {
		t.Fatalf("queue before rollback: %v", err)
	}
	counts(0)
	row, err := queue(nil)
	if err != nil || row <= 0 {
		t.Fatalf("queue: row %d, error %v", row, err)
	}
	if replay, err := queue(nil); err != nil || replay != row {
		t.Fatalf("queue replay: row %d, error %v; want row %d", replay, err, row)
	}
	counts(1)
	reason := "authority_stale"
	answer := engineevent.EngineHTTPAnswer{RequestID: id, RequestKind: request.Kind, Answer: "refused", Reason: &reason, CurrentRevision: 8}
	settle := func(issue string, answer engineevent.EngineHTTPAnswer, want bool) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			changed, err := SettleEngineRequest(ctx, tx, issue, answer, now)
			if err == nil && changed != want {
				t.Fatalf("settle %s on %s changed %t; want %t", answer.Answer, issue, changed, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	settle("TEST-2", answer, false)
	settle(issue, answer, true)
	settle(issue, engineevent.EngineHTTPAnswer{RequestID: id, RequestKind: request.Kind, Answer: "committed", CurrentRevision: 9}, false)
	got, found, err := ReadEngineRequest(ctx, pool, id)
	if err != nil || !found || got.State != "refused" || got.Answer.CurrentRevision != 8 || got.Answer.Reason == nil || *got.Answer.Reason != reason ||
		got.ModeEpoch != 3 || got.OutboxID != row || string(got.Body) != string(wire) {
		t.Fatalf("stored request = %+v, found %t, error %v", got, found, err)
	}
}

func TestEngineRetirementKeepsDeliveryAndTeardownWithoutRelistingStaleStarts(t *testing.T) {
	for _, typedFirst := range []bool{false, true} {
		name := "legacy first"
		if typedFirst {
			name = "typed first"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedStore(t).Pool()
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			now := time.Now().UTC()
			records := NewStore()
			const issue = "TEST-19"
			transact := func(apply func(pgx.Tx) error) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(_ context.Context, tx pgx.Tx) error { return apply(tx) }); err != nil {
					t.Fatal(err)
				}
			}
			project := func(tx pgx.Tx, status string, epoch int64) error {
				_, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: issue, Project: "TEST",
					Status: status, RunEpoch: epoch, Revision: epoch, Mode: "a1", ModeEpoch: 1, Legion: true, AppliedEventSeq: epoch})
				return err
			}
			queue := func(tx pgx.Tx, kind OutboxKind, body string, epoch int64) int64 {
				t.Helper()
				var id int64
				err := tx.QueryRow(ctx, `insert into outbox (issue, kind, payload, attempts, next_at, last_error, created_at)
					values ($1, $2, $3, 0, $4, '', $4) returning id`, issue, kind, body, now).Scan(&id)
				if err != nil {
					t.Fatal(err)
				}
				if epoch != 0 {
					if _, err := tx.Exec(ctx, `update outbox set run_epoch = $2 where id = $1`, id, epoch); err != nil {
						t.Fatal(err)
					}
				}
				return id
			}
			var stale, teardown, delivery int64
			legacy := func(tx pgx.Tx) {
				teardown = queue(tx, OutboxKindIssueSuspend, `{"generation":1}`, 1)
				delivery = queue(tx, OutboxKindDispatchMessage, `{"body":"Run stopped"}`, 1)
			}
			transact(func(tx pgx.Tx) error {
				if err := project(tx, "in_progress", 1); err != nil {
					return err
				}
				if err := records.PutStanding(ctx, tx, Issue{Key: issue, Tree: issue, Project: "TEST", Title: issue,
					Repo: "example/widgets", GitHubRepo: "example/widgets", DefaultBranch: "main",
					Generation: 1, Status: "in_progress", Phase: phase.Implementing}, PhaseCopy{Phase: phase.Implementing}); err != nil {
					return err
				}
				stale = queue(tx, OutboxKindSupervise, `{"op":"start","generation":1}`, 1)
				if !typedFirst {
					legacy(tx)
				}
				return project(tx, "backlog", 2)
			})
			transact(func(tx pgx.Tx) error {
				for _, issueScope := range []string{"", issue} {
					rows, err := records.DueRows(ctx, tx, "TEST", issueScope, []OutboxKind{OutboxKindSupervise}, now)
					if err != nil {
						return err
					}
					if len(rows) != 0 {
						t.Errorf("scope %q listed %d due starts from the stopped run; want none", issueScope, len(rows))
					}
				}
				if _, claimed, err := records.ClaimRow(ctx, tx, stale, now, time.Minute); err != nil || claimed {
					t.Fatalf("claim stale start: claimed %t, error %v", claimed, err)
				}
				if err := RetireEngineRuns(ctx, tx, records, "TEST", issue, now); err != nil {
					return err
				}
				if typedFirst {
					legacy(tx)
				}
				late := queue(tx, OutboxKindRoleMessage, `{"role":"implementer","body":"Work from epoch one"}`, 0)
				if _, claimed, err := records.ClaimRow(ctx, tx, late, now, time.Minute); err != nil || claimed {
					t.Errorf("an old role message queued after the stop was retagged: claimed %t, error %v", claimed, err)
				}
				for _, id := range []int64{teardown, delivery} {
					if _, claimed, err := records.ClaimRow(ctx, tx, id, now, time.Minute); err != nil || !claimed {
						t.Errorf("stop obligation %d: claimed %t, error %v; want claimable", id, claimed, err)
					}
				}
				var queued bool
				if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where id=$1)`, stale).Scan(&queued); err != nil || queued {
					t.Errorf("retired start still queued: %t, error %v", queued, err)
				}
				return nil
			})
		})
	}
}
