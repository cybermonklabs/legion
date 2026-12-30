//go:build unix

package natscallout

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

func encodeAnswer(issuer nkeys.KeyPair, req Request, now time.Time, decision Decision, refusal error) (string, error) {
	inventory, err := natsgrant.NewProtectedConsumers([]string{"INFRA", "EXAMPLE", "PRIV"}, []string{"example-hub", "example-webhook", "example-dispatch", "edge-a"})
	if err != nil {
		return "", err
	}
	req.Received = now
	user, refused := admit(config.GlobalNATSAccount, inventory, natslevel.Newest(), req, decision, asRefusal(refusal), now, nil)
	return sign(issuer, req, user, refused)
}

type session struct {
	id     string
	key    *ecdsa.PrivateKey
	token  string
	answer oauthwire.Introspection
}

func newSession(t testing.TB, id string, life time.Duration) *session {
	t.Helper()
	key, err := proof.NewKey()
	require.NoError(t, err)
	sum, err := (&jose.JSONWebKey{Key: key.Public()}).Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	s := &session{
		id: id, key: key, token: "access-token-of-" + id,
		answer: oauthwire.Introspection{
			Active: true, Session: id, Person: "person@example.com",
			ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson,
			Thumbprint: base64.RawURLEncoding.EncodeToString(sum),
			ExpiresAt:  time.Now().Add(life).Unix(),
			ValidFor:   new(int64(8)),
		},
	}
	s.authorize(t, native.TokenAnswer{Scope: ciphertoken.ProjectScopePerson, OnBehalfOf: "person:person@example.com"})
	return s
}

func (s *session) authorize(t testing.TB, authority native.TokenAnswer) {
	t.Helper()
	var err error
	s.answer.Authority, err = native.EncodeTokenAnswer(authority)
	require.NoError(t, err)
}

const jobService = "system:serviceaccount:example-ns:example-job"

func newJobSession(t testing.TB, id string, life time.Duration, scope string, projects ...string) *session {
	t.Helper()
	s := newSession(t, id, life)
	s.answer.Person, s.answer.Service = "", jobService
	s.answer.ProjectScope, s.answer.Projects = scope, projects
	s.authorize(t, native.TokenAnswer{Scope: scope, Projects: projects, OnBehalfOf: "service:" + jobService})
	return s
}

func (s *session) request(t testing.TB, nonce string) Request {
	t.Helper()
	return s.requestAt(t, nonce, time.Now())
}

func (s *session) requestAt(t testing.TB, nonce string, at time.Time) Request {
	t.Helper()
	signed, err := cipherclient.ConnectionProofAt(s.key, s.token, nonce, at)
	require.NoError(t, err)
	return Request{
		UserNkey: "UUSER", ServerID: "NSERVER", Nonce: nonce, Token: s.token,
		Received: time.Now(),
		Sig:      base64.RawURLEncoding.EncodeToString([]byte(signed)), Host: "127.0.0.1",
	}
}

func introspector(sessions ...*session) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(_ context.Context, token string) (oauthwire.Introspection, error) {
		for _, s := range sessions {
			if s.token == token {
				return s.answer, nil
			}
		}
		return oauthwire.Introspection{}, nil
	}
}

type platformToken struct {
	account        string
	google         bool
	issuer         string
	issued, expiry time.Time
}

func serviceTokens(tokens map[string]platformToken) func(context.Context, string) (identity.Caller, error) {
	return func(_ context.Context, raw string) (identity.Caller, error) {
		token, ok := tokens[raw]
		if !ok {
			return identity.Caller{}, errors.New("the token did not verify")
		}
		account := inCluster(token.account)
		if token.google {
			account = identity.Account{Kind: google.Kind, Address: token.account}
		}
		return identity.Caller{Account: account, Issuer: token.issuer, IssuedAt: token.issued, Expiry: token.expiry}, nil
	}
}

func serviceRequest(raw string) Request {
	return Request{UserNkey: "UUSER", ServerID: "NSERVER", Received: time.Now(), Nonce: "nonce", User: natscred.ServiceUser, Password: raw, Host: "10.0.0.7"}
}

func stepDownRequest(raw string) Request {
	req := serviceRequest(raw)
	req.User = natscred.StepDownUser
	return req
}

const (
	listenerAccount          = "system:serviceaccount:example-ns:example-listener"
	webhookListenerAccount   = "system:serviceaccount:example-ns:example-webhook-listener"
	daemonAccount            = "system:serviceaccount:example-ns:example-daemon"
	measureAccount           = "envoy-measure@example-project.iam.gserviceaccount.com"
	edgeAccount              = "system:serviceaccount:example-ns:example-edge-listener"
	jsreadAccount            = "system:serviceaccount:example-ns:example-jsread"
	proofFrontierAccount     = "system:serviceaccount:example-ns:example-proof-frontier"
	stepdownAccount          = "system:serviceaccount:example-ns:example-stepdown"
	ossvFindAccount          = "system:serviceaccount:ossv-find:ossv-find-builder"
	ossvFindConsumersAccount = "system:serviceaccount:ossv-find:ossv-find-consumers"
)

var exampleServices = []config.NATSService{
	{Kind: config.NATSDispatch, MachineID: "example-dispatch", Account: inCluster("system:serviceaccount:dispatch:dispatch"), AllProjects: true},
	{Kind: config.NATSListener, MachineID: "example-hub", Account: inCluster(listenerAccount), AllProjects: true},
	{Kind: config.NATSWebhookListener, MachineID: "example-webhook", Account: inCluster(webhookListenerAccount), AllProjects: true},
	{Kind: config.NATSDaemon, Account: inCluster(daemonAccount), AllProjects: true},
	{Kind: config.NATSMeasure, Account: identity.Account{Kind: google.Kind, Address: measureAccount}, AllProjects: true},
	{Kind: config.NATSJSRead, Account: inCluster(jsreadAccount), AllProjects: true},
	{Kind: config.NATSStepDown, Account: inCluster(stepdownAccount), AllProjects: true},
	{Kind: config.NATSOSSVFind, Account: inCluster(ossvFindAccount), AllProjects: true},
	{Kind: config.NATSOSSVFindConsumers, Account: inCluster(ossvFindConsumersAccount), AllProjects: true},
	{Kind: config.NATSDaemon, Account: inCluster("system:serviceaccount:example-ns:held-daemon")},
}

func inCluster(address string) identity.Account {
	return identity.Account{Kind: kubernetes.Kind, Address: address}
}

var sessionTokenLives = []struct {
	name string
	life time.Duration
	want func(decided time.Time, s *session) time.Time
}{
	{"a token living 15 minutes", 15 * time.Minute, func(decided time.Time, _ *session) time.Time { return decided.Add(10 * time.Minute) }},
	{"a token living 5 minutes", 5 * time.Minute, func(_ time.Time, s *session) time.Time { return time.Unix(s.answer.ExpiresAt, 0) }},
}

func TestASessionTokenGetsItsOwnChannel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		scope string
	}{
		{name: "person without approve"},
		{name: "person approve", scope: "person approve"},
	} {
		for _, lived := range sessionTokenLives {
			t.Run(row.name+", "+lived.name, func(t *testing.T) {
				now := time.Now()
				a := newSession(t, "ses_a", lived.life)
				a.answer.Scope = row.scope
				deps := Deps{Introspect: introspector(a), Now: func() time.Time { return now }}
				req := a.request(t, "nonce-of-this-connection")
				req.Received = now
				decision, err := Decide(t.Context(), deps, nil, req)
				require.NoError(t, err)
				require.Equal(t, sessionAnswer(t, a), decision.Grant)
				require.Equal(t, "session/ses_a", decision.Name)
				require.Equal(t, lived.want(now, a), decision.Expires, "the user expires %s after its decision", decision.Expires.Sub(now))
				require.Contains(t, decision.Grant.Subscribe, "notifications.envoy.deliver.ses_a")
				require.NotContains(t, decision.Grant.Subscribe, "notifications.envoy.deliver.*")
			})
		}
	}
}

func TestASessionsNameHasAByteLimitAlone(t *testing.T) {
	t.Parallel()
	const most = exchange.MaxSessionBytes
	unprintable := "ses_\u200ba"
	require.False(t, exchange.ValidStoredSession(unprintable), "the broker stores no such name")
	for _, row := range []struct {
		name    string
		id      string
		refused bool
		roles   bool
	}{
		{name: "the most bytes", id: strings.Repeat("s", most), roles: true},
		{name: "one byte more", id: strings.Repeat("s", most+1), refused: true},
		{name: "the most bytes in half the characters", id: strings.Repeat("é", most/2)},
		{name: "one byte more in half the characters", id: strings.Repeat("é", most/2) + "s", refused: true},
		{name: "a person's pod", id: oauthwire.PersonPodSessionPrefix + "00000000-0000-7000-8000-000000000000", roles: true},
		{name: "a name the broker stores no more", id: unprintable},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, short := newSession(t, row.id, 15*time.Minute), newSession(t, "ses_a", 15*time.Minute)
			deps := Deps{Introspect: introspector(s, short)}
			inAnAccount := func(req Request) Request {
				req.ServerTags = []string{natsgrant.PrivateProjectsServerTag, firstHoldTag}
				return req
			}
			decision, err := Decide(t.Context(), deps, nil, inAnAccount(s.request(t, "nonce")))
			if row.refused {
				var refused *Refusal
				require.True(t, errors.As(err, &refused), "%v", err)
				require.Equal(t, labelBadSessionID, refused.Label)
				require.Contains(t, refused.Reason, fmt.Sprintf("%d bytes", most))
				require.NotContains(t, refused.Reason, row.id[:8])
				require.Empty(t, refused.Session, "the refusal's log line would hold the name")
				require.NoError(t, refused.Cause)
				return
			}
			require.NoError(t, err)
			grant, err := natsgrant.Session(row.id)
			require.NoError(t, err)
			if row.roles {
				grant = sessionAnswer(t, s)
			}
			placed, err := Decide(t.Context(), deps, nil, inAnAccount(short.request(t, "nonce")))
			require.NoError(t, err)
			require.NotEmpty(t, placed.Account)
			require.Equal(t, "session/"+row.id, decision.Name)
			require.Equal(t, grant, decision.Grant)
			require.Equal(t, placed.Account, decision.Account)
		})
	}
}

func TestAJobsSessionTokenGetsItsOwnChannel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		scope    string
		projects []string
	}{
		{"a job's named token", ciphertoken.ProjectScopeNamed, []string{"ACME"}},
		{"a job's public token", ciphertoken.ProjectScopePublic, []string{"PRIVA", "PRIVB"}},
	} {
		for _, lived := range sessionTokenLives {
			t.Run(row.name+", "+lived.name, func(t *testing.T) {
				now := time.Now()
				job := newJobSession(t, "ses_job", lived.life, row.scope, row.projects...)
				deps := Deps{Introspect: introspector(job), Now: func() time.Time { return now }}
				req := job.request(t, "nonce-of-this-connection")
				req.Received = now
				decision, err := Decide(t.Context(), deps, nil, req)
				require.NoError(t, err)
				require.Equal(t, sessionAnswer(t, job), decision.Grant)
				require.Equal(t, "session/ses_job", decision.Name)
				require.Equal(t, lived.want(now, job), decision.Expires, "the user expires %s after its decision", decision.Expires.Sub(now))
			})
		}
	}
}

func TestAServiceTokenGetsItsKindsGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	tokens := map[string]platformToken{
		"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"daemon-token":           {account: daemonAccount, issued: now, expiry: now.Add(30 * time.Minute)},
		"measure-token":          {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
	}
	deps := Deps{ServiceToken: serviceTokens(tokens)}
	for raw, want := range map[string]Decision{
		"dispatch-token":         {Name: "dispatch/example-dispatch", Grant: dispatchAnswer("example-dispatch"), Owner: natsgrant.DispatchOwner("example-dispatch"), Families: natsgrant.FamilyGrantListener, Expires: now.Add(time.Hour), Drawn: true},
		"listener-token":         {Name: "listener/example-hub", Grant: listenerAnswer("example-hub"), Owner: natsgrant.SessionListenerOwner("example-hub"), Families: natsgrant.FamilyGrantListener, Expires: now.Add(time.Hour), Drawn: true},
		"webhook-listener-token": {Name: "webhook-listener/example-webhook", Grant: webhookListenerAnswer("example-webhook"), Owner: natsgrant.WebhookListenerOwner("example-webhook"), Families: natsgrant.FamilyGrantListener, Expires: now.Add(time.Hour), Drawn: true},
		"daemon-token":           {Name: "daemon/" + daemonAccount, Grant: natsgrant.Daemon(), Owner: natsgrant.DaemonOwner(), Expires: now.Add(30 * time.Minute), Drawn: true},
		"measure-token":          {Name: "measure/" + measureAccount, Grant: natsgrant.Measure(), Expires: now.Add(time.Hour), Drawn: true},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

func TestDaemonDashGrantUsesTheVerifiedAccountsExchangeProjects(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{
		ServiceToken: serviceTokens(map[string]platformToken{
			"daemon-token": {account: daemonAccount, issued: now, expiry: now.Add(30 * time.Minute)},
		}),
		DaemonProjects: func(account, _ string) ([]string, bool) {
			require.Equal(t, daemonAccount, account)
			return []string{"ACME"}, true
		},
	}
	for _, marker := range []string{"-", "*"} {
		services, err := config.ParseNATSServices("daemon/-/"+marker+"="+daemonAccount, boot.Settings{})
		require.NoError(t, err)
		got, err := Decide(t.Context(), deps, services, serviceRequest("daemon-token"))
		require.NoError(t, err)
		require.Equal(t, natsgrant.DaemonOwner(), got.Owner)
		if marker == "*" {
			require.Equal(t, natsgrant.Daemon(), got.Grant)
		} else {
			require.Contains(t, got.Grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project%2.private.ACME.notifications.legion.acme.wake")
			require.NotContains(t, got.Grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project.private.ACME.notifications.legion.acme.wake")
			require.NotContains(t, got.Grant.Publish, "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS")
			require.Contains(t, got.Grant.Subscribe, natsgrant.InboxPrefix(daemonAccount)+".>")
		}
	}
	services, err := config.ParseNATSServices("daemon/-/-="+daemonAccount, boot.Settings{})
	require.NoError(t, err)
	request := serviceRequest("daemon-token")
	const generation = "0123456789abcdefghijkl"
	request.ClientName = "legion-go-ACME-github/" + generation
	got, err := Decide(t.Context(), deps, services, request)
	require.NoError(t, err)
	require.Contains(t, got.Grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-ACME-github~"+generation+".notifications.github.>")
	require.NotContains(t, got.Grant.Publish, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-github")
	request.ClientName = "legion-go-PEER-github/" + generation
	_, err = Decide(t.Context(), deps, services, request)
	require.Error(t, err)
	request.ClientName = "legion-go-ACME-github/*"
	_, err = Decide(t.Context(), deps, services, request)
	require.Error(t, err)
	request.ClientName = ""
	for _, test := range []struct {
		name    string
		resolve func(account, issuer string) ([]string, bool)
		want    string
	}{
		{"empty exchange list", func(string, string) ([]string, bool) { return nil, true }, "daemon account has no exchange projects"},
		{"no resolver", nil, "held to exchange projects"},
	} {
		t.Run(test.name, func(t *testing.T) {
			against := deps
			against.DaemonProjects = test.resolve
			denied, err := Decide(t.Context(), against, services, request)
			require.ErrorContains(t, err, test.want)
			require.Empty(t, denied.Grant.Publish)
			require.Empty(t, denied.Grant.Subscribe)
		})
	}
}

func TestProofFrontierRequiresItsConfiguredServiceAccount(t *testing.T) {
	t.Parallel()
	now := time.Now()
	expiry := now.Add(30 * time.Minute)
	services, err := config.ParseNATSServices("proof-frontier/-/EXAMPLE="+proofFrontierAccount, boot.Settings{})
	require.NoError(t, err)
	deps := Deps{
		Now: func() time.Time { return now },
		ServiceToken: serviceTokens(map[string]platformToken{
			"listed":         {account: proofFrontierAccount, issued: now, expiry: expiry},
			"other-pod":      {account: "system:serviceaccount:other-ns:example-proof-frontier", issued: now, expiry: expiry},
			"google":         {account: measureAccount, google: true, issued: now, expiry: expiry},
			"expired":        {account: proofFrontierAccount, issued: now.Add(-time.Hour), expiry: now},
			"lives-too-long": {account: proofFrontierAccount, issued: now, expiry: now.Add(2 * time.Hour)},
		}),
	}
	decision, err := Decide(t.Context(), deps, services, serviceRequest("listed"))
	require.NoError(t, err)
	grant, err := natsgrant.ProofFrontier([]string{"EXAMPLE"})
	require.NoError(t, err)
	require.Equal(t, Decision{
		Name: "proof-frontier/" + proofFrontierAccount, Grant: grant, Owner: natsgrant.ProofFrontierOwner([]string{"EXAMPLE"}), Expires: expiry, Drawn: true,
	}, decision)

	googleEntry := services[0]
	googleEntry.Account = identity.Account{Kind: google.Kind, Address: measureAccount}
	for _, row := range []struct {
		name     string
		services []config.NATSService
		req      Request
		label    string
	}{
		{"not configured", nil, serviceRequest("listed"), labelServiceNotListed},
		{"same name in another namespace", services, serviceRequest("other-pod"), labelServiceNotListed},
		{"Google identity", []config.NATSService{googleEntry}, serviceRequest("google"), labelServiceNotListed},
		{"stepdown user", services, stepDownRequest("listed"), labelServiceNotListed},
		{"unverified credential", services, serviceRequest("unverified"), labelServiceToken},
		{"expired token", services, serviceRequest("expired"), labelTokenNotLive},
		{"overlong token", services, serviceRequest("lives-too-long"), labelTokenTooLong},
	} {
		t.Run(row.name, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, row.services, row.req)
			var refusal *Refusal
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, row.label, refusal.Label)
			require.Equal(t, Decision{}, decision)
		})
	}
}

func TestProofFrontierGuardRefusesInvalidProgrammaticScopes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		allProjects bool
		projects    []string
	}{
		{"no projects", false, nil},
		{"wildcard scope", true, nil},
		{"wildcard scope with projects", true, []string{"EXAMPLE"}},
		{"exchange scope as a project", false, []string{"-"}},
		{"wildcard as a project", false, []string{"*"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := config.NATSService{
				Kind: config.NATSProofFrontier, Account: inCluster(proofFrontierAccount),
				AllProjects: test.allProjects, Projects: test.projects,
			}
			grant, err := scopeGrant(entry, serviceGrant(entry))
			require.NoError(t, err)
			require.Equal(t, natsgrant.Permissions{}, grant)
			refusal := guard(config.GlobalNATSAccount, Decision{Grant: grant})
			require.NotNil(t, refusal)
			require.Equal(t, labelOpenDirection, refusal.Label)
		})
	}
}

func TestAJSReadTokenGetsTheJSReadGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const (
		second       = "system:serviceaccount:example-other-ns:example-jsread"
		googleJSRead = "example-jsread@example-project.iam.gserviceaccount.com"
	)
	services := append(slices.Clone(exampleServices),
		config.NATSService{Kind: config.NATSJSRead, Account: inCluster(second), AllProjects: true},
		config.NATSService{Kind: config.NATSJSRead, Account: identity.Account{Kind: google.Kind, Address: googleJSRead}, AllProjects: true},
	)
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"jsread-token":        {account: jsreadAccount, issued: now, expiry: now.Add(time.Hour)},
		"second-jsread-token": {account: second, issued: now, expiry: now.Add(30 * time.Minute)},
		"google-jsread-token": {account: googleJSRead, google: true, issued: now, expiry: now.Add(time.Hour)},
	})}
	for raw, want := range map[string]Decision{
		"jsread-token":        {Name: "jsread/" + jsreadAccount, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour), Drawn: true},
		"second-jsread-token": {Name: "jsread/" + second, Grant: natsgrant.JSRead(), Expires: now.Add(30 * time.Minute), Drawn: true},
		"google-jsread-token": {Name: "jsread/" + googleJSRead, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour), Drawn: true},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, services, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

func TestAStepDownTokenGetsTheStepDownGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const (
		second        = "system:serviceaccount:example-other-ns:example-stepdown"
		googleAccount = "example-stepdown@example-project.iam.gserviceaccount.com"
	)
	services := append(slices.Clone(exampleServices),
		config.NATSService{Kind: config.NATSStepDown, Account: inCluster(second), AllProjects: true},
		config.NATSService{Kind: config.NATSStepDown, Account: identity.Account{Kind: google.Kind, Address: googleAccount}, AllProjects: true},
	)
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"stepdown-token":        {account: stepdownAccount, issued: now, expiry: now.Add(time.Hour)},
		"second-stepdown-token": {account: second, issued: now, expiry: now.Add(30 * time.Minute)},
		"google-stepdown-token": {account: googleAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
	})}
	for raw, want := range map[string]Decision{
		"stepdown-token":        {Name: "stepdown/" + stepdownAccount, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour), Drawn: true},
		"second-stepdown-token": {Name: "stepdown/" + second, Grant: natsgrant.StepDown(), Expires: now.Add(30 * time.Minute), Drawn: true},
		"google-stepdown-token": {Name: "stepdown/" + googleAccount, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour), Drawn: true},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, services, stepDownRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

func TestAnOSSVFindTokenGetsItsKindsGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"ossv-find-token":           {account: ossvFindAccount, issued: now, expiry: now.Add(time.Hour)},
		"ossv-find-consumers-token": {account: ossvFindConsumersAccount, issued: now, expiry: now.Add(30 * time.Minute)},
	})}
	for raw, want := range map[string]Decision{
		"ossv-find-token":           {Name: "ossv-find/" + ossvFindAccount, Grant: natsgrant.OSSVFind(), Owner: natsgrant.OSSVFindOwner(), Expires: now.Add(time.Hour), Drawn: true},
		"ossv-find-consumers-token": {Name: "ossv-find-consumers/" + ossvFindConsumersAccount, Grant: natsgrant.OSSVFindConsumers(), Owner: natsgrant.OSSVFindConsumersOwner(), Expires: now.Add(30 * time.Minute), Drawn: true},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

func TestATopologyServiceIsAnsweredWithTheTopologyGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const topologyAccount = "system:serviceaccount:envoy:topology"
	services := append(slices.Clone(exampleServices),
		config.NATSService{Kind: config.NATSTopology, Account: inCluster(topologyAccount), AllProjects: true},
	)
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"topology-token": {account: topologyAccount, issued: now, expiry: now.Add(50 * time.Minute)},
	})}
	decision, err := Decide(t.Context(), deps, services, serviceRequest("topology-token"))
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "topology/" + topologyAccount, Grant: natsgrant.Topology(), Owner: natsgrant.TopologyOwner(), Expires: now.Add(50 * time.Minute)}, decision)
}

func TestAConsumerDrillServiceIsAnsweredWithTheDrillGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const account = "system:serviceaccount:example-ns:consumer-drill"
	services, err := config.ParseNATSServices("consumer-drill/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	expires := now.Add(time.Hour)
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"drill-token": {account: account, issued: now, expiry: expires},
	})}
	decision, err := Decide(t.Context(), deps, services, serviceRequest("drill-token"))
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "consumer-drill/" + account, Grant: natsgrant.ConsumerDrill(), Expires: expires, Drawn: true}, decision)
}

func TestTheRoleServicesStorageIsAnsweredWithItsGrantInItsOwnAccount(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const account = "system:serviceaccount:example-ns:example-roles"
	services, err := config.ParseNATSServices("jsread/-/*="+account+" role-storage/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	expires := now.Add(natsgrant.MailLoginLife)
	deps := Deps{Now: func() time.Time { return now }, ServiceToken: serviceTokens(map[string]platformToken{
		"roles-token": {account: account, issued: now, expiry: now.Add(time.Hour)},
	})}
	storage := serviceRequest("roles-token")
	storage.User, storage.Received = natscred.RoleStorageUser, now
	for step, tag := range stepTags {
		storage.ServerTags = []string{tag}
		decision, err := Decide(t.Context(), deps, services, storage)
		require.NoError(t, err)
		require.Equal(t, Decision{Name: "role-storage/" + account, Grant: natsgrant.RoleStorage(), Expires: expires, Drawn: true, Account: natslayout.RoleAccount}, decision, step)
	}
	_, err = Decide(t.Context(), deps, services[:1], storage)
	requireNotListed(t, err, "service not listed: "+account+" as user role-storage")
}

func TestTheStepDownUserAndTheServiceUserPickTheirOwnEntryOfOneAccount(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const both = "system:serviceaccount:example-ns:example-legion"
	jsread := config.NATSService{Kind: config.NATSJSRead, Account: inCluster(both), AllProjects: true}
	stepdown := config.NATSService{Kind: config.NATSStepDown, Account: inCluster(both), AllProjects: true}
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"both-token":     {account: both, issued: now, expiry: now.Add(time.Hour)},
		"jsread-token":   {account: jsreadAccount, issued: now, expiry: now.Add(time.Hour)},
		"stepdown-token": {account: stepdownAccount, issued: now, expiry: now.Add(time.Hour)},
	})}
	for order, services := range map[string][]config.NATSService{
		"the stepdown entry first": append(slices.Clone(exampleServices), stepdown, jsread),
		"the jsread entry first":   append(slices.Clone(exampleServices), jsread, stepdown),
	} {
		t.Run(order, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, services, stepDownRequest("both-token"))
			require.NoError(t, err, "the user stepdown was refused")
			require.Equal(t, Decision{Name: "stepdown/" + both, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour), Drawn: true}, decision, "the user stepdown")
			decision, err = Decide(t.Context(), deps, services, serviceRequest("both-token"))
			require.NoError(t, err, "the user service was refused")
			require.Equal(t, Decision{Name: "jsread/" + both, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour), Drawn: true}, decision, "the user service")
		})
	}
	for name, row := range map[string]struct {
		req    Request
		reason string
	}{
		"the user stepdown for an account with a jsread entry alone":  {stepDownRequest("jsread-token"), "service not listed: " + jsreadAccount + " as user stepdown"},
		"the user service for an account with a stepdown entry alone": {serviceRequest("stepdown-token"), "service not listed: " + stepdownAccount},
	} {
		t.Run(name, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, exampleServices, row.req)
			var refused *Refusal
			require.True(t, errors.As(err, &refused), "it was admitted as %s: %v", decision.Name, err)
			require.Equal(t, labelServiceNotListed, refused.Label)
			require.Equal(t, row.reason, refused.Reason)
		})
	}
}

func TestAServiceKindsGrantDeniesTheLanesItDoesNotPublish(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
	})}
	for raw, deny := range map[string][]string{
		"listener-token":         {"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"},
		"webhook-listener-token": {"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"},
		"dispatch-token":         {"notifications.envoy.resume.>"},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, deny, decision.Grant.PublishDeny)
			require.Contains(t, decision.Grant.Publish, "notifications.>")
		})
	}
}

func TestADottedMachineIDStartsAndDelivers(t *testing.T) {
	t.Parallel()
	const machineID = "host.example.internal"
	for _, kind := range []config.NATSServiceKind{config.NATSListener, config.NATSWebhookListener, config.NATSDispatch} {
		t.Run(string(kind), func(t *testing.T) {
			text := string(kind) + "/" + machineID + "/*=" + listenerAccount
			services, err := config.ParseNATSServices(text, boot.Settings{})
			require.NoError(t, err)
			require.Equal(t, []config.NATSService{{Kind: kind, MachineID: machineID, Account: inCluster(listenerAccount), AllProjects: true, Text: text}}, services)
			require.Equal(t, string(kind)+"/"+machineID, services[0].Name())
			grant := serviceGrant(services[0])
			durable, queue := bus.ListenerDurable(machineID), bus.ListenerQueue(machineID)
			require.False(t, strings.ContainsAny(durable, ".*> "), "the durable %q is not one token", durable)
			require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+durable)
			require.Contains(t, grant.Publish, "$JS.ACK.ENVOY_NOTIFICATIONS."+durable+".>")
			require.Contains(t, grant.Subscribe, "notifications.role.> "+queue)
			_, found := natsgrant.NamesSystemSubject(grant)
			require.False(t, found)
		})
	}
}

func TestTheAuthServiceAnswersTheEdgeItsGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"edge-token": {account: edgeAccount, issued: now, expiry: now.Add(time.Hour)},
	})}
	for _, test := range []struct {
		entry    string
		projects []string
	}{
		{entry: "edge-listener/edge-a/PRIV=" + edgeAccount, projects: []string{"PRIV"}},
		{entry: "edge-listener/edge-a/PRIV,OTHER=" + edgeAccount, projects: []string{"OTHER", "PRIV"}},
	} {
		t.Run(test.entry, func(t *testing.T) {
			services, err := config.ParseNATSServices(test.entry, boot.Settings{})
			require.NoError(t, err)
			decision, err := Decide(t.Context(), deps, services, serviceRequest("edge-token"))
			require.NoError(t, err)
			want, err := natsgrant.Edge("edge-a", test.projects)
			require.NoError(t, err)
			require.Equal(t, Decision{Name: "edge-listener/edge-a", Grant: want, Owner: natsgrant.ListenerPairOwner("edge-a"), Expires: now.Add(time.Hour), Drawn: true}, decision)
			for _, project := range test.projects {
				require.Contains(t, decision.Grant.Publish, "notifications.role."+project+".>")
				require.Contains(t, decision.Grant.Publish, "notifications.envoy.exceptions.notifications.role."+project+".>")
			}
			require.NotContains(t, decision.Grant.Publish, "notifications.role.INFRA.>")
			require.NotEqual(t, natsgrant.Listener("edge-a"), decision.Grant)
			require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, decision.Grant.PublishDeny)
			require.Nil(t, guard(config.GlobalNATSAccount, decision))
		})
	}
}

func TestADottedEdgeMachineIDIsGrantedItsSpelledPrefix(t *testing.T) {
	t.Parallel()
	const machineID = "host.example.internal"
	text := "edge-listener/" + machineID + "/PRIV=" + edgeAccount
	services, err := config.ParseNATSServices(text, boot.Settings{})
	require.NoError(t, err)
	require.Equal(t, []config.NATSService{{Kind: config.NATSEdgeListener, MachineID: machineID, Account: inCluster(edgeAccount), Projects: []string{"PRIV"}, Text: text}}, services)
	require.Equal(t, "edge-listener/"+machineID, services[0].Name())
	grant := serviceGrant(services[0])
	require.Equal(t, []string{
		"_INBOX_envoy_edge_host%2Eexample%2Einternal.>",
		"notifications.envoy.deliver.*",
		"notifications.envoy.relayreply.host%2Eexample%2Einternal.>",
		"_INBOX_envoy._session_access_edge.host%2Eexample%2Einternal.>",
	}, grant.Subscribe)
	require.Contains(t, grant.Publish, "dispatch.session-access.edge.host%2Eexample%2Einternal.v1")
	durable := bus.ListenerDurable(machineID)
	require.Equal(t, "listener-host%2Eexample%2Einternal", durable)
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+durable)
	require.Contains(t, grant.Publish, "$JS.ACK.ENVOY_NOTIFICATIONS."+durable+".>")
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, grant.PublishDeny)
	require.Nil(t, guard(config.GlobalNATSAccount, Decision{Grant: grant}))
}

func TestAnEdgeEntryWhoseProjectsEdgeRefusesGetsNoGrant(t *testing.T) {
	t.Parallel()
	grant := serviceGrant(config.NATSService{Kind: config.NATSEdgeListener, MachineID: "edge-a", Account: inCluster(edgeAccount), Projects: []string{"*"}})
	require.Equal(t, natsgrant.Permissions{}, grant)
	refused := guard(config.GlobalNATSAccount, Decision{Grant: grant})
	require.NotNil(t, refused)
	require.Equal(t, labelOpenDirection, refused.Label)
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	now := time.Now()
	a := newSession(t, "ses_a", 15*time.Minute)
	expired := newSession(t, "ses_expired", 15*time.Minute)
	expired.answer.Active = false
	dotted := newSession(t, "a.b", 15*time.Minute)
	other := newSession(t, "ses_other", 15*time.Minute)
	otherKey := *a
	otherKey.key = other.key
	foreign := newSession(t, "ses_foreign", 15*time.Minute)
	foreign.answer.ClientID = "some-other-client"
	unbounded := newSession(t, "ses_unbounded", 15*time.Minute)
	unbounded.answer.ExpiresAt = 0
	readOnly := newSession(t, "ses_reader", 15*time.Minute)
	readOnly.answer.Person, readOnly.answer.Service = "", "example-reader"
	readOnly.answer.ProjectScope, readOnly.answer.Scope = ciphertoken.ProjectScopeNone, ciphertoken.ScopeRead
	held := newSession(t, "ses_held", 15*time.Minute)
	held.answer.Held = true
	lapsed := newSession(t, "ses_lapsed", 15*time.Minute)
	lapsed.answer.NotHeldUntil, lapsed.answer.ValidFor = now.Add(-time.Second).Unix(), new(int64(0))
	noValidity := newSession(t, "ses_no_validity", 15*time.Minute)
	noValidity.answer.ValidFor = nil
	negative := newSession(t, "ses_negative_validity", 15*time.Minute)
	negative.answer.ValidFor = new(int64(-1))
	excessive := newSession(t, "ses_excessive_validity", 15*time.Minute)
	excessive.answer.ValidFor = new(int64(9))
	expiring := newSession(t, "ses_expiring", time.Second)
	expiring.answer.ValidFor = new(int64(0))
	unboundedZero := newSession(t, "ses_unbounded_zero", 15*time.Minute)
	unboundedZero.answer.ExpiresAt, unboundedZero.answer.ValidFor = 0, new(int64(0))
	heldNoValidity := newSession(t, "ses_held_no_validity", 15*time.Minute)
	heldNoValidity.answer.Held, heldNoValidity.answer.ValidFor = true, nil
	slow := newSession(t, "ses_slow", 15*time.Minute)
	slow.answer.ValidFor = new(int64(1))
	slowClock := clocktest.New(now)
	answerSlow := introspector(slow)
	slowDeps := Deps{Clock: slowClock, Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		slowClock.Advance(time.Second)
		return answerSlow(ctx, token)
	}}
	publicForPerson := newJobSession(t, "ses_public_person", 15*time.Minute, ciphertoken.ProjectScopePublic, "PRIVA")
	publicForPerson.answer.Person = "person@example.com"
	approveOnly := newSession(t, "ses_approver", 15*time.Minute)
	approveOnly.answer.Scope = ciphertoken.ScopeApprove
	kinds := slices.Sorted(maps.Keys(ciphertokentest.NarrowedAnswers(t, "", "", 0)))
	narrowed := make([]*session, 0, len(kinds))
	for _, kind := range kinds {
		s := newSession(t, "ses_narrowed_"+strings.ReplaceAll(kind, "-", "_"), 15*time.Minute)
		s.answer = ciphertokentest.NarrowedAnswers(t, s.answer.Thumbprint, s.id, s.answer.ExpiresAt)[kind]
		narrowed = append(narrowed, s)
	}
	tokens := map[string]platformToken{
		"unlisted-token":  {account: "system:serviceaccount:example-ns:stranger", issued: now, expiry: now.Add(time.Hour)},
		"two-hours-token": {account: daemonAccount, issued: now, expiry: now.Add(2 * time.Hour)},
		"held-token":      {account: "system:serviceaccount:example-ns:held-daemon", issued: now, expiry: now.Add(time.Hour)},
	}
	introspected := append([]*session{a, expired, dotted, foreign, unbounded, readOnly, approveOnly, publicForPerson, held, lapsed,
		noValidity, negative, excessive, expiring, unboundedZero, heldNoValidity}, narrowed...)
	deps := Deps{Introspect: introspector(introspected...), ServiceToken: serviceTokens(tokens)}
	unreachable := Deps{Introspect: func(context.Context, string) (oauthwire.Introspection, error) {
		return oauthwire.Introspection{}, errors.New("dial tcp: connection refused")
	}}
	uncheckable := Deps{Introspect: func(context.Context, string) (oauthwire.Introspection, error) {
		return oauthwire.Introspection{}, &oauth.HoldUncheckableError{Verdict: hold.Verdict{Kind: hold.BrokerRefused, Person: "person@example.com",
			Err: fmt.Errorf("hold: Dispatch refused the broker's account: %w", dispatchread.ErrBrokerRefused)}}
	}}
	cancelled := Deps{
		Introspect: func(ctx context.Context, _ string) (oauthwire.Introspection, error) {
			return oauthwire.Introspection{}, ctx.Err()
		},
		ServiceToken: func(ctx context.Context, _ string) (identity.Caller, error) {
			return identity.Caller{}, ctx.Err()
		},
	}
	spent, cancel := context.WithCancel(context.Background())
	cancel()
	badSig := a.request(t, "nonce")
	badSig.Sig = "%%%"
	type refusalRow struct {
		name   string
		deps   Deps
		ctx    context.Context
		req    Request
		label  string
		reason string
	}
	rows := []refusalRow{
		{"no credential", deps, nil, Request{UserNkey: "UUSER", ServerID: "NSERVER", Received: now}, labelNoCredential, "no credential this hub admits"},
		{"a user and no password", deps, nil, Request{UserNkey: "UUSER", User: natscred.ServiceUser, Received: now}, labelNoCredential, "no credential this hub admits"},
		{"the step-down user and no password", deps, nil, Request{UserNkey: "UUSER", User: natscred.StepDownUser, Received: now}, labelNoCredential, "no credential this hub admits"},
		{"a token and no proof", deps, nil, Request{UserNkey: "UUSER", Token: a.token, Received: now}, labelNoCredential, "no credential this hub admits"},
		{"a token that is not live", deps, nil, expired.request(t, "nonce"), labelTokenNotLive, "token not live"},
		{"a proof of another key", deps, nil, otherKey.request(t, "nonce"), labelKeyMismatch, "key mismatch"},
		{"a live token that is no session's credential", deps, nil, foreign.request(t, "nonce"), labelNotASession, "token is no session's credential"},
		{"a read-only token", deps, nil, readOnly.request(t, "nonce"), labelNotASession, "token is no session's credential"},
		{"an approve-only token, whose context id is its person's", deps, nil, approveOnly.request(t, "nonce"), labelNotASession, "token is no session's credential"},
		{"a public token beside a person", deps, nil, publicForPerson.request(t, "nonce"), labelNotASession, "token is no session's credential"},
		{"a proof that is no base64url", deps, nil, badSig, labelProofInvalid, "proof invalid: jws"},
		{"a token that names no expiry", deps, nil, unbounded.request(t, "nonce"), labelNoExpiry, "token names no expiry"},
		{"a session id that is not one subject token", deps, nil, dotted.request(t, "nonce"), labelBadSessionID, "session id is not one subject token"},
		{"a broker that does not answer", unreachable, nil, a.request(t, "nonce"), labelBrokerUnreachable, "broker unreachable"},
		{"a token whose person's hold cannot be read", uncheckable, nil, a.request(t, "nonce"), labelHoldUncheckable, "hold unchecked: whether Dispatch holds the token's person cannot be read"},
		{"a token whose person Dispatch holds", deps, nil, held.request(t, "nonce"), labelMembershipHeld, "membership held: Dispatch holds the token's person"},
		{"a token whose person's not-held answer has passed its deadline", deps, nil, lapsed.request(t, "nonce"), labelDeadlinePassed, "hold unchecked: Dispatch's answer that the token's person is not held has passed its deadline"},
		{"a token whose answer names no validity", deps, nil, noValidity.request(t, "nonce"), labelBrokerUnreachable, "broker unreachable: the token's introspection named no validity this service reads"},
		{"a token whose answer names a validity below zero", deps, nil, negative.request(t, "nonce"), labelBrokerUnreachable, "broker unreachable: the token's introspection named no validity this service reads"},
		{"a token whose answer names a validity past eight seconds", deps, nil, excessive.request(t, "nonce"), labelBrokerUnreachable, "broker unreachable: the token's introspection named no validity this service reads"},
		{"a token whose answer holds for no time before its expiry", deps, nil, expiring.request(t, "nonce"), labelTokenNotLive, "token not live"},
		{"a token whose answer ran out in its introspection", slowDeps, nil, slow.request(t, "nonce"), labelBrokerUnreachable, "broker unreachable: the token's introspection answer ran out before the decision ended"},
		{"a token naming no expiry whose answer holds for no time", deps, nil, unboundedZero.request(t, "nonce"), labelNoExpiry, "token names no expiry"},
		{"a token whose person Dispatch holds and whose answer names no validity", deps, nil, heldNoValidity.request(t, "nonce"), labelMembershipHeld, "membership held: Dispatch holds the token's person"},
		{"a budget spent in the token's introspection", cancelled, spent, a.request(t, "nonce"), labelBudget, "decision exceeded its budget at the token's introspection"},
		{"a service token that does not verify", deps, nil, serviceRequest("forged"), labelServiceToken, "service token not verified"},
		{"a budget spent in the service token's verification", cancelled, spent, serviceRequest("held-token"), labelBudget, "decision exceeded its budget at the service token's verification"},
		{"an unlisted service", deps, nil, serviceRequest("unlisted-token"), labelServiceNotListed, "service not listed: system:serviceaccount:example-ns:stranger"},
		{"a two-hour platform token", deps, nil, serviceRequest("two-hours-token"), labelTokenTooLong, "token lives longer than an hour"},
		{"a service held to projects this broker cannot read", deps, nil, serviceRequest("held-token"), labelHeldToProjects, "held to exchange projects, which this broker cannot read: service daemon/system:serviceaccount:example-ns:held-daemon"},
	}
	for i, s := range narrowed {
		rows = append(rows, refusalRow{"a token narrowed from a " + kinds[i], deps, nil, s.request(t, "nonce"), labelNotASession, "token is no session's credential"})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := row.ctx
			if ctx == nil {
				ctx = t.Context()
			}
			_, err := Decide(ctx, row.deps, exampleServices, row.req)
			var refused *Refusal
			require.True(t, errors.As(err, &refused), "%v", err)
			require.Equal(t, row.label, refused.Label)
			require.True(t, strings.HasPrefix(refused.Reason, row.reason), "%q does not begin %q", refused.Reason, row.reason)
			require.NotContains(t, refused.Reason, "\n")
			for _, secret := range []string{row.req.Token, row.req.Sig, row.req.Password} {
				if secret != "" {
					require.NotContains(t, refused.Reason, secret)
				}
			}
		})
	}
	require.Equal(t, machine.MaxTokenLoginLifetime, time.Hour, "the refusal's text names the bound")
}

func TestDecideRequiresAReceipt(t *testing.T) {
	t.Parallel()
	s := newSession(t, "ses_receipt", 15*time.Minute)
	deps := Deps{Introspect: introspector(s)}
	for _, row := range []struct {
		name     string
		received time.Time
	}{
		{"with a receipt", time.Now()},
		{"without a receipt", time.Time{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			req := s.request(t, "nonce")
			req.Received = row.received
			decision, err := Decide(t.Context(), deps, nil, req)
			if row.received.IsZero() {
				require.ErrorContains(t, err, "the request names no time of receipt")
				require.Empty(t, decision.Name)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "session/ses_receipt", decision.Name)
		})
	}
}

func TestASessionsAnswerIsHeldToItsDeadlineAfterTheProof(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		spent    time.Duration
		admitted bool
	}{
		{"a proof ending a nanosecond before the deadline", time.Second - time.Nanosecond, true},
		{"a proof ending at the deadline", time.Second, false},
		{"a proof ending after the deadline", 1500 * time.Millisecond, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, "ses_proof", 15*time.Minute)
			s.answer.ValidFor = new(int64(1))
			now := time.Now()
			clk := clocktest.New(now)
			decision, err := Decide(t.Context(), Deps{
				Introspect: introspector(s),
				Clock:      clk,
				Now: func() time.Time {
					clk.Advance(row.spent)
					return now
				},
			}, nil, s.request(t, "nonce"))
			if row.admitted {
				require.NoError(t, err)
				require.Equal(t, "session/ses_proof", decision.Name)
				return
			}
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, labelBrokerUnreachable, refused.Label)
			require.Contains(t, refused.Reason, "introspection answer ran out")
		})
	}
}

func TestASessionsAnswerIsHeldToItsDeadlineAfterTheHoldRead(t *testing.T) {
	t.Parallel()
	signer := newHoldSigner(t)
	released := signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1")
	for _, row := range []struct {
		name  string
		read  time.Duration
		label string
	}{
		{name: "a read ending a nanosecond before the deadline", read: time.Second - time.Nanosecond},
		{name: "a read ending at the deadline", read: time.Second, label: labelBrokerUnreachable},
		{name: "a read ending after the deadline", read: 1500 * time.Millisecond, label: labelBrokerUnreachable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, "ses_read", 15*time.Minute)
			s.answer.ValidFor = new(int64(1))
			clk := clocktest.New(time.Now())
			view := NewHoldView(func(context.Context) (natshold.Reading, bool, error) {
				clk.Advance(row.read)
				return released, true, nil
			}, signer.HoldKeys, nil, nil)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Clock: clk, Hold: view}, nil, s.request(t, "nonce"))
			if row.label == "" {
				require.NoError(t, err)
				require.Equal(t, "session/ses_read", decision.Name)
				return
			}
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.label, refused.Label)
			require.True(t, strings.HasPrefix(refused.Reason, "broker unreachable: the token's introspection answer ran out"), "%q", refused.Reason)
		})
	}
}
func TestANotHeldSessionIsAdmittedNoLongerThanItsDeadline(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, row := range map[string]struct {
		life         time.Duration
		notHeldUntil int64
		want         func(s *session) time.Time
	}{
		"no deadline": {8 * time.Minute, 0, func(s *session) time.Time { return time.Unix(s.answer.ExpiresAt, 0) }},
		"a deadline before the token's expiry": {8 * time.Minute, now.Add(5 * time.Minute).Unix(), func(*session) time.Time {
			return time.Unix(now.Add(5*time.Minute).Unix(), 0)
		}},
		"a deadline after the token's expiry":          {8 * time.Minute, now.Add(24 * time.Hour).Unix(), func(s *session) time.Time { return time.Unix(s.answer.ExpiresAt, 0) }},
		"a deadline and a token both past ten minutes": {time.Hour, now.Add(24 * time.Hour).Unix(), func(*session) time.Time { return now.Add(10 * time.Minute) }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSession(t, "ses_served", row.life)
			s.answer.NotHeldUntil = row.notHeldUntil
			req := s.request(t, "nonce")
			req.Received = now
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return now }}, nil, req)
			require.NoError(t, err)
			require.Equal(t, "session/ses_served", decision.Name)
			require.Equal(t, row.want(s), decision.Expires)
		})
	}
}

func TestAFailureOfTheServiceIsRefusedNamingNothingOfIt(t *testing.T) {
	t.Parallel()
	cause := errors.New("dial tcp 10.0.0.9:5432: connect: connection refused")
	refused := asRefusal(cause)
	require.Equal(t, labelServiceFailed, refused.Label)
	require.Equal(t, "the service failed", refused.Reason)
	require.Equal(t, cause, refused.Cause)
	own := refuse(labelKeyMismatch, "key mismatch")
	require.Same(t, own, asRefusal(fmt.Errorf("decide: %w", own)))
	require.Nil(t, asRefusal(nil))
}

func TestTheUserExpiresWithItsCredential(t *testing.T) {
	t.Parallel()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userKey, err := user.PublicKey()
	require.NoError(t, err)
	server, err := nkeys.CreateServer()
	require.NoError(t, err)
	serverID, err := server.PublicKey()
	require.NoError(t, err)

	now := time.Now()
	a := newSession(t, "ses_a", 7*time.Minute)
	tokens := map[string]platformToken{"daemon-token": {account: daemonAccount, issued: now, expiry: now.Add(12 * time.Minute)}}
	deps := Deps{Introspect: introspector(a), ServiceToken: serviceTokens(tokens)}
	for name, row := range map[string]struct {
		req    Request
		expiry int64
	}{
		"session": {a.request(t, "nonce"), a.answer.ExpiresAt},
		"service": {serviceRequest("daemon-token"), now.Add(12 * time.Minute).Unix()},
	} {
		t.Run(name, func(t *testing.T) {
			row.req.UserNkey, row.req.ServerID, row.req.IssuedAt = userKey, serverID, now
			decision, err := Decide(t.Context(), deps, exampleServices, row.req)
			require.NoError(t, err)
			encoded, err := encodeAnswer(issuer, row.req, now, decision, nil)
			require.NoError(t, err)
			response, err := jwt.DecodeAuthorizationResponseClaims(encoded)
			require.NoError(t, err)
			require.Equal(t, serverID, response.Audience)
			admitted, err := jwt.DecodeUserClaims(response.Jwt)
			require.NoError(t, err)
			require.Equal(t, row.expiry, admitted.Expires, "the user expires at %s, its credential at %s",
				time.Unix(admitted.Expires, 0), time.Unix(row.expiry, 0))
			require.Equal(t, config.GlobalNATSAccount, admitted.Audience)
			require.Equal(t, decision.Name, admitted.Name)
			require.Equal(t, userKey, admitted.Subject)
		})
	}
}

func TestAProofCapturedFromOneConnectionIsRefusedOnAnother(t *testing.T) {
	t.Parallel()
	a := newSession(t, "ses_a", 15*time.Minute)
	deps := Deps{Introspect: introspector(a)}
	first := a.request(t, "nonce-of-the-first-connection")
	_, err := Decide(t.Context(), deps, nil, first)
	require.NoError(t, err)

	replayed := first
	replayed.Nonce = "nonce-of-the-second-connection"
	_, err = Decide(t.Context(), deps, nil, replayed)
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "the second connection, presenting the first's proof, was admitted: %v", err)
	require.Equal(t, "proof invalid: nonce", refused.Reason)
}

func TestAGrantNamingASystemSubjectIsRefused(t *testing.T) {
	t.Parallel()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userKey, err := user.PublicKey()
	require.NoError(t, err)
	for _, row := range []struct {
		name      string
		subscribe []string
		refusal   string
	}{
		{"a subscribe to the authorization subject", []string{"_INBOX.>", "$SYS.REQ.USER.AUTH"}, "grant names a system subject: $SYS.REQ.USER.AUTH"},
		{"a subscribe to every system subject", []string{"_INBOX.>", "$SYS.>"}, "grant names a system subject: $SYS.>"},
		{"every subject in the auth service's queue group, after a tab", []string{"_INBOX.>", ">\tenvoy-auth"}, "grant names a system subject: >\tenvoy-auth"},
		{"control: the same grant without one", []string{"_INBOX.>"}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := time.Now()
			grant := natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: row.subscribe}
			encoded, err := encodeAnswer(issuer, Request{UserNkey: userKey, ServerID: "NSERVER"}, now,
				Decision{Name: "session/ses_a", Grant: grant, Expires: now.Add(time.Hour)}, nil)
			require.NoError(t, err)
			response, err := jwt.DecodeAuthorizationResponseClaims(encoded)
			require.NoError(t, err)
			require.Equal(t, row.refusal, response.Error)
			_, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), Request{UserNkey: userKey, Received: now}, Decision{Grant: grant, Expires: now.Add(time.Hour)}, nil, now, nil)
			if row.refusal != "" {
				require.Empty(t, response.Jwt, "a user was encoded for a grant naming a system subject")
				require.NotNil(t, refused)
				require.Equal(t, labelSystemSubject, refused.Label)
				return
			}
			require.Nil(t, refused)
			require.NotEmpty(t, response.Jwt)
		})
	}
}

const (
	operatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
	probeAccount    = "system:serviceaccount:envoy-operator:envoy-hold-probe"
)

var (
	operatorEntry = config.NATSService{Kind: config.NATSOperator, Account: inCluster(operatorAccount), AllProjects: true}
	probeEntry    = config.NATSService{Kind: config.NATSProbe, Account: inCluster(probeAccount), AllProjects: true}
	holdServices  = append(append([]config.NATSService{}, exampleServices...), operatorEntry, probeEntry)
)

func TestTheOperatorsGrantIsTheHoldsPhase(t *testing.T) {
	t.Parallel()
	now := time.Now()
	signer := newHoldSigner(t)
	a := newSession(t, "ses_a", 15*time.Minute)
	tokens := map[string]platformToken{
		"operator-token":       {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)},
		"short-operator-token": {account: operatorAccount, issued: now, expiry: now.Add(3 * time.Minute)},
		"listener-token":       {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"probe-token":          {account: probeAccount, issued: now, expiry: now.Add(time.Hour)},
		"unlisted-token":       {account: "system:serviceaccount:example-ns:stranger", issued: now, expiry: now.Add(time.Hour)},
		"other-operator-token": {account: operatorAccount, issuer: "other", issued: now, expiry: now.Add(time.Hour)},
	}
	stub := &holdStub{}
	deps := Deps{Introspect: introspector(a), ServiceToken: serviceTokens(tokens), Now: func() time.Time { return now },
		Hold: NewHoldView(stub.read, signer.HoldKeys, nil, nil)}
	operatorName := "operator/" + operatorAccount
	for _, row := range []struct {
		name   string
		answer holdAnswer
		phase  natsgrant.OperatorPhase
		known  bool
	}{
		{"released", rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1")), natsgrant.OperatorPhaseReleased, true},
		{"prepare", rowOf(signer.reading(t, 2, natsgrant.OperatorPhasePrepare, "h-1")), natsgrant.OperatorPhasePrepare, true},
		{"held", rowOf(signer.reading(t, 3, natsgrant.OperatorPhaseHeld, "h-1")), natsgrant.OperatorPhaseHeld, true},
		{"unknown: no row", holdAnswer{}, natsgrant.OperatorPhaseReleased, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stub.set(row.answer)
			for _, raw := range []string{"operator-token", "short-operator-token"} {
				before := stub.called()
				req := serviceRequest(raw)
				req.Received = now
				decision, err := Decide(t.Context(), deps, holdServices, req)
				require.NoError(t, err, "the operator was refused under %s", row.name)
				require.Equal(t, operatorName, decision.Name)
				require.Equal(t, noTagOperatorGrant(t, row.phase), decision.Grant, "%s's grant under %s", raw, row.name)
				require.Equal(t, 1, stub.called()-before, "the operator's decision did not read the row once")
				want := now.Add(10 * time.Minute)
				if raw == "short-operator-token" {
					want = tokens[raw].expiry
				}
				require.Equal(t, want, decision.Expires, "%s's user expires at %s", raw, decision.Expires)
			}
			sessionReq := a.request(t, "nonce")
			sessionReq.Received = now
			others := []struct {
				name string
				req  Request
				want Decision
			}{
				{"a session", sessionReq, Decision{Name: "session/ses_a", Grant: sessionAnswer(t, a), Expires: now.Add(10 * time.Minute)}},
				{"a listener", serviceRequest("listener-token"), Decision{Name: "listener/example-hub", Grant: listenerAnswer("example-hub"), Owner: natsgrant.SessionListenerOwner("example-hub"), Families: natsgrant.FamilyGrantListener, Expires: now.Add(time.Hour), Drawn: true}},
				{"the hold probe", serviceRequest("probe-token"), Decision{Name: "probe/" + probeAccount, Grant: natsgrant.HoldProbe(), Expires: now.Add(time.Hour), Drawn: true}},
			}
			for _, other := range others {
				before := stub.called()
				decision, err := Decide(t.Context(), deps, holdServices, other.req)
				require.Equal(t, 1, stub.called()-before, "%s's decision did not read the row once", other.name)
				if row.known {
					require.NoError(t, err, "%s was refused under %s", other.name, row.name)
					require.Equal(t, other.want, decision, "%s under %s", other.name, row.name)
					continue
				}
				var refused *Refusal
				require.True(t, errors.As(err, &refused), "%s was admitted while the hold was unknown: %+v", other.name, decision)
				require.Equal(t, labelHoldUnknown, refused.Label)
				require.Equal(t, "hold_unknown: the NATS writer hold cannot be read", refused.Reason)
				require.ErrorIs(t, refused.Cause, errNoHoldRow, "the reporter's line does not say why")
			}
			for _, refusedFirst := range []Request{serviceRequest("unlisted-token"), serviceRequest("other-operator-token"), {UserNkey: "UUSER", ServerID: "NSERVER", Received: now}} {
				before := stub.called()
				_, err := Decide(t.Context(), deps, holdServices, refusedFirst)
				require.Error(t, err)
				require.Zero(t, stub.called()-before, "a client refused before its grant read the hold row")
			}
			_, err := Decide(t.Context(), deps, holdServices, serviceRequest("other-operator-token"))
			var refused *Refusal
			require.True(t, errors.As(err, &refused), "the operator's account was admitted from an issuer its entry does not name")
			require.Equal(t, labelServiceNotListed, refused.Label)
		})
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestAnAdmittedUserHoldsEachSubjectOnce(t *testing.T) {
	t.Parallel()
	_, userKey := testnats.User(t)
	now := time.Now()
	user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), Request{UserNkey: userKey, Received: now}, Decision{
		Grant:   natsgrant.Permissions{Publish: []string{"b", "a", "b"}, Subscribe: []string{"c", "c"}, PublishDeny: []string{"a.x", "a.x"}, SubscribeDeny: []string{"c.x", "c.x"}},
		Expires: now.Add(time.Hour),
	}, nil, now, nil)
	require.Nil(t, refused, "%+v", refused)
	for _, list := range []jwt.StringList{user.Pub.Allow, user.Sub.Allow, user.Pub.Deny, user.Sub.Deny} {
		require.NotEmpty(t, list)
		require.Len(t, slices.Compact(slices.Sorted(slices.Values(list))), len(list), "%q", list)
	}
}
