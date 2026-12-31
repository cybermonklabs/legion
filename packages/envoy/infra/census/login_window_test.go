package census

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

func TestLoginLevelKeepsTheLastEndOfEachKindAndTag(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		later    Connection
		oldLevel *int
		wantEnd  string
	}{
		{"a ClickHouse reader", Connection{AuthorizedUser: "clickhouse/example", Named: true}, nil, ""},
		{"a catchup-store client", Connection{AuthorizedUser: "catchup-store/example", Named: true}, nil, ""},
		{"a static user", Connection{AuthorizedUser: "example-static", Named: true}, nil, ""},
		{"a refused sign-in", Connection{AuthorizedUser: "session/refused"}, nil, ""},
		{"a client with the needed level", Connection{AuthorizedUser: "session/new", Named: true, LoginLevel: new(2)}, nil, ""},
		{"a client that ended before the old client", Connection{AuthorizedUser: "session/earlier", Named: true, Stop: "2026-12-23T11:29:00Z"}, nil, ""},
		{"a ClickHouse reader with the same lower tag", Connection{AuthorizedUser: "clickhouse/example", Named: true, LoginLevel: new(1)}, new(1), ""},
		{"a later end of the same kind and tag", Connection{AuthorizedUser: "session/later", Named: true}, nil, "2026-12-23T11:59:00Z"},
		{"an earlier end of the same kind and tag", Connection{AuthorizedUser: "session/earlier", Named: true, Stop: "2026-12-23T11:57:00Z"}, nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := fixtureReading(t)
			old := Connection{CID: "1", State: "closed", AuthorizedUser: "session/old", Named: true, LoginLevel: row.oldLevel, Start: "2026-12-23T10:00:00Z", Stop: "2026-12-23T11:58:00Z"}
			later := row.later
			later.CID, later.State, later.Start = "2", "closed", old.Start
			if later.Stop == "" {
				later.Stop = "2026-12-23T11:59:00Z"
			}
			r.Servers[0].Connections = []Connection{old, later}
			clients, err := loginClients(r.Servers[0])
			require.NoError(t, err)
			wantEnd := row.wantEnd
			if wantEnd == "" {
				wantEnd = old.Stop
			}
			require.Contains(t, clients, LoginClients{Kind: "session", Level: row.oldLevel, LastEnded: wantEnd})
		})
	}
}

func TestLoginLevelTotalsStayWithTheirOwnServer(t *testing.T) {
	t.Parallel()
	r := fixtureReading(t)
	first := r.Servers[0]
	first.Name = "hub-2"
	first.Connections = []Connection{{CID: "1", State: "closed", AuthorizedUser: "session/old", Stop: "2026-12-23T11:58:00Z"}}
	second := first
	second.Name = "hub-3"
	second.Connections = []Connection{{CID: "1", State: "closed", AuthorizedUser: "session/later", Stop: "2026-12-23T11:58:30Z"}}
	machine, err := json.Marshal(map[string]any{"schemaVersion": 1, "startedAt": r.StartedAt, "finishedAt": r.FinishedAt, "servers": []ServerReading{first, second}, "unknown": []string{}})
	require.NoError(t, err)
	files := `census-files-v1 {"servers":[{"name":"hub-2","level":1,"loaded":"2026-12-23T10:00:00Z","auth":[],"authEnded":[],"tags":{},"named":["1"]},{"name":"hub-3","level":1,"loaded":"2026-12-23T10:00:00Z","auth":[],"authEnded":[],"tags":{},"named":["1"]}]}`
	reading, _, err := parseLog(framed("reading start=2026-12-23T11:59:58Z hub=hub/hub\ncensus-json-v1 " + string(machine) + "\n" + files + "\n"))
	require.NoError(t, err)
	require.Equal(t, []LoginClients{{Kind: "session", LastEnded: "2026-12-23T11:58:00Z"}}, reading.Servers[0].Login.Clients)
	require.Equal(t, []LoginClients{{Kind: "session", LastEnded: "2026-12-23T11:58:30Z"}}, reading.Servers[1].Login.Clients)
}

func TestLoginLevelEnvelopeHoldsNoReadingWithEveryEndedClient(t *testing.T) {
	t.Parallel()
	reading := fixtureReading(t)
	server := &reading.Servers[0]
	server.Connections = make([]Connection, 0, 8800)
	for i := range 8800 {
		var noise [80]byte
		_, err := rand.Read(noise[:])
		require.NoError(t, err)
		connection := Connection{CID: fmt.Sprint(i + 1), State: "closed", AuthorizedUser: "session/" + hex.EncodeToString(noise[:]), Class: ClassAuthService, Kind: "session", Named: true, Lang: "go", Type: "client", Start: "2026-12-23T11:00:00Z", Stop: "2026-12-23T11:50:00Z", Reason: "Client Closed"}
		if i < 2200 {
			connection.State, connection.Stop, connection.Reason = "open", "", ""
		}
		server.Connections = append(server.Connections, connection)
	}
	encoded, err := EncodeEnvelope(Provenance{RunID: "1", Attempt: "1", Commit: strings.Repeat("a", 40)}, Success(reading))
	require.NoError(t, err)
	_, result, err := DecodeEnvelope(encoded)
	require.NoError(t, err)
	noReading(t, result, ReasonCensusOutput)
}

func TestLoginLevelStartKeepsAnOldEndBeyondTheCensusGuard(t *testing.T) {
	t.Parallel()
	for _, level := range []*int{nil, new(1)} {
		t.Run(fmt.Sprint(level), func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			body := filesBody(t)
			body = strings.ReplaceAll(body, `"stop":"2026-12-23T11:59:30Z"`, `"stop":"2026-12-23T11:31:00Z"`)
			if level == nil {
				body = strings.ReplaceAll(body, `"3":["envoy-login-level:1"]`, `"3":["envoy-login-level:<withheld>"]`)
			}
			body = strings.ReplaceAll(body, `"gitCommit":"abc1234"`, `"gitCommit":""`)
			w.fixture.SetLog(framed(body))
			result := w.run(t)
			require.NotNil(t, result.Reading, "%+v", result.NoReading)
			require.Contains(t, result.Reading.Servers[0].Login.Clients, LoginClients{Kind: "session", Level: level, LastEnded: "2026-12-23T11:31:00Z"})
			for _, connection := range result.Reading.Servers[0].Connections {
				require.NotEqual(t, "3", connection.CID)
			}
		})
	}
}

func TestLoginLevelStartRequiresThirtyMinutesOfAStockClosedList(t *testing.T) {
	t.Parallel()
	const (
		whole   = `"closedWindow":{"complete":true,"since":"2026-12-23T10:00:00Z"}`
		partial = `"closedWindow":{"complete":false,"since":"%s"}`
	)
	for _, row := range []struct {
		name  string
		edits []string
		build natsversion.HubRule
		pass  bool
	}{
		{"stock list that covers thirty minutes", []string{whole, fmt.Sprintf(partial, "2026-12-23T11:29:59Z")}, natsversion.HubRule{}, true},
		{"stock list that covers ten minutes", []string{whole, fmt.Sprintf(partial, "2026-12-23T11:50:00Z")}, natsversion.HubRule{}, false},
		{"patched list that covers ten minutes", []string{whole, fmt.Sprintf(partial, "2026-12-23T11:50:00Z")}, fixtureRule(), true},
		{"whole stock list of a server that started ten minutes before", []string{"2026-12-23T10:00:00Z", "2026-12-23T11:50:00Z"}, natsversion.HubRule{}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			w.deps.rule = row.build
			w.fixture.SetLog(framed(replaced(t, fixtureBody(t), row.edits...)))
			result := w.run(t)
			if row.pass {
				require.NotNil(t, result.Reading)
				return
			}
			noReading(t, result, ReasonClosedWindow)
		})
	}
}

func TestLoginLevelStartChecksAHoldBeforeDeletingAnotherCallersJob(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"prepare", "held", "released", "no row", "another caller"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			holdOwnRowIn(t, w, phase)
			if phase == "no row" {
				w.fixture.SetHoldResponse(404, json.RawMessage(`{"error":"no_row","message":"absent","hold_read":false}`))
			}
			if phase == "another caller" {
				w.req.HoldID = "other"
				holdOwnRowIn(t, w, "held")
				w.req.HoldID = "other"
			}
			w.fixture.AddJob(scheduledRun("nats-census-foreign", "foreign", "foreign"), "", w.deps.clock.Now())
			var holdRead, deleted bool
			w.hook = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/v1/nats-hold" {
					holdRead = true
				}
				if r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/nats-census-foreign") {
					require.True(t, holdRead)
					deleted = true
				}
				return false
			}
			result := w.run(t)
			if phase == "prepare" || phase == "held" {
				require.True(t, deleted)
				require.NotNil(t, result.Reading)
				require.Equal(t, &HoldReading{ID: "own", Phase: phase}, result.Reading.Hold)
				return
			}
			require.False(t, deleted)
			require.Nil(t, result.Reading)
			require.Zero(t, w.fixture.Effects().Jobs)
		})
	}
}

func TestLoginLevelStartChecksForAHoldBeforeDeletingAnAbandonedJob(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", held), func(t *testing.T) {
			t.Parallel()
			w := newStartWorld(t)
			if held {
				holdOwnRowIn(t, w, "held")
				w.req.HoldID = ""
			}
			w.fixture.AddJob(scheduledRun("nats-census-read", "earlier", "own"), batchv1.JobComplete, w.deps.clock.Now().Add(-10*time.Minute))
			deleted := false
			w.hook = func(_ http.ResponseWriter, r *http.Request) bool {
				deleted = deleted || r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/nats-census-read")
				return false
			}
			result := w.run(t)
			if !held {
				require.True(t, deleted)
				require.NotNil(t, result.Reading, "%+v", result.NoReading)
				return
			}
			noReading(t, result, ReasonHoldActive)
			require.False(t, deleted, "a read without a hold deleted the finished Job of the hold that stands")
		})
	}
}

func TestLoginLevelEndedWindowUsesTheServersBuild(t *testing.T) {
	t.Parallel()
	rule := fixtureRule()
	require.Equal(t, time.Minute, EndedClientLookback(rule, natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}))
	require.Equal(t, 30*time.Minute, EndedClientLookback(rule, natsversion.HubBuild{Version: "2.15.4", GitCommit: "other"}))
}
