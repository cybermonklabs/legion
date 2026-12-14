package main

import (
	"strings"
	"testing"
)

// openAPIFallbackScopes are the routes whose base declares no route scope and whose
// personal-token fallback reads one resource scope; the route index comparison permits each
// one's description to name that scope and no other.
var openAPIFallbackScopes = map[string]string{
	"DELETE /api/v1/artifacts/{id}":        "documents",
	"DELETE /api/v2/artifacts/{id}":        "documents",
	"POST /api/v1/artifacts/{id}/restores": "documents",
	"POST /api/v2/artifacts/{id}/restores": "documents",
}

const openAPIPersonalToken = "a personal token"

// openAPIFallbackScopeNamed reports whether head is base with exactly the listed route's
// ` holding the <scope> scope` inserted after one `a personal token`.
func openAPIFallbackScopeNamed(method, path, base, head string) bool {
	scope, listed := openAPIFallbackScopes[method+" "+path]
	if !listed {
		return false
	}
	inserted := " holding the " + scope + " scope"
	for from := 0; ; {
		found := strings.Index(base[from:], openAPIPersonalToken)
		if found == -1 {
			return false
		}
		at := from + found + len(openAPIPersonalToken)
		if base[:at]+inserted+base[at:] == head {
			return true
		}
		from = at
	}
}

func TestTheRouteIndexAdmitsOnlyTheListedFallbackScopeInADescription(t *testing.T) {
	t.Parallel()
	const base = "Delete a document. A session names itself in actor where its credential proves none; " +
		"a person's own credential - a browser cookie, or a personal token - is that person and names nothing."
	named := func(scope string) string {
		return strings.Replace(base, openAPIPersonalToken, openAPIPersonalToken+" holding the "+scope+" scope", 1)
	}
	for _, row := range []struct {
		name, method, path, head string
		want                     bool
	}{
		{"the listed scope on the v1 delete", "DELETE", "/api/v1/artifacts/{id}", named("documents"), true},
		{"the listed scope on the v2 delete", "DELETE", "/api/v2/artifacts/{id}", named("documents"), true},
		{"the listed scope on the v1 restore", "POST", "/api/v1/artifacts/{id}/restores", named("documents"), true},
		{"the listed scope on the v2 restore", "POST", "/api/v2/artifacts/{id}/restores", named("documents"), true},
		{"the right words on a route not in the list", "PATCH", "/api/v1/artifacts/{id}", named("documents"), false},
		{"a wrong scope on the document delete", "DELETE", "/api/v1/artifacts/{id}", named("comments"), false},
		{"the scope and another edit", "DELETE", "/api/v1/artifacts/{id}", named("documents") + " It needs nothing else.", false},
		{"another edit alone", "DELETE", "/api/v1/artifacts/{id}", strings.Replace(base, "names nothing", "names no one", 1), false},
		{"the scope inserted elsewhere", "DELETE", "/api/v1/artifacts/{id}", strings.Replace(base, "a browser cookie", "a browser cookie holding the documents scope", 1), false},
		{"no change", "DELETE", "/api/v1/artifacts/{id}", base, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := openAPIFallbackScopeNamed(row.method, row.path, base, row.head); got != row.want {
				t.Fatalf("openAPIFallbackScopeNamed(%s %s) = %t, want %t", row.method, row.path, got, row.want)
			}
		})
	}
}
