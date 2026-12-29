package census

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

func loginSample(t *testing.T) Reading {
	t.Helper()
	log, err := os.ReadFile("testdata/login-reading.txt")
	require.NoError(t, err)
	reading, _, err := parseLog(string(log))
	require.NoError(t, err)
	reading.GuardLookbackNanos = "0"
	require.Nil(t, evaluate(reading, nil, nil, nil))
	require.Len(t, reading.Servers, 3)
	return reading
}

func TestLoginLevelReadsTheCensusScriptsOwnSample(t *testing.T) {
	t.Parallel()
	reading := loginSample(t)
	const session, daemon = "session", "daemon"
	require.Equal(t, []LoginReading{
		{Level: 0, Services: []string{"capture-envoy-auth"}, ServicesEnded: []string{}, Clients: []LoginClients{
			{Kind: daemon, Open: 1},
			{Kind: session, LastEnded: "2026-12-29T00:19:22.946482904Z"},
			{Kind: session, Level: new(1), Open: 1, LastEnded: "2026-12-29T00:20:23.772986134Z"},
		}},
		{Level: 1, Services: []string{}, ServicesEnded: []string{"envoy-auth 1.2.3 levels=0-3 hold-aware legion@0123456789abcdef0123456789abcdef01234567"}, Clients: []LoginClients{
			{Kind: session, Level: new(1), Open: 1},
		}},
		{Level: 0, Services: []string{}, ServicesEnded: []string{"capture-drained-envoy-auth"}, Clients: []LoginClients{
			{Kind: daemon, Open: 1},
		}},
	}, []LoginReading{*reading.Servers[0].Login, *reading.Servers[1].Login, *reading.Servers[2].Login})

	untagged := map[string][]string{}
	for _, server := range reading.Servers {
		for _, connection := range server.Connections {
			if _, admitted := admittedKind(connection); admitted && connection.LoginLevel == nil {
				untagged[server.Name] = append(untagged[server.Name], connection.CID)
			}
		}
	}
	require.Equal(t, map[string][]string{"envoy-nats-0": {"17", "16", "30", "32"}, "envoy-nats-2": {"22"}}, untagged)

	ended := reading.Servers[0].Connections[12]
	require.Equal(t, []any{"29", "closed", new(1), true}, []any{ended.CID, ended.State, ended.LoginLevel, ended.Named}, "the tag of an ended connection")
	reading.Hold = &HoldReading{ID: "example-hold", Phase: "prepare"}
	encoded, err := EncodeEnvelope(Provenance{RunID: "1", Attempt: "1", Commit: strings.Repeat("a", 40)}, Success(reading))
	require.NoError(t, err)
	_, decoded, err := DecodeEnvelope(encoded)
	require.NoError(t, err)
	require.Equal(t, reading, *decoded.Reading)
}

const filesLine = `census-files-v1 {"servers":[{"name":"hub-2","level":1,"loaded":"2026-12-23T10:00:00Z","auth":["envoy-auth levels=0-1"],"authEnded":["envoy-auth levels=0-0"],"tags":{"9007199254740993":["envoy-login-level:1"],"3":["envoy-login-level:1"]},"named":["3"]}]}`

func filesBody(t *testing.T, edits ...string) string {
	t.Helper()
	return fixtureBody(t) + "\n" + replaced(t, filesLine, edits...) + "\n"
}

func TestLoginLevelParserRefusesAMalformedLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		edits []string
		reads bool
	}{
		{"the agreed form", nil, true},
		{"a key that this release does not know", []string{`"level":1`, `"file":"sha256:example","level":1`}, true},
		{"no tag at all", []string{`{"9007199254740993":["envoy-login-level:1"],"3":["envoy-login-level:1"]}`, `{}`}, true},
		{"no name tag at all", []string{`["3"]`, `[]`}, true},
		{"no login service", []string{`["envoy-auth levels=0-1"]`, `[]`, `["envoy-auth levels=0-0"]`, `[]`}, true},
		{"a tag of a connection that the reading does not hold", []string{`"3":[`, `"99":[`}, false},
		{"a name tag of a connection that the reading does not hold", []string{`["3"]`, `["99"]`}, false},
		{"a name tag of an open connection", []string{`["3"]`, `["9007199254740993"]`}, false},
		{"a load time that is not the reading's", []string{`"loaded":"2026-12-23T10:00:00Z"`, `"loaded":"2026-12-23T10:00:01Z"`}, false},
		{"no tags", []string{`"tags":{"9007199254740993":["envoy-login-level:1"],"3":["envoy-login-level:1"]},`, ``}, false},
		{"tags of null", []string{`{"9007199254740993":["envoy-login-level:1"],"3":["envoy-login-level:1"]}`, `null`}, false},
		{"no named", []string{`,"named":["3"]`, ``}, false},
		{"no auth", []string{`"auth":["envoy-auth levels=0-1"],`, ``}, false},
		{"no authEnded", []string{`"authEnded":["envoy-auth levels=0-0"],`, ``}, false},
		{"no level", []string{`"level":1,`, ``}, false},
		{"a level of null", []string{`"level":1`, `"level":null`}, false},
		{"a level below 0", []string{`"level":1`, `"level":-1`}, false},
		{"a level that is no whole number", []string{`"level":1`, `"level":1.5`}, false},
		{"another server", []string{`"name":"hub-2"`, `"name":"hub-3"`}, false},
		{"no server", []string{filesLine, `census-files-v1 {"servers":[]}`}, false},
		{"one server twice", []string{`{"servers":[`, `{"servers":[` + strings.TrimSuffix(strings.TrimPrefix(filesLine, `census-files-v1 {"servers":[`), `]}`) + `,`}, false},
		{"one key twice", []string{`"named":["3"]`, `"named":["3"],"named":[]`}, false},
		{"the line twice", []string{filesLine, filesLine + "\n" + filesLine}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reading, _, err := parseLog(framed(filesBody(t, row.edits...)))
			if !row.reads {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, reading.Servers[0].Login.Level)
		})
	}
	t.Run("no census-json-v1 beside it", func(t *testing.T) {
		t.Parallel()
		_, _, err := parseLog(framed("reading start=2026-12-23T11:59:58Z hub=hub/hub\n" + filesLine + "\n"))
		require.Error(t, err)
	})
	t.Run("a log without it", func(t *testing.T) {
		t.Parallel()
		reading, _, err := parseLog(framed(fixtureBody(t)))
		require.NoError(t, err)
		require.Nil(t, reading.Servers[0].Login)
	})
}

func TestLoginLevelParserReadsOnlyOneWholeNumberAsATag(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tags string
		want       *int
	}{
		{"one whole number", `["envoy-login-level:1"]`, new(1)},
		{"level 0", `["envoy-login-level:0"]`, new(0)},
		{"two equal tags", `["envoy-login-level:1","envoy-login-level:1"]`, nil},
		{"two tags", `["envoy-login-level:1","envoy-login-level:2"]`, nil},
		{"a leading zero", `["envoy-login-level:01"]`, nil},
		{"a sign", `["envoy-login-level:-1"]`, nil},
		{"a word", `["envoy-login-level:one"]`, nil},
		{"a text that the census withholds", `["envoy-login-level:<withheld>"]`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reading, _, err := parseLog(framed(filesBody(t, `"3":["envoy-login-level:1"]`, `"3":`+row.tags)))
			require.NoError(t, err)
			require.Equal(t, row.want, reading.Servers[0].Connections[2].LoginLevel)
			require.Contains(t, reading.Servers[0].Login.Clients, LoginClients{Kind: "session", Level: row.want, LastEnded: "2026-12-23T11:59:30Z"})
		})
	}
}

func TestLoginLevelNamesSayWhichLevelsAServiceOffers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		lowest, highest int
		offers          bool
	}{
		{"envoy-broker-callout levels=0-1", 0, 1, true},
		{"envoy-auth 1.2.3 levels=1-3 hold-aware legion@0123456789abcdef0123456789abcdef01234567", 1, 3, true},
		{"envoy-broker-callout", 0, 0, false},
		{"<withheld>", 0, 0, false},
		{"envoy-broker-callout levels=1", 0, 0, false},
		{"envoy-broker-callout levels=0-01", 0, 0, false},
		{"envoy-broker-callout levels=2-1", 0, 0, false},
		{"envoy-broker-callout levels=0-1 levels=0-2", 0, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, field := range []string{"auth", "authEnded"} {
				before := `"auth":["envoy-auth levels=0-1"]`
				if field == "authEnded" {
					before = `"authEnded":["envoy-auth levels=0-0"]`
				}
				reading, _, err := parseLog(framed(filesBody(t, before, `"`+field+`":["`+row.name+`"]`)))
				require.NoError(t, err)
				services := reading.Servers[0].Login.Services
				if field == "authEnded" {
					services = reading.Servers[0].Login.ServicesEnded
				}
				lowest, highest, offers := OfferedLevels(services[0])
				require.Equal(t, []any{row.lowest, row.highest, row.offers}, []any{lowest, highest, offers})
			}
		})
	}
}

func TestLoginLevelReadsEachKindThatTheAuthServiceSigns(t *testing.T) {
	t.Parallel()
	kinds := []string{"session", "clickhouse"}
	for _, kind := range config.NATSServiceKinds() {
		kinds = append(kinds, string(kind))
	}
	for _, kind := range kinds {
		got, admitted := admittedKind(Connection{State: "open", AuthorizedUser: kind + "/example"})
		require.True(t, admitted, "the census prints a user of the kind %q as a static user, so an old client of it would pass unseen", kind)
		require.Equal(t, kind, got)
	}
}

func TestLoginLevelAdmittedClientsUseTheNameTagAndNotTheClassOrCloseReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		connection Connection
		want       bool
	}{
		{"admitted despite the refusal close reason", Connection{State: "closed", AuthorizedUser: "session/example", Class: ClassNoUser, Named: true, Reason: "Authentication Failure"}, true},
		{"refused despite the authorized-user form", Connection{State: "closed", AuthorizedUser: "session/refused", Class: ClassNoUser, Reason: "Authentication Failure"}, false},
		{"refused despite another close reason", Connection{State: "closed", AuthorizedUser: "session/refused", Class: ClassAuthService, Reason: "Client Closed"}, false},
		{"a static user in the global account", Connection{State: "closed", AuthorizedUser: "example-static", Class: ClassStaticUser, Named: true}, false},
		{"a static user in a named account", Connection{State: "closed", AuthorizedUser: "example-auth", Class: ClassStaticUser, Named: true}, false},
		{"a named connection with no kind", Connection{State: "closed", Named: true}, false},
		{"a named connection whose kind is too long", Connection{State: "closed", AuthorizedUser: strings.Repeat("a", 33) + "/example", Named: true}, false},
		{"an open admitted client", Connection{State: "open", AuthorizedUser: "session/example", Class: ClassAuthService}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reading := fixtureReading(t)
			connection := row.connection
			connection.CID, connection.Start = "1", "2026-12-23T10:10:00Z"
			if connection.State == "closed" {
				connection.Stop = "2026-12-23T11:59:30Z"
			}
			reading.Servers[0].Connections = []Connection{connection}
			clients, err := loginClients(reading.Servers[0])
			require.NoError(t, err)
			require.Equal(t, row.want, len(clients) > 0)
			if row.want && connection.Named {
				require.True(t, validIdentity(connection), "an admitted ended client must survive the census evaluator")
			}
		})
	}
}
