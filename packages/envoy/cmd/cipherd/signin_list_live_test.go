//go:build unix

package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

func signInListSettings(address string, keys map[string]ed25519.PublicKey) []string {
	var trusted []string
	for id, key := range keys {
		trusted = append(trusted, id+"="+base64.RawURLEncoding.EncodeToString(key))
	}
	return []string{
		"BROKER_NATS_SIGNIN_LIST_URL=" + address, "BROKER_NATS_SIGNIN_LIST_SOURCE=" + signinendstest.Source,
		"BROKER_NATS_SIGNIN_LIST_KEYS=" + strings.Join(trusted, " "),
	}
}

func startSignInService(t *testing.T) (service *signinendstest.Service, settings []string) {
	t.Helper()
	service = signinendstest.New("h1")
	service.Hold = time.Second
	return service, signInListSettings(service.Start(t))
}

// listed is somebody whose session an end of kind closes, and another one whose session it leaves. named is the
// record as the service writes it, which keeps the capitals of a person's address.
func (s *rightsStand) listed(t *testing.T, kind string) (holder, other rightHolder, named func(token string) string) {
	t.Helper()
	recordOf := func(token string) string { return s.recordOf(t, kind, token) }
	name := "listed-" + kind
	switch kind {
	case "token", "credential":
		return s.login(t, name, "first-machine"), s.login(t, name, "second-machine"), recordOf
	case "signin":
		holder, other = s.signIn(t, name, "listed-account"), s.signIn(t, name, "listed-account")
		return holder, other, func(string) string {
			return valueOf[string](t, s.cutStand, `select id::text from person_signins where thumbprint = $1`, holder.thumbprint(t))
		}
	case "person":
		holder = s.login(t, name, "first-machine")
		return holder, s.login(t, "beside-"+name, "second-machine"), func(string) string { return strings.ToUpper(holder.person) }
	case "service":
		holder = rightHolder{rightsStand: s, key: proofKey(t), asks: func(session string) url.Values {
			return machineForm(mintMachineToken(t, s.google, s.googleKey, poolFleetAccount, machineAudience, true, "", ""), session)
		}}
		return holder, s.login(t, name, "second-machine"), func(token string) string {
			_, answer := newPlainBroker(s.brokers[0].Addr).introspect(t, token, s.apiToken)
			service, _ := answer["service"].(string)
			if service == "" {
				t.Fatalf("the session acts for no service: %v", answer)
			}
			return service
		}
	}
	t.Fatalf("no session of this test has a record of the kind %q", kind)
	return holder, other, nil
}

func TestAnEndAtTheSignInServiceIsCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	service, settings := startSignInService(t)
	service.Wait = time.Minute
	s := newRightsStandWith(t, deployedTimesBuild(), func(s *rightsStand) { s.env = append(s.env, settings...) })
	for _, broker := range s.brokers {
		broker.AwaitRecord(t, signinlist.CountsMessage, nil)
	}
	for _, kind := range signinlist.Kinds() {
		t.Run("a-"+string(kind), func(t *testing.T) {
			t.Parallel()
			holder, other, named := s.listed(t, string(kind))
			session, beside := holder.enters(t, "ses_listed_"+string(kind)), other.enters(t, "ses_beside_listed_"+string(kind))
			record := named(session.token)
			ended := time.Now()
			service.End(kind, record)
			requireCutInTime(t, session.conn, ended, session.name)
			s.requireLogged(t, "session/"+session.name, signinlist.Cause, session.server)
			conn, err := session.signInAt(session.url, session.token)
			session.requireRefused(t, signedIn{conn: conn, err: err}, "by the token that ended")
			const ofTheEnd = `select count(*) from nats_cuts where kind = $1 and lower(record) = lower($2)`
			testwait.WithinPolling(t, soon, 50*time.Millisecond, "the end of the "+string(kind)+" to be finished", func() bool {
				return valueOf[int](t, s.cutStand, ofTheEnd+` and finished_at is not null`, string(kind), record) > 0
			})
			s.requireStays(t, beside.conn, beside.since, beside.name)
			if rows := valueOf[int](t, s.cutStand, ofTheEnd, string(kind), record); rows != 1 {
				t.Errorf("two copies that read the list wrote %d rows of one end, want 1", rows)
			}
			other.enters(t, beside.name)
		})
	}
}

func TestWithoutTheAddressOfASignInServiceNothingOfItRuns(t *testing.T) {
	t.Parallel()
	service, settings := startSignInService(t)
	s := newRightsStandWith(t, deployedTimesBuild(), func(*rightsStand) {})
	t.Run("an-end-there-cuts-nothing", func(t *testing.T) {
		t.Parallel()
		login := s.login(t, "unlisted", "first-machine")
		session := login.enters(t, "ses_unlisted")
		service.End("token", s.recordOf(t, "token", session.token))
		if testwait.Holds(cutBound+natslogin.LookEvery, 50*time.Millisecond, session.conn.IsClosed) {
			t.Error("the connection was cut for an end that no copy reads")
		}
		s.requireStays(t, session.conn, session.since, session.name)
		if requests := service.Requests(); len(requests) != 0 {
			t.Errorf("the sign-in service got the requests %q, want none", requests)
		}
		for _, broker := range s.brokers {
			if series := scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_signin_list_breaks_total"); len(series) != 0 {
				t.Errorf("a copy that reads no list shows %v", series)
			}
		}
	})
	t.Run("an-address-that-can-lead-elsewhere-is-refused", func(t *testing.T) {
		t.Parallel()
		env := slices.DeleteFunc(slices.Clone(s.env), func(line string) bool { return strings.HasPrefix(line, "BROKER_TEST_GIVE_UP=") })
		exit, out := startRefusedBroker(t, buildBroker(t), append(env, strings.Replace(settings[0], "127.0.0.1", "localhost", 1), settings[1], settings[2]))
		refusals := recordsWith(out, "broker: fatal", nil)
		if exit == 0 || len(refusals) != 1 || !strings.Contains(fmt.Sprint(refusals[0]["error"]), "http to a literal loopback address") {
			t.Errorf("the start exited %d with %v, want a refusal that names the address the client takes", exit, refusals)
		}
	})
}

// TestASessionEndsTenMinutesAfterTheLastConfirmation dates the last confirmation back, so a session that gets in has some
// twenty seconds left. The hub ends its connection then, whatever the list says meanwhile and also across a restart of
// each auth process.
func TestASessionEndsTenMinutesAfterTheLastConfirmation(t *testing.T) {
	t.Parallel()
	const (
		notCurrent = "signin_list_not_current"
		margin     = 2 * time.Second
	)
	for name, contradicts := range map[string]bool{"while-the-list-contradicts-itself": true, "while-the-service-is-silent": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, settings := startSignInService(t)
			service.End("token", "of-nobody")
			s := newRightsStandWith(t, deployedTimesBuild(), func(s *rightsStand) { s.env = append(s.env, settings...) })
			for _, broker := range s.brokers {
				broker.AwaitRecord(t, signinlist.CountsMessage, nil)
			}
			holder, other, recordOf := s.listed(t, "token")
			first, second := holder.session("ses_first"), other.session("ses_second")
			firstToken, secondToken := holder.trades(t, s.brokers[0], first.name), other.trades(t, s.brokers[0], second.name)
			record := recordOf(firstToken)

			service.Fail(errors.New("the service is away"))
			for _, broker := range s.brokers {
				broker.AwaitRecord(t, signinlist.UnreadMessage, nil)
			}
			confirmed := valueOf[time.Time](t, s.cutStand, `update signin_list_positions set sent_at = clock_timestamp() - interval '9 minutes 35 seconds' returning sent_at`)
			deadline := confirmed.Add(signinlist.Contact)
			session := s.enter(t, first, firstToken)
			connection, err := session.conn.GetClientID()
			if err != nil {
				t.Fatal(err)
			}
			if contradicts {
				service.Rewind(0)
				service.End("token", "of-somebody-else")
				service.End("token", record)
				service.Fail(nil)
				testwait.WithinPolling(t, soon, 10*time.Millisecond, "the stop of the list to be stored", func() bool {
					return valueOf[bool](t, s.cutStand, `select stopped_at is not null from signin_list_positions`)
				})
			}
			stopped := s.brokers
			s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
			if contradicts {
				second.requireRefusedAs(t, secondToken, notCurrent, "while the list is in doubt")
			}
			if left := time.Until(deadline); left < margin {
				t.Fatalf("UNKNOWN: the restart was over %s before the deadline of %s, too late to say what ends its connection", left, first.name)
			}
			if session.conn.IsClosed() {
				t.Fatalf("the connection of %s ended before its deadline: %v", first.name, session.conn.LastError())
			}

			testwait.WithinPolling(t, time.Until(deadline.Add(margin)), 10*time.Millisecond, "the hub to end the connection of "+first.name+" at its deadline", session.conn.IsClosed)
			hub := s.hubs[slices.IndexFunc(s.hubs, func(hub *testnats.HubProcess) bool { return hub.Name() == session.server })]
			closed := hub.Closed(t, connection)
			t.Logf("the hub ended the connection of %s %s after the last confirmation, %s from its deadline: %s", first.name,
				closed.Stop.Sub(confirmed).Round(time.Millisecond), closed.Stop.Sub(deadline).Round(time.Millisecond), closed.Reason)
			if closed.Reason != "Authentication Expired" || closed.Stop.Before(deadline.Add(-margin)) || closed.Stop.After(deadline.Add(margin)) {
				t.Errorf("the connection of %s ended %s from its deadline for %q, want within %s and for the end of its login", first.name, closed.Stop.Sub(deadline), closed.Reason, margin)
			}
			testwait.Pause(time.Until(deadline))
			first.requireRefusedAs(t, firstToken, notCurrent, "after its deadline")

			const ofTheRecord = `select (select count(*) from signin_list_ends where record = $1) + (select count(*) from nats_cuts where record = $1)`
			if rows := valueOf[int](t, s.cutStand, ofTheRecord, record); rows != 0 {
				t.Errorf("%d rows hold the end of %s, want none of a list that contradicts itself", rows, first.name)
			}
			for process, broker := range slices.Concat(stopped, s.brokers) {
				if cuts := recordsWith(broker.Log(), natslogin.CutOfOne, map[string]any{"user": "session/" + first.name}); len(cuts) != 0 {
					t.Errorf("auth process %d asked for the end of %s: %v, want the hub alone to end its connection", process, first.name, cuts)
				}
			}
		})
	}
}

func loggedAt(t *testing.T, record map[string]any) time.Time {
	t.Helper()
	stamp, _ := record["time"].(string)
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// TestALossOfAllContactIsLoggedWithinAMinute has one auth process whose sign-in service takes each request and answers
// none, one whose login database is away, and one whose connections to it go silent.
func TestALossOfAllContactIsLoggedWithinAMinute(t *testing.T) {
	t.Parallel()
	service, settings := startSignInService(t)
	service.End("token", "of-nobody")
	silent, end := silentAddresses(t, 1)
	t.Cleanup(end)
	loginURL := storetest.DatabaseURL(t)
	through, awayURL, database := awayFrom(t, loginURL)
	through.route(database)
	connections := &databaseReads{}
	s := newStoppedCutStand(t, deployedTimesBuild())
	reads := func(database string, list ...string) []string {
		return append([]string{offersNative, config.NATSLoginDatabaseVariable + "=" + database}, list...)
	}
	s.startCutting(t,
		reads(loginURL, "BROKER_NATS_SIGNIN_LIST_URL="+strings.Replace(silent[0], "nats:", "http:", 1), settings[1], settings[2]),
		reads(awayURL, settings...), reads(connections.relay(t, loginURL, 0), settings...))
	for _, broker := range s.brokers[1:] {
		broker.AwaitRecord(t, signinlist.CountsMessage, nil)
	}
	began := loggedAt(t, s.brokers[0].AwaitRecord(t, "sign-in service's list of ends", map[string]any{"state": "on"}))
	lost := time.Now()
	through.takeAway(true)
	connections.silenceEachOpenConnection()
	for process, row := range []struct {
		loss  string
		since time.Time
	}{{"the-service-answers-nothing", began}, {"the-database-is-away", lost}, {"the-databases-connections-are-silent", lost}} {
		t.Run(row.loss, func(t *testing.T) {
			t.Parallel()
			var told []map[string]any
			testwait.WithinPolling(t, time.Until(row.since.Add(time.Minute)), 50*time.Millisecond, "the auth process to log that it cannot read the list", func() bool {
				told = recordsWith(s.brokers[process].Log(), signinlist.UnreadMessage, map[string]any{"severity": "ERROR"})
				return len(told) > 0
			})
			t.Logf("the first alert came %s after the loss: %v", loggedAt(t, told[0]).Sub(row.since).Round(time.Millisecond), told[0]["error"])
		})
	}
}
