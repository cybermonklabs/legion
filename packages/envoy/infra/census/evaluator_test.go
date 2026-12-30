package census

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/natsversion"
	"github.com/stretchr/testify/require"
)

func TestCensusEvaluatorMatchesOnlyAuthorizedKindsAndUsers(t *testing.T) {
	for _, tc := range []struct {
		name         string
		connection   Connection
		kinds, users []string
		want         ReasonCode
	}{
		{"actual kind", Connection{AuthorizedUser: "daemon/real", Class: ClassAuthService, Kind: "daemon"}, []string{"daemon"}, nil, ReasonClosedRecent},
		{"other kind", Connection{AuthorizedUser: "daemon/real", Class: ClassAuthService, Kind: "daemon"}, []string{"session"}, nil, ""},
		{"members session", Connection{AuthorizedUser: "UCJMKXFCWVNW2GWIMWLQ7TDNE2ZR57BZAF6YF4DHIXGILV2PLSCPFN3I", Class: ClassSessionUser, User: "members"}, nil, []string{"members"}, ReasonClosedRecent},
		{"listed static", Connection{AuthorizedUser: "UC7QIMKI35H3XKKFQWLMM3CE7AXBDD2UWETORBMKVFEWETW3RL54TVBS", Class: ClassStaticUser, User: "dispatch"}, nil, []string{"dispatch"}, ReasonClosedRecent},
		{"literal static", Connection{AuthorizedUser: "legacy", Class: ClassStaticUser, User: "legacy"}, nil, []string{"legacy"}, ReasonClosedRecent},
		{"unlisted nkey", Connection{AuthorizedUser: "UC7QIMKI35H3XKKFQWLMM3CE7AXBDD2UWETORBMKVFEWETW3RL54TVBS", Class: ClassStaticUser}, nil, []string{"not in the hub's configuration"}, ""},
		{"never signed in", Connection{State: "closed", AuthorizedUser: "session/refused", Class: ClassNoUser, Reason: "Authentication Timeout"}, []string{"session"}, nil, ""},
		{"failed authentication", Connection{State: "closed", AuthorizedUser: "arbitrary client-chosen name", Class: ClassNoUser, Reason: "Authentication Failure"}, []string{"session"}, nil, ""},
	} {
		states := []string{"open", "closed"}
		if tc.connection.State != "" {
			states = []string{tc.connection.State}
		}
		for _, state := range states {
			t.Run(tc.name+" "+state, func(t *testing.T) {
				reading := fixtureReading(t)
				connection := tc.connection
				connection.CID = "123"
				connection.State = state
				connection.Start = "2026-12-23T11:00:00Z"
				connection.Type = "client"
				if state == "closed" {
					connection.Stop = "2026-12-23T11:59:59Z"
				}
				reading.Servers[0].Connections = []Connection{connection}
				reason := evaluate(reading, tc.kinds, tc.users, nil)
				if tc.want == "" {
					require.Nil(t, reason)
				} else {
					require.NotNil(t, reason)
					require.Equal(t, tc.want, reason.Code)
					require.Contains(t, reason.Message, "123")
					require.Contains(t, reason.Message, connection.AuthorizedUser)
					require.Contains(t, reason.Message, "hub-2")
				}
			})
		}
	}
}

func TestCensusCompletenessPrecedesOldRowFiltering(t *testing.T) {
	reading := fixtureReading(t)
	old := reading.Servers[0].Connections[3]
	rows := make([]Connection, 10000)
	for i := range rows {
		rows[i] = old
		rows[i].CID = fmt.Sprint(i + 10)
	}
	recent := reading.Servers[0].Connections[2]
	rows = append(rows, recent)
	reading.Servers[0].Connections = rows
	require.Nil(t, evaluate(reading, nil, nil, nil))
	retained := retainRecent(reading)
	require.Equal(t, []Connection{recent}, retained.Servers[0].Connections)
	reading.Servers[0].ClosedWindow = ClosedWindow{Complete: false, Since: "2026-12-23T11:59:00Z"}
	reason := evaluate(reading, nil, nil, nil)
	require.NotNil(t, reason)
	require.Equal(t, ReasonClosedWindow, reason.Code)
	reading.GuardLookbackNanos = fmt.Sprint(int64(3 * time.Minute))
	reading.Servers[0].ClosedWindow.Since = "2026-12-23T11:57:00Z"
	reason = evaluate(reading, nil, nil, nil)
	require.NotNil(t, reason)
	require.Equal(t, ReasonClosedWindow, reason.Code)
}

func TestCensusEvaluatorJudgesStartAndReloadOnTheServersOwnClock(t *testing.T) {
	for _, row := range []struct {
		name                  string
		beforeNow, afterNow   string
		start, configLoadTime string
		want                  ReasonCode
	}{
		{"clock ten minutes behind, started 30 s before its now", "2026-12-23T11:49:58Z", "2026-12-23T11:50:00Z", "2026-12-23T11:49:30Z", "2026-12-23T10:00:00Z", ReasonServerRecentChange},
		{"clock ten minutes behind, reloaded 30 s before its now", "2026-12-23T11:49:58Z", "2026-12-23T11:50:00Z", "2026-12-23T10:00:00Z", "2026-12-23T11:49:30Z", ReasonServerRecentChange},
		{"clock ten minutes behind, started and reloaded 30 s before its now", "2026-12-23T11:49:58Z", "2026-12-23T11:50:00Z", "2026-12-23T11:49:30Z", "2026-12-23T11:49:30Z", ReasonServerRecentChange},
		{"clock ten minutes ahead, started and reloaded ten and a half minutes before its now", "2026-12-23T12:09:58Z", "2026-12-23T12:10:00Z", "2026-12-23T11:59:30Z", "2026-12-23T11:59:30Z", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			reading := fixtureReading(t)
			server := &reading.Servers[0]
			server.VarzBefore.Now, server.VarzAfter.Now = row.beforeNow, row.afterNow
			for _, varz := range []*Varz{server.VarzBefore, server.VarzAfter} {
				varz.Start, varz.ConfigLoadTime = row.start, row.configLoadTime
			}
			server.ClosedWindow.Since = row.start
			server.Connections = []Connection{{CID: "1", State: "open", AuthorizedUser: "daemon/real", Class: ClassAuthService, Kind: "daemon", Lang: "go", Type: "client", Start: "2026-12-23T11:00:00Z"}}
			reason := evaluate(reading, nil, nil, nil)
			if row.want == "" {
				require.Nil(t, reason)
				return
			}
			require.NotNil(t, reason)
			require.Equal(t, row.want, reason.Code)
		})
	}
}

// A census in a hold reads the listed cut only while its entry has the teardown mark. The same
// build still passes the check that reads version and commit alone when that mark is left out.
func TestAHoldReadsTheListedCutByItsTeardownMark(t *testing.T) {
	const teardown = "fix-closed-client-teardown"
	cut := natsversion.HubBuild{Version: "2.15.4", GitCommit: "d9b21ea"}
	reading := fixtureReading(t)
	for _, varz := range []*Varz{reading.Servers[0].VarzBefore, reading.Servers[0].VarzAfter} {
		varz.Version, varz.GitCommit = cut.Version, cut.GitCommit
	}
	rule := natsversion.CurrentHubRule()
	require.True(t, rule.Carries(cut, teardown))
	require.Nil(t, evaluate(reading, nil, nil, &rule))
	for i := range rule.Marks {
		rule.Marks[i].Members = slices.DeleteFunc(rule.Marks[i].Members, func(member string) bool { return member == teardown })
	}
	require.True(t, rule.Passes(cut))
	reason := evaluate(reading, nil, nil, &rule)
	require.NotNil(t, reason)
	require.Equal(t, ReasonServerBuild, reason.Code)
}
