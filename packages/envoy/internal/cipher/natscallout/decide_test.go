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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// encodeAnswer is the authorization response the server reads for req, signed by issuer: the
// verdict admit settles, placed in the global account, signed, as answer runs them, for a test
// that holds a decision and no running service.
func encodeAnswer(issuer nkeys.KeyPair, req Request, decision Decision, refusal error) (string, error) {
	user, refused := admit(config.GlobalNATSAccount, req, decision, asRefusal(refusal))
	return sign(issuer, req, user, refused)
}

// session is one session's key, the access token the broker bound to it and the broker's answer
// about that token, as the auth service's Introspect would read it.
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
	return &session{
		id: id, key: key, token: "access-token-of-" + id,
		answer: oauthwire.Introspection{
			Active: true, Session: id, Person: "person@example.com",
			ClientID: ciphertoken.ExchangeClientID, ProjectScope: ciphertoken.ProjectScopePerson,
			Thumbprint: base64.RawURLEncoding.EncodeToString(sum),
			ExpiresAt:  time.Now().Add(life).Unix(),
		},
	}
}

// jobService is the service a job's token names: the identity its job entry lists, here a pod's
// Kubernetes service account as the exchange spells its subject.
const jobService = "system:serviceaccount:example-ns:example-job"

// newJobSession is a job's session: its token names the job entry's identity as its service and
// no person, the entry's project scope and whole list - named with its one project, or public
// with the private projects its entry lists - and no OAuth scope, as the exchange mints it.
func newJobSession(t testing.TB, id string, life time.Duration, scope string, projects ...string) *session {
	t.Helper()
	s := newSession(t, id, life)
	s.answer.Person, s.answer.Service = "", jobService
	s.answer.ProjectScope, s.answer.Projects = scope, projects
	return s
}

// request is the authorization request the server sends for this session connecting with nonce:
// its token in the CONNECT's token field and its proof over nonce in the signature field, which
// nats.go base64url-encodes.
func (s *session) request(t testing.TB, nonce string) Request {
	t.Helper()
	signed, err := cipherclient.ConnectionProof(s.key, s.token, nonce)
	require.NoError(t, err)
	return Request{
		UserNkey: "UUSER", ServerID: "NSERVER", Nonce: nonce, Token: s.token,
		Sig: base64.RawURLEncoding.EncodeToString([]byte(signed)), Host: "127.0.0.1",
	}
}

// introspector answers each session's token with its answer, and every other token not live.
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

// platformToken is a service's platform identity token as the stub ServiceToken reads it: the
// account it names, the name of the issuer that signed it ("" for a Google token and for the one
// issuer of a bare BROKER_K8S_OIDC_ISSUER URL), and its life.
type platformToken struct {
	account        string
	google         bool
	issuer         string
	issued, expiry time.Time
}

// serviceTokens verifies each raw token tokens names, and refuses every other.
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
	return Request{UserNkey: "UUSER", ServerID: "NSERVER", Nonce: "nonce", User: natscred.ServiceUser, Password: raw, Host: "10.0.0.7"}
}

// stepDownRequest is serviceRequest with the CONNECT user that asks for the account's stepdown
// entry, natscred.StepDownUser, in place of natscred.ServiceUser.
func stepDownRequest(raw string) Request {
	req := serviceRequest(raw)
	req.User = natscred.StepDownUser
	return req
}

// The platform accounts this package's tests list in BROKER_NATS_SERVICES.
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

// inCluster is the Kubernetes service account whose subject is address.
func inCluster(address string) identity.Account {
	return identity.Account{Kind: kubernetes.Kind, Address: address}
}

// sessionTokenLives are two lives of a session's token, one past the ten minutes a session's user
// may live from its decision and one inside them, each with the expiry its user must have: ten
// minutes after the decision, by the broker's clock, and the token's own expiry.
var sessionTokenLives = []struct {
	name string
	life time.Duration
	want func(decided time.Time, s *session) time.Time
}{
	{"a token living 15 minutes", 15 * time.Minute, func(decided time.Time, _ *session) time.Time { return decided.Add(10 * time.Minute) }},
	{"a token living 5 minutes", 5 * time.Minute, func(_ time.Time, s *session) time.Time { return time.Unix(s.answer.ExpiresAt, 0) }},
}

// A session's live token and a proof over this connection's nonce are answered with a user of
// that session's own: its delivery channel and agent stream's control subject to subscribe, its
// reply inboxes and its frames to publish, named session/<id>. The user expires ten minutes after
// the decision, or with the token where the token lapses first.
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
				decision, err := Decide(t.Context(), deps, nil, a.request(t, "nonce-of-this-connection"))
				require.NoError(t, err)
				want, err := natsgrant.Session("ses_a")
				require.NoError(t, err)
				require.Equal(t, want, decision.Grant)
				require.Equal(t, "session/ses_a", decision.Name)
				require.Equal(t, lived.want(now, a), decision.Expires, "the user expires %s after its decision", decision.Expires.Sub(now))
				require.Contains(t, decision.Grant.Subscribe, "notifications.envoy.deliver.ses_a")
				require.NotContains(t, decision.Grant.Subscribe, "notifications.envoy.deliver.*")
			})
		}
	}
}

// A job's live token, named with its one project or public with its entry's private projects,
// beside a proof over this connection's nonce, is answered as a person's session's token is: with
// natsgrant.Session's grant of its own session, named session/<id>, expiring ten minutes after the
// decision, or with the token where the token lapses first.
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
				decision, err := Decide(t.Context(), deps, nil, job.request(t, "nonce-of-this-connection"))
				require.NoError(t, err)
				want, err := natsgrant.Session("ses_job")
				require.NoError(t, err)
				require.Equal(t, want, decision.Grant)
				require.Equal(t, "session/ses_job", decision.Name)
				require.Equal(t, lived.want(now, job), decision.Expires, "the user expires %s after its decision", decision.Expires.Sub(now))
			})
		}
	}
}

// A service's platform token, from an account the deployment lists, is answered with its kind's
// grant from natsgrant, named <kind>/<machine id or account>, expiring with the token.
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
		"dispatch-token":         {Name: "dispatch/example-dispatch", Grant: natsgrant.Dispatch("example-dispatch"), Expires: now.Add(time.Hour)},
		"listener-token":         {Name: "listener/example-hub", Grant: natsgrant.Listener("example-hub"), Expires: now.Add(time.Hour)},
		"webhook-listener-token": {Name: "webhook-listener/example-webhook", Grant: natsgrant.WebhookListener("example-webhook"), Expires: now.Add(time.Hour)},
		"daemon-token":           {Name: "daemon/" + daemonAccount, Grant: natsgrant.Daemon(), Expires: now.Add(30 * time.Minute)},
		"measure-token":          {Name: "measure/" + measureAccount, Grant: natsgrant.Measure(), Expires: now.Add(time.Hour)},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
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
		Name: "proof-frontier/" + proofFrontierAccount, Grant: grant, Expires: expiry,
	}, decision)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// The parser refuses this entry, and a programmatically assembled list must not admit it either.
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// With BROKER_NATS_STREAMS_OPERATOR_MADE on, every service's answer is what scopeGrant decides for
// its entry, less any stream create, update, delete or restore: the kind and the projects are
// scopeGrant's, read first, and natsgrant.ForCallout is applied to what it returns, never in its
// place. A daemon entry held to its projects ("-") is answered as scopeGrant answers it: refused,
// naming why, where the service reads no exchange projects, and natsgrant.WithinProjects of the
// daemon's grant less stream calls where it does; neither the narrowing nor anything before it
// refuses an entry scopeGrant admits.
func TestAServiceAnswerIsItsScopedGrantLessStreamCalls(t *testing.T) {
	t.Parallel()
	const heldDaemon = "system:serviceaccount:legion:held-daemon"
	now := time.Now()
	services := append(slices.Clone(exampleServices), config.NATSService{Kind: config.NATSDaemon, Account: inCluster(heldDaemon)})
	tokens := map[string]platformToken{
		"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"daemon-token":           {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"measure-token":          {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
		"jsread-token":           {account: jsreadAccount, issued: now, expiry: now.Add(time.Hour)},
		"held-daemon-token":      {account: heldDaemon, issued: now, expiry: now.Add(time.Hour)},
	}
	deps := Deps{ServiceToken: serviceTokens(tokens), StreamsOperatorMade: true}
	narrowed := 0
	for raw, token := range tokens {
		t.Run(raw, func(t *testing.T) {
			entry := listedEntry(t, services, token)
			scoped, scopeErr := scopeGrant(entry, serviceGrant(entry))
			decision, err := Decide(t.Context(), deps, services, serviceRequest(raw))
			if scopeErr != nil {
				require.Error(t, err, "%s was admitted where scopeGrant refuses it", entry.Name())
				require.Equal(t, scopeErr.Error(), err.Error(), "%s was refused for another reason than scopeGrant's", entry.Name())
				return
			}
			require.NoError(t, err, "%s was refused where scopeGrant admits it", entry.Name())
			require.Equal(t, natsgrant.ForCallout(scoped), decision.Grant, "%s's answer is not its scoped grant less stream calls", entry.Name())
			if !slices.Equal(scoped.Publish, decision.Grant.Publish) {
				narrowed++
			}
=======
// With BROKER_NATS_STREAMS_OPERATOR_MADE on, every service's answer is what scopeGrant decides for
// its entry, less any stream create, update, delete or restore: the kind and the projects are
// scopeGrant's, read first, and natsgrant.ForCallout is applied to what it returns, never in its
// place. The topology service's entry is the row whose scoped grant holds such calls
// (natsgrant.Topology: the create, update and restore of each declared store), since no serving
// kind's grant has held one since the cut, so its answer is the one the narrowing changes: it keeps
// its reads and its declared consumers' calls, and loses every stream write. A daemon entry held to
// its projects ("-") is answered as scopeGrant answers it: refused, naming why, where the service
// reads no exchange projects, and natsgrant.WithinProjects of the daemon's grant less stream calls
// where it does; neither the narrowing nor anything before it refuses an entry scopeGrant admits.
func TestAServiceAnswerIsItsScopedGrantLessStreamCalls(t *testing.T) {
	t.Parallel()
	const (
		heldDaemon      = "system:serviceaccount:legion:held-daemon"
		topologyAccount = "system:serviceaccount:envoy:topology"
	)
	now := time.Now()
	services := append(slices.Clone(exampleServices),
		config.NATSService{Kind: config.NATSDaemon, Account: inCluster(heldDaemon)},
		config.NATSService{Kind: config.NATSTopology, Account: inCluster(topologyAccount), AllProjects: true},
	)
	tokens := map[string]platformToken{
		"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"daemon-token":           {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"measure-token":          {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
		"jsread-token":           {account: jsreadAccount, issued: now, expiry: now.Add(time.Hour)},
		"held-daemon-token":      {account: heldDaemon, issued: now, expiry: now.Add(time.Hour)},
		"topology-token":         {account: topologyAccount, issued: now, expiry: now.Add(time.Hour)},
	}
	deps := Deps{ServiceToken: serviceTokens(tokens), StreamsOperatorMade: true}
	narrowed := 0
	for raw, token := range tokens {
		t.Run(raw, func(t *testing.T) {
			entry := listedEntry(t, services, token)
			scoped, scopeErr := scopeGrant(entry, serviceGrant(entry))
			decision, err := Decide(t.Context(), deps, services, serviceRequest(raw))
			if scopeErr != nil {
				require.Error(t, err, "%s was admitted where scopeGrant refuses it", entry.Name())
				require.Equal(t, scopeErr.Error(), err.Error(), "%s was refused for another reason than scopeGrant's", entry.Name())
				return
			}
			require.NoError(t, err, "%s was refused where scopeGrant admits it", entry.Name())
			require.Equal(t, natsgrant.ForCallout(scoped), decision.Grant, "%s's answer is not its scoped grant less stream calls", entry.Name())
			if !slices.Equal(scoped.Publish, decision.Grant.Publish) {
				narrowed++
			}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		})
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
func TestProofFrontierGuardRefusesInvalidProgrammaticScopes(t *testing.T) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// A token client keeps its grant's stream calls until the broker's
// BROKER_NATS_STREAMS_OPERATOR_MADE is on (Deps.StreamsOperatorMade). With the setting off, every
// service's answer is what scopeGrant decides for its entry, a stream create or update included,
// so a program that makes its own streams keeps the calls its start sends once it presents a token
// to a hub beside the auth service; with it on, no such answer holds a stream create, update,
// delete or restore. The services are decided as a broker whose BROKER_NATS_HOLD_READ is false
// decides them (Hold nil). The operator's answer under a held row, natsgrant.Operator(held), which
// holds ENVOY_MEASURE's create and update, is the same with the setting off and on.
//
// It fails when the narrowing runs with the setting off, when it does not run with the setting on,
// and when the setting reaches the operator's answer.
func TestATokenClientKeepsItsStreamCallsUntilTheSettingIsOn(t *testing.T) {
=======
// A token client keeps its grant's stream calls until the broker's
// BROKER_NATS_STREAMS_OPERATOR_MADE is on (Deps.StreamsOperatorMade). With the setting off, every
// service's answer is what scopeGrant decides for its entry, a stream create or update included,
// so a program that makes its own streams keeps the calls its start sends once it presents a token
// to a hub beside the auth service; with it on, no such answer holds a stream create, update,
// delete or restore. The topology service's entry is the client whose scoped grant holds such
// calls (natsgrant.Topology), since no serving kind's grant has held one since the cut: with the
// setting off it is answered them, and with it on it is not. The services are decided as a broker
// whose BROKER_NATS_HOLD_READ is false decides them (Hold nil). The operator's answer under a held
// row, natsgrant.Operator(held), which holds ENVOY_MEASURE's create and update, is the same with
// the setting off and on.
//
// It fails when the narrowing runs with the setting off, when it does not run with the setting on,
// and when the setting reaches the operator's answer.
func TestATokenClientKeepsItsStreamCallsUntilTheSettingIsOn(t *testing.T) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	t.Parallel()
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	now := time.Now()
	tokens := map[string]platformToken{
		"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"daemon-token":           {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"measure-token":          {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
		"jsread-token":           {account: jsreadAccount, issued: now, expiry: now.Add(time.Hour)},
	}
	// scoped is each client's grant as scopeGrant decides it for the entry listing its account.
	scoped := map[string]natsgrant.Permissions{}
	withStreamCalls := 0
	for raw, token := range tokens {
		entry := listedEntry(t, exampleServices, token)
		grant, err := scopeGrant(entry, serviceGrant(entry))
		require.NoError(t, err, "scopeGrant refused %s", entry.Name())
		scoped[raw] = grant
		if len(streamWriters(grant)) > 0 {
			withStreamCalls++
		}
	}
	require.Positive(t, withStreamCalls, "no client's scoped grant holds a stream call, so the rows below read nothing the setting changes")
	operatorTokens := serviceTokens(map[string]platformToken{
		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(10 * time.Minute)},
	})
	signer := newHoldSigner(t)
	held := &holdStub{}
	held.set(rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseHeld, "h-1")))
	for _, setting := range []struct {
		name string
		on   bool
	}{{"the setting off", false}, {"the setting on", true}} {
		t.Run(setting.name, func(t *testing.T) {
			deps := Deps{ServiceToken: serviceTokens(tokens), StreamsOperatorMade: setting.on}
			for raw, grant := range scoped {
				decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest(raw))
				require.NoError(t, err, "%s was refused", raw)
				if setting.on {
					require.Empty(t, streamWriters(decision.Grant), "%s's answer with the setting on holds a stream call", decision.Name)
					continue
				}
				require.Equal(t, grant, decision.Grant, "%s's answer with the setting off is not its scoped grant, stream calls included", decision.Name)
=======
	const topologyAccount = "system:serviceaccount:envoy:topology"
	now := time.Now()
	services := append(slices.Clone(exampleServices),
		config.NATSService{Kind: config.NATSTopology, Account: inCluster(topologyAccount), AllProjects: true},
	)
	tokens := map[string]platformToken{
		"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"daemon-token":           {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)},
		"measure-token":          {account: measureAccount, google: true, issued: now, expiry: now.Add(time.Hour)},
		"jsread-token":           {account: jsreadAccount, issued: now, expiry: now.Add(time.Hour)},
		"topology-token":         {account: topologyAccount, issued: now, expiry: now.Add(time.Hour)},
	}
	// scoped is each client's grant as scopeGrant decides it for the entry listing its account.
	scoped := map[string]natsgrant.Permissions{}
	withStreamCalls := 0
	for raw, token := range tokens {
		entry := listedEntry(t, services, token)
		grant, err := scopeGrant(entry, serviceGrant(entry))
		require.NoError(t, err, "scopeGrant refused %s", entry.Name())
		scoped[raw] = grant
		if len(streamWriters(grant)) > 0 {
			withStreamCalls++
		}
	}
	require.Positive(t, withStreamCalls, "no client's scoped grant holds a stream call, so the rows below read nothing the setting changes")
	operatorTokens := serviceTokens(map[string]platformToken{
		"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(10 * time.Minute)},
	})
	signer := newHoldSigner(t)
	held := &holdStub{}
	held.set(rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseHeld, "h-1")))
	for _, setting := range []struct {
		name string
		on   bool
	}{{"the setting off", false}, {"the setting on", true}} {
		t.Run(setting.name, func(t *testing.T) {
			deps := Deps{ServiceToken: serviceTokens(tokens), StreamsOperatorMade: setting.on}
			for raw, grant := range scoped {
				decision, err := Decide(t.Context(), deps, services, serviceRequest(raw))
				require.NoError(t, err, "%s was refused", raw)
				if setting.on {
					require.Empty(t, streamWriters(decision.Grant), "%s's answer with the setting on holds a stream call", decision.Name)
					continue
				}
				require.Equal(t, grant, decision.Grant, "%s's answer with the setting off is not its scoped grant, stream calls included", decision.Name)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			}
			grant, err := scopeGrant(entry, serviceGrant(entry))
			require.NoError(t, err)
			require.Equal(t, natsgrant.Permissions{}, grant)
			refusal := guard(grant)
			require.NotNil(t, refusal)
			require.Equal(t, labelOpenDirection, refusal.Label)
		})
	}
}

// The JetStream reader's platform token, from an account a jsread entry lists, is answered with
// natsgrant.JSRead, named jsread/<account>, expiring with the token. A deployment lists one jsread
// entry for each account its Legion pods run under, so beside exampleServices' own, two more, a
// Kubernetes account and a Google one, are each answered the same grant under their own name.
func TestAJSReadTokenGetsTheJSReadGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const (
		second = "system:serviceaccount:example-other-ns:example-jsread"
		// googleJSRead is the Google account of a second reader; the name google is the provider
		// package's here.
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
		"jsread-token":        {Name: "jsread/" + jsreadAccount, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour)},
		"second-jsread-token": {Name: "jsread/" + second, Grant: natsgrant.JSRead(), Expires: now.Add(30 * time.Minute)},
		"google-jsread-token": {Name: "jsread/" + googleJSRead, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour)},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, services, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

// The leader step-down service's platform token, from an account a stepdown entry lists, sent
// with the CONNECT user stepdown (natscred.StepDownUser), the one user that asks for a stepdown
// entry, is answered with natsgrant.StepDown, named stepdown/<account>, expiring with the token. A
// deployment may list more than one stepdown entry, each its own account, so beside
// exampleServices' own, two more, a Kubernetes account and a Google one, are each answered the
// same grant under their own name.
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
		"stepdown-token":        {Name: "stepdown/" + stepdownAccount, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour)},
		"second-stepdown-token": {Name: "stepdown/" + second, Grant: natsgrant.StepDown(), Expires: now.Add(30 * time.Minute)},
		"google-stepdown-token": {Name: "stepdown/" + googleAccount, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour)},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, services, stepDownRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

// The OSS Verify find-index runner's platform token, from the account its ossv-find entry lists,
// is answered with natsgrant.OSSVFind, named ossv-find/<account>, and the token of the Job that
// makes the runner's durable, from the account its ossv-find-consumers entry lists, with
// natsgrant.OSSVFindConsumers, named ossv-find-consumers/<account>, each sent with the CONNECT
// user service (natscred.ServiceUser) and each expiring with its token.
func TestAnOSSVFindTokenGetsItsKindsGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"ossv-find-token":           {account: ossvFindAccount, issued: now, expiry: now.Add(time.Hour)},
		"ossv-find-consumers-token": {account: ossvFindConsumersAccount, issued: now, expiry: now.Add(30 * time.Minute)},
	})}
	for raw, want := range map[string]Decision{
		"ossv-find-token":           {Name: "ossv-find/" + ossvFindAccount, Grant: natsgrant.OSSVFind(), Expires: now.Add(time.Hour)},
		"ossv-find-consumers-token": {Name: "ossv-find-consumers/" + ossvFindConsumersAccount, Grant: natsgrant.OSSVFindConsumers(), Expires: now.Add(30 * time.Minute)},
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

// The topology service's platform token, from the account its topology entry lists, sent with the
// CONNECT user service (natscred.ServiceUser), is answered with exactly natsgrant.Topology(),
// named topology/<account>, expiring with its token. The entry is listed beside exampleServices'
// own, as config.ParseNATSServices reads topology/-/*=<account>: no machine id, every project.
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
	require.Equal(t, Decision{Name: "topology/" + topologyAccount, Grant: natsgrant.Topology(), Expires: now.Add(50 * time.Minute)}, decision)
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
	require.Equal(t, Decision{Name: "consumer-drill/" + account, Grant: natsgrant.ConsumerDrill(), Expires: expires}, decision)
}

||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
// The backup service's platform token, from the account its backup entry lists, sent with the
// CONNECT user service (natscred.ServiceUser), is answered with exactly natsgrant.Backup(), named
// backup/<account>, expiring with its token. The entry is listed beside exampleServices' own, as
// config.ParseNATSServices reads backup/-/*=<account>: no machine id, every project. A broker
// whose BROKER_NATS_STREAMS_OPERATOR_MADE is true answers the same grant, since it holds no stream
// create, update, delete or restore for natsgrant.ForCallout to remove.
func TestTheBackupKindIsAnsweredWithTheBackupGrant(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const backupAccount = "system:serviceaccount:envoy:envoy-store-backup"
	services := append(slices.Clone(exampleServices),
		config.NATSService{Kind: config.NATSBackup, Account: inCluster(backupAccount), AllProjects: true},
	)
	tokens := serviceTokens(map[string]platformToken{
		"backup-token": {account: backupAccount, issued: now, expiry: now.Add(40 * time.Minute)},
	})
	want := Decision{Name: "backup/" + backupAccount, Grant: natsgrant.Backup(), Expires: now.Add(40 * time.Minute)}
	for _, operatorMade := range []bool{false, true} {
		t.Run(fmt.Sprintf("streams operator made %t", operatorMade), func(t *testing.T) {
			deps := Deps{ServiceToken: tokens, StreamsOperatorMade: operatorMade}
			decision, err := Decide(t.Context(), deps, services, serviceRequest("backup-token"))
			require.NoError(t, err)
			require.Equal(t, want, decision)
		})
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// One account named in a jsread entry and in a stepdown entry, as the deployment names each
// account its Legion pods run under, is answered by the CONNECT user its connection sends, one
// entry's grant on each connection: the user stepdown with natsgrant.StepDown as
// stepdown/<account>, and the user service with natsgrant.JSRead as jsread/<account>. Each is
// decided under both orders of the two entries, the stepdown entry first and the jsread entry
// first, so an answer from the account's first entry fails one order or the other. An account
// whose one entry is a jsread entry refuses the user stepdown, and one whose one entry is a
// stepdown entry refuses the user service, each service_not_listed: the user service never reaches
// a stepdown entry, and the user stepdown reaches no other.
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
			require.Equal(t, Decision{Name: "stepdown/" + both, Grant: natsgrant.StepDown(), Expires: now.Add(time.Hour)}, decision, "the user stepdown")
			decision, err = Decide(t.Context(), deps, services, serviceRequest("both-token"))
			require.NoError(t, err, "the user service was refused")
			require.Equal(t, Decision{Name: "jsread/" + both, Grant: natsgrant.JSRead(), Expires: now.Add(time.Hour)}, decision, "the user service")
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The lane deny reaches the services the auth service admits: a listener's grant denies a publish
// on Dispatch's lane, on GitHub's lane and on the CI lane, the webhook listener's, the listener
// that receives GitHub's webhook, denies Dispatch's lane alone, and Dispatch's denies GitHub's lane
// and the listener's resume lane, keeping the CI lane open (natsgrant.Dispatch says why). The deny
// is in the grant's PublishDeny, which the answer's user carries
// (TestADenyEntryIsEncodedAndEnforced). An edge listener's grant denies all three lanes, as a
// listener's does (TestTheAuthServiceAnswersTheEdgeItsGrant).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// The lane deny reaches the services the auth service admits (check l5 of dispatch://INFRA-3589):
// a listener's grant denies a publish on Dispatch's lane and on GitHub's lane, the webhook
// listener's, the listener that receives GitHub's webhook, denies Dispatch's lane alone, and
// Dispatch's denies GitHub's lane and the listener's resume lane. The deny is in the grant's
// PublishDeny, which the answer's user carries (TestADenyEntryIsEncodedAndEnforced). An edge
// listener's grant denies both lanes, as a listener's does
// (TestTheAuthServiceAnswersTheEdgeItsGrant).
=======
// storeServiceDeny lists the reserved protocol lanes independently of the production grant.
var storeServiceDeny = []string{
	"notifications.envoy.fanout.owner.>",
	"notifications.envoy.context.>",
	"notifications.envoy.authority.>",
	"notifications.envoy.deadletter.>",
	"notifications.envoy.writer.>",
	"notifications.envoy.retire.*",
	"notifications.envoy.agentinput.cut",
}

// catchupDelete is the delete of the catch-up service's durable on the notification stream, by its
// exact name, which every grant's publish deny begins with.
const catchupDelete = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-retirements"

// The auth service carries every grant's deny of the catch-up service's durable's delete, every
// store-service deny and the CI publish deny into its service grants. A listener also denies
// Dispatch's and GitHub's lanes; each publisher removes only its own lane, and Dispatch
// additionally denies the listener's resume lane. The answer's user carries PublishDeny
// (TestADenyEntryIsEncodedAndEnforced). Edge listeners keep the listener's whole deny.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestAServiceKindsGrantDeniesTheLanesItDoesNotPublish(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
		"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
		"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
	})}
	for raw, deny := range map[string][]string{
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		"listener-token":         {"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"},
		"webhook-listener-token": {"notifications.dispatch.>"},
		"dispatch-token":         {"notifications.github.>", "notifications.envoy.resume.>"},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		"listener-token":         {"notifications.dispatch.>", "notifications.github.>"},
		"webhook-listener-token": {"notifications.dispatch.>"},
		"dispatch-token":         {"notifications.github.>", "notifications.envoy.resume.>"},
=======
		"listener-token":         slices.Concat([]string{catchupDelete, "notifications.dispatch.>", "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>"}),
		"webhook-listener-token": slices.Concat([]string{catchupDelete, "notifications.dispatch.>"}, storeServiceDeny, []string{"notifications.ci.>"}),
		"dispatch-token":         slices.Concat([]string{catchupDelete, "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>", "notifications.envoy.resume.>"}),
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	} {
		t.Run(raw, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, exampleServices, serviceRequest(raw))
			require.NoError(t, err)
			require.Equal(t, deny, decision.Grant.PublishDeny)
			require.Contains(t, decision.Grant.Publish, "notifications.>")
		})
	}
}

// At the auth service, a listener whose machine id is a
// fully qualified host name is listed under that id, as the listener starts with it
// (bus.CheckListenerMachineID), and the grant the service answers it with names the durable and
// the queue group the listener creates, each with its dots escaped into one subject token
// (bus.ListenerDurable, bus.ListenerQueue). cmd/listener's test of this name runs that listener.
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

// An edge listener's entry, read as BROKER_NATS_SERVICES writes it, is answered with the edge's
// grant for its machine id and the projects the entry lists (natsgrant.Edge), named for its
// machine id and expiring with its token, and that grant passes the guard every answer passes. The
// grant publishes the role subjects of those projects and no other project's: an entry of two
// projects publishes both, an entry of one the one. It is not the listener's grant, which
// publishes every notification topic. It denies Dispatch's lane, GitHub's lane and the CI lane,
// as the listener's grant does.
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
			require.Equal(t, Decision{Name: "edge-listener/edge-a", Grant: want, Expires: now.Add(time.Hour)}, decision)
			for _, project := range test.projects {
				require.Contains(t, decision.Grant.Publish, "notifications.role."+project+".>")
				require.Contains(t, decision.Grant.Publish, "notifications.envoy.exceptions.notifications.role."+project+".>")
			}
			require.NotContains(t, decision.Grant.Publish, "notifications.role.INFRA.>")
			require.NotEqual(t, natsgrant.Listener("edge-a"), decision.Grant)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}, decision.Grant.PublishDeny)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>"}, decision.Grant.PublishDeny)
=======
			require.Equal(t, slices.Concat([]string{catchupDelete, "notifications.dispatch.>", "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>"}), decision.Grant.PublishDeny)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			require.Nil(t, guard(decision.Grant))
		})
	}
}

// At the auth service, for an edge listener: an edge
// listener whose machine id is a fully qualified host name is listed under that id, and the grant
// the service answers it with spells the id as the listener does (bus.ListenerSpelling), each dot
// as %2E: in its inbox prefix and its receipt family (natsgrant.EdgeInboxPrefix,
// natsgrant.EdgeRelayReplyPrefix) and in its durable (bus.ListenerDurable). So each is one subject
// token. cmd/listener's TestADottedEdgeMachineIDStartsUnderItsSpelledPrefix checks that the edge
// start names its inboxes under the same prefix.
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
	}, grant.Subscribe)
	durable := bus.ListenerDurable(machineID)
	require.Equal(t, "listener-host%2Eexample%2Einternal", durable)
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+durable)
	require.Contains(t, grant.Publish, "$JS.ACK.ENVOY_NOTIFICATIONS."+durable+".>")
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}, grant.PublishDeny)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>"}, grant.PublishDeny)
=======
	require.Equal(t, slices.Concat([]string{catchupDelete, "notifications.dispatch.>", "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>"}), grant.PublishDeny)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	require.Nil(t, guard(grant))
}

// An edge listener's entry whose projects natsgrant.Edge refuses - one config.ParseNATSServices would not
// have read, a wildcard among them - is answered with no grant, which the guard refuses as an open
// direction, and never with a grant built of that list.
func TestAnEdgeEntryWhoseProjectsEdgeRefusesGetsNoGrant(t *testing.T) {
	t.Parallel()
	grant := serviceGrant(config.NATSService{Kind: config.NATSEdgeListener, MachineID: "edge-a", Account: inCluster(edgeAccount), Projects: []string{"*"}})
	require.Equal(t, natsgrant.Permissions{}, grant)
	refused := guard(grant)
	require.NotNil(t, refused)
	require.Equal(t, labelOpenDirection, refused.Label)
}

// Every refusal is one line naming why, carries nothing of the credential, and is counted under
// its own fixed label, the decision counter's reason. A row whose ctx is set decides under that
// context instead of the test's: a spent one is a decision past its budget.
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
	// A live token the broker issued to a client other than the exchange every session's token
	// comes from is no session's credential (ciphertoken.SessionCaller).
	foreign := newSession(t, "ses_foreign", 15*time.Minute)
	foreign.answer.ClientID = "some-other-client"
	unbounded := newSession(t, "ses_unbounded", 15*time.Minute)
	unbounded.answer.ExpiresAt = 0
	// A read-only token, the one Dispatch alone serves (ciphertoken.Options.ServesReadOnly), is no
	// session's credential to the auth service, which reads every answer with that switch off
	// (ciphertoken.SessionCaller): the project scope none beside the one scope read, a service,
	// and no person and no project.
	readOnly := newSession(t, "ses_reader", 15*time.Minute)
	readOnly.answer.Person, readOnly.answer.Service = "", "example-reader"
	readOnly.answer.ProjectScope, readOnly.answer.Scope = ciphertoken.ProjectScopeNone, ciphertoken.ScopeRead
	// The broker's introspection answers a live token whose person Dispatch holds Held, with no
	// error (oauth.Provider.IntrospectAs); one whose not-held answer has a deadline names it in
	// NotHeldUntil; and a gate that cannot tell is *oauth.HoldUncheckableError, with no answer.
	held := newSession(t, "ses_held", 15*time.Minute)
	held.answer.Held = true
	lapsed := newSession(t, "ses_lapsed", 15*time.Minute)
	lapsed.answer.NotHeldUntil = now.Add(-time.Second).Unix()
	// A public token is a job's, which names a service and no person: one beside a person, which
	// no entry that names a person mints, is no session's credential (ciphertoken.SessionCaller).
	publicForPerson := newJobSession(t, "ses_public_person", 15*time.Minute, ciphertoken.ProjectScopePublic, "PRIVA")
	publicForPerson.answer.Person = "person@example.com"
	// A token narrowed to reading is read-only too, whatever project scope it narrows, so each
	// answer of the golden file the broker's own test holds its narrowed answers to is no
	// session's credential to the auth service either: each is a session of its own, presenting
	// its token with a sound proof.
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
	introspected := append([]*session{a, expired, dotted, foreign, unbounded, readOnly, publicForPerson, held, lapsed}, narrowed...)
	deps := Deps{Introspect: introspector(introspected...), ServiceToken: serviceTokens(tokens)}
	unreachable := Deps{Introspect: func(context.Context, string) (oauthwire.Introspection, error) {
		return oauthwire.Introspection{}, errors.New("dial tcp: connection refused")
	}}
	uncheckable := Deps{Introspect: func(context.Context, string) (oauthwire.Introspection, error) {
		return oauthwire.Introspection{}, &oauth.HoldUncheckableError{Verdict: hold.Verdict{Kind: hold.BrokerRefused, Person: "person@example.com",
			Err: fmt.Errorf("hold: Dispatch refused the broker's account: %w", dispatchread.ErrBrokerRefused)}}
	}}
	// cancelled is what each of the broker's calls answers once the decision's context ends.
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
		{"no credential", deps, nil, Request{UserNkey: "UUSER", ServerID: "NSERVER"}, labelNoCredential, "no credential this hub admits"},
		{"a user and no password", deps, nil, Request{UserNkey: "UUSER", User: natscred.ServiceUser}, labelNoCredential, "no credential this hub admits"},
		{"the step-down user and no password", deps, nil, Request{UserNkey: "UUSER", User: natscred.StepDownUser}, labelNoCredential, "no credential this hub admits"},
		{"a token and no proof", deps, nil, Request{UserNkey: "UUSER", Token: a.token}, labelNoCredential, "no credential this hub admits"},
		{"a token that is not live", deps, nil, expired.request(t, "nonce"), labelTokenNotLive, "token not live"},
		{"a proof of another key", deps, nil, otherKey.request(t, "nonce"), labelKeyMismatch, "key mismatch"},
		{"a live token that is no session's credential", deps, nil, foreign.request(t, "nonce"), labelNotASession, "token is no session's credential"},
		{"a read-only token", deps, nil, readOnly.request(t, "nonce"), labelNotASession, "token is no session's credential"},
		{"a public token beside a person", deps, nil, publicForPerson.request(t, "nonce"), labelNotASession, "token is no session's credential"},
		{"a proof that is no base64url", deps, nil, badSig, labelProofInvalid, "proof invalid: jws"},
		{"a token that names no expiry", deps, nil, unbounded.request(t, "nonce"), labelNoExpiry, "token names no expiry"},
		{"a session id that is not one subject token", deps, nil, dotted.request(t, "nonce"), labelBadSessionID, "session id is not one subject token"},
		{"a broker that does not answer", unreachable, nil, a.request(t, "nonce"), labelBrokerUnreachable, "broker unreachable"},
		{"a token whose person's hold cannot be read", uncheckable, nil, a.request(t, "nonce"), labelHoldUncheckable, "hold unchecked: whether Dispatch holds the token's person cannot be read"},
		{"a token whose person Dispatch holds", deps, nil, held.request(t, "nonce"), labelMembershipHeld, "membership held: Dispatch holds the token's person"},
		{"a token whose person's not-held answer has passed its deadline", deps, nil, lapsed.request(t, "nonce"), labelDeadlinePassed, "hold unchecked: Dispatch's answer that the token's person is not held has passed its deadline"},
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

// A session whose person Dispatch does not hold is admitted, and its user expires no later than
// the deadline of Dispatch's answer that the person is not held (the introspection's
// not_held_until), which an IAP deployment's Dispatch puts on every such answer: a connection
// admitted before the deadline must not outlive it, as the airlock cuts a call it carries then. A
// deadline after the token's expiry changes nothing, and an answer naming none expires with the
// token. In the first three rows the token lives 8 minutes, inside the ten minutes a session's user
// lives at most, so the token and the deadline decide; in the last, the token and the deadline both
// pass ten minutes, so the ten minutes decide. The decider's clock is the broker's: Dispatch's
// unavailable answer, whose deadline is its own as_of, never reaches it as a not-held answer
// (hold.Gate.Decide answers it uncheckable).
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
		"a deadline after the token's expiry": {8 * time.Minute, now.Add(24 * time.Hour).Unix(), func(s *session) time.Time { return time.Unix(s.answer.ExpiresAt, 0) }},
		// An IAP deployment's answer: a deadline a day out (the last Directory answer plus 24
		// hours) beside a token of an hour, so ten minutes from the decision decide.
		"a deadline and a token both past ten minutes": {time.Hour, now.Add(24 * time.Hour).Unix(), func(*session) time.Time { return now.Add(10 * time.Minute) }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSession(t, "ses_served", row.life)
			s.answer.NotHeldUntil = row.notHeldUntil
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return now }}, nil, s.request(t, "nonce"))
			require.NoError(t, err)
			require.Equal(t, "session/ses_served", decision.Name)
			require.Equal(t, row.want(s), decision.Expires)
		})
	}
}

// An error of the service's own, one that is no *Refusal, is refused as the service's failure,
// under its own label, and its text is the log line's cause, never the answer's reason: such an
// error can name the broker's own addresses. A *Refusal is answered as it is.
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

// The user the service answers with expires when the credential it was issued for does, read
// from the encoded answer the server decodes: a session's token's expiry and a service's
// platform token's.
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
	tokens := map[string]platformToken{"daemon-token": {account: daemonAccount, issued: now, expiry: now.Add(40 * time.Minute)}}
	deps := Deps{Introspect: introspector(a), ServiceToken: serviceTokens(tokens)}
	for name, row := range map[string]struct {
		req    Request
		expiry int64
	}{
		"session": {a.request(t, "nonce"), a.answer.ExpiresAt},
		"service": {serviceRequest("daemon-token"), now.Add(40 * time.Minute).Unix()},
	} {
		t.Run(name, func(t *testing.T) {
			row.req.UserNkey, row.req.ServerID = userKey, serverID
			decision, err := Decide(t.Context(), deps, exampleServices, row.req)
			require.NoError(t, err)
			encoded, err := encodeAnswer(issuer, row.req, decision, nil)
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

// A proof signs the nonce of the connection it was made for, so one captured from that
// connection's CONNECT and presented on another, which the server sends another nonce, is
// refused: the replay store the HTTP check keeps is not needed here.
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

// Every answer passes the guard in admit, whatever decided it: a grant naming a system subject is
// answered with a refusal and no user. The server takes from a callout client only the
// authorization subject and its replies (TestASessionCannotSubscribeTheAuthSubject), and nats-server
// before 2.15.3 only the publish of the first, so a grant naming one would hand a connection the
// other system subjects it names. The control row is the same grant without the system subject,
// admitted, so the refusal is the subject's.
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
		// nats-server reads the entry as > in the auth service's queue group, splitting at the tab
		// (strings.Fields, server/client.go splitSubjectQueue).
		{"every subject in the auth service's queue group, after a tab", []string{"_INBOX.>", ">\tenvoy-auth"}, "grant names a system subject: >\tenvoy-auth"},
		{"control: the same grant without one", []string{"_INBOX.>"}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: row.subscribe}
			encoded, err := encodeAnswer(issuer, Request{UserNkey: userKey, ServerID: "NSERVER"},
				Decision{Name: "session/ses_a", Grant: grant, Expires: time.Now().Add(time.Hour)}, nil)
			require.NoError(t, err)
			response, err := jwt.DecodeAuthorizationResponseClaims(encoded)
			require.NoError(t, err)
			require.Equal(t, row.refusal, response.Error)
			_, refused := admit(config.GlobalNATSAccount, Request{UserNkey: userKey}, Decision{Grant: grant}, nil)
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

// The deployment's operator identity and the writer hold's probe, as BROKER_NATS_SERVICES lists
// them (config.ParseNATSServices), beside exampleServices.
const (
	operatorAccount = "system:serviceaccount:envoy-operator:envoy-operator"
	probeAccount    = "system:serviceaccount:envoy-operator:envoy-hold-probe"
)

var (
	operatorEntry = config.NATSService{Kind: config.NATSOperator, Account: inCluster(operatorAccount), AllProjects: true}
	probeEntry    = config.NATSService{Kind: config.NATSProbe, Account: inCluster(probeAccount), AllProjects: true}
	// holdServices are exampleServices with the operator and the probe listed.
	holdServices = append(append([]config.NATSService{}, exampleServices...), operatorEntry, probeEntry)
)

// The operator entry is answered with natsgrant.Operator of the hold row's phase while the row is
// known, and with released's while it is unknown, so the hold never refuses it; its user expires
// with its token or 10 minutes after the decision, whichever is first, in every phase. Every other
// client a decision admits - a session, a listed service, the hold's probe - is refused
// hold_unknown while the row is unknown, naming nothing but that, and is decided as before while it
// is known, held included (refusing them under held is a later task's). A decision reads the row
// once, and only for a client it would otherwise admit: a client with no credential, an unlisted
// one, and the operator's account's token from an issuer its entry does not name, which is another
// ServiceAccount and refused as unlisted, cost the broker's Postgres nothing.
//
// It fails when the operator is refused for the hold (the unknown row's operator line), when a
// client other than the operator is admitted while the row is unknown, when the operator's user
// outlives 10 minutes, or when the operator's account is admitted from another issuer.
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
		// phase is the operator's grant's phase; known is whether every other client is admitted.
		phase natsgrant.OperatorPhase
		known bool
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
				decision, err := Decide(t.Context(), deps, holdServices, serviceRequest(raw))
				require.NoError(t, err, "the operator was refused under %s", row.name)
				require.Equal(t, operatorName, decision.Name)
				require.Equal(t, natsgrant.Operator(row.phase), decision.Grant, "%s's grant under %s", raw, row.name)
				require.Equal(t, 1, stub.called()-before, "the operator's decision did not read the row once")
				want := now.Add(10 * time.Minute)
				if raw == "short-operator-token" {
					want = tokens[raw].expiry
				}
				require.Equal(t, want, decision.Expires, "%s's user expires at %s", raw, decision.Expires)
			}
			others := []struct {
				name string
				req  Request
				want Decision
			}{
				{"a session", a.request(t, "nonce"), Decision{Name: "session/ses_a", Grant: must(natsgrant.Session("ses_a")), Expires: now.Add(10 * time.Minute)}},
				{"a listener", serviceRequest("listener-token"), Decision{Name: "listener/example-hub", Grant: natsgrant.Listener("example-hub"), Expires: now.Add(time.Hour)}},
				{"the hold probe", serviceRequest("probe-token"), Decision{Name: "probe/" + probeAccount, Grant: natsgrant.HoldProbe(), Expires: now.Add(time.Hour)}},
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
			for _, refusedFirst := range []Request{serviceRequest("unlisted-token"), serviceRequest("other-operator-token"), {UserNkey: "UUSER", ServerID: "NSERVER"}} {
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

// must is value, failing the calling test's process on err: a grant a literal session id builds.
func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}
