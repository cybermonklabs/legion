package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func newAdvancesEventWorld(t *testing.T, mixed, private bool) (hiddenParentWorld, *storetest.StatementRecorder) {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	recorder := &storetest.StatementRecorder{}
	srv := newRLSServer(t, database, rlsServerConfig{requestTracer: recorder})
	w := hiddenParentWorld{handler: srv.handler, database: database, served: srv.served}
	w.file(t)
	for _, id := range []string{"record-goal", "visible-goal"} {
		w.ok(t, "alice", http.MethodPost, "/api/v1/priorities", map[string]any{"id": id, "title": id}, http.StatusCreated)
	}
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-1", map[string]any{"advances": []string{"record-goal"}}, http.StatusOK)
	if mixed {
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-6", map[string]any{"advances": []string{"visible-goal"}}, http.StatusOK)
	}
	if private {
		makeRLSPrivate(t, database, srv.deps.Events, "PRIV")
	}
	return w, recorder
}

func eventAdvanceEntries(t *testing.T, payload []byte) []model.IssueAdvance {
	t.Helper()
	var issue model.Issue
	if err := json.Unmarshal(payload, &issue); err != nil {
		t.Fatal(err)
	}
	return issue.Advances
}

func requireEventAdvanceEntries(t *testing.T, what string, payload []byte, want []model.IssueAdvance) {
	t.Helper()
	if got := eventAdvanceEntries(t, payload); !slices.Equal(got, want) {
		t.Errorf("%s advances = %v, want %v: %s", what, got, want, payload)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	if _, held := fields["withheld"]; held {
		t.Errorf("%s has withheld: %s", what, payload)
	}
}

func requireIssueAdvances(t *testing.T, w hiddenParentWorld, key string, bob []model.IssueAdvance, alice []model.IssueAdvance) {
	t.Helper()
	for _, person := range []struct {
		login string
		want  []model.IssueAdvance
	}{{"bob", bob}, {"alice", alice}} {
		for _, version := range []string{"v1", "v2"} {
			target := "/api/" + version + "/issues/" + key
			response := w.ok(t, person.login, http.MethodGet, target, nil, http.StatusOK)
			requireEventAdvanceEntries(t, person.login+"'s "+target, response.Body.Bytes(), person.want)
		}
	}
}

// requireAdvancesFeeds checks every stored issue-state event, not only the last write.
func requireAdvancesFeeds(t *testing.T, w hiddenParentWorld, key string, recordVisibleAfter int64) {
	t.Helper()
	for _, login := range []string{"bob", "alice"} {
		for _, version := range []string{"v1", "v2"} {
			feed, _ := w.feedEvents(t, login, feedTarget(version, key))
			if len(feed) == 0 {
				t.Fatal("the feed has no events")
			}
			for id, event := range feed {
				if event.Type != "issue.created" && event.Type != "issue.updated" && event.Type != "issue.closed" {
					continue
				}
				stored := w.storedPayload(t, id)
				want := eventAdvanceEntries(t, stored)
				if login == "bob" && (recordVisibleAfter == 0 || id <= recordVisibleAfter) {
					want = slices.DeleteFunc(slices.Clone(want), func(entry model.IssueAdvance) bool { return entry.ID == "record-goal" })
				}
				requireEventAdvanceEntries(t, fmt.Sprintf("%s's %s event %d", login, version, id), event.Payload, want)
				if login == "alice" && !sameJSON(event.Payload, stored) {
					t.Errorf("alice's event %d differs from the stored payload", id)
				}
			}
		}
	}
}

func requireAdvancesPlacement(t *testing.T, w hiddenParentWorld, key, visible string) {
	t.Helper()
	for _, login := range []string{"bob", "alice"} {
		body := decodeBody[displaymodel.Priorities](t, w.ok(t, login, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK))
		unplaced := slices.ContainsFunc(body.WorkUnderNoPriority.Issues, func(issue model.PriorityIssue) bool { return issue.Key == key })
		if want := login == "bob" && visible == ""; unplaced != want {
			t.Errorf("%s's unplaced list contains %s = %t, want %t", login, key, unplaced, want)
		}
		for _, row := range body.Priorities {
			want := 0
			if row.ID == visible || (row.ID == "record-goal" && login == "alice") {
				want = 1
			}
			if got := row.Work.ByStatus["in_progress"]; got != want {
				t.Errorf("%s's priority %s counts %d in progress, want %d", login, row.ID, got, want)
			}
		}
	}
}

func TestAnOpenReadersAdvancesStopAtAHiddenIssue(t *testing.T) {
	t.Parallel()
	w, _ := newAdvancesEventWorld(t, false, true)
	w.ok(t, "bob", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"status": "in_progress"}, http.StatusOK)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"title": "Alice retitles the child"}, http.StatusOK)
	requireIssueAdvances(t, w, "PUBA-2", nil, []model.IssueAdvance{{ID: "record-goal", Inherited: true}})
	requireAdvancesFeeds(t, w, "PUBA-2", 0)
	requireAdvancesPlacement(t, w, "PUBA-2", "")
}

func TestAnOpenReadersAdvancesKeepTheVisibleSource(t *testing.T) {
	t.Parallel()
	w, _ := newAdvancesEventWorld(t, true, true)
	w.ok(t, "bob", http.MethodPatch, "/api/v1/issues/PUBA-5", map[string]any{"status": "in_progress"}, http.StatusOK)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-5", map[string]any{"title": "Alice retitles the grandchild"}, http.StatusOK)
	requireIssueAdvances(t, w, "PUBA-5", []model.IssueAdvance{{ID: "visible-goal", Inherited: true}}, []model.IssueAdvance{{ID: "record-goal", Inherited: true}, {ID: "visible-goal", Inherited: true}})
	requireAdvancesFeeds(t, w, "PUBA-5", 0)
	requireAdvancesPlacement(t, w, "PUBA-5", "visible-goal")
}

func TestEventAdvancesUseTheEventTimeAndBatchThePage(t *testing.T) {
	t.Parallel()
	w, recorder := newAdvancesEventWorld(t, true, true)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-5", map[string]any{"title": "T1 before the visible source"}, http.StatusOK)
	first := w.newestRecord(t, "PUBA-5", "issue.updated")
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-6", map[string]any{"advances": []string{"record-goal", "visible-goal"}}, http.StatusOK)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-5", map[string]any{"title": "T2 after the visible source"}, http.StatusOK)
	requireAdvancesFeeds(t, w, "PUBA-5", first.id)
	for _, login := range []string{"bob", "alice"} {
		for _, version := range []string{"v1", "v2"} {
			before := len(recorder.Statements())
			w.feedEvents(t, login, feedTarget(version, "PUBA-5"))
			walks := countStatements(recorder.Statements()[before:], eventAdvancesAtEvents)
			want := 0
			if login == "bob" {
				want = 1
			}
			if walks != want {
				t.Errorf("%s's %s page sent %d advances statements, want %d", login, version, walks, want)
			}
		}
	}
}

func TestAllPublicEventAdvancesKeepStoredBytesWithoutAWalk(t *testing.T) {
	t.Parallel()
	w, recorder := newAdvancesEventWorld(t, true, false)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-5", map[string]any{"title": "An all-public event"}, http.StatusOK)
	before := len(recorder.Statements())
	for _, version := range []string{"v1", "v2"} {
		w.requireFeedIsTheRecord(t, "bob", version, "PUBA-5")
	}
	if walks := countStatements(recorder.Statements()[before:], eventAdvancesAtEvents); walks != 0 {
		t.Errorf("the all-public feed sent %d advances walks, want none", walks)
	}
}

func TestALiveEventsAdvancesStopAtAHiddenIssue(t *testing.T) {
	t.Parallel()
	w := newSocketWorld(t, socketWorldOptions{})
	w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/priorities", map[string]any{"id": "record-goal", "title": "The live priority"}, http.StatusCreated)
	w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+w.issue[rlsHush], map[string]any{"advances": []string{"record-goal"}}, http.StatusOK)
	w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+w.issue[rlsOpen], map[string]any{"parent": w.issue[rlsHush]}, http.StatusOK)
	client := w.dial(t, rlsMember)
	subscribeEvents(t, client, "e", nil)
	const marker = "The live advances event"
	w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+w.issue[rlsOpen], map[string]any{"title": marker}, http.StatusOK)
	read := feedUntil(t, client, "e", marker)
	requireMarker(t, "bob's live feed", read)
	requireEventAdvanceEntries(t, "bob's live frame", read.events[len(read.events)-1].Payload, nil)
	stored := w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+w.issue[rlsOpen]+"/events", nil, http.StatusOK).Body.String()
	if !strings.Contains(stored, "record-goal") {
		t.Error("the owner's feed has no priority, so the live row proves nothing")
	}
}
