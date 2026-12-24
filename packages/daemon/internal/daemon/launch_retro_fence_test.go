package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A phase retro that already started keeps its session after the issue closes, but only on
// its own claim and entry. Its ordinary step run is ended; the open run_retros row is the
// authority. The refusal cases commit the close after the boot has passed its early checks.
func TestBootRecoveryFencesTheContinuedPhaseRetro(t *testing.T) {
	t.Parallel()
	const entry = startedRetroEntry
	for _, tc := range []struct {
		name               string
		startEntry, opened int64
		otherClaim, resume bool
	}{
		{name: "continued", startEntry: entry, opened: entry, resume: true},
		{name: "no-phase-opener", startEntry: 0, opened: 0},
		{name: "wrong-claim", startEntry: entry, opened: entry, otherClaim: true},
		{name: "wrong-entry", startEntry: entry, opened: entry + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newStartedPhaseRetro(t, tc.startEntry)
			pool, records, st, issue, token := f.pool, f.records, f.st, f.issue, f.token
			at, started, original, work, openPhase := f.at, f.started, f.original, f.work, f.openPhase
			retroAgent := token
			if tc.otherClaim {
				retroAgent = mustClaimToken(t, issue.Key, "other-implementer")
			}

			closeIssue := func(ctx context.Context) error {
				return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					end := func(run record.Run) error {
						if _, changed, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil || !changed {
							return fmt.Errorf("end phase retro at entry %d: changed %t, error %v", run.Entry.Entry, changed, err)
						}
						return nil
					}
					if err := end(original); err != nil {
						return err
					}
					if tc.opened != 0 && (tc.opened != entry || retroAgent != token) {
						replacement, err := openPhase(ctx, tx, retroAgent, tc.opened, at.Add(-time.Second))
						if err != nil {
							return err
						}
						if err := end(replacement); err != nil {
							return err
						}
					}
					closed := issue
					closed.Phase, closed.Status = phase.Done, record.DoneStatus
					if err := records.PutStanding(ctx, tx, closed, record.PhaseCopy{Phase: phase.Done}); err != nil {
						return err
					}
					return records.OpenRetroAfterClose(ctx, tx, issue.Key, issue.Generation, issue.Tree,
						at, started.Add(workflow.RetroAfterCloseBound), retroAgent, tc.opened)
				})
			}
			if tc.resume {
				if err := closeIssue(ctx); err != nil {
					t.Fatalf("close before boot while keeping the retro's exact session: %v", err)
				}
			}

			w := &workflowRuntime{pool: pool, records: records}
			rt := fake.NewRuntime()
			sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
			t.Cleanup(sup.stop)
			var built supervise.Claim
			var closeErr error
			sup.deps = supervise.Deps{
				Runtime: rt, Conns: fake.NewConns(), Store: st, Clock: &hourClock{}, Log: quietLogger(),
				StepStands: w.stepStands, LeftWorkflow: record.OutOfWorkflow,
				Limits: supervise.Limits{LaunchFailures: 1, PromptFailures: 1, PromptRetires: 1},
				Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second,
					Probe: 5 * time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0),
				Specs: finalTaskFenceSpecs{base: recordSpecs{read: w.recordedIssue}, after: func(ctx context.Context, c supervise.Claim) error {
					built = c
					if !tc.resume {
						closeErr = closeIssue(ctx)
					}
					return closeErr
				}},
			}
			parked, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found || !parked.UnfinishedLaunch() || parked.Start != work || parked.Pending != nil {
				t.Fatalf("read the parked phase row without any pending-task permission: found %t, error %v, row %+v", found, err, parked)
			}
			waiting, err := sup.restore(ctx, []supervise.Claim{parked})
			if err != nil || len(waiting) != 1 || waiting[0] != token {
				t.Fatalf("restore unfinished phase retro: %v, %v", waiting, err)
			}
			m, found := sup.Machine(token)
			if !found {
				t.Fatal("boot did not restore the retro's machine")
			}
			if ok, err := m.ReleaseUnfinishedLaunch(ctx); err != nil || !ok {
				t.Fatalf("release the unfinished phase retro: %t, %v", ok, err)
			}
			relaunchErr := m.Handle(ctx, supervise.RequestSpawn{Claim: token, Unfinished: true})
			if closeErr != nil || built.Start != work || built.LaunchFrom != parked.LaunchFrom || built.Generation != parked.Generation+1 {
				t.Fatalf("the restored phase retro did not pass the earlier checks into spec construction: built %+v, close %v, relaunch %v",
					built, closeErr, relaunchErr)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				closed, err := records.Issue(ctx, tx, issue.Key)
				if err != nil || closed == nil || closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.Generation != issue.Generation {
					return fmt.Errorf("read the closed issue at the same generation: %+v, %v", closed, err)
				}
				open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
				if err != nil || len(open) != 0 {
					return fmt.Errorf("ordinary phase runs must be ended: %v, %v", open, err)
				}
				retro, err := records.RunRetro(ctx, tx, issue.Key, issue.Generation)
				if err != nil || retro == nil || !retro.Open() || retro.Agent != retroAgent || retro.Entry != tc.opened {
					return fmt.Errorf("read the surviving retro at claim %s entry %d: %+v, %v", retroAgent, tc.opened, retro, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume")
			if tc.resume {
				if relaunchErr != nil || len(spawns) != 0 || len(resumes) != 1 || resumes[0].Spec.Claim != token ||
					resumes[0].Spec.ResumeSessionFile != retroAgentSessionFile || resumes[0].Spec.Generation != built.Generation {
					t.Fatalf("continued phase retro recovery: want one resume of the exact held session, got Spawn=%v Resume=%v error=%v",
						spawns, resumes, relaunchErr)
				}
			} else if len(spawns) != 0 || len(resumes) != 0 || !errors.Is(relaunchErr, supervise.ErrStartLeft) {
				t.Fatalf("unrelated retro authorized the stale phase launch: want no process and ErrStartLeft, got Spawn=%d Resume=%d error=%v",
					len(spawns), len(resumes), relaunchErr)
			}
		})
	}
}

const startedRetroEntry = int64(7)

type startedPhaseRetro struct {
	pool    *store.Pool
	records *record.Postgres
	st      *store.Store
	issue record.Issue
	token claim.Token
	at, started time.Time
	original record.Run
	work     supervise.StartWork
	taskID   record.TaskID
}

func newStartedPhaseRetro(t *testing.T, startEntry int64) *startedPhaseRetro {
	t.Helper()
	ctx := t.Context()
	f := &startedPhaseRetro{pool: isolatedOutboxPool(t), records: record.NewStore()}
	f.at = time.Now().UTC().Truncate(time.Microsecond)
	f.started = f.at.Add(-time.Minute)
	root, issue := retroRunningTree(), retroClosedChild()
	issue.Phase, issue.Status = phase.Retro, "in_progress"
	f.issue = issue
	putOutboxIssue(t, f.pool, f.records, root)
	f.st = outboxTreeStore(t, f.pool, root.Tree)
	f.token = mustClaimToken(t, issue.Key, claim.RoleImplementer)
	if err := store.Transact(ctx, f.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := f.records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Retro}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "retro-launch-plan",
			Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, root.Key, claim.RoleArchitect), GivenAt: f.started}
		tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, PlanVersion: 1, Task: startedRetroTask,
			BlockText: "Finish the work", Place: startedRetroPlace, State: record.TaskRunning}}
		steps := []record.PlanStep{{Issue: issue.Key, Generation: issue.Generation, Task: startedRetroTask, Position: 1,
			Role: string(claim.RoleImplementer), Type: "implementation", Agent: claim.Agent(claim.RoleImplementer)}}
		if err := f.records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		f.taskID = storedTaskID(t, tx, f.records, issue.Key, issue.Generation, startedRetroTask)
		if err := f.records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, f.started, false); err != nil {
			return err
		}
		if err := f.records.MarkRetroStarted(ctx, tx, issue.Key, issue.Generation, f.started); err != nil {
			return err
		}
		var err error
		f.original, err = f.openPhase(ctx, tx, f.token, startedRetroEntry, f.started)
		return err
	}); err != nil {
		t.Fatalf("record the already-started phase retro: %v", err)
	}

	enqueueOutbox(t, f.pool, f.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Claim: f.token, Role: claim.RoleImplementer, Phase: phase.Retro,
		Generation: issue.Generation, Entry: startEntry, Task: "Continue the phase retro.",
	}, f.at))
	rows := roleStartRows(t, f.pool, issue.Key, claim.RoleImplementer)
	if len(rows) != 1 {
		t.Fatalf("want one phase start row, got %v", rows)
	}
	row := rows[0].row.ID
	f.work = supervise.StartWork{Phase: phase.Retro, Generation: issue.Generation}
	if startEntry != 0 {
		f.work.Fence = supervise.StartFence{Entry: startEntry, Role: claim.RoleImplementer}
	}
	if _, err := f.st.AdmitClaim(ctx, supervise.Claim{
		Token: f.token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		State: supervise.StateLaunching, Generation: 3, LastStartRow: row, LaunchFrom: supervise.WorkflowLaunch(row), Start: f.work,
		Session: retroAgentSession, SessionFile: retroAgentSessionFile,
	}); err != nil {
		t.Fatalf("write the previous daemon's unfinished launch for the retro's session: %v", err)
	}
	return f
}

const startedRetroTask = "default"

var startedRetroPlace = record.TaskPlace{Kind: record.PlaceRetro}

func (f *startedPhaseRetro) openPhase(ctx context.Context, tx pgx.Tx, who claim.Token, n int64, when time.Time) (record.Run, error) {
	return f.records.StartRun(ctx, tx, f.taskID, startedRetroPlace, record.RunStart{
		Claim: who, StartedAt: when, Entry: record.RunEntry{Entry: n},
		Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: workflow.StepID(f.issue.Key, f.issue.Generation, ref.Place(), ref.Starts()), Task: startedRetroTask,
				Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(who),
				Generation: f.issue.Generation, StartedAt: &when}
		},
	})
}
