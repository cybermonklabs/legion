//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestCancellationWaitsForAnInFlightBoundPullObservation(t *testing.T) {
	t.Parallel()
	const (
		repo       = apitest.DispositionRepo
		number     = 73
		recorded   = apitest.HeadCommit
		archived   = apitest.NewHeadCommit
		unarchived = apitest.NearHeadCommit
		tag        = "keep-the-known-revisions"
	)
	for _, tc := range []struct{ name, repository string }{
		{"same_name", repo},
		{"first_observation_under_a_new_name", "acme/renamed-disposition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeTaskPullIdentity(repo, number)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			apitest.WriteHead(t, rig.Database, repo, number, recorded, "open", rig.Issue.Key)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
			const task = ":::plan_task{#work role=\"implementer\"}\nComplete the open pull request.\n:::\n"
			doc := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", task, "The work has been retired.\n")
			path := "/plans/" + uuid.NewString()
			apitest.WantStatus(t, "select the authored task with its original pull binding", rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "implementer", "repository": repo, "pull_request": number, "merges": false}},
			}), http.StatusOK)
			before := readTaskWorkflowOf(t, rig)
			slot := apitest.TaskSlotIn(t, *before, "work")
			if slot.Cancelled || slot.Attempt != "" || len(before.Attempts) != 0 {
				t.Fatalf("expected the original unstarted task slot, got %+v with %d attempts", slot, len(before.Attempts))
			}
			repositoryID, pullID := apitest.TestPullIDs(repo, number)
			old, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, number, repositoryID, pullID)
			if err != nil || old.Head != recorded || old.Repository != repo || old.Issue != rig.Issue.Key || old.Branch == "" || old.EventAt == nil {
				t.Fatalf("read original bound observation: %+v (%v)", old, err)
			}
			if tc.repository != repo {
				alias, err := workflowstore.ReadTaskPullHead(t.Context(), rig.Database.Pool, tc.repository, number)
				if err != nil || alias.Head != "" {
					t.Fatalf("the renamed pull already had an observation: %+v (%v)", alias, err)
				}
			}
			var providerReads, comparisons atomic.Int32
			tagReads := serveTaskArchiveTag(t, rig, repo, tag, archived)
			observedAt := old.EventAt.Add(time.Second)
			rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
				providerReads.Add(1)
				repository := map[string]any{"id": repositoryID, "full_name": repo}
				core.WriteJSON(w, http.StatusOK, map[string]any{
					"id": pullID, "number": number, "state": "open", "updated_at": observedAt.Format(time.RFC3339),
					"user": map[string]any{"login": "alice"},
					"base": map[string]any{"ref": "main", "repo": repository},
					"head": map[string]any{"sha": archived, "ref": old.Branch, "repo": repository},
				})
			})
			rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+recorded+"..."+archived, func(w http.ResponseWriter, _ *http.Request) {
				comparisons.Add(1)
				fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, recorded)
			})
			writer, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(t.Context())
			observed := delivery.PullRequestHead{
				Repo: tc.repository, Number: number, PullRepositoryID: repositoryID, PullRequestID: pullID,
				HeadSHA: unarchived, HeadRef: old.Branch, VerifiedHeadRepository: tc.repository, BaseRef: "main",
				State: "open", EventAt: &observedAt, PullRequestAuthor: "alice",
			}
			if _, err := delivery.RecordObservedTaskPullHead(t.Context(), writer, rig.Served.Deps.Events, observed); err != nil {
				t.Fatalf("take the real writer path for the third revision: %v", err)
			}
			if _, err := delivery.RecordTaskPullAttribution(t.Context(), writer, nil, tc.repository, number, rig.Issue.Key, nil); err != nil {
				t.Fatalf("keep the in-flight observation attributed to its issue: %v", err)
			}
			inside, err := workflowstore.ReadTaskPullHeadByID(t.Context(), writer, repo, number, repositoryID, pullID)
			if err != nil || inside.Head != unarchived || inside.Repository != tc.repository || inside.Issue != rig.Issue.Key ||
				inside.State != "open" || inside.Ambiguous || inside.InRepository == nil || !*inside.InRepository {
				t.Fatalf("the real writer must have staged the third revision: %+v (%v)", inside, err)
			}
			outside, err := workflowstore.ReadTaskPullHeadByID(t.Context(), rig.Database.Pool, repo, number, repositoryID, pullID)
			if err != nil || outside.Head != recorded || outside.Repository != repo {
				t.Fatalf("the third revision became externally visible before commit: %+v (%v)", outside, err)
			}
			request := rig.RequestFor(t, http.MethodPut, path, rig.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc, "version": 2, "tasks": []any{},
				"cancellations": []map[string]string{{"task": "work", "reason": "Retire this work after keeping the pull."}},
				"archives":      []workflowstore.TaskArchive{{Task: slot.Key, Repository: repo, Tag: tag, Commit: archived}},
			})
			var pid int32
			if err := writer.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- rig.Serve(request) }()
			statement := testwait.Until(t, "the cancellation to wait behind the in-flight pull writer", func() (string, bool) {
				select {
				case early := <-answer:
					t.Fatalf("cancellation returned HTTP %d before the in-flight pull writer committed (tag reads %d, provider reads %d, comparisons %d): %s",
						early.Code, tagReads.Load(), providerReads.Load(), comparisons.Load(), early.Body.String())
				default:
				}
				var blocked string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(min(query), '') from pg_stat_activity
					where datname = current_database() and $1::integer = any(pg_blocking_pids(pid))`, pid).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				return blocked, blocked != ""
			})
			t.Logf("cancellation waited on backend %d in %s", pid, statement)
			if tagReads.Load() != 1 || providerReads.Load() != 1 || comparisons.Load() != 1 {
				t.Fatalf("the waiting cancellation must have verified the earlier tag and both known revisions: %d tag reads, %d provider reads, %d comparisons",
					tagReads.Load(), providerReads.Load(), comparisons.Load())
			}
			if err := writer.Commit(t.Context()); err != nil {
				t.Fatalf("commit the observation of the unarchived third revision: %v", err)
			}
			refused := testwait.Receive(t, "the refusal once the third revision is visible", answer)
			apitest.RequireRefused(t, refused, http.StatusBadRequest, apicode.PlanInput.Name())
			if _, detail := testserver.RefusalOf(t, refused); !strings.Contains(detail, unarchived) {
				t.Fatalf("the archive refusal did not identify the newly observed revision %s: %s", unarchived, detail)
			}
			after := readTaskWorkflowOf(t, rig)
			if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) || len(after.Attempts) != 0 {
				t.Fatalf("the stale archive changed the selected plan or task custody: %+v", after)
			}
		})
	}
}
