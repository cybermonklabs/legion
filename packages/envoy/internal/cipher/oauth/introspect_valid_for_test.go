package oauth_test

import (
	"context"
	"errors"
	"reflect"
	"strconv"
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

// TestABatchCountsValidityAsIntrospectDoesAtTheSameMoment holds IntrospectBatch to Introspect's
// valid_for where the count depends on the moment the clock is read. The provider's clock
// (Config.IntrospectionNow) stands at one moment, half a second past a whole second and an hour
// ahead, so the OAuth library, which judges expiry on the system clock, takes every token; both
// routes read it. A token's stored expiry and a person's not-held deadline each fall within eight
// seconds of it. Every position, a duplicate included, answers what IntrospectAs answers for its
// token, valid_for included: 2 for ada's token, whose deadline 2.8 s on is written rounded down to
// its second; 4 for the token whose expiry 5.6 s on is written the same way, less a second; and
// the 8-second cap for the third. The api package's
// TestABatchMatchesSingleIntrospectionForEveryTokenShape compares the two routes at moments apart,
// where every count is the cap or 0, which no moment changes.
//
// Control: counting the batch's validity before its hold answers fails ada's positions, at 8.
func TestABatchCountsValidityAsIntrospectDoesAtTheSameMoment(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	moment := time.Now().Add(time.Hour).Truncate(time.Second).Add(500 * time.Millisecond)
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		c.IntrospectionNow = func() time.Time { return moment }
	})
	// The deadline is set before ada's token is minted: her machine login's redemption asks the
	// gate, and the client keeps that answer.
	d.standIn.SetNotHeldUntil(person, moment.Add(2800*time.Millisecond))
	ada := f.devBoxToken(t, newKey(t), person)
	expiring := f.devBoxToken(t, newKey(t), servedBob)
	capped := f.devBoxToken(t, newKey(t), servedBob)
	for token, expires := range map[string]time.Time{
		ada: moment.Add(time.Hour), expiring: moment.Add(5600 * time.Millisecond), capped: moment.Add(time.Hour),
	} {
		_, signature, _ := strings.Cut(token, ".")
		if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set expires_at = $2,
			request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
			where signature = $1`, signature, expires); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set the token's stored expiry: %v, want its one row updated", err)
		}
	}
	rows := []struct {
		// validFor is the position's count, or none for an answer that is not active.
		name, token, validFor string
	}{
		{"ada, served until 2.8 s on", ada, "2"},
		{"bob's token expiring 5.6 s on", expiring, "4"},
		{"bob's token expiring an hour on", capped, "8"},
		{"ada again", ada, "2"},
		{"a token the broker never issued", "not-issued", "none"},
	}
	tokens := make([]string, len(rows))
	for i, row := range rows {
		tokens[i] = row.token
	}
	results, err := f.provider.IntrospectBatch(t.Context(), tokens, batchReader)
	if err != nil || len(results) != len(rows) {
		t.Fatalf("IntrospectBatch = %d results, %v; want %d", len(results), err, len(rows))
	}
	// count is an answer's valid_for as a line names it: the count, or none.
	count := func(answer oauthwire.Introspection) string {
		if answer.ValidFor == nil {
			return "none"
		}
		return strconv.FormatInt(*answer.ValidFor, 10)
	}
	for i, row := range rows {
		single, err := f.provider.IntrospectAs(t.Context(), row.token, batchReader)
		if err != nil || results[i].Err != nil {
			t.Fatalf("%s: Introspect failed with %v and the batch with %v, want both to answer", row.name, err, results[i].Err)
		}
		got := results[i].Answer
		if !reflect.DeepEqual(got, single) {
			t.Errorf("%s: the batch answers valid_for %s at position %d and Introspect %s at the same moment (batch %+v, Introspect %+v)",
				row.name, count(got), i, count(single), got, single)
		}
		if count(got) != row.validFor {
			t.Errorf("%s: the batch answers valid_for %s, want %s", row.name, count(got), row.validFor)
		}
	}
}
