package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const idleRigOwesNothing = "owes-nothing"

func TestIdleOfAClaimThatOwesNothingArmsNoBackstopForItsRole(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		completed bool
	}{
		{name: "its role's completion is recorded", completed: true},
		{name: "the control: its role owes its phase", completed: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newIdleWakeRig(t, nil, idleRigOwesNothing)
			issue := rig.issue(idleRigOwesNothing)
			rig.awaitStartTask(issue)
			rig.awaitReported(rig.token(issue), "")
			if c.completed {
				rig.recordCompletion(issue)
			}

			rig.awaitReleased(issue)
			rig.awaitReleaseStepDone(issue)

			armed := rig.openBackstops(issue)
			if c.completed && armed != 0 {
				t.Errorf("the release of %s armed %d open backstops for its %s, want none: its completion stands, so it owes nothing a wake could bring back",
					issue.key, armed, issue.role)
			}
			if !c.completed && armed != 1 {
				t.Errorf("the release of %s armed %d open backstops for its %s, want 1: it owes its phase", issue.key, armed, issue.role)
			}
			rig.kube.requireServed(t)
		})
	}
}

func TestIdleOfAClaimThatOwesNothingHoldsNoPodForAPastDueReminder(t *testing.T) {
	t.Parallel()
	t.Run("its role's completion is recorded", func(t *testing.T) {
		rig := newIdleWakeRig(t, nil, idleRigOwesNothing)
		issue := rig.issue(idleRigOwesNothing)
		rig.awaitStartTask(issue)
		rig.awaitReported(rig.token(issue), "")
		rig.recordCompletion(issue)
		token := rig.token(issue)

		var quieted time.Time
		idleRigEventually(t, "the pod of "+issue.key+" released", func() bool {
			if time.Since(quieted) > 2*time.Second {
				quieted = time.Now()
				rig.quietWithPastDueReminder(issue)
			}
			state := rig.api.claim(token)
			return state.State == string(supervise.StateSuspended) && state.SuspendedBy == string(supervise.SuspendedByReleased) &&
				!rig.kube.pod(issue.pod) && rig.kube.sandbox(issue.pod) == nil
		})

		records := rig.awaitReleaseRecords(issue)
		idleRigReleaseOf(t, records, issue)
		for _, hold := range records.Holds {
			if hold.Issue == issue.key && hold.Reason == workflow.IdleHoldReminder.String() {
				t.Errorf("the pod of %s was held for a reminder (%+v), want no such hold: its role's completion stands, so its claim owes nothing", issue.key, hold)
			}
		}
		rig.kube.requireServed(t)
	})
	t.Run("the control: its role owes its phase", func(t *testing.T) {
		rig := newIdleWakeRig(t, nil, idleRigOwesNothing)
		issue := rig.issue(idleRigOwesNothing)
		rig.awaitStartTask(issue)
		rig.awaitReported(rig.token(issue), "")

		ctx := context.Background()
		st, err := testpg.OpenStore(ctx, rig.cfg.PostgresDSN)
		if err != nil {
			t.Fatalf("open the store to read the release records: %v", err)
		}
		defer st.Close()
		var quieted time.Time
		idleRigEventually(t, "the pod of "+issue.key+" held for a due reminder over passes of the idle tick", func() bool {
			if time.Since(quieted) > 2*time.Second {
				quieted = time.Now()
				rig.quietWithPastDueReminder(issue)
			}
			read, err := st.PodReleaseRecords(ctx, rig.project, time.Time{})
			if err != nil {
				t.Fatalf("read the release records: %v", err)
			}
			for _, release := range read.Releases {
				if release.Issue == issue.key {
					t.Fatalf("a release of %s was recorded (%+v) while its claim owes its phase and its reminder is due", issue.key, release)
				}
			}
			for _, hold := range read.Holds {
				if hold.Issue == issue.key && hold.Reason == workflow.IdleHoldReminder.String() && hold.Passes >= idleRigHeldPasses {
					return true
				}
			}
			return false
		})
		if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
			t.Fatalf("the pod of %s is gone while its claim owes its phase and its reminder is due", issue.key)
		}
		rig.kube.requireServed(t)
	})
	t.Run("a fresh claim whose first task of the run is not yet delivered owes its phase", func(t *testing.T) {
		r := newPauseRig(t)
		fresh := r.claim(claim.RoleImplementer, supervise.StateIdle)
		fresh.ServingGeneration, fresh.ServedEntry, fresh.GivenEntry = 0, 0, 1
		fresh.Pending = undeliveredTask(phase.Implementing, 1)
		r.putClaim(fresh)
		r.putPhaseRow(claim.RoleImplementer, 1, false)
		got, served := r.idleDecisionWithPastDueReminder(fresh)
		if got.Hold != workflow.IdleHoldReminder {
			t.Errorf("the pod of %s decided %+v (the implementer serves run %d, entry %d), want held %s: the fresh claim serves its first task's run and entry and owes its phase",
				pauseIssue, got, served.ServingGeneration, served.ServingEntry, workflow.IdleHoldReminder)
		}
	})
	for _, c := range []struct {
		name string
		ask  *record.MergeForward
		held bool
	}{
		{name: "the seventh control: the merger the daemon asked to merge forward in merging owes its phase",
			ask: mergeForwardAskOf(claim.RoleMerger, phase.Merging)},
		{name: "a merger held in merging by the implementer's ask made in reviewing, which has not landed, owes nothing",
			ask: mergeForwardAskOf(claim.RoleImplementer, phase.Reviewing), held: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPauseRig(t)
			r.standAt(phase.Merging)
			merger := r.claim(claim.RoleMerger, supervise.StateIdle)
			merger.ServedEntry, merger.GivenEntry = 1, 1
			r.putClaim(merger)
			r.putPhaseRow(claim.RoleMerger, 1, false)
			r.putPullRequest(record.PullRequestOpen, c.ask)
			got, read := r.idleDecisionWithPastDueReminder(merger)
			if read.MergeForwardHeld != c.held {
				t.Errorf("the idle view read the merger held by the merge forward = %t, want %t", read.MergeForwardHeld, c.held)
			}
			if c.held {
				if !got.Release || got.Hold != workflow.IdleHoldNone {
					t.Errorf("the pod of %s decided %+v, want it released: the ask holds the merger, so it owes nothing and its past-due reminder holds no pod",
						pauseIssue, got)
				}
				return
			}
			if got.Hold != workflow.IdleHoldReminder {
				t.Errorf("the pod of %s decided %+v, want held %s: the merger owes the merge it was asked to make",
					pauseIssue, got, workflow.IdleHoldReminder)
			}
		})
	}
}

func (r *pauseRig) idleDecisionWithPastDueReminder(c supervise.Claim) (workflow.IdleDecision, pods.IdleClaim) {
	r.t.Helper()
	const contract = 47
	r.st.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
		return record.FillIdleClaims(ctx, r.pauses.records, tx, issue, generation, standing, claims)
	})
	if _, err := r.pool.Exec(r.ctx, `update claims set plugin_contract = $2, activity_at = now() - interval '20 minutes',
		activity_next_reminder_at = now() - interval '1 minute', updated_at = now() - interval '30 minutes'
		where token = $1`, string(c.Token), contract); err != nil {
		r.t.Fatalf("report the %s's reminder wake past due: %v", c.Role, err)
	}
	var got workflow.IdleDecision
	var read pods.IdleClaim
	if _, err := r.st.ReleaseIdleIssue(r.ctx, "legion", pauseIssue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		got = workflow.IdleRelease(view, time.Now(), 10*time.Minute, runtime.PodImageConfigured, false)
		for _, viewed := range view.Claims {
			if viewed.Role == c.Role {
				read = viewed
			}
		}
		return store.IdleReleaseMark{}, nil
	}, nil); err != nil {
		r.t.Fatalf("read the idle view of %s: %v", pauseIssue, err)
	}
	return got, read
}

func TestIdleOfAClaimThatOwesNothingGetsItsPodBackForItsNextWork(t *testing.T) {
	t.Parallel()
	rig := newIdlePassRig(t, idleRigTick, idleRigOptions{entrySweep: 2 * time.Second}, nil, idleRigOwesNothing)
	issue := rig.issue(idleRigOwesNothing)
	token := rig.token(issue)
	rig.awaitStartTask(issue)
	rig.awaitReported(token, "")
	rig.recordCompletion(issue)
	registered := rig.agents.role(issue.key, string(issue.role)).Registered

	rig.awaitReleased(issue)
	rig.awaitReleaseStepDone(issue)
	if armed := rig.openBackstops(issue); armed != 0 {
		t.Fatalf("the release of %s armed %d open backstops for its %s, want none: its completion stands", issue.key, armed, issue.role)
	}
	rig.markPrompts()

	const idlePasses = 41
	passes := func() int {
		return rig.logged("unowned release: decided every pod of the project no claim owns", map[string]string{
			"decided": "1", "released": "0", "held": workflow.IdleHoldUnownedSandboxGone.String() + "=1",
		})
	}
	before := passes()
	beforeIdle, beforeWake := rig.passes.idle.Load(), rig.passes.wake.Load()
	observeUntil := time.Now().Add(idlePasses * idleRigTick)
	idleRigEventually(t, "the claim to stay released through forty-one complete idle and wake ticks", func() bool {
		if state := rig.api.claim(token); state.State != string(supervise.StateSuspended) ||
			state.SuspendedBy != string(supervise.SuspendedByReleased) {
			t.Fatalf("%s's %s is %s (suspended by %q) while it owes nothing, want it left released", issue.key, issue.role, state.State, state.SuspendedBy)
		}
		return !time.Now().Before(observeUntil) && passes()-before >= idlePasses+2 &&
			rig.passes.idle.Load() > beforeIdle+idlePasses && rig.passes.wake.Load() > beforeWake+idlePasses
	})
	if prompts := rig.newPrompts(issue); len(prompts) != 0 {
		t.Fatalf("%s's released %s was given %d tasks while it owed nothing: %v", issue.key, issue.role, len(prompts), idleRigTexts(prompts))
	}

	rig.moveBack(issue)

	rig.awaitResumed(issue, registered+1)
	idleRigEventually(t, "a task of "+issue.key+"'s phase given to its woken "+string(issue.role), func() bool {
		return len(rig.newPrompts(issue)) > 0
	})
	rig.kube.requireServed(t)
}

func (r *idleWakeRig) moveBack(issue idleRigIssue) {
	r.t.Helper()
	ctx := context.Background()
	var given int64
	var prior record.Run
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select given_entry from claims where token = $1`, string(r.token(issue))).Scan(&given); err != nil {
			return err
		}
		row, runs, err := roleRowNowTx(ctx, tx, r.records, issue.key, issue.role)
		if err != nil {
			return err
		}
		prior, _ = record.RoleEntryRun(runs, issue.key, issue.role)
		row.Issue, row.Role, row.Claim = issue.key, issue.role, r.token(issue)
		row.HandoffRecord, row.HandoffVersion, row.HandoffCommit = "", 0, ""
		if err := r.records.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		_, err = recordtest.SeedEntry(ctx, tx, r.records, issue.key, issue.role,
			record.RunEntry{Entry: given + 1, Task: prior.Entry.Task, MovedBack: true}, time.Now().UTC())
		return err
	}); err != nil {
		r.t.Fatalf("move %s's %s back into its phase: %v", issue.key, issue.role, err)
	}
}

func (r *idleWakeRig) recordCompletion(issue idleRigIssue) {
	r.t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, _, err := roleRowNowTx(ctx, tx, r.records, issue.key, issue.role)
		if err != nil {
			return err
		}
		row.Issue, row.Role, row.Claim = issue.key, issue.role, r.token(issue)
		row.HandoffRecord, row.HandoffVersion = "tester-completion", 1
		return r.records.PutPhase(ctx, tx, row)
	}); err != nil {
		r.t.Fatalf("record the completion of %s's %s: %v", issue.key, issue.role, err)
	}
}

func (r *idleWakeRig) quietWithPastDueReminder(issue idleRigIssue) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		`update claims set activity_next_reminder_at = now() - interval '1 minute', updated_at = now() - interval '30 minutes'
		 where token = $1 and activity_at is not null`, string(r.token(issue))); err != nil {
		r.t.Fatalf("make %s quiet with a reminder wake past due: %v", issue.key, err)
	}
}

func (r *idleWakeRig) awaitReleaseStepDone(issue idleRigIssue) {
	r.t.Helper()
	idleRigEventually(r.t, "the release step of "+issue.key+" done", func() bool {
		var marks int
		if err := r.pool.QueryRow(context.Background(),
			`select count(*) from issue_releases where project = $1 and issue = $2`, r.project, issue.key).Scan(&marks); err != nil {
			r.t.Fatalf("read the release mark of %s: %v", issue.key, err)
		}
		return marks == 0
	})
}

func (r *idleWakeRig) openBackstops(issue idleRigIssue) int {
	r.t.Helper()
	var armed int
	if err := r.pool.QueryRow(context.Background(),
		`select count(*) from pod_wake_backstops where project = $1 and issue = $2 and role = $3 and not fired`,
		r.project, issue.key, string(issue.role)).Scan(&armed); err != nil {
		r.t.Fatalf("read the backstops of %s: %v", issue.key, err)
	}
	return armed
}
