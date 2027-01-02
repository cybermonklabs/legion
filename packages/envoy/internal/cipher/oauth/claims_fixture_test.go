package oauth

import (
	"context"
	"net/url"
	"testing"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	claimsPodAccount         = "system:serviceaccount:example-ns:example-worker"
	claimsReadAccount        = "system:serviceaccount:example-ns:example-reader"
	claimsReadService        = "example-reader"
	claimsPodUID             = "11111111-2222-3333-4444-555555555555"
	claimsPerson             = "ada@example.com"
	claimsProject            = "ACME"
	claimsSessionName        = "claims-fixture"
	claimsIssuer             = "https://kubernetes.example/cluster"
	claimsAudience           = "https://broker.example"
	claimsCredentialID       = "machine-credential-1"
	claimsGoogleIssuer       = "https://accounts.google.example"
	claimsGoogleAudience     = "https://broker.example/machines"
	claimsGoogleAccount      = "example-fleet@example-project.iam.gserviceaccount.com"
	claimsGoogleService      = "example-fleet"
	claimsGoogleUniqueID     = "100000000000000000001"
	claimsDeviceAudience     = "https://broker.example/signin"
	claimsSignInDomain       = "example.com"
	claimsGitHubIssuer       = "https://token.actions.example"
	claimsGitHubAudience     = "https://broker.example/ci"
	claimsRepository         = "example-org/example-repo"
	claimsResultsWorkflow    = ".github/workflows/ci-results.yaml"
	claimsResultsWorkflowRef = "refs/heads/main"
	claimsResultsCaller      = ".github/workflows/ci.yaml"
	claimsResultsBranchRef   = "refs/heads/topic"
	claimsIntrospector       = "system:serviceaccount:example-ns:example-dispatch"
	claimsPersonPodAccount   = "system:serviceaccount:engineering:agent-session"
)

type claimsSubject struct {
	tokenType    string
	token, actor map[string]any
	session      string
	requested    string
	cut          string
}

func claimsDecider(t *testing.T) (*Provider, []claimsSubject) {
	t.Helper()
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
	machines, err := google.New(google.Config{
		Issuer: claimsGoogleIssuer, Keys: unread, Audience: claimsGoogleAudience, PersonAudience: claimsDeviceAudience,
		SignInDomain: claimsSignInDomain, Machines: []google.GoogleEntry{{Account: claimsGoogleAccount, UniqueID: claimsGoogleUniqueID, Service: claimsGoogleService}},
	})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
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
	now := time.Now()
	issued, expires := float64(now.Add(-time.Minute).Unix()), float64(now.Add(30*time.Minute).Unix())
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
			"sub":            claimsGoogleUniqueID,
			"email_verified": true,
			"email":          claimsGoogleAccount,
			"iat":            issued,
			"exp":            expires,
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
			"sub":            claimsGoogleUniqueID,
			"email":          claimsGoogleAccount,
			"email_verified": true,
			"iat":            issued,
			"exp":            expires,
		},
	}}
}

type claimsPersonPods struct{}

func (claimsPersonPods) Rostered(_, subject string) bool { return subject == claimsPersonPodAccount }

func (claimsPersonPods) PersonOfPodForExchange(context.Context, string, identity.PodClaims) (string, identity.SandboxAssignment, error) {
	return claimsPerson, identity.SandboxAssignment{}, nil
}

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
		request.RequestedScope = oauth2.Arguments{oauthwire.ScopeRead}
		request.Form.Set(oauthwire.FormAsOf, subject.cut)
	}
	if subject.actor != nil {
		session.SetActorToken(subject.actor)
	}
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
