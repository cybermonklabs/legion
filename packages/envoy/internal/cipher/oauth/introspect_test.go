package oauth

import (
	"errors"
	"strings"
	"testing"

	"authelia.com/provider/oauth2"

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

			_, _, err := introspectionAnswer(req)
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
