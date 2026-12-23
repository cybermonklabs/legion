package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// projectTelemetryPageAnswer is the part of a project's Delivery or Pipeline answer a test reads:
// its project, whether the telemetry store was read, and the window or the days it covers.
type projectTelemetryPageAnswer struct {
	Project   string            `json:"project"`
	Telemetry telemetryStatus   `json:"telemetry"`
	Window    map[string]string `json:"window"`
	Days      []string          `json:"days"`
}

// projectTelemetryPageLists are the lists of each page's answer, which a read that did not reach
// the store answers empty.
var projectTelemetryPageLists = map[string][]string{
	"delivery": {"lead_times", "ci_runs"},
	"pipeline": {"ci_runs", "slowest_jobs", "failing_jobs", "lead_times"},
}

// readProjectTelemetryPage is login's GET of a project's page, through the test header identity.
func readProjectTelemetryPage(t *testing.T, rig *privateProjectRig, login, project, page string, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v2/projects/" + project + "/" + page
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), login))
}

// requireTelemetryNotConfigured holds a page's answer to 200 with telemetry not_configured, its
// note, and every list of the page empty.
func requireTelemetryNotConfigured(t *testing.T, what, page string, response *httptest.ResponseRecorder) projectTelemetryPageAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	answer := decodeBody[projectTelemetryPageAnswer](t, response)
	members := decodeBody[map[string]json.RawMessage](t, response)
	if answer.Telemetry.State != telemetryNotConfigured || answer.Telemetry.Note == nil || *answer.Telemetry.Note != "telemetry not configured" {
		t.Errorf("%s: telemetry=%s, want state not_configured with the note \"telemetry not configured\"", what, members["telemetry"])
	}
	for _, list := range projectTelemetryPageLists[page] {
		if string(members[list]) != "[]" {
			t.Errorf("%s: %s=%s, want an empty list", what, list, members[list])
		}
	}
	return answer
}

// TestAProjectsTelemetryPagesSayTelemetryNotConfiguredWithoutAReader: on a deployment with no
// telemetry reader, a project's Delivery and Pipeline reads answer 200, telemetry not_configured
// with the note a page shows in place of the numbers, and no number, to a person who sees the
// project, whether its owner or a restricted member listed on it. A restricted member who is not
// listed on a private project is answered 404 PROJECT_NOT_FOUND, byte for byte the answer for a
// project that does not exist, while its owner reads it.
func TestAProjectsTelemetryPagesSayTelemetryNotConfiguredWithoutAReader(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.makePrivate(t)
	const restricted = "carol@example.com"
	seedExec(t, rig.database, "a restricted member", `
		insert into people (email, member_kind) values ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, restricted)
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, brokerTestProject, access.PrincipalPerson, restricted, by); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	for _, page := range []string{"delivery", "pipeline"} {
		for _, read := range []struct{ login, project string }{
			{brokerTestPerson, brokerTestProject},
			{brokerTestPerson, privateTestProject},
			{restricted, brokerTestProject},
		} {
			what := read.login + " reads " + read.project + "'s " + page
			answer := requireTelemetryNotConfigured(t, what, page, readProjectTelemetryPage(t, rig, read.login, read.project, page, nil))
			if answer.Project != read.project {
				t.Errorf("%s: project=%q, want %q", what, answer.Project, read.project)
			}
		}
		hidden := readProjectTelemetryPage(t, rig, restricted, privateTestProject, page, nil)
		missing := readProjectTelemetryPage(t, rig, restricted, "NOPE", page, nil)
		requireRefused(t, hidden, http.StatusNotFound, apicode.ProjectNotFound.Name())
		requireRefused(t, missing, http.StatusNotFound, apicode.ProjectNotFound.Name())
		if hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s of a hidden project answers %s, want the missing project's %s", page, hidden.Body.String(), missing.Body.String())
		}
	}
}

// TestAProjectsTelemetryPagesReadTheirWindows: the Delivery read answers the window it was given,
// the Pipeline read the seven UTC days ending on at's day, and each refuses a window it cannot
// read 400 INVALID_QUERY.
func TestAProjectsTelemetryPagesReadTheirWindows(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})

	window := url.Values{"from": {"2026-12-01T00:00:00Z"}, "to": {"2026-12-08T12:00:00Z"}}
	delivery := requireTelemetryNotConfigured(t, "delivery over a window", "delivery",
		readProjectTelemetryPage(t, rig, brokerTestPerson, brokerTestProject, "delivery", window))
	if delivery.Window["from"] != "2026-12-01T00:00:00Z" || delivery.Window["to"] != "2026-12-08T12:00:00Z" {
		t.Errorf("delivery window=%v, want the window the query gave", delivery.Window)
	}
	pipeline := requireTelemetryNotConfigured(t, "pipeline at a time", "pipeline",
		readProjectTelemetryPage(t, rig, brokerTestPerson, brokerTestProject, "pipeline", url.Values{"at": {"2026-12-07T23:30:00+01:00"}}))
	want := []string{"2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"}
	if !slices.Equal(pipeline.Days, want) {
		t.Errorf("pipeline days=%v, want %v (the seven UTC days ending on at's UTC day)", pipeline.Days, want)
	}

	for _, refused := range []struct {
		page  string
		query url.Values
	}{
		{"delivery", url.Values{"from": {"yesterday"}}},
		{"delivery", url.Values{"from": {"2026-12-08T00:00:00Z"}, "to": {"2026-12-01T00:00:00Z"}}},
		{"delivery", url.Values{"from": {"2026-09-01T00:00:00Z"}, "to": {"2026-12-01T00:00:00Z"}}},
		{"pipeline", url.Values{"at": {"today"}}},
	} {
		response := readProjectTelemetryPage(t, rig, brokerTestPerson, brokerTestProject, refused.page, refused.query)
		requireRefused(t, response, http.StatusBadRequest, apicode.InvalidQuery.Name())
	}
}
