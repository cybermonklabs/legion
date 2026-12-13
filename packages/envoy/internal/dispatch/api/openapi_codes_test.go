package api

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The captured operations keep their actor and scope refusal codes when their scopes change.
// Authority-only operations are included without treating partial authority coverage as a
// whole-route person action: the captured code booleans, not a new classifier, are the oracle.
func TestEachRouteThatActsAsAPersonKeepsItsErrorCodes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/openapi-person-codes-69dae624.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Operations []struct {
			Path                 string `json:"path"`
			Method               string `json:"method"`
			ActorSessionMismatch bool   `json:"ACTOR_SESSION_MISMATCH"`
			ActorKind            bool   `json:"ACTOR_KIND"`
			OAuthScopeRequired   bool   `json:"OAUTH_SCOPE_REQUIRED"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("read the captured actor codes: %v", err)
	}
	var document struct {
		Paths map[string]map[string]struct {
			openAPIOperationForTest
			OAuthScopes []string `json:"x-oauth-scopes"`
			Authorities []struct {
				Scopes []string `json:"scopes"`
			} `json:"x-authorities"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(renderOpenAPI(t, apiV2), &document); err != nil {
		t.Fatalf("read the emitted /api/v2 document: %v", err)
	}
	// Accept the legacy declaration as well as the resource scopes, so comparisons also run
	// before conversion. This list is independent of the production credential and classifier.
	hasPreservedScope := func(scopes []string) bool {
		for _, scope := range scopes {
			switch scope {
			case "person", "inbox", "asks", "messages", "people", "subscribers",
				"documents", "comments", "credentials", "claims", "results", "approve":
				return true
			}
		}
		return false
	}
	for _, captured := range fixture.Operations {
		name := captured.Method + " " + captured.Path
		t.Run(name, func(t *testing.T) {
			operation, documented := document.Paths[captured.Path][strings.ToLower(captured.Method)]
			if !documented {
				t.Fatalf("the /api/v2 document has no operation %s", name)
			}
			// Only the explicitly freed operations may drop their historical scope-derived
			// codes. Resolve them above even though their codes are no longer preserved.
			// Subscription deletion keeps its separate check for another session's removal.
			switch name {
			case "DELETE /api/v2/artifacts/{id}",
				"PATCH /api/v2/artifacts/{id}",
				"PUT /api/v2/comments/{id}/state",
				"GET /api/v2/users",
				"GET /api/v2/known-sessions",
				"GET /api/v2/issues/{key}/subscribers",
				"GET /api/v2/artifacts/{id}/subscribers",
				"DELETE /api/v2/issues/{key}/subscribers/{session_id}",
				"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}":
				return
			}
			scoped := hasPreservedScope(operation.OAuthScopes)
			for _, authority := range operation.Authorities {
				scoped = scoped || hasPreservedScope(authority.Scopes)
			}
			if !scoped {
				t.Errorf("%s declares no legacy person or resource scope on its whole route or value authorities", name)
			}
			for _, code := range []struct {
				name string
				want bool
			}{
				{"ACTOR_SESSION_MISMATCH", captured.ActorSessionMismatch},
				{"ACTOR_KIND", captured.ActorKind},
				{"OAUTH_SCOPE_REQUIRED", captured.OAuthScopeRequired},
			} {
				if _, listed := operation.RefusalCodes[code.name]; listed != code.want {
					t.Errorf("%s lists %s = %t in x-refusal-codes, want %t from 69dae624", name, code.name, listed, code.want)
				}
			}
		})
	}
}
