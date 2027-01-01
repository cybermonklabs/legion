//go:build unix

package main

import (
	"crypto/ecdsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dpopproof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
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

const (
	pilotAccount = "actor-pilot@example-project.iam.gserviceaccount.com"
	pilotSubject = "123456"
	pilotUID     = "actor-uid"
)

func pilotSetting(registrar, owner, session string) string {
	return "BROKER_ACTOR_PILOT=" + strings.Join([]string{
		pilotAccount, pilotSubject, pilotUID, registrar, owner, project, person, session, machineAudience}, "=")
}

func (p pathSession) bindActor(t *testing.T, broker *brokerProcess, registrar string, number int) {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&p.proof.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if status, answer := newPlainBroker(broker.Addr).postJSON(t, "/v1/oauth/exchange/actor-bindings", map[string]any{
		"session": p.name, "actor_uid": pilotUID, "binding_generation": number, "thumbprint": thumbprint,
		"person": person, "project_scope": oauthwire.ProjectScopeNamed, "projects": []string{project},
	}, accountToken(t, p.cluster, p.key, registrar)); status != http.StatusOK {
		t.Fatalf("the actor's binding %d = %d %v, want 200", number, status, answer)
	}
}

func (p pathSession) actorToken(t *testing.T, broker *brokerProcess, google *oidctest.Issuer, googleKey *oidctest.Key) (token, path, problem string) {
	t.Helper()
	claims := google.Claims(pilotSubject, machineAudience)
	claims["email"], claims["email_verified"] = pilotAccount, true
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(30*time.Minute).Unix()
	return p.tokenFor(t, broker, with(exchangeForm(google.Mint(t, googleKey, claims), p.name), "subject_token_type", oauthwire.SubjectTokenTypeGoogle))
}

func TestTheListenerLearnsThatAnActorIsNotMovedYet(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	actor := pathSession{pathStand: s, name: "ses_actor", proof: proofKey(t)}
	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	s.env = append(s.env, "BROKER_GOOGLE_OIDC_ISSUER="+google.URL(), pilotSetting(registrarAccount, "example-owner", actor.name))
	s.start(t, []string{offersNative}, []string{offersNative})
	actor.bindActor(t, s.brokers[0], registrarAccount, 1)
	if status, answer := s.ask(t, actor.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK || answer["path"] != "legacy" {
		t.Fatalf("the operator's step = %d %v, want 200 with the path legacy", status, answer)
	}
	token, told, problem := actor.actorToken(t, s.brokers[0], google, googleKey)
	if told != "native" || problem != "not_moved" {
		t.Fatalf("the actor's token names the path %q and the problem %q, want native and not_moved", told, problem)
	}

	requireAnswered := func(when string, want storedPathAnswer) {
		t.Helper()
		for process, broker := range s.brokers {
			if got := s.storedPathOf(t, broker, token); got != want {
				t.Errorf("%s process %d answers the listener %+v, want %+v", when, process, got, want)
			}
		}
	}
	requireAnswered("before the actor's move", storedPathAnswer{path: "legacy", problem: "not_moved"})
	actor.refused(t, token, "before its move")
	s.move(t, actor.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	requireAnswered("after the actor's move", storedPathAnswer{path: "native"})
	actor.admitted(t, token, "native").Close()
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
