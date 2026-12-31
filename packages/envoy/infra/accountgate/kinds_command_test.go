package accountgate

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscensus"
)

// A client without a user that anybody knows is read again as long as it can still be signing in. It counts by
// what it is then, for nothing where it has ended, and as one that nobody knows once it is older. One that
// came after the first reading counts for nothing, and a server that started anew is read from its start.
func TestAccountGateKindsReadAClientThatStillSignsInAgain(t *testing.T) {
	t.Parallel()
	users := fileUsers{"USERVICE": ClientLoginService}
	client := func(id uint64, user, account string, age, ended time.Duration) natscensus.ServerClient {
		c := natscensus.ServerClient{ID: id, User: user, Account: account, Started: kindsNow.Add(-age)}
		if ended != 0 {
			c.Ended = kindsNow.Add(-ended)
		}
		return c
	}
	reading := func(id string, clients ...natscensus.ServerClient) natscensus.ServerClients {
		return natscensus.ServerClients{ID: id, Now: kindsNow, Clients: clients}
	}
	for name, row := range map[string]struct {
		readings []natscensus.ServerClients
		again    bool
		counts   []ClientCount
	}{
		"it signs in now": {[]natscensus.ServerClients{reading("a", client(1, "", "$G", time.Second, 0))}, true, []ClientCount{{ClientUnknown, "$G", 1}}},
		"it has signed in": {[]natscensus.ServerClients{
			reading("a", client(1, "", "$G", time.Second, 0)),
			reading("a", client(1, "session/example", "AGENT", time.Second, 0)),
		}, false, []ClientCount{{"session", "AGENT", 1}}},
		"it was refused": {[]natscensus.ServerClients{reading("a", client(1, "", "$G", time.Second, 0)), reading("a")}, false, nil},
		"it has ended": {[]natscensus.ServerClients{
			reading("a", client(1, "", "$G", time.Second, 0)),
			reading("a", client(1, "session/example", "$G", time.Second, time.Millisecond)),
		}, false, nil},
		"it had long enough": {[]natscensus.ServerClients{reading("a", client(1, "", "$G", 10*time.Second, 0))}, false, []ClientCount{{ClientUnknown, "$G", 1}}},
		"another one signs in after it": {[]natscensus.ServerClients{
			reading("a", client(1, "", "$G", time.Second, 0)),
			reading("a", client(1, "session/example", "AGENT", time.Second, 0), client(2, "", "$G", 0, 0)),
		}, false, []ClientCount{{"session", "AGENT", 1}}},
		"the server started anew": {[]natscensus.ServerClients{
			reading("a", client(1, "", "$G", time.Second, 0)),
			reading("b", client(1, "daemon/example", "$G", time.Second, 0)),
		}, false, []ClientCount{{"daemon", "$G", 1}}},
	} {
		var read serverReading
		require.False(t, read.done(users), name)
		for _, next := range row.readings {
			read.take(next)
		}
		require.Equal(t, !row.again, read.done(users), name)
		require.Equal(t, row.counts, read.shown("hub-0", users).Clients, name)
	}
}
