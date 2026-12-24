package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func publishDesignGatesResponse(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issueKey+"/design-gates", body, "agent-token")
}

func publishDesignGates(t *testing.T, handler http.Handler, issueKey string, gates []issueDesignGate) issueDesignGates {
	t.Helper()
	response := publishDesignGatesResponse(t, handler, issueKey, map[string]any{"gates": gates, "actor": sessionActor()})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", gates, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueDesignGates](t, response)
}

func recordedDesignGates(t *testing.T, handler http.Handler, issueKey string) []issueDesignGate {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		DesignGates []issueDesignGate `json:"design_gates"`
	}](t, response).DesignGates
}

func setIssueStatus(t *testing.T, handler http.Handler, issueKey, status string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issueKey,
		map[string]string{"status": status}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", issueKey, status, response.Code, response.Body.String())
	}
}

func issueEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	types := []string{}
	for _, event := range issueEvents(t, handler, issueKey) {
		types = append(types, event.Type)
	}
	return types
}

func createDesignGateChild(t *testing.T, handler http.Handler, project, parent, title string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "parent": parent, "force": true,
		"spec": "# Child\n\nThe child's own design, as approved.\n",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the child of %s: status=%d body=%s", parent, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, response)
}

func supersededByEdit(t *testing.T, handler http.Handler, artifactID, markdown string, approved int) *supersededApproval {
	t.Helper()
	superseded := editAdviceDocument(t, handler, artifactID, markdown).SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
		t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d",
			superseded, approved+1, approved)
	}
	return superseded
}

func requireNoDesignGates(t *testing.T, superseded *supersededApproval, what string) {
	t.Helper()
	if len(superseded.DesignGates) != 0 {
		t.Fatalf("%s reports design_gates %#v, want none", what, superseded.DesignGates)
	}
}

func designGateEditRequest(t *testing.T, artifactID, markdown string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"actor": adviceSessionActor("session-editor"),
		"ops":   []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
	})
	if err != nil {
		t.Fatalf("encode the edit: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

func TestTwoDesignGatePublishesOfOneIssueAtOnceLeaveOneWholeSet(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	createAdviceProject(t, handler, "DGATE")
	issue := createAdviceIssue(t, handler, "DGATE", "Racing publishes", nil).Key
	sets := [][]issueDesignGate{
		{{Step: model.GatedStepCriteria, ArtifactID: "artifact-a"}},
		{{Step: model.GatedStepSpec, ArtifactID: "artifact-b"}},
	}
	for round := range 20 {
		publishDesignGates(t, handler, issue, []issueDesignGate{
			{Step: model.GatedStepCriteria, ArtifactID: "artifact-z"},
			{Step: model.GatedStepSpec, ArtifactID: "artifact-z"},
		})
		codes := make([]int, 2)
		answers := make([][]issueDesignGate, 2)
		var start, done sync.WaitGroup
		start.Add(1)
		for index, set := range sets {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				response := publishDesignGatesResponse(t, handler, issue, map[string]any{"gates": set, "actor": sessionActor()})
				codes[index] = response.Code
				if response.Code == http.StatusOK {
					answers[index] = decodeBody[issueDesignGates](t, response).Gates
				}
			}()
		}
		start.Done()
		done.Wait()
		stored := recordedDesignGates(t, handler, issue)
		if !slices.Equal(stored, sets[0]) && !slices.Equal(stored, sets[1]) {
			t.Errorf("round %d: the issue records %v, want exactly %v or %v", round+1, stored, sets[0], sets[1])
		}
		for index, set := range sets {
			if codes[index] != http.StatusOK {
				t.Errorf("round %d: publish %d answered %d, want 200", round+1, index, codes[index])
			} else if !slices.Equal(answers[index], set) {
				t.Errorf("round %d: publish %d of %v answered %v, want the set it stored", round+1, index, set, answers[index])
			}
		}
	}
}

func TestADesignGateRowOfTheDecisionsStepIsIgnored(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	createAdviceProject(t, handler, "DROW")
	if _, err := database.Pool.Exec(ctx, `update projects set gated_steps = array['decisions'] where key = 'DROW'`); err != nil {
		t.Fatalf("store the project's list as the release before published it: %v", err)
	}
	spec := "# Design\n\nThe design, as approved.\n"
	issue := createAdviceIssue(t, handler, "DROW", "Gated before the release", &spec)
	publishDesignGates(t, handler, issue.Key, []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}})
	if _, err := database.Pool.Exec(ctx, `insert into design_gates (issue, step, artifact_id) values ($1, 'decisions', $2)`,
		issue.Key, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("store a row of the decisions step as the release before wrote it: %v", err)
	}
	decisionsRows := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from design_gates where issue = $1 and step = 'decisions'`, issue.Key).Scan(&count); err != nil {
			t.Fatalf("count the decisions rows: %v", err)
		}
		return count
	}

	specOnly := []issueDesignGate{{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID}}
	if got := recordedDesignGates(t, handler, issue.Key); !slices.Equal(got, specOnly) {
		t.Fatalf("%s records %#v beside a row of the decisions step, want the spec's row alone %#v", issue.Key, got, specOnly)
	}
	approved := approveAdviceDocument(t, handler, issue.PrimaryArtifactID)
	superseded := supersededByEdit(t, handler, issue.PrimaryArtifactID, "A sentence the gate had not seen.", approved)
	if want := []supersededApprovalGate{{Issue: issue.Key, Step: model.GatedStepSpec}}; !slices.Equal(superseded.DesignGates, want) {
		t.Fatalf("the superseded-approval advice names %#v, want %#v: the spec step alone, on a list of the decisions step alone read as [spec]",
			superseded.DesignGates, want)
	}
	if rows := decisionsRows(); rows != 1 {
		t.Fatalf("%s holds %d rows of the decisions step after the reads, want the one stored: no read deletes it", issue.Key, rows)
	}
	projects := decodeBody[[]model.Project](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice"))
	for _, project := range projects {
		if project.Key == "DROW" && !slices.Equal(project.GatedSteps, []string{model.GatedStepSpec}) {
			t.Fatalf("the project list reads DROW's stored [decisions] as %v, want [spec]", project.GatedSteps)
		}
	}

	published := publishDesignGates(t, handler, issue.Key, []issueDesignGate{
		{Step: "decisions", ArtifactID: issue.PrimaryArtifactID},
		{Step: model.GatedStepSpec, ArtifactID: issue.PrimaryArtifactID},
	})
	if !slices.Equal(published.Gates, specOnly) || decisionsRows() != 0 {
		t.Fatalf("a publish holding the decisions step answered %#v and left %d rows of it, want %#v and none",
			published.Gates, decisionsRows(), specOnly)
	}
}
