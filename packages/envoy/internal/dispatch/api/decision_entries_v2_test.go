package api

// decision_entries_v2_test.go holds R10 of dispatch://INFRA-4771 (check c-decision-entries): GET
// /api/v2/issues/{key}/decisions answers entries, the members and order GET
// /api/v1/issues/{key}/decisions answers since #4173, from the same read (decisionEntries), whole
// beside every page of items, and the answer holds to dispatch-openapi-v2.json.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The spec of c-decision-entries' issue: a requirement, an ask alice declines with a note (a1) and
// an open ask (a2). The agent's decision d1, with its reading g1, is added to it after.
const (
	entriesV2Spec = ":::requirement{#r1}\nOne.\n:::\n\n" +
		":::ask{#a1 urgency=\"low\" multiple=\"false\"}\nWhich logo?\n\n- Blue: The old one\n- Red: A new one\n:::\n\n" +
		":::ask{#a2 urgency=\"high\" multiple=\"false\"}\nWho owns the rollout?\n\n- Ops: The ops team\n- Dev: The service team\n:::\n"
	entriesV2DeclineNote = "Not mine to choose: ask the brand lead."
	entriesV2Words       = "REST for every service this quarter."
	entriesV2Reading     = "The agent reads it as REST for the public services."
)

// entriesMember is the entries member of a decisions read as the answer wrote it, failing t where
// the answer holds none.
func entriesMember(t *testing.T, what string, response *httptest.ResponseRecorder) json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
		t.Fatalf("%s answers %s, which is no JSON object: %v", what, response.Body.String(), err)
	}
	entries, held := members["entries"]
	if !held {
		t.Fatalf("%s answers no entries member: %s", what, response.Body.String())
	}
	return entries
}

// entryNodes is the node of each entry, in the order entries holds them, written kind:id.
func entryNodes(entries []decisionEntry) []string {
	nodes := make([]string, 0, len(entries))
	for _, entry := range entries {
		nodes = append(nodes, entryKey(entry))
	}
	return nodes
}

// c-decision-entries. The issue's spec holds an agent's decision with a reading under it (d1, g1),
// an open ask (a2) and an ask alice declined (a1). GET /api/v2/issues/{key}/decisions answers the
// entries GET /api/v1/issues/{key}/decisions answers, byte for byte, so with the same members in
// the same order, with and without `Dispatch-Trees: 1`, on its first page and on a page past it,
// and each answer holds to dispatch-openapi-v2.json. The entries hold the three kinds: the
// decision as agent, with its readings and its decided_by, the open ask as person, and the
// declined ask as declined.
func TestBothVersionsAnswerTheSameDecisionEntries(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", entriesV2Spec)
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	settleIssue(t, documents, issue.Key)
	declined, open := blockAskID(t, handler, issue.Key, "a1"), blockAskID(t, handler, issue.Key, "a2")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+declined+"/decline",
		map[string]any{"note": entriesV2DeclineNote}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("alice declines a1: status=%d body=%s", response.Code, response.Body.String())
	}
	decision := "::::decision{#d1 shaped=\"dispatch://" + issue.Key + "/spec#b-r1\" uncertainty=\"low\" " +
		"uncertainty_reason=\"A client that needs streaming would change it.\"}\n" + entriesV2Words + "\n\n" +
		":::reading{#g1}\n" + entriesV2Reading + "\n:::\n::::\n"
	agentEdit(t, handler, spec.id, latestVersion(t, database, spec.id).Number+1,
		map[string]string{"op": "insert", "after": "end", "markdown": decision})
	settleIssue(t, documents, issue.Key)

	v1Target := "/api/v1/issues/" + issue.Key + "/decisions"
	v2Target := "/api/v2/issues/" + issue.Key + "/decisions"
	route := mountedV2Route(t, http.MethodGet, "/api/v2/issues/{key}/decisions")
	contract := newTourContract(t)
	for _, trees := range []bool{false, true} {
		v1 := entriesMember(t, "GET /api/v1/issues/{key}/decisions", treesRequest(t, handler, v1Target, trees))
		var v1Entries []decisionEntry
		if err := json.Unmarshal(v1, &v1Entries); err != nil {
			t.Fatalf("decode the /api/v1 entries %s: %v", v1, err)
		}
		decisionNode := refs.BlockNodeKind + ":" + spec.address("d1")
		if trees && len(requireEntry(t, v1Entries, "the agent's decision", decisionNode).TextTree) == 0 {
			t.Fatalf("GET /api/v1/issues/{key}/decisions with trees answers no text_tree on the decision: %s", v1)
		}
		for _, page := range []string{"", "?limit=1&offset=1"} {
			name := map[bool]string{false: "without trees", true: "with trees"}[trees] + ", page " + page
			t.Run(name, func(t *testing.T) {
				response := treesRequest(t, handler, v2Target+page, trees)
				contract.hold(t, route, response)
				v2 := entriesMember(t, "GET /api/v2/issues/{key}/decisions"+page, response)
				var v2Entries []decisionEntry
				if err := json.Unmarshal(v2, &v2Entries); err != nil {
					t.Fatalf("decode the /api/v2 entries %s: %v", v2, err)
				}
				if !bytes.Equal(v2, v1) {
					t.Errorf("GET /api/v2/issues/{key}/decisions%s answers the entries of the nodes %v, and /api/v1 those of %v; want the same entries, members and order:\n/api/v2: %s\n/api/v1: %s",
						page, entryNodes(v2Entries), entryNodes(v1Entries), v2, v1)
				}

				agent := requireEntry(t, v2Entries, "the agent's decision", decisionNode)
				if agent.Kind != "agent" || len(agent.Readings) == 0 || agent.Readings[0].Node.ID != spec.address("g1") ||
					agent.DecidedBy == nil || agent.DecidedBy.ID == "" {
					t.Errorf("the /api/v2 entry of the agent's decision = %s, want kind agent, its reading %s and its decided_by",
						asJSON(t, agent), spec.address("g1"))
				}
				if asked := requireEntry(t, v2Entries, "the open ask", graphstore.KindAsk+":"+open); asked.Kind != "person" ||
					asked.AnswerState == nil || *asked.AnswerState != "open" {
					t.Errorf("the /api/v2 entry of the open ask = %s, want kind person, open", asJSON(t, asked))
				}
				if refusal := requireEntry(t, v2Entries, "the declined ask", graphstore.KindAsk+":"+declined); refusal.Kind != "declined" ||
					!refusal.Declined || refusal.DeclinedNote == nil || *refusal.DeclinedNote != entriesV2DeclineNote {
					t.Errorf("the /api/v2 entry of the declined ask = %s, want kind declined, declined, with the note %q",
						asJSON(t, refusal), entriesV2DeclineNote)
				}
			})
		}
	}
}
