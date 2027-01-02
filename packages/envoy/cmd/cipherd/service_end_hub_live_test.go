//go:build unix

package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *pathStand) sessionOfPod(t *testing.T, name, pod string) (pathSession, string) {
	t.Helper()
	newPlainBroker(s.brokers[0].Addr).registered(t, mintPodToken(t, s.cluster, s.key, podAccount, enrolmentAudience, pod), name,
		accountToken(t, s.cluster, s.key, registrarAccount))
	return s.sessionBy(t, name, exchangeForm(mintPodToken(t, s.cluster, s.key, podAccount, exchangeAudience, pod), name))
}

func (s *cutStand) sessionOfFleet(t *testing.T, name string, issued time.Time) (pathSession, string) {
	t.Helper()
	return s.sessionBy(t, name, s.fleetForm(t, name, issued))
}

func (s *cutStand) fleetForm(t *testing.T, name string, issued time.Time) url.Values {
	t.Helper()
	claims := s.google.Claims(poolFleetUniqueID, machineAudience)
	claims["email"], claims["email_verified"] = poolFleetAccount, true
	claims["iat"], claims["exp"] = issued.Unix(), issued.Add(time.Hour).Unix()
	return machineForm(s.google.Mint(t, s.googleKey, claims), name)
}

func (s *pathStand) sessionBy(t *testing.T, name string, form url.Values) (pathSession, string) {
	t.Helper()
	p := pathSession{pathStand: s, name: name, proof: proofKey(t)}
	token, _, problem := p.tokenFor(t, s.brokers[0], with(form, oauthwire.FormPaths, "legacy native"))
	if problem != "" {
		t.Fatalf("the token of %s names the problem %q, want none", name, problem)
	}
	return p, token
}

func (s *cutStand) requireSessionOut(t *testing.T, p pathSession, token, when string) {
	t.Helper()
	for _, hub := range s.hubs {
		for _, url := range []string{hub.URL(), hub.WebSocketURL()} {
			if conn, err := p.signInAt(url, token); err == nil {
				conn.Close()
				t.Errorf("the hub's server %s let %s in %s", hub.Name(), p.name, when)
			} else if !s.wasRefused(err) {
				t.Errorf("the sign-in of %s at %s %s ended with %v, want the hub's refusal", p.name, hub.Name(), when, err)
			}
		}
	}
}

func TestTheHubRefusesAnEndedOrigin(t *testing.T) {
	t.Parallel()
	s := newCutStand(t)
	first, second := s.hubs[0].URL(), s.hubs[1].WebSocketURL()

	t.Run("the-session-of-an-ended-pod", func(t *testing.T) {
		pod := uuid.NewString()
		bad, token := s.sessionOfPod(t, "ses_ended_pod", pod)
		good, goodToken := s.sessionOfPod(t, "ses_other_pod", uuid.NewString())
		badConn := s.in(t, bad, first, token)
		signedIn := time.Now()
		goodConn := s.in(t, good, second, goodToken)
		ended := time.Now()
		_, number := s.end(t, map[string]any{"pod_uid": pod})
		requireCutInTime(t, badConn, ended, bad.name)
		s.requireSessionOut(t, bad, token, "after the end of its pod")
		s.awaitCutOf(t, number)
		s.requireLogged(t, "session/"+bad.name, "pod_ended", "n1", number)
		s.requireStays(t, goodConn, signedIn, good.name)
		s.in(t, good, second, goodToken)
	})

	t.Run("the-session-of-an-ended-account", func(t *testing.T) {
		old, token := s.sessionOfFleet(t, "ses_ended_account", time.Now().Add(-time.Minute))
		conn := s.in(t, old, second, token)
		ended := time.Now()
		at, number := s.end(t, map[string]any{"account": "google:" + poolFleetAccount})
		requireCutInTime(t, conn, ended, old.name)
		s.requireSessionOut(t, old, token, "after the end of its account")
		s.awaitCutOf(t, number)
		s.requireLogged(t, "session/"+old.name, "credential_retired,account_ended", "n2", number)
		issued := at.Truncate(time.Second).Add(time.Second)
		awaitTime(t, issued)
		status, answer := newLiveBroker(s.brokers[0].Addr, proofKey(t)).exchange(t, s.fleetForm(t, "ses_newer_token", issued))
		if description, _ := answer["error_description"].(string); status != http.StatusBadRequest || answer["error"] != "invalid_grant" || !strings.Contains(description, "The operator has ended") {
			t.Errorf("the trade of a token from within the clocks' tolerance after the end = %d %v, want 400 invalid_grant that names the end", status, answer)
		}
		moved, err := connectTo(t, s.databaseURL).Exec(t.Context(), `update service_ends set ended_at = ended_at - interval '1 minute' where record = $1`, poolFleetAccount)
		if err != nil || moved.RowsAffected() != 1 {
			t.Fatalf("moving the stored end back by the clocks' tolerance = %d rows, %v, want one", moved.RowsAffected(), err)
		}
		newer, newerToken := s.sessionOfFleet(t, "ses_newer_token", issued)
		s.in(t, newer, first, newerToken)
	})

	t.Run("an-end-that-only-the-hub-has", func(t *testing.T) {
		pod := uuid.NewString()
		p, token := s.sessionOfPod(t, "ses_ended_at_the_hub", pod)
		s.in(t, p, first, token)
		if _, err := s.db.Exec(t.Context(), `insert into nats_ended (kind, record, ended_at, reason, ended_by) values ('pod', $1, now(), 'example', 'example')`, pod); err != nil {
			t.Fatal(err)
		}
		if answer := newPlainBroker(s.brokers[0].Addr).introspected(t, token, accountToken(t, s.cluster, s.key, apiAccount)); !answer.Active {
			t.Fatal("UNKNOWN: the broker calls the token ended, so its refusal says nothing of the end that the hub's sign-in reads")
		}
		s.requireSessionOut(t, p, token, "after an end that the broker's routes do not have")
	})

	t.Run("a-sign-in-that-is-pending-when-its-pod-ends", func(t *testing.T) {
		const hubWaits, looked, beforeTheLook = 1700 * time.Millisecond, 1200 * time.Millisecond, 300 * time.Millisecond
		tries := 0
		testwait.UntilPolling(t, pathAskEvery, "a sign-in that is held across the first look and is admitted", func() (string, bool) {
			tries++
			pod := uuid.NewString()
			p, token := s.sessionOfPod(t, fmt.Sprintf("ses_pending_%d", tries), pod)
			s.in(t, p, first, token).Close()
			_, earlier := s.end(t, map[string]any{"pod_uid": uuid.NewString()})
			s.awaitRow(t, earlier, "to be found", `found_at is not null`)
			lastLook := valueOf[time.Time](t, s, `select found_at from nats_cuts where number = $1`, earlier)
			held := s.door.holdNextAnswer()
			awaitTime(t, lastLook.Add(natslogin.LookEvery-beforeTheLook))
			signing := p.signInMeanwhileAt(first, token)
			testwait.Receive(t, "the sign-in to be judged", held.judged)
			judged := time.Now()
			_, number := s.end(t, map[string]any{"pod_uid": pod})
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
			s.requireSessionOut(t, p, token, "after the end of its pod")
			return "no look was over while the answer was held", found
		})
	})

	t.Run("while-the-ends-cannot-be-read", func(t *testing.T) {
		p, token := s.sessionOfPod(t, "ses_unread_end", uuid.NewString())
		s.in(t, p, first, token)
		if _, err := s.db.Exec(t.Context(), `alter table nats_ended rename to away_nats_ended`); err != nil {
			t.Fatal(err)
		}
		s.requireSessionOut(t, p, token, "while nothing says whether its pod has ended")
		if _, err := s.db.Exec(t.Context(), `alter table away_nats_ended rename to nats_ended`); err != nil {
			t.Fatal(err)
		}
		s.in(t, p, first, token)
	})
}

func TestASessionOfAnEndedPodStaysOutWhereNothingIsCut(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative})
	pod := uuid.NewString()
	bad, token := s.sessionOfPod(t, "ses_ended_pod", pod)
	good, goodToken := s.sessionOfPod(t, "ses_other_pod", uuid.NewString())
	bad.letIn(t, func() (*nats.Conn, error) { return bad.signIn(token) })
	if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), `insert into service_ends (kind, record, ended_at, reason, ended_by) values ('pod', $1, now(), 'example', 'example')`, pod); err != nil {
		t.Fatal(err)
	}
	bad.refused(t, token, "after the end of its pod")
	good.letIn(t, func() (*nats.Conn, error) { return good.signIn(goodToken) })
}
