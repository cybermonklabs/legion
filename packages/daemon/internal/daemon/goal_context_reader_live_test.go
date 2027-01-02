//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	dispatchapi "github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	plandomain "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const readerPlanTasks = 299
const readerPlanBody = "PRIVATE-PLAN-BODY"

type readerTree struct {
	root, child, spec, rootPlan, childPlan string
}

func TestGoalContextReaderLive(t *testing.T) {
	proof := newLiveProof(t, "scripts/e2e/goal-context-reader.sh")
	checkout := liveCLICheckout(t)
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	control := os.Getenv("LEGION_E2E_GOAL_READER_CONTROL")
	// This daemon registers a task-form plan only with each task's role, so the deployment it runs
	// in must create a plan task's role, agent, model, fixes_defect and attests. The run shows that
	// deployment, so this Dispatch gets the setting that creates the five, as the recovery and
	// goal-check rigs do. Without it, the upload of a plan that names a role is refused.
	dispatch := startHandoffDispatchOn(t, scratchDispatchOptions{root: checkout, env: []string{"DISPATCH_CREATE_HELD_PLAN_FIELDS=on"}})
	r := seededOwnerStepsRig(t, proof, dispatch.scratchDispatch, 2, config.Project{}, newStepRecordsGitHub(t))
	r.cfg.DispatchTokenBroker = true
	// The roots hold the project's only slots. A child of a root whose plan runs as tasks enters as
	// soon as it gets a slot, and the daemon then takes the child's task, which moves that task after
	// the history this proof seeds for it. So the children wait for a slot, and the seeded history
	// stays the last movement of each child task.
	r.cfg.AdmissionCap = len(r.issues)
	board := typedPlanDispatchClient(t, r.cfg)
	approvals := versionNewsLive{liveProof: r.liveProof, dispatch: dispatch.scratchDispatch, client: dispatch.client, running: "setup"}
	planned := readerTree{root: r.issues[0].key}
	defaults := readerTree{root: r.issues[1].key}
	for _, tree := range []*readerTree{&planned, &defaults} {
		tree.spec = r.specs[tree.root]
	}
	for version := 2; version <= 3; version++ {
		readerUpload(r, planned.root, "spec.md", planned.spec, readerSpec(version), version)
	}
	readerUpload(r, defaults.root, "spec.md", defaults.spec, readerSpec(2), 2)
	for _, tree := range []*readerTree{&planned, &defaults} {
		tree.child = readerChild(r, tree.root)
		tree.childPlan = r.documentOf(tree.child, "plan.md", readerPlanBlock("child-work", "", readerServes(tree.root, 2, 3)))
	}
	for version := 1; version <= 7; version++ {
		markdown := fmt.Sprintf("# Plan draft %d\n\n%s", version, readerPlanBlock("draft", "", ""))
		if version == 7 {
			markdown = readerSelectedPlan(planned.root)
		}
		planned.rootPlan = readerUpload(r, planned.root, "plan.md", planned.rootPlan, markdown, version)
	}
	outcomeDoc := r.documentOf(planned.root, "goal-check.md", "## Outcome\n\nSuperseded outcome.\n")
	readerUpload(r, planned.root, "goal-check.md", outcomeDoc, goalReaderOutcome(), 2)

	if _, err := board.PutTaskPlan(t.Context(), defaults.root, plandomain.PlanID(defaults.root, 1), dispatchapi.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "default",
		Tasks: []dispatchapi.WorkflowTask{{ID: "default", Role: "implementer", Type: "implementation", Needs: []string{}}},
	}); err != nil {
		t.Fatalf("select the native default plan: %v", err)
	}
	// The daemon takes a ready task of an admitted root as soon as the root's task work is free, and
	// a take makes a new attempt, which is the task's newest movement. Plan 7's first 298 tasks are
	// ready once it is registered, so the daemon takes no task of the planned root until every slot
	// of plan 7 holds its seeded attempt. The other root's default task must stay waiting and never
	// moved, so the daemon takes no task of that root while the test runs.
	releaseTakes := readerHoldTaskTakes(r, planned.root)
	readerHoldTaskTakes(r, defaults.root)
	r.boot()
	r.registerArchitects()
	readerRegister(r, planned.root, planned.root, planned.rootPlan, 7, readerPlanTasks)
	readerRegister(r, planned.root, planned.child, planned.childPlan, 1, 1)
	readerRegister(r, defaults.root, defaults.child, defaults.childPlan, 1, 1)
	approvals.approve(planned.spec, 3)
	readerUpload(r, planned.root, "spec.md", planned.spec, readerSpec(4), 4)
	approvals.approve(defaults.spec, 2)
	readerUpload(r, planned.root, "plan.md", planned.rootPlan, readerPlanBlock("draft-eight", "", ""), 8)
	now := time.Now().UTC().Truncate(time.Microsecond)
	readerGoals(r, planned, defaults, now)
	readerNativeHistory(r, board, planned.root, planned.root, now)
	releaseTakes()
	readerNativeHistory(r, board, planned.root, planned.child, now)
	readerNativeHistory(r, board, defaults.root, defaults.child, now)
	fmt.Printf("ok setup: %s runs plan 7 with %d tasks and child %s; %s runs the default task with child %s\n",
		planned.root, readerPlanTasks, planned.child, defaults.root, defaults.child)

	run := func(name string, tree readerTree, approved, latest int, variant string) {
		t.Helper()
		fmt.Printf("== %s\n", name)
		c := r.workerOf(tree.root, claim.RoleArchitect)
		request := map[string]any{
			"daemon": r.d.base, "contract": api.DaemonAPIVersion(), "dispatch": dispatch.base,
			"dispatchToken": dispatch.token, "child": tree.child, "spec": tree.spec,
			"rootPlan": tree.rootPlan, "childPlan": tree.childPlan, "approved": approved, "latest": latest,
			"now": now.UnixMilli(),
			"claim": map[string]any{"kind": "architect", "role": "architect", "claimToken": c.token,
				"secret": c.secret, "sessionID": c.session, "issue": c.issue, "tree": c.tree, "generation": 1},
		}
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		args := []string{filepath.Join(checkout, "scripts/e2e/goal-context-reader.ts")}
		if variant != "" {
			args = append(args, "--control", variant)
		}
		ctx, cancel := replyContext(t)
		defer cancel()
		cmd := exec.CommandContext(ctx, bun, args...)
		cmd.Dir = checkout
		cmd.Env = fixtureenv.Isolated(t.TempDir())
		cmd.Stdin = bytes.NewReader(body)
		out, err := cmd.CombinedOutput()
		fmt.Print(string(out))
		if err != nil {
			t.Fatalf("%s: Bun reader exited: %v", name, err)
		}
		if variant != "" {
			t.Fatalf("%s: negative control %s did not fail its assertion", name, variant)
		}
		fmt.Printf("ok %s\n", name)
	}
	first := control
	if first == "default-unlinks" {
		first = ""
	}
	run("draft-spec-4", planned, 3, 4, first)
	readerUpload(r, planned.root, "spec.md", planned.spec, readerSpec(5), 5)
	approvals.approve(planned.spec, 5)
	run("approved-spec-5", planned, 5, 5, "")
	run("default-plan-with-child", defaults, 2, 2, control)
}

func readerChild(r *ownerStepsRig, root string) string {
	r.t.Helper()
	title := "Review the leaf of " + root
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "title": title, "parent": root, "force": true,
	}, http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"status": "in_progress", "labels": []string{"legion"},
	}, http.StatusOK, &child)
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
			Key: child.Key, Tree: root, Parent: &root, Project: r.cfg.Project, Title: title,
			Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Phase: phase.Admitted,
			Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true,
			Rank: child.Rank, LastDispatchSeq: child.LastSeq,
		})
	}); err != nil {
		r.t.Fatalf("setup: seed child %s of %s: %v", child.Key, root, err)
	}
	return child.Key
}

func readerUpload(r *ownerStepsRig, issue, name, wantID, markdown string, wantVersion int) string {
	r.t.Helper()
	var answer struct {
		Artifact struct{ ID string }  `json:"artifact"`
		Version  struct{ Number int } `json:"version"`
	}
	upload := map[string]any{"name": name, "content": markdown}
	if wantID != "" {
		// Dispatch refuses an upload that replaces a document unless it names the version it
		// replaces, so a new version names the token of the one it follows.
		upload["precondition"] = map[string]string{"document": r.live(wantID).Token}
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", upload, http.StatusCreated, &answer)
	if answer.Artifact.ID == "" || (wantID != "" && answer.Artifact.ID != wantID) || answer.Version.Number != wantVersion {
		r.t.Fatalf("setup: upload %s on %s saved %q v%d, want %q v%d", name, issue,
			answer.Artifact.ID, answer.Version.Number, wantID, wantVersion)
	}
	return answer.Artifact.ID
}

func readerRegister(r *ownerStepsRig, root, issue, artifact string, version, tasks int) {
	r.t.Helper()
	r.on(root)
	status, body := r.registerPlanOf(issue, artifact, version)
	if status != http.StatusOK {
		r.t.Fatalf("setup: register %s's plan v%d: HTTP %d %s", issue, version, status, body)
	}
	var answer api.PlanRegisterResponse
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		r.t.Fatalf("setup: decode register_plan: %v", err)
	}
	if answer.Plan.Version != version || len(answer.Plan.Tasks) != tasks {
		r.t.Fatalf("setup: register %s's plan returned v%d with %d tasks, want v%d with %d", issue,
			answer.Plan.Version, len(answer.Plan.Tasks), version, tasks)
	}
}

func readerSpec(version int) string {
	var text strings.Builder
	lead := fmt.Sprintf("Spec summary version %d. ", version)
	tail := " SUMMARY-TAIL"
	fmt.Fprintf(&text, "# Review the board\n\n## Summary\n\n%s%s%s\n\n## Requirements\n\n", lead,
		strings.Repeat("🧭", 3000-len(lead)-len(tail)), tail)
	for n := 1; n <= 60; n++ {
		fmt.Fprintf(&text, ":::requirement{#r%02d}\n**R%02d. Keep the board accurate.%s**\n:::\n\n", n, n, readerHeadlineExtra(version, n))
	}
	return text.String()
}

func readerHeadlineExtra(version, n int) string {
	if version == 5 {
		return strings.Repeat(" Check each current record.", 5)
	}
	if n > 35 {
		return strings.Repeat(" Check each current record.", 2)
	}
	return ""
}

func goalReaderOutcome() string {
	const head, tail = "Keep the selected plan. ", " OUTCOME-TAIL"
	return "# Goal check\n\n## Outcome\n\n" + head + strings.Repeat("🧭", 2000-len(head)-len(tail)) + tail +
		"\n\n## Loop breaker\n\nNOT-THE-OUTCOME\n"
}

func readerTask(n int) string { return fmt.Sprintf("selected-%03d", n) }

func readerServes(root string, requirements ...int) string {
	refs := make([]string, len(requirements))
	for i, n := range requirements {
		refs[i] = fmt.Sprintf("dispatch://%s/spec#b-r%02d", root, n)
	}
	return strings.Join(refs, " ")
}

func readerPlanBlock(id, needs, serves string) string {
	attributes := ` role="implementer" merges="true"`
	if id == readerTask(0) || id == readerTask(1) {
		attributes = ` role="reviewer" merges="false"`
	}
	if needs != "" {
		attributes += fmt.Sprintf(" needs=%q", needs)
	}
	if serves != "" {
		attributes += fmt.Sprintf(" serves=%q", serves)
	}
	body := readerPlanBody
	if id == readerTask(0) {
		body += ": this task does the work of R36, not R01."
	}
	return fmt.Sprintf(":::plan_task{#%s%s}\n%s\n:::\n\n", id, attributes, body)
}

func readerSelectedPlan(root string) string {
	var text strings.Builder
	needs := make([]string, 0, readerPlanTasks-1)
	for n := range readerPlanTasks - 1 {
		var serves string
		if n == 0 {
			serves = readerServes(root, 1)
		} else if n <= 32 {
			serves = readerServes(root, n+3)
		}
		id := readerTask(n)
		text.WriteString(readerPlanBlock(id, "", serves))
		needs = append(needs, "dispatch://"+root+"/artifact/plan-md#b-"+id)
	}
	text.WriteString(readerPlanBlock(readerTask(readerPlanTasks-1), strings.Join(needs, " "), ""))
	return text.String()
}

func readerGoals(r *ownerStepsRig, planned, defaults readerTree, now time.Time) {
	r.t.Helper()
	ctx := r.t.Context()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, tree := range []readerTree{planned, defaults} {
			opened := now.Add(-82 * time.Hour)
			approved := 3
			if tree.rootPlan == "" {
				approved = 2
			}
			if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: tree.root, Step: record.DesignStepSpec,
				ArtifactID: tree.spec, LatestVersion: approved, ApprovedVersion: &approved,
				ApprovedMark: record.EventMark{At: opened}, EverOpened: true}); err != nil {
				return err
			}
			if err := r.records.PutGoalCheck(ctx, tx, record.GoalCheck{Issue: tree.root, Opening: tree.root,
				Generation: 1, OpenedAt: opened, DueAt: now.Add(24 * time.Hour)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("setup: seed goal and approval: %v", err)
	}
}

// readerHoldTaskTakes keeps the daemon from taking a task of root until release runs, or until the
// test ends. Each take of a task starts with a reservation that locks the row of the issue's task
// custody FOR UPDATE (store.reserveTaskTake). The hold locks that row FOR NO KEY UPDATE, which blocks
// the reservation and lets the inserts of this proof that refer to the row through a foreign key
// pass. The store's connections end a transaction that idles 30 seconds, so the hold turns that bound
// off for its own transaction. After release, a take meets slots that already hold their seeded
// attempts, and Dispatch refuses it.
func readerHoldTaskTakes(r *ownerStepsRig, root string) (release func()) {
	t := r.t
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, root)
		return err
	}); err != nil {
		t.Fatalf("setup: record %s's local task custody: %v", root, err)
	}
	held, done, ended := make(chan struct{}, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
				return err
			}
			var issue string
			if err := tx.QueryRow(ctx, `select issue from task_issue_custody where issue = $1 for no key update`, root).Scan(&issue); err != nil {
				return err
			}
			select {
			case held <- struct{}{}:
			default:
			}
			<-done
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-ended:
		t.Fatalf("setup: hold the task takes of %s: %v", root, err)
	}
	var once sync.Once
	end := func() error {
		var err error
		once.Do(func() {
			close(done)
			err = <-ended
		})
		return err
	}
	t.Cleanup(func() { _ = end() })
	return func() {
		t.Helper()
		if err := end(); err != nil {
			t.Fatalf("setup: release the task takes of %s: %v", root, err)
		}
	}
}

func readerNativeHistory(r *ownerStepsRig, board *dispatchapi.HTTPClient, root, issue string, now time.Time) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	snapshot := readTypedPlan(t, board, issue)
	if snapshot.NativePlan() == nil || len(snapshot.Tasks) == 0 {
		t.Fatalf("setup: %s has no native plan and slots: %+v", issue, snapshot.Plan)
	}
	var team string
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		// No update of the row: readerHoldTaskTakes may hold it locked while this runs.
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, issue); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select team_run::text from task_issue_custody where issue = $1`, issue).Scan(&team)
	}); err != nil {
		t.Fatalf("setup: record %s's local task custody: %v", issue, err)
	}
	conn, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("setup: open isolated Dispatch database: %v", err)
	}
	defer conn.Close(ctx)
	var workers []readerNativeWorker
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for n, task := range snapshot.Plan.Tasks {
			slot := typedPlanSlot(t, snapshot, task.ID)
			started := now.Add(-4*time.Hour - 40*time.Minute + time.Duration(n)*time.Second)
			var ended *time.Time
			switch {
			case issue != root:
				started = now.Add(-2*time.Hour - 30*time.Minute)
			case n == 0:
				started = now.Add(-72*time.Hour - 30*time.Minute)
			case n == 1:
				started = now.Add(-10*time.Hour - 30*time.Minute)
			case n == 2:
				started, ended = now.Add(-11*time.Hour), new(now.Add(-8*time.Hour-30*time.Minute))
			case n == 3:
				started, ended = now.Add(-12*time.Hour), new(now.Add(-9*time.Hour))
			}
			merged := issue == root && n == 3
			worker, err := readerNativeAttempt(r, tx, snapshot, slot, task, team, started, ended, merged)
			if err != nil {
				return fmt.Errorf("seed %s/%s: %w", issue, task.ID, err)
			}
			if issue == root && n == 4 {
				if _, err := tx.Exec(ctx, `insert into workflow_task_attempts
					(issue_key, task_id, task_key, team_run, team_project, plan_id, plan_version, task, started_at)
					values ($1, $2, $3, $4::uuid, $5, $6, 1, $7, $8)`,
					issue, task.ID, slot.Key, team, snapshot.Project, plandomain.PlanID(issue, 2), task, now.Add(-30*time.Minute)); err != nil {
					return fmt.Errorf("seed %s's attempt from another plan generation: %w", task.ID, err)
				}
				if _, err := tx.Exec(ctx, `update workflow_run_launches set session = $3 where issue_key = $1 and run_id = $2::uuid`,
					issue, worker.attempt, workers[1].session); err != nil {
					return fmt.Errorf("seed %s's unbound reuse of the working session: %w", task.ID, err)
				}
			}
			if issue == root && n < 2 {
				worker.state = supervise.StateWorking
				if n == 0 {
					worker.state = supervise.StateQueued
				}
				workers = append(workers, worker)
			}
		}
		if issue != root {
			return nil
		}
		return readerMergedPulls(ctx, tx, issue, now)
	})
	if err != nil {
		t.Fatalf("setup: seed %s's Dispatch attempt evidence: %v", issue, err)
	}
	for _, worker := range workers {
		readerNativeClaim(r, root, issue, team, worker)
	}
	if len(workers) != 0 {
		standing := readTypedPlan(t, board, issue)
		for _, worker := range workers {
			held, found := taskAttemptOf(standing, worker.attempt)
			if !found || !held.Current || len(held.Launches) != 1 || held.Launches[0].Retired || held.Launches[0].EndedAt != nil {
				t.Fatalf("setup: %s's %s reviewer does not hold an open native launch: %+v", issue, worker.state, held)
			}
		}
	}
}

type readerNativeWorker struct {
	key, agent, attempt, binding, session string
	state                                 supervise.ClaimState
}

func readerNativeAttempt(r *ownerStepsRig, tx pgx.Tx, snapshot dispatchapi.WorkflowSnapshot, slot dispatchapi.WorkflowTaskSlot, task dispatchapi.WorkflowTask, team string, started time.Time, ended *time.Time, merged bool) (readerNativeWorker, error) {
	ctx, issue := r.t.Context(), snapshot.Issue
	worker := readerNativeWorker{key: slot.Key, agent: task.ID, session: r.newSession("goalreader")}
	if err := tx.QueryRow(ctx, `insert into workflow_task_attempts
		(issue_key, task_id, task_key, team_run, team_project, plan_id, plan_version, task, started_at)
		values ($1, $2, $3, $4::uuid, $5, $6, $7, $8, $9) returning id::text`,
		issue, task.ID, slot.Key, team, snapshot.Project, snapshot.Plan.ID, *snapshot.Plan.Version, task, started).Scan(&worker.attempt); err != nil {
		return worker, err
	}
	if _, err := tx.Exec(ctx, `update workflow_task_slots set attempt = $3::uuid where issue_key = $1 and task_key = $2`,
		issue, slot.Key, worker.attempt); err != nil {
		return worker, err
	}
	placement := report.Placement{Workspace: "worktree", PlaceKey: slot.Key, Repository: liveRepo, Revision: stepRecordsHead}
	if merged {
		placement.PullRequest, placement.RepositoryID, placement.PullID = 1, 9001, 9002
	}
	if err := tx.QueryRow(ctx, `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, ended_at)
		values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, $3, gen_random_uuid(), $4, $5, $6) returning binding_id::text`,
		issue, worker.attempt, worker.session, worker.agent, placement, ended).Scan(&worker.binding); err != nil {
		return worker, err
	}
	if ended != nil {
		var pull *report.ResultPullRequest
		if merged {
			pull = &report.ResultPullRequest{Repository: liveRepo, Number: 1, RepositoryID: 9001, PullID: 9002}
		}
		_, err := tx.Exec(ctx, `insert into workflow_run_reports
			(issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision,
			 result_pull_request, pull_repository_id, pull_request_id, pull_identity_checked)
			values ($1, $2::uuid, 1, 'Finished the work.', 'pass', $3, '{}', 'pass', $4,
			 nullif($5::bigint, 0), nullif($6::bigint, 0), $7)`,
			issue, worker.attempt, stepRecordsHead, pull, placement.RepositoryID, placement.PullID, merged)
		if err != nil {
			return worker, err
		}
	}
	return worker, nil
}

func readerMergedPulls(ctx context.Context, tx pgx.Tx, issue string, now time.Time) error {
	_, err := tx.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
		 event_at, checked_at, merged_at, merge_commit_sha, pull_repository_id, pull_request_id)
		values ($1, 1, $2, 'goal-reader', 'integration', 'merged', $3, 'title_body', true, $4, $4, $5, $6, 9001, 9002),
		       ($1, 2, $2, 'unrelated', 'integration', 'merged', $3, 'title_body', true, $4, $4, $7, $6, 9001, 9003)`,
		liveRepo, stepRecordsHead, issue, now, now.Add(-7*time.Hour-30*time.Minute), strings.Repeat("e", len(stepRecordsHead)),
		now.Add(-time.Hour))
	return err
}

func readerNativeClaim(r *ownerStepsRig, root, issue, team string, worker readerNativeWorker) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	token, err := claim.AgentToken(r.project, issue, claim.Agent(worker.agent))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: r.project, Tree: root, Issue: issue, Role: claim.RoleReviewer,
		Generation: 1, ServingGeneration: 1, State: worker.state, Session: worker.session,
		SessionFile: sessionFile(worker.session), PluginContract: api.DaemonAPIVersion(),
	}); err != nil {
		t.Fatalf("setup: store %s reviewer: %v", worker.state, err)
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into task_agent_launches
			(issue, task_key, attempt, launch, team_run, binding_id, claim_token, session, process_generation)
			values ($1, $2, $3::uuid, 1, $4::uuid, $5::uuid, $6, $7, 1)`,
			issue, worker.key, worker.attempt, team, worker.binding, token, worker.session)
		return err
	}); err != nil {
		t.Fatalf("setup: record exact local launch for %s: %v", token, err)
	}
}
