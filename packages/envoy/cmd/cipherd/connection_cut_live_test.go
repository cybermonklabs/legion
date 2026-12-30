//go:build unix

package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	s := newCutStand(t, "ended-tcp", "ended-websocket", "twice-tcp", "twice-websocket", "one-half")
	t.Run("the-reason-with-the-hubs-half-alone-and-with-both", s.reasonsOfTheHalves)
	t.Run("a-changed-path", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[2], func(t *testing.T, transport, url string) {
			p, token := s.legacySession(t, "ses_changed_"+transport)
			conn := s.in(t, p, url, token)
			mail := s.mailTo(t, p, conn)
			changed := time.Now()
			number := s.changePath(t, p.name, s.nextMove())
			requireCutInTime(t, conn, changed, p.name)
			if last := mail.last.Load(); last.Before(changed) || last.After(changed.Add(cutBound)) {
				t.Errorf("the last mail by the old path came %s after the change, want one after it and within %s", last.Sub(changed), cutBound)
			}
			s.awaitCutOf(t, number)
			s.requireLogged(t, "session/"+p.name, "path_changed", "n3")
		})
	})
	t.Run("a-move-that-waits-for-the-end-of-the-old-path", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[1], func(t *testing.T, transport, url string) {
			p, token := s.legacySession(t, "ses_moved_"+transport)
			conn := s.in(t, p, url, token)
			asked, moved := s.nextMove(), time.Now()
			s.changePath(t, p.name, asked)
			testwait.WithinPolling(t, soon, pathAskEvery, "the change to say that the old path has ended", func() bool {
				status, answer := s.askOf(t, s.brokers[1], p.name, asked)
				if status != http.StatusOK {
					t.Fatalf("the same change of %s again = %d %v, want 200", p.name, status, answer)
				}
				return answer["from_path_ended"] == true
			})
			if !conn.IsClosed() {
				t.Error("the change says that the old path has ended while a connection by it stands")
			}
			t.Logf("the change said so after %s", time.Since(moved).Round(time.Millisecond))
		})
	})
	t.Run("a-move-right-after-a-new-link", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[2], func(t *testing.T, transport, url string) {
			p, token := s.legacySession(t, "ses_linked_"+transport)
			conn := s.in(t, p, url, token)
			closed := make(chan time.Time, 1)
			conn.SetClosedHandler(func(*nats.Conn) { closed <- time.Now() })
			asked, linked := s.nextMove(), time.Now()
			s.giveNewLink(t, s.brokers[0], p.name)
			s.changePath(t, p.name, asked)
			testwait.WithinPolling(t, soon, pathAskEvery, "the change to say that the old path has ended", func() bool {
				_, answer := s.askOf(t, s.brokers[1], p.name, asked)
				return answer["from_path_ended"] == true
			})
			if !conn.IsClosed() {
				t.Error("the change says that the old path has ended while a connection from before the new link stands")
			}
			if took := testwait.Receive(t, "the end of the connection by the old link", closed).Sub(linked); took > cutBound {
				t.Errorf("the connection by the old link was cut %s after the new one, want %s at most", took, cutBound)
			}
		})
	})
	t.Run("an-ended-pod", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[0], func(t *testing.T, _, url string) {
			bad, good := uuid.NewString(), uuid.NewString()
			token := s.podToken(t, bad)
			badConn, goodConn := requireServiceIn(t, url, token, "the bad pod"), requireServiceIn(t, url, s.podToken(t, good), "the good pod")
			ended := time.Now()
			at, number := s.end(t, map[string]any{"pod_uid": bad})
			requireCutInTime(t, badConn, ended, "the bad pod")
			s.requireServiceOut(t, token, "the ended pod")
			s.requireServiceOut(t, s.podToken(t, bad), "the ended pod with a new token")
			s.awaitCutOf(t, number)
			if err := goodConn.FlushTimeout(5 * time.Second); err != nil {
				t.Errorf("the other pod of the service lost its connection: %v", err)
			}
			requireServiceIn(t, url, s.podToken(t, good), "the good pod's next connection")
			s.requireLogged(t, "jsread/"+cutReader, "pod_ended", "n1")
			s.requireActLogged(t, map[string]any{"act": "pod_ended", "pod_uid": bad}, at)
		})
	})
	t.Run("an-ended-account", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[1], func(t *testing.T, transport, url string) {
			name := "ended-" + transport
			token := s.machineToken(t, name, time.Now().Add(-time.Minute))
			conn := requireServiceIn(t, url, token, "the machine")
			ended := time.Now()
			at, _ := s.end(t, map[string]any{"account": "google:" + cutMachine(name)})
			requireCutInTime(t, conn, ended, "the machine")
			s.requireServiceOut(t, token, "the ended account's token")
			requireServiceIn(t, url, s.newerMachineToken(t, name, at), "the machine with a newer token")
			s.requireLogged(t, "measure/"+cutMachine(name), "account_ended", "n2")
			s.requireActLogged(t, map[string]any{"act": "account_ended", "account": cutMachine(name)}, at)
		})
	})
	t.Run("a-session-of-an-ended-pod", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[2], func(t *testing.T, transport, url string) {
			pod := uuid.NewString()
			bad, token := s.sessionOfPod(t, "ses_ended_pod_"+transport, pod)
			good, goodToken := s.sessionOfPod(t, "ses_good_pod_"+transport, uuid.NewString())
			badConn, goodConn := s.in(t, bad, url, token), s.in(t, good, url, goodToken)
			ended := time.Now()
			_, number := s.endAtTheHubAlone(t, pod, map[string]any{"pod_uid": pod})
			requireCutInTime(t, badConn, ended, bad.name)
			s.requireSessionOut(t, bad, token)
			s.awaitCutOf(t, number)
			if err := goodConn.FlushTimeout(5 * time.Second); err != nil {
				t.Errorf("a session in another pod lost its connection: %v", err)
			}
			s.in(t, good, url, goodToken)
			s.requireLogged(t, "session/"+bad.name, "pod_ended", "n3")
		})
	})
	t.Run("the-sessions-of-an-ended-account", func(t *testing.T) {
		t.Parallel()
		fleet := func(name string, issued time.Time) (pathSession, string) {
			return s.sessionBy(t, name, machineForm(s.fleetToken(t, issued), name))
		}
		tcp, tcpToken := fleet("ses_fleet_tcp", time.Now().Add(-time.Minute))
		websocket, websocketToken := fleet("ses_fleet_websocket", time.Now().Add(-time.Minute))
		conns := map[string]*nats.Conn{
			tcp.name:       s.in(t, tcp, s.hubs[0].URL(), tcpToken),
			websocket.name: s.in(t, websocket, s.hubs[1].WebSocketURL(), websocketToken),
		}
		ended := time.Now()
		at, number := s.endAtTheHubAlone(t, poolFleetAccount, map[string]any{"account": "google:" + poolFleetAccount})
		for name, conn := range conns {
			requireCutInTime(t, conn, ended, name)
		}
		s.requireSessionOut(t, tcp, tcpToken)
		s.awaitCutOf(t, number)
		issued := at.Truncate(time.Second).Add(time.Second)
		awaitTime(t, issued)
		newer, newerToken := fleet("ses_fleet_newer", issued)
		s.in(t, newer, s.hubs[0].URL(), newerToken)
		s.requireLogged(t, "session/"+tcp.name, "account_ended", "n1")
		s.requireLogged(t, "session/"+websocket.name, "account_ended", "n2")
	})
	t.Run("an-account-ended-twice", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[0], func(t *testing.T, transport, url string) {
			name := "twice-" + transport
			first := requireServiceIn(t, url, s.machineToken(t, name, time.Now().Add(-time.Minute)), "the machine")
			endedFirst := time.Now()
			at, number := s.end(t, map[string]any{"account": "google:" + cutMachine(name)})
			s.awaitRow(t, number, "to be found", `found_at is not null`)
			token := s.newerMachineToken(t, name, at)
			second := requireServiceIn(t, url, token, "the machine with a newer token")
			awaitTime(t, endedFirst.Add(3*time.Second))
			endedAgain := time.Now()
			_, numberAgain := s.end(t, map[string]any{"account": "google:" + cutMachine(name)})
			requireCutInTime(t, second, endedAgain, "the machine with a newer token")
			requireCutInTime(t, first, endedFirst, "the machine")
			s.requireServiceOut(t, token, "the token from between the two ends")
			if numberAgain == number {
				t.Errorf("both ends are the row %d, want one for each", number)
			}
		})
	})
}

// reasonsOfTheHalves counts the refusals of the whole stand, so nothing else may sign in meanwhile.
func (s *cutStand) reasonsOfTheHalves(t *testing.T) {
	const machine = "one-half"
	url, pods := s.hubs[0].URL(), []string{uuid.NewString(), uuid.NewString()}
	ofPod, ofPodToken := s.sessionOfPod(t, "ses_one_half_pod", pods[0])
	ofAccount, ofAccountToken := s.sessionBy(t, "ses_one_half_account", machineForm(
		mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), "ses_one_half_account"))
	podsOwn, accountsOwn := s.podToken(t, pods[1]), s.machineToken(t, machine, time.Now().Add(-time.Minute))
	for _, row := range []struct {
		name, field, value, record string
		signIn                     func() (*nats.Conn, error)
		kind, withBoth             string
	}{
		{"a-session-of-the-pod", "pod_uid", pods[0], pods[0], func() (*nats.Conn, error) { return ofPod.signInAt(url, ofPodToken) }, "session", "token_not_live"},
		{"a-session-of-the-account", "account", "google:" + pinnedFleetAccount, pinnedFleetAccount, func() (*nats.Conn, error) { return ofAccount.signInAt(url, ofAccountToken) }, "session", "token_not_live"},
		{"the-pods-own-token", "pod_uid", pods[1], pods[1], func() (*nats.Conn, error) { return serviceAt(url, podsOwn) }, "service", "service_ended"},
		{"the-accounts-own-token", "account", "google:" + cutMachine(machine), cutMachine(machine), func() (*nats.Conn, error) { return serviceAt(url, accountsOwn) }, "service", "service_ended"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireReason := func(stored, want string) {
				t.Helper()
				if got := s.reasonOfRefusal(t, row.signIn); got != `kind="`+row.kind+`",outcome="refused",reason="`+want+`"` {
					t.Errorf("with %s stored the hub's refusal counts as %s, want the kind %s and the reason %s", stored, got, row.kind, want)
				}
			}
			s.endAtTheHubAlone(t, row.record, map[string]any{row.field: row.value})
			requireReason("the hub's half alone", "service_ended")
			s.end(t, map[string]any{row.field: row.value})
			requireReason("both halves", row.withBoth)
		})
	}
}

// reasonOfRefusal signs in again where the read of the ends had no answer in its time.
func (s *cutStand) reasonOfRefusal(t *testing.T, signIn func() (*nats.Conn, error)) (reason string) {
	t.Helper()
	refusals := func() map[string]float64 {
		t.Helper()
		counted := map[string]float64{}
		for _, broker := range s.brokers {
			for labels, n := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
				if strings.Contains(labels, `outcome="refused"`) {
					counted[labels] += n
				}
			}
		}
		return counted
	}
	testwait.WithinPolling(t, soon, pathAskEvery, "a refusal whose reason is not an unread end", func() bool {
		before := refusals()
		if conn, err := signIn(); err == nil {
			conn.Close()
			t.Fatal("the hub let an ended right in")
		}
		reason = testwait.Until(t, "the auth processes to count the refusal", func() (string, bool) {
			for labels, n := range refusals() {
				if n > before[labels] {
					return labels, true
				}
			}
			return "", false
		})
		return !strings.Contains(reason, "login_database_unread")
	})
	return reason
}

func (s *cutStand) sessionOfPod(t *testing.T, name, pod string) (pathSession, string) {
	t.Helper()
	newPlainBroker(s.brokers[0].Addr).registered(t, mintPodToken(t, s.cluster, s.key, podAccount, enrolmentAudience, pod), name,
		accountToken(t, s.cluster, s.key, registrarAccount))
	return s.sessionBy(t, name, exchangeForm(mintPodToken(t, s.cluster, s.key, podAccount, exchangeAudience, pod), name))
}

func (s *cutStand) sessionBy(t *testing.T, name string, form url.Values) (pathSession, string) {
	t.Helper()
	p := pathSession{pathStand: s.pathStand, name: name, proof: proofKey(t)}
	token, _, problem := p.tokenFor(t, s.brokers[0], with(form, oauthwire.FormPaths, "legacy native"))
	if problem != "" {
		t.Fatalf("the token of %s names the problem %q, want none", name, problem)
	}
	return p, token
}

func (s *cutStand) fleetToken(t *testing.T, issued time.Time) string {
	t.Helper()
	claims := s.google.Claims(poolFleetAccount, machineAudience)
	claims["email"], claims["email_verified"] = poolFleetAccount, true
	claims["iat"], claims["exp"] = issued.Unix(), issued.Add(time.Hour).Unix()
	return s.google.Mint(t, s.googleKey, claims)
}

// requireSessionOut asks with a token that the broker still calls live, so that it is the end which keeps
// the session out.
func (s *cutStand) requireSessionOut(t *testing.T, p pathSession, token string) {
	t.Helper()
	if answer := newPlainBroker(s.brokers[0].Addr).introspected(t, token, accountToken(t, s.cluster, s.key, apiAccount)); !answer.Active {
		t.Errorf("the broker calls the token of %s ended, so its refusal at the hub says nothing of the end that the hub's sign-in reads", p.name)
	}
	for _, hub := range s.hubs {
		for _, url := range []string{hub.URL(), hub.WebSocketURL()} {
			testwait.WithinPolling(t, soon, pathAskEvery, fmt.Sprintf("the refusal of %s at %s", p.name, hub.Name()), func() bool {
				conn, err := p.signInAt(url, token)
				closedBeforeTheClientRead := errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
				if err == nil {
					conn.Close()
					t.Errorf("the hub's server %s let the ended session %s in", hub.Name(), p.name)
				} else if !closedBeforeTheClientRead && !errors.Is(err, nats.ErrAuthorization) {
					t.Errorf("the sign-in of %s at %s ended with %v, want the hub's refusal", p.name, hub.Name(), err)
				}
				return !closedBeforeTheClientRead
			})
		}
	}
}

func (s *cutStand) newerMachineToken(t *testing.T, name string, ended time.Time) string {
	t.Helper()
	issued := ended.Truncate(time.Second).Add(time.Second)
	awaitTime(t, issued)
	return s.machineToken(t, name, issued)
}

func (s *cutStand) requireActLogged(t *testing.T, fields map[string]any, at time.Time) {
	t.Helper()
	fields["by"], fields["at"] = pathOperator, at.UTC().Format(time.RFC3339Nano)
	testwait.WithinPolling(t, soon, 50*time.Millisecond, fmt.Sprintf("an auth process to log the operator's act %v", fields), func() bool {
		return slices.ContainsFunc(s.brokers, func(broker *brokerProcess) bool {
			return len(recordsWith(broker.Log(), "login: an operator's act was stored", fields)) == 1
		})
	})
}

func TestASignInThatWasJudgedBeforeTheEndIsCut(t *testing.T) {
	t.Parallel()
	s := newCutStand(t, "late-tcp", "late-websocket")
	hub := s.hubs[0]
	changed := func(t *testing.T, p pathSession) int64 { return s.changePath(t, p.name, s.nextMove()) }
	var pod string
	var accountEnded time.Time
	for i, row := range []struct {
		name, url string
		session   func(t *testing.T, name string) (pathSession, string)
		end       func(t *testing.T, p pathSession) (number int64)
	}{
		{"its-answer-is-held-across-the-first-look/tcp", hub.URL(), s.legacySession, changed},
		{"its-answer-is-held-across-the-first-look/websocket", hub.WebSocketURL(), s.legacySession, changed},
		{"its-pod-ends-while-its-answer-is-held", hub.URL(), func(t *testing.T, name string) (pathSession, string) {
			pod = uuid.NewString()
			return s.sessionOfPod(t, name, pod)
		}, func(t *testing.T, _ pathSession) (number int64) {
			_, number = s.end(t, map[string]any{"pod_uid": pod})
			return number
		}},
		{"its-account-ends-while-its-answer-is-held", hub.WebSocketURL(), func(t *testing.T, name string) (pathSession, string) {
			issued := time.Now().Add(-time.Minute)
			if !accountEnded.IsZero() {
				issued = accountEnded.Truncate(time.Second).Add(time.Second)
				awaitTime(t, issued)
			}
			return s.sessionBy(t, name, machineForm(s.fleetToken(t, issued), name))
		}, func(t *testing.T, _ pathSession) (number int64) {
			accountEnded, number = s.end(t, map[string]any{"account": "google:" + poolFleetAccount})
			return number
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			const hubWaits, looked, beforeTheLook = 1700 * time.Millisecond, 1200 * time.Millisecond, 300 * time.Millisecond
			tries := 0
			testwait.UntilPolling(t, pathAskEvery, "a sign-in that is held across the first look and is admitted", func() (string, bool) {
				tries++
				p, token := row.session(t, fmt.Sprintf("ses_held_%d_%d", i, tries))
				s.in(t, p, row.url, token).Close()
				_, earlier := s.end(t, map[string]any{"pod_uid": uuid.NewString()})
				s.awaitRow(t, earlier, "to be found", `found_at is not null`)
				lastLook := valueOf[time.Time](t, s, `select found_at from nats_cuts where number = $1`, earlier)
				held := s.door.holdNextAnswer()
				awaitTime(t, lastLook.Add(lookEvery-beforeTheLook))
				signing := p.signInMeanwhileAt(row.url, token)
				testwait.Receive(t, "the sign-in to be judged", held.judged)
				judged := time.Now()
				number := row.end(t, p)
				found := testwait.Holds(time.Until(judged.Add(hubWaits-looked)), 5*time.Millisecond, func() bool {
					return valueOf[bool](t, s, `select found_at is not null from nats_cuts where number = $1`, number)
				})
				if found {
					testwait.Pause(looked)
				}
				close(held.goOn)
				in := testwait.Receive(t, "the end of the held sign-in", signing)
				if in.err != nil {
					return "the hub gave the sign-in up: " + in.err.Error(), false
				}
				t.Cleanup(in.conn.Close)
				requireCutInTime(t, in.conn, judged, p.name)
				return "no look was over while the answer was held", found
			})
		})
	}

	for _, statement := range []string{
		`create function commit_late() returns trigger language plpgsql as $$ begin perform pg_catalog.pg_sleep(7); return null; end $$`,
		`create constraint trigger commit_late after insert or update on nats_ended deferrable initially deferred for each row execute function commit_late()`,
	} {
		if _, err := s.db.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("its-end-commits-after-seven-seconds", func(t *testing.T) {
		onEachTransport(t, s.hubs[2], func(t *testing.T, transport, url string) {
			name := "late-" + transport
			token := s.machineToken(t, name, time.Now().Add(-time.Minute))
			asked, stored := time.Now(), s.storeEndMeanwhile(t, cutMachine(name))
			awaitTime(t, asked.Add(4500*time.Millisecond))
			conn := requireServiceIn(t, url, token, "the machine while its end is not committed")
			if len(stored) != 0 {
				t.Fatal("UNKNOWN: the end was committed before the machine signed in")
			}
			if err := testwait.Receive(t, "the end to be committed", stored); err != nil {
				t.Fatal(err)
			}
			requireCutInTime(t, conn, time.Now(), "the machine")
			s.requireServiceOut(t, token, "the ended account's token")
		})
	})
}

func clockOf(when time.Time) string { return when.UTC().Format("15:04:05.000") }

func TestAServerThatStandsStillKeepsTheEndOpenAndCutsOnceItGoesOn(t *testing.T) {
	t.Parallel()
	requireCutOnceItGoesOn(t, newCutStand(t), 30*time.Second, false)
}

func TestFrozenMoveDoesNotWaitForItsCut(t *testing.T) {
	t.Parallel()
	requireCutOnceItGoesOn(t, newCutStandOn(t, frozenBuild()), frozenLoginAndSpare+2*time.Second, true)
}

// requireCutOnceItGoesOn has the server of two sessions stand still. PathEnded is whether every login by
// their old path is over meanwhile, which a move goes by while the row is open.
func requireCutOnceItGoesOn(t *testing.T, s *cutStand, still time.Duration, pathEnded bool) {
	t.Helper()
	t.Cleanup(func() {
		for _, hub := range s.hubs {
			t.Logf("the log of %s:\n%s", hub.Name(), hub.Log())
		}
	})
	stoppedHub, besideHub := s.serverWithoutSignIns(t)
	s.sendFrom(t, besideHub)
	type held struct {
		pathSession
		url, beside, token string
		conn, again        *nats.Conn
		signedInAgain      time.Time
		to, from           *mail
		mailAgain          nativeMail

		asked  pathAsked
		row    int64
		closed time.Time
	}
	var sessions []*held
	for transport, urls := range map[string][2]string{"tcp": {stoppedHub.URL(), besideHub.URL()}, "websocket": {stoppedHub.WebSocketURL(), besideHub.WebSocketURL()}} {
		p, token := s.legacySession(t, "ses_on_a_still_server_"+transport)
		sessions = append(sessions, &held{pathSession: p, url: urls[0], beside: urls[1], token: token})
	}
	for _, session := range sessions {
		session.conn = s.in(t, session.pathSession, session.url, session.token)
		session.to, session.from = s.mailTo(t, session.pathSession, session.conn), s.mailFrom(t, session.pathSession, session.conn)
	}

	goOn := stoppedHub.Freeze(t)
	stopped := time.Now()
	t.Logf("%s %s stands still", clockOf(stopped), stoppedHub.Name())
	requireStanding := func() {
		t.Helper()
		for _, session := range sessions {
			if session.conn.IsClosed() {
				t.Fatalf("UNKNOWN: the connection of %s ended %s after its server stood still, and not by a cut (%v)", session.name, time.Since(stopped), session.conn.LastError())
			}
		}
	}
	requireStanding()
	var rows []int64
	for _, session := range sessions {
		session.asked = s.nextMove()
		session.row = s.changePath(t, session.name, session.asked)
		rows = append(rows, session.row)
		t.Logf("%s the old path of %s has ended, by row %d", clockOf(time.Now()), session.name, session.row)
	}
	silent := map[string]float64{`reason="server_silent"`: float64(len(rows)), `reason="server_unnamed"`: 0, `reason="connection_stays"`: 0, `reason="kind_unknown"`: 0}
	countedOnce := func() bool {
		return !slices.ContainsFunc(s.overdue(t), func(counts map[string]float64) bool { return !maps.Equal(counts, silent) })
	}
	told := false
	for time.Since(stopped) < still {
		if open := s.openOf(t, rows); open != len(rows) {
			t.Fatalf("%d of %d ends are open %s after the server stood still, want all", open, len(rows), time.Since(stopped))
		}
		if !told && countedOnce() {
			told = true
			t.Logf("%s each auth process has counted both ends as overdue for a silent server", clockOf(time.Now()))
		}
		testwait.Pause(500 * time.Millisecond)
	}
	if !countedOnce() {
		t.Errorf("the overdue ends are counted as %v while the server stands still, want %v by each auth process", s.overdue(t), silent)
	}
	requireStanding()
	for _, session := range sessions {
		if status, answer := s.askOf(t, s.brokers[0], session.name, session.asked); status != http.StatusOK || answer["from_path_ended"] != pathEnded {
			t.Errorf("the change of %s again = %d %v while its row is open, want 200 with from_path_ended %t", session.name, status, answer, pathEnded)
		}
	}
	if pathEnded {
		for _, session := range sessions {
			token, told, problem := session.pathSession.token(t, s.brokers[0])
			if told != "native" || problem != "" {
				t.Fatalf("the new token of %s names the path %q and the problem %q, want native and none", session.name, told, problem)
			}
			session.signedInAgain = time.Now()
			session.again = s.in(t, session.pathSession, session.beside, token)
			session.mailAgain = s.nativeMail(t, session.pathSession, session.again)
			t.Logf("%s %s is let in at %s by its new path, %s after the server stood still", clockOf(session.signedInAgain), session.name, besideHub.Name(), session.signedInAgain.Sub(stopped).Round(time.Millisecond))
		}
		if open := s.openOf(t, rows); open != len(rows) {
			t.Errorf("%d of %d ends are open once their sessions are in again, want all", open, len(rows))
		}
	}

	answered := s.door.nextListOf(stoppedHub.Name())
	wentOn := time.Now()
	goOn()
	t.Logf("%s %s goes on", clockOf(wentOn), stoppedHub.Name())
	for _, session := range sessions {
		testwait.WithinPolling(t, time.Until(wentOn.Add(cutBound)), 5*time.Millisecond, "the connection of "+session.name+" to end once its server goes on", session.conn.IsClosed)
		session.closed = time.Now()
		t.Logf("%s the connection of %s is closed, %s after its server went on; the server's last word to it was %v",
			clockOf(session.closed), session.name, session.closed.Sub(wentOn).Round(time.Millisecond), session.conn.LastError())
	}
	t.Logf("%s %s gave its first answer", clockOf(testwait.Receive(t, "the first answer of the server that stood still", answered)), stoppedHub.Name())
	for _, session := range sessions {
		s.awaitCutOf(t, session.row)
		t.Logf("%s row %d is finished", clockOf(time.Now()), session.row)
	}
	if pathEnded {
		for _, session := range sessions {
			s.requireStays(t, session.again, session.signedInAgain, session.name)
			session.mailAgain.requireFlows(t, session.name)
		}
	}
	for _, session := range sessions {
		for process, broker := range s.brokers {
			for _, line := range recordsWith(broker.Log(), cutOfOne, map[string]any{"user": "session/" + session.name}) {
				t.Logf("auth process %d had %s end the connection of %s: %v, error %v", process, line["server"], session.name, line["outcome"], line["error"])
			}
		}
		for _, hub := range s.hubs {
			if conn, err := session.signInAt(hub.URL(), session.token); err == nil {
				conn.Close()
				t.Errorf("%s let %s in again by the token of its old path", hub.Name(), session.name)
			} else if !errors.Is(err, nats.ErrAuthorization) {
				t.Errorf("the sign-in of %s at %s by the token of its old path ended with %v, want the hub's refusal", session.name, hub.Name(), err)
			}
		}
	}
}

func (s *cutStand) openOf(t *testing.T, rows []int64) int {
	t.Helper()
	return valueOf[int](t, s, `select count(*) from nats_cuts where number = any($1) and finished_at is null`, rows)
}

func TestFrozenListChangeUsesExpiryWithoutAFalseProof(t *testing.T) {
	t.Parallel()
	s := newCutStandOn(t, frozenBuild())
	s.startCutting(t, s.withEntries(twoLists()...)...)
	stoppedHub, besideHub := s.serverWithoutSignIns(t)
	s.sendFrom(t, besideHub)
	var others []string
	for _, hub := range s.hubs {
		if hub != stoppedHub {
			others = append(others, hub.Name())
		}
	}
	t.Cleanup(func() { t.Logf("the log of %s:\n%s", stoppedHub.Name(), stoppedHub.Log()) })
	type held struct {
		pathSession
		url, beside, token      string
		conn, again             *nats.Conn
		signedIn, signedInAgain time.Time
		mailAgain               nativeMail
	}
	var sessions []*held
	for transport, urls := range map[string][2]string{"tcp": {stoppedHub.URL(), besideHub.URL()}, "websocket": {stoppedHub.WebSocketURL(), besideHub.WebSocketURL()}} {
		p := s.session(t, "ses_with_another_list_"+transport)
		token, told, problem := p.token(t, s.brokers[0])
		if told != "native" || problem != "" {
			t.Fatalf("the first token of %s names the path %q and the problem %q, want native and none", p.name, told, problem)
		}
		sessions = append(sessions, &held{pathSession: p, url: urls[0], beside: urls[1], token: token})
	}
	for _, session := range sessions {
		session.signedIn = time.Now()
		session.conn = s.in(t, session.pathSession, session.url, session.token)
	}
	goOn := stoppedHub.Freeze(t)
	stopped := time.Now()
	t.Logf("%s %s stands still", clockOf(stopped), stoppedHub.Name())
	requireStanding := func() {
		t.Helper()
		for _, session := range sessions {
			if session.conn.IsClosed() {
				t.Fatalf("UNKNOWN: the first connection of %s ended %s after its server stood still (%v)", session.name, time.Since(stopped), session.conn.LastError())
			}
		}
	}
	requireStanding()
	for _, session := range sessions {
		session.token = session.tokenWithAnotherList(t, s.brokers[1], "projects")
	}
	looks := map[string]*listLook{}
	testwait.UntilPolling(t, 500*time.Millisecond, "the other list of each session to be let in", func() (int, bool) {
		in := 0
		for _, session := range sessions {
			if session.again != nil {
				in++
				continue
			}
			asked := time.Now()
			conn, err := session.signInAt(session.beside, session.token)
			if err == nil {
				t.Cleanup(conn.Close)
				session.again, session.signedInAgain = conn, asked
				if took := time.Since(session.signedIn); took < frozenLoginAndSpare {
					t.Errorf("%s was let in with another list %s after its first login, want no sooner than %s", session.name, took, frozenLoginAndSpare)
				}
				continue
			}
			if !errors.Is(err, nats.ErrAuthorization) {
				t.Fatalf("the sign-in of %s with another list ended with %v, want in or refused", session.name, err)
			}
			if look := s.lookOf(t, session.name); look != nil {
				if first := looks[session.name]; first != nil && first.generation != look.generation {
					t.Errorf("the look for %s became another one while its server stood still", session.name)
				}
				looks[session.name] = look
			}
		}
		return in, in == len(sessions)
	})
	for _, session := range sessions {
		t.Logf("%s is let in at %s with another list %s after its first login; the last look for it was %+v",
			session.name, besideHub.Name(), session.signedInAgain.Sub(session.signedIn).Round(time.Millisecond), looks[session.name])
		if look := looks[session.name]; look == nil || look.finished || !slices.Equal(look.second, others) {
			t.Errorf("the last look for %s was %+v, want one that is not finished, with both answers of the two other servers alone", session.name, look)
		}
		session.mailAgain = s.nativeMail(t, session.pathSession, session.again)
	}
	requireStanding()
	requireNoRow := func(when string) {
		t.Helper()
		if rows := valueOf[int](t, s, `select count(*) from nats_cuts`); rows != 0 {
			t.Errorf("%d ends are stored %s, want none", rows, when)
		}
	}
	requireNoRow("once the other list is in")
	for process, counts := range s.overdue(t) {
		for reason, count := range counts {
			if count != 0 {
				t.Errorf("process %d counts %v ends as overdue for %s, want none for a look", process, count, reason)
			}
		}
	}

	wentOn := time.Now()
	goOn()
	t.Logf("%s %s goes on", clockOf(wentOn), stoppedHub.Name())
	for _, session := range sessions {
		testwait.WithinPolling(t, time.Until(wentOn.Add(cutBound)), 5*time.Millisecond, "the first connection of "+session.name+" to end once its server goes on", session.conn.IsClosed)
		t.Logf("%s the first connection of %s has ended, %s after its server went on; the server's last word to it was %v",
			clockOf(time.Now()), session.name, time.Since(wentOn).Round(time.Millisecond), session.conn.LastError())
	}
	testwait.Pause(time.Second)
	for _, session := range sessions {
		s.requireStays(t, session.again, session.signedInAgain, session.name)
		session.mailAgain.requireFlows(t, session.name)
		for process, broker := range s.brokers {
			if cuts := recordsWith(broker.Log(), cutOfOne, map[string]any{"user": "session/" + session.name}); len(cuts) != 0 {
				t.Errorf("auth process %d asked for the end of %s: %v, want the server alone to end the first connection", process, session.name, cuts)
			}
		}
	}
	requireNoRow("after the server went on")
}

func TestNothingFromAfterTheEndReachesASessionOnAServerThatIsCutOff(t *testing.T) {
	t.Parallel()
	s := newCutStand(t)
	var sessions []pathSession
	var conns []*nats.Conn
	var mails []*mail
	for transport, url := range map[string]string{"tcp": s.hubs[2].URL(), "websocket": s.hubs[2].WebSocketURL()} {
		p, token := s.legacySession(t, "ses_on_a_lone_server_"+transport)
		conn := s.in(t, p, url, token)
		sessions, conns, mails = append(sessions, p), append(conns, conn), append(mails, s.mailTo(t, p, conn))
	}
	s.routes.takeAway(false)
	alone := func() bool { return len(s.hubs[2].RoutedTo(t)) == 0 }
	testwait.WithinPolling(t, soon, 50*time.Millisecond, "n3 to have no route to the other servers", alone)
	for i, p := range sessions {
		changed := time.Now()
		s.changePath(t, p.name, s.nextMove())
		sent := mails[i].sent.Load()
		requireCutInTime(t, conns[i], changed, p.name)
		if heard := mails[i].heard.Load(); heard > sent {
			t.Errorf("%s heard message %d, and only %d were sent before its end was stored", p.name, heard, sent)
		}
	}
	if !alone() {
		t.Error("UNKNOWN: n3 has a route to another server again, so this run says nothing about a server that is cut off")
	}
	for process, broker := range s.brokers {
		if unlabelled := scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_cut_unlabelled_total")[""]; unlabelled != 0 {
			t.Errorf("process %d cut %v connections without a label, want none", process, unlabelled)
		}
	}
}
