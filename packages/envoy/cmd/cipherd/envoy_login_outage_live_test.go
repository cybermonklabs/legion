//go:build unix

package main

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func (s *answerStand) endBrokers(t *testing.T) {
	t.Helper()
	s.door.away.Store(true)
	for _, broker := range s.brokers {
		stopBroker(t, broker)
	}
}

func TestAFirstCopyNeverJoinsWhileCipherIsAway(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	s.startBroker(t)
	s.id = s.databaseID(t)
	s.endBrokers(t)
	right, wrong := s.startCopy(t), s.startCopy(t, "ENVOY_LOGIN_CIPHER_URL=http://"+reservedAddress(t))
	right.requireOut(t, "database")
	wrong.requireOut(t, "database")
}

// stopTogether ends the copies together, as a rollout that replaces all of them at once.
func stopTogether(t *testing.T, copies ...*loginCopy) {
	t.Helper()
	for _, c := range copies {
		c.Terminate(t)
	}
	for _, c := range copies {
		c.WaitExit(t, "its stop")
	}
}

func TestACopyComesBackWhileCipherIsSlow(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	s.brokers = []*brokerProcess{s.brokerWithoutAHub(t)}
	s.reach(s.brokers[0])
	first, second := s.startCopy(t), s.startCopy(t)
	first.awaitAnswering(t)
	second.awaitAnswering(t)
	service := s.service(t)
	s.awaitLinesOf(t, s.servers.Servers[0].URL(), service, first.brokerProcess, second.brokerProcess)
	s.door.holds.Store(int64(2 * time.Second))
	stopTogether(t, first, second)
	for _, c := range []*loginCopy{s.startCopy(t), s.startCopy(t)} {
		c.awaitAnswering(t)
		c.awaitSeries(t, "a copy that joined while the broker is slow to say so", "envoy_login_look_failed", `look="sign-in"`)
	}
	s.awaitIn(t, "a service", service)
}

// copyOfTheLogin is a copy of the login's database as it is, but for its id. Nobody may use the database meanwhile.
func (s *answerStand) copyOfTheLogin(t *testing.T) string {
	t.Helper()
	address, err := url.Parse(s.loginURL)
	if err != nil {
		t.Fatal(err)
	}
	copied := testdb.DatabaseOn(t, s.loginURL, strings.TrimPrefix(address.Path, "/"), "login_copied")
	if _, err := connectTo(t, copied).Exec(t.Context(), `update login_database set id = gen_random_uuid()`); err != nil {
		t.Fatal(err)
	}
	return copied
}

func TestACopyComesBackWhileCipherIsAway(t *testing.T) {
	t.Parallel()
	s := newAnswerStand(t)
	s.brokers = []*brokerProcess{s.brokerWithoutAHub(t)}
	s.reach(s.brokers[0])
	first := s.startCopy(t)
	first.awaitAnswering(t)
	p := s.session(t, "ses_before_the_outage")
	session, service := s.sessionWith(p, p.tokenOn(t, "native")), s.service(t)
	s.awaitIn(t, p.name, session)

	stopTogether(t, first)
	s.endBrokers(t)
	copied := s.copyOfTheLogin(t)
	again, elsewhere := s.startCopy(t), s.startCopy(t, config.NATSLoginDatabaseVariable+"="+copied)
	again.awaitAnswering(t)
	s.awaitIn(t, "a service", service)
	s.try(t, "a session whose token nobody can read", false, session)
	elsewhere.requireOut(t, "database")
}
