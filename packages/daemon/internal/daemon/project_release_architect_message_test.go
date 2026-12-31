package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The daemon's boot restarts a root architect a project release stopped by workflow.BootRestartsReleasedArchitect,
// the decision the release's forecast also makes, or where the boot owes the claim its relaunch, kept session or none;
// or it leaves the architect to the task roster where native task custody holds the claim, and the roster starts it
// only where its task's launch runs on the claim and its issue holds an admission slot: where the issue waits for one,
// admission decides when the roster starts it, so no start is known to come. A message to such an architect waits
// for its start only where a start comes: one that waited for a claim no start reaches would wait for ever, and hold
// every later message to the role behind it.
func TestAMessageToAReleasedRootArchitectWaitsOnlyForAStartThatComes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		claim          func(*supervise.Claim)
		stopped        bool
		native         bool
		rosterStarts   bool
		admissionWaits bool
		startDue       bool
	}{
		{name: "the boot restarts its kept session", startDue: true},
		{name: "the release kept no session", claim: func(c *supervise.Claim) { c.Session, c.SessionFile = "", "" }},
		{name: "a stop of the claim holds", claim: func(c *supervise.Claim) { c.LastStartRow, c.StoppedStartRow = 3, 7 }},
		{name: "a stop of its root holds", stopped: true},
		{name: "native task custody holds a claim with no kept session whose task the roster starts", native: true,
			rosterStarts: true, startDue: true, claim: func(c *supervise.Claim) { c.Session, c.SessionFile = "", "" }},
		{name: "native task custody holds a claim whose settled plan the roster launches nothing of", native: true},
		{name: "the release kept no session and the boot owes the claim its relaunch", startDue: true,
			claim: func(c *supervise.Claim) { c.Session, c.SessionFile, c.BootRelaunchOwed = "", "", true }},
		{name: "native task custody holds a claim with no kept session whose task's launch runs on it while its issue waits for admission",
			native: true, admissionWaits: true, claim: func(c *supervise.Claim) { c.Session, c.SessionFile = "", "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			owner := stoppedByRelease(t, claim.RoleArchitect)
			if tc.claim != nil {
				tc.claim(&owner)
			}
			rig := newReleaseDeliveryRig(t)
			root := record.Issue{Key: owner.Issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: owner.Tree, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
			putOutboxIssue(t, rig.pool, rig.records, root)
			openTree(t, rig.pool, root.Project, root.Tree)
			board := releaseBootDispatch{
				bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{
					root.Key: {Key: root.Key, Project: root.Project, Status: root.Status, HandedOver: true, LastSeq: 1}}},
				work: map[string]dispatch.WorkflowSnapshot{},
			}
			rig.runner.dispatch, rig.runner.taskStore = &board, rig.st
			if tc.rosterStarts {
				if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					return rig.records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, AdmittedAt: rig.clock.Now()})
				}); err != nil {
					t.Fatalf("give %s its admission slot: %v", root.Key, err)
				}
			}
			if tc.stopped {
				if _, err := rig.pool.Exec(ctx, `update issues set stopped_by = key where key = $1`, root.Key); err != nil {
					t.Fatal(err)
				}
			}
			recorded := readIssue(t, rig.pool, root.Key)
			if recorded == nil {
				t.Fatalf("the premise: %s is not recorded", root.Key)
			}
			var runs bool
			if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				runs, err = record.TreeRunning(ctx, rig.records, tx, *recorded, rig.runner.gatedSteps)
				return err
			}); err != nil || !runs || (recorded.StoppedBy != "") != tc.stopped {
				t.Fatalf("the premise: the tree of %s runs: %t, stopped by %q, %v; want it running, stopped: %t",
					root.Key, runs, recorded.StoppedBy, err, tc.stopped)
			}
			if _, err := rig.st.PutClaim(ctx, owner); err != nil {
				t.Fatalf("store %s as the release left it: %v", owner.Token, err)
			}
			machine := rig.supervise(t, owner)
			if held := machine.Claim(); !held.ProjectReleased() || held.Session != owner.Session ||
				held.StopHolds() != owner.StopHolds() {
				t.Fatalf("the premise: %s is %s, released: %t, session %q, stop holds: %t; want it as the release left it, session %q, stop holds: %t",
					owner.Token, held.State, held.ProjectReleased(), held.Session, held.StopHolds(), owner.Session, owner.StopHolds())
			}
			if owed := machine.BootRelaunchOwed(); owed != owner.BootRelaunchOwed {
				t.Fatalf("the premise: the boot owes %s its relaunch: %t; want %t", owner.Token, owed, owner.BootRelaunchOwed)
			}
			if tc.native {
				var team, attempt string
				if err := rig.pool.QueryRow(ctx, `with owner_team as (insert into task_issue_custody (issue) values ($1) returning team_run)
					insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, process_generation, ended_at, team_run)
					select $1, 'build', gen_random_uuid(), 1, $2, 'ses-earlier', $3, now(), team_run from owner_team
					returning team_run::text, attempt::text`, root.Key, owner.Token, owner.Generation).Scan(&team, &attempt); err != nil {
					t.Fatalf("store the ended native launch under owner claim %s: %v", owner.Token, err)
				}
				board.work[root.Key] = dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{ID: "settled-plan"}}
				if tc.rosterStarts || tc.admissionWaits {
					task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"}
					board.work[root.Key] = dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{task}},
						Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: "build", TeamRun: team, Attempt: attempt, LaunchReady: true,
							ReadinessRevision: 1}},
						Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: "build", TeamIssue: root.Key, TeamRun: team, PlanID: "plan",
							Definition: task, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "architect"}}}}}
				}
			}
			if tc.admissionWaits {
				local, err := readLocalTaskIssueFacts(ctx, rig.pool, root.Key)
				snapshot, snapshotErr := board.WorkflowSnapshot(ctx, root.Key)
				if err != nil || snapshotErr != nil || !taskIssueWaitsForAdmission(snapshot, local) {
					t.Fatalf("the premise: %s waits for admission: local %+v, Dispatch's admission %+v, %v, %v",
						root.Key, local, snapshot.Admission, err, snapshotErr)
				}
			}
			waited := rig.runner.awaitsBootStart(ctx, machine.View(), "the role message")
			if tc.startDue && !errors.As(waited, new(releaseBootStartWait)) {
				t.Errorf("awaitsBootStart = %v; want the wait for the architect's coming start", waited)
			}
			if !tc.startDue && waited != nil {
				t.Errorf("awaitsBootStart = %v; want no wait for an architect whose start does not come", waited)
			}
		})
	}
}

// An outbox that holds no Dispatch client cannot read whether a released root architect's issue still runs in the
// workflow, so a message to that architect fails with that reason, as each other Dispatch read of the outbox does.
func TestAMessageToAReleasedRootArchitectFailsWhereTheOutboxHasNoDispatchClient(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := stoppedByRelease(t, claim.RoleArchitect)
	rig := newReleaseDeliveryRig(t)
	root := record.Issue{Key: owner.Issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: owner.Tree, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	putOutboxIssue(t, rig.pool, rig.records, root)
	openTree(t, rig.pool, root.Project, root.Tree)
	rig.runner.taskStore = rig.st
	if _, err := rig.st.PutClaim(ctx, owner); err != nil {
		t.Fatalf("store %s as the release left it: %v", owner.Token, err)
	}
	machine := rig.supervise(t, owner)
	waited := rig.runner.awaitsBootStart(ctx, machine.View(), "the role message")
	if waited == nil || errors.As(waited, new(releaseBootStartWait)) || !strings.Contains(waited.Error(), "no Dispatch client") {
		t.Fatalf("awaitsBootStart = %v; want the refusal of a Dispatch read that the outbox holds no client for", waited)
	}
}
