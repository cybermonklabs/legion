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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
	dispatch := startHandoffDispatch(t, checkout)
	r := seededOwnerStepsRig(t, proof, dispatch.scratchDispatch, 2, config.Project{}, newStepRecordsGitHub(t))
	approvals := versionNewsLive{liveProof: r.liveProof, dispatch: dispatch.scratchDispatch, client: dispatch.client, running: "setup"}
	planned := readerTree{root: r.issues[0].key}
	defaults := readerTree{root: r.issues[1].key}
	for _, tree := range []*readerTree{&planned, &defaults} {
		tree.spec = r.specs[tree.root]
	}
	for version := 2; version <= 3; version++ {
		readerUpload(r, planned.root, "spec.md", planned.spec, readerSpec(version), version)
	}
	approvals.approve(planned.spec, 3)
	readerUpload(r, planned.root, "spec.md", planned.spec, readerSpec(4), 4)
	readerUpload(r, defaults.root, "spec.md", defaults.spec, readerSpec(2), 2)
	approvals.approve(defaults.spec, 2)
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

	r.boot()
	r.registerArchitects()
	readerRegister(r, planned.root, planned.root, planned.rootPlan, 7, readerPlanTasks)
	readerRegister(r, planned.root, planned.child, planned.childPlan, 1, 1)
	readerRegister(r, defaults.root, defaults.child, defaults.childPlan, 1, 1)
	readerUpload(r, planned.root, "plan.md", planned.rootPlan, readerPlanBlock("draft-eight", "", ""), 8)
	now := time.Now().UTC().Truncate(time.Microsecond)
	readerHistory(r, planned, defaults, now)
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
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
		"name": name, "content": markdown,
	}, http.StatusCreated, &answer)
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
	attributes := ` steps="implementer reviewer"`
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

func readerHistory(r *ownerStepsRig, planned, defaults readerTree, now time.Time) {
	r.t.Helper()
	ctx := r.t.Context()
	// Register the plans first; seed the history of their tasks without driving hundreds of worker turns.
	var workers []supervise.Claim
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, tree := range []readerTree{planned, defaults} {
			c := r.workerOf(tree.root, claim.RoleArchitect)
			opened := now.Add(-82 * time.Hour)
			if err := r.records.RecordWorkStart(ctx, tx, tree.root, 1, record.WorkStart{
				At: opened, Generation: 1, Claim: c.token, Session: c.session,
			}); err != nil {
				return err
			}
			approved := 3
			if tree.rootPlan == "" {
				approved = 2
			}
			if _, err := r.records.RecordDesignApproval(ctx, tx, tree.root, tree.spec, record.DesignStepSpec,
				approved, record.EventMark{At: opened}); err != nil {
				return err
			}
			if err := r.records.PutGoalCheck(ctx, tx, record.GoalCheck{Issue: tree.root, Opening: tree.root,
				Generation: 1, OpenedAt: opened, DueAt: now.Add(24 * time.Hour)}); err != nil {
				return err
			}
		}
		if err := r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: defaults.root, Generation: 1,
			Source: record.PlanSourceDefault, GivenAt: now}, []record.PlanTask{{Issue: defaults.root,
			Generation: 1, Task: plandomain.DefaultTask, State: record.TaskWaiting, StepsByDefault: true, Merges: true}},
			[]record.PlanStep{{Issue: defaults.root, Generation: 1, Task: plandomain.DefaultTask, Position: 1,
				Role: string(claim.RoleImplementer), Type: plandomain.TypeImplementation}}); err != nil {
			return err
		}
		for _, issue := range []string{planned.root, planned.child, defaults.child} {
			stored, err := r.records.Plan(ctx, tx, issue, 1)
			if err != nil {
				return err
			}
			if stored == nil || len(stored.Tasks) == 0 {
				return fmt.Errorf("no selected tasks on %s", issue)
			}
			for n, task := range stored.Tasks {
				started := now.Add(-4*time.Hour - 40*time.Minute + time.Duration(n)*time.Second)
				var ended, merged time.Time
				if issue != planned.root {
					started = now.Add(-2*time.Hour - 30*time.Minute)
				} else {
					switch n {
					case 0:
						started = now.Add(-72*time.Hour - 30*time.Minute)
					case 1:
						started = now.Add(-10*time.Hour - 30*time.Minute)
					case 2:
						started, ended = now.Add(-11*time.Hour), now.Add(-8*time.Hour-30*time.Minute)
					case 3:
						started, ended, merged = now.Add(-12*time.Hour), now.Add(-9*time.Hour), now.Add(-7*time.Hour-30*time.Minute)
					}
				}
				step := stored.Steps[task.Task][1]
				role := claim.RoleReviewer
				token, err := record.StepRunClaim(r.cfg.Project, issue, role, step, true)
				if err != nil {
					return err
				}
				var pr *record.PullRequest
				if !merged.IsZero() {
					branch, err := r.records.AssignTaskBranch(ctx, tx, task.ID)
					if err != nil {
						return err
					}
					pr = &record.PullRequest{Issue: issue, Generation: 1, Repo: liveRepo, Number: 1,
						Branch: branch, Base: "main", HeadSHA: stepRecordsHead,
						State: record.PullRequestMerged, MergeSHA: stepRecordsHead, MergedAt: merged}
					if err := r.records.PutPullRequest(ctx, tx, *pr); err != nil {
						return err
					}
				}
				if err := readerRun(ctx, tx, r.records, task, token, started, ended, pr); err != nil {
					return err
				}
				if issue == planned.root && n < 2 {
					session := r.newSession("reader-reviewer")
					worker := supervise.Claim{Token: token, Project: r.project, Tree: planned.root, Issue: issue,
						Role: role, Generation: 1, ServingGeneration: 1, State: supervise.StateWorking,
						Session: session, SessionFile: sessionFile(session), PluginContract: api.DaemonAPIVersion()}
					if n == 0 {
						worker.State, worker.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByOperator
					}
					workers = append(workers, worker)
				}
			}
			member, err := r.records.Issue(ctx, tx, issue)
			if err != nil {
				return err
			}
			if member == nil {
				return fmt.Errorf("no recorded member %s", issue)
			}
			if err := r.records.PutStanding(ctx, tx, *member, record.PhaseCopy{Phase: phase.Reviewing}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("setup: seed goal and task history: %v", err)
	}
	for _, worker := range workers {
		if _, err := r.st.AdmitClaim(ctx, worker); err != nil {
			r.t.Fatalf("setup: store %s reviewer: %v", worker.State, err)
		}
	}
}

func readerRun(ctx context.Context, tx pgx.Tx, records record.Store, task record.PlanTask, token claim.Token, started, ended time.Time, pr *record.PullRequest) error {
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	state := record.TaskRunning
	if !ended.IsZero() {
		state = record.TaskPassed
	}
	if err := records.MoveTask(ctx, tx, task.ID, place, state); err != nil {
		return err
	}
	run, err := records.StartRun(ctx, tx, task.ID, place, record.RunStart{
		Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 1}, PullRequestRead: true, PullRequest: pr,
		Record: func(record.StepRef) record.StepRecord {
			var end *time.Time
			if !ended.IsZero() {
				end = &ended
			}
			return record.StepRecord{Task: task.Task, Kind: place.Kind, Step: place.Position, Role: "reviewer",
				Agent: string(token), Generation: 1, StartedAt: &started, EndedAt: end}
		},
	})
	if err != nil || ended.IsZero() {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	return err
}
