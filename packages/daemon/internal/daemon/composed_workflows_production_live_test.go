//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const composedSubsetTask = "contribution"

func composedProductionControl(name string) bool {
	return os.Getenv("LEGION_E2E_COMPOSED_PRODUCTION_CONTROL") == name
}

func (f *composedOutside) selectSubsetPlan(source scratchIssue, prior string, missingTool bool) (artifact, plan string) {
	f.t.Helper()
	ids := []string{composedSubsetTask, "remaining"}
	tasks := []map[string]any{composedOutsideTask("remaining", composedSubsetTask)}
	if prior != "" {
		ids = append(ids, prior)
		tasks = append(tasks, composedOutsideTask(prior), composedOutsideTask(composedSubsetTask, prior))
	} else {
		tasks = append(tasks, composedOutsideTask(composedSubsetTask))
	}
	if missingTool {
		const id = "missing-tool"
		task := composedOutsideTask(id)
		task["model"] = "unavailable-composed-model"
		ids = append(ids, id)
		tasks = append(tasks, task)
	}
	markdown := composedPlanMarkdown(ids...)
	for _, id := range ids {
		check := id + "-check"
		markdown += composedCheckMarkdown(source.Key, check, id)
		tasks = append(tasks, composedCheckingTask(check, id))
	}
	artifact = f.home.uploadDocument(source.Key, "plan.md", markdown)
	return artifact, f.ownerPlan("source-plan", source.Key, artifact, 1, tasks...)
}

func (f *composedOutside) requireSubsetRepositoryRefusal(issue string, slot composedOutsideSlot, team composedTeam) {
	f.t.Helper()
	body := team.takeOf(issue, "example-org/contributor", "implementer", slot.ReadinessRevision)
	path := composedTakePath(issue, slot.Key)
	answer := f.callWith(f.clients[team.rig], "access-bypass", http.MethodPost, path, body, http.StatusConflict)
	var refused struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(answer, &refused); err != nil || refused.Code != "TASK_TAKE_SUPERSEDED" {
		f.t.Fatalf("the wrong repository did not get a final Take refusal: %s (%v)", answer, err)
	}
	body["current_architect_session"] = team.architectSession
	reply := f.callWith(f.clients[team.rig], "access-settlement", http.MethodPost,
		strings.TrimSuffix(path, "/take")+"/take-settlement", body, http.StatusOK)
	var settled struct {
		RequestID string            `json:"request_id"`
		Grant     *report.TaskGrant `json:"grant"`
		Refusal   string            `json:"refusal"`
	}
	if err := json.Unmarshal(reply, &settled); err != nil || settled.Grant != nil || settled.Refusal == "" || settled.RequestID != body["request_id"] {
		f.t.Fatalf("the settlement did not retain the exact repository refusal: %s (%v)", reply, err)
	}
}

func (f *composedOutside) startSubset(team composedTeam, source string, slot composedOutsideSlot, exclude ...claim.Token) (api.TaskTakeResponse, composedWorker) {
	f.t.Helper()
	grant := f.requireDaemonTaskTake("subset-grant", team, source, slot)
	worker := f.worker(team.rig, source, claim.RoleImplementer, exclude...)
	held := f.workflow("subset-original-launch", source).slot(f.t, composedSubsetTask)
	f.assertStart(worker, source, held)
	if held.Key != slot.Key || held.Attempt != grant.Attempt || held.TeamRun != team.run || worker.start.TeamIssue != team.issue {
		f.t.Fatal("the subset grant and worker do not name the original task and executing team")
	}
	return grant, worker
}

func (f *composedOutside) bindSubsetChild(parent, source scratchIssue) string {
	f.t.Helper()
	parentPlan := uuid.NewString()
	child := map[string]any{"id": "delegated", "role": "implementer", "child_issue": source.Key, "merges": false}
	f.selectAs("parent-delegates-original", composedTeam{rig: f.home, issue: parent.Key}, parent.Key, parentPlan,
		composedPlanBody("default", "", 0, child), http.StatusOK)
	return parentPlan
}

func (f *composedOutside) readSubsetChild(label, parent, source, plan string) composedOutsideWorkflow {
	f.t.Helper()
	view := f.workflow(label+"-parent", parent)
	if view.Plan == nil || view.Plan.ID != plan || len(view.Plan.Tasks) != 1 || view.Plan.Tasks[0].ChildIssue != source {
		f.t.Fatal("the parent view does not identify the selected original child")
	}
	slot := view.slot(f.t, "delegated")
	if slot.Child == nil || slot.Child.Issue != source || slot.Attempt != "" {
		f.t.Fatal("the parent view dropped its child link or created a second attempt")
	}
	return f.workflow(label+"-canonical-child", slot.Child.Issue)
}
