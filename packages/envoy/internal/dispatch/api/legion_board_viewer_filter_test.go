package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const boardMember = "bob@example.com"

var viewerFilter = regexp.MustCompile(` AND has\(CAST\(\[[^\]]*\] AS Array\(String\)\), project\)`)

func withoutViewerFilter(t *testing.T, target string) string {
	t.Helper()
	target = strings.TrimRight(target, "/") + "/"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		statement := viewerFilter.ReplaceAllString(string(body), "")
		if statement == string(body) {
			t.Errorf("control: the board sent a statement that holds no viewer's filter to cut out:\n%s", body)
		}
		forward, err := http.NewRequestWithContext(r.Context(), r.Method, target+"?"+r.URL.RawQuery, strings.NewReader(statement))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		forward.Header = r.Header.Clone()
		answer, err := http.DefaultClient.Do(forward)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = answer.Body.Close() }()
		for name, values := range answer.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(answer.StatusCode)
		_, _ = io.Copy(w, answer.Body)
	}))
	testcleanup.Add(t, proxy.Close)
	return proxy.URL
}

func storeBoardTimelines(t *testing.T, eventStore *telemetrytest.Store, now time.Time) {
	t.Helper()
	at := func(hours int) string {
		return now.Add(-time.Duration(hours) * time.Hour).Format("2006-01-02 15:04:05.000")
	}
	var rows strings.Builder
	for _, issue := range []struct{ project, key string }{{"INFRA", "INFRA-1"}, {"VAULT", "VAULT-1"}} {
		row, err := json.Marshal(map[string]any{
			"project": issue.project, "issue_key": issue.key, "computed_at": at(1),
			"visits": []map[string]any{{"issue_type": "bug", "stage": "implementer", "visit": 1, "started_at": at(3), "ended_at": at(2), "minutes": 60}},
			"segments": []map[string]any{{"issue_type": "bug", "position": 1, "from_at": at(3), "to_at": at(2), "minutes": 60,
				"kind": "stage", "segment": "implementer"}},
			"life": map[string]any{"issue_type": "bug", "filed_at": at(3), "done_at": nil},
		})
		if err != nil {
			t.Fatal(err)
		}
		rows.Write(row)
		rows.WriteByte('\n')
	}
	if err := eventStore.Client(telemetrytest.Admin).Exec(t.Context(),
		"INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, life, computed_at) FORMAT JSONEachRow\n"+rows.String()); err != nil {
		t.Fatalf("store INFRA-1's and VAULT-1's timelines: %v", err)
	}
}

func newBoardNumbersRig(t *testing.T, filtered bool) http.Handler {
	t.Helper()
	eventStore := telemetrytest.Start(t, telemetrytest.EnvOptions())
	eventStore.Migrate(t)
	eventStore.GrantReaders(t)
	now := time.Now().UTC()
	storeBoardTimelines(t, eventStore, now)
	url := eventStore.URL
	if !filtered {
		url = withoutViewerFilter(t, url)
	}
	handler, database, deps := newTestServer(t, testServerOptions{
		telemetry: telemetry.NewReader(telemetry.Config{URL: url, Read: telemetrytest.DispatchReader}),
	})
	seedLegionProjects(t, handler, "INFRA", "VAULT")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	seedMember(t, database, deps, boardMember, "restricted", "INFRA")
	for _, key := range []string{
		seedLegionIssue(t, database, "INFRA", 1, "INFRA's issue", "a", nil, ""),
		seedLegionIssue(t, database, "VAULT", 1, "VAULT's issue", "a", nil, ""),
	} {
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	}
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")
	return handler
}

func boardIssueNumbers(t *testing.T, handler http.Handler, login string) map[string]int {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/INFRA/legion/board", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s's GET of INFRA's board: status=%d body=%s", login, response.Code, response.Body.String())
	}
	board := decodeBody[legionBoardResponse](t, response)
	if board.Telemetry.State != telemetryConfigured {
		t.Fatalf("%s's read of INFRA's board: telemetry state %q note %v, want configured", login, board.Telemetry.State, board.Telemetry.Note)
	}
	for _, key := range []string{"INFRA-1", "VAULT-1"} {
		legionCard(t, board, key)
	}
	rows := map[string]int{}
	for _, segment := range board.Telemetry.Segments {
		rows[segment.IssueKey]++
	}
	for _, stage := range board.Telemetry.Stages {
		rows[stage.IssueKey]++
	}
	return rows
}

func hiddenIssueNumbers(t *testing.T, handler http.Handler) int {
	t.Helper()
	rows := boardIssueNumbers(t, handler, boardMember)
	if rows["INFRA-1"] != 2 {
		t.Errorf("INFRA's board shows %s %d rows of INFRA-1's numbers, want its segment and its stage visit", boardMember, rows["INFRA-1"])
	}
	return rows["VAULT-1"]
}

// A limited member's board shows no number of a hidden project: boardMember, named on INFRA alone,
// reads INFRA's board, whose daemon reports INFRA-1 and VAULT-1, an issue of VAULT, a private
// project hidden from them, and the board carries INFRA-1's segment and stage visit and nothing of
// VAULT-1; alice, who sees VAULT, reads VAULT-1's two rows on the same board, so it has numbers to
// hide. The read reaches the event store as Dispatch's read login, and the viewer's projects reach
// it in the board's statements alone. TestTheBoardWithoutTheViewersFilterShowsTheHiddenProjectsNumbers
// is the control.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestALimitedMembersBoardShowsNoNumberOfAHiddenProject(t *testing.T) {
	handler := newBoardNumbersRig(t, true)
	if hidden := hiddenIssueNumbers(t, handler); hidden != 0 {
		t.Errorf("INFRA's board shows %s, a restricted member who does not see VAULT, %d rows of VAULT-1's numbers, want none", boardMember, hidden)
	}
	if rows := boardIssueNumbers(t, handler, "alice"); rows["VAULT-1"] != 2 {
		t.Errorf("INFRA's board shows alice, who sees VAULT, %d rows of VAULT-1's numbers, want its segment and its stage visit", rows["VAULT-1"])
	}
}

// The control of TestALimitedMembersBoardShowsNoNumberOfAHiddenProject: with the viewer's filter
// cut out of each statement the board sends the event store (withoutViewerFilter), the restricted
// member's board shows VAULT-1's numbers, so that test's check fails.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheBoardWithoutTheViewersFilterShowsTheHiddenProjectsNumbers(t *testing.T) {
	handler := newBoardNumbersRig(t, false)
	if hidden := hiddenIssueNumbers(t, handler); hidden == 0 {
		t.Errorf("control: without the viewer's filter, INFRA's board shows %s no row of VAULT-1's numbers, so the check cannot fail", boardMember)
	}
}
