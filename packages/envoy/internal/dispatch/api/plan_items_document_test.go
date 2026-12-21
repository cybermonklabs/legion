package api

import (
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
