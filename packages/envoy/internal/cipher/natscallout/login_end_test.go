//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionsLoginLastsTenMinutesByTheHubsClock(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	for _, row := range []struct {
		name   string
		issued time.Time
		life   time.Duration
		want   time.Time
	}{
		{"one clock", now, time.Hour, now.Add(10 * time.Minute)},
		{"a hub whose clock is 5 minutes behind", now.Add(-5 * time.Minute), time.Hour, now.Add(5 * time.Minute)},
		{"a hub whose clock is 15 minutes behind", now.Add(-15 * time.Minute), time.Hour, now.Add(-5 * time.Minute)},
		{"a hub whose clock is 5 minutes ahead", now.Add(5 * time.Minute), time.Hour, now.Add(10 * time.Minute)},
		{"a request that names no time", time.Time{}, time.Hour, now.Add(10 * time.Minute)},
		{"a token that ends before the login's life", now, 4 * time.Minute, now.Add(4 * time.Minute)},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSession(t, "ses_a", 15*time.Minute)
			s.answer.ExpiresAt = now.Add(row.life).Unix()
			req := s.request(t, "nonce")
			req.IssuedAt = row.issued
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return now }}, nil, req)
			require.NoError(t, err)
			require.True(t, row.want.Equal(decision.Expires), "the login ends at %s, want %s", decision.Expires, row.want)
		})
	}
}

// The reserve is zero here: the old path's logins end one login's life after the change.
func TestALoginJudgedByThePathBeforeAChangeEndsInTime(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	for name, issued := range map[string]time.Time{"a request that names its time": start, "a request that names no time": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wall := clocktest.New(start)
			s := newSession(t, "ses_a", 15*time.Minute)
			s.answer.ExpiresAt = start.Add(time.Hour).Unix()
			read, goOn := make(chan struct{}), make(chan struct{})
			deps := Deps{Introspect: introspector(s), Now: wall.Now,
				Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					close(read)
					<-goOn
					return sessionpath.Admission{Path: sessionpath.Legacy, Link: linkOf("ses_a")}, nil, nil
				}}
			req := s.request(t, "nonce")
			req.IssuedAt = issued
			decided := make(chan Decision, 1)
			go func() {
				decision, err := Decide(context.WithoutCancel(t.Context()), deps, nil, req)
				if err != nil {
					t.Errorf("Decide: %v", err)
				}
				decided <- decision
			}()
			testwait.Receive(t, "the sign-in to read the path", read)
			wall.Advance(time.Second)
			fromPathEnds := wall.Now().Add(10 * time.Minute)
			wall.Advance(time.Minute)
			close(goOn)
			decision := testwait.Receive(t, "the sign-in's decision", decided)
			require.False(t, decision.Expires.After(fromPathEnds), "the login on the old path ends at %s, after from_path_ends at %s", decision.Expires, fromPathEnds)
		})
	}
}

// The server counts the seconds to a login's end from a time that it rounds down, so it can end the
// login one second late by its own rule.
const serverEndsWithin = 2 * time.Second

//nolint:paralleltest // it writes sessionLife, and it holds the server to a second on the wall clock.
func TestTheServerEndsALoginOnTheOldPathInTime(t *testing.T) {
	deployed := sessionLife
	sessionLife = 3 * time.Second
	t.Cleanup(func() { sessionLife = deployed })
	for _, row := range []struct {
		name  string
		ahead time.Duration
	}{
		{"no clock moved", 0},
		{"the clocks of the auth service and of the client 5 minutes ahead", 5 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			wire := newAuthWire(t, keys)
			server, url := testnats.StartWithCalloutServer(t, keys, wire.static)
			wire.listen(t, url)
			ahead := func() time.Time { return time.Now().Add(row.ahead) }
			s := newSession(t, "ses_a", time.Hour)
			startService(t, url, keys, Deps{Introspect: introspector(s), Now: ahead, Paths: onPath(sessionpath.Legacy)}, Decide)

			sign := func(nonce []byte) ([]byte, error) {
				proof, err := cipherclient.ConnectionProofAt(s.key, s.token, string(nonce), ahead())
				return []byte(proof), err
			}
			nc, err := nats.Connect(url, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(s.token),
				nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
			require.NoError(t, err)
			t.Cleanup(nc.Close)
			fromPathEnds := time.Now().Add(3 * time.Second)
			cid, err := nc.GetClientID()
			require.NoError(t, err)
			ends := time.Unix(wire.admitted(t, nc).Expires, 0)
			require.False(t, ends.After(fromPathEnds), "the login names its end at %s, after from_path_ends at %s", ends, fromPathEnds)

			ended := testwait.Until(t, "the server to end the login", func() (*natsserver.ConnInfo, bool) {
				for _, connection := range server.Connections(t) {
					if connection.Cid == cid && connection.Stop != nil {
						return connection, true
					}
				}
				return nil, false
			})
			require.Equal(t, "Authentication Expired", ended.Reason)
			require.WithinRange(t, *ended.Stop, ends, ends.Add(serverEndsWithin), "the server ended the login away from the end that it names")
		})
	}
}
