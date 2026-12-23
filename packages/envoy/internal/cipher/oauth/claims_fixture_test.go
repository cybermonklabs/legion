package oauth

import (
	"context"
	"net/url"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
)

// The listed identities and the subject tokens decide is asked to decide on here. The account
// entry fixes no session, so the request names one, and the pod token carries the audience the
// configured issuer accepts and the pod binding the kubernetes provider requires. The read entry
// fixes the very session every request here names, so the one request form serves its pod too.
const (
	claimsPodAccount   = "system:serviceaccount:example-ns:example-worker"
	claimsReadAccount  = "system:serviceaccount:example-ns:example-reader"
	claimsReadService  = "example-reader"
	claimsPodUID       = "11111111-2222-3333-4444-555555555555"
	claimsPerson       = "ada@example.com"
	claimsProject      = "ACME"
	claimsSessionName  = "claims-fixture"
	claimsIssuer       = "https://kubernetes.example/cluster"
	claimsAudience     = "https://broker.example"
	claimsCredentialID = "machine-credential-1"
	// The Google half: the issuer a machine's identity token comes from, the audience it must
	// carry, and the account an entry lists for a fleet that names no person.
	claimsGoogleIssuer   = "https://accounts.google.example"
	claimsGoogleAudience = "https://broker.example/machines"
	claimsGoogleAccount  = "example-fleet@example-project.iam.gserviceaccount.com"
	claimsGoogleService  = "example-fleet"
	// The person half: the audience the device-flow client's ID token carries and the Workspace
	// domain a signing-in person must belong to.
	claimsDeviceAudience = "https://broker.example/signin"
	claimsSignInDomain   = "example.com"
	// The result entry's half: the issuer a workflow run's token comes from, the audience it must
	// carry, the repository and workflow the entry lists, the trusted workflow ref, its caller,
	// and the branch the run tests.
	claimsGitHubIssuer       = "https://token.actions.example"
	claimsGitHubAudience     = "https://broker.example/ci"
	claimsRepository         = "example-org/example-repo"
	claimsResultsWorkflow    = ".github/workflows/ci-results.yaml"
	claimsResultsWorkflowRef = "refs/heads/main"
	claimsResultsCaller      = ".github/workflows/ci.yaml"
	claimsResultsBranchRef   = "refs/heads/topic"
	// claimsIntrospector is the listed caller the read entry's tokens are bound to.
	claimsIntrospector = "system:serviceaccount:example-ns:example-dispatch"
	// claimsPersonPodAccount is a role namespace's shared account, which no entry lists and the
	// decision of whom a person's pod acts for (claimsPersonPods) calls a person's pod's.
	claimsPersonPodAccount = "system:serviceaccount:engineering:agent-session"
)

// claimsSubject is one kind of subject token decide decides on, with its actor token where the kind
// takes one.
type claimsSubject struct {
	tokenType    string
	token, actor map[string]any
	// session is the session name the request names: claimsSessionName where it is empty, but for
	// the run of the result entry's workflow, whose entry fixes the session it writes under and
	// refuses another.
	session string
	// requested is the token type the request asks for: none, which is an access token, but for
	// that run, which is granted the proxy placeholder alone; its grant carries the claims a
	// results token minted from it carries.
	requested string
	// cut, when set, makes the trade one that asks for read with that cut.
	cut string
}

// claimsDecider is a provider whose exchange decides each kind of subject token, and one subject
// token of each kind it accepts: a pod's, whose entry gives the named project scope, a read
// account's pod, whose read entry gives the none scope and is bound to claimsIntrospector, a
// person's pod, which claimsPersonPods says acts for claimsPerson, the run of a result entry's
// workflow, whose entry gives the results scope and which asks for the proxy placeholder, a
// machine access token's, whose scope is the person's, the same token traded for read at a cut, a
// machine's Google identity token, whose entry names a service, and a person's own, with the
// machine's as the actor.
func claimsDecider(t *testing.T) (*Provider, []claimsSubject) {
	t.Helper()
	// The keys are never read: decide verifies no signature. It checks a token's audience against
	// the configured issuer's (audience, hasAudience), and the library, which is what resolves a
	// token's key, is not in this call at all.
	unread := oidc.NewKeysAt("https://keys.example/unread")
	cluster := []oidc.NamedIssuer{{URL: claimsIssuer}}
	pods, err := kubernetes.New(kubernetes.Config{
		Issuers: cluster, ExchangeIssuers: cluster, ExchangeAudience: claimsAudience,
		Accounts:   []kubernetes.AccountEntry{{Account: claimsPodAccount, Project: claimsProject, Person: claimsPerson}},
		Reads:      []kubernetes.ReadEntry{{Account: claimsReadAccount, Service: claimsReadService, Session: claimsSessionName}},
		PersonPods: claimsPersonPods{},
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	// The person's own token is checked against Google's issuer too, under the device-flow
	// client's audience; the actor token below is the machine's, under Google's own.
	machines, err := google.New(google.Config{
		Issuer: claimsGoogleIssuer, Keys: unread, Audience: claimsGoogleAudience, PersonAudience: claimsDeviceAudience,
		SignInDomain: claimsSignInDomain, Machines: []google.GoogleEntry{{Account: claimsGoogleAccount, Service: claimsGoogleService}},
	})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	// The result entry's workflow, whose runs write that project's results and nothing else.
	runs, err := github.New(github.Config{
		Issuer: claimsGitHubIssuer, Keys: unread, Audience: claimsGitHubAudience,
		Results: []github.ResultEntry{{
			Repository:  claimsRepository,
			Workflow:    claimsResultsWorkflow,
			WorkflowRef: claimsResultsWorkflowRef,
			RefPattern:  "refs/heads/*",
			Project:     claimsProject,
			Person:      claimsPerson,
		}},
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods, runs, machines}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	provider := &Provider{exchange: ExchangeConfig{Registry: registry, Introspectors: map[identity.Account][]identity.Account{
		{Kind: kubernetes.Kind, Address: claimsReadAccount}: {{Kind: kubernetes.Kind, Address: claimsIntrospector}},
	}}}
	return provider, []claimsSubject{{
		tokenType: oauthwire.SubjectTokenTypeKubernetes,
		token: map[string]any{
			"sub":           claimsPodAccount,
			"aud":           claimsAudience,
			"kubernetes.io": map[string]any{"pod": map[string]any{"uid": claimsPodUID}},
		},
	}, {
		tokenType: oauthwire.SubjectTokenTypeKubernetes,
		token: map[string]any{
			"sub":           claimsReadAccount,
			"aud":           claimsAudience,
			"kubernetes.io": map[string]any{"pod": map[string]any{"uid": claimsPodUID}},
		},
	}, {
		tokenType: oauthwire.SubjectTokenTypeKubernetes,
		token: map[string]any{
			"sub":           claimsPersonPodAccount,
			"aud":           claimsAudience,
			"kubernetes.io": map[string]any{"pod": map[string]any{"uid": claimsPodUID}},
		},
	}, {
		tokenType: oauthwire.SubjectTokenTypeGitHub,
		session:   github.ResultSession(claimsRepository, claimsResultsWorkflow),
		requested: oauthwire.TokenTypeProxyPlaceholder,
		token: map[string]any{
			"aud":                claimsGitHubAudience,
			"repository":         claimsRepository,
			"workflow_ref":       claimsRepository + "/" + claimsResultsCaller + "@" + claimsResultsBranchRef,
			"job_workflow_ref":   claimsRepository + "/" + claimsResultsWorkflow + "@" + claimsResultsWorkflowRef,
			"job_workflow_sha":   "89abcdef0123456789abcdef0123456789abcdef",
			"ref":                claimsResultsBranchRef,
			"sha":                "0123456789abcdef0123456789abcdef01234567",
			"event_name":         "push",
			"run_id":             "7",
			"run_attempt":        "1",
			"runner_environment": "github-hosted",
			"check_run_id":       "9",
		},
	}, {
		tokenType: tokenTypeAccessToken,
		token: map[string]any{
			"sub":                       claimsPerson,
			oauthwire.ExtraCredentialID: claimsCredentialID,
		},
	}, {
		tokenType: tokenTypeAccessToken,
		token: map[string]any{
			"sub":                       claimsPerson,
			oauthwire.ExtraCredentialID: claimsCredentialID,
		},
		cut: "2026-11-18T09:30:00.123456Z",
	}, {
		tokenType: oauthwire.SubjectTokenTypeGoogle,
		token: map[string]any{
			"aud":            claimsGoogleAudience,
			"email_verified": true,
			"email":          claimsGoogleAccount,
		},
	}, {
		tokenType: oauthwire.SubjectTokenTypePerson,
		token: map[string]any{
			"sub":            "109" + claimsPerson,
			"aud":            claimsDeviceAudience,
			"email":          claimsPerson,
			"email_verified": true,
			"hd":             claimsSignInDomain,
		},
		actor: map[string]any{
			"aud":            claimsGoogleAudience,
			"email":          claimsGoogleAccount,
			"email_verified": true,
		},
	}}
}

// claimsPersonPods is the decision of whom a person's pod acts for, as the kubernetes provider asks
// it (identity.PersonPods): claimsPersonPodAccount is a person's pod's account, and every token of
// it acts for claimsPerson. It stands in for the cluster's review and the roster, which decide
// does not reach past.
type claimsPersonPods struct{}

func (claimsPersonPods) Rostered(_, subject string) bool { return subject == claimsPersonPodAccount }

func (claimsPersonPods) PersonOfPod(context.Context, string, identity.PodClaims) (string, error) {
	return claimsPerson, nil
}

// decideOn runs the exchange decision for a fixture subject and session.
func decideOn(t *testing.T, provider *Provider, subject claimsSubject, session *oauthstore.ExchangeSession) {
	t.Helper()
	name := subject.session
	if name == "" {
		name = claimsSessionName
	}
	request := &oauth2.Request{
		Form: url.Values{
			FormSubjectTokenType:  {subject.tokenType},
			oauthwire.FormSession: {name},
		},
		Session: session,
	}
	if subject.requested != "" {
		request.Form.Set(formRequestedTokenType, subject.requested)
	}
	if subject.cut != "" {
		// Where the library puts the scopes a request names, which is where decide looks for read.
		request.RequestedScope = oauth2.Arguments{oauthwire.ScopeRead}
		request.Form.Set(oauthwire.FormAsOf, subject.cut)
	}
	if subject.actor != nil {
		// Where the library puts an actor token it has validated, which decide reads a person's
		// sign-in through (rfc8693.CustomJWTTypeHandler).
		session.SetActorToken(subject.actor)
	}
	// exchangeGrant reads the claims of a machine access token before it decides, and the library
	// hands a JWT subject type's decision none.
	var claims oauthwire.Claims
	if subject.tokenType == tokenTypeAccessToken {
		read, err := oauthwire.ReadClaims(subject.token)
		if err != nil {
			t.Fatalf("read the claims of the %s subject token this check decides against: %v", subject.tokenType, err)
		}
		claims = read
	}
	if _, err := provider.decide(context.Background(), request, subject.token, claims); err != nil {
		t.Fatalf("decide refused fixture subject %s: %v", subject.tokenType, err)
	}
	session.SetClaims(session.Decided)
}
