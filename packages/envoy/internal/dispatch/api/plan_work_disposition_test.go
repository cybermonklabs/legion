package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
			rig.serveRepositoryRead(dispositionRepo)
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
				wantStatus(t, "confirm the earlier implementation", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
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
			eventCount := len(planEventsOf(t, rig.database, rig.issue.Key))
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
					!reflect.DeepEqual(before, workflow()) || len(planEventsOf(t, rig.database, rig.issue.Key)) != eventCount {
					t.Fatalf("a refused amendment changed the selected version or workflow: selected=%+v", selected)
				}
				const number = 931847
				seedExec(t, rig.database, "name the retained report's pull", `update workflow_run_reports
					set result_pull_request = jsonb_build_object('repository', $3::text, 'number', $4::int)
					where issue_key = $1 and run_id = $2::uuid`, rig.issue.Key, attempt, dispositionRepo, number)
				seedExec(t, rig.database, "record the retained pull's head", `insert into pull_request_heads
					(repo, number, issue_key, head_sha, head_ref, base_ref, state, merge_commit_sha)
					values ($1, $2, $3, $4, 'retained-work', 'main', 'open', '')`, dispositionRepo, number, rig.issue.Key, taskWorkflowHead)
				rig.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
					return workflowPullSight{}, nil
				}
				t.Cleanup(func() { rig.served.workflowPullVisibility = nil })
				public := put(uuid.NewString(), 2, 3, []map[string]any{gate}, fields)
				publicError := decodeBody[errorBody](t, wantStatus(t, "insider retains the archive refusal's commit", public, http.StatusBadRequest))
				if publicError.Code != apicode.PlanInput.Name() || !strings.Contains(publicError.Error, taskWorkflowHead) {
					t.Fatalf("insider lost the stored commit: %s", public.Body)
				}
				rig.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
					return workflowPullSight{SourceHidden: []workflowstore.PullReference{{Repository: dispositionRepo, Number: number}}}, nil
				}
				limited := put(uuid.NewString(), 2, 3, []map[string]any{gate}, fields)
				limitedError := decodeBody[errorBody](t, wantStatus(t, "outsider receives the same refusal without its commit", limited, http.StatusBadRequest))
				if limitedError.Code != publicError.Code || limitedError.Error != strings.ReplaceAll(publicError.Error, " at "+taskWorkflowHead, "") {
					t.Fatalf("archive refusal changed beyond its commit: public=%s limited=%s", public.Body, limited.Body)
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
			rig.serveRepositoryRead(dispositionRepo)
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
			wantStatus(t, "confirm the original launch", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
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
	taskSettlementFixture
	source         workflowstore.TaskAttempt
	author         tourCaller
	transfer       func(*testing.T) model.PlanRecord
	reusesOldLabel bool
}

func newTaskRepairTransferFixture(t *testing.T, reuse bool) taskRepairTransferFixture {
	t.Helper()
	f := newTaskSettlementFixture(t)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	const reviews = "\n:::plan_task{#failed}\nReview the joined work.\n:::\n\n:::plan_task{#owed}\nReview the same work independently.\n:::\n"
	const first = ":::plan_task{#join}\nJoin the original work.\n:::\n" + reviews
	const moved = ":::plan_task{#continued}\nContinue the join.\n:::\n" + reviews
	const reused = moved + "\n:::plan_task{#join}\nReview unrelated work.\n:::\n"
	document := uploadVersionsTo(t, f.handler, f.issue.Key, "plan.md", first, moved, reused)
	plan := uuid.NewString()
	selectPlan := func(t *testing.T, version int, tasks []map[string]any, fields map[string]any) model.PlanRecord {
		t.Helper()
		return decodeBody[model.PlanRecord](t, wantStatus(t, "select the authored plan version",
			f.call(t, http.MethodPut, "/plans/"+plan, f.daemon, withFields(map[string]any{
				"source": "owner", "generation": 1, "artifact_id": document, "version": version, "tasks": tasks,
			}, fields)), http.StatusOK))
	}
	selectPlan(t, 1, []map[string]any{joinedTask(), reviewOfJoin("failed"), reviewOfJoin("owed")}, nil)
	original := taskSlotIn(t, f.workflow(t), "join")
	attempt := takeDispositionTask(t, f.taskWorkflowRig, original, f.team)
	author := f.reportJoin(t, attempt, taskWorkflowHead, taskWorkflowHead)
	source := taskAttemptIn(t, f.workflow(t), attempt)
	if !source.Current || !source.PassStands || source.Delivered || source.Report == nil || source.Report.Commit != taskWorkflowHead ||
		source.Task != "join" || source.TaskKey != original.Key || source.Definition.BlockID != original.Key {
		t.Fatalf("the original join lacks an accepted, undelivered result at the test head: %+v", source)
	}
	transfer := func(t *testing.T) model.PlanRecord {
		t.Helper()
		attests := map[string]any{"attests": []string{"continued"}}
		tasks := []map[string]any{withFields(joinedTask(), map[string]any{"id": "continued"}),
			withFields(reviewOfJoin("failed"), attests), withFields(reviewOfJoin("owed"), attests)}
		selected := selectPlan(t, 2, tasks, map[string]any{"transfers": []map[string]string{{"task": "join", "binding": "continued"}}})
		if reuse {
			selected = selectPlan(t, 3, append(tasks, map[string]any{"id": "join", "role": "reviewer"}), nil)
		}
		current := f.workflow(t)
		slot := taskSlotIn(t, current, "continued")
		if slot.Key != original.Key || slot.Attempt != attempt || slot.Cancelled ||
			!reflect.DeepEqual(taskAttemptIn(t, current, attempt), source) ||
			selected.Version == nil || len(selected.Tasks) == 0 || selected.Tasks[0].ID != "continued" ||
			selected.Tasks[0].BlockID == "" || selected.Tasks[0].BlockID == original.Key {
			t.Fatalf("the selected plan did not transfer the unchanged attempt to a new binding: slot=%+v plan=%+v", slot, selected)
		}
		if reuse {
			other := taskSlotIn(t, current, "join")
			if other.Key == original.Key || other.Role != "reviewer" || other.Attempt != "" {
				t.Fatalf("the old label must name a distinct, unoccupied review task: %+v", other)
			}
		} else if slices.ContainsFunc(current.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.ID == "join" }) {
			t.Fatal("the original label still appears in the selected work")
		}
		return selected
	}
	return taskRepairTransferFixture{taskSettlementFixture: f, source: source, author: author, transfer: transfer, reusesOldLabel: reuse}
}

func (f taskRepairTransferFixture) requireRepair(t *testing.T, current workflowstore.TaskWorkflow, plan model.PlanRecord) workflowstore.TaskAttempt {
	t.Helper()
	slot := taskSlotIn(t, current, "continued")
	if slot.Key != f.source.TaskKey || slot.Attempt == f.source.ID || slot.Attempt == "" || slot.TeamRun != f.team || !slot.LaunchReady {
		t.Fatalf("the transferred slot did not select a launchable repair for the original team: %+v", slot)
	}
	fix := taskAttemptIn(t, current, slot.Attempt)
	if fix.Task != "continued" || fix.TaskKey != f.source.TaskKey || fix.Definition.ID != "continued" ||
		fix.Definition.BlockID != plan.Tasks[0].BlockID || fix.Definition.Role != "joiner" || fix.PlanID != f.source.PlanID ||
		fix.PlanVersion != *plan.Version || fix.Previous != f.source.ID || fix.Report != nil || !fix.Current ||
		!slices.Equal(fix.Inputs, f.source.Inputs) {
		t.Fatalf("the repair did not use the transferred slot's selected definition, team or inputs: %+v", fix)
	}
	original := taskAttemptIn(t, current, f.source.ID)
	if original.Current || original.Task != f.source.Task || original.TaskKey != f.source.TaskKey ||
		original.PlanVersion != f.source.PlanVersion || !reflect.DeepEqual(original.Definition, f.source.Definition) ||
		!reflect.DeepEqual(original.Report, f.source.Report) || !reflect.DeepEqual(original.Launches, f.source.Launches) {
		t.Fatalf("allocating the repair rewrote the original attempt, launch or receipt: %+v", original)
	}
	if f.reusesOldLabel && taskSlotIn(t, current, "join").Attempt != "" {
		t.Fatal("allocating the repair took the unrelated task using the old label")
	}
	return fix
}

func checkTransferredCIFix(t *testing.T, f taskRepairTransferFixture) {
	t.Helper()
	plan := f.transfer(t)
	const log = "https://github.com/acme/widgets/actions/runs/123/job/456"
	const job = "Linux / build"
	failure := failedBuild()
	failure.ciResult, failure.ciLogURL, failure.ciJobName = "provider-run-456", log, job
	f.publishAt(t, lifecycleNextHead, nil, failure)
	if failures := f.workflow(t).CIFailures; len(failures) != 0 {
		t.Fatalf("the same CI failure on a different revision allocated a repair: %+v", failures)
	}
	f.publishAt(t, taskWorkflowHead, nil, failure)
	after := f.workflow(t)
	fix := f.requireRepair(t, after, plan)
	if len(after.CIFailures) != 1 || len(after.FailureRounds) != 1 || fix.FixCheck != "build" ||
		!slices.Equal(fix.Findings, []string{f.source.Report.ID}) {
		t.Fatalf("the matching CI failure did not allocate one repair with the source receipt: fix=%+v failures=%+v rounds=%+v", fix, after.CIFailures, after.FailureRounds)
	}
	ci, round := after.CIFailures[0], after.FailureRounds[0]
	if ci.Source != f.source.ID || ci.Fix != fix.ID || ci.Round != round.ID || ci.Repository != settlementRepo || ci.Head != taskWorkflowHead ||
		ci.Check != "build" || ci.Serial <= 0 || ci.LogURL == nil || *ci.LogURL != log || ci.JobName == nil || *ci.JobName != job ||
		!slices.Equal(round.Failed, []string{f.source.ID}) || !slices.Contains(round.Members, fix.ID) {
		t.Fatalf("the repair did not retain the exact CI failure and round: failure=%+v round=%+v", ci, round)
	}
	f.publishAt(t, taskWorkflowHead, nil, failure)
	replay := f.workflow(t)
	if got := f.requireRepair(t, replay, plan); got.ID != fix.ID || len(replay.Attempts) != len(after.Attempts) ||
		!reflect.DeepEqual(replay.CIFailures, after.CIFailures) || !reflect.DeepEqual(replay.FailureRounds, after.FailureRounds) {
		t.Fatalf("replaying the exact CI failure changed the repair or its evidence: %+v", replay)
	}
	f.confirmAt(t, fix.ID, f.author, taskWorkflowHead)
}

func checkTransferredRoundRepair(t *testing.T, f taskRepairTransferFixture) {
	t.Helper()
	failed := takeDispositionTask(t, f.taskWorkflowRig, taskSlotIn(t, f.workflow(t), "failed"), f.team)
	owed := takeDispositionTask(t, f.taskWorkflowRig, taskSlotIn(t, f.workflow(t), "owed"), f.team)
	reviewer := f.worker(t, "session-failed-review")
	other := f.worker(t, "session-owed-review")
	failedBinding := f.confirmAt(t, failed, reviewer, taskWorkflowHead)
	owedBinding := f.confirmAt(t, owed, other, taskWorkflowHead)
	finding := f.reportReview(t, failed, failedBinding, reviewer, "fail")
	checkOpenRound := func() {
		t.Helper()
		current := f.workflow(t)
		if len(current.FailureRounds) != 1 || !slices.Contains(current.FailureRounds[0].Members, owed) ||
			!slices.Equal(current.FailureRounds[0].Failed, []string{f.source.ID}) ||
			!slices.Equal(current.FailureRounds[0].Reports, []string{finding.ID}) {
			t.Fatalf("the failure round did not keep the original failed attempt and its owed review: %+v", current.FailureRounds)
		}
	}
	checkOpenRound()
	plan := f.transfer(t)
	checkOpenRound()
	completed := f.reportReview(t, owed, owedBinding, other, "pass")
	finished := f.workflow(t)
	fix := f.requireRepair(t, finished, plan)
	if len(finished.FailureRounds) != 0 || len(finished.CIFailures) != 0 || fix.FixCheck != "" ||
		!slices.Equal(fix.Findings, []string{finding.ID, completed.ID}) {
		t.Fatalf("the finished round did not retain the two exact receipts on one repair: fix=%+v rounds=%+v", fix, finished.FailureRounds)
	}
	if replay := f.reportReview(t, owed, owedBinding, other, "pass"); !reflect.DeepEqual(replay, completed) {
		t.Fatalf("replaying the owed review returned %+v, want %+v", replay, completed)
	}
	replay := f.workflow(t)
	if got := f.requireRepair(t, replay, plan); got.ID != fix.ID || len(replay.Attempts) != len(finished.Attempts) ||
		len(replay.FailureRounds) != 0 || !slices.Equal(got.Findings, fix.Findings) {
		t.Fatalf("replaying the owed review changed the completed round's repair: %+v", replay)
	}
	f.confirmAt(t, fix.ID, f.author, taskWorkflowHead)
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
	repositoryID := testRepositoryIDOf(dispositionRepo)
	rig.github.answer(http.MethodGet, "/repos/"+dispositionRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read"}}`)
	})
	rig.github.answer(http.MethodGet, "/repos/"+dispositionRepo, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q}`, repositoryID, dispositionRepo)
	})
	rig.github.answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`,
			archiveFixtureCredential, time.Now().Add(time.Hour).Format(time.RFC3339), repositoryID, dispositionRepo)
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

func TestTaskPlanTransferPreservesVerifiedPullBinding(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.serveRepositoryRead(dispositionRepo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), dispositionRepo)
	calls := serveOriginalPull(t, rig, http.StatusOK, dispositionRepo)
	const prior = ":::plan_task{#original}\nContinue the original pull request.\n:::\n"
	const next = ":::plan_task{#continued}\nFinish the original pull request.\n:::\n"
	document := uploadVersionsTo(t, rig.handler, rig.issue.Key, "plan.md", prior, next, next+"\nEdited plan text.\n")
	awaitSettledDocuments(t, rig.database)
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
		return rig.call(t, http.MethodPut, path, rig.daemon, body)
	}
	workflow := func() workflowstore.TaskWorkflow {
		return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read pull request custody",
			rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	}
	wantStatus(t, "select the authored task after reading its pull request", selectVersion(1, "original", false), http.StatusOK)
	if calls.Load() == 0 {
		t.Fatal("selection never read pull request 73 from GitHub")
	}
	original := taskSlotIn(t, workflow(), "original")
	team := uuid.NewString()
	attempt := takeDispositionTask(t, rig, original, team)
	worker := rig.worker(t, "session-original-pull-worker")
	binding := rig.confirm(t, attempt, team, worker)
	before := workflow()
	originalAttempt := taskAttemptIn(t, before, attempt)
	reads, events := calls.Load(), len(planEventsOf(t, rig.database, rig.issue.Key))
	checkBinding := func() {
		t.Helper()
		var issue, key, author, branch string
		err := rig.database.Pool.QueryRow(t.Context(), `
			select issue_key, task_key, original_author, original_branch
			from workflow_task_pull_requests where repo = $1 and number = 73`, dispositionRepo).Scan(&issue, &key, &author, &branch)
		if err != nil || issue != rig.issue.Key || key != original.Key || author != "renovate[bot]" || branch != "deps/x" {
			t.Fatalf("bound pull returned issue %q, slot %q, author %q, branch %q, error %v", issue, key, author, branch, err)
		}
	}
	checkBinding()
	wantStatus(t, "refuse reassigning the same pull request without a transfer", selectVersion(2, "continued", false), http.StatusBadRequest)
	if got := workflow(); !reflect.DeepEqual(before, got) {
		t.Fatalf("refused binding changed the selected work: %+v", got)
	}

	accepted := wantStatus(t, "transfer the occupied slot and its verified pull request", selectVersion(2, "continued", true), http.StatusOK)
	selected := decodeBody[model.PlanRecord](t, accepted)
	if selected.Version == nil || *selected.Version != 2 || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "continued" ||
		selected.Tasks[0].Repository != dispositionRepo || selected.Tasks[0].PullRequest != 73 {
		t.Fatalf("selected plan lost the exact pull request or target binding: %+v", selected)
	}
	after := workflow()
	moved := taskSlotIn(t, after, "continued")
	if moved.Key != original.Key || moved.Attempt != attempt || moved.Cancelled ||
		!reflect.DeepEqual(originalAttempt, taskAttemptIn(t, after, attempt)) ||
		slices.ContainsFunc(after.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.ID == "original" }) {
		t.Fatalf("transfer changed the original slot or attempt: original %+v, moved %+v, workflow %+v", original, moved, after)
	}
	checkBinding()
	confirmation := map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding,
		"readiness_revision": rig.launchRevision(t, attempt), "repository": dispositionRepo, "pull_request": 73,
	}
	launchPath := "/runs/" + attempt + "/launches/1" + durableReportBind
	wantStatus(t, "refuse a reused binding at a different pull head",
		rig.call(t, http.MethodPut, launchPath, rig.daemon, withFields(confirmation, map[string]any{"revision": lifecycleNextHead})), http.StatusConflict)
	if got := workflow(); !reflect.DeepEqual(after, got) {
		t.Fatalf("wrong revision changed the transferred attempt: %+v", got)
	}
	wantStatus(t, "accept the original bound pull head after transfer",
		rig.call(t, http.MethodPut, launchPath, rig.daemon, withFields(confirmation, map[string]any{"revision": taskWorkflowHead})), http.StatusOK)
	wantStatus(t, "select a later edit of the same binding", selectVersion(3, "continued", false), http.StatusOK)
	replay := wantStatus(t, "replay the exact transfer after a later version", selectVersion(2, "continued", true), http.StatusOK)
	latest := workflow()
	latestPlan := readOriginalPullWorkflow(t, rig).Plan
	if replay.Body.String() != accepted.Body.String() || latestPlan == nil || latestPlan.Version == nil || *latestPlan.Version != 3 ||
		taskSlotIn(t, latest, "continued").Key != original.Key || calls.Load() != reads ||
		len(planEventsOf(t, rig.database, rig.issue.Key)) != events+2 {
		t.Fatalf("transfer replay changed the selected plan, original answer, binding reads, or event count: %s", replay.Body)
	}
	checkBinding()
}

func TestOutsideTeamConfirmsTransferredAttemptByStableKey(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), dispositionRepo)
	const prior = ":::plan_task{#original}\nImplement the original work.\n:::\n"
	const next = ":::plan_task{#continued}\nFinish the original work.\n:::\n"
	document := uploadVersionsTo(t, source.handler, source.issue.Key, "plan.md", prior, next)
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
		return source.call(t, http.MethodPut, path, source.daemon, body)
	}
	workflow := func() workflowstore.TaskWorkflow {
		return decodeBody[workflowstore.TaskWorkflow](t, wantStatus(t, "read outside custody on the source issue",
			source.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	}
	wantStatus(t, "select the original work", selectVersion(1, "original", false), http.StatusOK)
	original := taskSlotIn(t, workflow(), "original")
	taker, team := activeTaskTeam(t, source.routeTour)
	takePath := "/tasks/" + url.PathEscape(original.Key) + "/take"
	wantStatus(t, "refuse an outside take with the wrong role", source.call(t, http.MethodPost, takePath, taker.daemon,
		outsideTaskTakeBody(taker.issue.Key, team, original.ReadinessRevision, dispositionRepo, "reviewer")), http.StatusForbidden)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the outside team takes the original work",
		source.call(t, http.MethodPost, takePath, taker.daemon,
			outsideTaskTakeBody(taker.issue.Key, team, original.ReadinessRevision, dispositionRepo, "implementer")), http.StatusOK))
	before := taskAttemptIn(t, workflow(), grant.Attempt)
	if grant.TeamRun != team || before.TaskKey != original.Key || before.TeamIssue != taker.issue.Key || len(before.Launches) != 0 {
		t.Fatalf("original take must grant the exact slot to the outside team before first confirmation: %+v", before)
	}
	wantStatus(t, "transfer the taken work before its first confirmation", selectVersion(2, "continued", true), http.StatusOK)
	transferred := workflow()
	moved := taskSlotIn(t, transferred, "continued")
	if moved.Key != original.Key || moved.Attempt != grant.Attempt || !moved.LaunchReady ||
		!reflect.DeepEqual(before, taskAttemptIn(t, transferred, grant.Attempt)) {
		t.Fatalf("transfer changed the unconfirmed attempt: slot %+v, original attempt %+v", moved, before)
	}
	const currentSession = "session-transferred-current-architect"
	previous := taker.worker(t, "session-architect")
	current := taker.worker(t, currentSession)
	wantStatus(t, "replace the executing team's architect", taker.call(t, http.MethodPut, "/role-holder-session-set", taker.daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": currentSession}}}), http.StatusOK)
	launchPath := "/runs/" + grant.Attempt + "/launches/1"
	confirmation := map[string]any{
		"team_run": team, "session": current.Token, "binding_id": uuid.NewString(), "revision": taskWorkflowHead,
		"readiness_revision": source.launchRevision(t, grant.Attempt),
	}
	wantStatus(t, "refuse the outside confirmation in the wrong repository",
		source.call(t, http.MethodPut, launchPath, taker.daemon, withFields(confirmation, map[string]any{"repository": "acme/other"})),
		http.StatusConflict)
	wantStatus(t, "refuse the outside confirmation for the replaced architect session",
		source.call(t, http.MethodPut, launchPath, taker.daemon, withFields(confirmation, map[string]any{"session": previous.Token})),
		http.StatusForbidden)
	if got := taskAttemptIn(t, workflow(), grant.Attempt); !reflect.DeepEqual(before, got) {
		t.Fatalf("refused confirmations changed the transferred attempt: %+v", got)
	}
	result := decodeBody[report.Confirmation](t, wantStatus(t, "the current outside team confirms its exact transferred attempt",
		source.call(t, http.MethodPut, launchPath, taker.daemon, confirmation), http.StatusOK))
	if result.Placement == nil || result.Placement.Repository != dispositionRepo || result.Placement.Revision != taskWorkflowHead {
		t.Fatalf("confirmation lost the outside team's granted checkout: %+v", result)
	}
	receivePath := launchPath + "?task=" + url.QueryEscape(original.Key)
	wantStatus(t, "the confirmed architect receives work by the original stable key",
		source.call(t, http.MethodGet, receivePath, current, nil), http.StatusOK)
	wantStatus(t, "the prior session cannot receive the confirmed work",
		source.call(t, http.MethodGet, receivePath, previous, nil), http.StatusForbidden)
	final := workflow()
	held := taskSlotIn(t, final, "continued")
	attempt := taskAttemptIn(t, final, grant.Attempt)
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
		{name: "explicit-revision", revision: taskWorkflowHead},
		{name: "default-head", headReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// This fixture enables staged Proof writes for the authored workspace.
			source := newTaskWorkflowRig(t)
			assignIssue(t, source.handler, source.issue.Key, "alice")
			repo := source.architectureRepo(t)
			setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), repo)
			source.github.answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"full_name":%q,"default_branch":"trunk"}`, repo)
			})
			var headReads atomic.Int32
			source.github.answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/trunk", func(w http.ResponseWriter, _ *http.Request) {
				headReads.Add(1)
				fmt.Fprintf(w, `{"ref":"refs/heads/trunk","object":{"type":"commit","sha":%q}}`, taskWorkflowHead)
			})

			writeTaskApprovalSpec(t, source, source.issue, 2, "Implement the archive reader.")
			approveVersion(t, source.handler, source.issue.Document, "alice", 2)
			named := createIssueDocument(t, source.handler, source.issue.Key, "archive-scope.md",
				":::requirement{#scope}\nReturn only the archive titles.\n:::\n")
			awaitSettled(t, source.database, named.ID)
			approveVersion(t, source.handler, named.ID, "alice", 1)
			wantStatus(t, "hold the source work on its primary Spec", source.call(t, http.MethodPatch, "", tourPerson("alice"),
				map[string]any{"design_gates": []map[string]any{{"step": "spec", "artifact_id": source.issue.Document, "holds": true}}}), http.StatusOK)
			serves := "dispatch://" + source.issue.Key + "/spec#b-limit@v2 dispatch://" + source.issue.Key + "/artifact/" + named.Slug + "#b-scope@v1"
			markdown := func(task string) string {
				return fmt.Sprintf(":::plan_task{#%s role=\"implementer\" workspace=\"worktree\" serves=%q}\nImplement the archive reader.\n:::\n", task, serves)
			}
			document := uploadVersionsTo(t, source.handler, source.issue.Key, "plan.md", markdown("original"), markdown("continued"))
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
				return source.call(t, http.MethodPut, path, source.daemon, body)
			}
			wantStatus(t, "select the original task with both approved citations", selectVersion(1, "original", false), http.StatusOK)
			original := taskSlotIn(t, *readDependencyWorkflow(t, source).TaskWorkflow, "original")
			if !original.Ready || original.Key == "" {
				t.Fatalf("the approved source task is not ready to take: %+v", original)
			}
			taker, team := activeTaskTeam(t, source.routeTour)
			grant := decodeBody[taskTakeResult](t, wantStatus(t, "an authorized outside team takes the approved source work",
				source.call(t, http.MethodPost, "/tasks/"+url.PathEscape(original.Key)+"/take", taker.daemon,
					outsideTaskTakeBody(taker.issue.Key, team, original.ReadinessRevision, repo, "implementer")), http.StatusOK))
			wantStatus(t, "transfer the attempt while both citations are approved", selectVersion(2, "continued", true), http.StatusOK)
			transferred := readDependencyWorkflow(t, source).TaskWorkflow
			before := taskSlotIn(t, *transferred, "continued")
			held := taskAttemptIn(t, *transferred, grant.Attempt)
			if before.Key != original.Key || before.Attempt != grant.Attempt || !before.LaunchReady ||
				held.TeamIssue != taker.issue.Key || held.Definition.ID != "original" || len(held.Launches) != 0 {
				t.Fatalf("the transfer must preserve the unconfirmed outside attempt and its original definition: slot %+v, attempt %+v", before, held)
			}

			revoked := reviewDocument(t, source.handler, named.ID, "alice", "changes_requested", "Revise the separately cited archive scope.")
			if revoked.Version != 1 || revoked.State != "changes_requested" {
				t.Fatalf("the separate citation must lose its exact approval: %+v", revoked)
			}
			if reviews := listReviews(t, source.handler, source.issue.Document); len(reviews) != 1 || reviews[0].Version != 2 || reviews[0].State != "approved" {
				t.Fatalf("revoking the cited artifact changed the primary Spec approval: %+v", reviews)
			}
			current := taskSlotIn(t, *readDependencyWorkflow(t, source).TaskWorkflow, "continued")
			if current.LaunchReady || current.ReadinessRevision <= before.ReadinessRevision || current.Attempt != grant.Attempt {
				t.Fatalf("revoking the citation did not hold the transferred launch: before %+v, current %+v", before, current)
			}
			observeHeld := func(revision int64) *httptest.ResponseRecorder {
				input := withFields(takeTaskBody(team, uuid.NewString(), revision), map[string]any{
					"team_issue": taker.issue.Key, "architect_session": "session-architect", "held_attempt": grant.Attempt,
				})
				return source.call(t, http.MethodPost, "/tasks/"+url.PathEscape(original.Key)+"/take", taker.daemon, input)
			}
			if response := observeHeld(current.ReadinessRevision); response.Code != http.StatusConflict ||
				!strings.Contains(response.Body.String(), "still needs its spec approval") {
				t.Errorf("held grant read after revocation = %d %s, want the current Spec approval hold", response.Code, response.Body.String())
			}
			worker := taker.worker(t, "session-transferred-cited-work")
			launchPath := "/runs/" + grant.Attempt + "/launches/1"
			body := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
				Revision: tc.revision, ReadinessRevision: current.ReadinessRevision}
			reads := headReads.Load()
			refused := wantStatus(t, "the fresh confirmation still needs the transferred task's cited approval",
				source.call(t, http.MethodPut, launchPath, taker.daemon, body), http.StatusConflict)
			if code, reason := refusalOf(t, refused); code != apicode.RunReportConflict.Name() || !strings.Contains(reason, "still needs its spec approval") {
				t.Fatalf("confirmation refused with %s %s, want a current Spec approval hold", code, reason)
			}
			if got := taskAttemptIn(t, *readDependencyWorkflow(t, source).TaskWorkflow, grant.Attempt); len(got.Launches) != 0 || headReads.Load() != reads {
				t.Fatalf("a refused confirmation wrote launches %+v or read the checkout head %d times", got.Launches, headReads.Load()-reads)
			}
			approveVersion(t, source.handler, named.ID, "alice", 1)
			body.ReadinessRevision = source.launchRevision(t, grant.Attempt)
			if body.ReadinessRevision <= current.ReadinessRevision {
				t.Fatalf("reapproval did not advance the transferred slot from revision %d", current.ReadinessRevision)
			}
			observed := decodeBody[taskTakeResult](t, wantStatus(t, "reapproval makes the original held grant readable",
				observeHeld(body.ReadinessRevision), http.StatusOK))
			if observed != grant {
				t.Fatalf("held grant after reapproval = %+v, want %+v", observed, grant)
			}
			result := decodeBody[report.Confirmation](t, wantStatus(t, "reapproval permits confirmation of the same transferred attempt",
				source.call(t, http.MethodPut, launchPath, taker.daemon, body), http.StatusOK))
			want := report.Placement{Workspace: "worktree", PlaceKey: source.issue.Key + "/" + original.Key, Repository: repo, Revision: taskWorkflowHead}
			if result.Placement == nil || *result.Placement != want || headReads.Load()-reads != tc.headReads {
				t.Fatalf("reapproved confirmation returned placement %+v after %d head reads, want %+v after %d", result.Placement, headReads.Load()-reads, want, tc.headReads)
			}
			wantStatus(t, "the worker receives the reapproved launch by the original stable key",
				source.call(t, http.MethodGet, launchPath+"?task="+url.QueryEscape(original.Key), worker, nil), http.StatusOK)
		})
	}
}
