//go:build unix

package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const (
	endedPod         = "0f7c1c0e-1111-4222-8333-444455556666"
	endedRegistrar   = "0f7c1c0e-1111-4222-8333-444455557777"
	unendedPod       = "0f7c1c0e-1111-4222-8333-444455558888"
	unendedRegistrar = "0f7c1c0e-1111-4222-8333-444455559999"
	unendedSession   = "ses_unended"
	endedOperatorPod = "0f7c1c0e-1111-4222-8333-44445555aaaa"
	endedMoverPod    = "0f7c1c0e-1111-4222-8333-44445555bbbb"
	lateEndedPod     = "0f7c1c0e-1111-4222-8333-44445555cccc"

	storedEndsServices = "BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " jsread/-/*=" + podAccount
)

type endsStand struct {
	*pathStand
	google    *oidctest.Issuer
	googleKey *oidctest.Key
	cutoff    time.Time
}

func newEndsStand(t *testing.T) *endsStand {
	t.Helper()
	return newEndsStandOn(t, storetest.URL(t))
}

func newEndsStandOn(t *testing.T, databaseURL string) *endsStand {
	t.Helper()
	github := oidctest.New(t)
	github.PublishKey(t, "github-key")
	s := &endsStand{
		pathStand: newPathStandOn(t, databaseURL, pathBuild("7s")), google: oidctest.New(t),
		cutoff: time.Now().Add(-50 * time.Minute).Truncate(time.Second),
	}
	s.googleKey = s.google.PublishKey(t, "google-key")
	s.env = append(append(s.env, googleExchangeEnv(t, databaseURL, s.cluster, github, s.google, longAccessSeconds)...), storedEndsServices)
	return s
}

func (s *endsStand) cuts(t *testing.T) []string {
	t.Helper()
	return []string{
		config.NATSServerNamesVariable + "=example-hub-0", storedEndsServices + " connection-cut/-/*=" + cutBroker,
		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")),
	}
}

func (s *endsStand) startWithoutAHub(t *testing.T, databaseURL string) *brokerProcess {
	t.Helper()
	settings := slices.DeleteFunc(slices.Clone(s.env), func(setting string) bool { return strings.HasPrefix(setting, "BROKER_NATS_") })
	return startBroker(t, brokerOptions{Binary: s.binary, Env: append(settings, "BROKER_DATABASE_URL="+databaseURL)})
}

func (s *endsStand) googleToken(t *testing.T, times map[string]any) string {
	t.Helper()
	claims := s.google.Claims(poolFleetAccount, machineAudience)
	claims["email"], claims["email_verified"] = poolFleetAccount, true
	delete(claims, "iat")
	delete(claims, "exp")
	maps.Copy(claims, times)
	return s.google.Mint(t, s.googleKey, claims)
}

func lifeOf(issued, expires time.Time) map[string]any {
	return map[string]any{"iat": issued.Unix(), "exp": expires.Unix()}
}

type endsCaller struct {
	name   string
	ends   bool
	key    *ecdsa.PrivateKey
	form   func(t *testing.T) url.Values
	traded string
}

func (s *endsStand) tradeBeforeTheEnds(t *testing.T, broker *brokerProcess) []*endsCaller {
	t.Helper()
	pod := func(name, uid, session string, ends bool) *endsCaller {
		newPlainBroker(broker.Addr).registered(t, mintPodToken(t, s.cluster, s.key, podAccount, enrolmentAudience, uid), session,
			mintPodToken(t, s.cluster, s.key, registrarAccount, enrolmentAudience, unendedRegistrar))
		return &endsCaller{name: name, ends: ends, form: func(t *testing.T) url.Values {
			return exchangeForm(mintPodToken(t, s.cluster, s.key, podAccount, exchangeAudience, uid), session)
		}}
	}
	machine := func(name, session string, issued time.Time, ends bool) *endsCaller {
		form := machineForm(s.googleToken(t, lifeOf(issued, issued.Add(time.Hour))), session)
		return &endsCaller{name: name, ends: ends, form: func(*testing.T) url.Values { return form }}
	}
	callers := []*endsCaller{
		pod("the ended pod", endedPod, "ses_ended", true),
		pod("another pod of the account", unendedPod, unendedSession, false),
		machine("a machine with a token of before its account's end", "example-pool-1", s.cutoff.Add(-time.Minute), true),
		machine("a machine with a token of after its account's end", "example-pool-2", s.cutoff.Add(time.Minute), false),
	}
	for _, caller := range callers {
		caller.key = proofKey(t)
		caller.traded = newLiveBroker(broker.Addr, caller.key).exchanged(t, caller.form(t))
	}
	return callers
}

// storeEnds ends the two pods by the operator's route. That route ends an account now, and the tokens here
// have to stand on both sides of its end, so the account's end is written as of a time in the past.
func (s *endsStand) storeEnds(t *testing.T) {
	t.Helper()
	for _, pod := range []string{endedPod, endedRegistrar} {
		if status, answer := s.askEnd(t, s.brokers[0], pod); status != http.StatusOK {
			t.Fatalf("the end of the pod %s = %d %v, want 200", pod, status, answer)
		}
	}
	if err := pgx.BeginFunc(t.Context(), connectTo(t, s.databaseURL), func(tx pgx.Tx) error {
		_, err := serviceends.StoreEnd(t.Context(), tx, serviceends.End{Kind: serviceends.KindAccount, Record: poolFleetAccount, At: s.cutoff, Reason: "a test ends it", By: pathOperator})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *endsStand) askEnd(t *testing.T, broker *brokerProcess, pod string) (int, map[string]any) {
	t.Helper()
	return newPlainBroker(broker.Addr).callAs(t, http.MethodPost, "/v1/nats/ends", s.operatorToken(t), "application/json",
		`{"pod_uid":"`+pod+`","reason":"a test ends it"}`)
}

func (s *endsStand) requireDecides(t *testing.T, copied string, broker *brokerProcess, callers []*endsCaller, endsAreStored bool) {
	t.Helper()
	reader := accountToken(t, s.cluster, s.key, apiAccount)
	for _, caller := range callers {
		live, refused := newLiveBroker(broker.Addr, caller.key), caller.ends && endsAreStored
		if status, answer := live.introspect(t, caller.traded, reader); status != http.StatusOK || answer["active"] != !refused {
			t.Errorf("%s: the token that %s traded before the ends reads %d %v, want it live: %t", copied, caller.name, status, answer, !refused)
		}
		status, answer := live.exchange(t, caller.form(t))
		description, _ := answer["error_description"].(string)
		switch {
		case !refused && status != http.StatusOK:
			t.Errorf("%s: a trade of %s = %d %v %q, want 200", copied, caller.name, status, answer["error"], description)
		case refused && (status != http.StatusBadRequest || answer["error"] != "invalid_grant" || !strings.Contains(description, "The operator has ended the pod or the account")):
			t.Errorf("%s: a trade of %s = %d %v %q, want 400 invalid_grant that names the end", copied, caller.name, status, answer["error"], description)
		}
	}
	for registrar, ends := range map[string]bool{endedRegistrar: true, unendedRegistrar: false} {
		status, answer := newPlainBroker(broker.Addr).registerPodSession(t, mintPodToken(t, s.cluster, s.key, podAccount, enrolmentAudience, unendedPod), unendedSession, "",
			mintPodToken(t, s.cluster, s.key, registrarAccount, enrolmentAudience, registrar))
		if refused := status == http.StatusForbidden && answer["code"] == "service_ended"; refused != (ends && endsAreStored) || !refused && status != http.StatusOK {
			t.Errorf("%s: a registration by the registrar's pod %s = %d %v, want it refused as ended: %t", copied, registrar, status, answer, ends && endsAreStored)
		}
	}
}

func (s *endsStand) requireGoogleTokensOfAnHour(t *testing.T, copied string, broker *brokerProcess) {
	t.Helper()
	now, sinceTheEnd := time.Now(), s.cutoff.Add(time.Minute)
	for name, token := range map[string]struct {
		times map[string]any
		taken bool
	}{
		"of an hour": {lifeOf(sinceTheEnd, sinceTheEnd.Add(time.Hour)), true},
		"of 95 minutes, in the last hour of its life": {lifeOf(sinceTheEnd, sinceTheEnd.Add(95*time.Minute)), false},
		"without an issue time":                       {map[string]any{"exp": now.Add(30 * time.Minute).Unix()}, false},
	} {
		google := s.googleToken(t, token.times)
		for as, form := range map[string]url.Values{
			"a subject": machineForm(google, "example-pool-3"),
			"an actor":  signInForm(mintPersonToken(t, s.google, s.googleKey, person, deviceAudience, true, signInDomain), google, "ada-box"),
		} {
			want := http.StatusBadRequest
			if token.taken {
				want = http.StatusOK
			}
			if status, answer := newLiveBroker(broker.Addr, proofKey(t)).exchange(t, form); status != want {
				t.Errorf("%s: a trade with a machine's Google token %s as %s = %d %v, want %d", copied, name, as, status, answer["error_description"], want)
			}
		}
	}
	day := s.cluster.Claims(podAccount, exchangeAudience)
	day["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": unendedPod}}
	maps.Copy(day, lifeOf(now.Add(-time.Hour), now.Add(23*time.Hour)))
	if status, answer := newLiveBroker(broker.Addr, proofKey(t)).exchange(t, exchangeForm(s.cluster.Mint(t, s.key, day), unendedSession)); status != http.StatusOK {
		t.Errorf("%s: a trade of a pod's token of a day = %d %v, want 200", copied, status, answer["error_description"])
	}
}

func (s *endsStand) hubTakes(t *testing.T, pod string) bool {
	t.Helper()
	err := connectService(t, s.hub, natscred.ServiceUser, mintPodToken(t, s.cluster, s.key, podAccount, pathHubAudience, pod))
	if err != nil && !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("the sign-in of the pod %s ended with %v, want the hub's answer", pod, err)
	}
	return err == nil
}

func (s *endsStand) requireAtTheHub(t *testing.T, copied string, endedPodIsIn bool) {
	t.Helper()
	testwait.Eventually(t, "the hub to take a pod that has not ended, on "+copied, func() bool { return s.hubTakes(t, unendedPod) })
	if in := s.hubTakes(t, endedPod); in != endedPodIsIn {
		t.Errorf("%s: the hub takes the ended pod: %t, want %t", copied, in, endedPodIsIn)
	}
}

func TestStoredEndsAcrossCopiesAndRestores(t *testing.T) {
	t.Parallel()
	t.Run("copies-on-one-database", func(t *testing.T) {
		t.Parallel()
		s := newEndsStand(t)
		s.requireEachCopyDecides(t, s.databaseURL)
	})
	t.Run("copies-on-two-databases", func(t *testing.T) {
		t.Parallel()
		s, loginURL := newEndsStand(t), storetest.DatabaseURL(t)
		s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+loginURL)
		s.requireEachCopyDecides(t, loginURL)
	})
	t.Run("a-restart-without-the-logins-database", restartWithoutTheLoginsDatabase)
	t.Run("ends-of-the-login-alone-and-a-restored-broker", endsOfTheLoginAloneAndARestoredBroker)
	t.Run("both-databases-from-one-backup", bothDatabasesFromOneBackup)
}

func (s *endsStand) requireEachCopyDecides(t *testing.T, loginURL string) {
	t.Helper()
	const cutting, cutOff, withoutAHub, withoutEnds = "a copy that cuts", "a copy with the cut off", "a copy without a hub", "a stack without ends"
	s.start(t, s.cuts(t))
	callers := s.tradeBeforeTheEnds(t, s.brokers[0])
	s.requireDecides(t, cutting+", before the ends", s.brokers[0], callers, false)
	s.storeEnds(t)
	s.requireDecides(t, cutting, s.brokers[0], callers, true)
	s.requireGoogleTokensOfAnHour(t, cutting, s.brokers[0])
	s.requireAtTheHub(t, cutting, false)

	login, own := connectTo(t, loginURL), connectTo(t, s.databaseURL)
	stored := func() [2]int { return [2]int{rowsOf(t, login, "nats_ended"), rowsOf(t, own, "service_ends")} }
	before := stored()
	s.start(t, nil)
	alone := s.startWithoutAHub(t, s.databaseURL)
	for copied, broker := range map[string]*brokerProcess{cutOff: s.brokers[0], withoutAHub: alone} {
		s.requireDecides(t, copied, broker, callers, true)
		s.requireGoogleTokensOfAnHour(t, copied, broker)
		status, answer := s.askEnd(t, broker, unendedPod)
		if now := stored(); status < 400 || status > 499 || now != before {
			t.Errorf("%s: the end of a pod = %d %v with %v ends stored, want it refused with %v", copied, status, answer, now, before)
		}
	}
	s.requireAtTheHub(t, cutOff, true)

	other := s.startWithoutAHub(t, storetest.URL(t))
	s.requireDecides(t, withoutEnds, other, s.tradeBeforeTheEnds(t, other), false)
	s.requireGoogleTokensOfAnHour(t, withoutEnds, other)
}

func restartWithoutTheLoginsDatabase(t *testing.T) {
	t.Parallel()
	through, address, database := awayFrom(t, storetest.DatabaseURL(t))
	s := newEndsStand(t)
	s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+address)
	through.route(database)
	s.start(t, s.cuts(t))
	callers, session := s.tradeBeforeTheEnds(t, s.brokers[0]), s.session(t, "ses_with_a_path")
	s.storeEnds(t)

	through.route("")
	s.start(t, s.cuts(t))
	s.requireDecides(t, "a copy that started without the login's database", s.brokers[0], callers, true)
	if status, answer := s.askEnd(t, s.brokers[0], unendedPod); status != http.StatusServiceUnavailable {
		t.Errorf("the end of a pod without the login's database = %d %v, want 503", status, answer)
	}
	if _, path, problem := session.token(t, s.brokers[0]); path != "" || problem != "try_again" {
		t.Errorf("a token names the path %q and the problem %q without the login's database, want none and try_again", path, problem)
	}
}

func (s *endsStand) reconcile(t *testing.T, databaseURL, when, want string) {
	t.Helper()
	ran := runAtStart(t, "broker "+reconcileServiceEndsCommand, s.binary, slices.Concat(productionEnv(t, s.env), s.env, []string{"BROKER_DATABASE_URL=" + databaseURL}), reconcileServiceEndsCommand)
	if ran.exit != 0 || ran.stdout != want {
		t.Fatalf("%s the command exited %d and printed %q (%s), want 0 and %q", when, ran.exit, ran.stdout, ran.stderr, want)
	}
}

func (s *endsStand) requireAtThePaths(t *testing.T, when string) {
	t.Helper()
	for _, caller := range []struct {
		name, account, pod string
		refused            bool
	}{
		{"the operator from its ended pod", pathOperator, endedOperatorPod, true}, {"the operator from another pod", pathOperator, unendedPod, false},
		{"the mover from its ended pod", pathMover, endedMoverPod, true}, {"the mover from another pod", pathMover, unendedPod, false},
	} {
		status, answer := newPlainBroker(s.brokers[0].Addr).callAs(t, http.MethodGet, "/v1/nats/sessions/"+unendedSession+"/path",
			mintPodToken(t, s.cluster, s.key, caller.account, pathHubAudience, caller.pod), "", "")
		if ended := status == http.StatusForbidden && answer["error"] == "service_ended"; ended != caller.refused || !ended && status != http.StatusOK {
			t.Errorf("%s: a read of a path by %s = %d %v, want it refused as ended: %t", when, caller.name, status, answer, caller.refused)
		}
	}
}

// backupOf copies a database that nobody is connected to.
func backupOf(t *testing.T, databaseURL string) string {
	t.Helper()
	from, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var set []string
	if schema := from.Query().Get("search_path"); schema != "" {
		set = []string{"search_path=" + schema}
	}
	return testdb.DatabaseOn(t, os.Getenv(storetest.DatabaseURLEnv), strings.TrimPrefix(from.Path, "/"), "broker_test", set...)
}

func endsOfTheLoginAloneAndARestoredBroker(t *testing.T) {
	t.Parallel()
	s, loginURL := newEndsStand(t), storetest.DatabaseURL(t)
	s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+loginURL, "BROKER_SERVICES="+registrarService+"="+podAccount)
	settings := append(s.cuts(t), storedEndsServices+" connection-cut/-/*="+cutBroker+" session-move/-/*="+pathMover)
	s.start(t, settings)
	callers := s.tradeBeforeTheEnds(t, s.brokers[0])
	pods := podBroker{t: t, base: "http://" + s.brokers[0].Addr, issuer: s.cluster, key: s.key, audience: enrolmentAudience}
	daemon := pods.logIn(registrarService, registrarAccount)
	dormant, live, other := pods.enroll(daemon, endedPod, podAccount, "ses_dormant"), pods.enroll(daemon, endedPod+"-", podAccount, "ses_live"), pods.enroll(daemon, unendedPod, podAccount, "ses_other")
	own := connectTo(t, s.databaseURL)
	change := func(db *pgx.Conn, sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(testwait.Context(t), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	change(own, `update enrollments set revoked_at = now(), dormant_since = now(), carry_principal = coalesce(carry_principal, 'example') where id = $1`, dormant.enrollmentID)
	change(own, `update enrollments set runtime_id = $2 where id = $1`, live.enrollmentID, endedPod)
	change(own, `update launcher_credentials set pod_uid = $2 where id = $1`, daemon.credentialID, endedRegistrar)
	if err := own.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.start(t)
	backupURL := backupOf(t, s.databaseURL)
	s.start(t, settings)

	login := connectTo(t, loginURL)
	own = connectTo(t, s.databaseURL)
	first := s.cutoff.Add(10 * time.Minute)
	atLogin := func(kind, record string, at time.Time) {
		t.Helper()
		storeEndIn(t, login, loginEnds, serviceends.End{Kind: kind, Record: record, At: at, Reason: "a release before this one stored it", By: pathOperator})
	}
	for _, pod := range []string{endedPod, endedRegistrar, endedOperatorPod, endedMoverPod} {
		atLogin("pod", pod, first)
	}
	atLogin("service", poolFleetAccount, s.cutoff.Add(-20*time.Second))
	s.requireDecides(t, "before the first copy", s.brokers[0], callers, false)
	s.requireAtThePaths(t, "before the first copy")

	s.reconcile(t, s.databaseURL, "at the first copy", endsChanged(0, 5, 2, 2))
	s.requireDecides(t, "after the first copy", s.brokers[0], callers, true)
	s.requireAtThePaths(t, "after the first copy")

	atLogin("pod", lateEndedPod, first.Add(time.Minute))
	atLogin("service", poolFleetAccount, s.cutoff.Add(-10*time.Second))
	s.reconcile(t, s.databaseURL, "at the last copy", endsChanged(0, 2, 0, 0))
	want := endsIn(t, login, loginEnds)
	if stored := endsIn(t, own, brokerEnds); len(want) != 6 || !maps.Equal(stored, want) {
		t.Errorf("after the last copy the broker's database has the ends %v, want the six of the login's %v", stored, want)
	}

	s.reconcile(t, backupURL, "on the restored database", endsChanged(0, 6, 2, 2))
	restored := connectTo(t, backupURL)
	if stored := endsIn(t, restored, brokerEnds); !maps.Equal(stored, want) {
		t.Errorf("the restored database has the ends %v, want %v", stored, want)
	}
	requireEnded := func(when string) {
		t.Helper()
		rows, err := restored.Query(testwait.Context(t), `select id::text from enrollments where revoked_at is null or dormant_since is not null`)
		if err != nil {
			t.Fatal(err)
		}
		if going, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(going, []string{other.enrollmentID}) {
			t.Errorf("%s the enrollments %v go on (%v), want that of the pod that has not ended alone: %s", when, going, err, other.enrollmentID)
		}
		if logins := countRows(t, restored, `select count(*) from launcher_credentials where id = $1 and revoked_at is null and expires_at > now()`, daemon.credentialID); logins != 0 {
			t.Errorf("%s %d machine logins of the ended pod are live, want none", when, logins)
		}
	}
	requireEnded("after the restore")
	change(restored, `update enrollments set revoked_at = null where id = $1`, live.enrollmentID)
	change(restored, `update launcher_credentials set expires_at = now() + interval '1 hour' where id = $1`, daemon.credentialID)
	s.reconcile(t, backupURL, "with rights beside an end that both databases have", endsChanged(0, 0, 1, 1))
	requireEnded("after the second run on the restored database")

	s.databaseURL, s.env = backupURL, append(s.env, "BROKER_DATABASE_URL="+backupURL)
	s.start(t, settings)
	s.requireDecides(t, "on the restored database", s.brokers[0], callers, true)
}

func (s *endsStand) giveEnd(t *testing.T, broker *brokerProcess, end map[string]any) {
	t.Helper()
	body, err := json.Marshal(end)
	if err != nil {
		t.Fatal(err)
	}
	if status, answer := newPlainBroker(broker.Addr).callAs(t, http.MethodPost, "/v1/nats/ends", s.operatorToken(t), "application/json", string(body)); status != http.StatusOK {
		t.Fatalf("the end %s = %d %v, want 200", body, status, answer)
	}
}

func bothDatabasesFromOneBackup(t *testing.T) {
	t.Parallel()
	s, loginURL := newEndsStand(t), storetest.DatabaseURL(t)
	s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+loginURL)
	settings := s.cuts(t)
	s.start(t, settings)
	callers := s.tradeBeforeTheEnds(t, s.brokers[0])
	later := callers[len(callers)-1]
	later.name, later.ends = "a machine with a later token of the ended account", true
	s.start(t)
	backupURL, backupLoginURL := backupOf(t, s.databaseURL), backupOf(t, loginURL)

	s.start(t, settings)
	for _, end := range []map[string]any{{"pod_uid": endedPod}, {"pod_uid": endedRegistrar}, {"account": "google:" + poolFleetAccount}} {
		end["reason"] = "its token leaked"
		s.giveEnd(t, s.brokers[0], end)
	}
	s.requireDecides(t, "before the restore", s.brokers[0], callers, true)
	acts := testwait.Until(t, "the log's lines for the three ends", func() ([]map[string]any, bool) {
		stored := recordsWith(s.brokers[0].Log(), endActLine, nil)
		return stored, len(stored) == 3
	})
	s.start(t)

	s.databaseURL, s.env = backupURL, append(s.env, "BROKER_DATABASE_URL="+backupURL, config.NATSLoginDatabaseVariable+"="+backupLoginURL)
	s.reconcile(t, backupURL, "without the ends since the backup", endsChanged(0, 0, 0, 0))
	alone := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, settings, []string{"BROKER_NATS_URLS=nats://127.0.0.1:1"})})
	s.requireDecides(t, "without the ends since the backup", alone, callers, false)

	for _, act := range acts {
		end := map[string]any{"reason": "given again after a restore"}
		if account, ofAnAccount := act["account"].(string); ofAnAccount {
			end["account"] = "google:" + account
		} else {
			end["pod_uid"] = act["pod_uid"]
		}
		s.giveEnd(t, alone, end)
	}
	s.reconcile(t, backupURL, "after two pods and an account were ended again, each a moment earlier at the broker than at the login,", endsChanged(2, 1, 0, 0))
	atBroker, atLogin := endsIn(t, connectTo(t, backupURL), brokerEnds), endsIn(t, connectTo(t, backupLoginURL), loginEnds)
	if len(atBroker) != 3 || !maps.Equal(atBroker, atLogin) {
		t.Errorf("the restored databases have the ends %v and %v, want the same three", atBroker, atLogin)
	}
	s.requireDecides(t, "the copy that took the ends again", alone, callers, true)

	s.start(t, settings)
	s.requireDecides(t, "a copy that started after them", s.brokers[0], callers, true)
	s.requireAtTheHub(t, "a copy that started after them", false)
	issued := time.Now().Truncate(time.Second).Add(time.Second)
	awaitTime(t, issued)
	newLiveBroker(s.brokers[0].Addr, proofKey(t)).exchanged(t, machineForm(s.googleToken(t, lifeOf(issued, issued.Add(time.Hour))), "example-pool-3"))
}
