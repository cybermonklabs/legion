package oauth

import (
	"net/url"
	"reflect"
	"slices"
	"testing"

	"authelia.com/provider/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

func TestDecideDropsTheAccountAndTimeASessionCarries(t *testing.T) {
	t.Parallel()
	provider, subjects := claimsDecider(t)
	for _, subject := range subjects {
		session := oauthstore.NewExchangeSession()
		session.Extra = map[string]any{
			oauthwire.ClaimAccountIssuer:       "https://carried.example",
			oauthwire.ClaimAccountSubject:      "109carried",
			oauthwire.ClaimCredentialCreatedAt: float64(1794900000),
		}
		decideOn(t, provider, subject, session)
		for _, claim := range []string{oauthwire.ClaimAccountIssuer, oauthwire.ClaimAccountSubject, oauthwire.ClaimCredentialCreatedAt} {
			if value, carried := session.Extra[claim]; carried {
				t.Errorf("decide on a %s subject token left %s = %v, which the session carried in; want it dropped", subject.tokenType, claim, value)
			}
		}
	}
}

func TestDecideKeepsNoClaimOfASubjectTokenButThoseATradeKeeps(t *testing.T) {
	t.Parallel()
	provider, _ := claimsDecider(t)
	kept := []string{"CredentialID", "RecordID", "Operator", "Host", "DispatchScopes", "Act"}
	decided := func(claims oauthwire.Claims) oauthwire.Claims {
		t.Helper()
		session := oauthstore.NewExchangeSession()
		request := &oauth2.Request{Form: url.Values{FormSubjectTokenType: {tokenTypeAccessToken}, oauthwire.FormSession: {claimsSessionName}}, Session: session}
		if _, err := provider.decide(t.Context(), request, map[string]any{"sub": claimsPerson}, claims); err != nil {
			t.Fatalf("decide on a machine login's token: %v", err)
		}
		return session.Decided
	}
	var every, needed oauthwire.Claims
	from, only := reflect.ValueOf(&every).Elem(), reflect.ValueOf(&needed).Elem()
	for i := range from.NumField() {
		name, field := from.Type().Field(i).Name, from.Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString("carried-" + name)
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Int64:
			field.SetInt(7)
		case reflect.Slice:
			field.Set(reflect.ValueOf([]string{"carried-" + name}))
		case reflect.Pointer:
			field.Set(reflect.New(field.Type().Elem()))
		default:
			t.Fatalf("the claim %s is a %s, which this test cannot fill", name, field.Kind())
		}
		if slices.Contains(kept, name) {
			only.Field(i).Set(field)
		}
	}
	got, want := reflect.ValueOf(decided(every)), reflect.ValueOf(decided(needed))
	for i := range got.NumField() {
		name := got.Type().Field(i).Name
		if !reflect.DeepEqual(got.Field(i).Interface(), want.Field(i).Interface()) {
			t.Errorf("the traded token's %s is %v, which the token before it carried in; want %v", name, got.Field(i), want.Field(i))
		}
		if slices.Contains(kept, name) && !reflect.DeepEqual(got.Field(i).Interface(), from.Field(i).Interface()) {
			t.Errorf("the traded token's %s is %v, want %v, which a trade keeps", name, got.Field(i), from.Field(i))
		}
	}
}
