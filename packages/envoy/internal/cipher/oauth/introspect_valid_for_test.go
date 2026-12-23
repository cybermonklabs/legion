package oauth_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// TestEveryLiveIntrospectionStatesItsValidity covers the normal, missing-projects and personless
// returns through the real provider and store. The fixture's introspected helper checks validity
// bounds independently before the identity comparisons. Removing a stored expiry must not invent
// an eight-second validity, even while the OAuth library still accepts the token.
func TestEveryLiveIntrospectionStatesItsValidity(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{
		project: {Visibility: "private", Owner: person},
	}, person, servedBob)
	f := newExchangeFixture(t, d.configure)
	key := newKey(t)
	f.registers(t, account, "pod-validity", "validity-session")
	named := f.exchanged(t, exchangeForm(f.podToken(t, "pod-validity", nil), oauthwire.SubjectTokenTypeKubernetes, "validity-session"), key)
	machine := f.devBoxToken(t, key, person)
	read := f.exchanged(t, f.readPodForm(t), key)
	unknownExpiry := f.devBoxToken(t, newKey(t), servedBob)
	for _, row := range []struct {
		name, token string
	}{
		{"named pod", named},
		{"machine login without a projects claim", machine},
		{"personless read entry", read},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := f.introspected(t, row.token)
			if !answer.Active || answer.ValidFor == nil || *answer.ValidFor != 8 {
				t.Fatalf("a newly minted %s token = %+v, want active with valid_for 8", row.name, answer)
			}
		})
	}

	_, signature, _ := strings.Cut(unknownExpiry, ".")
	if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens
		set request = request #- '{session,expires_at,access_token}' where signature = $1`, signature); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove the token's stored expiry: %v, want its one row updated", err)
	}
	answer := f.introspected(t, unknownExpiry)
	if !answer.Active || answer.ExpiresAt != 0 || answer.ValidFor == nil || *answer.ValidFor != 0 {
		t.Fatalf("a live token with no stored expiry = %+v, want active, no exp and explicit valid_for 0", answer)
	}

	f.expire(t, named)
	if answer := f.introspected(t, named); !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
		t.Fatalf("an expired token = %+v, want the empty inactive answer", answer)
	}

	d.hold(person)
	answer = f.introspected(t, machine)
	if !answer.Active || !answer.Held || answer.Thumbprint != thumbprint(t, key) || answer.ValidFor == nil || *answer.ValidFor != 8 {
		t.Fatalf("a held machine token = %+v, want active, held, its original key and valid_for 8: a hold revokes nothing", answer)
	}
	d.refuseAccount()
	answer, err := f.provider.IntrospectAs(context.Background(), machine, testReader)
	var uncheckable *oauth.HoldUncheckableError
	if !errors.As(err, &uncheckable) || !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
		t.Fatalf("an uncheckable hold = %+v, %v, want an empty answer and HoldUncheckableError", answer, err)
	}
	answer = f.introspected(t, read)
	if !answer.Active || answer.Person != "" || answer.Service != readService || answer.ValidFor == nil || *answer.ValidFor != 8 {
		t.Fatalf("the personless control while Dispatch refuses the broker = %+v, want its live service identity and valid_for 8", answer)
	}
}

// TestIntrospectionBoundsValidityByStoredExpiry checks the full provider path against the stored
// expiry, not the token's configured lifetime. Exact fractional arithmetic is tested with a fixed
// now in TestALiveAnswerHoldsUntilItsSoonestBoundRoundedDown.
// If this test fails because it is brittle, delete it.
func TestIntrospectionBoundsValidityByStoredExpiry(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	token := f.exchanged(t, f.readPodForm(t), newKey(t))
	_, signature, _ := strings.Cut(token, ".")
	expires := time.Now().Add(7 * time.Second)
	if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set expires_at = $2,
		request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
		where signature = $1`, signature, expires); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("shorten the token's stored expiry: %v, want its one row updated", err)
	}
	answer := f.introspected(t, token)
	if !answer.Active || answer.ExpiresAt != expires.Unix() || answer.ValidFor == nil || *answer.ValidFor > 5 {
		t.Fatalf("the token expiring in seven seconds = %+v, want active, its stored exp and valid_for at most 5", answer)
	}
}
