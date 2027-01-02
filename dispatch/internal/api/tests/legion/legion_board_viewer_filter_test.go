//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/legion"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/telemetry"
	"github.com/cybermonklabs/legion/dispatch/internal/telemetry/telemetrytest"
)

const boardMember = "bob@example.com"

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

func newBoardNumbersRig(t *testing.T) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	options := telemetrytest.EnvOptions()
	options.Logger = envoybustest.Logger(t)
	eventStore := telemetrytest.Start(t, options)
	eventStore.MigrateSchema(t)
	eventStore.GrantReaders(t)
	now := time.Now().UTC()
	storeBoardTimelines(t, eventStore, now)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Telemetry: telemetry.NewReader(telemetry.Config{URL: eventStore.URL, Read: telemetrytest.DispatchReader}),
	})
	apitest.SeedLegionProjects(t, handler, "INFRA", "VAULT")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	testserver.SeedMember(t, database, deps, boardMember, "restricted", "INFRA")
	for _, key := range []string{
		apitest.SeedLegionIssue(t, database, "INFRA", 1, "INFRA's issue", "a", nil, ""),
		apitest.SeedLegionIssue(t, database, "VAULT", 1, "VAULT's issue", "a", nil, ""),
	} {
		apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	}
	apitest.SeedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")
	return handler, database, deps
}

func rowsByIssue(numbers core.LegionBoardTelemetryForTest) map[string]int {
	rows := map[string]int{}
	for _, segment := range numbers.Segments {
		rows[segment.IssueKey]++
	}
	for _, stage := range numbers.Stages {
		rows[stage.IssueKey]++
	}
	return rows
}

func liveInfraBoard(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps, login string) core.LegionBoardResponseForTest {
	t.Helper()
	rig := testserver.HubOn(t, handler, database, deps, &testserver.FakeHubClock{On: clock.Real()}, nil)
	caller := model.BrowserActor(login)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects %s sees: %v", login, err)
	}
	conn := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(conn, core.DeliverySubscriptionForTest{Sub: "infra", View: testserver.LegionView("INFRA"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatalf("%s's live view of INFRA's board was refused", login)
	}
	var board core.LegionBoardResponseForTest
	if err := json.Unmarshal(conn.Snapshot(t, "infra").Body, &board); err != nil {
		t.Fatalf("read the board of %s's snapshot: %v", login, err)
	}
	return board
}

func requireVaultRows(t *testing.T, when, login string, board core.LegionBoardResponseForTest, want int) {
	t.Helper()
	if board.Telemetry.State != core.TelemetryConfiguredForTest {
		t.Fatalf("%s, %s's read of INFRA's board: telemetry state %q note %v, want configured", when, login, board.Telemetry.State, board.Telemetry.Note)
	}
	testserver.LegionCard(t, board, "INFRA-1")
	if _, held := testserver.LegionCardHeld(board, "VAULT-1"); held != (login == "alice") {
		t.Errorf("%s, INFRA's board holds a card of VAULT-1 for %s: %t, want %t: only alice sees VAULT", when, login, held, !held)
	}
	rows := rowsByIssue(board.Telemetry)
	if rows["INFRA-1"] != 2 {
		t.Errorf("%s, INFRA's board shows %s %d rows of INFRA-1's numbers, want its segment and its stage visit", when, login, rows["INFRA-1"])
	}
	if rows["VAULT-1"] != want {
		t.Errorf("%s, INFRA's board shows %s %d rows of VAULT-1's numbers, want %d", when, login, rows["VAULT-1"], want)
	}
}

// A limited member's board shows no number of a hidden project: boardMember, named on INFRA alone,
// opens INFRA's live board, whose daemon reports INFRA-1 and VAULT-1, an issue of VAULT, a project hidden
// from them, and the board carries INFRA-1's segment and stage visit and nothing of VAULT-1. While
// VAULT is public, alice reads VAULT-1's two rows live and on the route, so it has numbers to hide. Once
// VAULT is private the board shows them to nobody: alice still sees the card, and reads INFRA-1's
// rows alone. The read reaches the event store as Dispatch's read login, and the viewer's projects
// reach it in the board's statements alone.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestALimitedMembersBoardShowsNoNumberOfAHiddenProject(t *testing.T) {
	handler, database, deps := newBoardNumbersRig(t)
	requireBoards := func(when string, alices int) {
		t.Helper()
		requireVaultRows(t, when+", live", boardMember, liveInfraBoard(t, handler, database, deps, boardMember), 0)
		requireVaultRows(t, when+", live", "alice", liveInfraBoard(t, handler, database, deps, "alice"), alices)
		requireVaultRows(t, when+", on the route", "alice", infraBoardFor(t, handler, "/api/v2", "alice"), alices)
	}
	requireBoards("while VAULT is public", 2)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	requireBoards("once VAULT is private", 0)
}
