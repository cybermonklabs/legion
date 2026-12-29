package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestACheckStateNamesNoHiddenResult settles a check that a tester passes on a visible issue and a reviewer on an issue of another
// project below it: at one head while nothing is hidden from anybody, and at the next once something is. Then either the other
// project is private, or every project is public and a limited person is not on its list. The first event says nothing of where its
// results were recorded, and a person who will not see the other project reads it as it is stored. So does an event of a head that
// both passed on the visible issue, and that one stays whole for every reader afterwards. Then whoever does not see the other
// project reads both states with the tester and that result alone, in v1, in v2, on the live feed and in its replay, and whoever
// sees it reads both results. No reader is told where a result was recorded. A limited member has no live feed.
func TestACheckStateNamesNoHiddenResult(t *testing.T) {
	t.Parallel()
	const vault, outsider, limited = "VAULT", "outsider@example.com", "limited@example.com"
	for name, hides := range map[string]struct {
		private bool
		from    []string
	}{
		"a private project":                     {true, []string{outsider, limited}},
		"everything public, one limited person": {false, []string{limited}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesTwoChecks)
			created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": vault, "name": vault}, "alice")
			requireTaken(t, "create the other project", created, http.StatusCreated)
			hidden := createdIssue(t, "file the issue in it", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": vault, "title": "Hidden work", "parent": rig.issue, "force": true}, "alice")).Key
			seedMember(t, rig.database, rig.served.deps, outsider, "full", "")
			states := checkStateReads{rig: rig}

			both := map[string]decidedState{}
			for number, of := range map[int]struct{ head, reviewedOn string }{70: {eachHeadH1, hidden}, 72: {eachHeadH4, rig.issue}} {
				by, stored := states.settle(t, of.head, states.review(t, number, of.head, of.reviewedOn))
				both[of.head] = by
				if saysResultSources(stored) {
					t.Errorf("with nothing hidden the stored event says where its results were recorded: %s", stored)
				}
				var compact bytes.Buffer
				if err := json.Compact(&compact, stored); err != nil {
					t.Fatal(err)
				}
				if got := states.first(t, outsider)[of.head]; !bytes.Equal(got, compact.Bytes()) {
					t.Errorf("with nothing hidden %s reads %s, want the stored %s", outsider, got, compact.Bytes())
				}
			}

			// An agent on the shared token writes on no issue of a private project, so the reviewer passes before that.
			reviewed := states.review(t, 71, eachHeadH3, hidden)
			seedMember(t, rig.database, rig.served.deps, limited, "restricted", ciJobProject)
			if hides.private {
				accessWrite(t, rig.database, "make the other project private", func(tx pgx.Tx) error {
					by := model.Actor{Kind: "user", ID: "alice"}
					if _, _, err := access.SetOwner(t.Context(), tx, rig.served.deps.Events, vault, by.ID, by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, vault, model.ProjectPrivate, by)
					return err
				})
			}
			server := httptest.NewServer(rig.handler)
			testcleanup.Add(t, server.Close)
			after := eventHead(t, rig.database)
			requireNoLiveFeed(t, server, asUser(limited))
			live := map[string]*socketClient{}
			for _, login := range []string{"alice", outsider} {
				live[login] = dialEvents(t, server, rig.database, asUser(login))
				subscribeEvents(t, live[login], "events", nil)
			}
			later, stored := states.settle(t, eachHeadH3, reviewed)
			both[eachHeadH3] = later
			if !saysResultSources(stored) {
				t.Errorf("the stored event does not say where its results were recorded: %s", stored)
			}
			last := rig.fileIssue(t, "End of the states")

			for _, login := range []string{"alice", outsider, limited} {
				t.Run(login, func(t *testing.T) {
					whole := !slices.Contains(hides.from, login)
					second := map[string]decidedState{eachHeadH3: later}
					requireDecidedStates(t, "v1", states.first(t, login), both, whole)
					response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/events", nil, login)
					requireTaken(t, "read the events in v2", response, http.StatusOK)
					requireDecidedStates(t, "v2", yesesOfK1(t, decodeBody[page[json.RawMessage]](t, response).Items), both, whole)
					for _, log := range []string{"/api/v1/events/log", "/api/v2/events"} {
						response := dispatchRequest(t, rig.handler, http.MethodGet, log, nil, login)
						requireTaken(t, "read "+log, response, http.StatusOK)
						if !strings.Contains(response.Body.String(), model.CheckStateChangedEventType) || saysResultSources(response.Body.Bytes()) {
							t.Errorf("%s lacks the states, or tells where a result was recorded: %s", log, response.Body)
						}
					}
					if live[login] == nil {
						return
					}
					requireDecidedStates(t, "the live feed", yesesOfK1(t, eventsUntilIssue(t, live[login], last)), second, whole)
					replay := dialEvents(t, server, rig.database, asUser(login))
					if start := subscribeEventsStart(t, replay, "events", &after); !start.ReplayComplete {
						t.Fatalf("the resume skipped the backlog: %+v", start)
					}
					requireDecidedStates(t, "the replay", yesesOfK1(t, eventsUntilIssue(t, replay, last)), second, whole)
				})
			}
		})
	}
}

// decidedState is the results that make k1 a yes at one head. visible says that both were recorded on the visible issue.
type decidedState struct {
	tested, reviewed string
	visible          bool
}

type checkStateReads struct{ rig *checkStatesRig }

// review opens a pull request with head and records the reviewer's pass of k1 there.
func (r checkStateReads) review(t *testing.T, number int, head, reviewedOn string) decidedState {
	t.Helper()
	writeHead(t, r.rig.database, ciJobRepository, number, head, "open", r.rig.issue)
	settleOwed(t, r.rig)
	return decidedState{
		reviewed: eachHeadResult(t, r.rig.handler, reviewedOn, "k1", "reviewer", "pass", head),
		visible:  reviewedOn == r.rig.issue,
	}
}

// settle records the tester's pass beside the review, which makes k1 a yes, and returns the event of that.
func (r checkStateReads) settle(t *testing.T, head string, by decidedState) (decidedState, json.RawMessage) {
	t.Helper()
	by.tested = eachHeadResult(t, r.rig.handler, r.rig.issue, "k1", "tester", "pass", head)
	settled := eventsOfCheck(settleOwed(t, r.rig), "k1", head)
	if len(settled) != 1 || settled[0].state() != model.PassStandsYes {
		t.Fatalf("the passes of k1 at %s settle as %v, want one yes", head, eventLines(settled))
	}
	return by, settled[0].Raw
}

func (r checkStateReads) first(t *testing.T, login string) map[string]json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, r.rig.handler, http.MethodGet, "/api/v1/issues/"+r.rig.issue+"/events", nil, login)
	requireTaken(t, login+"'s read of the events in v1", response, http.StatusOK)
	return yesesOfK1(t, decodeBody[[]json.RawMessage](t, response))
}

func saysResultSources(raw []byte) bool {
	return bytes.Contains(raw, []byte(contracts.CheckResultSourcesField))
}

// yesesOfK1 is the payload of each event that tells a yes of k1, by its head.
func yesesOfK1(t *testing.T, events []json.RawMessage) map[string]json.RawMessage {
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
		if saysResultSources(event.Payload) {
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

func requireDecidedStates(t *testing.T, where string, states map[string]json.RawMessage, want map[string]decidedState, whole bool) {
	t.Helper()
	for head, by := range want {
		roles, results := []string{"tester"}, []string{by.tested}
		if whole || by.visible {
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
