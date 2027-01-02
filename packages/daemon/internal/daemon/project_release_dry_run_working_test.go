package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A dry run reads each root architect as it stands before any release: working, with a process and no release mark.
// Its forecast of the next boot reads each one as the release would leave it, queued with the release's mark and no
// process, on each route a start can take: the boot's restart of a kept session, the task roster where native task
// custody holds the claim, and a task import still pending, which a claim on the captured session at a later
// generation answers for both while it works that session and once the release has stopped its process
// (store.CapturedClaim.Answers). A dry run that read the claims as they stand would say the next boot leaves stopped
// the root architects that the boot restarts and that the roster starts. A root whose issue's pod failed too often in a
// row starts on no route: the daemon starts nothing of such an issue (podTriesStopped) until the controller or a person
// lets the tries go on, and neither the release nor the boot does that.
func TestAReleaseDryRunForecastsEachWorkingRootArchitectAsTheReleaseWouldLeaveIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newReleaseDeliveryRig(t)
	rig.runner.taskStore = rig.st
	board := releaseBootDispatch{
		bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{}},
		work:              map[string]dispatch.WorkflowSnapshot{},
	}
	rig.runner.dispatch = &board
	const (
		restarted        = "LEGION-208"
		native           = "LEGION-209"
		imported         = "LEGION-210"
		restartedStopped = "LEGION-211"
		nativeStopped    = "LEGION-212"
		importID         = "2a706e82-b0d4-49e3-b7f6-a98c5a5d499d"
		importRun        = "a73401a7-e801-46bd-b838-598b80b0cae1"
		binding          = "651c1741-84e5-4161-bdd2-e1b40c4835ef"
		repository       = "acme/widgets"
	)
	rows := []struct {
		name, key                            string
		generation                           uint64
		bootStarts, unknown, podTriesStopped bool
	}{
		{name: "the boot restarts its kept session", key: restarted, generation: 1, bootStarts: true},
		{name: "native task custody holds it and its task's launch runs on it", key: native, generation: 1, bootStarts: true},
		{name: "a pending task import captured its process at an earlier generation", key: imported, generation: 2, unknown: true},
		{name: "the boot would restart its kept session, and the tries to start its pod are stopped", key: restartedStopped,
			generation: 1, podTriesStopped: true},
		{name: "native task custody holds it and its task's launch runs on it, and the tries to start its pod are stopped",
			key: nativeStopped, generation: 1, podTriesStopped: true},
	}
	of := map[string]int{}
	var stop []store.ProjectReleaseClaim
	for i, row := range rows {
		of[row.key] = i
		root := record.Issue{Key: row.key, Tree: row.key, Project: "LEGION", Title: "Implementing root",
			Repo: repository, GitHubRepo: repository, DefaultBranch: "main",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, rig.records, root, root.Phase); err != nil {
				return err
			}
			return rig.records.PutSlot(ctx, tx, record.Slot{Issue: row.key, Index: i, AdmittedAt: rig.clock.Now()})
		}); err != nil {
			t.Fatalf("seed %s (%s): %v", row.key, row.name, err)
		}
		openTree(t, rig.pool, root.Project, row.key)
		board.shown[row.key] = dispatch.Issue{Key: row.key, Project: root.Project, Status: root.Status, HandedOver: true, LastSeq: 1}
		owner := stoppedByRelease(t, claim.RoleArchitect)
		owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, row.key, claim.RoleArchitect), row.key, row.key
		owner.Session, owner.SessionFile = "ses-architect-"+row.key, "/tmp/architect-"+row.key+".jsonl"
		owner.State, owner.ProjectReleaseStopped, owner.Generation = supervise.StateWorking, false, row.generation
		owner.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: owner.Token, Incarnation: fmt.Sprintf("%d:5678", 1234+i),
			Tmux: &runtime.TmuxLocator{Window: fmt.Sprintf("@%d", 101+i), Pane: fmt.Sprintf("%%%d", 101+i)}}
		if _, err := rig.st.PutClaim(ctx, owner); err != nil {
			t.Fatalf("store %s working before the release: %v", owner.Token, err)
		}
		stored, found, err := rig.st.ReadClaim(ctx, owner.Token)
		if err != nil || !found || stored.State != supervise.StateWorking || stored.ProjectReleaseStopped || stored.Locator == nil ||
			stored.Session != owner.Session || stored.Generation != row.generation {
			t.Fatalf("the premise: %s (%s) is stored working on session %s at generation %d, with a process and no release mark: %+v, found %t, %v",
				owner.Token, row.name, owner.Session, row.generation, stored, found, err)
		}
		stop = append(stop, store.ProjectReleaseClaim{Token: owner.Token, Tree: owner.Tree, Issue: owner.Issue,
			Role: owner.Role, Session: owner.Session, State: supervise.StateWorking})
		switch row.key {
		case native, nativeStopped:
			var team, attempt string
			if err := rig.pool.QueryRow(ctx, `with owner_team as (insert into task_issue_custody (issue) values ($1) returning team_run)
				insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, process_generation, team_run)
				select $1, 'build', gen_random_uuid(), 1, $2, $3, $4, team_run from owner_team
				returning team_run::text, attempt::text`, row.key, owner.Token, owner.Session, owner.Generation).Scan(&team, &attempt); err != nil {
				t.Fatalf("store the running native launch of %s: %v", owner.Token, err)
			}
			task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"}
			board.work[row.key] = dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{task}},
				Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: "build", TeamRun: team, Attempt: attempt, LaunchReady: true,
					ReadinessRevision: 1}},
				Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: "build", TeamIssue: row.key, TeamRun: team, PlanID: "plan",
					Definition: task, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "architect"}}}}}
		case imported:
			team, err := store.ReserveImportedTaskTeam(ctx, rig.pool, row.key)
			if err != nil {
				t.Fatalf("reserve the imported task team of %s: %v", row.key, err)
			}
			legacy := fmt.Sprintf(`{
				"claims":[{"token":%q,"role":%q,"state":"queued","session":%q,"generation":1}],
				"runs":[{"task":"build","kind":"step","run":"open","generation":1,"entry":7,
					"role":"implementer","claim":%q,"record":{"id":%q}}]
			}`, owner.Token, owner.Role, owner.Session, owner.Token, importRun)
			payload := fmt.Sprintf(`{"import_id":%q,"plan":{"id":%q,"generation":1,
				"tasks":[{"id":"build","block_id":"build","role":"implementer","agent_key":"owner","repository":%q}]},
				"attempts":[{"id":%q,"task":"build","team_run":%q,"current":true,
					"launches":[{"number":1,"session":%q,"agent_key":%q,"binding_id":%q,"retired":false}]}]}`,
				importID, importID, repository, importRun, team, owner.Session, owner.Token, binding)
			if _, err := rig.pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
				values ($1, 'LEGION', $2::uuid, 1, '[]', $3::jsonb, $4::jsonb)`, row.key, importID, legacy, payload); err != nil {
				t.Fatalf("stage the task import of %s: %v", row.key, err)
			}
			if pending, err := pendingArchitectTaskImport(ctx, rig.st, stored); err != nil || !pending {
				t.Fatalf("the premise: the import of %s waits for %s as it stands, working the captured session at generation %d: %t, %v; want it to wait, since the claim still works that session",
					row.key, owner.Token, row.generation, pending, err)
			}
			left := stored
			left.State, left.ProjectReleaseStopped, left.Locator = supervise.StateQueued, true, nil
			if pending, err := pendingArchitectTaskImport(ctx, rig.st, left); err != nil || !pending {
				t.Fatalf("the premise: the import of %s waits for %s as the release leaves it, queued with the release's mark and no process at generation %d: %t, %v; want it to wait",
					row.key, owner.Token, row.generation, pending, err)
			}
		}
		if row.podTriesStopped {
			at := rig.clock.Now()
			if now := time.Now(); now.After(at) {
				at = now
			}
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.StopPodTries(ctx, tx, row.key, at.Add(time.Minute))
			}); err != nil {
				t.Fatalf("stop the tries to start the pod of %s: %v", row.key, err)
			}
			stopped, err := store.ReadOnly(ctx, rig.pool, "read whether the tries to start the pod stopped",
				func(ctx context.Context, tx pgx.Tx) (bool, error) { return record.PodTriesStopped(ctx, tx, row.key) })
			if err != nil || !stopped {
				t.Fatalf("the premise: the daemon starts nothing of %s (%s), whose pod failed too often in a row: %t, %v",
					row.key, row.name, stopped, err)
			}
		}
	}

	r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}},
		rig.sup, &releasePods{})
	r.bootLeaves = rig.runner.bootLeaves
	view, started, err := r.Start(ctx, time.Second, true)
	if err != nil || started || !view.DryRun {
		t.Fatalf("the dry run answered %+v, started %t, %v", view, started, err)
	}
	if len(view.Result.Claims) != len(rows) {
		t.Fatalf("the dry run returned claims %+v, want one for each of the %d root architects", view.Result.Claims, len(rows))
	}
	for _, line := range view.Result.Claims {
		at, listed := of[line.Issue]
		if !listed {
			t.Errorf("the dry run returned a line for %s, which it was not asked about: %+v", line.Issue, line)
			continue
		}
		row := rows[at]
		if line.Ended != api.ReleasedClaimStopped || line.BootStarts != row.bootStarts || line.BootStartUnknown != row.unknown {
			t.Errorf("the dry run's line of %s (%s) is %+v, want it stopped by the release with BootStarts=%t and BootStartUnknown=%t",
				line.Issue, row.name, line, row.bootStarts, row.unknown)
		}
		if row.unknown != strings.Contains(line.Detail, "waits for the task import") {
			t.Errorf("the dry run's detail of %s (%s) is %q, want the pending task import named in it: %t",
				line.Issue, row.name, line.Detail, row.unknown)
		}
	}
}
