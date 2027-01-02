//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The installed rig sets its broker and database environment.
func TestComposedCancelLastTaskLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), "cancel-last-task") {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
	planDeliveryCancelLastTask(t, "cancel-last-task")
}

func planDeliveryCancelLastTask(t *testing.T, name string) {
	const (
		task         = "obsolete"
		tag          = "legion-cancelled/obsolete"
		wrongTag     = "legion-cancelled/unrelated"
		check        = "still-required"
		reason       = "Retire the obsolete implementation and keep its unmerged revision."
		archiveToken = "composed-archive-contents-token"
	)
	var remote atomic.Pointer[string]
	var tagReads, comparisons atomic.Int32
	f := newComposedOutsideWithGitHub(t, name, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens" {
			body, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err != nil {
				http.Error(w, "read the archive token request", http.StatusBadRequest)
				return true
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var request struct {
				Repositories []int64           `json:"repository_ids"`
				Permissions  map[string]string `json:"permissions"`
			}
			if json.Unmarshal(body, &request) != nil || !slices.Equal(request.Repositories, []int64{81}) ||
				len(request.Permissions) != 1 || request.Permissions["contents"] != "read" {
				return false
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": archiveToken, "expires_at": time.Now().Add(time.Hour), "repository_selection": "selected",
				"permissions":  map[string]string{"contents": "read"},
				"repositories": []map[string]any{{"id": 81, "full_name": composedSourceRepo}},
			})
			return true
		}
		repoPath := "/repos/" + composedSourceRepo
		if r.Method == http.MethodGet && (r.URL.Path == repoPath+"/actions/workflows/.github/workflows/ci-results.yaml" ||
			r.URL.Path == repoPath+"/actions/workflows/.github/workflows/ci-results-push.yaml") {
			http.NotFound(w, r)
			return true
		}
		tagName, isTag := strings.CutPrefix(r.URL.Path, repoPath+"/git/ref/tags/")
		rangeName, isComparison := strings.CutPrefix(r.URL.Path, repoPath+"/compare/")
		if r.Method != http.MethodGet || !isComparison && (!isTag || tagName != tag && tagName != wrongTag) {
			return false
		}
		if r.Header.Get("Authorization") != "Bearer "+archiveToken {
			http.Error(w, "archive read needs the repository installation", http.StatusUnauthorized)
			return true
		}
		repo := remote.Load()
		if repo == nil {
			http.NotFound(w, r)
			return true
		}
		if isComparison {
			base, head, ok := strings.Cut(rangeName, "...")
			if !ok {
				http.NotFound(w, r)
				return true
			}
			mergeBase, err := exec.CommandContext(r.Context(), "git", "--git-dir", *repo, "merge-base", "--", base, head).Output()
			if err != nil {
				http.NotFound(w, r)
				return true
			}
			comparisons.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"merge_base_commit": map[string]string{"sha": strings.TrimSpace(string(mergeBase))}})
			return true
		}
		ref := "refs/tags/" + tagName
		head, err := exec.CommandContext(r.Context(), "git", "--git-dir", *repo, "rev-parse", "--verify", ref).Output()
		if err != nil {
			http.NotFound(w, r)
			return true
		}
		tagReads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": ref,
			"object": map[string]string{"type": "commit", "sha": strings.TrimSpace(string(head))}})
		return true
	})
	repository := f.gitHome.Dir()
	remote.Store(&repository)
	issue := f.issue(f.home, "Retain the last cancelled task's pushed work", "backlog", "")
	doc := f.home.uploadDocument(issue.Key, "plan.md",
		"Retain any work the architect explicitly cancels.\n\n"+
			":::plan_task{#"+task+" role=\"implementer\" merges=\"false\"}\nImplement the obsolete guard.\n:::\n")
	f.selectPlan("selected-original-before-plan-take", issue.Key, planwords.PlanID(issue.Key, 1),
		composedPlanBody("owner", doc, 1, composedOutsideTask(task)))
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	verification := f.home.uploadDocument(issue.Key, "verification.md",
		":::check{#"+check+" when=\"default_branch\"}\nVerify ledger behavior.\n:::\n")
	f.home.approve(verification)
	team := f.planTeam(f.home, issue.Key)
	owner := f.home.architects[issue.Key]
	grant := sessionGrants(t, f.home.d, owner.session, owner.secret, issue.Key)
	register := func(label string, version int, cancellations []report.PlanTaskCancellation, archives []report.TaskArchive) (int, []byte) {
		t.Helper()
		status, body := dispatchAnswerWithClient(t, f.home.d.client, f.home.d.base, http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: grant(), Issue: issue.Key, ArtifactID: doc, Version: version, Cancellations: cancellations, Archives: archives,
		}, func(req *http.Request) {
			req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
		})
		composedCapture(t, name+"-"+label+".json", map[string]any{"status": status, "body": json.RawMessage(body)})
		return status, body
	}
	if status, body := register("registered-original", 1, nil, nil); status != http.StatusOK {
		t.Fatalf("register the original single task: HTTP %d %s", status, body)
	}
	original := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(original, issue.Key, f.workflow("original-start", issue.Key).slot(t, task))
	main := f.gitHome.Head(t, "main")
	head := f.gitHome.Commit(t, "obsolete-work", map[string]string{"obsolete.txt": "Unmerged work to preserve.\n"}, "Retain the original task's change")
	if head == main || f.gitHome.Head(t, "main") != main {
		t.Fatalf("the original work is not a distinct unmerged revision: main %s, work %s", main, head)
	}
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(repository, "git", "update-ref", "refs/tags/"+tag, head)
	unrelated := f.gitHome.Commit(t, "unrelated-work", map[string]string{"different.txt": "Work from a separate branch.\n"}, "Add unrelated work")
	git.Run(repository, "git", "update-ref", "refs/tags/"+wrongTag, unrelated)
	if unrelated == head || git.Run(repository, "git", "merge-base", head, unrelated) != main {
		t.Fatalf("the wrong tag must point to a separate branch from %s: got %s", head, unrelated)
	}
	receipt := f.report(original, report.Facts{Summary: "Record the exact pushed change before cancellation.", Commit: head, Body: `{}`})
	type archivedSlot struct {
		dispatch.WorkflowTaskSlot
		Archive *report.TaskArchive `json:"archive"`
	}
	type cancellationView struct {
		dispatch.WorkflowSnapshot
		Tasks    []archivedSlot `json:"tasks"`
		original archivedSlot
	}
	read := func(label string) cancellationView {
		t.Helper()
		var view cancellationView
		body := f.call(label, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(body, &view); err != nil || view.Issue != issue.Key || view.Plan == nil {
			t.Fatalf("read the original slot and selected plan: %s (%v)", body, err)
		}
		at := slices.IndexFunc(view.Tasks, func(slot archivedSlot) bool { return slot.Key == original.start.Task })
		if at < 0 {
			t.Fatalf("workflow lacks original slot %s: %s", original.start.Task, body)
		}
		view.original = view.Tasks[at]
		return view
	}
	before := read("reported-original")
	slot := before.original
	if len(before.Plan.Tasks) != 1 || before.Plan.Tasks[0].ID != task {
		t.Fatalf("the original selected plan does not have exactly its authored task: %+v", before.Plan)
	}
	attempt, found := taskAttemptOf(before.WorkflowSnapshot, original.start.Attempt)
	if !found || slot.Key != original.start.Task || slot.Attempt != original.start.Attempt ||
		slot.Cancelled || attempt.Delivered || attempt.Report == nil || attempt.Report.ID != receipt.ID ||
		attempt.Report.Commit != head ||
		!attempt.Report.ForLaunch(issue.Key, original.start.Attempt, original.start.Launch, original.start.Session) ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Session != original.start.Session ||
		attempt.Launches[0].Placement == nil || attempt.Launches[0].Placement.Repository != composedSourceRepo {
		t.Fatalf("the original work must have a confirmed unmerged receipt at %s: %+v, %+v", head, slot, attempt)
	}
	starts := len(f.workerRuntimes[f.home].launchesFor(issue.Key))
	if starts == 0 {
		t.Fatal("the original implementer did not reach the runtime")
	}
	owedCheck := func(state composedCloseState) bool {
		return slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Equal(blocker.Keys, []string{check})
		})
	}
	requireCheckPending := func(label string) composedCloseState {
		t.Helper()
		state := f.readClose(label, issue.Key)
		if state.State != "open" || state.Disposition != nil || !owedCheck(state) {
			t.Fatalf("%s changed issue state or removed the agreed check %s: %+v", label, check, state)
		}
		return state
	}
	requireCheckPending("original-required-check-owed")
	client, session := f.architectClient(team)
	edit := f.callWith(client, "remove-last-authored-task", http.MethodPost, "/api/v1/artifacts/"+doc+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "delete", "block": task}},
		"actor": map[string]string{"kind": "session", "id": session},
	}, http.StatusOK)
	var saved struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(edit, &saved); err != nil || saved.Version.Number != 2 {
		t.Fatalf("the current architect's deletion did not save plan %s version 2: %s (%v)", doc, edit, err)
	}
	version := saved.Version.Number
	archives := []report.TaskArchive{{Task: slot.Key, Repository: composedSourceRepo, Tag: tag, Commit: head}}
	cancellations := []report.PlanTaskCancellation{{Task: task, Reason: reason}}
	requireStartsAndChecks := func(label string, after cancellationView) {
		t.Helper()
		currentStarts := len(f.workerRuntimes[f.home].launchesFor(issue.Key))
		if currentStarts != starts || !reflect.DeepEqual(after.Checks, before.Checks) {
			t.Fatalf("%s changed the checks or start count: before=%+v/%d after=%+v/%d",
				label, before.Checks, starts, after.Checks, currentStarts)
		}
		requireCheckPending(label + "-check")
		t.Logf("%s issue=%s task=%s attempt=%s launch=%d report=%s head=%s starts=%d pending_check=%s",
			label, issue.Key, slot.Key, slot.Attempt, original.start.Launch, receipt.ID, head, starts, check)
	}
	requireUnchanged := func(label string) {
		t.Helper()
		after := read(label)
		if !reflect.DeepEqual(after.Plan, before.Plan) || !reflect.DeepEqual(after.Tasks, before.Tasks) ||
			!reflect.DeepEqual(after.Attempts, before.Attempts) {
			t.Fatalf("%s changed the selected plan, tasks or reports: %+v", label, after)
		}
		requireStartsAndChecks(label, after)
	}
	if os.Getenv("LEGION_E2E_CANCEL_LAST_TASK_EARLIER") == "1" {
		status, body := register("earlier-daemon-valid-cancellation", version, cancellations, archives)
		if status != http.StatusConflict || !strings.Contains(string(body), "PLAN_REFUSED") || tagReads.Load() != 0 {
			t.Fatalf("the earlier daemon did not refuse the valid last-task cancellation before archive verification: HTTP %d %s", status, body)
		}
		requireUnchanged("after-earlier-daemon-refusal")
		t.Logf("earlier-daemon-valid-cancellation HTTP %d", status)
		return
	}
	nonholder := team
	nonholder.architectSession = original.start.Session
	nonholderBody := f.selectAs(name+"-nonholder-cancellation", nonholder, issue.Key, before.Plan.ID, map[string]any{
		"source": "owner", "generation": before.Plan.Generation, "artifact_id": doc, "version": version,
		"tasks": []any{}, "cancellations": cancellations, "archives": archives,
	}, http.StatusForbidden)
	if !strings.Contains(string(nonholderBody), "RUN_REPORT_FORBIDDEN") ||
		!strings.Contains(string(nonholderBody), "plan holder's current architect") || tagReads.Load() != 0 {
		t.Fatalf("the daemon relayed the implementer's cancellation: %s (%d tag reads)", nonholderBody, tagReads.Load())
	}
	requireUnchanged("after-nonholder-refusal")
	if status, body := register("empty-without-disposition", version, nil, nil); status != http.StatusConflict ||
		!strings.Contains(string(body), "PLAN_REFUSED") || !strings.Contains(string(body), `"task":"`+task+`"`) ||
		!strings.Contains(string(body), "cancellations") {
		t.Fatalf("an empty edit without an explicit disposition returned HTTP %d %s", status, body)
	}
	requireUnchanged("after-missing-disposition")
	if status, body := register("cancel-without-archive", version, cancellations, nil); status != http.StatusConflict ||
		!strings.Contains(string(body), "needs its verified remote archive") {
		t.Fatalf("cancellation without preservation of the unmerged report returned HTTP %d %s", status, body)
	}
	requireUnchanged("after-missing-archive")
	wrongArchive := archives[0]
	wrongArchive.Tag = wrongTag
	if status, body := register("cancel-with-unrelated-archive", version, cancellations, []report.TaskArchive{wrongArchive}); status != http.StatusConflict ||
		!strings.Contains(string(body), "does not reach task") || !strings.Contains(string(body), head) ||
		tagReads.Load() != 1 || comparisons.Load() != 1 {
		t.Fatalf("a readable tag for unrelated work returned HTTP %d %s (%d tag reads, %d comparisons)", status, body, tagReads.Load(), comparisons.Load())
	}
	requireUnchanged("after-unrelated-archive")
	status, body := register("cancel-last", version, cancellations, archives)
	var answer api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Plan.Version != version ||
		answer.Plan.Tasks == nil || len(answer.Plan.Tasks) != 0 {
		t.Fatalf("register the explicit cancellation of the last task: HTTP %d %s", status, body)
	}
	requireRemoteTag := func(stage string) {
		t.Helper()
		ref := "refs/tags/" + tag
		remoteHead, remoteRef, ok := strings.Cut(git.Run(repository, "git", "ls-remote", "--exit-code", repository, ref), "\t")
		if !ok || remoteRef != ref {
			t.Fatalf("%s: Git did not resolve remote tag %s", stage, tag)
		}
		if remoteHead != head || f.gitHome.Head(t, "main") != main {
			t.Fatalf("%s: archive retains %s, want %s, with main still at %s", stage, remoteHead, head, main)
		}
		git.Run(repository, "git", "merge-base", "--is-ancestor", head, remoteHead)
		composedCapture(t, name+"-"+stage+"-tag.json", map[string]any{"tag": tag, "head": remoteHead, "report_revision": head})
		t.Logf("%s: remote tag %s retains %s, and main stays at %s", stage, tag, remoteHead, main)
	}
	readCancelled := func(label string) cancellationView {
		t.Helper()
		cancelled := read(label)
		historical, found := taskAttemptOf(cancelled.WorkflowSnapshot, original.start.Attempt)
		got := cancelled.original
		if cancelled.Plan.ID != before.Plan.ID || cancelled.Plan.Version == nil || *cancelled.Plan.Version != version ||
			cancelled.Plan.Tasks == nil || len(cancelled.Plan.Tasks) != 0 || got.Key != slot.Key || got.Attempt != slot.Attempt ||
			!got.Cancelled || got.CancelReason == nil || *got.CancelReason != reason || got.Ready || got.LaunchReady ||
			got.Archive == nil || *got.Archive != archives[0] {
			t.Fatalf("the empty selection did not preserve the cancelled task and exact tag: %+v, plan %+v", got, cancelled.Plan)
		}
		if !found || historical.Current || historical.Delivered || historical.PassStands ||
			!reflect.DeepEqual(historical.Report, attempt.Report) || len(cancelled.Attempts) != len(before.Attempts) ||
			len(historical.Launches) != 1 || historical.Launches[0].Number != original.start.Launch ||
			historical.Launches[0].Session != original.start.Session ||
			historical.Launches[0].BindingID != attempt.Launches[0].BindingID ||
			!reflect.DeepEqual(historical.Launches[0].Placement, attempt.Launches[0].Placement) {
			t.Fatalf("the cancelled task lost its original launch history: %+v", historical)
		}
		requireStartsAndChecks(label, cancelled)
		requireRemoteTag(label)
		return cancelled
	}
	cancelled := readCancelled("after-cancellation")
	requireCancelledUnchanged := func(label string) {
		t.Helper()
		after := readCancelled(label)
		if !reflect.DeepEqual(after.Plan, cancelled.Plan) || !reflect.DeepEqual(after.Tasks, cancelled.Tasks) ||
			!reflect.DeepEqual(after.Attempts, cancelled.Attempts) {
			t.Fatalf("%s changed the empty selection or cancelled history", label)
		}
	}
	if replayStatus, replayBody := register("cancel-last-replay", version, cancellations, archives); replayStatus != status ||
		string(replayBody) != string(body) || tagReads.Load() != 2 || comparisons.Load() != 1 {
		t.Fatalf("the cancellation replay changed its answer or verified the tag again: HTTP %d %s (%d reads)",
			replayStatus, replayBody, tagReads.Load())
	}
	requireCancelledUnchanged("after-replay")
	changed := []report.PlanTaskCancellation{{Task: task, Reason: "Replace the recorded reason."}}
	for _, retry := range []struct {
		label         string
		cancellations []report.PlanTaskCancellation
		archives      []report.TaskArchive
	}{
		{"replay-with-changed-reason", changed, archives},
		{"replay-without-archive", cancellations, nil},
	} {
		if status, body := register(retry.label, version, retry.cancellations, retry.archives); status != http.StatusConflict ||
			!strings.Contains(string(body), "already recorded a different disposition write") || tagReads.Load() != 2 {
			t.Fatalf("%s must refuse without reading the tag again: HTTP %d %s (%d reads)", retry.label, status, body, tagReads.Load())
		}
		requireCancelledUnchanged("after-" + retry.label)
	}
	if status, body := register("stale-original", 1, nil, nil); status != http.StatusConflict ||
		!strings.Contains(string(body), "PLAN_REFUSED") {
		t.Fatalf("the stale original edit returned HTTP %d %s", status, body)
	}
	requireCancelledUnchanged("after-stale-edit")
	if unwanted := testwait.Holds(2*time.Second, 25*time.Millisecond, func() bool {
		return len(f.workerRuntimes[f.home].launchesFor(issue.Key)) != starts
	}); unwanted {
		t.Fatal("the empty selection started another task")
	}
	closed := requireCheckPending("close-with-required-check-owed")
	refused := f.closeRequest("verified-close-refused", team, closed, receipt.ID, http.StatusConflict)
	if refused.Outcome != "refused" || refused.Code == nil || *refused.Code != "CLOSE_CHECK_PENDING" {
		t.Fatalf("verified close did not enforce the agreed check after cancellation: %+v", refused)
	}
	requireCancelledUnchanged("after-verified-close-refusal")
	t.Logf("Cancelled %s at version %d, retaining original launch %s/%d at tag %s (%s). The issue still owes %s.",
		slot.Key, version, original.start.Attempt, original.start.Launch, tag, head, check)
	f.finish([]composedWorkerStart{original.start}, []report.Receipt{receipt})
}
