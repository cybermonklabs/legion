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

func TestTheMoveToolMovesASessionThereAndBackWithItsOwnToken(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	p := s.session(t, "ses_moved")
	p.requireAdmittedOn(t, "legacy")

	there := pathAsked{Transfer: moveID(1), From: "legacy", To: "native"}
	if status, answer := s.askAs(t, s.brokers[0], s.platformToken(t, listenerAccount), p.name, there); status != http.StatusForbidden || answer["error"] != "not_operator" {
		t.Errorf("a move by an account that no entry names = %d %v, want 403 not_operator", status, answer)
	}
	for _, asked := range []pathAsked{there, {Transfer: moveID(2), From: "native", To: "legacy"}} {
		s.moveAs(t, s.platformToken(t, pathMover), p.name, asked)
		p.requireAdmittedOn(t, asked.To)
	}
}

func TestTheMoveToolGivesAPathANewLinkWithItsOwnToken(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	p := s.session(t, "ses_linked")
	p.requireAdmittedOn(t, "legacy")
	before := s.readPath(t, s.brokers[0], p.name)
	link, _ := before["link"].(string)

	for _, refused := range []struct {
		asked  pathAsked
		status int
		code   string
	}{
		{pathAsked{From: "any", To: "native"}, http.StatusForbidden, "not_operator"},
		{pathAsked{From: "any", To: "native", After: link}, http.StatusConflict, "other_path"},
	} {
		if status, answer := s.askAs(t, s.brokers[0], s.platformToken(t, pathMover), p.name, refused.asked); status != refused.status || answer["error"] != refused.code {
			t.Errorf("the move tool's %+v = %d %v, want %d %s", refused.asked, status, answer, refused.status, refused.code)
		}
	}
	if now := s.readPath(t, s.brokers[1], p.name); !reflect.DeepEqual(now, before) {
		t.Errorf("after the refusals the path is %v, want %v", now, before)
	}

	present := pathAsked{From: "any", To: "legacy", After: link}
	status, answer := s.askAs(t, s.brokers[0], s.platformToken(t, pathMover), p.name, present)
	before["link"] = answer["link"]
	if now := s.readPath(t, s.brokers[1], p.name); status != http.StatusOK || answer["link"] == link || !reflect.DeepEqual(now, before) {
		t.Fatalf("the move tool's request for a new link = %d %v, and then the path is %v, want %v", status, answer, now, before)
	}
	if status, answer := s.askAs(t, s.brokers[0], s.platformToken(t, pathMover), p.name, present); status != http.StatusConflict || answer["error"] != "other_path" {
		t.Errorf("the same request again = %d %v, want 409 other_path", status, answer)
	}
	p.requireAdmittedOn(t, "legacy")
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
	s.start(t, []string{offersNative, "BROKER_NATS_SERVICES=daemon/-/-=" + podAccount + " operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover})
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
