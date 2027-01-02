//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestTaskWorkflowImportCancelsTheLastTaskLive cancels the only authored task of a running plan that
// the legion-v35.2.2 writer selected before the upgrade, after that task reported unmerged work.
// The released writer selects only step-form documents, and the candidate cancels only a task-form
// one, so the holder marks the task in task form (version 3) before it removes it (version 4).
func TestTaskWorkflowImportCancelsTheLastTaskLive(t *testing.T) {
	runTaskImportCancelLastTask(t, taskWorkflowImportInput(t, "legion-v35.2.2"))
}

const (
	cancelImportTask         = "default"
	cancelImportTag          = "legion-cancelled/default"
	cancelImportSiblingTag   = "legion-cancelled/sibling"
	cancelImportCheck        = "still-required"
	cancelImportReason       = "Retire the imported implementation and keep its unmerged revision."
	cancelImportArchiveToken = "task-import-archive-token"
	cancelImportRepositoryID = int64(81)
	cancelImportEarlierEnv   = "LEGION_E2E_CANCEL_LAST_TASK_EARLIER"
	cancelImportReportEnv    = "LEGION_E2E_CANCEL_LAST_TASK_REPORT_BEFORE_UPGRADE"
	cancelImportSwapEnv      = "LEGION_E2E_CANCEL_LAST_TASK_SWAPPED"
)

type cancelImportRemote struct {
	git         string
	tagReads    atomic.Int32
	comparisons atomic.Int32
}

type cancelImportSlot struct {
	dispatch.WorkflowTaskSlot
	Archive *report.TaskArchive `json:"archive"`
}

type cancelImportView struct {
	dispatch.WorkflowSnapshot
	Tasks []cancelImportSlot `json:"tasks"`
}

func runTaskImportCancelLastTask(t *testing.T, input *twoTreeInputs) {
	t.Helper()
	earlier := os.Getenv(cancelImportEarlierEnv) == "1"
	swapped := os.Getenv(cancelImportSwapEnv)
	if swapped != "" && swapped != "session" && swapped != "claim" {
		t.Fatalf("%s=%q names no field of the retained run; want session or claim", cancelImportSwapEnv, swapped)
	}
	reportedBefore := earlier || swapped != "" || os.Getenv(cancelImportReportEnv) == "1"
	writerInput := *input
	writerInput.Old = &writerInput.Server
	t.Setenv(lateCompletionDispatchBinary, testbuild.EnvoyBinary(t, "./cmd/dispatch"))
	r := newLateCompletionLive(t, runtime.BackendOmp, &writerInput, "cancel-last-task", "")
	readRateLaneLive(t, r.js)
	out := filepath.Join(filepath.Dir(os.Getenv("LEGION_E2E_TWO_TREE_INPUT")), "cancel_last_task")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	architect, implementer := r.token(claim.RoleArchitect), r.token(claim.RoleImplementer)
	r.heldTurn(claim.RoleImplementer, phase.Implementing, r.implementerCall)
	first := r.twoTree.pane(implementer)
	main := r.head
	work, sibling := cancelImportRevisions(t, r)
	if work == main || sibling == work {
		t.Fatalf("the reported work %s must be a distinct revision beside main %s and the sibling %s", work, main, sibling)
	}
	asked := 0
	act := func(inputs ...map[string]any) []toolResult {
		t.Helper()
		asked++
		marker := fmt.Sprintf("CANCEL-LAST-TASK-%d", asked)
		r.await("the architect to stand between turns", paneReady, func() bool {
			current, _, found := r.listedClaim(architect)
			return found && current.Session != "" && freeForAnOperatorTask(current)
		})
		calls := []*paneCall{r.panes[architect].arm(marker, inputs[0], false)}
		for _, next := range inputs[1:] {
			calls = append(calls, calls[len(calls)-1].then(next, false))
		}
		r.legionClaims("deliver", "--claim", string(architect), "--task", marker+": act on "+r.key+" with the legion tool.")
		results := make([]toolResult, len(calls))
		for i, call := range calls {
			results[i] = call.awaitResult(t, 2*time.Minute)
			r.note("architect legion %v answered (error %t): %s", call.input["op"], results[i].isError, results[i].text)
		}
		return results
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", map[string]any{"name": "plan.md",
		"content": ":::plan_task{#" + cancelImportTask + " steps=\"implementer\"}\nImplement the change " + r.key + " asks for.\n:::\n"},
		http.StatusCreated, &uploaded)
	doc := uploaded.Artifact.ID
	if stopped := act(map[string]any{"op": "stop_task", "issue": r.key, "task": cancelImportTask}); stopped[0].isError {
		t.Fatalf("the released architect could not stop task %s: %s", cancelImportTask, stopped[0].text)
	}
	r.implementerCall.input = map[string]any{"op": "look"}
	r.implementerCall.release()
	ended := r.implementerCall.awaitResult(t, 2*time.Minute)
	r.note("the stopped implementer ended its held turn (error %t): %s", ended.isError, ended.text)
	restarted := r.panes[implementer].arm("Phase: implementing.", r.implementation(), true)
	registered := act(map[string]any{"op": "register_plan", "issue": r.key, "artifactId": doc, "version": 1})[0]
	var selected api.PlanRegisterResponse
	if registered.isError || json.Unmarshal([]byte(registered.text), &selected) != nil || selected.Plan.Version != 1 ||
		len(selected.Plan.Tasks) != 1 || selected.Plan.Tasks[0].ID != cancelImportTask ||
		!slices.Equal(selected.Plan.Tasks[0].Steps, []string{string(claim.RoleImplementer)}) {
		t.Fatalf("the released writer did not select version 1 with the one authored task: %s", registered.text)
	}
	restarted.awaitReached(t, paneReady)
	original := r.twoTree.pane(implementer)
	if original.Session == first.Session || original.Claim.PluginContract != input.Server.Contract {
		t.Fatalf("the released writer did not restart task %s on its own plugin: first %s, now %+v", cancelImportTask, first.Session, original.Claim)
	}
	writeTaskImportEvidence(t, out, "task-import-released-plan.json", map[string]any{
		"issue": r.key, "writer": input.Server.Commit, "artifact": doc, "registered": json.RawMessage(registered.text),
		"session": original.Session, "launch": original.Claim.Generation, "main": main, "work": work, "sibling": sibling,
	})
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
	cancellations := []report.PlanTaskCancellation{{Task: cancelImportTask, Reason: cancelImportReason}}
	register := func(version int, cancellations []report.PlanTaskCancellation, archives []report.TaskArchive) toolResult {
		t.Helper()
		call := map[string]any{"op": "register_plan", "issue": r.key, "artifactId": doc, "version": version}
		if cancellations != nil {
			call["cancellations"] = cancellations
		}
		if archives != nil {
			call["archives"] = archives
		}
		return act(call)[0]
	}
	requireAccepted := func(result toolResult, version int) api.PlanRegisterResponse {
		t.Helper()
		var answer api.PlanRegisterResponse
		if result.isError || json.Unmarshal([]byte(result.text), &answer) != nil || answer.Plan.Version != version ||
			answer.Plan.Tasks == nil || len(answer.Plan.Tasks) != 0 {
			t.Fatalf("the holder's cancellation of the last task at version %d answered (error %t) %s, want version %d with no tasks",
				version, result.isError, result.text, version)
		}
		return answer
	}
	var answered loggedRecord
	if reportedBefore {
		mark := time.Now()
		restarted.release()
		if result := restarted.awaitResult(t, 2*time.Minute); result.isError {
			t.Fatalf("the restarted implementer could not report its work to the released daemon: %s", result.text)
		}
		var answers []loggedRecord
		r.await("the released daemon's answer to the implementer's completion", 30*time.Second, func() bool {
			answers = r.answersSince(mark, implementer)
			return len(answers) > 0
		})
		handoff, _ := answers[0].Attrs["handoffId"].(string)
		if len(answers) != 1 || handoff == "" || answers[0].Attrs["status"] != float64(http.StatusOK) {
			t.Fatalf("the released daemon answered the implementer's completion %d times, want once with 200 and the handoff record it wrote: %v",
				len(answers), recordAttrs(answers))
		}
		answered = answers[0]
	}
	if earlier {
		version := edit("the removal of the last authored task", []map[string]string{{"op": "delete", "block": cancelImportTask}})
		requireAccepted(register(version, cancellations, []report.TaskArchive{{Task: cancelImportTask, Repository: liveRepo,
			Tag: cancelImportTag, Commit: work}}), version)
		return
	}

	remote := &cancelImportRemote{git: filepath.Join(t.TempDir(), "archive.git")}
	r.run.Run(filepath.Dir(remote.git), "git", "clone", "--bare", "--no-hardlinks", "--quiet", filepath.Join(filepath.Dir(r.home), "origin.git"), remote.git)
	r.run.Run(remote.git, "git", "update-ref", "refs/heads/main", main)
	r.run.Run(remote.git, "git", "update-ref", "refs/tags/"+cancelImportTag, work)
	r.run.Run(remote.git, "git", "update-ref", "refs/tags/"+cancelImportSiblingTag, sibling)
	if base := r.run.Run(remote.git, "git", "merge-base", work, sibling); base != main {
		t.Fatalf("the sibling %s must share only main %s with the reported work %s, not %s", sibling, main, work, base)
	}
	h := r.twoTree
	t.Cleanup(h.stop)
	h.stop()
	boundary := cancelImportV35Boundary(t, r, implementer, reportedBefore)
	if swapped != "" {
		boundary.swap(t, r, swapped, first.Session, architect)
	}
	pull := &cancelImportPull{number: r.number, issue: r.key, title: r.title, id: int64(810000 + r.number), main: main, work: work,
		opened: time.Now().UTC().Truncate(time.Second).Add(-time.Minute)}
	github := cancelImportGitHub(t, r, remote, pull)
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
	)
	origin, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(httputil.NewSingleHostReverseProxy(origin))
	t.Cleanup(relay.Close)
	listener := cancelImportListener(t, r, out)
	r.dispatch.acceptProofsAt(relay.URL)
	pull.post(listener, "opened")
	pull.awaitBound(t, r)
	h.cfg.DispatchURL = relay.URL
	r.d = h.boot(input.Client, input.Client, nil)
	refusedInput := false
	r.await("the candidate to import the running plan", 2*time.Minute, func() bool {
		stage, err := store.ReadTaskWorkflowImport(t.Context(), r.st.Pool(), r.key)
		if err != nil {
			t.Fatal(err)
		}
		if swapped != "" && !stage.Imported {
			refusedInput = slices.ContainsFunc(loggedLines(t, h.logs.String(), "could not reconcile a task issue"), func(line map[string]any) bool {
				text, _ := line["error"].(string)
				return line["issue"] == r.key && strings.Contains(text, store.ErrRetainedTaskInput.Error())
			})
		}
		return stage.Imported || refusedInput
	})
	read := func() (cancelImportView, cancelImportSlot) {
		t.Helper()
		var view cancelImportView
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/workflow", nil, http.StatusOK, &view)
		at := slices.IndexFunc(view.Tasks, func(slot cancelImportSlot) bool { return slot.ID == cancelImportTask })
		if view.Plan == nil || at < 0 {
			t.Fatalf("the workflow of %s holds no selected plan or no slot %s: plan %+v, slots %+v", r.key, cancelImportTask, view.Plan, view.Tasks)
		}
		return view, view.Tasks[at]
	}
	if swapped != "" {
		substitute := first.Session
		if swapped == "claim" {
			substitute = string(architect)
		}
		verdict := "refused the substituted input"
		if !refusedInput {
			var shown []byte
			if testwait.Holds(10*time.Second, 250*time.Millisecond, func() bool {
				view, _ := read()
				held, found := taskAttemptOf(view.WorkflowSnapshot, boundary.id)
				shown, _ = json.Marshal(map[string]any{"found": found, "attempt": held})
				return !found || held.Report != nil && held.Report.Session != original.Session ||
					slices.ContainsFunc(held.Launches, func(launch dispatch.WorkflowLaunch) bool {
						return launch.Session == substitute || launch.Agent == substitute
					})
			}) {
				t.Fatalf("the import kept a report or a launch for the retained run %s with the value the fixture put in place of its %s %s, "+
					"or a report under a session other than the reporting session %s, or lost the run: %s",
					boundary.id, swapped, substitute, original.Session, shown)
			}
			verdict = "kept the retained attempt with no report or launch that names the substituted value"
		}
		r.note("the swapped %s arm: the candidate %s", swapped, verdict)
		writeTaskImportEvidence(t, out, "task-import-swapped.json", map[string]any{"writer": input.Server.Commit,
			"candidate": input.Client.Commit, "field": swapped, "attempt": boundary.id, "verdict": verdict, "complete": true})
		return
	}

	r.note("%s", r.legionClaims("stop", "--claim", string(architect)))
	r.await("the released plan holder to retire", 2*time.Minute, func() bool {
		return claimHeldIn(r.claim(architect), supervise.StateQueued, nil)
	})
	r.note("%s", r.legionClaims("retry", "--claim", string(architect), "--fresh-session"))
	r.await("the candidate to relaunch the plan holder on its own plugin", paneReady, func() bool {
		current, _, found := r.listedClaim(architect)
		return found && current.Session != "" && current.PluginContract == input.Client.Contract && freeForAnOperatorTask(current)
	})
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", map[string]any{"name": "verification.md",
		"content": ":::check{#" + cancelImportCheck + " when=\"default_branch\"}\nThe retained change still passes on the default branch.\n:::\n"},
		http.StatusCreated, &verification)
	r.dispatch.user(http.MethodPost, "/api/v1/artifacts/"+verification.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	readClose := func() composedCloseState {
		t.Helper()
		var state composedCloseState
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+r.key+"/close", nil, http.StatusOK, &state)
		return state
	}
	requireCheckOwed := func(label string) composedCloseState {
		t.Helper()
		state := readClose()
		owed := slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Equal(blocker.Keys, []string{cancelImportCheck})
		})
		if state.State != "open" || state.Disposition != nil || !owed {
			t.Fatalf("%s: the issue must stay open and owe the agreed check %s: %+v", label, cancelImportCheck, state)
		}
		return state
	}
	if !reportedBefore {
		restarted.release()
		if result := restarted.awaitResult(t, 2*time.Minute); result.isError {
			t.Fatalf("the restarted implementer could not report its work: %s", result.text)
		}
	}
	var before cancelImportView
	var slot cancelImportSlot
	if !testwait.Holds(2*time.Minute, 250*time.Millisecond, func() bool {
		before, slot = read()
		attempt, found := taskAttemptOf(before.WorkflowSnapshot, slot.Attempt)
		return found && attempt.Report != nil
	}) {
		shown, _ := json.Marshal(map[string]any{"slot": slot, "attempts": before.Attempts, "pulls": before.PullRequests})
		if reportedBefore {
			t.Fatalf("the upgrade did not keep the launch and report that the released daemon recorded for the imported attempt "+
				"(packages/daemon/internal/daemon/task_workflow_import.go:748 launches and :1016 legacyResult keep a launch and "+
				"a report only for a run whose result is passed or failed): %s", shown)
		}
		t.Fatalf("Dispatch did not keep the report of the imported attempt within 2m: %s", shown)
	}
	reported, _ := taskAttemptOf(before.WorkflowSnapshot, slot.Attempt)
	if before.Plan.Version == nil || *before.Plan.Version != 1 || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != doc {
		t.Fatalf("the import did not keep version 1 of plan %s selected: %+v", doc, before.Plan)
	}
	number := "not compared, because legion-v35.2.2 kept no given launch binding for the run"
	if boundary.given != nil {
		number = fmt.Sprintf("compared with the given binding's launch %d", *boundary.given)
	}
	handoff := "not compared, because the implementer reported after the upgrade"
	if reportedBefore {
		handoff = fmt.Sprintf("v35 answered handoff %v version %v", answered.Attrs["handoffId"], answered.Attrs["handoffVersion"])
	}
	if receipt := reported.Report; len(reported.Launches) != 1 || reported.ID != boundary.id || receipt.Run != reported.ID ||
		receipt.Launch != reported.Launches[0].Number || receipt.Session != original.Session ||
		reported.Launches[0].Session != original.Session || reported.Launches[0].Agent != string(implementer) ||
		receipt.Commit != work || reported.Delivered || boundary.given != nil && reported.Launches[0].Number != *boundary.given ||
		reportedBefore && (receipt.HandoffID != answered.Attrs["handoffId"] || float64(receipt.HandoffVersion) != answered.Attrs["handoffVersion"]) {
		t.Fatalf("the import did not link the unmerged report to legion-v35.2.2's attempt %s and its one launch of the implementer's "+
			"claim and session at commit %s (the receipt must name that attempt and that launch; handoff %s; launch number %s): attempt %+v, report %+v",
			boundary.id, work, handoff, number, reported, reported.Report)
	}
	converted := map[string]bool{}
	requireQueued := func(label string, view cancelImportView, retired bool) {
		t.Helper()
		shown, _ := json.Marshal(map[string]any{"plan": view.Plan, "slots": view.Tasks, "attempts": view.Attempts})
		for _, queued := range boundary.queued {
			held, found := taskAttemptOf(view.WorkflowSnapshot, queued.id)
			at := slices.IndexFunc(view.Tasks, func(s cancelImportSlot) bool { return found && s.ID == held.Task })
			if !found || held.Task == cancelImportTask || held.Definition.Role != queued.role || len(held.Launches) != 0 ||
				held.Delivered || held.PassStands || held.Decision == "pass" || at >= 0 && view.Tasks[at].CompletedWithoutCommit {
				t.Fatalf("%s: the %s run %s that legion-v35.2.2 queued is not kept as a converted %s task with its own ID and no launch, pass or delivery: %s",
					label, queued.kind, queued.id, queued.role, shown)
			}
			selected := false
			for _, task := range view.Plan.Tasks {
				selected = selected || task.ID == held.Task
			}
			if !retired && (!selected || at < 0 || view.Tasks[at].Cancelled) {
				t.Fatalf("%s: the converted %s task %s of run %s is not pending in the selection: %s", label, queued.role, held.Task, queued.id, shown)
			}
			if retired && (selected || at >= 0 && (view.Tasks[at].Ready || view.Tasks[at].LaunchReady ||
				!view.Tasks[at].Cancelled && view.Tasks[at].ClosedAt == nil)) {
				t.Fatalf("%s: cancelling the last authored task did not retire the converted %s task %s of run %s: %s",
					label, queued.role, held.Task, queued.id, shown)
			}
			converted[held.Task] = true
		}
		authored := 0
		for _, task := range view.Plan.Tasks {
			if task.ID == cancelImportTask {
				authored++
			} else if !converted[task.ID] {
				authored += 2
			}
		}
		if !retired && authored != 1 {
			t.Fatalf("%s: the selection must hold exactly one authored task, %s, beside the tasks converted from the work legion-v35.2.2 queued: %s",
				label, cancelImportTask, shown)
		}
	}
	requireQueued("the import", before, false)
	requireCheckOwed("the approved check before any write")
	before, slot = read()
	starts := func() map[claim.Token]uint64 {
		launched := map[claim.Token]uint64{}
		for _, c := range r.d.claims() {
			if c.Issue == r.key && (c.Session != "" || c.Generation > 0) {
				launched[c.Token] = c.Generation
			}
		}
		return launched
	}
	others := func(launched map[claim.Token]uint64) map[claim.Token]uint64 {
		found := map[claim.Token]uint64{}
		for token, generation := range launched {
			if token != architect && token != implementer {
				found[token] = generation
			}
		}
		return found
	}
	startsBefore := starts()
	approvedCheck := func() json.RawMessage {
		t.Helper()
		var results struct {
			Checks []json.RawMessage `json:"checks"`
		}
		r.dispatch.user(http.MethodGet, "/api/v1/issues/"+r.key+"/results", nil, http.StatusOK, &results)
		for _, check := range results.Checks {
			var named struct {
				BlockID string `json:"block_id"`
			}
			if json.Unmarshal(check, &named) == nil && named.BlockID == cancelImportCheck {
				return check
			}
		}
		t.Fatalf("the results of %s hold no approved check %s: %s", r.key, cancelImportCheck, results.Checks)
		return nil
	}
	checkBefore := approvedCheck()
	if startsBefore[implementer] != original.Claim.Generation || len(others(startsBefore)) != 0 ||
		testwait.Holds(15*time.Second, 250*time.Millisecond, func() bool { return len(others(starts())) != 0 }) {
		t.Fatalf("after the upgrade and before any write only the plan holder and the implementer's imported launch %d may have "+
			"started; a converted merger or retro task, or another task, started: %v, then %v", original.Claim.Generation, startsBefore, starts())
	}
	requireStartsAndChecks := func(label string, after cancelImportView) {
		t.Helper()
		if now := starts(); !reflect.DeepEqual(now, startsBefore) || !reflect.DeepEqual(cancelImportCheckResults(after), cancelImportCheckResults(before)) {
			t.Fatalf("%s changed the started tasks (no converted merger or retro task, and no other task, may start) or the check results: "+
				"starts %v, then %v; checks %+v, then %+v", label, startsBefore, now, before.Checks, after.Checks)
		}
		if check := approvedCheck(); !bytes.Equal(check, checkBefore) {
			t.Fatalf("%s changed the approved check %s: before %s, after %s", label, cancelImportCheck, checkBefore, check)
		}
		requireCheckOwed(label)
	}
	requireUnchanged := func(label string, want cancelImportView) {
		t.Helper()
		after, _ := read()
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
	refused := func(result toolResult, status int, code string) bool {
		return result.isError && strings.Contains(result.text, fmt.Sprintf("failed with %d %s", status, code))
	}
	archives := []report.TaskArchive{{Task: slot.Key, Repository: liveRepo, Tag: cancelImportTag, Commit: work}}

	direct := edit("the removal of the imported task", []map[string]string{{"op": "delete", "block": cancelImportTask}})
	if direct != 2 {
		t.Fatalf("the removal of the imported task saved plan version %d, want version 2", direct)
	}
	nonholder, body := cancelImportSessionPut(t, r, "/api/v2/issues/"+r.key+"/plans/"+before.Plan.ID, original.Session, map[string]any{
		"source": "owner", "generation": before.Plan.Generation, "artifact_id": doc, "version": direct,
		"tasks": []any{}, "cancellations": cancellations, "archives": archives,
		"plan_attempt": reported.ID, "architect_session": original.Session,
	})
	if nonholder != http.StatusForbidden || remote.tagReads.Load() != 0 {
		t.Fatalf("Dispatch took the cancellation from the implementer's own session %s, which does not hold the plan: HTTP %d %s (%d tag reads)",
			original.Session, nonholder, body, remote.tagReads.Load())
	}
	requireUnchanged("the nonholder's cancellation", before)
	if result := register(direct, nil, nil); !refused(result, http.StatusConflict, "PLAN_REFUSED") ||
		!strings.Contains(result.text, "This version removes the task. Give its ID and reason in cancellations.") {
		t.Fatalf("the removal without a disposition answered (error %t) %s", result.isError, result.text)
	}
	requireUnchanged("the removal without a disposition", before)
	if result := register(direct, cancellations, archives); !refused(result, http.StatusConflict, "PLAN_REFUSED") ||
		!strings.Contains(result.text, "task "+cancelImportTask+" in the selected plan document must use task-form before cancellation") {
		t.Fatalf("the cancellation of the imported step-form plan at version %d answered (error %t) %s",
			direct, result.isError, result.text)
	}
	requireUnchanged("the cancellation of the imported step-form plan", before)
	marked := edit("the task-form marking", []map[string]string{{"op": "insert", "after": "end",
		"markdown": ":::plan_task{#" + cancelImportTask + " role=\"implementer\" merges=\"true\"}\nImplement the change " + r.key + " asks for.\n:::\n"}})
	var markedAnswer api.PlanRegisterResponse
	markedResult := register(marked, nil, nil)
	markedTasks := 0
	if json.Unmarshal([]byte(markedResult.text), &markedAnswer) == nil {
		for _, task := range markedAnswer.Plan.Tasks {
			if task.ID == cancelImportTask {
				markedTasks++
			} else if !converted[task.ID] {
				markedTasks += 2
			}
		}
	}
	if markedResult.isError || markedAnswer.Plan.Version != marked || markedTasks != 1 {
		t.Fatalf("the task-form marking at version %d answered (error %t) %s", marked, markedResult.isError, markedResult.text)
	}
	markedView, markedSlot := read()
	markedAttempt, found := taskAttemptOf(markedView.WorkflowSnapshot, markedSlot.Attempt)
	if marked != 3 || markedView.Plan.Version == nil || *markedView.Plan.Version != marked || markedSlot.Key != slot.Key ||
		markedSlot.Attempt != slot.Attempt || markedSlot.Cancelled || !found || markedAttempt.Delivered ||
		!reflect.DeepEqual(markedAttempt.Report, reported.Report) || !reflect.DeepEqual(markedAttempt.Launches, reported.Launches) {
		t.Fatalf("the task-form marking at version %d did not keep slot %s with its original attempt %s, launch and report: plan %+v, slot %+v, attempt %+v",
			marked, slot.Key, slot.Attempt, markedView.Plan, markedSlot, markedAttempt)
	}
	requireQueued("the task-form marking", markedView, false)
	requireStartsAndChecks("the task-form marking", markedView)
	before = markedView
	version := edit("the removal of the last authored task", []map[string]string{{"op": "delete", "block": cancelImportTask}})
	if version != 4 {
		t.Fatalf("the removal of the last authored task saved plan version %d, want version 4", version)
	}
	if result := register(version, cancellations, nil); !refused(result, http.StatusConflict, "PLAN_REFUSED") ||
		!strings.Contains(result.text, "needs its verified remote archive") {
		t.Fatalf("the cancellation without an archive answered (error %t) %s", result.isError, result.text)
	}
	requireUnchanged("the cancellation without an archive", before)
	wrong := archives[0]
	wrong.Tag = cancelImportSiblingTag
	readsBefore := remote.tagReads.Load()
	if result := register(version, cancellations, []report.TaskArchive{wrong}); !refused(result, http.StatusConflict, "PLAN_REFUSED") ||
		!strings.Contains(result.text, "does not reach task") || remote.tagReads.Load() <= readsBefore {
		t.Fatalf("the sibling tag answered (error %t) %s (%d tag reads, %d before)", result.isError, result.text, remote.tagReads.Load(), readsBefore)
	}
	requireUnchanged("the cancellation with the sibling tag", before)

	accepted := register(version, cancellations, archives)
	answer := requireAccepted(accepted, version)
	requireRemoteTag := func(stage string) {
		t.Helper()
		ref := "refs/tags/" + cancelImportTag
		tip, named, ok := strings.Cut(r.run.Run(remote.git, "git", "ls-remote", "--exit-code", remote.git, ref), "\t")
		if !ok || named != ref || tip != work {
			t.Fatalf("%s: the remote tag %s holds %q, want the reported revision %s", stage, ref, tip, work)
		}
		if _, err := r.run.Try(remote.git, "git", "merge-base", "--is-ancestor", work, tip); err != nil {
			t.Fatalf("%s: the remote tag %s does not reach the reported revision %s: %v", stage, tip, work, err)
		}
		if head := r.run.Run(remote.git, "git", "rev-parse", "refs/heads/main"); head != main {
			t.Fatalf("%s: main moved to %s, want %s", stage, head, main)
		}
	}
	retainedLaunches := reported.Launches
	readCancelled := func(label string) cancelImportView {
		t.Helper()
		cancelled, got := read()
		historical, found := taskAttemptOf(cancelled.WorkflowSnapshot, reported.ID)
		if got.Key != slot.Key || got.Attempt != slot.Attempt {
			t.Fatalf("%s: the cancelled slot %s holds attempt %q, want its original attempt %s from before the upgrade", label, got.Key, got.Attempt, slot.Attempt)
		}
		if cancelled.Plan.ID != before.Plan.ID || cancelled.Plan.Version == nil || *cancelled.Plan.Version != version ||
			cancelled.Plan.Tasks == nil || len(cancelled.Plan.Tasks) != 0 ||
			!got.Cancelled || got.CancelReason == nil || *got.CancelReason != cancelImportReason || got.Ready || got.LaunchReady ||
			got.Archive == nil || *got.Archive != archives[0] {
			t.Fatalf("%s: the empty selection did not keep the cancelled slot with its reason and exact tag: %+v, plan %+v", label, got, cancelled.Plan)
		}
		if !found || historical.Delivered || historical.PassStands && !markedAttempt.PassStands || len(cancelled.Attempts) != len(before.Attempts) ||
			!reflect.DeepEqual(historical.Report, reported.Report) || !reflect.DeepEqual(historical.Launches, retainedLaunches) {
			was, _ := json.Marshal(markedAttempt)
			now, _ := json.Marshal(historical)
			t.Fatalf("%s: the cancelled task lost the launch or report from before the upgrade (found %t, %d attempts, %d before):\nbefore %s\nafter %s",
				label, found, len(cancelled.Attempts), len(before.Attempts), was, now)
		}
		requireQueued(label, cancelled, true)
		requireStartsAndChecks(label, cancelled)
		requireRemoteTag(label)
		return cancelled
	}
	cancelled := readCancelled("the cancellation")
	reads := remote.tagReads.Load()
	if replay := register(version, cancellations, archives); replay.isError || replay.text != accepted.text || remote.tagReads.Load() != reads {
		t.Fatalf("the exact replay answered (error %t) %s, want %s without another tag read (%d, then %d)",
			replay.isError, replay.text, accepted.text, reads, remote.tagReads.Load())
	}
	requireUnchanged("the exact replay", cancelled)
	readCancelled("the exact replay")
	changed := []report.PlanTaskCancellation{{Task: cancelImportTask, Reason: "Replace the recorded reason."}}
	for _, retry := range []struct {
		label         string
		cancellations []report.PlanTaskCancellation
		archives      []report.TaskArchive
	}{{"the replay with a changed reason", changed, archives}, {"the replay without its archive", cancellations, nil}} {
		if result := register(version, retry.cancellations, retry.archives); !refused(result, http.StatusConflict, "PLAN_REFUSED") ||
			!strings.Contains(result.text, "already recorded a different disposition write") || remote.tagReads.Load() != reads {
			t.Fatalf("%s answered (error %t) %s (%d tag reads)", retry.label, result.isError, result.text, remote.tagReads.Load())
		}
		requireUnchanged(retry.label, cancelled)
	}
	for _, old := range []int{1, marked} {
		if result := register(old, nil, nil); !refused(result, http.StatusConflict, "PLAN_REFUSED") {
			t.Fatalf("the old version %d answered (error %t) %s", old, result.isError, result.text)
		}
		requireUnchanged(fmt.Sprintf("the old version %d", old), cancelled)
	}
	if unwanted := testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
		return !reflect.DeepEqual(starts(), startsBefore)
	}); unwanted {
		t.Fatalf("the empty selection started a task (a converted merger or retro task, or another): %v, before %v", starts(), startsBefore)
	}
	closedAt := time.Now().UTC().Truncate(time.Second)
	pull.closedAt.Store(&closedAt)
	pull.post(listener, "closed")
	var pullClosed cancelImportView
	settled := testwait.Holds(time.Minute, 250*time.Millisecond, func() bool {
		first, _ := read()
		time.Sleep(2 * time.Second)
		pullClosed, _ = read()
		stillOpen := slices.ContainsFunc(pullClosed.PullRequests, func(bound dispatch.WorkflowPull) bool {
			return bound.Number == r.number && bound.State == "open"
		})
		return !stillOpen && len(pullClosed.Checks) == 0 && reflect.DeepEqual(first.Attempts, pullClosed.Attempts) &&
			reflect.DeepEqual(cancelImportSlots(first), cancelImportSlots(pullClosed))
	})
	if !settled {
		shown, _ := json.Marshal(map[string]any{"pulls": pullClosed.PullRequests, "checks": pullClosed.Checks, "attempts": pullClosed.Attempts})
		t.Fatalf("the closed pull request did not leave the issue's check sets, or its effects did not settle, within 1m: %s", shown)
	}
	closedAttempt, found := taskAttemptOf(pullClosed.WorkflowSnapshot, reported.ID)
	if !found || !reflect.DeepEqual(cancelImportLaunchIdentity(closedAttempt.Launches), cancelImportLaunchIdentity(retainedLaunches)) {
		t.Fatalf("closing the pull request changed more than the end of the original launch: before %+v, after %+v", retainedLaunches, closedAttempt.Launches)
	}
	retainedLaunches = closedAttempt.Launches
	closedStarts := starts()
	for token, generation := range closedStarts {
		if startsBefore[token] != generation || len(others(closedStarts)) != 0 {
			t.Fatalf("closing the pull request started %s at generation %d: starts %v, before %v", token, generation, closedStarts, startsBefore)
		}
	}
	startsBefore = closedStarts
	var closing int
	var closed []byte
	var refusal composedCloseRecord
	r.await("a verified close at the issue's current revision", 30*time.Second, func() bool {
		owed := requireCheckOwed("the verified close request")
		closing, closed = cancelImportPersonPost(t, r, "/api/v2/issues/"+r.key+"/close", map[string]any{
			"request_id": uuid.NewString(), "expected_revision": *owed.Revision,
		})
		refusal = composedCloseRecord{}
		return json.Unmarshal(closed, &refusal) != nil || refusal.Code == nil || *refusal.Code != "CLOSE_REVISION_STALE"
	})
	if closing != http.StatusConflict || json.Unmarshal(closed, &refusal) != nil || refusal.Outcome != "refused" ||
		refusal.Code == nil || *refusal.Code != "CLOSE_CHECK_PENDING" {
		t.Fatalf("verified close with the agreed check %s outstanding answered HTTP %d %s, want 409 CLOSE_CHECK_PENDING", cancelImportCheck, closing, closed)
	}
	before = pullClosed
	requireUnchanged("the refused verified close", pullClosed)
	final := readCancelled("the refused verified close")
	evidence := map[string]any{"writer": input.Server.Commit, "candidate": input.Client.Commit, "artifact": doc,
		"removedVersion": direct, "markedVersion": marked, "cancelledVersion": version, "attempt": reported.ID,
		"session": original.Session, "launch": original.Claim.Generation, "receipt": reported.Report.ID, "commit": work,
		"main": main, "tag": cancelImportTag, "tagReads": remote.tagReads.Load(), "comparisons": remote.comparisons.Load(),
		"starts": startsBefore, "answer": json.RawMessage(accepted.text), "plan": final.Plan, "close": refusal,
		"registered": answer.Plan.Version, "v35Run": boundary.id, "v35Handoff": answered.Attrs["handoffId"],
		"converted": len(converted)}
	writeTaskImportEvidence(t, out, "task-import-cancelled.json", evidence)
	evidence["complete"] = true
	writeTaskImportEvidence(t, out, "task-import-complete.json", evidence)
}

func cancelImportCheckResults(view cancelImportView) []dispatch.WorkflowCheckSet {
	sets := slices.Clone(view.Checks)
	for i := range sets {
		sets[i].Serial, sets[i].Current = 0, false
	}
	return sets
}

type cancelImportQueued struct {
	kind string
	role string
	id   string
}

type cancelImportBoundary struct {
	run    store.LegacyTaskRun
	id     string
	given  *uint64
	queued []cancelImportQueued
}

type cancelImportStepFields struct {
	ID      string          `json:"id"`
	Result  json.RawMessage `json:"result"`
	Session json.RawMessage `json:"session"`
	Report  json.RawMessage `json:"report"`
}

func (f cancelImportStepFields) String() string {
	return fmt.Sprintf("result %s, session %s, report %s", cancelImportYes(cancelImportPresent(f.Result)),
		cancelImportYes(cancelImportPresent(f.Session)), cancelImportYes(cancelImportPresent(f.Report)))
}

func cancelImportPresent(raw json.RawMessage) bool {
	text := strings.TrimSpace(string(raw))
	return text != "" && text != "null" && text != `""`
}

func cancelImportYes(present bool) string {
	if present {
		return "yes"
	}
	return "no"
}

func cancelImportJSONRows(t *testing.T, r *lateCompletionLive, sql string, args ...any) []json.RawMessage {
	t.Helper()
	rows, err := r.st.Pool().Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatalf("read what legion-v35.2.2 kept for %s: %v", r.key, err)
	}
	defer rows.Close()
	var found []json.RawMessage
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		found = append(found, raw)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

func cancelImportV35Boundary(t *testing.T, r *lateCompletionLive, token claim.Token, reported bool) cancelImportBoundary {
	t.Helper()
	ctx, pool := t.Context(), r.st.Pool()
	var b cancelImportBoundary
	reporting, merges, retros, open := -1, 0, 0, 0
	var runs []store.LegacyTaskRun
	for _, raw := range cancelImportJSONRows(t, r, `select to_jsonb(r) from step_starts r where r.issue = $1
		order by r.generation, r.task, r.kind, r.place, r.starts`, r.key) {
		var run store.LegacyTaskRun
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatalf("decode a run legion-v35.2.2 kept for %s: %v", r.key, err)
		}
		runs = append(runs, run)
	}
	for i, run := range runs {
		switch {
		case run.Kind == "step" && run.Role == string(claim.RoleImplementer) && run.Claim == string(token):
			if reporting < 0 || run.StartedAt != nil && (runs[reporting].StartedAt == nil || !run.StartedAt.Before(*runs[reporting].StartedAt)) {
				reporting = i
			}
		case (run.Kind == "merge" || run.Kind == "retro") && run.Counted():
			role := "retro"
			if run.Kind == "merge" {
				role, merges = "merger", merges+1
			} else {
				retros++
			}
			if run.State == "open" {
				open++
			}
			b.queued = append(b.queued, cancelImportQueued{kind: run.Kind, role: role, id: run.ID(r.key)})
		}
	}
	if reporting < 0 {
		t.Fatalf("legion-v35.2.2 kept no run of the implementer's claim %s on %s", token, r.key)
	}
	b.run = runs[reporting]
	b.id = b.run.ID(r.key)
	pending := "none"
	if writes := cancelImportJSONRows(t, r, `select payload from outbox where kind = 'step_record' and issue = $1 and payload->>'id' = $2
		order by id`, r.key, b.id); len(writes) > 0 {
		var last cancelImportStepFields
		if err := json.Unmarshal(writes[len(writes)-1], &last); err != nil {
			t.Fatalf("decode the queued Step of run %s: %v", b.id, err)
		}
		pending = fmt.Sprintf("%d rows, the last with %s", len(writes), last)
	}
	published := "none"
	request, err := http.NewRequest(http.MethodGet, r.dispatch.base+"/api/v2/issues/"+r.key+"/steps?limit=200&offset=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	status, body := r.dispatch.do(request)
	var page struct {
		Items []cancelImportStepFields `json:"items"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &page) != nil {
		published = fmt.Sprintf("unreadable (HTTP %d: %.200s)", status, body)
	} else if at := slices.IndexFunc(page.Items, func(step cancelImportStepFields) bool { return step.ID == b.id }); at >= 0 {
		published = page.Items[at].String()
	}
	var held map[string]any
	if claims := cancelImportJSONRows(t, r, `select to_jsonb(c) from claims c where c.token = $1`, string(token)); len(claims) != 1 ||
		json.Unmarshal(claims[0], &held) != nil {
		t.Fatalf("read the implementer's claim %s that legion-v35.2.2 kept: %d rows", token, len(claims))
	}
	number := func(value any) string {
		if n, ok := value.(float64); ok {
			return fmt.Sprintf("%.0f", n)
		}
		return "absent"
	}
	phase, phases := "none of the implementer's claim", 0
	for _, raw := range cancelImportJSONRows(t, r, `select to_jsonb(p) from phases p where p.issue = $1`, r.key) {
		var row map[string]any
		if json.Unmarshal(raw, &row) != nil || row["role"] != string(claim.RoleImplementer) || row["claim"] != string(token) {
			continue
		}
		phases++
		phase = fmt.Sprintf("%d rows of the claim, the last matched by the run's handoff %t, its entry equals the claim's served entry %t, "+
			"its session equals the claim's session %t", phases, b.run.Record.Report != "" && row["handoff_record"] == b.run.Record.Report,
			row["entry"] != nil && row["entry"] == held["served_entry"], row["handoff_session"] != nil && row["handoff_session"] == held["session"])
	}
	launches := "no workflow_report_launches table in this schema"
	var exists bool
	if err := pool.QueryRow(ctx, `select to_regclass('workflow_report_launches') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		var all, given int
		var launch *int64
		if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where given), max(launch) filter (where given)
			from workflow_report_launches where run::text = $1`, b.id).Scan(&all, &given, &launch); err != nil {
			t.Fatal(err)
		}
		launches = fmt.Sprintf("%d rows, %d given", all, given)
		if given == 1 && launch != nil {
			n := uint64(*launch)
			b.given = &n
		}
	}
	steps := 0
	for _, run := range runs {
		if run.Kind == "step" && run.Role == string(claim.RoleImplementer) && run.Claim == string(token) {
			steps++
		}
	}
	r.note("v35 boundary: the reporting run %s (the last started of %d implementer runs of the claim, place %d); run record result %s, session %s, report %s; "+
		"run entry equals the claim's served entry %t; pending Step %s; "+
		"published Step %s; phase %s; claim generation %s, serving generation %s, served entry %s; workflow_report_launches of the run: %s; "+
		"queued merge runs %d and retro runs %d (%d open)", b.id, steps, b.run.Place,
		cancelImportYes(b.run.Record.Result != ""), cancelImportYes(b.run.Record.Session != ""), cancelImportYes(b.run.Record.Report != ""),
		float64(b.run.Entry) == held["served_entry"], pending, published, phase,
		number(held["generation"]), number(held["serving_generation"]), number(held["served_entry"]), launches, merges, retros, open)
	if reported && (merges != 1 || retros != 1) || !reported && len(b.queued) != 0 {
		t.Fatalf("legion-v35.2.2 queued %d merge and %d retro runs of %s; the story wants 1 and 1 after a report before the upgrade, and none without it",
			merges, retros, r.key)
	}
	return b
}

func (b cancelImportBoundary) swap(t *testing.T, r *lateCompletionLive, field, session string, writer claim.Token) {
	t.Helper()
	if field == "claim" {
		tag, err := r.st.Pool().Exec(t.Context(), `update step_starts set claim = $7
			where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
			r.key, b.run.Generation, b.run.Task, b.run.Kind, b.run.Place, b.run.Starts, string(writer))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("replace the claim of legion-v35.2.2's run %s: %v", b.id, err)
		}
		r.note("v35 boundary: the fixture replaced the claim of run %s in the daemon's retained run and held the rest", b.id)
		return
	}
	conn, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database to replace the session of Step %s: %v", b.id, err)
	}
	defer conn.Close(t.Context())
	var keys []string
	if err := conn.QueryRow(t.Context(), `select coalesce(array_agg(k order by k), '{}') from workflow_nodes n, jsonb_object_keys(n.attributes) k
		where n.id = $1`, b.id).Scan(&keys); err != nil {
		t.Fatalf("read the published Step %s: %v", b.id, err)
	}
	tag, err := conn.Exec(t.Context(), `update workflow_nodes set attributes = jsonb_set(attributes, '{session}', to_jsonb($2::text))
		where id = $1 and attributes->>'session' is not null`, b.id, session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("replace the session of the published Step %s: %v (%d rows; attribute keys %v)", b.id, err, tag.RowsAffected(), keys)
	}
	r.note("v35 boundary: the fixture replaced the session of the published Dispatch Step %s and held the rest (the phase row and the retained run keep the reporting session)", b.id)
}

func cancelImportSlots(view cancelImportView) []cancelImportSlot {
	slots := slices.Clone(view.Tasks)
	for i := range slots {
		slots[i].ReadinessRevision = 0
	}
	return slots
}

func cancelImportLaunchIdentity(launches []dispatch.WorkflowLaunch) []dispatch.WorkflowLaunch {
	identity := slices.Clone(launches)
	for i := range identity {
		identity[i].EndedAt, identity[i].ScopeEndedAt, identity[i].EndResult = nil, nil, ""
	}
	return identity
}

func cancelImportCoveredRelease(t *testing.T, d *scratchDispatch) {
	t.Helper()
	candidate := d.binary
	d.binary = os.Getenv(coveredMigrationsDispatchEnv)
	if output, err := d.subcommand("migrate").CombinedOutput(); err != nil {
		t.Fatalf("migrate with the last release that holds the covered migrations: %v\n%s", err, output)
	}
	conn, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(testwait.Context(t))
	if paused, err := conn.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil || paused.RowsAffected() != 1 {
		t.Fatalf("pause the key fill of the last release that holds the covered migrations: %d rows, %v", paused.RowsAffected(), err)
	}
	d.start()
	testwait.Until(t, "the last release that holds the covered migrations to copy the delivery state and queue the plan's search work", func() (struct{}, bool) {
		var seeded, unqueued bool
		if err := conn.QueryRow(t.Context(), `select (select seeded from event_delivery_rollout), exists (
			select from embeddings e where e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
				and e.text_snapshot ~ '[^[:space:]]' and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)
				and not exists (select from embedding_queue q where q.kind = e.kind and q.id = e.id
					and q.content_hash = e.content_hash and (q.dead or not e.dead))
			union all
			select from embedding_queue q join embeddings e using (kind, id)
				where q.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and e.content_hash is distinct from q.content_hash)`,
		).Scan(&seeded, &unqueued); err != nil {
			t.Fatalf("read the covered release's delivery state and search queue: %v", err)
		}
		return struct{}{}, seeded && !unqueued
	})
	if !d.stop() {
		t.Fatal("the last release that holds the covered migrations did not stop")
	}
	d.binary = candidate
}

func cancelImportRevisions(t *testing.T, r *lateCompletionLive) (string, string) {
	t.Helper()
	branch := claim.IssueBranch(r.key)
	origin := filepath.Join(filepath.Dir(r.home), "origin.git")
	writeProofFile(t, filepath.Join(r.workspace, "retained.txt"), "The unmerged work "+r.key+" keeps.\n")
	r.workspaceJJ("commit", "-m", "retain the work of "+r.key, "retained.txt")
	work := r.workspaceJJ("log", "-r", "@-", "--no-graph", "-T", "commit_id")
	r.workspaceJJ("bookmark", "set", branch, "-r", work)
	gitRoot := r.workspaceJJ("git", "root")
	r.run.Run(filepath.Dir(origin), "git", "--git-dir", origin, "fetch", "--quiet", gitRoot, "+refs/heads/"+branch+":refs/heads/"+branch)
	if pushed := r.run.Run(origin, "git", "rev-parse", "refs/heads/"+branch); pushed != work {
		t.Fatalf("the origin branch %s is at %s, want the retained work %s", branch, pushed, work)
	}
	repo, err := ghrepo.Parse("the proof's repository", liveRepo)
	if err != nil {
		t.Fatal(err)
	}
	r.workspaceJJ("git", "remote", "set-url", "origin", origin)
	r.workspaceJJ("git", "fetch", "--remote", "origin")
	r.workspaceJJ("git", "remote", "set-url", "origin", workspace.GitHubURL(repo))
	if pushed := r.pushedHead(); pushed != work {
		t.Fatalf("%s@origin is %q in the shared clone, want the retained work %s", branch, pushed, work)
	}
	scratch := t.TempDir()
	r.run.Run(scratch, "git", "clone", "--quiet", "--no-hardlinks", origin, "sibling")
	checkout := filepath.Join(scratch, "sibling")
	r.run.Run(checkout, "git", "checkout", "--quiet", "--detach", r.head)
	writeProofFile(t, filepath.Join(checkout, "sibling.txt"), "Work from a separate branch.\n")
	r.run.Run(checkout, "git", "add", "sibling.txt")
	r.run.Run(checkout, "git", "-c", "user.name=Sibling", "-c", "user.email=sibling@example.invalid", "commit", "--quiet", "-m", "add unrelated work")
	sibling := r.run.Run(checkout, "git", "rev-parse", "HEAD")
	r.run.Run(checkout, "git", "push", "--quiet", "origin", "HEAD:refs/heads/sibling")
	r.github.mu.Lock()
	r.github.sha = work
	if pulls, listed := r.github.also["/pulls"].([]any); listed {
		for _, entry := range pulls {
			if pull, isPull := entry.(map[string]any); isPull {
				if head, hasHead := pull["head"].(map[string]any); hasHead {
					head["sha"] = work
				}
			}
		}
	}
	r.github.mu.Unlock()
	r.note("retained unmerged work %s on %s above main %s; sibling %s shares only main", work, branch, r.head, sibling)
	r.head = work
	return work, sibling
}

func cancelImportSessionPut(t *testing.T, r *lateCompletionLive, path, session string, body map[string]any) (int, []byte) {
	t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": session}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPut, r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+r.dispatch.token)
	return r.dispatch.do(request)
}

func cancelImportPersonPost(t *testing.T, r *lateCompletionLive, path string, body any) (int, []byte) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	return r.dispatch.do(request)
}

type cancelImportPull struct {
	number   int
	issue    string
	title    string
	id       int64
	main     string
	work     string
	opened   time.Time
	closedAt atomic.Pointer[time.Time]
}

func cancelImportRepository() map[string]any {
	owner, name, _ := strings.Cut(liveRepo, "/")
	return map[string]any{"id": cancelImportRepositoryID, "full_name": liveRepo, "name": name,
		"owner": map[string]any{"login": owner}, "default_branch": "main"}
}

func (p *cancelImportPull) object() map[string]any {
	pull := rigGitHubPull{number: p.number, branch: claim.IssueBranch(p.issue), head: p.work, base: "main",
		openedAt: p.opened, updatedAt: p.opened, repository: liveRepo}
	if closed := p.closedAt.Load(); closed != nil {
		pull.closed, pull.updatedAt = true, *closed
	}
	answer := pull.answer(p.issue+" "+p.title, nil)
	answer["id"] = p.id
	answer["base"] = map[string]any{"ref": "main", "sha": p.main, "repo": cancelImportRepository()}
	answer["head"] = map[string]any{"ref": claim.IssueBranch(p.issue), "sha": p.work, "repo": cancelImportRepository()}
	return answer
}

func (p *cancelImportPull) post(listener *statesListener, action string) {
	listener.post("pull_request", map[string]any{
		"action": action, "number": p.number, "pull_request": p.object(), "repository": cancelImportRepository(),
		"installation": map[string]int{"id": 1}, "sender": map[string]string{"login": stepRecordsPerson, "type": "User"},
	})
}

func cancelImportListener(t *testing.T, r *lateCompletionLive, evidence string) *statesListener {
	t.Helper()
	r.dispatch.natsURL = r.cfg.NatsURLs[0]
	if _, err := testnatsstream.Provision([]string{r.dispatch.natsURL}, testnatsstream.Settings{Environment: environLookup(r.dispatch.env)}); err != nil {
		t.Fatalf("provision the candidate Dispatch event stream: %v", err)
	}
	return startStatesListener(t, r.dispatch.natsURL, evidence)
}

func (p *cancelImportPull) awaitBound(t *testing.T, r *lateCompletionLive) {
	t.Helper()
	r.await("Dispatch to bind the opened pull request through the signed listener route", 2*time.Minute, func() bool {
		var view cancelImportView
		r.dispatch.user(http.MethodGet, "/api/v2/issues/"+p.issue+"/workflow", nil, http.StatusOK, &view)
		return slices.ContainsFunc(view.PullRequests, func(bound dispatch.WorkflowPull) bool {
			return bound.Repository == liveRepo && bound.Number == p.number && bound.State == "open" && bound.Head == p.work
		})
	})
}

func cancelImportGitHub(t *testing.T, r *lateCompletionLive, remote *cancelImportRemote, pull *cancelImportPull) string {
	t.Helper()
	repoPath := "/repos/" + liveRepo
	pullPath := fmt.Sprintf("%s/pulls/%d", repoPath, pull.number)
	routes := http.NewServeMux()
	github := newRigGitHubCore(t, pull.work)
	github.registerRoutes(routes, repoPath)
	routes.HandleFunc("GET "+repoPath, func(w http.ResponseWriter, _ *http.Request) {
		github.write(w, http.StatusOK, cancelImportRepository())
	})
	routes.HandleFunc("GET "+pullPath, func(w http.ResponseWriter, _ *http.Request) {
		github.write(w, http.StatusOK, pull.object())
	})
	routes.HandleFunc("GET "+pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		github.write(w, http.StatusOK, []any{})
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !remote.serve(w, req, repoPath) {
			routes.ServeHTTP(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (remote *cancelImportRemote) serve(w http.ResponseWriter, req *http.Request, repoPath string) bool {
	if req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/app/installations/") && strings.HasSuffix(req.URL.Path, "/access_tokens") {
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			http.Error(w, "read the archive token request", http.StatusBadRequest)
			return true
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var asked struct {
			Repositories []int64           `json:"repository_ids"`
			Permissions  map[string]string `json:"permissions"`
		}
		if json.Unmarshal(body, &asked) != nil || !slices.Equal(asked.Repositories, []int64{cancelImportRepositoryID}) ||
			len(asked.Permissions) != 1 || asked.Permissions["contents"] != "read" {
			return false
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": cancelImportArchiveToken, "expires_at": time.Now().Add(time.Hour), "repository_selection": "selected",
			"permissions":  map[string]string{"contents": "read"},
			"repositories": []map[string]any{{"id": cancelImportRepositoryID, "full_name": liveRepo}},
		})
		return true
	}
	if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer "+cancelImportArchiveToken {
		return false
	}
	if rangeName, isComparison := strings.CutPrefix(req.URL.Path, repoPath+"/compare/"); isComparison {
		base, head, ok := strings.Cut(rangeName, "...")
		mergeBase, err := exec.CommandContext(req.Context(), "git", "--git-dir", remote.git, "merge-base", "--", base, head).Output()
		if !ok || err != nil {
			http.NotFound(w, req)
			return true
		}
		remote.comparisons.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"merge_base_commit": map[string]string{"sha": strings.TrimSpace(string(mergeBase))}})
		return true
	}
	tag, isTag := strings.CutPrefix(req.URL.Path, repoPath+"/git/ref/tags/")
	if !isTag {
		return false
	}
	ref := "refs/tags/" + tag
	tip, err := exec.CommandContext(req.Context(), "git", "--git-dir", remote.git, "rev-parse", "--verify", ref).Output()
	if err != nil {
		http.NotFound(w, req)
		return true
	}
	remote.tagReads.Add(1)
	_ = json.NewEncoder(w).Encode(map[string]any{"ref": ref, "object": map[string]string{"type": "commit", "sha": strings.TrimSpace(string(tip))}})
	return true
}
