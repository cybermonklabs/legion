package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	endCICheck      = "k-ci"
	endCIJob        = "acme-unit"
	endControl      = "The fixture with a broken assertion fails."
	endVerification = `:::check{#k-manual when="before_merge" negative_control="` + endControl + `"}
The tester checks the changed behavior.
:::

:::check{#k-ci when="before_merge" ci_check="acme-unit" negative_control="A broken unit test fails the job."}
The unit job passes at this head.
:::
`
)

// The first check rejects a done rule that ignores an unfinished CI job. The two
// outcomes then distinguish an automatic side attempt from a return of the main
// implementation step, and a repeated failure from a fresh attempt.
func TestVFixEndChecksBeforeDone(t *testing.T) {
	t.Run("A_second_failure_notifies_without_a_second_fix", func(t *testing.T) {
		r := newCIFixEndRig(t)
		implementer, step, head, number := r.passTesterWhileCIRuns()
		r.assertBeforeMerge("initial run has not ended", "a")
		r.runNoCommitFix(implementer, step, head, number)
		r.settleCI(number, head, "not_completed")
		r.settleCI(number, head, "failure")
		r.assertFixStarts("a", head, 1)
		r.awaitOwnerNotice("ci-failed", endCICheck)
		r.assertBeforeMerge("second run failed", "a")
		r.assertPass("a", 0)
		r.assertFixRecords(implementer, head)
		r.drainMessages()
		r.assertNoFixPrompt(implementer)
	})
	t.Run("B_success_releases_done_without_a_return", func(t *testing.T) {
		r := newCIFixEndRig(t)
		implementer, step, head, number := r.passTesterWhileCIRuns()
		r.assertBeforeMerge("initial run has not ended", "a")
		r.runNoCommitFix(implementer, step, head, number)
		r.assertBeforeMerge("fix did not change the head or pass CI", "a")
		r.settleCI(number, head, "not_completed")
		r.settleCI(number, head, "success")
		retro, retrospection := r.takeStep("a", phase.Retro)
		r.retroOf(retro, retrospection)
		merger, merge := r.takeStep("a", phase.Merging)
		r.agentMerges(merger, merge, phase.Done)
		r.assertPass("a", 0)
		r.awaitProjectFixCount(1)
	})
}

func TestCIFixReturnsToAdmissionWhenTheCapIsFull(t *testing.T) {
	r := newCIFixEndRigAtCap(t, endVerification, 1)
	implementer, _, head, number := r.passTesterWhileCIRuns()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "acceptance to release the sole slot", func() bool {
		return r.d.state().Issues[r.key].Slot == nil
	})

	var holder createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "Occupy the sole admission slot", "spec": "An unrelated change holds the slot.",
	}, http.StatusCreated, &holder)
	r.person(http.MethodPatch, "/api/v1/issues/"+holder.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the unrelated issue to take the only slot", func() bool {
		return r.d.state().Issues[holder.Key].Slot != nil
	})

	r.settleCI(number, head, "failure")
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the CI fix to enter the returning slot queue", func() bool {
		state := r.d.state()
		got := state.Issues[r.key]
		line := got.WaitingLine
		return state.Admission.Cap == 1 && state.Issues[holder.Key].Slot != nil && got.Slot == nil &&
			line != nil && line.Kind == "returning" && strings.Contains(line.Reason, "The CI fix needs an admission slot.") && line.Since != nil
	})
	r.assertFixStarts("a", head, 1)
	r.assertNoFixPrompt(implementer)

	r.person(http.MethodPatch, "/api/v1/issues/"+holder.Key, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	fixer, fix := r.takeStep("a", phase.Implementing)
	if fixer.token != implementer.token || fixer.session != implementer.session || !strings.Contains(fix.text, head) {
		t.Fatalf("the slot went to the wrong work: %s/%s %s", fixer.token, fixer.session, fix.text)
	}
	state := r.d.state()
	if state.Issues[holder.Key].Slot != nil || state.Issues[r.key].Slot == nil {
		t.Fatalf("the fix started without getting the holder's released slot: %+v", state.Admission)
	}
	r.finishStep(fixer, "implement", api.HandoffCompleteRequest{Summary: "External failure; no commit.", Commit: head})
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the completed repair to release its slot", func() bool {
		return r.d.state().Issues[r.key].Slot == nil
	})
}

func TestCIFixFollowsARealTaskBranchWithoutAPullRequest(t *testing.T) {
	r := newCIFixEndRigWith(t, endCIOnly)
	r.giveExplicitCIFixPlan(fmt.Sprintf(`:::plan_task{#a steps="implementer" merges="false"}
Prepare the work of A.
:::

:::plan_task{#c steps="tester" merges="true" needs="dispatch://%[1]s/artifact/plan-md#b-a" attests="dispatch://%[1]s/artifact/plan-md#b-a"}
Test A and merge the issue's work.
:::
`, r.key), false, "c", "a")
	r.openGate(phase.Implementing)
	original, step := r.takeStep("a", phase.Implementing)
	commit := func(description string) string {
		r.inPod(step.dir, "commit", "--quiet", "--allow-empty", "-m", description)
		r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
		return r.inPod(step.dir, "rev-parse", "HEAD")
	}
	base, err := r.repo.TryHead(step.branch)
	if err != nil {
		base = strings.Repeat("0", 40)
	}
	now := time.Now().UTC().Truncate(time.Second)
	first := commit("A's first branch commit")
	r.publishTaskBranchPush(step, base, first, now)
	r.settleCI(0, first, "not_completed")
	r.finishStep(original, "implement", api.HandoffCompleteRequest{Summary: "A is ready to test", Commit: first})
	r.awaitTaskState("a", record.TaskPassed)

	middle := commit("A's second branch commit")
	current := commit("A's third branch commit")
	r.publishTaskBranchPush(step, middle, current, now.Add(2*time.Second))
	r.publishTaskBranchPush(step, first, middle, now.Add(time.Second))
	page := r.settleCI(0, current, "failure")
	fixer, fix := r.takeStep("a", phase.Implementing)
	if fixer.token != original.token || fix.branch != step.branch || fix.dir != step.dir ||
		r.repo.Head(t, step.branch) != current || r.openPullOf(step.branch) != 0 {
		t.Fatalf("the repair left its original agent or branch: original %s at %+v; fix %s at %+v", original.token, step, fixer.token, fix)
	}
	for _, word := range []string{endCICheck, endCIJob, current, page} {
		if !strings.Contains(fix.text, word) {
			t.Fatalf("the repair at the new branch head omits %q: %s", word, fix.text)
		}
	}
	r.assertFixStarts("a", current, 1)
	r.finishStep(fixer, "implement", api.HandoffCompleteRequest{Summary: "The failure is outside this change; no commit.", Commit: current})
	r.awaitOwnerNotice("ci-failed", endCICheck)
	r.assertFixStarts("a", "", 1)
}

func TestBranchOnlyImplementationCompletesWhenThePushEventWasLost(t *testing.T) {
	r := newCIFixEndRigWith(t, endCIOnly)
	r.giveExplicitCIFixPlan(fmt.Sprintf(`:::plan_task{#a steps="implementer" merges="false"}
Prepare the work of A.
:::

:::plan_task{#c steps="tester" merges="true" needs="dispatch://%[1]s/artifact/plan-md#b-a" attests="dispatch://%[1]s/artifact/plan-md#b-a"}
Test A and merge the issue's work.
:::
`, r.key), false, "c", "a")
	r.openGate(phase.Implementing)
	c, work := r.takeStep("a", phase.Implementing)
	before := r.inPod(work.dir, "rev-parse", "HEAD")
	r.inPod(work.dir, "commit", "--quiet", "--allow-empty", "-m", "Prepare the input")
	r.inPod(work.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+work.branch)
	head := r.repo.Head(t, work.branch)
	if head == before || r.openPullOf(work.branch) != 0 {
		t.Fatalf("the fixture needs a changed branch without a pull request: %s at %s", work.branch, head)
	}
	r.mu.Lock()
	r.branchMoves = append(r.branchMoves, githubrest.Activity{Ref: "refs/heads/" + work.branch, Before: before, After: head,
		Timestamp: time.Now().UTC().Truncate(time.Second)})
	r.mu.Unlock()

	r.finishStep(c, "implement", api.HandoffCompleteRequest{Summary: "A is ready.", Commit: head})
	r.awaitTaskState("a", record.TaskPassed)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "Dispatch to record the branch-only completion", func() bool {
		for _, step := range r.readStepHistory() {
			if step.Task == "a" && step.Step == 1 && step.Result == "passed" && step.EndCommit != nil && *step.EndCommit == head {
				return true
			}
		}
		return false
	})
}

func (r *ciFixEndRig) publishTaskBranchPush(step taskStep, before, after string, at time.Time) {
	r.t.Helper()
	subject := intake.GitHubRepositoryPrefix(r.issueRepo()) + ".push.branch." + strings.ReplaceAll(step.branch, ".", "_")
	id := r.publish(subject, "github", "ci-fix-head-"+after, string(r.encode(map[string]string{
		"kind": "push", "repo": liveRepo, "ref": "refs/heads/" + step.branch,
		"before": before, "after": after, "pushed_at": at.Format(time.RFC3339),
		"pusher": "legion-implement[bot]", "sender": "legion-implement[bot]",
	})))
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the daemon to apply "+id, func() bool {
		var known bool
		if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from processed_events where source = 'github' and event_id = $1)`, id).Scan(&known); err != nil {
			r.t.Fatal(err)
		}
		return known
	})
}

func TestCIMergingTaskStillRequiresAPullRequest(t *testing.T) {
	r := newCIFixEndRigWith(t, endCIOnly)
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	implementer, step := r.takeStep("a", phase.Implementing)
	r.inPod(step.dir, "commit", "--quiet", "--allow-empty", "-m", "A is ready to merge")
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	if r.openPullOf(step.branch) != 0 || r.repo.Head(t, step.branch) != head {
		t.Fatalf("the test needs a live branch at %s without an open pull request", head)
	}
	req := api.HandoffCompleteRequest{Summary: "A is ready to merge", Commit: head, Report: r.report(implementer.session, "implement")}
	status, body := r.complete(implementer, req)
	if status != http.StatusConflict || !strings.Contains(body, "HANDOFF_NO_PULL_REQUEST") {
		t.Fatalf("a merging implementation without a pull request answered %d %s; want 409 HANDOFF_NO_PULL_REQUEST", status, body)
	}
}

func TestCIFixReportNamesTheCurrentWholeCommit(t *testing.T) {
	const second = "k-ci-second"
	r := newCIFixEndRigWith(t, endVerification+`
:::check{#k-ci-second when="before_merge" ci_check="acme-unit" negative_control="A broken assertion fails the second check."}
The job also checks the second behavior.
:::
`)
	_, _, head, n := r.passTesterWhileCIRuns()
	r.settleCI(n, head, "failure")
	r.awaitCheck(head, second, "no", "failure", 0)
	fixer, _ := r.takeStep("a", phase.Implementing)
	for _, wrong := range []string{r.repo.Head(t, "main"), head[:12]} {
		req := api.HandoffCompleteRequest{Summary: "The job failed outside this change.", Commit: wrong,
			Report: r.report(fixer.session, "implement")}
		if status, body := r.complete(fixer, req); status != http.StatusConflict || !strings.Contains(body, "HANDOFF_CI_HEAD_CHANGED") {
			t.Fatalf("repair completion for %s at current head %s answered %d %s; want 409 HANDOFF_CI_HEAD_CHANGED", wrong, head, status, body)
		}
	}
	r.finishStep(fixer, "implement", api.HandoffCompleteRequest{Summary: "No commit.", Commit: head})
	r.assertFixRecords(fixer, head)
	for _, step := range r.readStepHistory() {
		if step.Step == 1 && step.Attempt == 2 && slices.Equal(step.FixChecks, []string{endCICheck, second}) {
			return
		}
	}
	t.Fatalf("the completed fix did not keep both %s and %s in one Dispatch step record", endCICheck, second)
}

func TestCIFixCompletesWhenGitHubHasThePushButLegionMissedIt(t *testing.T) {
	r := newCIFixEndRig(t)
	_, _, before, number := r.passTesterWhileCIRuns()
	r.settleCI(number, before, "failure")
	fixer, fix := r.takeStep("a", phase.Implementing)
	r.inPod(fix.dir, "commit", "--quiet", "--allow-empty", "-m", "Repair the failed job")
	r.inPod(fix.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+fix.branch)
	head := r.inPod(fix.dir, "rev-parse", "HEAD")
	if head == before || r.repo.Head(t, fix.branch) != head {
		t.Fatalf("repair did not push a new head on %s: old %s, pushed %s", fix.branch, before, head)
	}
	var recorded string
	if err := r.st.Pool().QueryRow(t.Context(), `select head_sha from pull_requests
		where issue = $1 and repo = $2 and number = $3`, r.key, liveRepo, number).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != before {
		t.Fatalf("the fixture must withhold synchronize: recorded %s, want old head %s", recorded, before)
	}

	r.finishStep(fixer, "implement", api.HandoffCompleteRequest{Summary: "Repaired the job.", Commit: head})
	r.awaitPullHead(number, head)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "Dispatch to record the repair at its pushed head", func() bool {
		for _, step := range r.readStepHistory() {
			if step.Task == "a" && step.Step == 1 && step.Attempt == 2 && step.Result == "passed" && step.Session == fixer.session &&
				step.StartCommit != nil && *step.StartCommit == before && step.EndCommit != nil && *step.EndCommit == head {
				return true
			}
		}
		return false
	})
}

type ciFixEndRig struct {
	*tasksRig
	ci          jetstream.KeyValue
	runID       int
	mu          sync.Mutex
	runs        map[string]map[string]any
	branchMoves []githubrest.Activity
	mainMerges  int
	requiredCI  bool
}

func newCIFixEndRig(t *testing.T) *ciFixEndRig {
	t.Helper()
	return newCIFixEndRigWith(t, endVerification)
}

func newCIFixEndRigWith(t *testing.T, verification string) *ciFixEndRig {
	t.Helper()
	return newCIFixEndRigAtCap(t, verification, 8)
}

func newCIFixEndRigAtCap(t *testing.T, verification string, cap int) *ciFixEndRig {
	t.Helper()
	broker := testnats.URL(t)
	proof := newLiveProofWith(t, broker, false, true)
	ci, err := proof.js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "envoy_ci_state", TTL: time.Hour})
	if err != nil {
		t.Fatalf("create the listener's CI bucket: %v", err)
	}
	tasks := newTasksPodRig(t, &proof, false)
	r := &ciFixEndRig{tasksRig: tasks, ci: ci, runs: map[string]map[string]any{}}
	app := newRigGitHubCore(t, tasks.repo.Head(t, "main"))
	app.repository = liveRepo
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations", app.installations)
	mux.HandleFunc("GET /repos/"+liveRepo+"/installation", app.installation)
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", app.accessToken)
	mux.HandleFunc("GET /installation/repositories", app.repositories)
	mux.HandleFunc("GET /repos/"+liveRepo+"/commits/{head}/check-runs", r.checkRuns)
	mux.HandleFunc("GET /repos/"+liveRepo+"/activity", r.githubBranchMoves)
	mux.HandleFunc("POST /repos/"+liveRepo+"/merges", r.mergeRequest)
	mux.HandleFunc("PUT /repos/"+liveRepo+"/pulls/{number}/merge", func(w http.ResponseWriter, req *http.Request) {
		r.t.Errorf("unexpected direct merge request: %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("/", tasks.serveGitHub)
	tasks.githubURL = githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: broker, github: tasks.githubURL,
		env: []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1"}})
	tasks.ownerStepsRig = seededOwnerStepsRig(t, proof, dispatch, 1, config.Project{}, nil)
	tasks.cfg.AdmissionCap = cap
	tasks.document("verification.md", verification)
	tasks.boot()
	tasks.registerArchitects()
	architect := tasks.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	tasks.keepSessionFile(tasks.key, architect.session)
	return r
}

func (r *ciFixEndRig) githubBranchMoves(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	moves := []githubrest.Activity{}
	for _, move := range r.branchMoves {
		if move.Ref == req.URL.Query().Get("ref") {
			moves = append(moves, move)
		}
	}
	if err := json.NewEncoder(w).Encode(moves); err != nil {
		r.t.Error(err)
	}
}

func (r *ciFixEndRig) checkRuns(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	run := r.runs[req.PathValue("head")]
	r.mu.Unlock()
	// Fix evidence comes from Dispatch. The daemon's own installation cannot
	// read the job details from GitHub in this fixture.
	if req.Header.Get("Authorization") != "Bearer "+doneByChecksAppToken {
		run = nil
	}
	runs := []map[string]any{}
	if run != nil && (req.URL.Query().Get("page") == "" || req.URL.Query().Get("page") == "1") {
		runs = append(runs, run)
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs}); err != nil {
		r.t.Errorf("serve GitHub check runs: %v", err)
	}
}

func (r *ciFixEndRig) mergeRequest(w http.ResponseWriter, req *http.Request) {
	var body json.RawMessage
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var merge struct{ Base, Head string }
	if err := json.Unmarshal(body, &merge); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if merge.Base == "main" {
		if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer agent-of-") {
			r.t.Errorf("the daemon tried to merge %s into main; only the merger agent may do that", merge.Head)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		head, err := r.repo.TryHead(merge.Head)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		r.mu.Lock()
		r.mainMerges++
		allowed := !r.requiredCI || r.runs[head]["conclusion"] == "success"
		r.mu.Unlock()
		if !allowed {
			w.WriteHeader(http.StatusConflict)
			return
		}
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	r.serveGitHub(w, req)
}

func (r *ciFixEndRig) passTesterWhileCIRuns() (*stepClaimant, taskStep, string, int) {
	r.t.Helper()
	r.givePlan("implementer", "tester", "acceptance:owner")
	r.openGate(phase.Implementing)
	implementer, step := r.takeStep("a", phase.Implementing)
	r.implement(implementer, step)
	tester, testing := r.takeStep("a", phase.Testing)
	head, number := r.pullOf(testing)
	r.settleCI(number, head, "not_completed")
	r.recordTesterResult(tester, head, "pass", "yes")
	r.finishStep(tester, "test", api.HandoffCompleteRequest{Summary: "manual check passed", Verdict: "pass", Commit: head})
	r.acceptCIFixTask("a")
	return implementer, step, head, number
}

func (r *ciFixEndRig) acceptCIFixTask(task string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, task+" waits for owner acceptance", func() bool {
		for _, byTask := range r.readStepHistory() {
			if byTask.Task == task && byTask.Role == "acceptance" && byTask.EndedAt == nil {
				return true
			}
		}
		return false
	})
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{
		GrantID: owner.grant(), Issue: r.key, Task: task,
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("accept task %s = %d %s; want 200", task, status, body)
	}
	owner.endTurn()
}

func (r *ciFixEndRig) takeStep(task string, at phase.Phase) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere(fmt.Sprintf("%s's %s step", task, at), func(step taskStep) bool {
		return step.task == task && step.phase == string(at)
	})
}

func (r *ciFixEndRig) pullOf(step taskStep) (string, int) {
	r.t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		r.t.Fatalf("task %s has no open pull request on %s", step.task, step.branch)
	}
	return r.repo.Head(r.t, step.branch), number
}

func (r *ciFixEndRig) finishStep(c *stepClaimant, word string, req api.HandoffCompleteRequest) {
	r.t.Helper()
	if req.Report == "" {
		req.Report = r.report(c.session, word)
	}
	if status, body := r.complete(c, req); status != http.StatusOK {
		r.t.Fatalf("%s completion by %s at %s = %d %s; want 200", word, c.token, req.Commit, status, body)
	}
	c.endTurn()
}

func (r *ciFixEndRig) recordTesterResult(c *stepClaimant, head, verdict, state string) {
	r.t.Helper()
	status, body := r.agent(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": c.session}, "check": "k-manual",
		"role": "tester", "verdict": verdict, "commit": head, "observed": "The tester exercised the change at " + head,
		"negative_control": endControl,
	})
	if status != http.StatusCreated {
		r.t.Fatalf("record the tester's result at %s: %d %s; want 201", head, status, body)
	}
	r.awaitCheck(head, "k-manual", state, "", 0)
}

func (r *ciFixEndRig) checkSequence(head, check string) (seq int64, state, ciCase string) {
	r.t.Helper()
	err := r.st.Pool().QueryRow(r.t.Context(), `select dispatch_seq, state, ci_case from check_states
		where issue = $1 and repo = $2 and head = $3 and check_id = $4`, r.key, liveRepo, head, check).Scan(&seq, &state, &ciCase)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read Dispatch check %s at %s: %v", check, head, err)
	}
	return seq, state, ciCase
}

func (r *ciFixEndRig) awaitCheck(head, check, wantState, wantCase string, after int64) {
	r.t.Helper()
	var seq int64
	var state, ciCase string
	if !testwait.Holds(testwait.Bounded(r.t, stepRecordsWait, time.Second), 50*time.Millisecond, func() bool {
		seq, state, ciCase = r.checkSequence(head, check)
		return seq > after && ciCase == wantCase && (wantState == "" || state == wantState)
	}) {
		r.t.Fatalf("no new Dispatch check event for %s/%s at %s: held %s/%s at seq %d; want state %q, CI case %q after %d",
			r.key, check, head, state, ciCase, seq, wantState, wantCase, after)
	}
}

// Write the GitHub listener's record and publish its settlement. Dispatch, not this
// helper, chooses the check state, serial, and issue, then publishes to daemon intake.
func (r *ciFixEndRig) settleCI(number int, head, ciCase string) string {
	r.t.Helper()
	before, _, _ := r.checkSequence(head, endCICheck)
	r.runID++
	id := r.runID
	page := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", liveRepo, id+1000, id+2000)
	now := time.Now().UTC()
	at := now.Format(time.RFC3339Nano)
	status, conclusion, group, wantState := "completed", ciCase, "failed", "no"
	switch ciCase {
	case "not_completed":
		status, conclusion, group, wantState = "in_progress", "", "running", ""
	case "success":
		group, wantState = "passed", "yes"
	case "failure":
	default:
		r.t.Fatalf("unsupported fixture CI case %q", ciCase)
	}
	owner, repository, _ := strings.Cut(liveRepo, "/")
	scope, keySegment := fmt.Sprint(number), fmt.Sprintf("pr%d", number)
	if number == 0 {
		scope, keySegment = "branch", "branch"
	}
	r.mu.Lock()
	r.runs[head] = map[string]any{"id": id, "name": endCIJob, "status": status, "conclusion": conclusion,
		"html_url": page, "started_at": at, "app": map[string]any{"id": 1, "slug": "github-actions"},
		"output": map[string]string{"title": "Unit test report", "summary": "The unit job ran."}}
	if status == "completed" {
		r.runs[head]["completed_at"] = at
	}
	r.mu.Unlock()
	encoded := r.encode(map[string]any{
		"owner": owner, "repo": repository, "number": scope, "sha": head,
		"checks": map[string]any{endCIJob: map[string]any{"name": endCIJob, "check_run_id": id,
			"url": page, "status": status, "conclusion": conclusion, "observed_at": at, "started_at": at, "app_id": "1"}},
		"suites": map[string]any{}, "last_event_at": now.UnixMilli(), "generation": 1, "schema": 1, "webhook": true, "webhook_at": now.UnixMilli(),
	})
	key := fmt.Sprintf("%s.%s.%s.%s", owner, repository, keySegment, head)
	if _, err := r.ci.Put(r.t.Context(), key, encoded); err != nil {
		r.t.Fatalf("write CI record %s: %v", key, err)
	}
	if number == 0 {
		// Dispatch watches the branch record itself; there is no PR settlement.
		r.awaitCheck(head, endCICheck, wantState, ciCase, before)
		return page
	}
	payload := map[string]any{
		"kind": "checks", "repo": liveRepo, "number": fmt.Sprint(number), "sha": head,
		"generation": id, "snapshot": fmt.Sprintf("%064x", id), "settled_at": now.UnixMilli(),
		"check_runs": []map[string]any{{"name": endCIJob, "id": id}},
	}
	for _, name := range []string{"failed", "passed", "running", "queued", "cancelled", "skipped"} {
		checks := []string{}
		if name == group {
			checks = append(checks, endCIJob)
		}
		payload[name] = map[string]any{"count": len(checks), "checks": checks}
	}
	r.publish(fmt.Sprintf("%s.pr.%d.checks", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github",
		fmt.Sprintf("ci-fix-end-%d-%d", number, id), string(r.encode(payload)))
	r.awaitCheck(head, endCICheck, wantState, ciCase, before)
	return page
}

func (r *ciFixEndRig) encode(value any) []byte {
	r.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		r.t.Fatal(err)
	}
	return data
}

func (r *ciFixEndRig) pullEvent(step taskStep, number int, head, action string, extra map[string]string) {
	r.t.Helper()
	var fields map[string]string
	for _, pull := range r.repo.PullRequests() {
		if pull.Number == number {
			fields = map[string]string{"action": action, "kind": "pr", "repo": liveRepo, "number": fmt.Sprint(number),
				"head_sha": head, "head_ref": step.branch, "head_repo": liveRepo, "base_ref": pull.Base,
				"title": pull.Title, "body": pull.Body, "updated_at": time.Now().UTC().Format(time.RFC3339Nano),
				"url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)}
			break
		}
	}
	if fields == nil {
		r.t.Fatalf("GitHub has no pull request #%d for %s", number, action)
	}
	for k, v := range extra {
		fields[k] = v
	}
	id := r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github",
		fmt.Sprintf("ci-fix-end-%d-%s-%s", number, action, head), string(r.encode(fields)))
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the daemon to apply "+id, func() bool {
		var known bool
		if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from processed_events where source = 'github' and event_id = $1)`, id).Scan(&known); err != nil {
			r.t.Fatal(err)
		}
		return known
	})
}

func (r *ciFixEndRig) assertBeforeMerge(when, task string) {
	r.t.Helper()
	var starts int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from step_starts
		where issue = $1 and task = $2 and kind in ('retro', 'merge')`, r.key, task).Scan(&starts); err != nil {
		r.t.Fatal(err)
	}
	state, ok := r.taskStates()[task]
	if !ok || state == record.TaskDone || starts != 0 || r.d.state().Issues[r.key].Phase == phase.Done {
		r.t.Fatalf("%s: %s/%s state %q (present %t), retro/merge starts %d; want task present, not done, and neither start",
			when, r.key, task, state, ok, starts)
	}
}

func (r *ciFixEndRig) agentMerges(merger *stepClaimant, step taskStep, wantPhase phase.Phase) string {
	r.t.Helper()
	head, n := r.pullOf(step)
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{
		"base": "main", "head": step.branch, "commit_message": fmt.Sprintf("Merge pull request #%d", n),
	}, http.StatusCreated, &merge)
	r.hub(step.task, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, n), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[n] = merge.SHA
	r.githubMu.Unlock()
	merger.endTurn()
	r.pullEvent(step, n, head, "closed", map[string]string{"merged": "true", "merge_commit_sha": merge.SHA,
		"merged_at": time.Now().UTC().Format(time.RFC3339Nano)})
	if wantPhase != "" {
		r.waitPhase(wantPhase)
	}
	return merge.SHA
}

func (r *ciFixEndRig) runNoCommitFix(c *stepClaimant, implementation taskStep, head string, number int) {
	r.t.Helper()
	before := r.repo.Head(r.t, implementation.branch)
	if before != head {
		r.t.Fatalf("fix started from %s; the task's head is %s", head, before)
	}
	cursor := r.dependentStepSnapshot(implementation.task)
	page := r.settleCI(number, head, "failure")
	prompt, ok := c.receiveWithin(stepRecordsWait, (*stepClaimant).relaunched)
	if !ok {
		r.t.Fatalf("Dispatch recorded %s failure at %s, but the original implementer %s received no fix", endCICheck, head, c.token)
	}
	for _, value := range []string{endCICheck, endCIJob, head, page} {
		if !strings.Contains(prompt.Message, value) {
			r.t.Fatalf("the fix delivered to %s omits %q: %s", c.token, value, prompt.Message)
		}
	}
	if before, begun := c.begunAt(prompt); begun {
		c.awaitTurn(prompt, before)
	} else {
		c.answer()
		c.startTurn(prompt)
	}
	r.finishStep(c, "implement", api.HandoffCompleteRequest{Summary: "The job failed outside this change; no commit.", Commit: head})
	if after := r.repo.Head(r.t, implementation.branch); after != head {
		r.t.Fatalf("a fix with no commit moved %s from %s to %s", implementation.branch, head, after)
	}
	if got := r.dependentStepSnapshot(implementation.task); got.position != cursor.position {
		r.t.Fatalf("a fix with no commit changed the primary cursor: before %+v, after %+v", cursor, got)
	}
	r.assertPass(implementation.task, 0)
	r.assertFixRecords(c, head)
}

func (r *ciFixEndRig) drainMessages() {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "CI-related outbox deliveries to finish", func() bool {
		for _, kind := range []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindRoleMessage,
			record.OutboxKindAgentMessage, record.OutboxKindCapPrompt, record.OutboxKindHookPrompt, record.OutboxKindStepRecord} {
			if r.unfinishedRows(kind) != 0 {
				return false
			}
		}
		return true
	})
}

// Count both queued and recorded starts. Delivering a start removes its
// outbox row, and a resend of the same entry is not a second attempt.
func (r *ciFixEndRig) assertFixStarts(task, head string, want int) {
	r.t.Helper()
	var got int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from (
		select payload->>'entry' as entry from outbox where issue = $1 and kind = 'supervise'
			and payload->>'planTask' = $2 and payload ? 'ciFix'
			and ($3 = '' or payload->'ciFix'->>'head' = $3)
		union
		select entry::text from step_starts where issue = $1 and task = $2 and generation = 1
			and record ? 'fixCheck' and ($3 = '' or start_commit = $3)
	) attempts`, r.key, task, head).Scan(&got); err != nil {
		r.t.Fatalf("read fix attempts of %s at %s: %v", task, head, err)
	}
	if got != want {
		r.t.Fatalf("attempts of the CI fix for %s at %s = %d, want %d", task, head, got, want)
	}
}

func (r *ciFixEndRig) assertNoFixPrompt(c *stepClaimant) {
	r.t.Helper()
	select {
	case extra := <-c.prompts:
		r.t.Fatalf("the same check at the same head prompted another implementation attempt: %s", extra.Message)
	default:
	}
}

func (r *ciFixEndRig) ownerNotices(kind string) []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, delivery := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))) {
		var n record.Notice
		if json.Unmarshal([]byte(delivery.Payload), &n) == nil && string(n.Kind) == kind {
			notices = append(notices, n)
		}
	}
	return notices
}

func (r *ciFixEndRig) awaitOwnerNotice(kind, names string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "one "+kind+" notice for "+r.key, func() bool {
		return len(r.ownerNotices(kind)) > 0 && r.unfinishedRows(record.OutboxKindNotice) == 0
	})
	if notices := r.ownerNotices(kind); len(notices) != 1 || !strings.Contains(notices[0].Reason, names) {
		r.t.Fatalf("owner got %+v; want one %s notice naming %q", notices, kind, names)
	}
}

func (r *ciFixEndRig) assertPass(task string, want int) {
	r.t.Helper()
	var got int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select pass from plan_tasks where issue = $1 and generation = 1 and task = $2`, r.key, task).Scan(&got); err != nil {
		r.t.Fatal(err)
	}
	if got != want {
		r.t.Fatalf("%s/%s counts %d returns, want %d", r.key, task, got, want)
	}
}

type ciFixEndStep struct {
	stepRecordRead
	FixCheck  string   `json:"fix_check"`
	FixChecks []string `json:"fix_checks"`
}

func (r *ciFixEndRig) readStepHistory() []ciFixEndStep {
	r.t.Helper()
	var read struct {
		Tasks []struct {
			Steps []ciFixEndStep `json:"steps"`
		} `json:"tasks"`
	}
	if err := r.personRead("/api/v1/issues/"+r.key+"/steps", &read); err != nil {
		r.t.Fatalf("read Dispatch step records for %s: %v", r.key, err)
	}
	var steps []ciFixEndStep
	for _, task := range read.Tasks {
		steps = append(steps, task.Steps...)
	}
	return steps
}

func (r *ciFixEndRig) assertStepCommits(task string, position int, start, end string) {
	r.t.Helper()
	var steps []ciFixEndStep
	if !testwait.Holds(testwait.Bounded(r.t, stepRecordsWait, time.Second), 50*time.Millisecond, func() bool {
		steps = r.readStepHistory()
		for _, s := range steps {
			if s.Task == task && s.Kind == "step" && s.Step == position && s.Result == "passed" && s.FixCheck == "" &&
				s.StartCommit != nil && *s.StartCommit == start && s.EndCommit != nil && *s.EndCommit == end {
				return true
			}
		}
		return false
	}) {
		r.t.Fatalf("Dispatch has no passing %s step %d from %s to %s: %+v", task, position, start, end, steps)
	}
}

func (r *ciFixEndRig) assertFixRecords(c *stepClaimant, head string) {
	r.t.Helper()
	var steps []ciFixEndStep
	if !testwait.Holds(testwait.Bounded(r.t, stepRecordsWait, time.Second), 100*time.Millisecond, func() bool {
		// Dispatch writes a record's end before it adds its end commit. Read
		// only after delivery has drained, not immediately before checking it.
		if r.unfinishedRows(record.OutboxKindStepRecord) != 0 {
			return false
		}
		steps = r.readStepHistory()
		for _, s := range steps {
			if s.Kind == "step" && s.Step == 1 && s.Attempt == 2 && s.EndedAt != nil {
				return s.EndCommit != nil
			}
		}
		return false
	}) {
		r.t.Fatalf("Dispatch has no ended implementation attempt 2: %+v", steps)
	}
	var primary, tested, fixed, accepted int
	for _, s := range steps {
		if s.Kind != "step" {
			continue
		}
		switch {
		case s.Step == 1 && s.Attempt == 1 && s.FixCheck == "" && s.Result == "passed" &&
			s.StartCommit == nil && s.EndCommit != nil && *s.EndCommit == head:
			primary++
		case s.Step == 2 && s.Attempt == 1 && s.FixCheck == "" && s.Result == "passed" &&
			s.StartCommit != nil && *s.StartCommit == head && s.EndCommit != nil && *s.EndCommit == head:
			tested++
		case s.Step == 1 && s.Attempt == 2 && s.FixCheck == endCICheck && s.Result == "passed" && s.Session == c.session &&
			s.StartCommit != nil && *s.StartCommit == head && s.EndCommit != nil && *s.EndCommit == head:
			fixed++
		case s.Step == 3 && s.Attempt == 1 && s.Role == "acceptance" && s.FixCheck == "" && s.Result == "passed" &&
			s.StartCommit != nil && *s.StartCommit == head && s.EndCommit != nil && *s.EndCommit == head:
			accepted++
		default:
			r.t.Errorf("unexpected Dispatch step record: %+v", s)
		}
	}
	if primary != 1 || tested != 1 || fixed != 1 || accepted != 1 {
		r.t.Fatalf("Dispatch holds %d primary implementations, %d tester passes, %d fixes and %d owner acceptances; want one of each at %s",
			primary, tested, fixed, accepted, head)
	}
}

func (r *ciFixEndRig) awaitProjectFixCount(want int) {
	r.t.Helper()
	var read struct {
		Issues []struct {
			Issue string `json:"issue"`
			Fixes *int   `json:"fixes"`
		} `json:"issues"`
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "Dispatch project plans to list "+r.key+" as finished", func() bool {
		if err := r.personRead("/api/v1/projects/"+r.cfg.Project+"/plans", &read); err != nil {
			r.t.Fatalf("read Dispatch project plans: %v", err)
		}
		for _, issue := range read.Issues {
			if issue.Issue == r.key {
				if issue.Fixes == nil || *issue.Fixes != want {
					r.t.Fatalf("Dispatch's finished plan for %s did not report %d fixes: %+v", r.key, want, read.Issues)
				}
				return true
			}
		}
		return false
	})
}
