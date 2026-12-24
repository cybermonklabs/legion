package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestQueuedWorkBecomesClaimableWhenTheProjectionArrives(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			pool := migratedStore(t).Pool()
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			records := NewStore()
			now := time.Now()
			const issue = "TEST-7"
			var ids []int64
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutStanding(ctx, tx, Issue{Key: issue, Tree: issue, Project: "TEST", Title: issue,
					Repo: "example/widgets", GitHubRepo: "example/widgets", DefaultBranch: "main", LastDispatchSeq: 3,
					Generation: 1, Status: "in_progress", Phase: phase.Implementing}, PhaseCopy{Phase: phase.Implementing}); err != nil {
					return err
				}
				for _, payload := range []OutboxPayload{
					SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1},
					RoleMessage{Role: "legion-test-test-7-architect", Body: "A decision for this run"},
				} {
					row, err := NewOutboxRow(issue, payload, now)
					if err != nil {
						return err
					}
					id, err := records.EnqueueID(ctx, tx, row)
					if err != nil {
						return err
					}
					ids = append(ids, id)
				}
				_, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: issue, Project: "TEST", Status: "in_progress",
					RunEpoch: 2, Revision: 3, Mode: mode, ModeEpoch: 1, Legion: true, AppliedEventSeq: 3})
				if err != nil {
					return err
				}
				return RetireEngineRuns(ctx, tx, records, "TEST", issue, now)
			}); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, claimed, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
					if err == nil && !claimed {
						t.Errorf("epoch 2 %s row %d could not take a lease after its projection arrived", mode, id)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestKnownLegacyRunCanStartWithoutAnEngineProjection(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx := t.Context()
	records := NewStore()
	now := time.Now()
	const key, token, session = "TEST-12", "legion-test-test-12-architect", "legacy-architect"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutStanding(ctx, tx, Issue{
			Key: key, Tree: key, Project: "TEST", Title: key, Repo: "example/widgets", GitHubRepo: "example/widgets",
			DefaultBranch: "main", LastDispatchSeq: 8, DispatchRunEpoch: 3, Generation: 2, Status: "in_progress", Phase: phase.Implementing,
		}, PhaseCopy{Phase: phase.Implementing}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, state, generation, serving_generation,
			session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'test', $2, $2, 'architect', 'ready', 4, 2, $3, '', 0, 0, 0, 0)`, token, key, session); err != nil {
			return err
		}
		c := supervise.Claim{Token: token, Issue: key, Role: claim.RoleArchitect, Generation: 4, ServingGeneration: 2, Session: session}
		run, err := ReadEngineClaimRun(ctx, tx, "TEST", c)
		if err != nil {
			return err
		}
		if run.Projected || !run.Current || !run.ReceiptCurrent {
			t.Errorf("the durable legacy claim is current without a feed projection: %+v", run)
		}
		for _, witness := range []struct {
			epoch int64
			want  bool
		}{{2, false}, {3, true}} {
			row, err := NewOutboxRow(key, RoleMessage{Role: token, Body: "A decision in the current run"}, now)
			if err != nil {
				return err
			}
			row.BindRunEpoch(witness.epoch)
			id, err := records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			_, claimed, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
			if err != nil {
				return err
			}
			if claimed != witness.want {
				t.Errorf("epoch %d row took a lease = %t; want %t", witness.epoch, claimed, witness.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStopKeepsCoreAlertAndMarkedCloseKeepsMessagesToTheLinger(t *testing.T) {
	t.Parallel()
	for _, checked := range []bool{false, true} {
		name := "person close"
		if checked {
			name = "checked close"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedStore(t).Pool()
			ctx := pg.Worker(t.Context(), pg.ClassFacts)
			records := NewStore()
			now := time.Now()
			const issue = "TEST-8"
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: issue, Project: "TEST", Status: "verifying",
					RunEpoch: 1, Revision: 3, Mode: "a1", ModeEpoch: 1, Legion: true, AppliedEventSeq: 3}); err != nil {
					return err
				}
				if err := records.PutStanding(ctx, tx, Issue{Key: issue, Tree: issue, Project: "TEST", Title: issue,
					Repo: "example/widgets", GitHubRepo: "example/widgets", DefaultBranch: "main", LingerUntil: &now,
					Generation: 1, Status: "done", Phase: phase.Done}, PhaseCopy{Phase: phase.Done}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into claims (token,project,tree,issue,role,state,generation,serving_generation,session,session_file,launch_failures,prompt_failures,prompt_retires,uncertain_streak)
					values ('legion-test-test-8-architect','test',$1,$1,'architect','ready',1,1,'architect-session','',0,0,0,0)`, issue); err != nil {
					return err
				}
				ids := map[int64]bool{}
				for _, tc := range []struct {
					payload OutboxPayload
					want    bool
				}{
					{RoleMessage{Role: "legion-test-test-8-architect", Body: "A message to the lingering architect"}, checked},
					{RoleMessage{Role: "legion-test-test-8-implementer", Body: "A message to the stopped worker"}, false},
					{SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1}, false},
					{ControllerNotice{Kind: CoreObligationAlertNotice, Reason: "A core obligation needs attention", Obligation: &ObligationRef{Kind: "start", Subject: issue, Episode: 1}}, true},
				} {
					row, err := NewOutboxRow(issue, tc.payload, now)
					if err != nil {
						return err
					}
					id, err := records.EnqueueID(ctx, tx, row)
					if err != nil {
						return err
					}
					ids[id] = tc.want
				}
				if _, err := PutEngineIssue(ctx, tx, EngineIssue{IssueKey: issue, Project: "TEST", Status: "done",
					RunEpoch: 2, Revision: 4, Mode: "a1", ModeEpoch: 1, Legion: true, AppliedEventSeq: 4}); err != nil {
					return err
				}
				if checked {
					if _, err := tx.Exec(ctx, `update engine_issues set a1_close_epoch = run_epoch where issue_key = $1`, issue); err != nil {
						return err
					}
				}
				if err := RetireEngineRuns(ctx, tx, records, "TEST", issue, now); err != nil {
					return err
				}
				for id, want := range ids {
					row, claimed, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
					if err != nil {
						return err
					}
					if claimed != want {
						t.Errorf("%s row %d (%s) claimable = %t, want %t", name, id, row.Kind, claimed, want)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
