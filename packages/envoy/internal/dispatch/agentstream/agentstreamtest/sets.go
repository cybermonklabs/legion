package agentstreamtest

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// Set is one of the sets of servers that Dispatch's live view listens on. It gives a native session and
// Dispatch the rights that natsgrant writes for them.
type Set struct {
	*testnats.Granted
	// SessionSeed logs in as the session.
	SessionSeed string

	dispatchSeed, dispatchUser, sessionUser string
	session                                 natsgrant.Permissions
}

// StartSets starts two sets that the session and Dispatch may both log in to.
func StartSets(t *testing.T, sessionID string) [2]*Set {
	t.Helper()
	session, err := natsgrant.NativeSession(sessionID, strings.Repeat("0", 64))
	if err != nil {
		t.Fatalf("the grant of %s: %v", sessionID, err)
	}
	dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch("dispatch", natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
	sessionSeed, sessionUser := testnats.User(t)
	dispatchSeed, dispatchUser := testnats.User(t)
	var sets [2]*Set
	for i := range sets {
		sets[i] = &Set{
			Granted:     testnats.StartGranted(t, grantedUser(sessionUser, session), grantedUser(dispatchUser, dispatch)),
			SessionSeed: sessionSeed, sessionUser: sessionUser, session: session,
			dispatchSeed: dispatchSeed, dispatchUser: dispatchUser,
		}
	}
	return sets
}

func grantedUser(public string, grant natsgrant.Permissions) testnats.GrantedUser {
	return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}}
}

// RefuseDispatch takes from Dispatch every right on the set.
func (s *Set) RefuseDispatch(t *testing.T) {
	t.Helper()
	none := natsgrant.Permissions{PublishDeny: []string{">"}, SubscribeDeny: []string{">"}}
	s.Regrant(t, grantedUser(s.sessionUser, s.session), grantedUser(s.dispatchUser, none))
}

// Session connects as the session.
func (s *Set) Session(t *testing.T, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, s.URL(), s.SessionSeed, options...)
	if err != nil {
		t.Fatalf("connect as the session: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// Dispatch dials url, which leads to the set, as Dispatch does: a set that is down is dialled in the background.
func (s *Set) Dispatch(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn, err := envoybustest.Dial("dispatch-agent-stream", []string{url}, testnats.SeedOnly(s.dispatchSeed),
		envoybustest.WithConnectInBackground(), envoybustest.WithSilentCutDetection())
	if err != nil {
		t.Fatalf("dial the set as Dispatch: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// AwaitConnected waits for a connection to a set that is up.
func AwaitConnected(t *testing.T, conn *nats.Conn) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's connection to the set", conn.IsConnected)
}
