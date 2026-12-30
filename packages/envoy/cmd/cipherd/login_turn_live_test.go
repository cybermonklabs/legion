//go:build unix

package main

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// loginSecond is a second of the wait of a new copy and of the beat and the life of a policy_replicas row, in each
// program that a pathStand starts.
const (
	loginSecond   = 150 * time.Millisecond
	loginTurn     = 60 * loginSecond
	ninetySeconds = 90 * loginSecond
)

// runs has s start binary, another build than before, from now on. Two builds can describe one policy in two ways, and
// the auth service refuses two at one generation of the profiles, so each build brings a greater one, as a rollout does.
func (s *pathStand) runs(t *testing.T, binary string) {
	t.Helper()
	s.generation++
	s.binary, s.env = binary, append(slices.Clone(s.env), emptyProfilesAt(t, s.generation))
}

func (s *pathStand) awaitServing(t *testing.T, copies int) {
	t.Helper()
	watch := connectTo(t, s.databaseURL)
	testwait.Until(t, "each copy to say that it serves", func() (int, bool) {
		serving := countRows(t, watch, `select count(*) from policy_replicas where serving`)
		return serving, serving == copies
	})
}

// healthOf is the answer to GET /healthz at broker, and the status 0 where it gives none: a copy listens before it
// serves, and one that must not make its generation of the profiles current yet does not serve.
func healthOf(t *testing.T, broker *brokerProcess) (status int, said string) {
	t.Helper()
	select {
	case <-broker.Exited:
		t.Fatalf("the copy ended:\n%s", broker.Log())
	default:
	}
	addr, _, listens := listeningIn(broker.Log())
	if !listens {
		return 0, ""
	}
	client := http.Client{Timeout: 500 * time.Millisecond}
	answer, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		return 0, ""
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		return 0, ""
	}
	return answer.StatusCode, string(body)
}

func isHealthy(t *testing.T, broker *brokerProcess) bool {
	t.Helper()
	status, _ := healthOf(t, broker)
	return status == http.StatusOK
}

// requireStaysOut watches the copies for lasts, and calls each beside it.
func requireStaysOut(t *testing.T, lasts time.Duration, why string, each func(), copies ...*brokerProcess) {
	t.Helper()
	for began := time.Now(); time.Since(began) < lasts; testwait.Pause(200 * time.Millisecond) {
		each()
		for _, broker := range copies {
			if isHealthy(t, broker) {
				t.Fatalf("a copy says that it is ready %s:\n%s", why, broker.Log())
			}
			if len(recordsWith(broker.Log(), loginAnswering, nil)) > 0 {
				t.Fatalf("a copy joined the hub %s:\n%s", why, broker.Log())
			}
		}
	}
}

func holdTable(t *testing.T, databaseURL, statement string) (release func()) {
	t.Helper()
	holder, err := connectTo(t, databaseURL).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(testwait.Context(t)) })
	if _, err := holder.Exec(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *pathStand) startWaiting(t *testing.T, env ...string) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, env), NoWaitForListening: true})
}

func (s *pathStand) requireOperatorAndSecret(t *testing.T, host string) {
	t.Helper()
	if err := s.connectAccount(t, pathOperator); err != nil {
		t.Errorf("the hub refused the operator: %v", err)
	}
	s.requireSecretReleased(t, host)
}

// requireOneGoesOn waits until one of the copies serves in the place of the older one that ended at since.
func (s *pathStand) requireOneGoesOn(t *testing.T, since time.Time, copies ...*brokerProcess) {
	t.Helper()
	s.brokers = testwait.Until(t, "a copy to go on without the older one", func() ([]*brokerProcess, bool) {
		at := slices.IndexFunc(copies, func(broker *brokerProcess) bool { return isHealthy(t, broker) })
		if at < 0 {
			return nil, false
		}
		return copies[at : at+1], true
	})
	s.brokers[0].AwaitListening(t)
	s.requireOperatorAndSecret(t, "example-host-after")
	if took := time.Since(since); took < loginTurn-2*time.Second || took > ninetySeconds {
		t.Errorf("the operator and a secret were back %s after the older copy ended, want about %s and %s at most", took, loginTurn, ninetySeconds)
	}
}

func TestACopyWithoutTheLoginsTablesStaysOutWhileAnotherOneServes(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		address func(t *testing.T, loginURL string) string
		killed  bool
	}{
		"nobody-answers-at-the-address": {func(t *testing.T, loginURL string) string {
			_, address, _ := awayFrom(t, loginURL)
			return address
		}, false},
		"the-database-is-silent": {func(t *testing.T, loginURL string) string {
			reads := &databaseReads{}
			reads.goSilent()
			return reads.relay(t, loginURL, 0)
		}, false},
		"the-key-cannot-be-read-and-the-older-one-is-killed": {func(t *testing.T, loginURL string) string {
			if _, err := connectTo(t, loginURL).Exec(t.Context(), `alter table connection_label_key rename column key to renamed`); err != nil {
				t.Fatal(err)
			}
			return loginURL
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			loginURL := storetest.URL(t)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			settings := []string{offersNative, startsOnNative, operatorAndDaemon}
			s.start(t, append(slices.Clone(settings), config.NATSLoginDatabaseVariable+"="+loginURL))
			s.awaitServing(t, 1)
			older, p := s.brokers[0], s.session(t, "ses_during")
			p.requireAdmittedOn(t, "native")

			settings = append(settings, config.NATSLoginDatabaseVariable+"="+row.address(t, loginURL))
			restarted := []*brokerProcess{s.startWaiting(t, settings...), s.startWaiting(t, settings...)}
			requireStaysOut(t, ninetySeconds, "while an older one serves", func() { p.requireAdmittedOn(t, "native") }, restarted...)
			s.requireOperatorAndSecret(t, "example-host-during")

			ended := time.Now()
			if row.killed {
				if err := older.Cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the older copy to end", older.Exited)
			} else {
				stopBroker(t, older)
			}
			s.requireOneGoesOn(t, ended, restarted...)
		})
	}
}

// TestACopyOfAnEarlierGenerationDoesNotCountAsServing leaves two behind that refuse each request with POLICY_STALE and
// still say that they serve.
func TestACopyOfAnEarlierGenerationDoesNotCountAsServing(t *testing.T) {
	t.Parallel()
	loginURL := storetest.URL(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	settings := []string{operatorAndDaemon, config.NATSLoginDatabaseVariable + "=" + loginURL}
	s.start(t, settings, settings)
	s.awaitServing(t, 2)
	s.runs(t, s.binary)
	newer := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, settings)})
	newer.AwaitRecord(t, loginAnswering, nil)
	s.awaitServing(t, 3)

	_, address, _ := awayFrom(t, loginURL)
	next := s.startWaiting(t, operatorAndDaemon, config.NATSLoginDatabaseVariable+"="+address)
	requireStaysOut(t, ninetySeconds, "while one of its own generation serves", func() {}, next)
	ended := time.Now()
	stopBroker(t, newer)
	s.requireOneGoesOn(t, ended, next)
	s.awaitServing(t, 3)
}

func TestACopyWithoutAHubIsReadyOnlyOnceItsTablesAreChangedOrNobodyElseServes(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ olderEnds, elsewhere bool }{
		"another-one-serves":                  {},
		"the-other-one-ends":                  {olderEnds: true},
		"two-at-the-hub-have-another-address": {elsewhere: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			loginURL := storetest.URL(t)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			settings := []string{offersNative, startsOnNative, namesPrograms, config.NATSLoginDatabaseVariable + "=" + loginURL}
			if row.elsewhere {
				s.start(t, settings, settings)
			} else {
				s.brokers = []*brokerProcess{s.startWithoutAHub(t, settings...)}
			}
			older := s.brokers
			s.awaitServing(t, len(older))
			p := s.session(t, "ses_during")

			release := holdTable(t, loginURL, `select from session_path_changes`)
			settings = append(settings, laterRelease(t, loginChange))
			if row.elsewhere {
				settings = append(settings, "BROKER_PUBLIC_URL=http://localhost:0")
			} else if !row.olderEnds {
				s.runs(t, s.binary)
			}
			began := time.Now()
			newer := startBroker(t, brokerOptions{Binary: s.binary, NoWaitForListening: true, Env: s.envWithoutAHub(settings...)})
			alone := func(since time.Time) {
				t.Helper()
				testwait.WithinPolling(t, ninetySeconds-time.Since(since), 100*time.Millisecond, "the new copy to be ready without its tables, since nobody else serves at its address", func() bool { return isHealthy(t, newer) })
				newer.AwaitListening(t)
				s.brokers = []*brokerProcess{newer}
				s.requireSecretReleased(t, "example-host-alone")
			}
			if row.elsewhere {
				alone(began)
			} else {
				requireStaysOut(t, ninetySeconds, "before its tables are changed, while an older one serves", func() { p.requireToldAlike(t, "native", "", older...) }, newer)
				s.requireSecretReleased(t, "example-host-during")
			}
			if row.olderEnds {
				ended := time.Now()
				stopBroker(t, older[0])
				alone(ended)
			}
			watch := connectTo(t, loginURL)
			if loginChange.made(t, watch) {
				t.Fatal("the tables were changed while something else held them")
			}
			release()
			testwait.Eventually(t, "the new copy to change the tables and be ready", func() bool { return loginChange.made(t, watch) && isHealthy(t, newer) })
			newer.AwaitListening(t)
			testwait.Eventually(t, "the new copy's token to name the path", func() bool {
				_, told, problem := p.token(t, newer)
				return told == "native" && problem == ""
			})
		})
	}
}

// TestAnOutageOfBothDatabasesLetsNoCopyJoinBeforeItsTurn is for a stack whose two databases stand on one server.
func TestAnOutageOfBothDatabasesLetsNoCopyJoinBeforeItsTurn(t *testing.T) {
	t.Parallel()
	begin := func(t *testing.T) (r *rollout, release func(), takeAway func(stalls bool), giveBack func()) {
		t.Helper()
		r = newRollout(t, loginChange, true, 0)
		own, ownURL, ownDatabase := awayFrom(t, r.databaseURL)
		login, loginURL, loginDatabase := awayFrom(t, r.tables)
		giveBack = func() { own.route(ownDatabase); login.route(loginDatabase) }
		takeAway = func(stalls bool) { own.takeAway(stalls); login.takeAway(stalls) }
		giveBack()
		through := []string{"BROKER_DATABASE_URL=" + ownURL, config.NATSLoginDatabaseVariable + "=" + loginURL}
		r.serve(t, 2, slices.Concat(r.older, through))
		release = holdTable(t, r.tables, `select from session_path_changes`)
		r.settings = append(r.settings, through...)
		r.startThird(t)
		testwait.Eventually(t, "the change to be due", func() bool { return strings.Contains(r.third.Log(), `"state":"migrating"`) })
		testwait.Eventually(t, "the third copy to have ended its start, for which it needs the auth service's own database", func() bool {
			_, said := healthOf(t, r.third)
			return strings.Contains(said, "LOGIN_LEVEL_PENDING")
		})
		return r, release, takeAway, giveBack
	}
	nothing := func() {}

	t.Run("they-go-silent-and-the-others-end", func(t *testing.T) {
		t.Parallel()
		r, release, takeAway, giveBack := begin(t)
		silent := time.Now()
		takeAway(true)
		for _, broker := range r.brokers {
			if err := broker.Cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
		}
		requireStaysOut(t, loginTurn-time.Second-time.Since(silent), "in the first minute after another one was seen", nothing, r.third)
		testwait.WithinPolling(t, ninetySeconds-time.Since(silent), 100*time.Millisecond, "the operator to get in while nobody can say who serves", func() bool { return r.connectAccount(t, pathOperator) == nil })
		if _, said := healthOf(t, r.third); strings.Contains(said, "LOGIN_LEVEL_PENDING") {
			t.Errorf("GET /healthz of a copy at the hub = %s, want another reason than its turn", said)
		}
		release()
		giveBack()
		r.requireSessionsGetIn(t)
	})

	t.Run("they-close-each-connection-for-thirty-seconds", func(t *testing.T) {
		t.Parallel()
		r, release, takeAway, giveBack := begin(t)
		takeAway(false)
		requireStaysOut(t, 30*loginSecond, "while no database answers", nothing, r.third)
		giveBack()
		requireStaysOut(t, 60*loginSecond+2*time.Second, "after both databases are back and the others serve on", nothing, r.third)
		if refused, reasons := decisions(t, r.third, "refused"); refused > 0 {
			t.Errorf("the third copy refused %v sign-ins before it was ready: %q", refused, reasons)
		}
		release()
		testwait.Eventually(t, "the third copy to be ready", func() bool { return r.thirdIsHealthy(t) })
		if !r.change.made(t, r.watch) {
			t.Error("the third copy is ready before the change is made")
		}
		r.requireAllServe(t)
	})
}
