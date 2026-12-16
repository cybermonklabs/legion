// A parent waiting on its open Dispatch children goes on waiting across the upgrade to the task
// engine. The store is the one legion-v28.14.0 leaves — every embedded migration but the ones the
// engine's release added (taskEngineMigrations) — holding two waiting parents written with plain
// SQL in that release's columns: one that ran before the owner's plan, with no plan rows, and one
// with the default plan of one task standing at the start its wait holds, the place that release
// leaves such a task at (its TestEachTaskOfAWaitingParentStandsAtTheStartItHolds). The branch's
// migrations then run on it, as a deploy runs them, and the whole daemon boots over the real
// broker of this package's tests.
package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// taskEngineMigrations ends the name of each migration the task engine's release added, the set
// legion-v28.14.0's store does not hold: the difference between that tag's migrations directory and
// this branch's. storeBefore fails on a suffix that ends no embedded migration, so a rename here
// fails the test rather than quietly building another release's schema.
var taskEngineMigrations = []string{
	"_pod_wake_backstop_claim.up.sql", "_idle_decline_claim.up.sql", "_plan_step_together.up.sql",
	"_join_reports.up.sql", "_join_wait.up.sql", "_claim_start_plan_task.up.sql", "_plan_added.up.sql",
	"_claim_role_entries.up.sql", "_task_attestations.up.sql", "_step_runs.up.sql", "_request_asker.up.sql",
	"_check_states.up.sql", "_check_states_seq.up.sql", "_production_check_result_floor.up.sql",
	"_step_run_waits.up.sql", "_children_wait_owner.up.sql", "_legacy_reviewer_runs.up.sql",
	"_saved_start_pull.up.sql", "_pull_request_draft.up.sql", "_outbox_lifecycle_pause_indexes.up.sql",
	"_claim_pod_replacement_hold.up.sql", "_defect_carried_task.up.sql", "_newest_next_change.up.sql",
}

// waitingParent is one parent the release before left waiting on its open child: its key, its
// child's, and whether the release before had written its plan of one task.
type waitingParent struct {
	key, child string
	planned    bool
}

// A wait on open children survives the upgrade. Each parent stands in awaiting_children with its
// wait whole after the migrations and after the boot, its wait names the one task of its plan as
// its owner, that task stands at the start the wait holds, and the boot starts no worker of either
// parent: the architect's claim each release before left mid-launch is relaunched, which is the
// read's own control, and no planner or implementer is.
//
// The fault it catches is an upgrade that takes the wait for work to start: a parent that leaves
// awaiting_children, loses its wait, or has a worker launched while its child is open.
func TestAWaitOnOpenChildrenCrossesTheUpgradeToTheTaskEngine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proof := newLiveProofOn(t, workflowNATS(t))
	st, dsn := storeBefore(t, taskEngineMigrations...)
	proof.st, proof.cfg.PostgresDSN = st, dsn
	proof.cfg.Project = "CW" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 16
	project, err := claim.ProjectToken(proof.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	proof.project = project
	proof.board = newLiveDispatch(t, proof.cfg.Project)
	proof.cfg.DispatchURL = proof.board.url
	r := &stepRecordsRig{liveProof: proof, github: newStepRecordsGitHub(t),
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}

	parents := []waitingParent{
		{key: "LEGION-801", child: "LEGION-802"},
		{key: "LEGION-803", child: "LEGION-804", planned: true},
	}
	for _, parent := range parents {
		r.seedWaitingParent(parent)
		proof.board.show(parent.key, "in_progress")
		proof.board.place(parent.child, "in_progress", parent.key, true)
	}
	proof.board.listing()

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store the release before left to this branch's schema: %v", err)
	}
	for _, parent := range parents {
		r.waitOnChildrenStands(parent, "after the migrations")
	}

	r.boot()
	for _, parent := range parents {
		// The architect's relaunch is the control: it shows the boot reached this issue, so the
		// absence of a worker launch below is a reading of the boot and not of an empty list.
		r.awaitLaunch(r.tokenOf(parent.key, claim.RoleArchitect))
	}
	for _, parent := range parents {
		r.waitOnChildrenStands(parent, "after the boot")
		for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
			if launches := r.launchesOf(parent.key); slices.ContainsFunc(launches, func(call fake.Call) bool {
				return call.Spec.Role == role
			}) {
				t.Fatalf("the boot launched %s's %s while its child %s is open; the launches of %s are %v",
					parent.key, role, parent.child, parent.key, launches)
			}
		}
	}
}

// waitOnChildrenStands fails the test unless parent stands in awaiting_children holding the wait the release
// before wrote, with the one task of its plan named as the wait's owner and standing at the start
// the wait holds. when says which reading it is.
func (r *stepRecordsRig) waitOnChildrenStands(parent waitingParent, when string) {
	r.t.Helper()
	var stands, start, owner string
	if err := r.st.Pool().QueryRow(context.Background(),
		`select phase, coalesce(children_wait_start, ''), coalesce(children_wait_owner, '') from issues where key = $1`,
		parent.key).Scan(&stands, &start, &owner); err != nil {
		r.t.Fatalf("read the wait of %s %s: %v", parent.key, when, err)
	}
	if stands != string(phase.AwaitingChildren) || start != string(phase.Implementing) || owner != "default" {
		r.t.Fatalf("%s %s stands at %s holding the start of %q, owned by %q; want awaiting_children holding implementing, owned by default",
			parent.key, when, stands, start, owner)
	}
	var task, state string
	var position int
	if err := r.st.Pool().QueryRow(context.Background(),
		`select task, state, position from plan_tasks where issue = $1 and generation = 1`, parent.key).Scan(&task, &state, &position); err != nil {
		r.t.Fatalf("read the one task of %s %s: %v", parent.key, when, err)
	}
	// Place 2 of the default steps is the implementer's, the start the wait holds.
	if task != "default" || state != "running" || position != 2 {
		r.t.Fatalf("the task of %s %s is %s, %s at place %d; want default running at place 2, the start its wait holds",
			parent.key, when, task, state, position)
	}
}

// seedWaitingParent writes parent as the release before leaves it, with plain SQL in that release's
// columns: the root handed to Legion, waiting on its open child, with the wait's start, task,
// reason, moment and children on the issue itself, which is where that release keeps the wait of a
// run of one task; its open child under it; its architect's claim a launch that release began and
// never recorded, which the boot relaunches; and, for a planned parent, the default plan of one
// task standing at the start the wait holds.
func (r *stepRecordsRig) seedWaitingParent(parent waitingParent) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in the columns of the release before: %v", what, err)
		}
	}
	reason := fmt.Sprintf("the planner completed planning, while these Dispatch children of %s were open: %s (todo)", parent.key, parent.child)
	exec("the waiting root "+parent.key, `insert into issues (key, tree, project, title, phase, generation, status, rank,
		last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at)
		values ($1, $1, $2, $3, 'awaiting_children', 1, 'in_progress', 'A', 1, true, 'in_progress', $4, 'main', $4,
		'implementing', $5, $6, now() - interval '2 hours', $7, now() - interval '2 hours')`,
		parent.key, r.cfg.Project, "Parent "+parent.key, liveRepo,
		fmt.Sprintf("Continue Parent %s. Issue: %s. Phase: implementing.", parent.key, parent.key), reason,
		[]string{parent.child})
	exec("the tree of "+parent.key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`,
		r.project, parent.key)
	exec("the open child "+parent.child, `insert into issues (key, tree, project, title, parent, phase, generation, status, rank,
		last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $2, $3, $4, $2, 'admitted', 1, 'in_progress', 'B', 1, false, 'in_progress', $5, 'main', $5)`,
		parent.child, parent.key, r.cfg.Project, "Child "+parent.child, liveRepo)
	token := r.tokenOf(parent.key, claim.RoleArchitect)
	session := "ses_architect_" + strings.ToLower(parent.key)
	exec("the architect's claim on "+parent.key, `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash, serving_generation,
		tree_epoch, plugin_contract) values ($1, $2, $3, $3, 'architect', 1, $4, $5, 'launching', 0, 0, 0, 0, $6, 1, 1, $7)`,
		string(token), r.project, parent.key, session, session+".jsonl",
		supervise.HashBootToken("interrupted-"+string(token)), api.OwnerPlanContract-1)
	writePrompt(t, r.cfg, token)
	if !parent.planned {
		return
	}
	exec("the plan of "+parent.key, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 0, 'default', '', '', now() - interval '3 hours')`, parent.key)
	exec("the task of "+parent.key, `insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default,
		state, running_kind, position, branch) values ($1, 1, 'default', 0, 'The project''s default steps.', true, 'running', 'step', 2, $2)`,
		parent.key, claim.IssueBranch(parent.key))
	for position, step := range []struct{ role, kind, agent, key string }{
		{"planner", "planning", "planner", ""}, {"implementer", "implementation", "implementer", ""},
		{"tester", "testing", "tester", ""}, {"reviewer", "review", "reviewer", ""}, {"acceptance", "review", "", "owner"},
	} {
		exec("a step of "+parent.key, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, 'default', $2, $3, $4, $5, $6)`, parent.key, position+1, step.role, step.kind, step.key, step.agent)
	}
}
