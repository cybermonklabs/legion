package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const dispositionRepo = "acme/widgets"

func TestTaskPlanEarlierRunWorkNeedsDisposition(t *testing.T) {
	for _, tc := range []struct {
		name       string
		worked     bool
		cancel     bool
		archiveTip string
		refusal    string
	}{
		{name: "no-work"},
		{name: "archive-alone", worked: true, archiveTip: taskWorkflowHead, refusal: "disposition"},
		{name: "archive-mismatch", worked: true, cancel: true, archiveTip: lifecycleNextHead, refusal: "needs its verified remote archive"},
		{name: "cancel-with-exact-archive", worked: true, cancel: true, archiveTip: taskWorkflowHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), dispositionRepo)
			const both = ":::plan_task{#obsolete}\nImplement the original work.\n:::\n\n:::plan_task{#gate}\nReview the gate.\n:::\n"
			const remaining = ":::plan_task{#gate}\nReview the gate.\n:::\n"
			document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", both, both+"\nLater generation.\n", remaining)
			put := func(id string, generation, version int, tasks []map[string]any, fields map[string]any) *httptest.ResponseRecorder {
				return rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, withFields(map[string]any{
					"source": "owner", "generation": generation, "artifact_id": document, "version": version, "tasks": tasks,
				}, fields))
			}
			workflow := func() workflowstore.TaskWorkflow {
				return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the workflow", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
			}
			obsolete := map[string]any{"id": "obsolete", "role": "implementer", "repository": dispositionRepo, "merges": false}
			gate := map[string]any{"id": "gate", "role": "reviewer"}
			queued := withFields(obsolete, map[string]any{"needs": []string{"gate"}})
			firstTask := queued
			if tc.worked {
				firstTask = obsolete
			}
			first, second, amendment := uuid.NewString(), uuid.NewString(), uuid.NewString()
			wantStatus(t, "select the earlier run", put(first, 1, 1, []map[string]any{firstTask, gate}, nil), http.StatusOK)
			original := taskSlotIn(t, workflow(), "obsolete")
			var attempt string
			var receipt report.Receipt
			if tc.worked {
				team, binding := uuid.NewString(), uuid.NewString()
				attempt = takeDispositionTask(t, rig, original, team)
				worker := rig.worker(t, "session-archived-implementer")
				wantStatus(t, "confirm the earlier implementation", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, map[string]any{
					"team_run": team, "session": worker.Token, "binding_id": binding,
					"repository": dispositionRepo, "revision": taskWorkflowHead, "readiness_revision": rig.launchRevision(t, attempt),
				}), http.StatusOK)
				receipt = decodeBody[report.Receipt](t, wantStatus(t, "report the earlier implementation", rig.submit(t, attempt, binding, worker, report.Facts{
					Summary: "Prepared the implementation", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}",
				}), http.StatusOK))
				if receipt.ID == "" || receipt.Status != report.Accepted {
					t.Fatalf("earlier run report = %+v, want an accepted receipt", receipt)
				}
			}
			wantStatus(t, "select the next generation behind a gate", put(second, 2, 2, []map[string]any{queued, gate}, nil), http.StatusOK)
			before := workflow()
			slot := taskSlotIn(t, before, "obsolete")
			if slot.Ready || slot.LaunchReady || slot.Cancelled || slot.Key != original.Key || slot.Attempt != attempt ||
				slices.ContainsFunc(before.Attempts, func(a workflowstore.TaskAttempt) bool { return a.TaskKey == slot.Key && a.PlanID == second }) {
				t.Fatalf("next generation must keep the same queued task without taking it: %+v", slot)
			}
			if attempt != "" {
				a := taskAttemptIn(t, before, attempt)
				if a.PlanID != first || a.Delivered || a.Report == nil || a.Report.ID != receipt.ID || a.Report.Commit != taskWorkflowHead ||
					a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil || a.LatestLaunch().Placement.Repository != dispositionRepo {
					t.Fatalf("the earlier attempt must retain its unmerged report and repository: %+v", a)
				}
			}
			fields := map[string]any{}
			const reason = "The remaining work supersedes this implementation."
			if tc.cancel {
				fields["cancellations"] = []map[string]string{{"task": "obsolete", "reason": reason}}
			}
			var archive workflowstore.TaskArchive
			if tc.archiveTip != "" {
				const tag = "retained-implementation"
				serveDispositionArchive(t, rig, tag, tc.archiveTip)
				archive = workflowstore.TaskArchive{Task: slot.Key, Repository: dispositionRepo, Tag: tag, Commit: tc.archiveTip}
				fields["archives"] = []workflowstore.TaskArchive{archive}
			}
			eventCount := rig.eventCount(t, rig.issue.Key, model.PlanRecordedEventType)
			answer := put(amendment, 2, 3, []map[string]any{gate}, fields)
			selected, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue.Key)
			if err != nil || selected == nil || selected.Document == nil {
				t.Fatalf("read selected plan after amendment: %+v, %v", selected, err)
			}
			if tc.refusal != "" {
				if answer.Code != http.StatusBadRequest || decodeBody[errorBody](t, answer).Code != apicode.PlanInput.Name() || !strings.Contains(answer.Body.String(), tc.refusal) {
					t.Errorf("remove earlier-run work: HTTP %d %s, want PLAN_INPUT mentioning %q", answer.Code, answer.Body, tc.refusal)
				}
				if selected.ID != second || selected.Generation != 2 || selected.Document.Version != 2 ||
					!reflect.DeepEqual(before, workflow()) || rig.eventCount(t, rig.issue.Key, model.PlanRecordedEventType) != eventCount {
					t.Fatalf("a refused amendment changed the selected version or workflow: selected=%+v", selected)
				}
				return
			}
			wantStatus(t, "select the permitted edit", answer, http.StatusOK)
			if selected.ID != amendment || selected.Generation != 2 || selected.Document.Version != 3 || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "gate" {
				t.Fatalf("selected plan = %+v, want version 3 with the gate only", selected)
			}
			if tc.cancel {
				got := taskSlotIn(t, workflow(), "obsolete")
				if !got.Cancelled || got.Key != slot.Key || got.CancelReason == nil || *got.CancelReason != reason ||
					got.Archive == nil || *got.Archive != archive || got.Attempt != attempt {
					t.Fatalf("cancelled task = %+v, want its original slot, attempt, reason and exact archive", got)
				}
			}
		})
	}
}

func TestTaskPlanTransferPreservesTheOriginalAttempt(t *testing.T) {
	for _, state := range []string{"running", "reported"} {
		t.Run(state, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), dispositionRepo)
			const prior = ":::plan_task{#obsolete}\nImplement the original work.\n:::\n\n:::plan_task{#consumer}\nReview that work.\n:::\n"
			const next = ":::plan_task{#continued}\nContinue the original work.\n:::\n\n:::plan_task{#consumer}\nReview that work.\n:::\n"
			document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", prior, next, next+"\nEdited plan text.\n")
			plan := uuid.NewString()
			selectPlan := func(version int, tasks []map[string]any, fields map[string]any) *httptest.ResponseRecorder {
				return rig.call(t, http.MethodPut, "/plans/"+plan, rig.daemon, withFields(map[string]any{
					"source": "owner", "generation": 1, "artifact_id": document, "version": version, "tasks": tasks,
				}, fields))
			}
			workflow := func() workflowstore.TaskWorkflow {
				return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read the workflow", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
			}
			work := map[string]any{"id": "obsolete", "role": "implementer", "repository": dispositionRepo, "merges": false}
			consumer := map[string]any{"id": "consumer", "role": "reviewer", "needs": []string{"obsolete"}}
			wantStatus(t, "select the original task", selectPlan(1, []map[string]any{work, consumer}, nil), http.StatusOK)
			slot := taskSlotIn(t, workflow(), "obsolete")
			team, binding := uuid.NewString(), uuid.NewString()
			attempt := takeDispositionTask(t, rig, slot, team)
			worker := rig.worker(t, "session-transferred-implementer")
			wantStatus(t, "confirm the original launch", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", rig.daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": binding,
				"repository": dispositionRepo, "revision": taskWorkflowHead, "readiness_revision": rig.launchRevision(t, attempt),
			}), http.StatusOK)
			facts := report.Facts{Summary: "The original work is ready", Commit: taskWorkflowHead, Verdict: "pass", Body: "{}"}
			submit := func() report.Receipt {
				receipt := decodeBody[report.Receipt](t, wantStatus(t, "submit the original bound worker's report", rig.submit(t, attempt, binding, worker, facts), http.StatusOK))
				if receipt.ID == "" || receipt.Status != report.Accepted || receipt.Run != attempt {
					t.Fatalf("the original launch's report = %+v, want an accepted receipt for %s", receipt, attempt)
				}
				return receipt
			}
			var receipt report.Receipt
			if state == "reported" {
				receipt = submit()
			}
			before := workflow()
			original := taskAttemptIn(t, before, attempt)
			if state == "reported" && !original.PassStands || state == "running" && !taskSlotIn(t, before, "obsolete").LaunchReady {
				t.Fatalf("the original %s attempt did not have its expected standing or launch authority: %+v", state, original)
			}
			continued := withFields(work, map[string]any{"id": "continued"})
			consumer = withFields(consumer, map[string]any{"needs": []string{"continued"}})
			tasks := []map[string]any{continued, consumer}
			transfer := func(target string) map[string]any {
				return map[string]any{"transfers": []map[string]string{{"task": "obsolete", "binding": target}}}
			}
			bad := wantStatus(t, "refuse to assign the old work to an existing task", selectPlan(2, tasks, transfer("consumer")), http.StatusBadRequest)
			if decodeBody[errorBody](t, bad).Code != apicode.PlanInput.Name() || !reflect.DeepEqual(before, workflow()) {
				t.Fatalf("the refused transfer changed workflow state: %s", bad.Body)
			}
			changed := []map[string]any{withFields(continued, map[string]any{"repository": "acme/other"}), consumer}
			bad = wantStatus(t, "refuse to attach the old evidence to a changed implementation", selectPlan(2, changed, transfer("continued")), http.StatusBadRequest)
			if decodeBody[errorBody](t, bad).Code != apicode.PlanInput.Name() || !strings.Contains(bad.Body.String(), "original execution definition") ||
				!reflect.DeepEqual(before, workflow()) {
				t.Fatalf("the definition-changing transfer was not refused atomically: %s", bad.Body)
			}
			accepted := wantStatus(t, "transfer the original work to the new binding", selectPlan(2, tasks, transfer("continued")), http.StatusOK)
			if latest := decodeBody[model.PlanRecord](t, accepted); latest.Version == nil || *latest.Version != 2 || latest.Tasks[0].ID != "continued" {
				t.Fatalf("transfer selected %+v, want version 2 with continued", latest)
			}
			after := workflow()
			moved := taskSlotIn(t, after, "continued")
			movedAttempt := taskAttemptIn(t, after, attempt)
			if moved.Key != slot.Key || moved.Attempt != attempt || moved.Cancelled || !reflect.DeepEqual(original, movedAttempt) ||
				slices.ContainsFunc(after.Tasks, func(s workflowstore.TaskSlot) bool { return s.ID == "obsolete" }) {
				t.Fatalf("transfer lost or copied the original slot and attempt: slot=%+v, before=%+v, after=%+v", moved, original, movedAttempt)
			}
			if state == "running" {
				if !moved.LaunchReady {
					t.Fatalf("the original %s launch lost eligibility after a binding edit", attempt)
				}
				path := "/runs/" + attempt + "/launches/1?task=" + url.QueryEscape(slot.Key)
				wantStatus(t, "read the original launch through its stable key", rig.call(t, http.MethodGet, path, worker, nil), http.StatusOK)
				receipt = submit()
			}
			if got := submit(); !reflect.DeepEqual(receipt, got) {
				t.Fatalf("report replay = %+v, want the original %+v", got, receipt)
			}
			if replay := wantStatus(t, "replay the transfer", selectPlan(2, tasks, transfer("continued")), http.StatusOK); replay.Body.String() != accepted.Body.String() {
				t.Fatalf("transfer replay = %s, want %s", replay.Body, accepted.Body)
			}
			wantStatus(t, "edit the new binding without another transfer", selectPlan(3, tasks, nil), http.StatusOK)
			edited := workflow()
			if newSlot, kept := taskSlotIn(t, edited, "continued"), taskAttemptIn(t, edited, attempt); newSlot.Key != slot.Key ||
				kept.Report == nil || kept.Report.ID != receipt.ID || kept.Report.Commit != taskWorkflowHead || !kept.PassStands {
				t.Fatalf("the new binding lost the original evidence after a text edit: slot=%+v attempt=%+v", newSlot, kept)
			}
			consumerAttempt := takeDispositionTask(t, rig, taskSlotIn(t, edited, "consumer"), team)
			if inputs := taskAttemptIn(t, workflow(), consumerAttempt).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: attempt}}) {
				t.Fatalf("the consumer took inputs %+v, want the original attempt %s", inputs, attempt)
			}
		})
	}
}

func takeDispositionTask(t *testing.T, rig taskWorkflowRig, slot workflowstore.TaskSlot, team string) string {
	t.Helper()
	response := wantStatus(t, "take the selected task by its stable key", rig.call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take",
		rig.daemon, takeTaskBody(team, uuid.NewString(), slot.ReadinessRevision)), http.StatusOK)
	grant := decodeBody[taskTakeResult](t, response)
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("take %s = %+v, want an attempt for team %s", slot.Key, grant, team)
	}
	return grant.Attempt
}

func serveDispositionArchive(t *testing.T, rig taskWorkflowRig, tag, tip string) {
	t.Helper()
	const archiveFixtureCredential = "example-disposition-archive-fixture"
	rig.github.answer(http.MethodGet, "/repos/"+dispositionRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read"}}`)
	})
	rig.github.answer(http.MethodGet, "/repos/"+dispositionRepo, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":170,"full_name":%q}`, dispositionRepo)
	})
	rig.github.answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"},"repository_selection":"selected","repositories":[{"id":170,"full_name":%q}]}`,
			archiveFixtureCredential, time.Now().Add(time.Hour).Format(time.RFC3339), dispositionRepo)
	})
	rig.github.answer(http.MethodGet, "/repos/"+dispositionRepo+"/git/ref/tags/"+tag, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+archiveFixtureCredential {
			t.Error("the archive read did not use the repository installation token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"ref":%q,"object":{"type":"commit","sha":%q}}`, "refs/tags/"+tag, tip)
	})
}
