//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func (tour *RouteTour) ProjectOf(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	var project string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select project_key from issues where key = $1`, issue.Key).Scan(&project); err != nil {
		t.Fatalf("read the project of %s: %v", issue.Key, err)
	}
	return project
}

func (tour *RouteTour) IssueIn(t *testing.T, project string) apitest.TourIssue {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": "A second toured issue", "spec": "# Spec\n\nAnother passage the tour reads.", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue in %s: %d %s", project, created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	AwaitSettled(t, tour.Database, issue.Document)
	return issue
}

func (tour *RouteTour) ContinuedPageToken(t *testing.T, pattern string, first TourRequest) (string, uuid.UUID) {
	t.Helper()
	route := tour.RequireMounted(t, http.MethodGet, pattern)
	resp := tour.Send(t, route, first, "")
	if resp.Code != http.StatusOK {
		t.Fatalf("first page of %s: answered %d %s, want 200", pattern, resp.Code, resp.Body.String())
	}
	_, token := apitest.NextLinkOf(t, resp)
	return token.Encode(), token.ID
}

func (tour *RouteTour) LegionState(t *testing.T, issue apitest.TourIssue) {
	t.Helper()
	project := tour.ProjectOf(t, issue)
	apitest.NameLegionDaemon(t, tour.Handler, project, "http://legion-tour.example:13370")
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	for field, value := range map[string]string{
		legion.FieldPhase:                     `"awaiting_person"`,
		legion.FieldSlot:                      `0`,
		legion.ClaimFieldPrefix + "architect": `"working"`,
		legion.ClaimFieldPrefix + "planner":   `"idle"`,
		legion.FieldWaitingOn:                 `{"kind":"ask","ask":"6f1c0f8e-3d4b-4a8e-9f51-2b7c1d9e0a11","since":"2026-11-20T08:30:00Z"}`,
	} {
		apitest.SeedLegionObservation(t, tour.Database, project, issue.Key, field, value, at)
	}
	apitest.SeedLegionObservation(t, tour.Database, project, legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": ["`+
		issue.Key+`"], "waiting": ["`+project+`-7", "`+issue.Key+`"], "blocked": [{"issue": "`+issue.Key+`", "blockedBy": ["`+
		project+`-9"]}]}`, at)
	apitest.SeedLegionRead(t, tour.Database, project, at, "")
}

func TourStatusChild(t *testing.T, tour *RouteTour, parent apitest.TourIssue) {
	t.Helper()
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": tour.ProjectOf(t, parent), "parent": parent.Key, "title": "A descendant to move with its parent",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create a child of %s: %d %s", parent.Key, response.Code, response.Body.String())
	}
	AwaitSettled(t, tour.Database, apitest.DecodeBody[apitest.TourIssue](t, response).Document)
}

func (tour *RouteTour) Claim(t *testing.T, issue apitest.TourIssue) {
	t.Helper()
	apitest.ClaimIssue(t, tour.Handler, issue.Key, map[string]any{}, "alice")
}

func (tour *RouteTour) Decision(t *testing.T, issue apitest.TourIssue) (block, sum string) {
	t.Helper()
	tour.IssueDocument(t, issue.Key, "choices.md", ":::decision{#keep-the-tour-short}\nThe tour reads one decision and keeps it.\n:::\n")
	read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/decisions", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the decisions of %s: %d %s", issue.Key, read.Code, read.Body.String())
	}
	decisions := apitest.DecodeBody[issues.IssueDecisionsForTest](t, read).Decisions
	if len(decisions) != 1 {
		t.Fatalf("the decisions of %s are %+v, want the one the tour wrote", issue.Key, decisions)
	}
	return decisions[0].BlockID, decisions[0].TextSHA256
}

func (tour *RouteTour) Result(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	tour.IssueDocument(t, issue.Key, "verification.md", apitest.TourChecks)
	recorded := RecordResult(t, tour.Handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result on %s: %d %s", issue.Key, recorded.Code, recorded.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
}

func (tour *RouteTour) SubscribeToIssue(t *testing.T, key string) string {
	t.Helper()
	project, named := contracts.IssueProject(key)
	if !named {
		t.Fatalf("%s is no issue key", key)
	}
	return tour.subscriber(t, project, contracts.LegacyDispatchIssueSubject(key, ">"))
}

func (tour *RouteTour) subscriber(t *testing.T, project, topic string) string {
	t.Helper()
	session := "session-tour-subscriber-" + uuid.NewString()[:8]
	tour.Set(t, sidebyside.State{Interests: &sidebyside.Interests{Session: session, Topics: []string{topic}}})
	apitest.SeedExec(t, tour.Database, "record "+session+" in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	return session
}
