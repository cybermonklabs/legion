//go:build unix

package main

import (
	"crypto/ecdsa"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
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

func TestDispatchTakesTheTokenOfAProgramThatNamesNoPath(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative, startsOnNative})
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: "http://" + s.brokers[0].Addr, Account: staticAccount(accountToken(t, s.cluster, s.key, apiAccount)),
		Origins: []string{holdersOrigin}, Replay: &spentProofs{}, Address: func(*http.Request) string { return "127.0.0.1" },
		ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true, ServesDelegation: true, ServesDeploys: true,
	})
	if err != nil {
		t.Fatal(err)
	}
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

func TestTheListenerLearnsThatAnActorIsNotMovedYet(t *testing.T) {
	t.Parallel()
	const (
		account = "actor-pilot@example-project.iam.gserviceaccount.com"
		subject = "123456"
		uid     = "actor-uid"
	)
	s := newPathStand(t)
	actor := pathSession{pathStand: s, name: "ses_actor", proof: proofKey(t)}
	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	s.env = append(s.env, "BROKER_GOOGLE_OIDC_ISSUER="+google.URL(), "BROKER_ACTOR_PILOT="+strings.Join([]string{
		account, subject, uid, registrarAccount, "example-owner", project, person, actor.name, machineAudience}, "="))
	s.start(t, []string{offersNative}, []string{offersNative})

	thumbprint, err := proof.Thumbprint(&actor.proof.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if status, answer := newPlainBroker(s.brokers[0].Addr).postJSON(t, "/v1/oauth/exchange/actor-bindings", map[string]any{
		"session": actor.name, "actor_uid": uid, "binding_generation": 1, "thumbprint": thumbprint,
		"person": person, "project_scope": oauthwire.ProjectScopeNamed, "projects": []string{project},
	}, accountToken(t, s.cluster, s.key, registrarAccount)); status != http.StatusOK {
		t.Fatalf("the actor's binding = %d %v, want 200", status, answer)
	}
	if status, answer := s.ask(t, actor.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK || answer["path"] != "legacy" {
		t.Fatalf("the operator's step = %d %v, want 200 with the path legacy", status, answer)
	}
	claims := google.Claims(subject, machineAudience)
	claims["email"], claims["email_verified"] = account, true
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(30*time.Minute).Unix()
	form := with(exchangeForm(google.Mint(t, googleKey, claims), actor.name), "subject_token_type", oauthwire.SubjectTokenTypeGoogle)
	token, told, problem := actor.tokenFor(t, s.brokers[0], form)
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

func TestADaemonThatIsHeldToItsProjectsIsAdmitted(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, "BROKER_NATS_SERVICES=daemon/-/-=" + podAccount + " operator/-/*=" + pathOperator + " session-move/-/*=" + pathMover})
	if err := s.connectAccount(t, podAccount); err != nil {
		t.Errorf("the hub refused a daemon whose account the exchange gives a project: %v", err)
	}
}
