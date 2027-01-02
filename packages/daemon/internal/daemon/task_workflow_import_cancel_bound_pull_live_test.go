//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTaskWorkflowImportCancelsTheBoundPullTaskLive cancels the only authored task of a running plan
// that the legion-v35.2.2 writer selected before the upgrade while its issue was still admitted, after
// the plan holder bound an open pull with an unmerged head to that task before the task had an attempt or report.
// With LEGION_E2E_CANCEL_BOUND_PULL_EARLIER=1 it skips the upgrade and requires the legion-v35.2.2 daemon
// to accept the same cancellation.
func TestTaskWorkflowImportCancelsTheBoundPullTaskLive(t *testing.T) {
	boundPullCancelRun(t, taskWorkflowImportInput(t, "legion-v35.2.2"))
}

const (
	boundPullCancelTask       = "work"
	boundPullCancelTitle      = "An open pull is bound before its task runs"
	boundPullCancelTag        = "legion-cancelled/bound-head"
	boundPullCancelSiblingTag = "legion-cancelled/bound-sibling"
	boundPullCancelReason     = "Retire the unstarted implementation and keep the head of its open pull."
	boundPullCancelPullBase   = int64(820000)
	boundPullCancelCheck      = "bound-still-required"
	boundPullCancelEarlierEnv = "LEGION_E2E_CANCEL_BOUND_PULL_EARLIER"
)

type boundPullCancelLegacy struct {
	Issue struct {
		Phase      string  `json:"phase"`
		HeldFrom   *string `json:"held_from"`
		HoldReason *string `json:"hold_reason"`
		Status     string  `json:"status"`
	} `json:"issue"`
	Tasks []struct {
		Generation int64  `json:"generation"`
		Task       string `json:"task"`
		State      string `json:"state"`
	} `json:"tasks"`
	Runs []json.RawMessage `json:"runs"`
}

func boundPullCancelRun(t *testing.T, input *twoTreeInputs) {
	t.Helper()
	earlier := os.Getenv(boundPullCancelEarlierEnv) == "1"
	writerInput := *input
	writerInput.Old = &writerInput.Server
	t.Setenv(lateCompletionDispatchBinary, testbuild.EnvoyBinary(t, "./cmd/dispatch"))
	r := newLateCompletionLive(t, runtime.BackendOmp, &writerInput, "cancel-bound-pull", "")
	readRateLaneLive(t, r.js)
	out := filepath.Join(filepath.Dir(os.Getenv("LEGION_E2E_TWO_TREE_INPUT")), "cancel_bound_pull")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	r.implementerCall.input = map[string]any{"op": "look"}
	r.implementerCall.release()
	looked := r.implementerCall.awaitResult(t, 2*time.Minute)
	r.note("the implementer of %s ended its held turn without a report (error %t): %s", r.key, looked.isError, looked.text)

	var created struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": boundPullCancelTitle}, http.StatusCreated, &created)
	if created.Key == "" {
		t.Fatalf("Dispatch created the issue %q with no key", boundPullCancelTitle)
	}
	key := created.Key
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	legacy := func(label string) boundPullCancelLegacy {
		t.Helper()
		var rows string
		if err := r.st.Pool().QueryRow(t.Context(), `select jsonb_build_object(
			'issue', (select jsonb_build_object('phase', i.phase, 'held_from', i.held_from, 'hold_reason', i.hold_reason, 'status', i.status,
				'generation', i.generation) from issues i where i.key = $1),
			'tasks', coalesce((select jsonb_agg(jsonb_build_object('generation', p.generation, 'task', p.task, 'state', p.state,
				'wait', p.step_wait, 'position', p.position) order by p.generation, p.task) from plan_tasks p where p.issue = $1), '[]'),
			'runs', coalesce((select jsonb_agg(jsonb_build_object('generation', s.generation, 'task', s.task, 'kind', s.kind,
				'starts', s.starts, 'run', s.run, 'claim', s.claim) order by s.generation, s.task, s.starts) from step_starts s where s.issue = $1), '[]'))::text`,
			key).Scan(&rows); err != nil {
			t.Fatalf("read the released writer's rows of %s %s: %v", key, label, err)
		}
		r.note("the released writer's rows of %s %s: %s", key, label, rows)
		var read boundPullCancelLegacy
		if err := json.Unmarshal([]byte(rows), &read); err != nil {
			t.Fatalf("decode the released writer's rows of %s %s: %v", key, label, err)
		}
		return read
	}
	h := r.twoTree
	t.Cleanup(h.stop)
	h.stop()
	r.d = h.boot(writerInput.Server, writerInput.Server, nil)
	architect, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(paneReady, 100*time.Millisecond, func() bool {
		current, _, found := r.listedClaim(architect)
		return found && current.Session != "" && freeForAnOperatorTask(current)
	}) {
		current, _, found := r.listedClaim(architect)
		legacy("while its architect did not start")
		t.Fatalf("the released writer's boot did not admit %s from the Dispatch listing and start its architect: %+v (listed %t)", key, current, found)
	}
	admitted := legacy("after its admission")
	if admitted.Issue.Phase != string(phase.Admitted) || len(admitted.Tasks) != 0 || len(admitted.Runs) != 0 {
		t.Fatalf("the premise: %s must stand admitted with no plan and no run before its plan, got %+v", key, admitted)
	}
	pane := r.panes[r.token(claim.RoleArchitect)]
	asked := 0
	act := func(call map[string]any) toolResult {
		t.Helper()
		asked++
		marker := fmt.Sprintf("CANCEL-BOUND-PULL-%d:", asked)
		r.await("the architect of "+key+" to stand between turns", paneReady, func() bool {
			current, _, found := r.listedClaim(architect)
			return found && current.Session != "" && freeForAnOperatorTask(current)
		})
		armed := pane.arm(marker, call, false)
		r.legionClaims("deliver", "--claim", string(architect), "--task", marker+" act on "+key+" with the legion tool.")
		result := armed.awaitResult(t, 2*time.Minute)
		r.note("the architect of %s: legion %v answered (error %t): %s", key, call["op"], result.isError, result.text)
		return result
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "plan.md",
		"content": ":::plan_task{#" + boundPullCancelTask + " steps=\"implementer\"}\nImplement the change " + key + " asks for.\n:::\n"},
		http.StatusCreated, &uploaded)
	doc := uploaded.Artifact.ID
	registered := act(map[string]any{"op": "register_plan", "issue": key, "artifactId": doc, "version": 1})
	var selected api.PlanRegisterResponse
	if registered.isError || json.Unmarshal([]byte(registered.text), &selected) != nil || selected.Plan.Version != 1 ||
		len(selected.Plan.Tasks) != 1 || selected.Plan.Tasks[0].ID != boundPullCancelTask ||
		!slices.Equal(selected.Plan.Tasks[0].Steps, []string{string(claim.RoleImplementer)}) {
		t.Fatalf("the released writer did not take version 1 of %s with the one authored task: %s", key, registered.text)
	}
	given := legacy("after version 1")
	if stopped := act(map[string]any{"op": "stop_task", "issue": key, "task": boundPullCancelTask}); stopped.isError {
		t.Fatalf("the released architect could not stop task %s of %s before its work: %s", boundPullCancelTask, key, stopped.text)
	}
	stoppedRows := legacy("after the stop")
	if stoppedRows.Issue.Phase != string(phase.Held) || stoppedRows.Issue.HeldFrom == nil || *stoppedRows.Issue.HeldFrom != string(phase.Admitted) ||
		len(stoppedRows.Tasks) != 1 || stoppedRows.Tasks[0].Task != boundPullCancelTask || stoppedRows.Tasks[0].State != "stopped" ||
		stoppedRows.Tasks[0].Generation != 1 || len(stoppedRows.Runs) != 0 {
		t.Fatalf("the premise: the released writer must select version 1 of %s and stop task %s before any run, held from admitted, got %+v",
			key, boundPullCancelTask, stoppedRows)
	}
	edit := func(label string, ops []map[string]string) int {
		t.Helper()
		var saved struct {
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+doc+"/edits", map[string]any{"ops": ops}, http.StatusOK, &saved)
		r.note("%s saved plan %s version %d", label, doc, saved.Version.Number)
		return saved.Version.Number
	}
	register := func(version int, cancellations []report.PlanTaskCancellation, archives []report.TaskArchive) toolResult {
		t.Helper()
		call := map[string]any{"op": "register_plan", "issue": key, "artifactId": doc, "version": version}
		if cancellations != nil {
			call["cancellations"] = cancellations
		}
		if archives != nil {
			call["archives"] = archives
		}
		return act(call)
	}
	requireAccepted := func(result toolResult, version int) api.PlanRegisterResponse {
		t.Helper()
		var answer api.PlanRegisterResponse
		if result.isError || json.Unmarshal([]byte(result.text), &answer) != nil || answer.Plan.Version != version ||
			answer.Plan.Tasks == nil || len(answer.Plan.Tasks) != 0 {
			t.Fatalf("the holder's cancellation of the bound-pull task at version %d answered (error %t) %s, want version %d with no tasks",
				version, result.isError, result.text, version)
		}
		return answer
	}
	cancellations := []report.PlanTaskCancellation{{Task: boundPullCancelTask, Reason: boundPullCancelReason}}
	main := r.head
	work, sibling := boundPullCancelRevisions(t, r, key, main)
	writeTaskImportEvidence(t, out, "task-import-released-plan.json", map[string]any{
		"issue": key, "writer": input.Server.Commit, "artifact": doc, "registered": json.RawMessage(registered.text),
		"given": given, "stopped": stoppedRows, "main": main, "work": work, "sibling": sibling,
	})

	remote := &cancelImportRemote{git: filepath.Join(t.TempDir(), "archive.git")}
	r.run.Run(filepath.Dir(remote.git), "git", "clone", "--bare", "--no-hardlinks", "--quiet", filepath.Join(filepath.Dir(r.home), "origin.git"), remote.git)
	r.run.Run(remote.git, "git", "update-ref", "refs/heads/main", main)
	retained := r.run.Run(remote.git, "git", "-c", "user.name=Archive", "-c", "user.email=archive@example.invalid",
		"commit-tree", work+"^{tree}", "-p", work, "-m", "retain the head of the open pull of "+key)
	r.run.Run(remote.git, "git", "update-ref", "refs/tags/"+boundPullCancelTag, retained)
	r.run.Run(remote.git, "git", "update-ref", "refs/tags/"+boundPullCancelSiblingTag, sibling)
	if base := r.run.Run(remote.git, "git", "merge-base", work, sibling); base != main {
		t.Fatalf("the sibling %s must share only main %s with the pull head %s, not %s", sibling, main, work, base)
	}
	if retained == work {
		t.Fatalf("the archived revision %s must stand above the pull head %s", retained, work)
	}
	if earlier {
		version := edit("the removal of the bound task", []map[string]string{{"op": "delete", "block": boundPullCancelTask}})
		requireAccepted(register(version, cancellations, []report.TaskArchive{{Task: boundPullCancelTask, Repository: liveRepo,
			Tag: boundPullCancelTag, Commit: work}}), version)
		return
	}
	h.stop()
	provider, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Close(testwait.Context(t)) })
	number := r.number + 1
	pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number)
	opened := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	if _, err := provider.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
			attribution_complete, read_via, facts_at)
		values ($1, $2, $3, $4, 'main', 'open', $5, 'title_body', $6, $7, $8, $8, 18, '', null, null, true, null, $8)`,
		liveRepo, number, work, claim.IssueBranch(key), key, key+" "+boundPullCancelTitle, pullURL, opened); err != nil {
		t.Fatal(err)
	}
	pullID := boundPullCancelPullBase + int64(number)
	github := boundPullCancelGitHub(t, remote, []rigGitHubPull{
		{number: r.number, branch: claim.IssueBranch(r.key), head: main, base: "main", openedAt: opened, updatedAt: opened, repository: liveRepo},
		{number: number, branch: claim.IssueBranch(key), head: work, base: "main", openedAt: opened, updatedAt: opened, repository: liveRepo},
	}, map[int]string{r.number: r.key + " " + r.title, number: key + " " + boundPullCancelTitle}, main)
	if !r.dispatch.stop() {
		t.Fatal("the earlier Dispatch writer did not stop before changing to the candidate binary")
	}
	cancelImportCoveredRelease(t, r.dispatch.scratchDispatch)
	r.dispatch.binary = os.Getenv("LEGION_E2E_TASK_UPGRADE_DISPATCH")
	r.dispatch.env = append(r.dispatch.env,
		"DISPATCH_GITHUB_API_BASE="+github,
		"DISPATCH_APP_CLIENT_ID=Iv1.scratch",
		"DISPATCH_APP_PEM_B64="+scratchAppKey(t),
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_CREATE_HELD_PLAN_FIELDS=on",
		"DISPATCH_TEST_RECONCILE_AT_START=1",
		"DISPATCH_TEST_CREATE_STAGED=1",
	)
	origin, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(httputil.NewSingleHostReverseProxy(origin))
	t.Cleanup(relay.Close)
	r.dispatch.acceptProofsAt(relay.URL)
	h.cfg.DispatchURL = relay.URL
	r.d = h.boot(input.Client, input.Client, nil)
	if !testwait.Holds(2*time.Minute, 100*time.Millisecond, func() bool {
		stage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), key)
		if err != nil {
			t.Fatal(err)
		}
		return stage.Imported
	}) {
		stage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), key)
		t.Fatalf("the candidate did not import the running plan of %s: %+v (%v)", key, stage, err)
	}
	read := func() (cancelImportView, cancelImportSlot, bool) {
		t.Helper()
		var view cancelImportView
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, http.StatusOK, &view)
		at := slices.IndexFunc(view.Tasks, func(slot cancelImportSlot) bool { return slot.ID == boundPullCancelTask })
		if view.Plan == nil || at < 0 {
			return view, cancelImportSlot{}, false
		}
		return view, view.Tasks[at], true
	}
	mustRead := func(label string) (cancelImportView, cancelImportSlot) {
		t.Helper()
		view, slot, found := read()
		if !found {
			t.Fatalf("%s: the workflow of %s holds no selected plan or no slot %s: plan %+v, slots %+v", label, key, boundPullCancelTask, view.Plan, view.Tasks)
		}
		return view, slot
	}
	unstarted := func(view cancelImportView, slot cancelImportSlot) bool {
		return slot.Attempt == "" && !slices.ContainsFunc(view.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
			return attempt.TaskKey == slot.Key || attempt.Task == boundPullCancelTask
		})
	}
	var imported cancelImportView
	var slot cancelImportSlot
	if !testwait.Holds(2*time.Minute, 250*time.Millisecond, func() bool {
		var found bool
		imported, slot, found = read()
		return found
	}) {
		t.Fatalf("Dispatch holds no imported plan of %s: plan %+v, slots %+v", key, imported.Plan, imported.Tasks)
	}
	importedSlots, _ := json.Marshal(cancelImportSlots(imported))
	r.note("the imported plan of %s: %+v, slots %s, attempts %+v", key, imported.Plan, importedSlots, imported.Attempts)
	if imported.Plan.Version == nil || *imported.Plan.Version != 1 || imported.Plan.ArtifactID == nil || *imported.Plan.ArtifactID != doc ||
		len(imported.Plan.Tasks) != 1 || imported.Plan.Tasks[0].ID != boundPullCancelTask || slot.Cancelled || !unstarted(imported, slot) {
		t.Fatalf("the import did not keep version 1 of %s selected with its one task and no attempt of it: plan %+v, slot %+v, attempts %+v",
			key, imported.Plan, slot, imported.Attempts)
	}

	r.note("%s", r.legionClaims("stop", "--claim", string(architect)))
	r.await("the released plan holder of "+key+" to retire", 2*time.Minute, func() bool {
		return claimHeldIn(r.claim(architect), supervise.StateQueued, nil)
	})
	r.note("%s", r.legionClaims("retry", "--claim", string(architect), "--fresh-session"))
	r.await("the candidate to relaunch the plan holder of "+key+" on its own plugin", paneReady, func() bool {
		current, _, found := r.listedClaim(architect)
		return found && current.Session != "" && current.PluginContract == input.Client.Contract && freeForAnOperatorTask(current)
	})
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "verification.md",
		"content": ":::check{#" + boundPullCancelCheck + " when=\"default_branch\"}\nThe retained head still passes on the default branch.\n:::\n"},
		http.StatusCreated, &verification)
	r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+verification.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	requireCheckOwed := func(label string) composedCloseState {
		t.Helper()
		var state composedCloseState
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+key+"/close", nil, http.StatusOK, &state)
		owed := slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Equal(blocker.Keys, []string{boundPullCancelCheck})
		})
		if state.State != "open" || state.Disposition != nil || !owed {
			t.Fatalf("%s: %s must stay open and owe the approved check %s: %+v", label, key, boundPullCancelCheck, state)
		}
		return state
	}
	r.note("the close state of %s before any write: %+v", key, requireCheckOwed("the approved check before any write"))
	before, _ := mustRead("the approved check before any write")
	starts := func() map[claim.Token]uint64 {
		launches := map[claim.Token]uint64{}
		for _, c := range r.d.claims() {
			if c.Issue == key && c.Session != "" {
				launches[c.Token] = c.Generation
			}
		}
		return launches
	}
	startsBefore := starts()
	if len(startsBefore) != 1 || startsBefore[architect] == 0 {
		t.Fatalf("before any write only the relaunched plan holder of %s may run: %v", key, startsBefore)
	}
	requireNoStart := func(label string) {
		t.Helper()
		if unwanted := testwait.Holds(2*time.Second, 25*time.Millisecond, func() bool {
			return !reflect.DeepEqual(starts(), startsBefore)
		}); unwanted {
			t.Fatalf("%s started work: %v, before %v", label, starts(), startsBefore)
		}
	}
	requireStartsAndChecks := func(label string, after cancelImportView) {
		t.Helper()
		if now := starts(); !reflect.DeepEqual(now, startsBefore) || !reflect.DeepEqual(cancelImportCheckResults(after), cancelImportCheckResults(before)) {
			t.Fatalf("%s changed the starts or the check sets: starts %v, then %v; checks %+v, then %+v",
				label, startsBefore, now, before.Checks, after.Checks)
		}
		requireCheckOwed(label)
	}
	requireUnchanged := func(label string, want cancelImportView) {
		t.Helper()
		after, _ := mustRead(label)
		for part, pair := range map[string][2]any{"selection": {want.Plan, after.Plan}, "slots": {cancelImportSlots(want), cancelImportSlots(after)},
			"attempts": {want.Attempts, after.Attempts}, "pulls": {want.PullRequests, after.PullRequests}} {
			if !reflect.DeepEqual(pair[0], pair[1]) {
				was, _ := json.Marshal(pair[0])
				now, _ := json.Marshal(pair[1])
				t.Fatalf("%s changed the %s: before %s\nafter %s", label, part, was, now)
			}
		}
		requireStartsAndChecks(label, after)
	}
	refused := func(result toolResult, status int, code, refusal string) bool {
		return result.isError && result.text == fmt.Sprintf("POST /legion/v1/plans/register failed with %d %s: Legion refused this plan and recorded nothing: %s", status, code, refusal)
	}
	pullOf := func(view cancelImportView) (dispatch.WorkflowPull, bool) {
		at := slices.IndexFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return strings.EqualFold(pull.Repository, liveRepo) && pull.Number == number
		})
		if at < 0 {
			return dispatch.WorkflowPull{}, false
		}
		return view.PullRequests[at], true
	}

	marked := edit("the task-form marking that binds the open pull", []map[string]string{{"op": "delete", "block": boundPullCancelTask}, {"op": "insert", "after": "end",
		"markdown": ":::plan_task{#" + boundPullCancelTask + " role=\"implementer\" pull_request=\"" + pullURL + "\"}\nImplement the change " + key + " asks for.\n:::\n"}})
	var taskForm api.PlanRegisterResponse
	if result := register(marked, nil, nil); result.isError || json.Unmarshal([]byte(result.text), &taskForm) != nil ||
		taskForm.Plan.Version != marked || taskForm.Plan.Added == nil || len(*taskForm.Plan.Added) != 0 ||
		len(taskForm.Plan.Tasks) != 1 || taskForm.Plan.Tasks[0].ID != boundPullCancelTask {
		t.Fatalf("the task-form marking that binds pull %s at version %d answered (error %t) %s, want the one authored task and none added", pullURL, marked, result.isError, result.text)
	}
	bound, boundSlot := mustRead("the binding of the open pull")
	boundSlots, _ := json.Marshal(cancelImportSlots(bound))
	r.note("the bound plan of %s: %+v, slots %s, attempts %+v, pulls %+v", key, bound.Plan, boundSlots, bound.Attempts, bound.PullRequests)
	pull, listed := pullOf(bound)
	if bound.Plan.Version == nil || *bound.Plan.Version != marked || len(bound.Plan.Tasks) != 1 || bound.Plan.Tasks[0].ID != boundPullCancelTask ||
		!strings.EqualFold(bound.Plan.Tasks[0].Repository, liveRepo) || bound.Plan.Tasks[0].PullRequest != number {
		t.Fatalf("the selected version %d does not bind task %s to pull %s: %+v", marked, boundPullCancelTask, pullURL, bound.Plan)
	}
	if boundSlot.Key != slot.Key || len(cancelImportSlots(bound)) != 1 || boundSlot.Cancelled || !unstarted(bound, boundSlot) {
		t.Fatalf("the binding did not keep the imported slot %s as the only one with no attempt: slots %s, attempts %+v", slot.Key, boundSlots, bound.Attempts)
	}
	if !listed || pull.RepositoryID != cancelImportRepositoryID || pull.PullID != pullID || pull.Head != work || pull.State != "open" {
		t.Fatalf("Dispatch does not show pull %s open at %s with repository %d and pull %d: %+v (listed %t)",
			pullURL, work, cancelImportRepositoryID, pullID, pull, listed)
	}
	var boundTask string
	var boundRepositoryID, boundPullID int64
	if err := provider.QueryRow(t.Context(), `select task_key, coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
		from workflow_task_pull_requests where issue_key = $1 and lower(repo) = lower($2) and number = $3`,
		key, liveRepo, number).Scan(&boundTask, &boundRepositoryID, &boundPullID); err != nil ||
		boundTask != boundSlot.Key || boundRepositoryID != cancelImportRepositoryID || boundPullID != pullID {
		t.Fatalf("Dispatch's binding of pull %s names task %q, repository %d and pull %d (%v), want %s, %d and %d",
			pullURL, boundTask, boundRepositoryID, boundPullID, err, boundSlot.Key, cancelImportRepositoryID, pullID)
	}
	var headSHA, headState, headIssue string
	var headRepositoryID, headPullID int64
	if err := provider.QueryRow(t.Context(), `select head_sha, state, coalesce(issue_key, ''), coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
		from pull_request_heads where lower(repo) = lower($1) and number = $2`, liveRepo, number).
		Scan(&headSHA, &headState, &headIssue, &headRepositoryID, &headPullID); err != nil ||
		headSHA != work || headState != "open" || headIssue != key || headRepositoryID != cancelImportRepositoryID || headPullID != pullID {
		t.Fatalf("Dispatch's head of pull %s is %s, %s, issue %q, repository %d, pull %d (%v), want %s, open, %s, %d and %d",
			pullURL, headSHA, headState, headIssue, headRepositoryID, headPullID, err, work, key, cancelImportRepositoryID, pullID)
	}
	requireNoStart("the binding of the open pull")
	requireStartsAndChecks("the binding of the open pull", bound)
	before = bound
	writeTaskImportEvidence(t, out, "task-import-bound-pull.json", map[string]any{
		"taskFormVersion": marked, "pull": pull, "binding": map[string]any{"task": boundTask, "repositoryID": boundRepositoryID, "pullID": boundPullID},
		"importedSlot": slot, "slot": boundSlot, "attempts": bound.Attempts, "starts": startsBefore,
	})

	version := edit("the removal of the bound task", []map[string]string{{"op": "delete", "block": boundPullCancelTask}})
	unarchived := register(version, cancellations, nil)
	if !refused(unarchived, http.StatusConflict, "PLAN_REFUSED", "task "+boundPullCancelTask+" still holds unmerged work at "+work+" and needs its verified remote archive") {
		t.Fatalf("the cancellation of the bound-pull task without an archive answered (error %t) %s", unarchived.isError, unarchived.text)
	}
	if reads := remote.tagReads.Load(); reads != 0 {
		t.Fatalf("the cancellation without an archive read the remote tags %d times, want none", reads)
	}
	requireUnchanged("the cancellation without an archive", bound)
	wrongTag := report.TaskArchive{Task: boundSlot.Key, Repository: liveRepo, Tag: boundPullCancelSiblingTag, Commit: work}
	readsBefore := remote.tagReads.Load()
	siblingTag := register(version, cancellations, []report.TaskArchive{wrongTag})
	if !refused(siblingTag, http.StatusConflict, "PLAN_REFUSED", "the remote tag "+boundPullCancelSiblingTag+" does not reach task "+boundSlot.Key+"'s retained revision "+work) ||
		remote.tagReads.Load() <= readsBefore {
		t.Fatalf("the sibling tag named for the pull head answered (error %t) %s (%d tag reads, %d before)", siblingTag.isError, siblingTag.text, remote.tagReads.Load(), readsBefore)
	}
	requireUnchanged("the cancellation with the sibling tag for the pull head", bound)
	siblingArchive := report.TaskArchive{Task: boundSlot.Key, Repository: liveRepo, Tag: boundPullCancelSiblingTag, Commit: sibling}
	readsBefore = remote.tagReads.Load()
	siblingRevision := register(version, cancellations, []report.TaskArchive{siblingArchive})
	if !refused(siblingRevision, http.StatusConflict, "PLAN_REFUSED", "task "+boundPullCancelTask+" still holds unmerged work at "+work+" and needs its verified remote archive") ||
		remote.tagReads.Load() <= readsBefore {
		t.Fatalf("the sibling tag of the sibling revision answered (error %t) %s (%d tag reads, %d before)", siblingRevision.isError, siblingRevision.text, remote.tagReads.Load(), readsBefore)
	}
	requireUnchanged("the cancellation with the sibling tag of its own revision", bound)

	archive := report.TaskArchive{Task: boundSlot.Key, Repository: liveRepo, Tag: boundPullCancelTag, Commit: work}
	readsBefore = remote.tagReads.Load()
	accepted := register(version, cancellations, []report.TaskArchive{archive})
	requireAccepted(accepted, version)
	if remote.tagReads.Load() <= readsBefore {
		t.Fatalf("the accepted cancellation did not read the remote tag %s (%d tag reads, %d before)", boundPullCancelTag, remote.tagReads.Load(), readsBefore)
	}
	requireCancelled := func(label string) (cancelImportView, cancelImportSlot) {
		t.Helper()
		cancelled, got := mustRead(label)
		if cancelled.Plan.ID != bound.Plan.ID || cancelled.Plan.Version == nil || *cancelled.Plan.Version != version ||
			cancelled.Plan.Tasks == nil || len(cancelled.Plan.Tasks) != 0 || got.Key != boundSlot.Key || !got.Cancelled ||
			got.CancelReason == nil || *got.CancelReason != boundPullCancelReason || got.Ready || got.LaunchReady ||
			got.Archive == nil || *got.Archive != archive || len(cancelImportSlots(cancelled)) != 1 {
			t.Fatalf("%s: the empty selection did not keep the cancelled slot with its reason and exact archive: %+v, plan %+v", label, got, cancelled.Plan)
		}
		if !unstarted(cancelled, got) || !reflect.DeepEqual(cancelled.Attempts, bound.Attempts) {
			t.Fatalf("%s: task %s has an attempt: slot %+v, attempts %+v, before %+v", label, boundPullCancelTask, got, cancelled.Attempts, bound.Attempts)
		}
		if after, still := pullOf(cancelled); !still || after.RepositoryID != cancelImportRepositoryID || after.PullID != pullID || after.Head != work || after.State != "open" ||
			!reflect.DeepEqual(cancelled.PullRequests, bound.PullRequests) {
			was, _ := json.Marshal(bound.PullRequests)
			now, _ := json.Marshal(cancelled.PullRequests)
			t.Fatalf("%s: the pulls of %s changed, want pull %s open at %s:\nbefore %s\nafter %s", label, key, pullURL, work, was, now)
		}
		ref := "refs/tags/" + boundPullCancelTag
		tip, named, ok := strings.Cut(r.run.Run(remote.git, "git", "ls-remote", "--exit-code", remote.git, ref), "\t")
		if !ok || named != ref || tip != retained {
			t.Fatalf("%s: the remote tag %s holds %q, want the archived revision %s", label, ref, tip, retained)
		}
		if _, err := r.run.Try(remote.git, "git", "merge-base", "--is-ancestor", work, tip); err != nil {
			t.Fatalf("%s: the remote tag %s at %s does not reach the pull head %s: %v", label, ref, tip, work, err)
		}
		if head := r.run.Run(remote.git, "git", "rev-parse", "refs/heads/main"); head != main {
			t.Fatalf("%s: main moved to %s, want %s", label, head, main)
		}
		requireNoStart(label)
		requireStartsAndChecks(label, cancelled)
		return cancelled, got
	}
	cancelled, got := requireCancelled("the cancellation")
	reads := remote.tagReads.Load()
	replay := register(version, cancellations, []report.TaskArchive{archive})
	if replay.isError || replay.text != accepted.text || remote.tagReads.Load() != reads {
		t.Fatalf("the exact replay answered (error %t) %s, want %s without another tag read (%d, then %d)",
			replay.isError, replay.text, accepted.text, reads, remote.tagReads.Load())
	}
	requireUnchanged("the exact replay", cancelled)
	requireCancelled("the exact replay")
	evidence := map[string]any{"writer": input.Server.Commit, "candidate": input.Client.Commit, "issue": key, "artifact": doc,
		"taskFormVersion": marked, "cancelledVersion": version, "main": main, "head": work, "sibling": sibling, "archived": retained,
		"tag": boundPullCancelTag, "pull": pull, "withoutArchive": unarchived.text, "siblingTag": siblingTag.text,
		"siblingRevision": siblingRevision.text, "answer": json.RawMessage(accepted.text), "replay": json.RawMessage(replay.text),
		"plan": cancelled.Plan, "slot": got, "checks": cancelled.Checks, "pulls": cancelled.PullRequests,
		"tagReads": remote.tagReads.Load(), "comparisons": remote.comparisons.Load(), "starts": startsBefore}
	writeTaskImportEvidence(t, out, "task-import-cancelled.json", evidence)
	evidence["complete"] = true
	writeTaskImportEvidence(t, out, "task-import-complete.json", evidence)
}

func boundPullCancelRevisions(t *testing.T, r *lateCompletionLive, key, main string) (string, string) {
	t.Helper()
	origin := filepath.Join(filepath.Dir(r.home), "origin.git")
	scratch := t.TempDir()
	r.run.Run(scratch, "git", "clone", "--quiet", "--no-hardlinks", origin, "revisions")
	checkout := filepath.Join(scratch, "revisions")
	commit := func(file, text, message string) string {
		t.Helper()
		r.run.Run(checkout, "git", "checkout", "--quiet", "--detach", main)
		writeProofFile(t, filepath.Join(checkout, file), text)
		r.run.Run(checkout, "git", "add", file)
		r.run.Run(checkout, "git", "-c", "user.name=Bound", "-c", "user.email=bound@example.invalid", "commit", "--quiet", "-m", message)
		return r.run.Run(checkout, "git", "rev-parse", "HEAD")
	}
	work := commit("bound.txt", "The unmerged head of the open pull of "+key+".\n", "open the pull of "+key)
	r.run.Run(checkout, "git", "push", "--quiet", "origin", work+":refs/heads/"+claim.IssueBranch(key))
	sibling := commit("sibling.txt", "Work from a separate branch.\n", "add unrelated work")
	r.run.Run(checkout, "git", "push", "--quiet", "origin", sibling+":refs/heads/sibling")
	if pushed := r.run.Run(origin, "git", "rev-parse", "refs/heads/"+claim.IssueBranch(key)); pushed != work {
		t.Fatalf("the origin branch %s is at %s, want the pull head %s", claim.IssueBranch(key), pushed, work)
	}
	if work == main || sibling == main || sibling == work {
		t.Fatalf("the pull head %s and the sibling %s must be distinct revisions above main %s", work, sibling, main)
	}
	r.note("the open pull of %s holds %s above main %s; sibling %s shares only main", key, work, main, sibling)
	return work, sibling
}

func boundPullCancelGitHub(t *testing.T, remote *cancelImportRemote, pulls []rigGitHubPull, titles map[int]string, main string) string {
	t.Helper()
	repoPath := "/repos/" + liveRepo
	routes := http.NewServeMux()
	github := newRigGitHubCore(t, pulls[len(pulls)-1].head)
	github.registerRoutes(routes, repoPath)
	repository := map[string]any{"id": cancelImportRepositoryID, "full_name": liveRepo, "default_branch": "main"}
	routes.HandleFunc("GET "+repoPath, func(w http.ResponseWriter, _ *http.Request) {
		github.write(w, http.StatusOK, repository)
	})
	for _, pull := range pulls {
		pullPath := fmt.Sprintf("%s/pulls/%d", repoPath, pull.number)
		id := boundPullCancelPullBase + int64(pull.number)
		routes.HandleFunc("GET "+pullPath, func(w http.ResponseWriter, _ *http.Request) {
			answer := pull.answer(titles[pull.number], nil)
			answer["id"] = id
			answer["base"] = map[string]any{"ref": "main", "sha": main, "repo": repository}
			answer["head"] = map[string]any{"ref": pull.branch, "sha": pull.head, "repo": repository}
			github.write(w, http.StatusOK, answer)
		})
		routes.HandleFunc("GET "+pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) {
			github.write(w, http.StatusOK, []any{})
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !remote.serve(w, req, repoPath) {
			routes.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}
