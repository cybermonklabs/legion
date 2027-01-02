//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestLastTaskCancellationRetainsBothObservedPullHeads(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"older", "diverged"} {
		t.Run(scenario, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			const repo, number = apitest.DispositionRepo, 73
			const partialTag, retainedTag = "provider-head-only", "both-observed-heads"
			origin := mergewindowtest.NewOrigin(t)
			work := origin.Clone(t)
			base := origin.SHA("main")
			provider := origin.Commit(t, work, base, "An earlier pushed revision", map[string]string{"old.txt": "first\n"})
			recorded := origin.Commit(t, work, provider, "Unmerged work recorded by Dispatch", map[string]string{"work.txt": "retain\n"})
			if scenario == "diverged" {
				provider = origin.Commit(t, work, base, "Provider head after a force push", map[string]string{"new.txt": "different\n"})
			}
			common := origin.Git(t, work, "merge-base", provider, recorded)
			if recorded == provider || common == recorded || (scenario == "older" && common != provider) || (scenario == "diverged" && common != base) {
				t.Fatalf("the provider-only tag must omit recorded work: recorded %s provider %s common %s", recorded, provider, common)
			}
			retained := recorded
			if scenario == "diverged" {
				tree := origin.Git(t, work, "rev-parse", recorded+"^{tree}")
				retained = origin.Git(t, work, "commit-tree", tree, "-p", recorded, "-p", provider, "-m", "Archive both histories")
			}
			const branch = "refs/heads/cancellation-work"
			origin.Git(t, work, "push", "origin", provider+":"+branch, provider+":refs/tags/"+partialTag, retained+":refs/tags/"+retainedTag)
			for ref, want := range map[string]string{branch: provider, "refs/tags/" + partialTag: provider, "refs/tags/" + retainedTag: retained} {
				if got := origin.Git(t, work, "ls-remote", "--exit-code", "--refs", "origin", ref); got != want+"\t"+ref {
					t.Fatalf("remote %s = %q, want %s", ref, got, want)
				}
			}
			for _, revision := range []string{recorded, provider} {
				if got := origin.Git(t, work, "merge-base", revision, retained); got != revision {
					t.Fatalf("the retained tag at %s does not reach %s: %s", retained, revision, got)
				}
			}

			rig.ServeTaskPullIdentity(repo, number)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			apitest.WriteHead(t, rig.Database, repo, number, recorded, "open", rig.Issue.Key)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
			const task = ":::plan_task{#work role=\"implementer\"}\nComplete the owned pull request.\n:::\n"
			doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", task, "Retire the unfinished task.\n")
			path := "/plans/" + uuid.NewString()
			apitest.WantStatus(t, "select the task before its first report", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": number, "merges": false}},
			}), http.StatusOK)
			before := readTaskWorkflowOf(t, rig)
			slot := apitest.TaskSlotIn(t, *before, "work")
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			stored, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, number, repositoryID, pullID)
			if err != nil || stored.Head != recorded || stored.Issue != rig.Issue.Key || stored.Branch == "" || slot.Attempt != "" || len(before.Attempts) != 0 {
				t.Fatalf("need a bound recorded head and no report: head %+v, slot %+v (%v)", stored, slot, err)
			}
			partialReads := serveTaskArchiveTag(t, rig, repo, partialTag, provider)
			retainedReads := serveTaskArchiveTag(t, rig, repo, retainedTag, retained)
			var providerReads atomic.Int32
			rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
				providerReads.Add(1)
				repository := map[string]any{"id": repositoryID, "full_name": repo}
				core.WriteJSON(w, http.StatusOK, map[string]any{
					"id": pullID, "number": number, "state": "open", "updated_at": time.Now().UTC().Format(time.RFC3339),
					"title": rig.Issue.Key + " unfinished work", "user": map[string]any{"login": "alice"},
					"base": map[string]any{"ref": "main", "repo": repository},
					"head": map[string]any{"sha": provider, "ref": stored.Branch, "repo": repository},
				})
			})
			for _, pair := range [][2]string{{recorded, provider}, {recorded, retained}, {provider, retained}} {
				comparison := origin.Git(t, work, "merge-base", pair[0], pair[1])
				rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+pair[0]+"..."+pair[1], func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, comparison)
				})
			}
			apply := func(tag string) map[string]any {
				return map[string]any{
					"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
					"cancellations": []report.PlanTaskCancellation{{Task: "work", Reason: "Preserve both observed revisions before cancelling."}},
					"archives":      []workflowstore.TaskArchive{{Task: slot.Key, Repository: repo, Tag: tag, Commit: provider}},
				}
			}
			wrong := rig.Call(t, http.MethodPut, path, rig.Daemon, apply(partialTag))
			if providerReads.Load() == 0 || partialReads.Load() != 1 {
				t.Fatalf("the cancellation must verify the bound pull and provider-only tag: HTTP %d, pull reads %d, tag reads %d", wrong.Code, providerReads.Load(), partialReads.Load())
			}
			if wrong.Code == http.StatusOK {
				t.Fatalf("cancellation lost the recorded revision %s while the provider served %s: HTTP %d %s", recorded, provider, wrong.Code, wrong.Body)
			}
			apitest.RequireRefused(t, wrong, http.StatusBadRequest, apicode.PlanInput.Name())
			after := readTaskWorkflowOf(t, rig)
			if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) || !reflect.DeepEqual(before.Attempts, after.Attempts) {
				t.Fatalf("the refused archive changed the selection, task or custody: %+v", after)
			}

			valid := apply(retainedTag)
			answer := apitest.WantStatus(t, "cancel with both heads retained", rig.Call(t, http.MethodPut, path, rig.Daemon, valid), http.StatusOK)
			reads := providerReads.Load()
			replay := apitest.WantStatus(t, "replay cancellation", rig.Call(t, http.MethodPut, path, rig.Daemon, valid), http.StatusOK)
			kept := apitest.TaskSlotIn(t, *readTaskWorkflowOf(t, rig), "work")
			if answer.Body.String() != replay.Body.String() || providerReads.Load() != reads || retainedReads.Load() != 1 ||
				!kept.Cancelled || kept.Archive == nil || kept.Archive.Tag != retainedTag || kept.Archive.Commit != provider || kept.Key != slot.Key {
				t.Fatalf("the accepted cancellation or exact replay did not preserve its archive: %+v (pull reads %d to %d, tag reads %d)", kept, reads, providerReads.Load(), retainedReads.Load())
			}
		})
	}
}
