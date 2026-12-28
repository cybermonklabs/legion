package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func issuedListenerDelegation(t *testing.T) *ciphertest.DelegationRig {
	t.Helper()
	fixture := ciphertest.NewDelegationRig(t)
	issued := fixture.Response
	if issued.Status != http.StatusOK || issued.AccessToken == "" {
		t.Fatalf("registered-session delegation issuance: %d %s, want 200 and an access token before testing listener policy", issued.Status, issued.Body)
	}
	if !strings.EqualFold(issued.TokenType, "DPoP") || issued.RefreshToken != "" {
		t.Fatalf("delegation token type %q, refresh token present %t; want DPoP without refresh", issued.TokenType, issued.RefreshToken != "")
	}
	var read struct {
		Active       bool     `json:"active"`
		Subject      string   `json:"sub"`
		Session      string   `json:"session"`
		ProjectScope string   `json:"project_scope"`
		Projects     []string `json:"projects"`
		Act          struct {
			Subject string `json:"sub"`
		} `json:"act"`
	}
	raw := fixture.Broker.RawIntrospect(t, issued.AccessToken)
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("decode the broker's authenticated introspection: %v", err)
	}
	if !read.Active || read.Subject != fixture.Subject.Session || read.Session != fixture.Subject.Session || read.ProjectScope != "delegated" || !reflect.DeepEqual(read.Projects, []string{"ACME"}) || read.Act.Subject != "legion-daemon:ACME" {
		t.Fatalf("the issued token is not the registered session's delegation: %s", raw)
	}
	return fixture
}

func TestDelegationServesOnlyItsDirectSend(t *testing.T) {
	t.Parallel()
	fixture := issuedListenerDelegation(t)
	rig, _ := delegationListener(t, fixture.Broker, fixture.Daemon.Key)
	const target = "ses_delegation_recipient"
	receiver := delegationListenerReceiver(t, rig, target)
	subject, token := fixture.Subject.Session, fixture.Response.AccessToken
	t.Run("direct send", func(t *testing.T) {
		delegationListenerSentOnce(t, rig, receiver, token, target, subject, marshalled(t, map[string]any{
			"source_session": subject, "target_session": target, "message": "the subject's direct reply",
		}))
	})
	t.Run("source mismatch", func(t *testing.T) {
		delegationListenerRefused(t, rig, token, http.MethodPost, "/v1/messages/send", marshalled(t, map[string]any{
			"source_session": "ses_not_the_subject", "target_session": target, "message": "not the subject's reply",
		}), false)
	})

	t.Run("every mounted route", func(t *testing.T) {
		delegationListenerWalk(t, rig, receiver, token, subject, target, false)
	})
	t.Run("interest list", func(t *testing.T) {
		delegationListenerRefused(t, rig, token, http.MethodGet, "/v1/interests/", "", false)
	})

	for _, row := range []struct {
		name, path string
		body       map[string]any
	}{
		{"omitted source", "/v1/messages/send", map[string]any{"target_session": target, "message": "not an attributed reply"}},
		{"empty source", "/v1/messages/send", map[string]any{"source_session": "", "target_session": target, "message": "not an attributed reply"}},
		{"blank source", "/v1/messages/send", map[string]any{"source_session": "  ", "target_session": target, "message": "not an attributed reply"}},
		{"another source", "/v1/messages/send", map[string]any{"source_session": "ses_not_the_subject", "target_session": target, "message": "not the subject's reply"}},
		{"omitted session target", "/v1/messages/send", map[string]any{"source_session": subject, "message": "no direct recipient"}},
		{"empty session target", "/v1/messages/send", map[string]any{"source_session": subject, "target_session": "", "message": "no direct recipient"}},
		{"blank session target", "/v1/messages/send", map[string]any{"source_session": subject, "target_session": "  ", "message": "no direct recipient"}},
		{"role-marked session send", "/v1/messages/send", map[string]any{"source_session": subject, "target_session": target, "role": "delegation-recipient", "message": "not a plain direct reply"}},
		{"role target without session", "/v1/messages/send", map[string]any{"source_session": subject, "role": "delegation-recipient", "message": "not a direct reply"}},
		{"team publish", "/v1/messages/publish", map[string]any{"source_session": subject, "topic": "notifications.team.delegation", "message": "not a direct reply"}},
		{"role publish", "/v1/messages/publish", map[string]any{"source_session": subject, "topic": "notifications.role.delegation-recipient", "message": "not a direct reply"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			delegationListenerRefused(t, rig, token, http.MethodPost, row.path, marshalled(t, row.body), false)
		})
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		t.Run("send refuses "+method, func(t *testing.T) {
			delegationListenerRefused(t, rig, token, method, "/v1/messages/send", "", false)
		})
	}
	for _, path := range []string{"/v1/roles/delegation-recipient", "/v1/sessions/" + subject + "/relay"} {
		t.Run("websocket "+path, func(t *testing.T) {
			delegationListenerRefused(t, rig, token, http.MethodGet, path, "", true)
		})
	}
	receiver.noneThroughPublishedMarker(t, rig.deps.client, contracts.LegacyAgentSubject(target), "after every delegation refusal")
}

func TestDelegationDefaultVerifierRefusesIssuedToken(t *testing.T) {
	t.Parallel()
	fixture := issuedListenerDelegation(t)
	rig, opened := delegationListener(t, fixture.Broker, fixture.Daemon.Key)
	kv, err := ensureSpentProofBucket(testwait.Context(t), rig.deps.client.Conn, rig.deps.client.JS(), 1)
	if err != nil {
		t.Fatalf("open the default verifier's spent-proof store: %v", err)
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: fixture.Broker.URL,
		Account:   opened.config.account(),
		Origins:   []string{listenerBrokerOrigin},
		Replay:    spentProofs{kv: kv},
		Address:   listenerSourceAddress,
	})
	if err != nil {
		t.Fatalf("build a verifier with no limited-token opt-in: %v", err)
	}
	tokens := newBrokerTokens(opened.config)
	tokens.verifier.Store(verifier)
	rig.handler = apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", rig.logs)}, rig.routes)

	t.Run("no opt-in reaches any mounted handler", func(t *testing.T) {
		delegationListenerWalk(t, rig, nil, fixture.Response.AccessToken, fixture.Subject.Session, "", true)
	})
	t.Run("SessionCaller stays opted out", func(t *testing.T) {
		var answer ciphertoken.Introspection
		if err := json.Unmarshal(fixture.Broker.RawIntrospect(t, fixture.Response.AccessToken), &answer); err != nil {
			t.Fatalf("decode the issued token's real introspection: %v", err)
		}
		caller, err := ciphertoken.SessionCaller(answer)
		if !errors.Is(err, ciphertoken.ErrNotASession) || !reflect.DeepEqual(caller, ciphertoken.Caller{}) {
			t.Fatalf("SessionCaller of the real delegation = %+v, %v; want no caller and ErrNotASession", caller, err)
		}
	})
	t.Run("the daemon's ordinary token is still served", func(t *testing.T) {
		rig.register(t, "ses_default_verifier_recipient")
		answer := rig.send(t, fixture.Daemon.AccessToken, "/v1/messages/send", `{"target_session":"ses_default_verifier_recipient","message":"ordinary source-empty send"}`)
		if answer.Code != http.StatusOK {
			t.Fatalf("default verifier's ordinary-token control: %d %s, want 200", answer.Code, answer.Body.String())
		}
	})
}

func TestDelegationPreservesOrdinaryListenerBehavior(t *testing.T) {
	t.Parallel()
	broker := ciphertest.NewRig(t)
	key := ciphertest.NewSigningKey(t)
	form := ciphertest.PodExchangeForm(broker.MintSubjectToken(t, ciphertest.ExchangeAccount, "ordinary-listener-pod"), "")
	ordinary := ciphertest.TokenForm(t, broker.URL, key, form)
	if ordinary.Status != http.StatusOK || ordinary.AccessToken == "" {
		t.Fatalf("ordinary token issuance: %d %s, want 200 and an access token", ordinary.Status, ordinary.Body)
	}
	rig, _ := delegationListener(t, broker, key)
	const target = "ses_ordinary_listener_recipient"
	receiver := delegationListenerReceiver(t, rig, target)

	t.Run("an ordinary token may omit its source session", func(t *testing.T) {
		delegationListenerSentOnce(t, rig, receiver, ordinary.AccessToken, target, "", marshalled(t, map[string]any{
			"target_session": target, "message": "ordinary send with no source session",
		}))
	})
	t.Run("an ordinary token may send to a role", func(t *testing.T) {
		claimRoles(t, rig.deps.registry, target, "ordinary-recipient")
		answer := rig.send(t, ordinary.AccessToken, "/v1/messages/publish", marshalled(t, map[string]any{
			"source_session": ciphertest.ExchangeSession, "topic": "notifications.role.ordinary-recipient", "message": "ordinary role message",
		}))
		if answer.Code != http.StatusOK {
			t.Fatalf("ordinary role publish: %d %s, want 200", answer.Code, answer.Body.String())
		}
		var sent contracts.Envelope
		if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil {
			t.Fatalf("decode the ordinary role send: %v", err)
		}
		frame := receiver.receive(t, 1)[0]
		if sent.EventID == "" || frame.item.EventID != sent.EventID || frame.item.SourceSession != ciphertest.ExchangeSession {
			t.Fatalf("ordinary role delivery = %+v, want event %q from %s", frame.item, sent.EventID, ciphertest.ExchangeSession)
		}
		awaitAcked(t, rig.deps.consumers.consumers, target, frame.seq)
		receiver.noneThroughPublishedMarker(t, rig.deps.client, contracts.LegacyAgentSubject(target), "after the ordinary role send")
	})
	t.Run("the default listener still refuses a real read-only token", func(t *testing.T) {
		form.Set("scope", "read")
		limited := ciphertest.TokenForm(t, broker.URL, key, form)
		if limited.Status != http.StatusOK || limited.AccessToken == "" {
			t.Fatalf("read-only token issuance: %d %s, want 200 and an access token", limited.Status, limited.Body)
		}
		delegationListenerWalk(t, rig, nil, limited.AccessToken, ciphertest.ExchangeSession, "", true)
	})
}

func TestDelegationRefusesOlderIntrospectionShape(t *testing.T) {
	t.Parallel()
	fixture := issuedListenerDelegation(t)
	upstream, err := url.Parse(fixture.Broker.URL)
	if err != nil {
		t.Fatalf("parse the real broker's URL: %v", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.Transport = transport
	var projected atomic.Int32
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.StatusCode != http.StatusOK || response.Request.URL.Path != "/v1/oauth/introspect" {
			return nil
		}
		defer response.Body.Close()
		var fields map[string]json.RawMessage
		if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
			return err
		}
		delete(fields, "sub")
		delete(fields, "act")
		body, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		response.ContentLength = int64(len(body))
		response.Header.Del("Content-Length")
		projected.Add(1)
		return nil
	}
	older := httptest.NewServer(proxy)
	t.Cleanup(older.Close)
	rig, tokens := delegationListener(t, fixture.Broker, fixture.Daemon.Key)
	tokens.config.BrokerURL = older.URL
	if err := tokens.open(testwait.Context(t), rig.deps.client.Conn, 1, withSpentProofRequestWait(untilGiveUp(t))); err != nil {
		t.Fatalf("open the listener against the older broker's field projection: %v", err)
	}
	const target = "ses_older_introspection_recipient"
	rig.register(t, target)
	control := rig.send(t, fixture.Daemon.AccessToken, "/v1/messages/send", `{"target_session":"ses_older_introspection_recipient","message":"ordinary token through the old-shape broker"}`)
	if control.Code != http.StatusOK {
		t.Fatalf("ordinary token through the broker projection: %d %s, want 200", control.Code, control.Body.String())
	}
	before := projected.Load()
	delegationListenerWalk(t, rig, nil, fixture.Response.AccessToken, fixture.Subject.Session, target, true)
	if projected.Load() <= before {
		t.Fatal("the listener never read a real broker answer through the older field projection")
	}
}
