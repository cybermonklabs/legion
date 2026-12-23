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

// TestIntrospectionAnswerMapsEveryMalformedClaim verifies that introspectionAnswer maps every
// *oauthwire.ClaimsError — not only projects — to ErrStoredClaimMalformed with malformedClaimOwner.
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

// TestABindingClaimThatDoesNotReadIsNotLiveToAListedCaller: a token whose introspectors claim
// is no string or a JSON null, rows no broker wrote, is not live to a listed caller and names
// nothing of itself to it, as a token bound to other callers is, and the refusal says why the
// claim did not read, naming that claim alone and quoting no stored value; the NATS auth service's
// reader, which a binding holds as it holds a listed caller, is refused it the same way. A token
// bound to the reader is live to it, and one bound to another is not.
//
// Control: drop the unread-binding term of introspectionAnswer's check; both rows answer
// ErrStoredClaimMalformed, whose text names the session, to the listed caller and to the NATS
// auth service's reader. Hold the NATS reader to no binding; its rows answer
// ErrStoredClaimMalformed. Read a JSON null introspectors claim as not held in
// oauthwire.ReadClaims; the null row answers the token live.
// Log the whole claims error as the refusal's cause; the row beside a malformed
// credential_created_at quotes that claim's stored value.
func TestABindingClaimThatDoesNotReadIsNotLiveToAListedCaller(t *testing.T) {
	t.Parallel()
	reader := identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example-ns:example-dispatch"}
	// The NATS auth service's reader, config.NATSAuthReader().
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
