package barrierread

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

func censusLog(t *testing.T, reading census.Reading) string {
	t.Helper()
	files := make([]map[string]any, 0, len(reading.Servers))
	for i := range reading.Servers {
		server := &reading.Servers[i]
		tags, named := map[string][]string{}, []string{}
		for j := range server.Connections {
			connection := &server.Connections[j]
			if connection.LoginLevel != nil {
				tags[connection.CID] = []string{fmt.Sprintf("envoy-login-level:%d", *connection.LoginLevel)}
			}
			if connection.Named && connection.State == "closed" {
				named = append(named, connection.CID)
			}
			connection.LoginLevel, connection.Named = nil, false
		}
		files = append(files, map[string]any{"name": server.Name, "level": 1, "loaded": server.VarzAfter.ConfigLoadTime, "auth": []string{}, "authEnded": []string{}, "tags": tags, "named": named})
	}
	machine, err := json.Marshal(map[string]any{"schemaVersion": 1, "startedAt": reading.StartedAt, "finishedAt": reading.FinishedAt, "servers": reading.Servers, "unknown": []string{}})
	require.NoError(t, err)
	fileLine, err := json.Marshal(map[string]any{"servers": files})
	require.NoError(t, err)
	return censusfixturetest.FramedLog(fmt.Sprintf("reading start=2026-12-23T11:59:58Z hub=hub/hub\ncensus-json-v1 %s\ncensus-files-v1 %s\n", machine, fileLine), "PASS")
}

func startCensus(t *testing.T, reading census.Reading) census.Result {
	t.Helper()
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(fixture.Close)
	transport := http.DefaultTransport
	http.DefaultTransport = fixture.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })
	credential, err := census.GoogleReader(fixture.CredentialsFile, fixture.ReaderServiceAccount, fixture.BrokerAudience)
	require.NoError(t, err)
	fixture.SetLog(censusLog(t, reading))
	result, err := census.Start(t.Context(), census.Request{Kubeconfig: fixture.Kubeconfig, HubNamespace: "hub", CensusNamespace: "census", StatefulSetName: "hub", BrokerURL: fixture.BrokerURL, Credential: credential})
	require.NoError(t, err)
	require.NotNil(t, result.Reading, "%+v", result.NoReading)
	return result
}

func oneServerReading(connections ...census.Connection) census.Reading {
	reading := levelReading()
	reading.Servers = reading.Servers[:1]
	server := &reading.Servers[0]
	server.Name = "hub-2"
	server.VarzBefore.GitCommit, server.VarzAfter.GitCommit = "", ""
	server.Connections, server.Login = connections, nil
	return reading
}

func TestLoginLevelCensusLinesReachTheJudgement(t *testing.T) {
	judged := func(t *testing.T, connection census.Connection, needed int) []OldClient {
		t.Helper()
		connection.CID, connection.Start = "1", "2026-12-23T10:10:00Z"
		if connection.Class == "" {
			connection.Class = census.ClassAuthService
			connection.Kind = strings.Split(connection.AuthorizedUser, "/")[0]
		}
		return OldClients(*startCensus(t, oneServerReading(connection)).Reading, needed)
	}
	for _, row := range []struct {
		name       string
		connection census.Connection
		old        bool
		refused    bool
	}{
		{"an untagged end twenty-nine minutes before", census.Connection{State: "closed", Stop: "2026-12-23T11:31:00Z"}, true, false},
		{"a level-one end twenty-nine minutes before a level-two check", census.Connection{State: "closed", Stop: "2026-12-23T11:31:00Z", LoginLevel: new(1)}, true, false},
		{"a level-one end five minutes before a level-two check", census.Connection{State: "closed", Stop: "2026-12-23T11:55:00Z", LoginLevel: new(1)}, true, false},
		{"an open untagged client", census.Connection{State: "open"}, true, false},
		{"a tagged client signed in before the raise", census.Connection{State: "open", LoginLevel: new(2)}, false, false},
		{"a tagged client ended ten seconds before", census.Connection{State: "closed", Stop: "2026-12-23T11:59:50Z", LoginLevel: new(2)}, false, false},
		{"an untagged end thirty-one minutes before", census.Connection{State: "closed", Stop: "2026-12-23T11:29:00Z"}, false, false},
		{"an admitted client ended as authentication failure", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", Reason: "Authentication Failure", Class: census.ClassNoUser}, true, false},
		{"a refused sign-in", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", Reason: "Authentication Failure", Class: census.ClassNoUser, AuthorizedUser: "session/refused"}, false, true},
		{"an open static user", census.Connection{State: "open", Class: census.ClassStaticUser, AuthorizedUser: "example-static", User: "example-static"}, false, false},
		{"an ended static login service", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", Class: census.ClassStaticUser, AuthorizedUser: "example-auth", User: "example-auth"}, false, false},
		{"an ended static user", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", Class: census.ClassStaticUser, AuthorizedUser: "example-static", User: "example-static"}, false, false},
		{"an open static login service", census.Connection{State: "open", Class: census.ClassStaticUser, AuthorizedUser: "example-auth", User: "example-auth"}, false, false},
		{"an ended ClickHouse reader", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", AuthorizedUser: "clickhouse/example"}, false, false},
		{"an open catchup-store client", census.Connection{State: "open", AuthorizedUser: "catchup-store/example"}, true, false},
		{"an open ClickHouse reader", census.Connection{State: "open", AuthorizedUser: "clickhouse/example"}, false, false},
		{"an ended catchup-store client", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", AuthorizedUser: "catchup-store/example"}, true, false},
		{"an open catchup-store client tagged at the level", census.Connection{State: "open", LoginLevel: new(2), AuthorizedUser: "catchup-store/example"}, false, false},
		{"an ended catchup-store client tagged at the level", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", LoginLevel: new(2), AuthorizedUser: "catchup-store/example"}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			connection := row.connection
			connection.AuthorizedUser = cmp.Or(connection.AuthorizedUser, "session/example")
			connection.Named = !row.refused
			old := judged(t, connection, 2)
			require.Equal(t, row.old, len(old) > 0)
			if row.old {
				require.Equal(t, "hub-2", old[0].Server)
				require.Equal(t, strings.Split(connection.AuthorizedUser, "/")[0], old[0].Kind)
				require.ErrorContains(t, oldClientsLeft(old, 2), "hub-2")
			}
		})
	}
	t.Run("an-end-at-the-newest-level-of-this-build", func(t *testing.T) {
		ended := "2026-12-23T11:55:00Z"
		old := judged(t, census.Connection{State: "closed", Stop: ended, LoginLevel: new(natslevel.Newest()), AuthorizedUser: "session/example", Named: true}, natslevel.Newest()+1)
		require.Equal(t, []OldClient{{Server: "hub-2", Kind: "session", Level: new(natslevel.Newest()), EndedAt: ended}}, old)
	})
	t.Run("a-refused-client-that-tries-again-all-the-time", func(t *testing.T) {
		var connections []census.Connection
		for i := range 200 {
			connections = append(connections, census.Connection{CID: fmt.Sprint(i + 1), State: "closed", AuthorizedUser: "session/refused", Class: census.ClassNoUser,
				Reason: "Authentication Failure", Start: "2026-12-23T11:59:00Z", Stop: "2026-12-23T11:59:30Z"})
		}
		connections = append(connections, census.Connection{CID: "201", State: "open", Class: census.ClassNoUser, Start: "2026-12-23T11:59:59Z"})
		result := startCensus(t, oneServerReading(connections...))
		require.Empty(t, result.Reading.Servers[0].Login.Clients)
		require.Empty(t, OldClients(*result.Reading, 2))
	})
	t.Run("six-thousand-six-hundred-ended-and-two-thousand-two-hundred-open", func(t *testing.T) {
		connections := make([]census.Connection, 0, 8800)
		for i := range cap(connections) {
			connection := census.Connection{CID: fmt.Sprint(i + 1), State: "closed", AuthorizedUser: "session/" + rand.Text() + rand.Text() + rand.Text() + rand.Text() + rand.Text(), Class: census.ClassAuthService, Kind: "session", Named: true, Start: "2026-12-23T10:10:00Z", Stop: "2026-12-23T11:50:00Z"}
			if i < 2200 {
				connection.State, connection.Stop = "open", ""
			}
			connections = append(connections, connection)
		}
		result := startCensus(t, oneServerReading(connections...))
		output, err := census.EncodeEnvelope(census.Provenance{RunID: "1", Attempt: "1", Commit: strings.Repeat("a", 40)}, result)
		require.NoError(t, err)
		require.LessOrEqual(t, len(output), 450*1024)
		_, result, err = census.DecodeEnvelope(output)
		require.NoError(t, err)
		require.NotNil(t, result.Reading, "%+v", result.NoReading)
		old := OldClients(*result.Reading, 1)
		require.Equal(t, []OldClient{{Server: "hub-2", Kind: "session", Open: 2200, EndedAt: "2026-12-23T11:50:00Z"}}, old)
		require.ErrorContains(t, oldClientsLeft(old, 1), "2200 open session")
		t.Logf("envelope: %d bytes", len(output))
	})
}

func TestLoginLevelOldEndsStayWithTheirServerBuild(t *testing.T) {
	reading := levelReading()
	reading.Servers[0].VarzAfter.GitCommit = "stock"
	reading.Servers[0].Login.Clients = []census.LoginClients{{Kind: "session", LastEnded: "2026-12-23T11:58:00Z"}}
	reading.Servers[1].Login.Clients = []census.LoginClients{{Kind: "session", LastEnded: "2026-12-23T11:58:30Z"}}
	j := currentJudge()
	j.rule = patchedRule()
	require.Equal(t, []OldClient{{Server: "example-nats-0", Kind: "session", EndedAt: "2026-12-23T11:58:00Z"}}, j.oldClients(reading, 1))
}

func TestTheBucketsRuleReadsTheCensusLinesOfBucketsClients(t *testing.T) {
	level, ok := natslevel.FirstRule(natslevel.RuleBucketsReleasedOnly)
	require.True(t, ok)
	for _, row := range []struct {
		name       string
		connection census.Connection
		left       []OldClient
	}{
		{"an open client at the rule's level", census.Connection{State: "open", LoginLevel: new(level)},
			[]OldClient{{Server: "hub-2", Kind: natsgrant.KindBuckets, Level: new(level), Open: 1}}},
		{"a client at the level that ended thirty seconds before", census.Connection{State: "closed", Stop: "2026-12-23T11:59:30Z", LoginLevel: new(level)},
			[]OldClient{{Server: "hub-2", Kind: natsgrant.KindBuckets, Level: new(level), EndedAt: "2026-12-23T11:59:30Z"}}},
		{"a client at the level that ended thirty-one minutes before", census.Connection{State: "closed", Stop: "2026-12-23T11:29:00Z", LoginLevel: new(level)}, nil},
		{"an open session client at the level", census.Connection{State: "open", LoginLevel: new(level), AuthorizedUser: "session/example"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			connection := row.connection
			connection.CID, connection.Start, connection.Named, connection.Class = "1", "2026-12-23T10:10:00Z", true, census.ClassAuthService
			connection.AuthorizedUser = cmp.Or(connection.AuthorizedUser, "buckets/example-account")
			connection.Kind = strings.Split(connection.AuthorizedUser, "/")[0]
			require.Equal(t, row.left, currentJudge().bucketsClients(*startCensus(t, oneServerReading(connection)).Reading))
		})
	}
}
