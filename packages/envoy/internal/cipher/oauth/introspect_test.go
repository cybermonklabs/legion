package oauth

import (
	"errors"
	"strings"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestIntrospectionAnswerMapsEveryMalformedClaim(t *testing.T) {
	t.Parallel()
	const sessionName = "malformed-claim-session"
	const credentialID = "11111111-2222-4333-8444-555555555555"

	cases := []struct {
		name     string
		extra    map[string]any
		wantCred bool
	}{
		{
			name: "projects as list",
			extra: map[string]any{
				oauthwire.ClaimSession:      sessionName,
				oauthwire.ClaimCredentialID: credentialID,
				oauthwire.ClaimProjects:     []any{"ACME"},
			},
			wantCred: true,
		},
		{
			name: "credential_id as number",
			extra: map[string]any{
				oauthwire.ClaimSession:      sessionName,
				oauthwire.ClaimCredentialID: 42.0,
			},
		},
		{
			name: "operator as number",
			extra: map[string]any{
				oauthwire.ClaimSession:      sessionName,
				oauthwire.ClaimCredentialID: credentialID,
				oauthwire.ClaimOperator:     42.0,
			},
			wantCred: true,
		},
		{
			name: "credential_created_at as string",
			extra: map[string]any{
				oauthwire.ClaimSession:             sessionName,
				oauthwire.ClaimCredentialID:        credentialID,
				oauthwire.ClaimCredentialCreatedAt: "not-a-unix-timestamp",
			},
			wantCred: true,
		},
		{
			name: "as_of as number",
			extra: map[string]any{
				oauthwire.ClaimSession:      sessionName,
				oauthwire.ClaimCredentialID: credentialID,
				oauthwire.ClaimAsOf:         123.0,
			},
			wantCred: true,
		},
		{
			name: "ci as string",
			extra: map[string]any{
				oauthwire.ClaimSession:      sessionName,
				oauthwire.ClaimCredentialID: credentialID,
				oauthwire.ClaimCI:           "not a run",
			},
			wantCred: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := oauthstore.NewExchangeSession()
			session.Extra = tc.extra
			req := oauth2.NewAccessRequest(session)
			req.Client = &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID}

			_, _, _, err := introspectionAnswer(req, identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-dispatch"}, "")
			if !errors.Is(err, ErrStoredClaimMalformed) {
				t.Fatalf("introspectionAnswer(%s) err = %v, want ErrStoredClaimMalformed", tc.name, err)
			}
			var claimsErr *oauthwire.ClaimsError
			if !errors.As(err, &claimsErr) {
				t.Fatalf("introspectionAnswer(%s) err = %v, want wrapped *oauthwire.ClaimsError", tc.name, err)
			}
			if !strings.Contains(err.Error(), sessionName) {
				t.Errorf("introspectionAnswer(%s) err = %q, want malformedClaimOwner naming session %q", tc.name, err.Error(), sessionName)
			}
			if tc.wantCred && !strings.Contains(err.Error(), credentialID) {
				t.Errorf("introspectionAnswer(%s) err = %q, want malformedClaimOwner naming credential %q", tc.name, err.Error(), credentialID)
			}
		})
	}
}

func TestABindingClaimThatDoesNotReadIsNotLiveToAListedCaller(t *testing.T) {
	t.Parallel()
	reader := identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-dispatch"}
	natsReader := identity.Account{Kind: "nats", Address: "auth"}
	claims := func(introspectors any) map[string]any {
		return map[string]any{
			oauthwire.ClaimSession: "bound-session", oauthwire.ClaimPerson: "ada@example.com", oauthwire.ClaimService: "",
			oauthwire.ClaimProjectScope: oauthwire.ProjectScopePerson, oauthwire.ClaimProjects: "",
			oauthwire.ClaimIntrospectors: introspectors,
		}
	}
	decide := func(extra map[string]any, reader identity.Account) (oauthwire.Introspection, *boundElsewhere, error) {
		session := oauthstore.NewExchangeSession()
		session.Extra = extra
		req := oauth2.NewAccessRequest(session)
		req.Client = &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID}
		got, _, elsewhere, err := introspectionAnswer(req, reader, "")
		return got, elsewhere, err
	}
	answer := func(introspectors any, reader identity.Account) (oauthwire.Introspection, *boundElsewhere, error) {
		return decide(claims(introspectors), reader)
	}
	for _, stored := range []any{[]any{introspectorName(reader)}, nil} {
		if got, elsewhere, err := answer(stored, reader); err != nil || got.Active || elsewhere == nil || elsewhere.session != "bound-session" || !strings.Contains(elsewhere.malformed, oauthwire.ClaimIntrospectors) {
			t.Errorf("a binding claim stored as %#v, read by a listed caller = %+v, %+v, %v; want not live, refused as bound elsewhere naming the unread claim, no error", stored, got, elsewhere, err)
		}
		if got, elsewhere, err := answer(stored, natsReader); err != nil || got.Active || elsewhere == nil || elsewhere.reader != introspectorName(natsReader) {
			t.Errorf("a binding claim stored as %#v, read by the NATS auth service = %+v, %+v, %v; want not live, refused as bound elsewhere", stored, got, elsewhere, err)
		}
	}
	quoting := claims([]any{introspectorName(reader)})
	quoting[oauthwire.ClaimCredentialCreatedAt] = 1.5
	if _, elsewhere, err := decide(quoting, reader); err != nil || elsewhere == nil || !strings.Contains(elsewhere.malformed, oauthwire.ClaimIntrospectors) ||
		strings.Contains(elsewhere.malformed, oauthwire.ClaimCredentialCreatedAt) || strings.Contains(elsewhere.malformed, "1.5") {
		t.Errorf("an unread binding claim beside a malformed %s, read by a listed caller = %+v, %v; want the refusal's cause to name the binding claim alone, quoting no stored value", oauthwire.ClaimCredentialCreatedAt, elsewhere, err)
	}
	if got, elsewhere, err := answer(introspectorName(reader), reader); err != nil || !got.Active || elsewhere != nil {
		t.Errorf("a token bound to its reader = %+v, %+v, %v; want live", got, elsewhere, err)
	}
	if got, elsewhere, err := answer("kubernetes:system:serviceaccount:example-ns:other", reader); err != nil || got.Active || elsewhere == nil || elsewhere.malformed != "" {
		t.Errorf("a token bound to another caller = %+v, %+v, %v; want not live, refused as bound elsewhere with a binding that reads", got, elsewhere, err)
	}
}

// A stored prior registration is answered only on an attested pod's person token, and only while
// BROKER_LEGACY_SESSION_MOVE_ACCOUNT still names its principal: an operator who unsets or changes
// the setting withdraws the evidence from tokens minted before.
func TestIntrospectionAnswersAPriorRegistrationOnlyOnAnAttestedPodWhileItsAccountIsConfigured(t *testing.T) {
	t.Parallel()
	const legacy = "system:serviceaccount:example-sessions:example-session"
	reader := identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-dispatch"}
	stored := func(change func(*oauthwire.Claims)) oauthwire.Claims {
		claims := oauthwire.Claims{
			Session: "moved-session", Person: "ada@example.com", PersonPod: true, SandboxUID: "target-sandbox",
			ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{},
			PriorRegistration: &oauthwire.PriorRegistration{Principal: "service:" + legacy, KeyThumbprint: "old-key"},
		}
		if change != nil {
			change(&claims)
		}
		return claims
	}
	for _, row := range []struct {
		name    string
		claims  oauthwire.Claims
		account string
		want    bool
	}{
		{"attested pod under the configured account", stored(nil), legacy, true},
		{"setting unset since the mint", stored(nil), "", false},
		{"setting names another account since the mint", stored(nil), "system:serviceaccount:example-sessions:other", false},
		{"unattested pod", stored(func(c *oauthwire.Claims) { c.SandboxUID = "" }), legacy, false},
		{"read token", stored(func(c *oauthwire.Claims) { c.ProjectScope = oauthwire.ProjectScopeReadPerson }), legacy, false},
		{"person's own token", stored(func(c *oauthwire.Claims) { c.PersonPod, c.SandboxUID = false, "" }), legacy, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := oauthstore.NewExchangeSession()
			session.SetClaims(row.claims)
			req := oauth2.NewAccessRequest(session)
			req.Client = &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID}
			got, _, _, err := introspectionAnswer(req, reader, row.account)
			if err != nil || !got.Active {
				t.Fatalf("introspectionAnswer = %+v, %v; want a live answer", got, err)
			}
			if row.want != (got.PriorRegistration != nil) {
				t.Fatalf("prior registration = %+v; want present=%t", got.PriorRegistration, row.want)
			}
			if row.want && *got.PriorRegistration != *row.claims.PriorRegistration {
				t.Fatalf("prior registration = %+v; want %+v", got.PriorRegistration, row.claims.PriorRegistration)
			}
		})
	}
}
