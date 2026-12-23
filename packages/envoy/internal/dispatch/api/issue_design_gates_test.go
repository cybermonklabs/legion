package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// publishDesignGatesResponse publishes on one issue the way the deployment's daemon does: over the
// credential the deployment configured, which acts for a machine and holds no personal scope. The
// body is given whole, so a row can send what a daemon never would.
func publishDesignGatesResponse(t *testing.T, handler http.Handler, issueKey string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return agentRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issueKey+"/design-gates", body, "agent-token")
}

// publishDesignGates publishes an issue's whole set of gates and answers what the route stored.
func publishDesignGates(t *testing.T, handler http.Handler, issueKey string, gates []issueDesignGate) issueDesignGates {
	t.Helper()
	response := publishDesignGatesResponse(t, handler, issueKey, map[string]any{"gates": gates, "actor": sessionActor()})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", gates, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueDesignGates](t, response)
}

// recordedDesignGates reads an issue's stored set back off GET /api/v1/issues/{key}, which is where
// a reader of Dispatch finds what each of the issue's gated steps records, rather than off the
// answer the publish gave back.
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

// setIssueStatus moves an issue to one status of the lifecycle, as a person moves it in the
// dashboard; closeIssue is the `done` case of it, with the answer's own check beside it.
func setIssueStatus(t *testing.T, handler http.Handler, issueKey, status string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issueKey,
		map[string]string{"status": status}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", issueKey, status, response.Code, response.Body.String())
	}
}

// issueEventTypes is the issue's activity as a reader of it sees it, by event type, so a publish
// that moved that feed can be told from one that left it where it was.
func issueEventTypes(t *testing.T, handler http.Handler, issueKey string) []string {
	t.Helper()
	types := []string{}
	for _, event := range issueEvents(t, handler, issueKey) {
		types = append(types, event.Type)
	}
	return types
}

// A daemon older than holds publishes each entry with its step and its document alone, and the
// route stores such an entry with holds null (the older daemon's row of
// TestDesignGateRecordDecidesTheSupersededApprovalAdvice). So the contract a client is generated
// from takes an entry with no holds, while each entry the route answers carries one: the entry of
// the publish's body requires its step and its document and not holds, and the entry of the
// answer requires all three. PATCH /api/v2/issues/{key} writes the same set as its design_gates
// member, each entry the publish's own, so the /api/v2 document says the same of that member.
func TestADesignGateEntryOfAPublishMayLeaveOutHolds(t *testing.T) {
	t.Parallel()
	for _, written := range []struct {
		version        apiVersion
		body, property string
	}{
		{apiV1, "IssueDesignGatesInput", "gates"},
		{apiV2, "PatchIssueV2Input", "design_gates"},
	} {
		_, document := readOpenAPI(t, written.version)
		schema := func(name string) map[string]any {
			t.Helper()
			var read map[string]any
			if err := json.Unmarshal(document.Components.Schemas[name], &read); err != nil {
				t.Fatalf("read the /api/v%d schema %s: %v", written.version, name, err)
			}
			return read
		}
		properties, _ := schema(written.body)["properties"].(map[string]any)
		gates, _ := properties[written.property].(map[string]any)
		items, _ := gates["items"].(map[string]any)
		ref, _ := items["$ref"].(string)
		entry, found := strings.CutPrefix(ref, "#/components/schemas/")
		if !found {
			t.Fatalf("/api/v%d %s.%s holds %v, want a list of one named schema", written.version, written.body, written.property, gates)
		}
		if got, want := openAPIRequiredOf(t, entry, schema(entry)), []string{"artifact_id", "step"}; !slices.Equal(got, want) {
			t.Fatalf("an entry of the /api/v%d write (%s) requires %v, want %v: the route takes an entry with no holds and stores it as null",
				written.version, entry, got, want)
		}
		if got, want := openAPIRequiredOf(t, "IssueDesignGate", schema("IssueDesignGate")), []string{"artifact_id", "holds", "step"}; !slices.Equal(got, want) {
			t.Fatalf("an entry of the /api/v%d answer (IssueDesignGate) requires %v, want %v: every entry the route answers carries holds",
				written.version, got, want)
		}
	}
}

// The publish replaces the issue's whole set, so two publishes of one issue at the same time leave
// one of the two sets, whole, and never a mix, and each answers the set it stored: the same rule as
// the role-holder publish (issue_role_holders.go), whose acceptance found the mix. Twenty rounds,
// because one round can pass by the order the two happen to run in.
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
