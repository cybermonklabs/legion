//go:build unix

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The answers about a path that cannot be read, where the stack has never offered native and where it has.
var (
	onLegacyOnly = storedPathAnswer{path: "unknown", only: "legacy", problem: "try_again"}
	onAnyPath    = storedPathAnswer{path: "unknown", problem: "try_again"}
)

func (s *pathStand) requireListenerTold(t *testing.T, broker *brokerProcess, what, token string, want storedPathAnswer) {
	t.Helper()
	for asks, serves := range map[string][]string{"only asks": nil, "serves the session": {oauthwire.FormServesLegacy}} {
		if got := s.storedPathOf(t, broker, token, serves...); got != want {
			t.Errorf("a listener that %s is told %+v for %s, want %+v", asks, got, what, want)
		}
	}
}

func TestTheOnlyPathIsNamedWhileThePathsDatabaseIsAway(t *testing.T) {
	t.Parallel()
	loginURL := storetest.DatabaseURL(t)
	through, address, database := awayFrom(t, loginURL)
	through.route(database)
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	copyWith := func(settings ...string) *brokerProcess {
		return s.startWithoutAHub(t, append(settings, config.NATSLoginDatabaseVariable+"="+address, "BROKER_EXCHANGE_INTROSPECTORS="+listedAccount+"="+listenerAccount)...)
	}
	neverOffered, restoring := copyWith(), copyWith(restores)
	offered := map[string]*brokerProcess{
		"with an offer to everybody":     copyWith(namesPrograms, offersNative, startsOnNative),
		"with an offer to another one":   copyWith(namesPrograms, offersNative, "BROKER_NATS_NATIVE_SESSIONS=ses_another_one"),
		"without an offer":               copyWith(namesPrograms),
		"with the paths being set again": copyWith(namesPrograms, restores),
	}
	s.brokers = []*brokerProcess{neverOffered}

	toldLegacy, path, problem := s.session(t, "ses_told_legacy").token(t, neverOffered)
	if path != "legacy" || problem != "" {
		t.Fatalf("a new session is told the path %q and the problem %q, want legacy", path, problem)
	}
	toldNative, path, problem := s.session(t, "ses_told_native").token(t, offered["with an offer to everybody"])
	if path != "native" || problem != "" {
		t.Fatalf("a new session of a stack that offers native is told the path %q and the problem %q, want native", path, problem)
	}
	toldNothing := s.session(t, "ses_told_nothing").releasedToken(t, neverOffered)
	leavesTheHubOut, _, _ := s.sessionOf(t, listedAccount, "ses_that_leaves_the_hub_out").token(t, neverOffered)
	inOutage := s.session(t, "ses_told_to_try_again")
	if got := s.storedPathOf(t, neverOffered, toldLegacy); got != (storedPathAnswer{path: "none"}) {
		t.Fatalf("while the database answers, a listener is told %+v, want no path", got)
	}

	login := connectTo(t, loginURL)
	held, err := login.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(t.Context(), `lock table session_paths in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	s.requireListenerTold(t, neverOffered, "a path whose read takes longer than its limit", toldLegacy, onLegacyOnly)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	through.takeAway(false)
	toldToTryAgain, path, problem := inOutage.token(t, neverOffered)
	if path != "" || problem != "try_again" {
		t.Fatalf("while the database is away, a new session is told the path %q and the problem %q, want try_again alone", path, problem)
	}
	for what, token := range map[string]string{
		"a token that was told legacy": toldLegacy, "a token that was told nothing": toldNothing,
		"a token that says try_again": toldToTryAgain, "a token whose entry leaves the hub out": leavesTheHubOut,
	} {
		s.requireListenerTold(t, neverOffered, what, token, onLegacyOnly)
	}
	s.requireListenerTold(t, restoring, "a session whose path is to be set again", toldLegacy, onLegacyOnly)
	s.requireListenerTold(t, neverOffered, "a token that was told native", toldNative, onAnyPath)
	for stack, broker := range offered {
		s.requireListenerTold(t, broker, "a session of a stack that names the versions, "+stack, toldLegacy, onAnyPath)
	}
	if stored := countRows(t, login, `select count(*) from session_paths`); stored != 0 {
		t.Errorf("%d paths are stored, want none", stored)
	}
}

func TestASessionThatBeganInAnOutageStaysOnLegacy(t *testing.T) {
	t.Parallel()
	loginURL := storetest.DatabaseURL(t)
	through, address, database := awayFrom(t, loginURL)
	through.route(database)
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	ownTables := config.NATSLoginDatabaseVariable + "=" + address
	s.start(t, []string{config.NATSNativeInstallVariable + "=", ownTables})
	p := s.session(t, "ses_began_in_the_outage")
	through.takeAway(false)
	token, path, problem := p.token(t, s.brokers[0])
	if path != "" || problem != "try_again" {
		t.Fatalf("while the database is away, a new session is told the path %q and the problem %q, want try_again alone", path, problem)
	}
	s.requireListenerTold(t, s.brokers[0], "a session that began in the outage", token, onLegacyOnly)

	through.route(database)
	testwait.Until(t, "the paths to be read again", func() (storedPathAnswer, bool) {
		got := s.storedPathOf(t, s.brokers[0], token)
		return got, got.path != "unknown"
	})
	login := connectTo(t, loginURL)
	for word, row := range []struct {
		want storedPathAnswer
		rows int
	}{{storedPathAnswer{path: "none", problem: "try_again"}, 0}, {storedPathAnswer{path: "legacy"}, 1}} {
		if got := s.storedPathOf(t, s.brokers[0], token, oauthwire.FormServesLegacy); got != row.want {
			t.Errorf("at word %d the listener that serves the session is told %+v, want %+v", word, got, row.want)
		}
		if stored := countRows(t, login, `select count(*) from session_paths where session = $1 and path = 'legacy'`, p.name); stored != row.rows {
			t.Errorf("after word %d the path legacy is stored %d times, want %d", word, stored, row.rows)
		}
		token, _, _ = p.token(t, s.brokers[0])
	}
	s.start(t, []string{offersNative, startsOnNative, ownTables})
	p.requireAdmittedOn(t, "legacy")
}
