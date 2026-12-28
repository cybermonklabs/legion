package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestACheckStateNamesNoHiddenResult settles a check that a tester passes on a visible issue and a reviewer on an issue of another
// project below it: at one head while nothing is private, at the next once the other project is. The first event says nothing of
// where its results were recorded, and a person who will not see the other project reads it as it is stored. Then whoever does not
// see that project reads both states with the tester and that result alone, in v1, in v2, on the live feed and in its replay, and
// whoever sees it reads both results. No reader is told where a result was recorded.
func TestACheckStateNamesNoHiddenResult(t *testing.T) {
	t.Parallel()
	const vault, outsider, limited = "VAULT", "outsider@example.com", "limited@example.com"
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": vault, "name": vault}, "alice")
	requireTaken(t, "create the project to hide", created, http.StatusCreated)
	hidden := createdIssue(t, "file the hidden issue", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": vault, "title": "Hidden work", "parent": rig.issue, "force": true}, "alice")).Key
	seedMember(t, rig.database, rig.served.deps, outsider, "full", "")
	seedMember(t, rig.database, rig.served.deps, limited, "restricted", ciJobProject)

	type decided struct{ tested, reviewed string }
	settle := func(number int, head string) (decided, json.RawMessage) {
		t.Helper()
		writeHead(t, rig.database, ciJobRepository, number, head, "open", rig.issue)
		settleOwed(t, rig)
		by := decided{
			tested:   eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", head),
			reviewed: eachHeadResult(t, rig.handler, hidden, "k1", "reviewer", "pass", head),
		}
		settled := eventsOfCheck(settleOwed(t, rig), "k1", head)
		if len(settled) != 1 || settled[0].state() != model.PassStandsYes {
			t.Fatalf("the passes of k1 at %s settle as %v, want one yes", head, eventLines(settled))
		}
		return by, settled[0].Raw
	}
	sourced := func(raw json.RawMessage) bool { return bytes.Contains(raw, []byte(contracts.CheckResultSourcesField)) }
	statesOf := func(t *testing.T, events []json.RawMessage) map[string]json.RawMessage {
		t.Helper()
		states := map[string]json.RawMessage{}
		for _, raw := range events {
			var event feedEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type != model.CheckStateChangedEventType {
				continue
			}
			if sourced(event.Payload) {
				t.Errorf("the reader is told where a result was recorded: %s", event.Payload)
			}
			var state model.CheckStateChangedEventPayload
			if err := json.Unmarshal(event.Payload, &state); err != nil {
				t.Fatal(err)
			}
			if state.Check != nil && *state.Check == "k1" && state.State != nil && *state.State == model.PassStandsYes {
				states[state.Head] = event.Payload
			}
		}
		return states
	}
	path := "/issues/" + rig.issue + "/events"
	first := func(t *testing.T, login string) map[string]json.RawMessage {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1"+path, nil, login)
		requireTaken(t, login+"'s read of the events in v1", response, http.StatusOK)
		return statesOf(t, decodeBody[[]json.RawMessage](t, response))
	}

	earlier, stored := settle(70, eachHeadH1)
	if sourced(stored) {
		t.Errorf("with nothing private the stored event says where its results were recorded: %s", stored)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, stored); err != nil {
		t.Fatal(err)
	}
	if got := first(t, outsider)[eachHeadH1]; !bytes.Equal(got, compact.Bytes()) {
		t.Errorf("with nothing private %s reads %s, want the stored %s", outsider, got, compact.Bytes())
	}

	accessWrite(t, rig.database, "make the project private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, rig.served.deps.Events, vault, by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, vault, model.ProjectPrivate, by)
		return err
	})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	after := eventHead(t, rig.database)
	readers := []string{"alice", outsider, limited}
	live := make([]*socketClient, len(readers))
	for index, login := range readers {
		live[index] = dialEvents(t, server, rig.database, asUser(login))
		subscribeEvents(t, live[index], "events", nil)
	}
	later, stored := settle(71, eachHeadH3)
	if !sourced(stored) {
		t.Errorf("with a private project the stored event does not say where its results were recorded: %s", stored)
	}
	last := rig.fileIssue(t, "End of the states")

	for index, login := range readers {
		t.Run(login, func(t *testing.T) {
			requireStates := func(where string, states map[string]json.RawMessage, want map[string]decided) {
				t.Helper()
				for head, by := range want {
					roles, results := []string{"tester"}, []string{by.tested}
					if login == "alice" {
						roles, results = []string{"reviewer", "tester"}, []string{by.tested, by.reviewed}
						slices.Sort(results)
					}
					var shown model.CheckStateChangedEventPayload
					if raw := states[head]; raw == nil {
						t.Errorf("%s has no yes of k1 at %s", where, head)
						continue
					} else if err := json.Unmarshal(raw, &shown); err != nil {
						t.Fatal(err)
					}
					slices.Sort(shown.Roles)
					slices.Sort(shown.Results)
					if !slices.Equal(shown.Roles, roles) || !slices.Equal(shown.Results, results) {
						t.Errorf("%s shows %s, want the roles %v and the results %v", where, states[head], roles, results)
					}
				}
			}
			both, second := map[string]decided{eachHeadH1: earlier, eachHeadH3: later}, map[string]decided{eachHeadH3: later}
			requireStates("v1", first(t, login), both)
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2"+path, nil, login)
			requireTaken(t, "read the events in v2", response, http.StatusOK)
			requireStates("v2", statesOf(t, decodeBody[page[json.RawMessage]](t, response).Items), both)
			requireStates("the live feed", statesOf(t, eventsUntilIssue(t, live[index], last)), second)
			replay := dialEvents(t, server, rig.database, asUser(login))
			if start := subscribeEventsStart(t, replay, "events", &after); !start.ReplayComplete {
				t.Fatalf("the resume skipped the backlog: %+v", start)
			}
			requireStates("the replay", statesOf(t, eventsUntilIssue(t, replay, last)), second)
		})
	}
}
