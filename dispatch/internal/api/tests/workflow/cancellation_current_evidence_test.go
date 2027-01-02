//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func TestLastTaskCancellationChecksTheCurrentProviderHeadBeforeAnyReport(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, number = apitest.DispositionRepo, 73
	const oldTag, currentTag = "cancelled-before-push", "cancelled-current-push"
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	firstHead := origin.Commit(t, work, origin.SHA("main"), "First pushed revision", map[string]string{"work": "first\n"})
	currentHead := origin.Commit(t, work, firstHead, "Second pushed revision", map[string]string{"work": "second\n"})
	const ref = "refs/heads/cancel-work"
	origin.Git(t, work, "push", "origin", firstHead+":"+ref, firstHead+":refs/tags/"+oldTag)
	rig.ServeTaskPullIdentity(repo, number)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	apitest.WriteHead(t, rig.Database, repo, number, firstHead, "open", rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
	const task = ":::plan_task{#work role=\"implementer\"}\nComplete the open pull request.\n:::\n"
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", task, "The work has been retired.\n")
	path := "/plans/" + uuid.NewString()
	apitest.WantStatus(t, "select an implementation bound before its first report", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": number, "merges": false}},
	}), http.StatusOK)
	before := readTaskWorkflowOf(t, rig)
	slot := apitest.TaskSlotIn(t, *before, "work")
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	persisted, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, number, repositoryID, pullID)
	if err != nil || persisted.Head != firstHead || persisted.Issue != rig.Issue.Key || persisted.Branch == "" ||
		persisted.RepositoryID != repositoryID || persisted.PullRequestID != pullID || slot.Attempt != "" || len(before.Attempts) != 0 {
		t.Fatalf("need the original bound pull at its first head and no attempt: %+v, %+v (%v)", persisted, slot, err)
	}
	origin.Git(t, work, "push", "origin", currentHead+":"+ref, currentHead+":refs/tags/"+currentTag)
	for remoteRef, sha := range map[string]string{ref: currentHead, "refs/tags/" + oldTag: firstHead, "refs/tags/" + currentTag: currentHead} {
		if got := origin.Git(t, work, "ls-remote", "--exit-code", "--refs", "origin", remoteRef); got != sha+"\t"+remoteRef {
			t.Fatalf("remote %s = %q, want %s", remoteRef, got, sha)
		}
	}
	if base := origin.Git(t, work, "merge-base", currentHead, firstHead); firstHead == currentHead || base != firstHead {
		t.Fatalf("the old archive unexpectedly reaches the second head: old %s, current %s, base %s", firstHead, currentHead, base)
	}
	oldReads := serveTaskArchiveTag(t, rig, repo, oldTag, firstHead)
	newReads := serveTaskArchiveTag(t, rig, repo, currentTag, currentHead)
	var providerReads atomic.Int32
	var providerPull atomic.Int64
	providerPull.Store(pullID)
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
		providerReads.Add(1)
		repository := map[string]any{"id": repositoryID, "full_name": repo}
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"id": providerPull.Load(), "number": number, "state": "open", "updated_at": time.Now().UTC().Format(time.RFC3339),
			"title": rig.Issue.Key + " work", "user": map[string]any{"login": "alice"},
			"base": map[string]any{"ref": "main", "repo": repository},
			"head": map[string]any{"sha": currentHead, "ref": persisted.Branch, "repo": repository},
		})
	})
	for _, comparison := range []struct{ left, right string }{{currentHead, firstHead}, {firstHead, currentHead}} {
		rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+comparison.left+"..."+comparison.right, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, firstHead)
		})
	}
	request := func(tag, head string) map[string]any {
		return map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
			"cancellations": []map[string]string{{"task": "work", "reason": "Keep the latest pushed work before retiring the task."}},
			"archives":      []workflowstore.TaskArchive{{Task: slot.Key, Repository: repo, Tag: tag, Commit: head}},
		}
	}
	old := request(oldTag, firstHead)
	answer := rig.Call(t, http.MethodPut, path, rig.Daemon, old)
	if answer.Code != http.StatusBadRequest {
		t.Fatalf("the old-only archive selected a cancellation at HTTP %d while Dispatch held %s, GitHub held %s, and no worker had reported: %s (provider reads %d, tag reads %d)",
			answer.Code, firstHead, currentHead, answer.Body, providerReads.Load(), oldReads.Load())
	}
	code, detail := testserver.RefusalOf(t, answer)
	if code != apicode.PlanInput.Name() || !strings.Contains(detail, currentHead) || providerReads.Load() < 1 || oldReads.Load() != 1 {
		t.Fatalf("the old tag must be refused for the newly pushed head: %s %q, pull reads %d, tag reads %d",
			code, detail, providerReads.Load(), oldReads.Load())
	}
	unchanged := readTaskWorkflowOf(t, rig)
	if !reflect.DeepEqual(before.Plan, unchanged.Plan) || !reflect.DeepEqual(before.Tasks, unchanged.Tasks) || len(unchanged.Attempts) != 0 {
		t.Fatalf("the refused stale archive changed plan or custody: %+v", unchanged)
	}
	valid := request(currentTag, currentHead)
	providerPull.Store(pullID + 1)
	replacement := rig.Call(t, http.MethodPut, path, rig.Daemon, valid)
	apitest.RequireRefused(t, replacement, http.StatusBadRequest, apicode.PlanInput.Name())
	preserved := readTaskWorkflowOf(t, rig)
	if !reflect.DeepEqual(before.Plan, preserved.Plan) || !reflect.DeepEqual(before.Tasks, preserved.Tasks) || len(preserved.Attempts) != 0 {
		t.Fatalf("the replacement provider pull changed selected plan or custody: %+v", preserved)
	}
	providerPull.Store(pullID)
	tagReads := newReads.Load()
	first := apitest.WantStatus(t, "retire the task with the current head archived", rig.Call(t, http.MethodPut, path, rig.Daemon, valid), http.StatusOK).Body.String()
	remoteReads := providerReads.Load()
	replay := apitest.WantStatus(t, "replay the accepted cancellation", rig.Call(t, http.MethodPut, path, rig.Daemon, valid), http.StatusOK).Body.String()
	kept := apitest.TaskSlotIn(t, *readTaskWorkflowOf(t, rig), "work")
	if first != replay || providerReads.Load() != remoteReads || newReads.Load() != tagReads+1 || !kept.Cancelled || kept.Attempt != "" ||
		kept.Archive == nil || kept.Archive.Commit != currentHead || kept.Archive.Tag != currentTag {
		t.Fatalf("the current provider head or exact replay changed: first %s, replay %s, slot %+v, pull reads %d to %d, tag reads %d",
			first, replay, kept, remoteReads, providerReads.Load(), newReads.Load())
	}
}

func TestLastTaskCancellationRequiresRemovalFromTheSelectedDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const task = ":::plan_task{#obsolete role=\"implementer\"}\nImplement the obsolete check.\n:::\n"
	doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", task,
		task+"\nClarify why this check is relevant.\n", "The obsolete check is no longer needed.\n")
	path := "/plans/" + uuid.NewString()
	apitest.WantStatus(t, "select the initial authored task", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "obsolete", "role": "implementer", "merges": false}},
	}), http.StatusOK)
	before := readTaskWorkflowOf(t, rig)
	request := func(version int) map[string]any {
		return map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc, "version": version, "tasks": []any{},
			"cancellations": []map[string]string{{"task": "obsolete", "reason": "Retire the obsolete check."}},
		}
	}
	answer := rig.Call(t, http.MethodPut, path, rig.Daemon, request(2))
	if answer.Code != http.StatusBadRequest {
		t.Fatalf("the text-only document still contains obsolete but selected an empty plan at HTTP %d: %s", answer.Code, answer.Body)
	}
	apitest.RequireRefused(t, answer, http.StatusBadRequest, apicode.PlanInput.Name())
	after := readTaskWorkflowOf(t, rig)
	if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) ||
		!reflect.DeepEqual(before.Attempts, after.Attempts) {
		t.Fatalf("the refused text-only amendment changed selected plan or custody: %+v", after)
	}
	valid := request(3)
	first := apitest.WantStatus(t, "select the version that removes the authored task", rig.Call(t, http.MethodPut, path, rig.Daemon, valid), http.StatusOK)
	body := first.Body.String()
	selected := apitest.DecodeBody[model.PlanRecord](t, first)
	if selected.ArtifactID == nil || *selected.ArtifactID != doc || selected.Version == nil || *selected.Version != 3 ||
		selected.Tasks == nil || len(selected.Tasks) != 0 {
		t.Fatalf("the authored removal must select that empty version: %+v", selected)
	}
	replay := apitest.WantStatus(t, "replay the authored removal", rig.Call(t, http.MethodPut, path, rig.Daemon, valid), http.StatusOK)
	if replay.Body.String() != body {
		t.Fatalf("the same authored removal returned different bytes: first %s, replay %s", body, replay.Body)
	}
}
