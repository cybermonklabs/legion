package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAcceptanceLegionItemNamesItsSelectedPlanDocument(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	if response := rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"labels": []string{"legion"}}); response.Code != http.StatusOK {
		t.Fatalf("label issue: %d %s", response.Code, response.Body)
	}
	const block = ":::plan_task{#build steps=\"implementer\"}\nBuild it.\n:::\n"
	plan := createIssueDocument(t, rig.handler, issue, "plan.md", block)
	if response := issueDocumentUpload(t, rig.handler, issue, "plan.md", block+"\nVersion not yet selected.\n"); response.Code != http.StatusCreated {
		t.Fatalf("make a newer document version: %d %s", response.Code, response.Body)
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	const planID = "cea96600-f8bc-44bd-93dd-6414f2d02110"
	path := "/api/v1/issues/" + issue + "/plans/" + planID
	if response := rig.serve(caller.presenting(t, http.MethodPut, path, "daemon", map[string]any{
		"generation": 3, "source": "owner", "artifact_id": plan.ID, "version": 1,
		"tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}},
	})); response.Code != http.StatusOK {
		t.Fatalf("select plan version 1: %d %s", response.Code, response.Body)
	}
	response := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+issue+"/items", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read items: %d %s", response.Code, response.Body)
	}
	got := decodeBody[struct {
		Items []struct {
			ID           string                  `json:"item_id"`
			Kind         string                  `json:"kind"`
			PlanDocument *model.StepPlanDocument `json:"plan_document"`
		} `json:"items"`
	}](t, response)
	if len(got.Items) != 1 || got.Items[0].Kind != "legion" || got.Items[0].ID != planID+"/build" {
		t.Fatalf("probe did not reach the selected Legion item: %s", response.Body)
	}
	document := got.Items[0].PlanDocument
	if document == nil || document.ArtifactID != plan.ID || document.Version != 1 {
		t.Fatalf("selected item plan_document = %+v; want artifact %s version 1, not the live document's version 2", document, plan.ID)
	}
}

func TestLegionItemNamesItsPlanAndTaskWithoutADocumentBlock(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	base := "/api/v2/issues/" + issue
	if response := rig.asPerson(t, http.MethodPatch, base, map[string]any{"labels": []string{"legion"}}); response.Code != http.StatusOK {
		t.Fatalf("label issue: %d %s", response.Code, response.Body)
	}
	createIssueDocument(t, rig.handler, issue, "plan.md", ":::plan_task{#organize}\nOrganize a review.\n:::\n")
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	const planID = "5ec5fc72-63cc-45c9-8730-49e47563e239"
	path := "/api/v1/issues/" + issue + "/plans/" + planID
	if response := rig.serve(caller.presenting(t, http.MethodPut, path, "daemon", map[string]any{
		"generation": 3, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}},
	})); response.Code != http.StatusOK {
		t.Fatalf("select the default plan: %d %s", response.Code, response.Body)
	}
	response := rig.asPerson(t, http.MethodGet, base+"/items", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read items: %d %s", response.Code, response.Body)
	}
	got := decodeBody[struct {
		Items []struct {
			ID     string          `json:"item_id"`
			Kind   string          `json:"kind"`
			Block  string          `json:"block_id"`
			PlanID json.RawMessage `json:"plan_id"`
			TaskID json.RawMessage `json:"task_id"`
		} `json:"items"`
	}](t, response)
	if len(got.Items) != 2 || got.Items[0].Kind != "legion" || got.Items[1].Kind != "owner" || got.Items[1].Block != "organize" {
		t.Fatalf("expected the Legion default task and an owner item: %s", response.Body)
	}
	task, owner := got.Items[0], got.Items[1]
	if task.Block != "" || task.ID != planID+"/default" || string(task.PlanID) != `"`+planID+`"` || string(task.TaskID) != `"default"` {
		t.Errorf("expected the default task's plan_id and task_id without a block_id or a changed item_id: %s", response.Body)
	}
	if owner.PlanID != nil || owner.TaskID != nil {
		t.Errorf("owner item must omit plan_id and task_id: %s", response.Body)
	}
}
