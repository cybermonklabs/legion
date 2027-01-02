//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func TestTaskPlanEarlierRunWorkNeedsDisposition(t *testing.T) {
	for _, tc := range []struct {
		name       string
		worked     bool
		cancel     bool
		archiveTip string
		refusal    string
	}{
		{name: "no-work"},
		{name: "archive-alone", worked: true, archiveTip: apitest.TaskWorkflowHead, refusal: "disposition"},
		{name: "archive-mismatch", worked: true, cancel: true, archiveTip: apitest.LifecycleNextHead, refusal: "needs its verified remote archive"},
		{name: "cancel-with-exact-archive", worked: true, cancel: true, archiveTip: apitest.TaskWorkflowHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(apitest.DispositionRepo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.DispositionRepo)
			const both = ":::plan_task{#obsolete}\nImplement the original work.\n:::\n\n:::plan_task{#gate}\nReview the gate.\n:::\n"
			const remaining = ":::plan_task{#gate}\nReview the gate.\n:::\n"
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", both, both+"\nLater generation.\n", remaining)
			put := func(id string, generation, version int, tasks []map[string]any, fields map[string]any) *httptest.ResponseRecorder {
				return rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, apitest.WithFields(map[string]any{
					"source": "owner", "generation": generation, "artifact_id": document, "version": version, "tasks": tasks,
				}, fields))
			}
			workflow := func() workflowstore.TaskWorkflow {
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			obsolete := map[string]any{"id": "obsolete", "role": "implementer", "repository": apitest.DispositionRepo, "merges": false}
			gate := map[string]any{"id": "gate", "role": "reviewer"}
			queued := apitest.WithFields(obsolete, map[string]any{"needs": []string{"gate"}})
			firstTask := queued
			if tc.worked {
				firstTask = obsolete
			}
			first, second, amendment := uuid.NewString(), uuid.NewString(), uuid.NewString()
			apitest.WantStatus(t, "select the earlier run", put(first, 1, 1, []map[string]any{firstTask, gate}, nil), http.StatusOK)
			original := apitest.TaskSlotIn(t, workflow(), "obsolete")
			var attempt string
			var receipt report.Receipt
			if tc.worked {
				team, binding := uuid.NewString(), uuid.NewString()
				attempt = testserver.TakeDispositionTask(t, rig, original, team)
				worker := rig.Worker(t, "session-archived-implementer")
				apitest.WantStatus(t, "confirm the earlier implementation", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
					"team_run": team, "session": worker.Token, "binding_id": binding,
					"repository": apitest.DispositionRepo, "revision": apitest.TaskWorkflowHead, "readiness_revision": rig.LaunchRevision(t, attempt),
				}), http.StatusOK)
				receipt = apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the earlier implementation", rig.Submit(t, attempt, binding, worker, report.Facts{
					Summary: "Prepared the implementation", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}",
				}), http.StatusOK))
				if receipt.ID == "" || receipt.Status != report.Accepted {
					t.Fatalf("earlier run report = %+v, want an accepted receipt", receipt)
				}
			}
			apitest.WantStatus(t, "select the next generation behind a gate", put(second, 2, 2, []map[string]any{queued, gate}, nil), http.StatusOK)
			before := workflow()
			slot := apitest.TaskSlotIn(t, before, "obsolete")
			if slot.Ready || slot.LaunchReady || slot.Cancelled || slot.Key != original.Key || slot.Attempt != attempt ||
				slices.ContainsFunc(before.Attempts, func(a workflowstore.TaskAttempt) bool { return a.TaskKey == slot.Key && a.PlanID == second }) {
				t.Fatalf("next generation must keep the same queued task without taking it: %+v", slot)
			}
			if attempt != "" {
				a := apitest.TaskAttemptIn(t, before, attempt)
				if a.PlanID != first || a.Delivered || a.Report == nil || a.Report.ID != receipt.ID || a.Report.Commit != apitest.TaskWorkflowHead ||
					a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil || a.LatestLaunch().Placement.Repository != apitest.DispositionRepo {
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
				testserver.ServeDispositionArchive(t, rig, tag, tc.archiveTip)
				archive = workflowstore.TaskArchive{Task: slot.Key, Repository: apitest.DispositionRepo, Tag: tag, Commit: tc.archiveTip}
				fields["archives"] = []workflowstore.TaskArchive{archive}
			}
			eventCount := len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key))
			answer := put(amendment, 2, 3, []map[string]any{gate}, fields)
			selected, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
			if err != nil || selected == nil || selected.Document == nil {
				t.Fatalf("read selected plan after amendment: %+v, %v", selected, err)
			}
			if tc.refusal != "" {
				if answer.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code != apicode.PlanInput.Name() || !strings.Contains(answer.Body.String(), tc.refusal) {
					t.Errorf("remove earlier-run work: HTTP %d %s, want PLAN_INPUT mentioning %q", answer.Code, answer.Body, tc.refusal)
				}
				if selected.ID != second || selected.Generation != 2 || selected.Document.Version != 2 ||
					!reflect.DeepEqual(before, workflow()) || len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)) != eventCount {
					t.Fatalf("a refused amendment changed the selected version or workflow: selected=%+v", selected)
				}
				return
			}
			apitest.WantStatus(t, "select the permitted edit", answer, http.StatusOK)
			if selected.ID != amendment || selected.Generation != 2 || selected.Document.Version != 3 || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "gate" {
				t.Fatalf("selected plan = %+v, want version 3 with the gate only", selected)
			}
			if tc.cancel {
				got := apitest.TaskSlotIn(t, workflow(), "obsolete")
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
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(apitest.DispositionRepo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.DispositionRepo)
			const prior = ":::plan_task{#obsolete}\nImplement the original work.\n:::\n\n:::plan_task{#consumer}\nReview that work.\n:::\n"
			const next = ":::plan_task{#continued}\nContinue the original work.\n:::\n\n:::plan_task{#consumer}\nReview that work.\n:::\n"
			document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", prior, next, next+"\nEdited plan text.\n")
			plan := uuid.NewString()
			selectPlan := func(version int, tasks []map[string]any, fields map[string]any) *httptest.ResponseRecorder {
				return rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, apitest.WithFields(map[string]any{
					"source": "owner", "generation": 1, "artifact_id": document, "version": version, "tasks": tasks,
				}, fields))
			}
			workflow := func() workflowstore.TaskWorkflow {
				return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			}
			work := map[string]any{"id": "obsolete", "role": "implementer", "repository": apitest.DispositionRepo, "merges": false}
			consumer := map[string]any{"id": "consumer", "role": "reviewer", "needs": []string{"obsolete"}}
			apitest.WantStatus(t, "select the original task", selectPlan(1, []map[string]any{work, consumer}, nil), http.StatusOK)
			slot := apitest.TaskSlotIn(t, workflow(), "obsolete")
			team, binding := uuid.NewString(), uuid.NewString()
			attempt := testserver.TakeDispositionTask(t, rig, slot, team)
			worker := rig.Worker(t, "session-transferred-implementer")
			apitest.WantStatus(t, "confirm the original launch", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
				"team_run": team, "session": worker.Token, "binding_id": binding,
				"repository": apitest.DispositionRepo, "revision": apitest.TaskWorkflowHead, "readiness_revision": rig.LaunchRevision(t, attempt),
			}), http.StatusOK)
			facts := report.Facts{Summary: "The original work is ready", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"}
			submit := func() report.Receipt {
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit the original bound worker's report", rig.Submit(t, attempt, binding, worker, facts), http.StatusOK))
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
			original := apitest.TaskAttemptIn(t, before, attempt)
			if state == "reported" && !original.PassStands || state == "running" && !apitest.TaskSlotIn(t, before, "obsolete").LaunchReady {
				t.Fatalf("the original %s attempt did not have its expected standing or launch authority: %+v", state, original)
			}
			continued := apitest.WithFields(work, map[string]any{"id": "continued"})
			consumer = apitest.WithFields(consumer, map[string]any{"needs": []string{"continued"}})
			tasks := []map[string]any{continued, consumer}
			transfer := func(target string) map[string]any {
				return map[string]any{"transfers": []map[string]string{{"task": "obsolete", "binding": target}}}
			}
			bad := apitest.WantStatus(t, "refuse to assign the old work to an existing task", selectPlan(2, tasks, transfer("consumer")), http.StatusBadRequest)
			if apitest.DecodeBody[apitest.RefusalAnswer](t, bad).Code != apicode.PlanInput.Name() || !reflect.DeepEqual(before, workflow()) {
				t.Fatalf("the refused transfer changed workflow state: %s", bad.Body)
			}
			changed := []map[string]any{apitest.WithFields(continued, map[string]any{"repository": "acme/other"}), consumer}
			bad = apitest.WantStatus(t, "refuse to attach the old evidence to a changed implementation", selectPlan(2, changed, transfer("continued")), http.StatusBadRequest)
			if apitest.DecodeBody[apitest.RefusalAnswer](t, bad).Code != apicode.PlanInput.Name() || !strings.Contains(bad.Body.String(), "original execution definition") ||
				!reflect.DeepEqual(before, workflow()) {
				t.Fatalf("the definition-changing transfer was not refused atomically: %s", bad.Body)
			}
			accepted := apitest.WantStatus(t, "transfer the original work to the new binding", selectPlan(2, tasks, transfer("continued")), http.StatusOK)
			if latest := apitest.DecodeBody[model.PlanRecord](t, accepted); latest.Version == nil || *latest.Version != 2 || latest.Tasks[0].ID != "continued" {
				t.Fatalf("transfer selected %+v, want version 2 with continued", latest)
			}
			after := workflow()
			moved := apitest.TaskSlotIn(t, after, "continued")
			movedAttempt := apitest.TaskAttemptIn(t, after, attempt)
			if moved.Key != slot.Key || moved.Attempt != attempt || moved.Cancelled || !reflect.DeepEqual(original, movedAttempt) ||
				slices.ContainsFunc(after.Tasks, func(s workflowstore.TaskSlot) bool { return s.ID == "obsolete" }) {
				t.Fatalf("transfer lost or copied the original slot and attempt: slot=%+v, before=%+v, after=%+v", moved, original, movedAttempt)
			}
			if state == "running" {
				if !moved.LaunchReady {
					t.Fatalf("the original %s launch lost eligibility after a binding edit", attempt)
				}
				path := "/runs/" + attempt + "/launches/1?task=" + url.QueryEscape(slot.Key)
				apitest.WantStatus(t, "read the original launch through its stable key", rig.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
				receipt = submit()
			}
			if got := submit(); !reflect.DeepEqual(receipt, got) {
				t.Fatalf("report replay = %+v, want the original %+v", got, receipt)
			}
			if replay := apitest.WantStatus(t, "replay the transfer", selectPlan(2, tasks, transfer("continued")), http.StatusOK); replay.Body.String() != accepted.Body.String() {
				t.Fatalf("transfer replay = %s, want %s", replay.Body, accepted.Body)
			}
			apitest.WantStatus(t, "edit the new binding without another transfer", selectPlan(3, tasks, nil), http.StatusOK)
			edited := workflow()
			if newSlot, kept := apitest.TaskSlotIn(t, edited, "continued"), apitest.TaskAttemptIn(t, edited, attempt); newSlot.Key != slot.Key ||
				kept.Report == nil || kept.Report.ID != receipt.ID || kept.Report.Commit != apitest.TaskWorkflowHead || !kept.PassStands {
				t.Fatalf("the new binding lost the original evidence after a text edit: slot=%+v attempt=%+v", newSlot, kept)
			}
			consumerAttempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, edited, "consumer"), team)
			if inputs := apitest.TaskAttemptIn(t, workflow(), consumerAttempt).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: attempt}}) {
				t.Fatalf("the consumer took inputs %+v, want the original attempt %s", inputs, attempt)
			}
		})
	}
}

func TestTaskRepairUsesTransferredSlot(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, taskRepairTransferFixture)
	}{
		{name: "ci", run: checkTransferredCIFix},
		{name: "joined-round", run: checkTransferredRoundRepair},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("old-label-removed", func(t *testing.T) { tc.run(t, newTaskRepairTransferFixture(t, false)) })
			t.Run("old-label-reused", func(t *testing.T) { tc.run(t, newTaskRepairTransferFixture(t, true)) })
		})
	}
}

type taskRepairTransferFixture struct {
	testserver.TaskSettlementFixture
	source         workflowstore.TaskAttempt
	author         testserver.TourCaller
	transfer       func(*testing.T) model.PlanRecord
	reusesOldLabel bool
}

func newTaskRepairTransferFixture(t *testing.T, reuse bool) taskRepairTransferFixture {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
	const reviews = "\n:::plan_task{#failed}\nReview the joined work.\n:::\n\n:::plan_task{#owed}\nReview the same work independently.\n:::\n"
	const first = ":::plan_task{#join}\nJoin the original work.\n:::\n" + reviews
	const moved = ":::plan_task{#continued}\nContinue the join.\n:::\n" + reviews
	const reused = moved + "\n:::plan_task{#join}\nReview unrelated work.\n:::\n"
	document := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", first, moved, reused)
	plan := uuid.NewString()
	selectPlan := func(t *testing.T, version int, tasks []map[string]any, fields map[string]any) model.PlanRecord {
		t.Helper()
		return apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the authored plan version",
			f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, apitest.WithFields(map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": version, "tasks": tasks,
			}, fields)), http.StatusOK))
	}
	selectPlan(t, 1, []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("failed"), apitest.ReviewOfJoin("owed")}, nil)
	original := apitest.TaskSlotIn(t, f.Workflow(t), "join")
	attempt := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, original, f.Team)
	author := f.ReportJoin(t, attempt, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	source := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if !source.Current || !source.PassStands || source.Delivered || source.Report == nil || source.Report.Commit != apitest.TaskWorkflowHead ||
		source.Task != "join" || source.TaskKey != original.Key || source.Definition.BlockID != original.Key {
		t.Fatalf("the original join lacks an accepted, undelivered result at the test head: %+v", source)
	}
	transfer := func(t *testing.T) model.PlanRecord {
		t.Helper()
		attests := map[string]any{"attests": []string{"continued"}}
		tasks := []map[string]any{apitest.WithFields(apitest.JoinedTask(), map[string]any{"id": "continued"}),
			apitest.WithFields(apitest.ReviewOfJoin("failed"), attests), apitest.WithFields(apitest.ReviewOfJoin("owed"), attests)}
		selected := selectPlan(t, 2, tasks, map[string]any{"transfers": []map[string]string{{"task": "join", "binding": "continued"}}})
		if reuse {
			selected = selectPlan(t, 3, append(tasks, map[string]any{"id": "join", "role": "reviewer"}), nil)
		}
		current := f.Workflow(t)
		slot := apitest.TaskSlotIn(t, current, "continued")
		if slot.Key != original.Key || slot.Attempt != attempt || slot.Cancelled ||
			!reflect.DeepEqual(apitest.TaskAttemptIn(t, current, attempt), source) ||
			selected.Version == nil || len(selected.Tasks) == 0 || selected.Tasks[0].ID != "continued" ||
			selected.Tasks[0].BlockID == "" || selected.Tasks[0].BlockID == original.Key {
			t.Fatalf("the selected plan did not transfer the unchanged attempt to a new binding: slot=%+v plan=%+v", slot, selected)
		}
		if reuse {
			other := apitest.TaskSlotIn(t, current, "join")
			if other.Key == original.Key || other.Role != "reviewer" || other.Attempt != "" {
				t.Fatalf("the old label must name a distinct, unoccupied review task: %+v", other)
			}
		} else if slices.ContainsFunc(current.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.ID == "join" }) {
			t.Fatal("the original label still appears in the selected work")
		}
		return selected
	}
	return taskRepairTransferFixture{TaskSettlementFixture: f, source: source, author: author, transfer: transfer, reusesOldLabel: reuse}
}

func (f taskRepairTransferFixture) requireRepair(t *testing.T, current workflowstore.TaskWorkflow, plan model.PlanRecord) workflowstore.TaskAttempt {
	t.Helper()
	slot := apitest.TaskSlotIn(t, current, "continued")
	if slot.Key != f.source.TaskKey || slot.Attempt == f.source.ID || slot.Attempt == "" || slot.TeamRun != f.Team || !slot.LaunchReady {
		t.Fatalf("the transferred slot did not select a launchable repair for the original team: %+v", slot)
	}
	fix := apitest.TaskAttemptIn(t, current, slot.Attempt)
	if fix.Task != "continued" || fix.TaskKey != f.source.TaskKey || fix.Definition.ID != "continued" ||
		fix.Definition.BlockID != plan.Tasks[0].BlockID || fix.Definition.Role != "joiner" || fix.PlanID != f.source.PlanID ||
		fix.PlanVersion != *plan.Version || fix.Previous != f.source.ID || fix.Report != nil || !fix.Current ||
		!slices.Equal(fix.Inputs, f.source.Inputs) {
		t.Fatalf("the repair did not use the transferred slot's selected definition, team or inputs: %+v", fix)
	}
	original := apitest.TaskAttemptIn(t, current, f.source.ID)
	if original.Current || original.Task != f.source.Task || original.TaskKey != f.source.TaskKey ||
		original.PlanVersion != f.source.PlanVersion || !reflect.DeepEqual(original.Definition, f.source.Definition) ||
		!reflect.DeepEqual(original.Report, f.source.Report) || !reflect.DeepEqual(original.Launches, f.source.Launches) {
		t.Fatalf("allocating the repair rewrote the original attempt, launch or receipt: %+v", original)
	}
	if f.reusesOldLabel && apitest.TaskSlotIn(t, current, "join").Attempt != "" {
		t.Fatal("allocating the repair took the unrelated task using the old label")
	}
	return fix
}

func checkTransferredCIFix(t *testing.T, f taskRepairTransferFixture) {
	t.Helper()
	plan := f.transfer(t)
	const log = "https://github.com/acme/widgets/actions/runs/123/job/456"
	const job = "Linux / build"
	failure := testserver.FailedBuild()
	(*delivery.CheckStateAtCiResultForTest(&failure)), (*delivery.CheckStateAtCiLogURLForTest(&failure)), (*delivery.CheckStateAtCiJobNameForTest(&failure)) = "provider-run-456", log, job
	f.PublishAt(t, apitest.LifecycleNextHead, nil, failure)
	if failures := f.Workflow(t).CIFailures; len(failures) != 0 {
		t.Fatalf("the same CI failure on a different revision allocated a repair: %+v", failures)
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, failure)
	f.TaskWorkflowRig.TakeReturned(t, "continued", "", *f.source.Report, nil, "build")
	after := f.Workflow(t)
	fix := f.requireRepair(t, after, plan)
	if len(after.CIFailures) != 1 || len(after.FailureRounds) != 1 || fix.FixCheck != "build" ||
		!slices.Equal(fix.Findings, []string{f.source.Report.ID}) {
		t.Fatalf("the matching CI failure did not allocate one repair with the source receipt: fix=%+v failures=%+v rounds=%+v", fix, after.CIFailures, after.FailureRounds)
	}
	ci, round := after.CIFailures[0], after.FailureRounds[0]
	if ci.Source != f.source.ID || ci.Fix != fix.ID || ci.Round != round.ID || ci.Repository != apitest.SettlementRepo || ci.Head != apitest.TaskWorkflowHead ||
		ci.Check != "build" || ci.Serial <= 0 || ci.LogURL == nil || *ci.LogURL != log || ci.JobName == nil || *ci.JobName != job ||
		!slices.Equal(round.Failed, []string{f.source.ID}) || !slices.Contains(round.Members, fix.ID) {
		t.Fatalf("the repair did not retain the exact CI failure and round: failure=%+v round=%+v", ci, round)
	}
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, failure)
	replay := f.Workflow(t)
	if got := f.requireRepair(t, replay, plan); got.ID != fix.ID || len(replay.Attempts) != len(after.Attempts) ||
		!reflect.DeepEqual(replay.CIFailures, after.CIFailures) || !reflect.DeepEqual(replay.FailureRounds, after.FailureRounds) {
		t.Fatalf("replaying the exact CI failure changed the repair or its evidence: %+v", replay)
	}
	f.ConfirmAt(t, fix.ID, f.author, apitest.TaskWorkflowHead)
}

func checkTransferredRoundRepair(t *testing.T, f taskRepairTransferFixture) {
	t.Helper()
	failed := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), "failed"), f.Team)
	owed := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), "owed"), f.Team)
	reviewer := f.Worker(t, "session-failed-review")
	other := f.Worker(t, "session-owed-review")
	failedBinding := f.ConfirmAt(t, failed, reviewer, apitest.TaskWorkflowHead)
	owedBinding := f.ConfirmAt(t, owed, other, apitest.TaskWorkflowHead)
	finding := f.ReportReview(t, failed, failedBinding, reviewer, "fail")
	checkOpenRound := func() {
		t.Helper()
		current := f.Workflow(t)
		if len(current.FailureRounds) != 1 || !slices.Contains(current.FailureRounds[0].Members, owed) ||
			!slices.Equal(current.FailureRounds[0].Failed, []string{f.source.ID}) ||
			!slices.Equal(current.FailureRounds[0].Reports, []string{finding.ID}) {
			t.Fatalf("the failure round did not keep the original failed attempt and its owed review: %+v", current.FailureRounds)
		}
	}
	checkOpenRound()
	plan := f.transfer(t)
	checkOpenRound()
	completed := f.ReportReview(t, owed, owedBinding, other, "pass")
	f.TaskWorkflowRig.TakeReturned(t, "continued", "", *f.source.Report, []string{finding.ID})
	finished := f.Workflow(t)
	fix := f.requireRepair(t, finished, plan)
	if len(finished.FailureRounds) != 0 || len(finished.CIFailures) != 0 || fix.FixCheck != "" ||
		!slices.Equal(fix.Findings, []string{finding.ID, completed.ID}) {
		t.Fatalf("the finished round did not retain the two exact receipts on one repair: fix=%+v rounds=%+v", fix, finished.FailureRounds)
	}
	if replay := f.ReportReview(t, owed, owedBinding, other, "pass"); !reflect.DeepEqual(replay, completed) {
		t.Fatalf("replaying the owed review returned %+v, want %+v", replay, completed)
	}
	replay := f.Workflow(t)
	if got := f.requireRepair(t, replay, plan); got.ID != fix.ID || len(replay.Attempts) != len(finished.Attempts) ||
		len(replay.FailureRounds) != 0 || !slices.Equal(got.Findings, fix.Findings) {
		t.Fatalf("replaying the owed review changed the completed round's repair: %+v", replay)
	}
	f.ConfirmAt(t, fix.ID, f.author, apitest.TaskWorkflowHead)
}

func TestTaskPlanTransferPreservesVerifiedPullBinding(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(apitest.DispositionRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.DispositionRepo)
	calls := testserver.ServeOriginalPull(t, rig, http.StatusOK, apitest.DispositionRepo)
	const prior = ":::plan_task{#original}\nContinue the original pull request.\n:::\n"
	const next = ":::plan_task{#continued}\nFinish the original pull request.\n:::\n"
	document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", prior, next, next+"\nEdited plan text.\n")
	testserver.AwaitSettledDocuments(t, rig.Database)
	path := "/plans/" + uuid.NewString()
	selectVersion := func(version int, name string, transfer bool) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version,
			"tasks": []map[string]any{{"id": name, "role": "implementer", "merges": false, "pull_request": 73}},
		}
		if transfer {
			body["transfers"] = []map[string]string{{"task": "original", "binding": "continued"}}
		}
		return rig.Call(t, http.MethodPut, path, rig.Daemon, body)
	}
	workflow := func() workflowstore.TaskWorkflow {
		return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read pull request custody",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	apitest.WantStatus(t, "select the authored task after reading its pull request", selectVersion(1, "original", false), http.StatusOK)
	if calls.Load() == 0 {
		t.Fatal("selection never read pull request 73 from GitHub")
	}
	original := apitest.TaskSlotIn(t, workflow(), "original")
	team := uuid.NewString()
	attempt := testserver.TakeDispositionTask(t, rig, original, team)
	worker := rig.Worker(t, "session-original-pull-worker")
	binding := rig.Confirm(t, attempt, team, worker)
	before := workflow()
	originalAttempt := apitest.TaskAttemptIn(t, before, attempt)
	reads, events := calls.Load(), len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key))
	checkBinding := func() {
		t.Helper()
		var issue, key, author, branch string
		err := rig.Database.Pool.QueryRow(t.Context(), `
			select issue_key, task_key, original_author, original_branch
			from workflow_task_pull_requests where repo = $1 and number = 73`, apitest.DispositionRepo).Scan(&issue, &key, &author, &branch)
		if err != nil || issue != rig.Issue.Key || key != original.Key || author != "renovate[bot]" || branch != "deps/x" {
			t.Fatalf("bound pull returned issue %q, slot %q, author %q, branch %q, error %v", issue, key, author, branch, err)
		}
	}
	checkBinding()
	apitest.WantStatus(t, "refuse reassigning the same pull request without a transfer", selectVersion(2, "continued", false), http.StatusBadRequest)
	if got := workflow(); !reflect.DeepEqual(before, got) {
		t.Fatalf("refused binding changed the selected work: %+v", got)
	}

	accepted := apitest.WantStatus(t, "transfer the occupied slot and its verified pull request", selectVersion(2, "continued", true), http.StatusOK)
	selected := apitest.DecodeBody[model.PlanRecord](t, accepted)
	if selected.Version == nil || *selected.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "continued" ||
		selected.Tasks[0].Repository != apitest.DispositionRepo || selected.Tasks[0].PullRequest != 73 {
		t.Fatalf("selected plan lost the exact pull request or target binding: %+v", selected)
	}
	after := workflow()
	moved := apitest.TaskSlotIn(t, after, "continued")
	if moved.Key != original.Key || moved.Attempt != attempt || moved.Cancelled ||
		!reflect.DeepEqual(originalAttempt, apitest.TaskAttemptIn(t, after, attempt)) ||
		slices.ContainsFunc(after.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.ID == "original" }) {
		t.Fatalf("transfer changed the original slot or attempt: original %+v, moved %+v, workflow %+v", original, moved, after)
	}
	checkBinding()
	confirmation := map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding,
		"readiness_revision": rig.LaunchRevision(t, attempt), "repository": apitest.DispositionRepo, "pull_request": 73,
	}
	launchPath := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	apitest.WantStatus(t, "refuse a reused binding at a different pull head",
		rig.Call(t, http.MethodPut, launchPath, rig.Daemon, apitest.WithFields(confirmation, map[string]any{"revision": apitest.LifecycleNextHead})), http.StatusConflict)
	if got := workflow(); !reflect.DeepEqual(after, got) {
		t.Fatalf("wrong revision changed the transferred attempt: %+v", got)
	}
	apitest.WantStatus(t, "accept the original bound pull head after transfer",
		rig.Call(t, http.MethodPut, launchPath, rig.Daemon, apitest.WithFields(confirmation, map[string]any{"revision": apitest.TaskWorkflowHead})), http.StatusOK)
	apitest.WantStatus(t, "select a later edit of the same binding", selectVersion(3, "continued", false), http.StatusOK)
	replay := apitest.WantStatus(t, "replay the exact transfer after a later version", selectVersion(2, "continued", true), http.StatusOK)
	latest := workflow()
	latestPlan := testserver.ReadOriginalPullWorkflow(t, rig).Plan
	if replay.Body.String() != accepted.Body.String() || latestPlan == nil || latestPlan.Version == nil || *latestPlan.Version != 3 ||
		apitest.TaskSlotIn(t, latest, "continued").Key != original.Key || calls.Load() != reads ||
		len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)) != events+2 {
		t.Fatalf("transfer replay changed the selected plan, original answer, binding reads, or event count: %s", replay.Body)
	}
	checkBinding()
}

func TestOutsideTeamConfirmsTransferredAttemptByStableKey(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), apitest.DispositionRepo)
	const prior = ":::plan_task{#original}\nImplement the original work.\n:::\n"
	const next = ":::plan_task{#continued}\nFinish the original work.\n:::\n"
	document := apitest.UploadVersionsTo(t, source.Handler, source.Issue.Key, "plan.md", prior, next)
	path := "/plans/" + uuid.NewString()
	selectVersion := func(version int, name string, transfer bool) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version,
			"tasks": []map[string]any{{"id": name, "role": "implementer", "agent": "owner", "merges": false}},
		}
		if transfer {
			body["transfers"] = []map[string]string{{"task": "original", "binding": "continued"}}
		}
		return source.Call(t, http.MethodPut, path, source.Daemon, body)
	}
	workflow := func() workflowstore.TaskWorkflow {
		return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read outside custody on the source issue",
			source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	apitest.WantStatus(t, "select the original work", selectVersion(1, "original", false), http.StatusOK)
	original := apitest.TaskSlotIn(t, workflow(), "original")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	takePath := "/tasks/" + url.PathEscape(original.Key) + "/take"
	apitest.WantStatus(t, "refuse an outside take with the wrong role", source.Call(t, http.MethodPost, takePath, taker.Daemon,
		apitest.OutsideTaskTakeBody(taker.Issue.Key, team, original.ReadinessRevision, apitest.DispositionRepo, "reviewer")), http.StatusForbidden)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the outside team takes the original work",
		source.Call(t, http.MethodPost, takePath, taker.Daemon,
			apitest.OutsideTaskTakeBody(taker.Issue.Key, team, original.ReadinessRevision, apitest.DispositionRepo, "implementer")), http.StatusOK))
	before := apitest.TaskAttemptIn(t, workflow(), grant.Attempt)
	if grant.TeamRun != team || before.TaskKey != original.Key || before.TeamIssue != taker.Issue.Key || len(before.Launches) != 0 {
		t.Fatalf("original take must grant the exact slot to the outside team before first confirmation: %+v", before)
	}
	apitest.WantStatus(t, "transfer the taken work before its first confirmation", selectVersion(2, "continued", true), http.StatusOK)
	transferred := workflow()
	moved := apitest.TaskSlotIn(t, transferred, "continued")
	if moved.Key != original.Key || moved.Attempt != grant.Attempt || !moved.LaunchReady ||
		!reflect.DeepEqual(before, apitest.TaskAttemptIn(t, transferred, grant.Attempt)) {
		t.Fatalf("transfer changed the unconfirmed attempt: slot %+v, original attempt %+v", moved, before)
	}
	const currentSession = "session-transferred-current-architect"
	previous := taker.Worker(t, "session-architect")
	current := taker.Worker(t, currentSession)
	apitest.WantStatus(t, "replace the executing team's architect", taker.Call(t, http.MethodPut, "/role-holder-session-set", taker.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": currentSession}}}), http.StatusOK)
	launchPath := "/runs/" + grant.Attempt + "/launches/1"
	confirmation := map[string]any{
		"team_run": team, "session": current.Token, "binding_id": uuid.NewString(), "revision": apitest.TaskWorkflowHead,
		"readiness_revision": source.LaunchRevision(t, grant.Attempt),
	}
	apitest.WantStatus(t, "refuse the outside confirmation in the wrong repository",
		source.Call(t, http.MethodPut, launchPath, taker.Daemon, apitest.WithFields(confirmation, map[string]any{"repository": "acme/other"})),
		http.StatusConflict)
	apitest.WantStatus(t, "refuse the outside confirmation for the replaced architect session",
		source.Call(t, http.MethodPut, launchPath, taker.Daemon, apitest.WithFields(confirmation, map[string]any{"session": previous.Token})),
		http.StatusForbidden)
	if got := apitest.TaskAttemptIn(t, workflow(), grant.Attempt); !reflect.DeepEqual(before, got) {
		t.Fatalf("refused confirmations changed the transferred attempt: %+v", got)
	}
	result := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "the current outside team confirms its exact transferred attempt",
		source.Call(t, http.MethodPut, launchPath, taker.Daemon, confirmation), http.StatusOK))
	if result.Placement == nil || result.Placement.Repository != apitest.DispositionRepo || result.Placement.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("confirmation lost the outside team's granted checkout: %+v", result)
	}
	receivePath := launchPath + "?task=" + url.QueryEscape(original.Key)
	apitest.WantStatus(t, "the confirmed architect receives work by the original stable key",
		source.Call(t, http.MethodGet, receivePath, current, nil), http.StatusOK)
	apitest.WantStatus(t, "the prior session cannot receive the confirmed work",
		source.Call(t, http.MethodGet, receivePath, previous, nil), http.StatusForbidden)
	final := workflow()
	held := apitest.TaskSlotIn(t, final, "continued")
	attempt := apitest.TaskAttemptIn(t, final, grant.Attempt)
	if held.Key != original.Key || held.Attempt != grant.Attempt || len(final.Attempts) != 1 ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Session != current.Token {
		t.Fatalf("confirmation did not store exactly one launch on the transferred attempt: slot %+v, attempts %+v", held, final.Attempts)
	}
}

func TestOutsideTeamTransferredLaunchRequiresCurrentCitedApproval(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	for _, tc := range []struct {
		name      string
		revision  string
		headReads int32
	}{
		{name: "explicit-revision", revision: apitest.TaskWorkflowHead},
		{name: "default-head", headReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// This fixture enables staged Proof writes for the authored workspace.
			source := testserver.NewTaskWorkflowRig(t)
			apitest.AssignIssue(t, source.Handler, source.Issue.Key, "alice")
			repo := source.ArchitectureRepo(t)
			testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), repo)
			source.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"full_name":%q,"default_branch":"trunk"}`, repo)
			})
			var headReads atomic.Int32
			source.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/trunk", func(w http.ResponseWriter, _ *http.Request) {
				headReads.Add(1)
				fmt.Fprintf(w, `{"ref":"refs/heads/trunk","object":{"type":"commit","sha":%q}}`, apitest.TaskWorkflowHead)
			})

			testserver.WriteTaskApprovalSpec(t, source, source.Issue, 2, "Implement the archive reader.")
			apitest.ApproveVersion(t, source.Handler, source.Issue.Document, "alice", 2)
			named := testserver.CreateIssueDocument(t, source.Handler, source.Issue.Key, "archive-scope.md",
				":::requirement{#scope}\nReturn only the archive titles.\n:::\n")
			testserver.AwaitSettled(t, source.Database, named.ID)
			apitest.ApproveVersion(t, source.Handler, named.ID, "alice", 1)
			apitest.WantStatus(t, "hold the source work on its primary Spec", source.Call(t, http.MethodPatch, "", source.Daemon,
				map[string]any{"design_gates": []map[string]any{{"step": "spec", "artifact_id": source.Issue.Document, "holds": true}}}), http.StatusOK)
			serves := "dispatch://" + source.Issue.Key + "/spec#b-limit@v2 dispatch://" + source.Issue.Key + "/artifact/" + named.Slug + "#b-scope@v1"
			markdown := func(task string) string {
				return fmt.Sprintf(":::plan_task{#%s role=\"implementer\" workspace=\"worktree\" serves=%q}\nImplement the archive reader.\n:::\n", task, serves)
			}
			document := apitest.UploadVersionsTo(t, source.Handler, source.Issue.Key, "plan.md", markdown("original"), markdown("continued"))
			path := "/plans/" + uuid.NewString()
			selectVersion := func(version int, task string, transfer bool) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{
					"source": "owner", "generation": 1, "artifact_id": document, "version": version,
					"tasks": []map[string]any{{"id": task, "role": "implementer", "merges": false}},
				}
				if transfer {
					body["transfers"] = []map[string]string{{"task": "original", "binding": "continued"}}
				}
				return source.Call(t, http.MethodPut, path, source.Daemon, body)
			}
			apitest.WantStatus(t, "select the original task with both approved citations", selectVersion(1, "original", false), http.StatusOK)
			original := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "original")
			if !original.Ready || original.Key == "" {
				t.Fatalf("the approved source task is not ready to take: %+v", original)
			}
			taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "an authorized outside team takes the approved source work",
				source.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(original.Key)+"/take", taker.Daemon,
					apitest.OutsideTaskTakeBody(taker.Issue.Key, team, original.ReadinessRevision, repo, "implementer")), http.StatusOK))
			apitest.WantStatus(t, "transfer the attempt while both citations are approved", selectVersion(2, "continued", true), http.StatusOK)
			transferred := testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
			before := apitest.TaskSlotIn(t, *transferred, "continued")
			held := apitest.TaskAttemptIn(t, *transferred, grant.Attempt)
			if before.Key != original.Key || before.Attempt != grant.Attempt || !before.LaunchReady ||
				held.TeamIssue != taker.Issue.Key || held.Definition.ID != "original" || len(held.Launches) != 0 {
				t.Fatalf("the transfer must preserve the unconfirmed outside attempt and its original definition: slot %+v, attempt %+v", before, held)
			}

			revoked := apitest.ReviewDocument(t, source.Handler, named.ID, "alice", "changes_requested", "Revise the separately cited archive scope.")
			if revoked.Version != 1 || revoked.State != "changes_requested" {
				t.Fatalf("the separate citation must lose its exact approval: %+v", revoked)
			}
			if reviews := apitest.ListReviews(t, source.Handler, source.Issue.Document); len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" {
				t.Fatalf("revoking the cited artifact changed the primary Spec approval: %+v", reviews)
			}
			current := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, "continued")
			if current.LaunchReady || current.ReadinessRevision <= before.ReadinessRevision || current.Attempt != grant.Attempt {
				t.Fatalf("revoking the citation did not hold the transferred launch: before %+v, current %+v", before, current)
			}
			observeHeld := func(revision int64) *httptest.ResponseRecorder {
				input := apitest.WithFields(apitest.TakeTaskBody(team, uuid.NewString(), revision), map[string]any{
					"team_issue": taker.Issue.Key, "architect_session": "session-architect", "held_attempt": grant.Attempt,
				})
				return source.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(original.Key)+"/take", taker.Daemon, input)
			}
			if response := observeHeld(current.ReadinessRevision); response.Code != http.StatusConflict ||
				!strings.Contains(response.Body.String(), "still needs its spec approval") {
				t.Errorf("held grant read after revocation = %d %s, want the current Spec approval hold", response.Code, response.Body.String())
			}
			worker := taker.Worker(t, "session-transferred-cited-work")
			launchPath := "/runs/" + grant.Attempt + "/launches/1"
			body := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
				Revision: tc.revision, ReadinessRevision: current.ReadinessRevision}
			reads := headReads.Load()
			refused := apitest.WantStatus(t, "the fresh confirmation still needs the transferred task's cited approval",
				source.Call(t, http.MethodPut, launchPath, taker.Daemon, body), http.StatusConflict)
			if code, reason := testserver.RefusalOf(t, refused); code != apicode.RunReportConflict.Name() || !strings.Contains(reason, "still needs its spec approval") {
				t.Fatalf("confirmation refused with %s %s, want a current Spec approval hold", code, reason)
			}
			if got := apitest.TaskAttemptIn(t, *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow, grant.Attempt); len(got.Launches) != 0 || headReads.Load() != reads {
				t.Fatalf("a refused confirmation wrote launches %+v or read the checkout head %d times", got.Launches, headReads.Load()-reads)
			}
			apitest.ApproveVersion(t, source.Handler, named.ID, "alice", 1)
			body.ReadinessRevision = source.LaunchRevision(t, grant.Attempt)
			if body.ReadinessRevision <= current.ReadinessRevision {
				t.Fatalf("reapproval did not advance the transferred slot from revision %d", current.ReadinessRevision)
			}
			observed := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "reapproval makes the original held grant readable",
				observeHeld(body.ReadinessRevision), http.StatusOK))
			if observed != grant {
				t.Fatalf("held grant after reapproval = %+v, want %+v", observed, grant)
			}
			result := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "reapproval permits confirmation of the same transferred attempt",
				source.Call(t, http.MethodPut, launchPath, taker.Daemon, body), http.StatusOK))
			want := report.Placement{Workspace: "worktree", PlaceKey: source.Issue.Key + "/" + original.Key, Repository: repo, Revision: apitest.TaskWorkflowHead}
			if result.Placement == nil || *result.Placement != want || headReads.Load()-reads != tc.headReads {
				t.Fatalf("reapproved confirmation returned placement %+v after %d head reads, want %+v after %d", result.Placement, headReads.Load()-reads, want, tc.headReads)
			}
			apitest.WantStatus(t, "the worker receives the reapproved launch by the original stable key",
				source.Call(t, http.MethodGet, launchPath+"?task="+url.QueryEscape(original.Key), worker, nil), http.StatusOK)
		})
	}
}
