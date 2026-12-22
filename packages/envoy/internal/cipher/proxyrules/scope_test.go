package proxyrules

import (
	"reflect"
	"testing"
)

func TestCanonicalScopeKeepsEveryKindFieldAndItsEmptySemantics(t *testing.T) {
	t.Parallel()
	input := Kind{Name: "example", Hosts: []string{"B.EXAMPLE.COM", "a.example.com", "b.example.com"}, Headers: []string{"X-API-KEY", "Authorization", "authorization"}, Variables: []string{"Z", "A", "Z"}, Ways: []string{"swap", "mint", "swap"}, Allow: []Allow{{Method: "POST", PathPrefix: "/b", Host: "B.EXAMPLE.COM"}, {Method: "GET", PathPrefix: "/a"}, {Method: "GET", PathPrefix: "/a"}}, PlaceholderPrefix: "test_", MaxGrant: "60m"}
	want := Kind{Name: "example", Hosts: []string{"a.example.com", "b.example.com"}, Headers: []string{"authorization", "x-api-key"}, Variables: []string{"A", "Z"}, Ways: []string{"mint", "swap"}, Allow: []Allow{{Method: "GET", PathPrefix: "/a"}, {Method: "POST", PathPrefix: "/b", Host: "b.example.com"}}, PlaceholderPrefix: "test_", MaxGrant: "1h0m0s"}
	got := input.CanonicalScope()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("canonical scope = %+v; want %+v", got, want)
	}
	if !reflect.DeepEqual(got.CanonicalScope(), got) {
		t.Fatal("canonical scope is not idempotent")
	}
	got.Hosts[0] = "changed"
	got.Headers[0] = "changed"
	got.Variables[0] = "changed"
	got.Ways[0] = "changed"
	got.Allow[0].Method = "DELETE"
	if input.Hosts[0] != "B.EXAMPLE.COM" || input.Headers[0] != "X-API-KEY" || input.Variables[0] != "Z" || input.Ways[0] != "swap" || input.Allow[0].Method != "POST" {
		t.Fatal("canonical scope shares mutable slices with input")
	}
	nilScope := Kind{}.CanonicalScope()
	emptyScope := (Kind{Headers: []string{}, Allow: []Allow{}}).CanonicalScope()
	if !reflect.DeepEqual(nilScope.Headers, []string{"authorization"}) || emptyScope.Headers == nil || len(emptyScope.Headers) != 0 || nilScope.Allow != nil || emptyScope.Allow == nil {
		t.Fatalf("nil/default/empty semantics changed: nil=%+v empty=%+v", nilScope, emptyScope)
	}
	fields := map[string]bool{"Name": true, "Hosts": true, "Headers": true, "Variables": true, "Ways": true, "Allow": true, "PlaceholderPrefix": true, "MaxGrant": true}
	typ := reflect.TypeOf(input)
	for i := range typ.NumField() {
		if !fields[typ.Field(i).Name] {
			t.Errorf("new Kind field %s needs a canonical-scope assertion", typ.Field(i).Name)
		}
	}
}
