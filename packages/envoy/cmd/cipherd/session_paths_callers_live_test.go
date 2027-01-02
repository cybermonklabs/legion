//go:build unix

package main

import (
	"crypto/ecdsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestNoCallerMovesASession(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	there, back := pathAsked{Transfer: moveID(1), From: "legacy", To: "native"}, pathAsked{Transfer: moveID(2), From: "native", To: "legacy"}
	stays, moved := s.session(t, "ses_on_legacy"), s.session(t, "ses_moved")
	stays.requireAdmittedOn(t, "legacy")
	moved.requireAdmittedOn(t, "legacy")
	s.moved(t, moved.name, there)

	for _, row := range []struct {
		session pathSession
		asked   pathAsked
	}{{stays, there}, {moved, back}} {
		before := s.readPath(t, s.brokers[0], row.session.name)
		row.asked.After, _ = before["link"].(string)
		for _, caller := range []struct {
			account string
			status  int
			refusal string
		}{{listenerAccount, http.StatusForbidden, "not_operator"}, {pathOperator, http.StatusConflict, "old_path_ended"}} {
			if status, answer := s.askAs(t, s.brokers[0], s.platformToken(t, caller.account), row.session.name, row.asked); status != caller.status || answer["error"] != caller.refusal {
				t.Errorf("the change of %s to %s by %s = %d %v, want %d %s", row.session.name, row.asked.To, caller.account, status, answer, caller.status, caller.refusal)
			}
		}
		if after := s.readPath(t, s.brokers[1], row.session.name); !reflect.DeepEqual(after, before) {
			t.Errorf("after the refused changes the path of %s reads %v, want %v", row.session.name, after, before)
		}
		row.session.requireAdmittedOn(t, row.asked.From)
	}
}

func presented(t *testing.T, token string, key *ecdsa.PrivateKey) *http.Request {
	t.Helper()
	signed, err := dpopproof.Sign(key, http.MethodGet, holdersOrigin+holdersResource, "", dpopproof.TokenHash(token))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, holdersOrigin+holdersResource, nil)
	request.Header.Set("Authorization", "DPoP "+token)
	request.Header.Set("DPoP", signed)
	return request
}

func (s *pathStand) dispatchCheck(t *testing.T) *ciphertoken.Verifier {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: "http://" + s.brokers[0].Addr, Account: staticAccount(accountToken(t, s.cluster, s.key, apiAccount)),
		Origins: []string{holdersOrigin}, Replay: &spentProofs{}, Address: func(*http.Request) string { return "127.0.0.1" },
		ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true, ServesDelegation: true, ServesDeploys: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

func TestDispatchTakesTheTokenOfAProgramThatNamesNoPath(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative, startsOnNative})
	verifier := s.dispatchCheck(t)
	for process, path := range []string{"legacy", "native"} {
		t.Run("on "+path, func(t *testing.T) {
			p := s.session(t, "ses_on_"+path)
			p.admittedOn(t, s.brokers[process], path).Close()
			token := p.releasedToken(t, s.brokers[process])
			if caller, err := verifier.Verify(t.Context(), presented(t, token, p.proof)); err != nil || caller.Session != p.name || caller.Person != person {
				t.Errorf("Dispatch's check of the token answers the session %q of %q (%v), want %q of %q", caller.Session, caller.Person, err, p.name, person)
			}
			if _, err := verifier.Verify(t.Context(), presented(t, token, proofKey(t))); err == nil {
				t.Error("Dispatch's check took the token with a proof of another key")
			}
		})
	}
}

func TestADaemonIsHeldToItsProjectsAtTheHub(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, "BROKER_NATS_SERVICES=daemon/-/-=" + podAccount + " operator/-/*=" + pathOperator})
	conn, err := nats.Connect(s.hub, nats.UserInfo(natscred.ServiceUser, s.platformToken(t, podAccount)), nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("the hub refused a daemon whose account the exchange gives a project: %v", err)
	}
	t.Cleanup(conn.Close)
	if service := s.labels(t, conn)["envoy-service"]; service == "" {
		t.Error("the hub lists the daemon's connection without a label of its account")
	}
	rights := func(project string) []string {
		grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{project}, podAccount)
		if err != nil {
			t.Fatal(err)
		}
		return grant.Publish
	}
	readsAConsumerOf := func(theirs, others []string) string {
		at := slices.IndexFunc(theirs, func(subject string) bool {
			return strings.Contains(subject, ".CONSUMER.INFO.") && !slices.Contains(others, subject)
		})
		if at < 0 {
			t.Fatalf("no consumer that one project alone may read is in %q", theirs)
		}
		return theirs[at]
	}
	own, others := rights(project), rights("EXAMPLE")
	for _, row := range []struct {
		subject string
		refused bool
	}{{readsAConsumerOf(own, others), false}, {readsAConsumerOf(others, own), true}} {
		if err := errors.Join(conn.Publish(row.subject, nil), conn.FlushTimeout(5*time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := conn.LastError(); errors.Is(err, nats.ErrPermissionViolation) != row.refused || !row.refused && err != nil {
			t.Errorf("a daemon of the project %s that asks %s is told %v, want a refusal: %t", project, row.subject, err, row.refused)
		}
	}
}
