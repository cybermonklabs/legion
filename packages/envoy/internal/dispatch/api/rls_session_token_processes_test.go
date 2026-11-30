package api

// rls_session_token_processes_test.go holds the token list a session's broker-issued tokens
// record (recordSessionToken, session_token_projects) where more than one Dispatch process serves
// the session: the list each process remembers it last wrote must not keep a list another process
// wrote since in place of the newest token's.

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Two processes of one deployment share the database and the broker. The session holds two live
// tokens: one that lists rlsHush, issued first and expiring first, and its renewal, which lists
// rlsOpen alone. The renewal reaches process A, then a request still under the older token
// reaches process B, and then the renewal reaches process A again: the newest request, under the
// newest token. The listener's answer does not list the session, so the recorded list decides,
// and the session's newest token lists no private project: a route of rlsHush's issue to it is
// refused, with nothing written. The control is the same three requests to one process.
func TestTheTokenListTwoProcessesRecordIsTheNewestRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		processes  int
		wantListed string
	}{
		{name: "one process (control)", processes: 1, wantListed: "{" + rlsOpen + "}"},
		{name: "two processes", processes: 2, wantListed: "{" + rlsOpen + "}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedRLSPeople(t, database)
			broker := ciphertokentest.NewStubBroker(t)
			a := newWritesServer(t, database, rlsServerConfig{broker: broker}, rlsOpen, rlsHush)
			makeRLSPrivate(t, database, a.deps.Events, rlsHush)
			listOnProject(t, database, rlsHush, "person", rlsMember)
			a.awaitWork(t)
			b := a
			if tc.processes == 2 {
				b = newWritesServer(t, database, rlsServerConfig{broker: broker})
				b.issue = a.issue
			}
			caller := newBrokerCaller(t)
			listing := func(token string, expires time.Duration, projects ...string) string {
				answer := personScopedTokenAnswer(caller.jkt)
				answer.Session, answer.Person, answer.Projects = writesTokenListed, rlsMember, projects
				answer.ExpiresAt = time.Now().Add(expires).Unix()
				broker.Says(token, answer)
				return token
			}
			listingHush := listing("a-broker-token-of-bobs-listing-hush", 30*time.Minute, rlsHush)
			listingOpen := listing("a-broker-token-of-bobs-listing-open", time.Hour, rlsOpen)

			a.whoamiUnder(t, caller, listingOpen)
			b.whoamiUnder(t, caller, listingHush)
			a.whoamiUnder(t, caller, listingOpen)

			if listed := a.text(t, `select projects::text from session_token_projects where session_id = $1`, writesTokenListed); listed != tc.wantListed {
				t.Errorf("after the renewal listing %s reached A, the older token listing %s reached B and the renewal reached A again, "+
					"session_token_projects holds %s for %s, want %s, the list of the newest request and the newest token", rlsOpen, rlsHush, listed, writesTokenListed, tc.wantListed)
			}
			a.requireRefused(t, a.writeOf(t, writeRoute), writesTokenListed, rlsHush)
		})
	}
}
