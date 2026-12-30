package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// R16 and v-work-disposition: the owner cancels a running implementation
// before its worker reports. Dispatch verifies the archival tag, then records
// it on the original slot only when it names the repository of the attempt's
// confirmed launch. The original slot, attempt and launch keep their identity,
// and a replay of the same cancellation changes nothing.
func TestRunningTaskCancellationRetainsVerifiedArchiveBeforeReport(t *testing.T) {
	t.Parallel()
	const otherRepo = "acme/other"
	for _, tc := range []struct {
		name, repo, refusal string
		placementOnly       bool
		unrelatedTask       bool
		wrongTag            bool
		withoutArchive      bool
	}{
		{name: "verified", repo: dispositionRepo},
		{name: "no-archive-submitted", repo: dispositionRepo, withoutArchive: true},
		{name: "wrong-repository", repo: otherRepo, refusal: "does not match the confirmed launch repository"},
		{name: "no-worker-bound", repo: dispositionRepo, placementOnly: true, refusal: "has no confirmed producing launch"},
		{name: "unrelated-task", repo: dispositionRepo, unrelatedTask: true, refusal: "does not name a task this plan removes"},
		{name: "wrong-tag", repo: dispositionRepo, wrongTag: true, refusal: "does not reach task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), otherRepo)
			const gate = ":::plan_task{#gate}\nReview the remaining work.\n:::\n"
			const mayCancel = ":::plan_task{#obsolete}\nOriginal implementation.\n:::\n\n" + gate
			document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", mayCancel, gate)
			plan := "/plans/" + uuid.NewString()
			kept := map[string]any{"id": "gate", "role": "reviewer"}
			original := map[string]any{"id": "obsolete", "role": "implementer", "merges": false}
			wantStatus(t, "select the plan with the original task", rig.call(t, http.MethodPut, plan, rig.daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 1, "tasks": []map[string]any{original, kept},
			}), http.StatusOK)
			read := func() workflowstore.TaskWorkflow {
				t.Helper()
				return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the workflow",
					rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
			}
			task := taskSlotIn(t, read(), "obsolete")
			team := uuid.NewString()
			attempt := takeDispositionTask(t, rig, task, team)
			launch := report.Binding{TeamRun: team, BindingID: uuid.NewString(),
				Repository: dispositionRepo, Revision: taskWorkflowHead, ReadinessRevision: rig.launchRevision(t, attempt)}
			if !tc.placementOnly {
				launch.Session = rig.worker(t, "session-running-implementation-before-report").Token
			}
			wantStatus(t, "confirm placement for the original attempt", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, launch), http.StatusOK)
			before := read()
			active := taskAttemptIn(t, before, attempt)
			if l := active.LatestLaunch(); !active.Current || active.Report != nil || l == nil || l.Session != launch.Session ||
				l.Placement == nil || l.Placement.Repository != dispositionRepo || l.Placement.Revision != taskWorkflowHead {
				t.Fatalf("test needs the original unreported launch in %s: %+v", dispositionRepo, active)
			}
			const tag = "legion-cancelled/17a0e8ee92d9485b8a47abe19f441c21/" + lifecycleNextHead
			tip := lifecycleNextHead
			var comparisons atomic.Int32
			if tc.wrongTag {
				tip = taskWorkflowHead
				rig.github.answer(http.MethodGet, "/repos/"+tc.repo+"/compare/"+lifecycleNextHead+"..."+tip, func(w http.ResponseWriter, _ *http.Request) {
					comparisons.Add(1)
					fmt.Fprintf(w, `{"merge_base_commit":{"sha":%q}}`, taskWorkflowHead)
				})
			}
			reads := serveTaskArchiveTag(t, rig, tc.repo, tag, tip)
			archive := workflowstore.TaskArchive{Task: task.Key, Repository: tc.repo, Tag: tag, Commit: lifecycleNextHead}
			if tc.unrelatedTask {
				archive.Task = taskSlotIn(t, before, "gate").Key
			}
			const reason = "Stop the obsolete implementation without losing its pushed changes."
			input := map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": 2,
				"tasks":         []map[string]any{kept},
				"cancellations": []map[string]string{{"task": "obsolete", "reason": reason}},
			}
			var wantArchive *workflowstore.TaskArchive
			if !tc.withoutArchive {
				input["archives"] = []workflowstore.TaskArchive{archive}
				wantArchive = &archive
			}
			answer := rig.call(t, http.MethodPut, plan, rig.daemon, input)
			if (reads.Load() > 0) != !tc.withoutArchive {
				t.Fatalf("Dispatch made %d remote tag reads, archive submitted: %t", reads.Load(), !tc.withoutArchive)
			}
			if tc.wrongTag && comparisons.Load() == 0 {
				t.Fatal("Dispatch did not compare the retained revision with the remote tag")
			}
			after := read()
			if tc.refusal != "" {
				wantStatus(t, "refuse the submitted archive", answer, http.StatusBadRequest)
				if code, text := refusalOf(t, answer); code != apicode.PlanInput.Name() || !strings.Contains(text, tc.refusal) {
					t.Fatalf("archive refusal = %s %q, want PlanInput with %q", code, text, tc.refusal)
				}
				selected, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue.Key)
				if err != nil || selected == nil || selected.Document == nil || selected.Document.Version != 1 || !reflect.DeepEqual(before, after) {
					t.Fatalf("refusal changed the selected plan or workflow: selected=%+v, err=%v", selected, err)
				}
				return
			}
			first := wantStatus(t, "cancel the original task", answer, http.StatusOK).Body.String()
			selected := decodeBody[model.PlanRecord](t, answer)
			if selected.Version == nil || *selected.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "gate" {
				t.Fatalf("selected plan = %+v, want version 2 with only the gate", selected)
			}
			tagReads := reads.Load()
			for _, label := range []string{"cancel the original task", "replay the same cancellation"} {
				if label != "cancel the original task" {
					again := wantStatus(t, label, rig.call(t, http.MethodPut, plan, rig.daemon, input), http.StatusOK).Body.String()
					if again != first || reads.Load() != tagReads {
						t.Fatalf("%s answered %s after %d more tag reads, want the original answer %s and no read",
							label, again, reads.Load()-tagReads, first)
					}
					after = read()
				}
				cancelled := taskSlotIn(t, after, "obsolete")
				if !cancelled.Cancelled || cancelled.Key != task.Key || cancelled.Attempt != attempt || cancelled.CancelReason == nil || *cancelled.CancelReason != reason {
					t.Fatalf("%s: cancelled task lost its original identity or reason: %+v", label, cancelled)
				}
				if !reflect.DeepEqual(cancelled.Archive, wantArchive) {
					t.Fatalf("%s: cancelled running task recorded archive %+v, want %+v", label, cancelled.Archive, wantArchive)
				}
				// The stored row, not only the snapshot, holds the archive of the original slot.
				var stored *workflowstore.TaskArchive
				var storedAttempt string
				var storedCancelled bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select archive, coalesce(attempt::text, ''), cancelled from workflow_task_slots
					where issue_key = $1 and task_key = $2`, rig.issue.Key, task.Key).Scan(&stored, &storedAttempt, &storedCancelled); err != nil ||
					!reflect.DeepEqual(stored, wantArchive) || storedAttempt != attempt || !storedCancelled {
					t.Fatalf("%s: slot row of %s holds archive %+v, attempt %q, cancelled %t; want %+v, %q, true (%v)",
						label, task.Key, stored, storedAttempt, storedCancelled, wantArchive, attempt, err)
				}
				a := taskAttemptIn(t, after, attempt)
				if a.Current || a.Report != nil || a.PassStands || a.Delivered || len(after.Attempts) != len(before.Attempts) {
					t.Fatalf("%s: cancellation replaced the original attempt or created result evidence: %+v", label, a)
				}
				// The archive names the repository of the exact launch it retains.
				l := a.LatestLaunch()
				if len(a.Launches) != 1 || l == nil || l.Number != 1 || l.Session != launch.Session || l.Placement == nil ||
					l.Placement.Repository != dispositionRepo || l.Placement.Revision != taskWorkflowHead ||
					wantArchive != nil && !strings.EqualFold(wantArchive.Repository, l.Placement.Repository) {
					t.Fatalf("%s: the archived launch lost its identity: %+v, archive %+v", label, a.Launches, wantArchive)
				}
			}
		})
	}
}

// serveTaskArchiveTag answers the remote tag read that verifies a task archive
// in repository, and counts the authorized tag reads.
func serveTaskArchiveTag(t *testing.T, rig taskWorkflowRig, repository, tag, tip string) *atomic.Int32 {
	t.Helper()
	const credential = "example-task-archive-tag-fixture"
	rig.github.answer(http.MethodGet, "/repos/"+repository+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read"}}`)
	})
	rig.github.answer(http.MethodGet, "/repos/"+repository, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":170,"full_name":%q}`, repository)
	})
	rig.github.answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"},"repository_selection":"selected","repositories":[{"id":170,"full_name":%q}]}`,
			credential, time.Now().Add(time.Hour).Format(time.RFC3339), repository)
	})
	reads := new(atomic.Int32)
	rig.github.answer(http.MethodGet, "/repos/"+repository+"/git/ref/tags/"+tag, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("the archive read did not use the repository installation token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reads.Add(1)
		fmt.Fprintf(w, `{"ref":%q,"object":{"type":"commit","sha":%q}}`, "refs/tags/"+tag, tip)
	})
	return reads
}
