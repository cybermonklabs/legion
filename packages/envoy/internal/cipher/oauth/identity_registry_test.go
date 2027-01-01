package oauth_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc8693"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

// If this test fails because it is brittle, delete it.
func TestEachSubjectTypeIsHeldToItsIssuerAudienceAndExpiry(t *testing.T) {
	t.Parallel()
	s := newSignInFixtureWith(t, func(*oauth.Config) {}, func(id *identities) {
		id.accounts = []kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}
		id.workflows = []github.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person}}
	})
	stranger := oidctest.New(t)
	strangerKey := stranger.PublishKey(t, "stranger-key")
	now := time.Now()
	mint := func(trusted *oidctest.Issuer, key *oidctest.Key, claims map[string]any, byStranger bool) string {
		if byStranger {
			claims["iss"] = stranger.URL()
			return stranger.Mint(t, strangerKey, claims)
		}
		return trusted.Mint(t, key, claims)
	}
	googleClaims := func(subject, email, audience string) map[string]any {
		return map[string]any{
			"iss": s.googleIssuer.URL(), "sub": subject, "aud": audience, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Hour).Unix(),
			"email": email, "email_verified": true,
		}
	}
	types := []struct {
		name string
		form func(spoil func(map[string]any), byStranger bool) url.Values
	}{
		{"a pod's", func(spoil func(map[string]any), byStranger bool) url.Values {
			claims := s.cluster.Claims(account, podAudience)
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "pod-uid-1"}}
			spoil(claims)
			return exchangeForm(mint(s.cluster, s.clusterKey, claims, byStranger), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
		}},
		{"a workflow run's", func(spoil func(map[string]any), byStranger bool) url.Values {
			claims := map[string]any{
				"iss": s.githubIssuer.URL(), "sub": "repo:" + repository + ":ref:" + ref, "aud": workflowAudience,
				"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(15 * time.Minute).Unix(), "jti": "run-" + time.Now().Format(time.RFC3339Nano),
				"repository": repository, "workflow_ref": repository + "/" + workflow + "@" + ref,
				"job_workflow_ref": repository + "/" + workflow + "@" + ref, "ref": ref,
			}
			spoil(claims)
			return exchangeForm(mint(s.githubIssuer, s.githubKey, claims, byStranger), oauthwire.SubjectTokenTypeGitHub, "release-bot")
		}},
		{"a machine's", func(spoil func(map[string]any), byStranger bool) url.Values {
			claims := googleClaims("machine-subject", signInMachine, machineAudience)
			spoil(claims)
			return exchangeForm(mint(s.googleIssuer, s.googleKey, claims, byStranger), oauthwire.SubjectTokenTypeGoogle, "example-machine")
		}},
		{"a declining machine's", func(spoil func(map[string]any), byStranger bool) url.Values {
			claims := googleClaims("machine-subject", signInMachine, machineAudience)
			spoil(claims)
			form := exchangeForm(mint(s.googleIssuer, s.googleKey, claims, byStranger), oauthwire.SubjectTokenTypeGoogle, "declining-machine")
			form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
			return form
		}},
		{"a person's", func(spoil func(map[string]any), byStranger bool) url.Values {
			claims := googleClaims("109ada", person, deviceAudience)
			claims["hd"] = signInDomain
			spoil(claims)
			return signInForm(mint(s.googleIssuer, s.googleKey, claims, byStranger), s.machineToken(t, signInMachine, machineAudience, true), "ada-box")
		}},
		{"a person's machine's", func(spoil func(map[string]any), byStranger bool) url.Values {
			subject := googleClaims("109ada", person, deviceAudience)
			subject["hd"] = signInDomain
			claims := googleClaims("110"+signInMachine, signInMachine, machineAudience)
			spoil(claims)
			return signInForm(s.googleIssuer.Mint(t, s.googleKey, subject), mint(s.googleIssuer, s.googleKey, claims, byStranger), "ada-box")
		}},
	}
	s.registers(t, account, "pod-uid-1", "implementer-g1")
	sound := func(map[string]any) {}
	for _, c := range types {
		t.Run(c.name+" sound token trades", func(t *testing.T) {
			status, body := s.exchange(t, c.form(sound, false), newKey(t))
			accessTokenOf(t, status, body)
		})
		for spoilt, how := range map[string]struct {
			spoil      func(map[string]any)
			byStranger bool
		}{
			"for another audience": {spoil: func(claims map[string]any) { claims["aud"] = "https://elsewhere.example" }},
			"of another issuer":    {spoil: sound, byStranger: true},
			"past its expiry": {spoil: func(claims map[string]any) {
				claims["iat"], claims["exp"] = now.Add(-2*time.Hour).Unix(), now.Add(-time.Hour).Unix()
			}},
			"with no expiry":                        {spoil: func(claims map[string]any) { delete(claims, "exp") }},
			"with a null expiry":                    {spoil: func(claims map[string]any) { claims["exp"] = nil }},
			"with a null expiry and no issue time":  {spoil: func(claims map[string]any) { claims["exp"] = nil; delete(claims, "iat") }},
			"with an expiry of 0":                   {spoil: func(claims map[string]any) { claims["exp"] = 0 }},
			"with an expiry of 0 and no issue time": {spoil: func(claims map[string]any) { claims["exp"] = 0; delete(claims, "iat") }},
			"with an expiry of half a second":       {spoil: func(claims map[string]any) { claims["exp"] = 0.5 }},
			"with an expiry that wraps round":       {spoil: func(claims map[string]any) { claims["exp"] = 9223372000000000000 }},
		} {
			t.Run(c.name+" token "+spoilt, func(t *testing.T) {
				status, body := s.exchange(t, c.form(how.spoil, how.byStranger), newKey(t))
				if status != http.StatusBadRequest || body["access_token"] != nil {
					t.Fatalf("the trade = %d %v, want 400 and no access token", status, body)
				}
			})
		}
	}
}

func TestAnActorTokenBesideAPodsTokenIsIgnoredAsBefore(t *testing.T) {
	t.Parallel()
	s := newSignInFixtureWith(t, func(*oauth.Config) {}, func(id *identities) {
		id.accounts = []kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}
	})
	s.registers(t, account, "pod-uid-1", "implementer-g1")
	form := exchangeForm(s.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1")
	form.Set("actor_token", s.machineToken(t, signInMachine, "https://elsewhere.example", true))
	form.Set("actor_token_type", oauthwire.ActorTokenTypeMachine)
	status, body := s.exchange(t, form, newKey(t))
	s.introspectsAs(t, accessTokenOf(t, status, body), "implementer-g1", person, project)
}

// If this test fails because it is brittle, delete it.
func TestTheExchangeClientPermitsEveryRegisteredType(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	store := oauthstore.New(f.pool)
	if _, err := oauth.New(oauth.Config{
		DeviceLifetime: time.Minute, AccessLifetime: time.Minute, RefreshLifetime: time.Hour,
		ProofSkew: time.Second, Exchange: oauth.ExchangeConfig{Registry: identities{}.registry(t)},
	}, store); err != nil {
		t.Fatalf("oauth.New: %v", err)
	}
	client, err := store.GetClient(context.Background(), oauthwire.ExchangeClientID)
	if err != nil {
		t.Fatalf("GetClient: %v", err)
	}
	exchanger := client.(rfc8693.Client)
	subject := slices.Sorted(slices.Values(exchanger.GetSupportedSubjectTokenTypes()))
	want := slices.Sorted(slices.Values([]string{
		oauthwire.SubjectTokenTypeKubernetes, oauthwire.SubjectTokenTypeGitHub,
		oauthwire.SubjectTokenTypeGoogle, oauthwire.SubjectTokenTypePerson,
		oauthwire.SubjectTokenTypeAccessToken, oauthwire.SubjectTokenTypeRegisteredSession, oauthwire.SubjectTokenTypePaneSession,
	}))
	if !slices.Equal(subject, want) {
		t.Errorf("subject token types = %v, want %v", subject, want)
	}
	if got := exchanger.GetSupportedActorTokenTypes(); !slices.Equal(got, []string{oauthwire.ActorTokenTypeMachine, oauthwire.SubjectTokenTypeAccessToken}) {
		t.Errorf("actor token types = %v, want the machine's Google identity token and a daemon's broker access token", got)
	}
}
