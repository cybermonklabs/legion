package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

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
			if !answer.Active || answer.Held || answer.ValidFor == nil || *answer.ValidFor != 6 || answer.NotHeldUntil != 0 {
				t.Fatalf("a newly minted %s token = %+v, want active and served with valid_for 6", row.name, answer)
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
	if !answer.Active || !answer.Held || answer.Thumbprint != thumbprint(t, key) || answer.ValidFor == nil || *answer.ValidFor != 6 || answer.NotHeldUntil != 0 {
		t.Fatalf("a held machine token = %+v, want active, held, its original key and valid_for 6: a hold revokes nothing", answer)
	}
	d.standIn.SetDown(true)
	d.standIn.SetHeld(person, false)
	answer = f.introspected(t, machine)
	if !answer.Active || answer.Held || answer.Thumbprint != thumbprint(t, key) || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("the original machine token after release during a Dispatch outage = %+v, want active, served, its original key and valid_for 6", answer)
	}
	d.standIn.SetHoldUncheckable(true)
	answer, err := f.provider.IntrospectAs(context.Background(), machine, testReader)
	var uncheckable *oauth.HoldUncheckableError
	if !errors.As(err, &uncheckable) || !reflect.DeepEqual(answer, oauthwire.Introspection{}) {
		t.Fatalf("an uncheckable hold = %+v, %v, want an empty answer and HoldUncheckableError", answer, err)
	}
	answer = f.introspected(t, read)
	if !answer.Active || answer.Person != "" || answer.Service != readService || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("the personless control while holds cannot be checked = %+v, want its live service identity and valid_for 6", answer)
	}
}

func introspectWithoutHoldDeadline(t *testing.T, rig *ciphertest.Rig, token string) oauthwire.Introspection {
	t.Helper()
	form := url.Values{"token": {token}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rig.URL+"/v1/oauth/introspect", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+rig.ListenerToken)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var wire json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&wire); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("introspection = %d %s, %v; want a successful JSON response", response.StatusCode, wire, err)
	}
	if bytes.Contains(wire, []byte(`"not_held_until"`)) {
		t.Fatalf("introspection contains the retired not_held_until field: %s", wire)
	}
	var answer oauthwire.Introspection
	if err := json.Unmarshal(wire, &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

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

func TestABatchCountsValidityAsIntrospectDoesAtTheSameMoment(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	moment := time.Now().Add(time.Hour).Truncate(time.Second).Add(500 * time.Millisecond)
	f := newExchangeFixture(t, func(c *oauth.Config) {
		d.configure(c)
		c.IntrospectionNow = func() time.Time { return moment }
	})
	ada := f.devBoxToken(t, newKey(t), person)
	expiring := f.devBoxToken(t, newKey(t), servedBob)
	capped := f.devBoxToken(t, newKey(t), servedBob)
	for token, expires := range map[string]time.Time{
		ada: moment.Add(3600 * time.Millisecond), expiring: moment.Add(5600 * time.Millisecond), capped: moment.Add(time.Hour),
	} {
		_, signature, _ := strings.Cut(token, ".")
		if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set expires_at = $2,
			request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
			where signature = $1`, signature, expires); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set the token's stored expiry: %v, want its one row updated", err)
		}
	}
	rows := []struct {
		name, token, validFor string
	}{
		{"ada's token expiring 3.6 s on", ada, "2"},
		{"bob's token expiring 5.6 s on", expiring, "4"},
		{"bob's token expiring an hour on", capped, "6"},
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

func TestExchangeAccessExpiryAndBatchValidationUseTheSelectedClock(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour))
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.AccessLifetime = 20 * time.Second
		c.AccessTokenNow, c.IntrospectionNow = selected.Now, selected.Now
		c.Exchange.Clock = clocktest.WithNow(clock.Real(), selected.Now)
	})
	f.registers(t, account, "selected-clock-pod", "selected-clock-session")
	status, body := f.exchange(t, exchangeForm(f.podToken(t, "selected-clock-pod", nil), oauthwire.SubjectTokenTypeKubernetes, "selected-clock-session"), newKey(t))
	token := accessTokenOf(t, status, body)
	expiry := selected.Now().Add(20 * time.Second)
	f.requireAccessExpiry(t, token, body, expiry, 20)
	random, signature, found := strings.Cut(token, ".")
	if !found || strings.Contains(signature, ".") {
		t.Fatal("the provider did not issue an unprefixed two-part access token")
	}
	tokens := []string{token, random + ".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", random, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA." + signature, token}
	for _, row := range []struct {
		name     string
		at       time.Time
		active   bool
		validFor int64
	}{
		{"remaining validity", expiry.Add(-6 * time.Second), true, 5},
		{"strictly before", expiry.Add(-time.Nanosecond), true, 0},
		{"equal", expiry, true, 0},
		{"strictly after", expiry.Add(time.Nanosecond), false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			selected.Set(row.at)
			batch, err := f.provider.IntrospectBatch(t.Context(), tokens, batchReader)
			if err != nil || len(batch) != len(tokens) {
				t.Fatalf("IntrospectBatch = %d results, %v, want %d", len(batch), err, len(tokens))
			}
			for i, presented := range tokens {
				single, err := f.provider.IntrospectAs(t.Context(), presented, batchReader)
				if err != nil || batch[i].Err != nil || !reflect.DeepEqual(single, batch[i].Answer) {
					t.Fatalf("position %d: scalar=%+v, %v; batch=%+v, %v", i, single, err, batch[i].Answer, batch[i].Err)
				}
				live := row.active && presented == token
				if single.Active != live {
					t.Fatalf("position %d active=%t, want %t at %s", i, single.Active, live, row.at)
				}
				if live && (single.ExpiresAt != expiry.Unix() || single.ValidFor == nil || *single.ValidFor != row.validFor) {
					t.Fatalf("position %d = %+v, want exp %d and valid_for %d", i, single, expiry.Unix(), row.validFor)
				}
				if !live && !reflect.DeepEqual(single, oauthwire.Introspection{}) {
					t.Fatalf("position %d inactive answer = %+v, want empty", i, single)
				}
			}
		})
	}
}

func TestTheBrokerRigUsesItsAccessClockForIssuedAndIntrospectedExpiry(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour))
	rig := ciphertest.NewRig(t, ciphertest.WithAccessLifetime(20*time.Second), ciphertest.WithAccessClock(selected))
	form := exchangeForm(rig.MintSubjectToken(t, ciphertest.ExchangeAccount, "access-clock-pod"), oauthwire.SubjectTokenTypeKubernetes, ciphertest.ExchangeSession)
	result := postToken(rig.URL+"/v1/oauth/token", form, dpopProof(t, newKey(t), rig.URL+"/v1/oauth/token"))
	if result.err != nil {
		t.Fatal(result.err)
	}
	body := result.body
	token := accessTokenOf(t, result.status, body)
	want := selected.Now().Add(20 * time.Second)
	if body["expires_in"] != float64(20) {
		t.Fatalf("expires_in = %v, want 20", body["expires_in"])
	}
	answer := rig.Introspect(t, token)
	if !answer.Active || answer.ExpiresAt != want.Unix() || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("introspection = %+v, want active with exp %d and valid_for 6", answer, want.Unix())
	}
	selected.Advance(14 * time.Second)
	answer = introspectWithoutHoldDeadline(t, rig, token)
	if !answer.Active || answer.ExpiresAt != want.Unix() || answer.ValidFor == nil || *answer.ValidFor != 5 {
		t.Fatalf("introspection after fourteen selected seconds = %+v, want active with exp %d and valid_for 5", answer, want.Unix())
	}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		ciphertest.ExchangeProject: {Visibility: "private", Owner: ciphertest.ExchangePerson},
	}, map[string]string{ciphertest.ExchangePerson: projectaccess.MemberFull})
	heldExpiry := selected.Now().Add(20 * time.Second)
	heldRig := ciphertest.NewRig(t, ciphertest.WithAccessLifetime(20*time.Second),
		ciphertest.WithDispatchAccess(dispatch.URL, dispatch.Account, nil), ciphertest.WithHoldSource(dispatch.HoldSource), ciphertest.WithAccessClock(selected))
	heldForm := exchangeForm(heldRig.MintSubjectToken(t, ciphertest.ExchangeAccount, "access-clock-held-pod"), oauthwire.SubjectTokenTypeKubernetes, ciphertest.ExchangeSession)
	heldResult := postToken(heldRig.URL+"/v1/oauth/token", heldForm, dpopProof(t, newKey(t), heldRig.URL+"/v1/oauth/token"))
	if heldResult.err != nil {
		t.Fatal(heldResult.err)
	}
	heldToken := accessTokenOf(t, heldResult.status, heldResult.body)
	if answer := heldRig.Introspect(t, heldToken); !answer.Active || answer.Held || answer.ExpiresAt != heldExpiry.Unix() || answer.ValidFor == nil || *answer.ValidFor != 6 {
		t.Fatalf("the rig with a serving hold source = %+v, want active with exp %d and valid_for 6", answer, heldExpiry.Unix())
	}
	dispatch.SetHeld(ciphertest.ExchangePerson, true)
	selected.Set(heldExpiry.Add(-6 * time.Second))
	answer = introspectWithoutHoldDeadline(t, heldRig, heldToken)
	if !answer.Active || !answer.Held || answer.ExpiresAt != heldExpiry.Unix() || answer.ValidFor == nil || *answer.ValidFor != 5 {
		t.Fatalf("the rig with a held token six seconds before expiry = %+v, want active and held with valid_for 5", answer)
	}
	selected.Set(heldExpiry)
	if answer := heldRig.Introspect(t, heldToken); !answer.Active || !answer.Held || answer.ValidFor == nil || *answer.ValidFor != 0 {
		t.Fatalf("the held token at expiry = %+v, want active and held with explicit valid_for 0", answer)
	}
}

func TestLiveIntrospectionEmitsAtMostSixSeconds(t *testing.T) {
	t.Parallel()
	moment := time.Now().Add(time.Hour).Truncate(time.Second)
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.IntrospectionNow = func() time.Time { return moment }
	})
	token := f.devBoxToken(t, newKey(t), person)
	_, signature, _ := strings.Cut(token, ".")
	for _, row := range []struct {
		name    string
		expires time.Time
		want    int64
	}{
		{"unconstrained", moment.Add(time.Hour), 6},
		{"expiry", moment.Add(5 * time.Second), 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			if tag, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set expires_at = $2,
				request = jsonb_set(request, '{session,expires_at,access_token}', to_jsonb($2::timestamptz))
				where signature = $1`, signature, row.expires); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("set the token's stored expiry: %v", err)
			}
			answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
			if err != nil {
				t.Fatal(err)
			}
			if !answer.Active || answer.ValidFor == nil || *answer.ValidFor != row.want {
				t.Fatalf("live %s introspection = %+v, want valid_for %d", row.name, answer, row.want)
			}
		})
	}
}
