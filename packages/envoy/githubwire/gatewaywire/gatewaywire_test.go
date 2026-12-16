package gatewaywire_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// delegation is a whole delegation of the shape the airlock states: every field set, two
// repositories of its account, and the profile's permissions at each level a profile can name.
func delegation() gatewaywire.Delegation {
	return gatewaywire.Delegation{
		Grant:        "grant-1",
		Enrollment:   "enrollment-1",
		Claim:        "claim-1",
		Issue:        "INFRA-1",
		Session:      "session-1",
		Runtime:      "runtime-1",
		Profile:      "GITHUB_READ",
		Source:       "EXAMPLE_APP_KEY",
		Account:      "acme",
		Repositories: []string{"acme/gadgets", "acme/widgets"},
		Permissions:  map[string]string{"administration": "admin", "contents": "write", "metadata": "read"},
	}
}

// TestADelegationRoundTrips: what Encode writes, Decode reads back as the same delegation, in
// base64url with no padding, so the header value holds no "=". A delegation of every repository
// (Repositories nil) stays one of every repository, and one of no repository stays one of none.
func TestADelegationRoundTrips(t *testing.T) {
	every := delegation()
	every.Repositories = nil
	none := delegation()
	none.Repositories = []string{}
	for name, d := range map[string]gatewaywire.Delegation{"some repositories": delegation(), "every repository": every, "no repository": none} {
		encoded, err := gatewaywire.Encode(d)
		if err != nil {
			t.Fatalf("%s: Encode = %v", name, err)
		}
		if strings.Contains(encoded, "=") {
			t.Errorf("%s: Encode = %q; want base64url with no padding", name, encoded)
		}
		decoded, err := gatewaywire.Decode(encoded)
		if err != nil {
			t.Fatalf("%s: Decode(Encode(d)) = %v", name, err)
		}
		if !reflect.DeepEqual(decoded, d) {
			t.Errorf("%s: Decode(Encode(d)) = %#v; want %#v", name, decoded, d)
		}
	}
}

// TestDecodeRefuses: Decode refuses a delegation the airlock never states, and its error names
// the field at fault: a field it does not know, an empty grant, profile, source or account, a
// permission at a level other than read, write or admin, a repository of another account and one
// that is not account/name, and more than 500 repositories. Text that is not base64url with no
// padding, and base64url that is not one JSON object, are refused too. Encode refuses each of the
// delegations too, so the airlock never puts one on the wire.
func TestDecodeRefuses(t *testing.T) {
	many := make([]string, 501)
	for i := range many {
		many[i] = fmt.Sprintf("acme/r%03d", i)
	}
	for _, row := range []struct {
		name, field string
		edit        func(map[string]any)
	}{
		{"a field it does not know", "extra", func(m map[string]any) { m["extra"] = "x" }},
		{"an empty grant", "grant", func(m map[string]any) { m["grant"] = "" }},
		{"no grant", "grant", func(m map[string]any) { delete(m, "grant") }},
		{"an empty profile", "profile", func(m map[string]any) { m["profile"] = "" }},
		{"an empty source", "source", func(m map[string]any) { m["source"] = "" }},
		{"an empty account", "account", func(m map[string]any) { m["account"] = "" }},
		{"a level it does not know", "permissions", func(m map[string]any) {
			m["permissions"] = map[string]string{"contents": "maintain", "metadata": "read"}
		}},
		{"a level in capitals", "permissions", func(m map[string]any) { m["permissions"] = map[string]string{"metadata": "Read"} }},
		{"a repository of another account", "repositories", func(m map[string]any) { m["repositories"] = []string{"acme/widgets", "other/x"} }},
		{"a repository with no name", "repositories", func(m map[string]any) { m["repositories"] = []string{"acme/"} }},
		{"a repository of no account", "repositories", func(m map[string]any) { m["repositories"] = []string{"widgets"} }},
		{"a repository with a path", "repositories", func(m map[string]any) { m["repositories"] = []string{"acme/widgets/issues"} }},
		{"501 repositories", "repositories", func(m map[string]any) { m["repositories"] = many }},
	} {
		t.Run(row.name, func(t *testing.T) {
			whole, err := json.Marshal(delegation())
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(whole, &m); err != nil {
				t.Fatal(err)
			}
			row.edit(m)
			edited, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			_, err = gatewaywire.Decode(base64.RawURLEncoding.EncodeToString(edited))
			if err == nil || !strings.Contains(err.Error(), row.field) {
				t.Fatalf("Decode(%s) = %v; want a refusal naming %q", edited, err, row.field)
			}
			if row.field == "extra" {
				return
			}
			var d gatewaywire.Delegation
			if err := json.Unmarshal(edited, &d); err != nil {
				t.Fatal(err)
			}
			if _, err := gatewaywire.Encode(d); err == nil || !strings.Contains(err.Error(), row.field) {
				t.Fatalf("Encode(%s) = %v; want a refusal naming %q", edited, err, row.field)
			}
		})
	}
	// The account is compared without regard to case, as GitHub compares a login.
	cased := delegation()
	cased.Account = "Acme"
	if encoded, err := gatewaywire.Encode(cased); err != nil {
		t.Errorf("Encode(account Acme, repositories of acme) = %v; want it encoded", err)
	} else if _, err := gatewaywire.Decode(encoded); err != nil {
		t.Errorf("Decode(account Acme, repositories of acme) = %v; want it read", err)
	}
	for name, text := range map[string]string{
		"padded base64url":    base64.URLEncoding.EncodeToString([]byte(`{"grant":"g"}`)),
		"standard base64":     "+/+/",
		"no JSON object":      base64.RawURLEncoding.EncodeToString([]byte(`["grant"]`)),
		"two JSON objects":    base64.RawURLEncoding.EncodeToString([]byte(`{"grant":"g"}{"grant":"h"}`)),
		"no delegation at all": "",
	} {
		if _, err := gatewaywire.Decode(text); err == nil {
			t.Errorf("Decode(%s %q) = nil; want a refusal", name, text)
		}
	}
}
