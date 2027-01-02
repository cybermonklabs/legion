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
		len(attempt.Launches) != 1 || attempt.Launches[0].Session != original.start.Session ||
		attempt.Launches[0].Placement == nil || attempt.Launches[0].Placement.Repository != composedSourceRepo {
		t.Fatalf("the original work must have a confirmed unmerged receipt: %+v, %+v", slot, attempt)
	}
	owedCheck := func(state composedCloseState) bool {
		return slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_CHECK_PENDING" && slices.Equal(blocker.Keys, []string{check})
		})
	}
	if closeBefore := f.readClose("original-required-check-owed", issue.Key); !owedCheck(closeBefore) {
		t.Fatalf("the original selected plan must owe the agreed check: %+v", closeBefore)
	}
	client, session := f.architectClient(team)
	var live struct {
		Token string `json:"token"`
	}
	text := f.callWith(client, "read-authored-plan", http.MethodGet, "/api/v2/artifacts/"+doc+"?include=text", nil, http.StatusOK)
	if err := json.Unmarshal(text, &live); err != nil || live.Token == "" {
		t.Fatalf("the current architect's read of plan %s names no token: %s (%v)", doc, text, err)
	}
	edit := f.callWith(client, "remove-last-authored-task", http.MethodPost, "/api/v2/artifacts/"+doc+"/edits", map[string]any{
		"ops":          []map[string]string{{"op": "delete", "block": task}},
		"precondition": map[string]string{"document": live.Token},
		"actor":        map[string]string{"kind": "session", "id": session},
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
	requireUnchanged := func(label string) {
		t.Helper()
		if after := read(label); !reflect.DeepEqual(after.Plan, before.Plan) ||
			!reflect.DeepEqual(after.Tasks, before.Tasks) || !reflect.DeepEqual(after.Attempts, before.Attempts) {
			t.Fatalf("%s changed the selected plan, tasks or reports: %+v", label, after)
		}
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
	starts := len(f.workerRuntimes[f.home].launchesFor(issue.Key))
	if starts == 0 {
		t.Fatal("the original implementer did not reach the runtime")
	}
	status, body := register("cancel-last", version, cancellations, archives)
	var answer api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Plan.Version != version ||
		answer.Plan.Tasks == nil || len(answer.Plan.Tasks) != 0 {
		t.Fatalf("register the explicit cancellation of the last task: HTTP %d %s", status, body)
	}
	requireRemoteTag := func(stage string) {
		t.Helper()
		remoteHead := git.Run(repository, "git", "rev-parse", "--verify", "refs/tags/"+tag)
		if remoteHead != head || f.gitHome.Head(t, "main") != main {
			t.Fatalf("%s: archive retains %s, want %s, with main still at %s", stage, remoteHead, head, main)
		}
		t.Logf("%s: remote tag %s retains %s, and main stays at %s", stage, tag, remoteHead, main)
	}
	requireRemoteTag("after cancellation")
	if replayStatus, replayBody := register("cancel-last-replay", version, cancellations, archives); replayStatus != status ||
		string(replayBody) != string(body) || tagReads.Load() != 2 || comparisons.Load() != 1 {
		t.Fatalf("the cancellation replay changed its answer or verified the tag again: HTTP %d %s (%d reads)",
			replayStatus, replayBody, tagReads.Load())
	}
	requireRemoteTag("after replay")
	cancelled := read("cancelled-last")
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
		len(historical.Launches) != 1 ||
		historical.Launches[0].Number != original.start.Launch || historical.Launches[0].Session != original.start.Session {
		t.Fatalf("the cancelled task lost its original launch history: %+v", historical)
	}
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
	}
	if status, body := register("stale-original", 1, nil, nil); status != http.StatusConflict ||
		!strings.Contains(string(body), "PLAN_REFUSED") {
		t.Fatalf("the stale original edit returned HTTP %d %s", status, body)
	}
	if after := read("after-stale-edit"); !reflect.DeepEqual(after.Plan, cancelled.Plan) ||
		!reflect.DeepEqual(after.Tasks, cancelled.Tasks) || !reflect.DeepEqual(after.Attempts, cancelled.Attempts) {
		t.Fatal("the stale edit changed the empty selection or cancelled history")
	}
	if unwanted := testwait.Holds(2*time.Second, 25*time.Millisecond, func() bool {
		return len(f.workerRuntimes[f.home].launchesFor(issue.Key)) != starts
	}); unwanted {
		t.Fatal("the empty selection started another task")
	}
	closed := f.readClose("close-with-required-check-owed", issue.Key)
	if closed.State != "open" || closed.Disposition != nil || !owedCheck(closed) {
		t.Fatalf("cancelling the last task removed the agreed check or closed the issue: %+v", closed)
	}
	refused := f.closeRequest("verified-close-refused", team, closed, receipt.ID, http.StatusConflict)
	if refused.Outcome != "refused" || refused.Code == nil || *refused.Code != "CLOSE_CHECK_PENDING" {
		t.Fatalf("verified close did not enforce the agreed check after cancellation: %+v", refused)
	}
	t.Logf("Cancelled %s at version %d, retaining original launch %s/%d at tag %s (%s). The issue still owes %s.",
		slot.Key, version, original.start.Attempt, original.start.Launch, tag, head, check)
	f.finish([]composedWorkerStart{original.start}, []report.Receipt{receipt})
}
