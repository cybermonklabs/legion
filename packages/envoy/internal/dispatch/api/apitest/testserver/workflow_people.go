//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func ReadPeopleSnapshot(t *testing.T, tour *RouteTour, issue apitest.TourIssue, caller TourCaller) apitest.PeopleSnapshotRead {
	t.Helper()
	read := PeopleRequest(t, tour, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", caller, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("workflow people snapshot unavailable for %s: status=%d body=%s", issue.Key, read.Code, read.Body.String())
	}
	snapshot := apitest.DecodeBody[apitest.PeopleSnapshotRead](t, read)
	if snapshot.People == nil {
		t.Fatalf("workflow snapshot for %s has no people field: %s", issue.Key, read.Body.String())
	}
	return snapshot
}

func PeopleRequest(t *testing.T, tour *RouteTour, method, path string, caller TourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	return tour.Serve(tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}}), TourRequest{As: caller, Body: body}, ""))
}

func PeopleSession(t *testing.T, tour *RouteTour, issue apitest.TourIssue, session string) TourCaller {
	t.Helper()
	caller := NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects, answer.Session = []string{core.LegionProjectOfForTest(issue.Key)}, session
	tour.BrokerSays(session, answer)
	return TourCaller{Token: session, Broker: caller}
}

func PeopleAskEvent(t *testing.T, tour *RouteTour, issue, ask, kind string) apitest.PeopleTestSource {
	t.Helper()
	var source apitest.PeopleTestSource
	err := tour.Database.Pool.QueryRow(t.Context(), `
		select id, seq, created_at, actor from events
		where issue_key = $1 and type = $2 and payload->>'id' = $3
	`, issue, kind, ask).Scan(&source.ID, &source.Seq, &source.At, &source.Actor)
	if err != nil {
		t.Fatalf("read real %s for %s: %v", kind, ask, err)
	}
	if source.ID <= 0 || source.Seq <= 0 || source.At.IsZero() {
		t.Fatalf("real %s for %s has incomplete provenance: %+v", kind, ask, source)
	}
	return source
}

type PeopleReviewFixture struct {
	Tour      *RouteTour
	Issue     apitest.TourIssue
	Architect TourCaller
	Daemon    TourCaller
	Person    TourCaller
	Path      string
}

func NewPeopleReviewFixture(t *testing.T) PeopleReviewFixture {
	t.Helper()
	tour := NewRouteTour(t)
	issue := tour.Issue(t)
	return PeopleReviewFixtureFor(t, tour, issue, apitest.TourSession, PeopleSession(t, tour, issue, apitest.TourSession))
}

func PeopleReviewFixtureFor(t *testing.T, tour *RouteTour, issue apitest.TourIssue, session string, architect TourCaller) PeopleReviewFixture {
	t.Helper()
	path := "/api/v2/issues/" + issue.Key
	daemon := OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	PublishPeopleArchitect(t, tour, issue.Key, session, daemon)
	return PeopleReviewFixture{Tour: tour, Issue: issue, Architect: architect, Daemon: daemon, Person: TourPerson("alice"), Path: path}
}

func PublishPeopleArchitect(t *testing.T, tour *RouteTour, issue, session string, daemon TourCaller) {
	t.Helper()
	apitest.WantStatus(t, "publish architect", PeopleRequest(t, tour, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", daemon, map[string]any{
		"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: session}},
		"actor":   map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue)},
	}), http.StatusOK)
}

func (f PeopleReviewFixture) Open(t *testing.T) model.Ask {
	t.Helper()
	return apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "open ask", PeopleRequest(t, f.Tour, http.MethodPost, f.Path+"/asks",
		f.Architect, map[string]string{"question": "Which branch should ship?"}), http.StatusCreated))
}

func (f PeopleReviewFixture) Declaration(t *testing.T, ask model.Ask, wait string, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"ask_id": ask.ID, "ask_revision": PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened").Seq}
	for key, value := range extra {
		body[key] = value
	}
	return PeopleRequest(t, f.Tour, http.MethodPut, f.Path+"/workflow/waits/"+wait, f.Architect, body)
}

func (f PeopleReviewFixture) Wait(t *testing.T) (model.Ask, string) {
	t.Helper()
	ask, wait := f.Open(t), uuid.NewString()
	apitest.WantStatus(t, "declare the ask wait", f.Declaration(t, ask, wait, nil), http.StatusOK)
	return ask, wait
}

func (f PeopleReviewFixture) Answer(t *testing.T, ask model.Ask, caller TourCaller, text string, prior *time.Time) model.Ask {
	t.Helper()
	body := map[string]any{"state": "answered", "text": text, "expected_edited_at": nil}
	if prior != nil {
		body["expected_answer_at"] = prior.Format(time.RFC3339Nano)
	}
	return apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "answer the ask", PeopleRequest(t, f.Tour, http.MethodPut,
		"/api/v2/asks/"+ask.ID+"/state", caller, body), http.StatusOK))
}

func (f PeopleReviewFixture) RequireOwed(t *testing.T, wait string, source apitest.PeopleTestSource) {
	t.Helper()
	got := ReadPeopleSnapshot(t, f.Tour, f.Issue, f.Architect).People
	at := slices.IndexFunc(got.Waits, func(w apitest.PeopleTestWait) bool { return w.ID == wait })
	if at < 0 || got.Waits[at].Answer == nil || got.Waits[at].Answer.ID != source.ID ||
		got.Waits[at].Answer.Seq != source.Seq || got.Waits[at].Answer.Actor.ID != source.Actor.ID ||
		!got.Waits[at].Answer.At.Equal(source.At) {
		t.Fatalf("wait %s has no matching person action at %+v: %+v", wait, source, got.Waits)
	}
	if !slices.ContainsFunc(got.Notices, func(n struct {
		ID        string `json:"id"`
		Recipient string `json:"recipient"`
		Attempt   int    `json:"attempt"`
		SourceID  string `json:"source_id"`
	}) bool {
		return n.ID == wait && n.Recipient == "role:architect"
	}) {
		t.Fatalf("architect isn't owed the wait %s action: %+v", wait, got.Notices)
	}
}
