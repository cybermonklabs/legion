package oauth

import (
	"errors"
	"strings"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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

			_, _, _, err := introspectionAnswer(req, identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-dispatch"})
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

func TestTheAnswerNamesThePersonByWhoseHoldItIsJudged(t *testing.T) {
	t.Parallel()
	const ada, bob, fleet = "Ada@example.com", "bob@example.com", "example-fleet"
	for name, row := range map[string]struct {
		claims       oauthwire.Claims
		person, hold string
	}{
		"a person's token":                             {oauthwire.Claims{Person: ada, Operator: bob, ProjectScope: oauthwire.ProjectScopePerson}, ada, ada},
		"a machine login's own token":                  {oauthwire.Claims{Operator: ada}, "", ada},
		"a machine that the key of a person let write": {oauthwire.Claims{Service: fleet, HeldFor: ada, ProjectScope: oauthwire.ProjectScopePerson}, "", ada},
		"a machine under a name that nobody else has":  {oauthwire.Claims{Service: fleet, ProjectScope: oauthwire.ProjectScopePerson}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			session := oauthstore.NewExchangeSession()
			session.SetClaims(row.claims)
			request := oauth2.NewAccessRequest(session)
			request.Client = &oauth2.DefaultClient{ID: oauthwire.ExchangeClientID}
			answer, asked, _, err := introspectionAnswer(request, identity.Account{Kind: "nats", Address: "auth"})
			if err != nil || !answer.Active || answer.Person != row.person {
				t.Fatalf("the answer = %+v, %v; want a live token of the person %q", answer, err, row.person)
			}
			if answer.HoldPerson != row.hold || asked != row.hold {
				t.Errorf("the answer is judged by the hold of %q, and the hold gate is asked about %q, want %q for both", answer.HoldPerson, asked, row.hold)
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
		got, _, elsewhere, err := introspectionAnswer(req, reader)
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
