package proxyrules

import (
	"reflect"
	"testing"
)

func TestCanonicalScope(t *testing.T) {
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
	for _, c := range []struct {
		name    string
		in      Kind
		headers []string
		allow   []Allow
	}{
		{"absent headers mean authorization and absent allow means any path", Kind{}, []string{"authorization"}, nil},
		{"empty headers mean none and empty allow means no path", Kind{Headers: []string{}, Allow: []Allow{}}, []string{}, []Allow{}},
	} {
		got := c.in.CanonicalScope()
		if !reflect.DeepEqual(got.Headers, c.headers) || !reflect.DeepEqual(got.Allow, c.allow) {
			t.Errorf("%s: canonical scope headers %#v allow %#v; want %#v and %#v", c.name, got.Headers, got.Allow, c.headers, c.allow)
		}
	}
}

func TestCanonicalScopeDistinguishesExactRoutes(t *testing.T) {
	exact := Allow{Method: "GET", PathExact: "/v1/item"}
	empty := Allow{Method: "GET", PathExact: "/v1/item", QueryExact: NewExactQuery("")}
	query := Allow{Method: "GET", PathExact: "/v1/item", QueryExact: NewExactQuery("view=full")}
	elsewhere := Allow{Method: "GET", PathExact: "/v1/other"}
	prefix := Allow{Method: "GET", PathPrefix: "/v1/item"}
	first := Kind{Allow: []Allow{prefix, query, exact, elsewhere, empty, query}}
	second := Kind{Allow: []Allow{query, empty, elsewhere, exact, prefix}}
	if a, b := first.CanonicalScope(), second.CanonicalScope(); !reflect.DeepEqual(a, b) || len(a.Allow) != 5 {
		t.Errorf("canonical scopes disagree or lost a route: %+v, %+v", a.Allow, b.Allow)
	}
}
