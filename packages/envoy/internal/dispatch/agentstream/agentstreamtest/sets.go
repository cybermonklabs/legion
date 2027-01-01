package agentstreamtest

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

// Set is one of the sets of servers that Dispatch's live view listens on. It gives each native session and
// Dispatch the rights that natsgrant writes for them. DispatchSeed is Dispatch's login.
type Set struct {
	*testnats.Granted
	DispatchSeed string

	dispatchUser string
	sessionSeeds map[string]string
	sessions     []testnats.GrantedUser
}

// StartSets starts two sets that Dispatch and each of the sessions may log in to.
func StartSets(t *testing.T, sessions ...string) [2]*Set {
	t.Helper()
	dispatchSeed, dispatchUser := testnats.User(t)
	seeds, users := map[string]string{}, []testnats.GrantedUser{}
	for _, sessionID := range sessions {
		grant, err := natsgrant.NativeSession(sessionID, strings.Repeat("0", 64))
		if err != nil {
			t.Fatalf("the grant of %s: %v", sessionID, err)
		}
		seed, public := testnats.User(t)
		seeds[sessionID], users = seed, append(users, grantedUser(public, grant))
	}
	var sets [2]*Set
	for i := range sets {
		sets[i] = &Set{DispatchSeed: dispatchSeed, dispatchUser: dispatchUser, sessionSeeds: seeds, sessions: users,
			Granted: testnats.StartGranted(t, append(slices.Clone(users), dispatchGrant(dispatchUser))...)}
	}
	return sets
}

func dispatchGrant(public string) testnats.GrantedUser {
	return grantedUser(public, natsgrant.FamilyDeny(natsgrant.Dispatch("dispatch", natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch))
}

func grantedUser(public string, grant natsgrant.Permissions) testnats.GrantedUser {
	return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}}
}

// RefuseDispatch takes from Dispatch every right on the set, and leaves it its login.
func (s *Set) RefuseDispatch(t *testing.T) {
	t.Helper()
	none := natsgrant.Permissions{PublishDeny: []string{">"}, SubscribeDeny: []string{">"}}
	s.Regrant(t, append(slices.Clone(s.sessions), grantedUser(s.dispatchUser, none))...)
}

// RefuseDispatchsLogin has the set refuse Dispatch's login, and end the connection that it has.
func (s *Set) RefuseDispatchsLogin(t *testing.T) {
	t.Helper()
	s.Regrant(t, s.sessions...)
}

// TakeDispatchsLogin has the set take Dispatch's login again.
func (s *Set) TakeDispatchsLogin(t *testing.T) {
	t.Helper()
	s.Regrant(t, append(slices.Clone(s.sessions), dispatchGrant(s.dispatchUser))...)
}

// StandIn runs an agent of the session on the set, as StandIn does.
func (s *Set) StandIn(t *testing.T, sessionID, running string) (leave func()) {
	t.Helper()
	return StandIn(t, s.URL(), s.sessionSeeds[sessionID], sessionID, running)
}

// Session connects as the session.
func (s *Set) Session(t *testing.T, sessionID string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, s.URL(), s.sessionSeeds[sessionID], options...)
	if err != nil {
		t.Fatalf("connect as the session: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// Dispatch dials url, which leads to the set, as Dispatch does: a set that is down is dialled in the background.
func (s *Set) Dispatch(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn, err := envoybustest.Dial("dispatch-agent-stream", []string{url}, testnats.SeedOnly(s.DispatchSeed),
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
