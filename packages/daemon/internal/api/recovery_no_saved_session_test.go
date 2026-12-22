package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestNoWriteFreshSessionCommitsBeforeRestartingPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		rejectCommit     bool
		moveStoredLaunch bool
	}{
		{name: "committed mark sends one restart"},
		{name: "failed commit sends no restart", rejectCommit: true},
		{name: "moved stored launch sends no restart", moveStoredLaunch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const tree, issue = "LEGION-208", "LEGION-209"
			const recovery = record.RecoveryFailedWorker
			facts := &factRecorder{}
			h := freshSessionHarness(t, facts)
			waitingTree(t, h)
			workingIssue(t, h, phase.Implementing)
			slotOf(t, h, issue)
			if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, tree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the tree: %v", err)
			}
			token := freshSessionToken(t, issue, claim.RoleImplementer)
			m, release, created, err := h.supervisor.Create(h.ctx, supervise.Claim{
				Token: token, Project: testProject, Tree: tree, Issue: issue, Role: claim.RoleImplementer,
				State: supervise.StateFailed, Generation: 7, FailureCause: supervise.CauseProviderError,
			}, "role prompt")
			if err != nil || !created {
				t.Fatalf("create the failed worker: created %v, error %v", created, err)
			}
			defer release()
			before := h.stored(token)
			// ReviewHeadHolds tries the machine lock without waiting. Check it answers on
			// this worker when no recovery holds the lock.
			if _, err := m.ReviewHeadHolds(h.ctx); err != nil {
				t.Fatalf("probe the free machine lock: %v", err)
			}
			beforeView := m.View()
			for _, c := range []supervise.Claim{before, beforeView.Claim} {
				if c.State != supervise.StateFailed || c.Generation != 7 || c.Locator != nil || c.Session != "" || c.SessionFile != "" ||
					len(c.LaunchFailureTimes) != 0 || c.Budgets.LaunchFailures != 0 {
					t.Fatalf("preparation would not be a no-op on the fixture claim: %+v", c)
				}
			}
			records := record.NewStore()
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				queued, err := records.QueueRecovery(ctx, tx, token, recovery, 1, "fresh_session", before.Generation, stillClock{}.Now())
				if err == nil && !queued {
					return errors.New("the fixture did not queue a recovery mark")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			readMark := func() (record.RecoveryMark, error) {
				// Use a new transaction so the fact cannot see an uncommitted acting write.
				return store.ReadOnly(h.ctx, h.store.Pool(), "read the recovery mark", func(ctx context.Context, tx pgx.Tx) (record.RecoveryMark, error) {
					mark, found, err := records.RecoveryMark(ctx, tx, token, recovery)
					if err == nil && !found {
						err = errors.New("the fixture recovery mark is missing")
					}
					return mark, err
				})
			}
			queued, err := readMark()
			if err != nil || queued.Outcome != record.RecoveryQueued || queued.ActingLaunch != 0 {
				t.Fatalf("recovery mark before the call = %+v, error %v; want queued at no acting launch", queued, err)
			}
			var markAtFact record.RecoveryMark
			var readAtFactErr error
			sink := applyFunc(func(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
				markAtFact, readAtFactErr = readMark()
				if _, err := m.ReviewHeadHolds(ctx); err != nil {
					t.Errorf("workflow received the restart before the machine released its lock: %v", err)
				}
				return facts.Apply(ctx, tx, fact)
			})

			wantStored := before
			var issueRecords record.Store = records
			if tc.moveStoredLaunch {
				// The issue read runs after the API took its machine snapshot and before
				// it asks the machine to authorize the workflow restart.
				issueRecords = &moveLaunchOnRecoveryIssueRead{Store: records, issue: issue, move: func() error {
					wantStored.Generation++
					return h.store.PutClaim(h.ctx, wantStored)
				}}
			}
			callsBefore := len(h.runtime.Calls())
			issueBefore, outboxBefore := recordedChild(t, h, issue), outboxRows(t, h, issue)
			if issueBefore == nil || !issueBefore.RunsAt(phase.Implementing, claim.RoleImplementer) {
				t.Fatalf("the fixture issue does not have its implementer's running step: %+v", issueBefore)
			}
			var acts int
			var actErr error
			var deferredViolation bool
			moved := errors.New("the bound launch is no longer stored")
			options := RecoveryOptions{BeforeAct: func(ctx context.Context, current supervise.Claim) error {
				acts++
				if _, err := m.ReviewHeadHolds(ctx); !errors.Is(err, supervise.ErrMachineBusy) {
					t.Errorf("BeforeAct did not hold the machine lock: %v", err)
				}
				if current.Token != token || current.Generation != before.Generation ||
					current.State != before.State || current.Session != before.Session || current.Locator != nil {
					t.Errorf("BeforeAct saw a changed claim: %+v; want the failed worker at launch %d without a session", current, before.Generation)
				}
				actErr = store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					_, found, err := record.LockRecoveryClaim(ctx, tx, token, testProject, issue, tree, claim.RoleImplementer, current.Generation)
					if err != nil {
						return err
					}
					if !found {
						return moved
					}
					if err := records.StartRecovery(ctx, tx, token, recovery, 1, current.Generation); err != nil {
						return err
					}
					if tc.rejectCommit {
						_, err := tx.Exec(ctx, `create temp table recovery_commit_probe (
							id int constraint recovery_commit_probe_duplicate unique deferrable initially deferred
						) on commit drop; insert into recovery_commit_probe values (1), (1)`)
						if err != nil {
							return fmt.Errorf("plant the deferred commit error: %w", err)
						}
						deferredViolation = true
					}
					return nil
				})
				return actErr
			}}
			r := mustRecoveries(t, Options{
				Supervisor: h.supervisor, Project: testProject, DispatchProject: testDispatchProject,
				Pool: h.store.Pool(), Record: issueRecords, Decisions: h.decisions, Handlers: []intake.Handler{sink},
			})
			answer, started, refusal := r.FreshSession(h.ctx, token, supervise.AskedByDaemon, options)
			if acts != 1 {
				t.Errorf("BeforeAct ran %d times, want once", acts)
			}
			if got := len(h.runtime.Calls()); got != callsBefore {
				t.Errorf("the API called the runtime %d times; want no call beyond the fixture's %d", got, callsBefore)
			}
			if after := m.View(); !reflect.DeepEqual(after, beforeView) {
				t.Errorf("the API changed the machine: before %+v, after %+v", beforeView, after)
			}
			if after := h.stored(token); !reflect.DeepEqual(after, wantStored) {
				t.Errorf("the API changed the claim record: want %+v, got %+v", wantStored, after)
			}
			applied := facts.recorded()
			if !tc.rejectCommit && !tc.moveStoredLaunch {
				if actErr != nil || !started || refusal != nil || answer.PhaseNotRestarted != "" {
					t.Errorf("fresh session = %+v, started %v, refusal %+v, acting error %v; want a successful handoff", answer, started, refusal, actErr)
				}
				want := intake.RestartPhase{Issue: issue, Role: claim.RoleImplementer, Claim: token, FreshSession: true, Asker: supervise.AskedByDaemon}
				if len(applied) != 1 || applied[0] != want {
					t.Errorf("workflow received %#v; want just %#v", applied, want)
				}
				if readAtFactErr != nil || markAtFact.Outcome != record.RecoveryActing || markAtFact.ActingLaunch != before.Generation {
					t.Errorf("workflow received the restart with mark %+v, read error %v; want acting at launch %d", markAtFact, readAtFactErr, before.Generation)
				}
				return
			}

			if tc.rejectCommit {
				var pgErr *pgconn.PgError
				if !deferredViolation || !errors.As(actErr, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "recovery_commit_probe_duplicate" {
					t.Errorf("the acting write returned %v; want the deferred constraint to reject its commit", actErr)
				}
			} else if !errors.Is(actErr, moved) || wantStored.Generation != before.Generation+1 {
				t.Errorf("the acting write returned %v; want the stored launch to have moved from %d to %d", actErr, before.Generation, before.Generation+1)
			}
			if len(applied) != 0 {
				t.Errorf("workflow received %#v after a failed BeforeAct; want no fact", applied)
			}
			if started || refusal == nil || refusal.Status != http.StatusInternalServerError || refusal.Code != "RECOVERY_MARK_UNWRITTEN" ||
				refusal.AfterStop || refusal.SessionLeftBehind != "" || answer.PhaseNotRestarted != "" {
				t.Errorf("fresh session = %+v, started %v, refusal %+v; want 500 RECOVERY_MARK_UNWRITTEN with no partial effect", answer, started, refusal)
			}
			if after, err := readMark(); err != nil || !reflect.DeepEqual(after, queued) {
				t.Errorf("the failed write changed the queued recovery mark: before %+v, after %+v, read error %v", queued, after, err)
			}
			if after := recordedChild(t, h, issue); !reflect.DeepEqual(after, issueBefore) {
				t.Errorf("the refused restart changed the issue: before %+v, after %+v", issueBefore, after)
			}
			if after := outboxRows(t, h, issue); !reflect.DeepEqual(after, outboxBefore) {
				t.Errorf("the refused restart changed outbox counts: before %v, after %v", outboxBefore, after)
			}
		})
	}
}

// moveLaunchOnRecoveryIssueRead lets a separate writer overtake the machine's snapshot; it still
// returns the real issue to the route.
type moveLaunchOnRecoveryIssueRead struct {
	record.Store
	issue string
	move  func() error
}

func (r *moveLaunchOnRecoveryIssueRead) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := r.Store.Issue(ctx, tx, key)
	if err == nil && key == r.issue && r.move != nil {
		move := r.move
		r.move = nil
		err = move()
	}
	return issue, err
}
