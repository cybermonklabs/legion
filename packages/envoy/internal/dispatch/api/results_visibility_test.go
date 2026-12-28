package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func dialEvents(t *testing.T, server *httptest.Server, database *store.Store, header http.Header) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=event-privacy-test", header).
		servedBy(database).read()
}

func eventsUntilIssue(t *testing.T, client *socketClient, last string) []json.RawMessage {
	t.Helper()
	var events []json.RawMessage
	for {
		frame, event := nextEvent(t, client, "events")
		if event.IssueKey != nil && *event.IssueKey == last && event.Type == "issue.created" {
			return events
		}
		events = append(events, frame.Event)
	}
}

// TestResultEventsConcealThePrivateRecordingIssue records and retracts a result on a visible issue and one on a hidden issue, both
// for the visible issue's check, whose log holds all four events. Whoever does not see the hidden issue finds neither its result
// nor the retraction in the list of results, the issue's events, the live feed or its replay, and still finds the visible issue's.
// A member of both projects finds all of it, with each recording issue and each reason.
func TestResultEventsConcealThePrivateRecordingIssue(t *testing.T) {
	t.Parallel()
	const outsider, limited = "outsider@example.com", "limited@example.com"
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	parent := rig.issue(t, brokerTestProject, "Visible issue with verification", nil)
	child := rig.issue(t, privateTestProject, "Private recording issue", map[string]any{"parent": parent})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	rig.makePrivate(t)

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	type reader struct {
		name   string
		sees   bool
		get    func(t *testing.T, path string) *httptest.ResponseRecorder
		header func(t *testing.T) http.Header
	}
	person := func(name, login string, sees bool) reader {
		return reader{
			name: name, sees: sees,
			get: func(t *testing.T, path string) *httptest.ResponseRecorder {
				t.Helper()
				return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			},
			header: func(*testing.T) http.Header { return asUser(login) },
		}
	}
	readers := []reader{
		person("a member of both projects", brokerTestPerson, true),
		person("a full member outside", outsider, false),
		person("a limited member", limited, false),
		{
			name: "a token of the visible project",
			get: func(t *testing.T, path string) *httptest.ResponseRecorder {
				t.Helper()
				return rig.send(t, scopedToken, http.MethodGet, path, nil)
			},
			header: func(t *testing.T) http.Header {
				return rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
			},
		},
	}
	dial := func(t *testing.T, as reader) *socketClient {
		t.Helper()
		return dialEvents(t, server, rig.database, as.header(t))
	}
	after := eventHead(t, rig.database)
	live := make([]*socketClient, len(readers))
	for index, as := range readers {
		live[index] = dial(t, as)
		subscribeEvents(t, live[index], "events", nil)
	}

	type recording struct{ id, issue, reason string }
	record := func(issue, reason string) recording {
		t.Helper()
		body := resultBody("k1", "pass", headCommit, nil)
		delete(body, "role")
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
		requireTaken(t, "record a result against the visible issue's check", response, http.StatusCreated)
		id := decodeBody[recordedResult](t, response).Result.ID
		if id == "" {
			t.Fatalf("result has no ID: %s", response.Body)
		}
		retract := rig.asPerson(t, http.MethodPost, "/api/v1/results/"+id+"/retract", map[string]any{"reason": reason})
		requireTaken(t, "retract the result "+id, retract, http.StatusCreated)
		return recording{id, issue, reason}
	}
	visible := record(parent, "The visible result was mistaken.")
	hidden := record(child, "The hidden result was mistaken.")
	last := rig.issue(t, brokerTestProject, "End of the results", nil)

	requireEvents := func(t *testing.T, sees bool, events []json.RawMessage) {
		t.Helper()
		tells := func(kind string, of recording) string {
			told := kind + " " + of.id + " recorded on " + of.issue + " for " + parent
			if kind == "result.retracted" {
				told += ": " + of.reason
			}
			return told
		}
		want := []string{tells("result.recorded", visible), tells("result.retracted", visible)}
		if sees {
			want = append(want, tells("result.recorded", hidden), tells("result.retracted", hidden))
		}
		var got []string
		for _, raw := range events {
			var event feedEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(event.Type, "result.") {
				continue
			}
			var fields struct {
				Result     string `json:"result_id"`
				Issue      string `json:"issue"`
				CheckIssue string `json:"check_issue"`
				Reason     string `json:"reason"`
			}
			if err := json.Unmarshal(event.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			told := event.Type + " " + fields.Result + " recorded on " + fields.Issue + " for " + fields.CheckIssue
			if fields.Reason != "" {
				told += ": " + fields.Reason
			}
			got = append(got, told)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("the result events are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	for index, as := range readers {
		t.Run(as.name, func(t *testing.T) {
			list := as.get(t, "/api/v1/issues/"+parent+"/results")
			requireTaken(t, "list the results of the visible issue", list, http.StatusOK)
			for _, result := range []recording{visible, hidden} {
				want := as.sees || result == visible
				for _, text := range []string{result.id, result.reason} {
					if shown := strings.Contains(list.Body.String(), text); shown != want {
						t.Errorf("the list of results shows %q: %t, want %t: %s", text, shown, want, list.Body)
					}
				}
			}

			path := "/issues/" + parent + "/events"
			first := as.get(t, "/api/v1"+path)
			requireTaken(t, "read the visible issue's events in v1", first, http.StatusOK)
			requireEvents(t, as.sees, decodeBody[[]json.RawMessage](t, first))
			second := as.get(t, "/api/v2"+path)
			requireTaken(t, "read the visible issue's events in v2", second, http.StatusOK)
			events := decodeBody[page[json.RawMessage]](t, second)
			requireEvents(t, as.sees, events.Items)
			if events.Total != len(events.Items) {
				t.Errorf("v2 counts %d events and lists %d", events.Total, len(events.Items))
			}

			requireEvents(t, as.sees, eventsUntilIssue(t, live[index], last))
			replay := dial(t, as)
			if start := subscribeEventsStart(t, replay, "events", &after); !start.ReplayComplete {
				t.Fatalf("the resume skipped the backlog: %+v", start)
			}
			requireEvents(t, as.sees, eventsUntilIssue(t, replay, last))
		})
	}
}
