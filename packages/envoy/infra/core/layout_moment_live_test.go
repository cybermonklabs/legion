package core_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	momentAhead   = 15 * time.Second
	lastSignIn    = 3 * time.Second
	momentWithin  = 2 * time.Second
	signInsAtOnce = 20
)

type momentProgram struct {
	name       string
	server     *rigServer
	conn       *rigClient
	lost, back chan time.Time
}

func startMomentProgram(t *testing.T, s *rigServer, name, kind string) *momentProgram {
	t.Helper()
	p := &momentProgram{name: name, server: s, lost: make(chan time.Time, 8), back: make(chan time.Time, 8)}
	conn, err := rigConnect(t, s.url, name, natsgo.UserInfo(natscred.ServiceUser, rigTokenOf(kind)),
		func(o *natsgo.Options) error { o.AllowReconnect = true; return nil },
		natsconn.PromptReconnect(nil), natsgo.IgnoreAuthErrorAbort(), natsgo.MaxReconnects(-1),
		natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { p.lost <- time.Now() }),
		natsgo.ReconnectHandler(func(*natsgo.Conn) { p.back <- time.Now() }))
	require.NoError(t, err, name)
	p.conn = conn
	return p
}

// A word of the setting that carries a moment moves its whole kind within seconds, there and back.
// Three servers with the session step ask two copies of the auth service, which share the setting:
// either answers any sign-in. Two programs of Dispatch's kind that signed in at different times, one
// that signs in three seconds before the moment and a listener with the same moment each lose their
// connection once, at the moment, and are back within two seconds in the account that their kind has
// from then on. Whoever signs in just after the moment stands there at once.
//
// NATS hands a sign-in to either copy at random, so many sign in just after the moment: one copy
// that judged it another way would answer one of them.
func TestAKindChangesOverAtItsMomentWithinSeconds(t *testing.T) {
	t.Parallel()
	calloutdBinary(t)
	for _, way := range []struct{ name, mark, before, after string }{
		{"there", "@", natslayout.GlobalAccount, natslayout.ClientsAccount},
		{"back", "@until:", natslayout.ClientsAccount, natslayout.GlobalAccount},
	} {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			h := newRigHub(t, natslayout.StepSession)
			c := startRigCluster(t, h.text(t, h.layout(t, nil)))
			moment := time.Now().Truncate(time.Second).Add(momentAhead)
			at := way.mark + moment.UTC().Format(time.RFC3339)
			h.changed = []string{natslayout.KindSession, natsgrant.KindDispatch + at, natsgrant.KindListener + at}
			h.startCallout(t, c.urls(), "")
			h.startCallout(t, c.urls(), "")

			var programs []*momentProgram
			signIn := func(s *rigServer, name, kind string) {
				p := startMomentProgram(t, s, name, kind)
				require.Equal(t, way.before, s.account(t, p.conn.Conn), "%s, before the moment", name)
				programs = append(programs, p)
			}
			signIn(c.servers[0], "the first of Dispatch", natsgrant.KindDispatch)
			signIn(c.servers[1], "the listener", natsgrant.KindListener)
			testwait.Pause(time.Until(moment.Add(-2 * lastSignIn)))
			signIn(c.servers[2], "the second of Dispatch", natsgrant.KindDispatch)
			require.True(t, time.Now().Before(moment.Add(-lastSignIn)), "the auth services took too long to start for a sign-in %s before the moment", lastSignIn)
			testwait.Pause(time.Until(moment.Add(-lastSignIn)))
			signIn(c.servers[0], "the last of Dispatch", natsgrant.KindDispatch)

			testwait.Pause(time.Until(moment))
			for i := range signInsAtOnce {
				s := c.servers[i%len(c.servers)]
				kind := []string{natsgrant.KindDispatch, natsgrant.KindListener}[i%2]
				require.Equal(t, way.after, s.account(t, mustService(t, s.url, kind).Conn), "sign-in %d just after the moment, of %s", i, kind)
			}

			for _, p := range programs {
				lost, ok := testwait.Within(p.lost, time.Until(moment.Add(momentWithin)))
				require.True(t, ok, "%s still has its connection %s after the moment", p.name, momentWithin)
				require.WithinRange(t, lost, moment, moment.Add(momentWithin), "%s lost its connection", p.name)
				back, ok := testwait.Within(p.back, time.Until(lost.Add(momentWithin)))
				require.True(t, ok, "%s is not back %s after it lost its connection", p.name, momentWithin)
				require.WithinRange(t, back, lost, lost.Add(momentWithin), "%s came back", p.name)
				require.Equal(t, way.after, p.server.account(t, p.conn.Conn), "%s, after the moment", p.name)
			}
			testwait.Pause(time.Until(moment.Add(2 * momentWithin)))
			for _, p := range programs {
				require.True(t, p.conn.IsConnected(), p.name)
				require.Equal(t, uint64(1), p.conn.Stats().Reconnects, "how often %s changed over", p.name)
			}
		})
	}
}
