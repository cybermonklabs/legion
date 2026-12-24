package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

type issueEngineResponse struct {
	RunEpoch  int64  `json:"run_epoch"`
	Mode      string `json:"mode"`
	ModeEpoch int64  `json:"mode_epoch"`
}

func readIssueEngineResponse(t *testing.T, handler http.Handler, key, mode string) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		resp := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues/"+key, nil, "alice")
		if resp.Code != http.StatusOK {
			t.Fatalf("read %s %s: status=%d body=%s", version, key, resp.Code, resp.Body)
		}
		var state issueEngineResponse
		if err := json.Unmarshal(resp.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		want := issueEngineResponse{RunEpoch: 1, Mode: mode, ModeEpoch: 1}
		if state != want {
			t.Errorf("read %s %s engine state = %#v, want %#v", version, key, state, want)
		}
	}
}

func TestIssueReadCarriesTheInitialEngineEpochs(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	key := createTestIssue(t, handler, "EPOCH", "Read the initial workflow identity")
	readIssueEngineResponse(t, handler, key, "a1")
}

func TestProjectDefaultModeAppliesOnlyToNewIssues(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	existing := createTestIssue(t, handler, "MODES", "Already created before the mode change")
	createTestProject(t, handler, "BYSTANDER")

	path := "/api/v2/projects/MODES"
	patch := map[string]any{"default_mode": "a2"}
	refused := sessionRequest(t, handler, http.MethodPatch, path, map[string]any{
		"default_mode": "a2", "actor": sessionActor(),
	})
	if refused.Code != http.StatusForbidden {
		t.Errorf("session without project administration: status=%d body=%s", refused.Code, refused.Body)
	}
	stillA1 := createdIssue(t, "create after the refused change", createIssueUnder(t, handler, "MODES", "Created after the refused change", "", nil)).Key
	readIssueEngineResponse(t, handler, stillA1, "a1")
	changed := dispatchRequest(t, handler, http.MethodPatch, path, patch, "alice")
	if changed.Code != http.StatusOK {
		t.Fatalf("project operator changes its default: status=%d body=%s", changed.Code, changed.Body)
	}
	for _, version := range []string{"v1", "v2"} {
		create := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{
			"project": "MODES", "title": "Issue born in the new mode from " + version, "force": true,
		}, "alice")
		if create.Code != http.StatusCreated {
			t.Fatalf("create via %s: status=%d body=%s", version, create.Code, create.Body)
		}
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(create.Body.Bytes(), &issue); err != nil {
			t.Fatal(err)
		}
		readIssueEngineResponse(t, handler, issue.Key, "a2")
	}
	readIssueEngineResponse(t, handler, existing, "a1")
	other := createdIssue(t, "create in another project", createIssueUnder(t, handler, "BYSTANDER", "Another project still starts in A1", "", nil)).Key
	readIssueEngineResponse(t, handler, other, "a1")
}

func TestProjectModeRequiresTheActualOperatorBinding(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const operator = "engine-project-operator"
	project := brokerTestProject
	path := "/api/v2/projects/" + project
	payload := map[string]string{"default_mode": "a2"}
	register := func(token, session string) {
		identity := personScopedTokenAnswer(rig.caller.jkt)
		identity.Session = session
		rig.broker.Says(token, identity)
	}
	register("operator-token", operator)
	register("foreign-token", "foreign-project-operator")
	register("architect-token", "architect-session")
	register("worker-token", "worker-session")
	rig.publishRevision(t, otherControllerProject, new("foreign-project-operator"), 1)
	issue := rig.issue(t, project, "Exercise an issue holder's grant", nil)
	roles := rig.send(t, "daemon-"+project, http.MethodPut, "/api/v1/issues/"+issue.Key+"/role-holders", map[string]any{
		"holders": []issueRoleHolder{{Role: "architect", Session: "architect-session"}, {Role: "implementer", Session: "worker-session"}},
	})
	requireTaken(t, "publish proven role holders", roles, http.StatusOK)
	for _, token := range []string{"operator-token", "foreign-token", "architect-token", "worker-token"} {
		refusal := rig.send(t, token, http.MethodPatch, path, payload)
		if refusal.Code != http.StatusForbidden {
			t.Errorf("%s was not refused: status=%d body=%s", token, refusal.Code, refusal.Body)
		}
	}
	rig.publishRevision(t, project, new(operator), 1)
	allowed := rig.send(t, "operator-token", http.MethodPatch, path, payload)
	requireTaken(t, "the project's bound operator changes its default", allowed, http.StatusOK)
	mode := decodeBody[struct {
		DefaultMode string `json:"default_mode"`
	}](t, allowed).DefaultMode
	if mode != "a2" {
		t.Fatalf("the operator's patch answered default_mode=%q", mode)
	}
}
