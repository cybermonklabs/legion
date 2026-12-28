package oauthstore_test

import (
	"context"
	"reflect"
	"testing"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestTheClaimsOfAStoredTokenAreRewrittenAndNothingElseOfIt(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	ctx = pinIssuer(t, s, ctx)
	for _, row := range []struct{ name, table, scope string }{
		{"ordinary", "oauth_access_tokens", oauthwire.Scope},
		{"narrowed", "oauth_narrowed_access_tokens", oauthwire.ScopeRead},
	} {
		t.Run(row.name, func(t *testing.T) {
			minted := func(id string) *oauth2.Request {
				t.Helper()
				request := exchangeRequest(t, s, id)
				request.SetRequestedScopes([]string{row.scope})
				request.GrantedScope = oauth2.Arguments{row.scope}
				request.Session.(*oauthstore.ExchangeSession).JWKThumbprint = "thumbprint-" + id
				if err := s.CreateAccessTokenSession(ctx, id, request); err != nil {
					t.Fatalf("store the token %s: %v", id, err)
				}
				return request
			}
			named, other := "named-"+row.name, "other-"+row.name
			request := minted(named)
			minted(other)
			otherBefore, otherClaims := tokenRow(t, ctx, pool, row.table, other)
			before, _ := tokenRow(t, ctx, pool, row.table, named)

			session := request.Session.(*oauthstore.ExchangeSession)
			claims, err := session.Claims()
			if err != nil {
				t.Fatal(err)
			}
			claims.Path, claims.Programs = "native", []string{"legacy", "native"}
			session.SetClaims(claims)
			if err := s.SetAccessTokenClaims(ctx, named, request); err != nil {
				t.Fatalf("SetAccessTokenClaims: %v", err)
			}

			after, stored := tokenRow(t, ctx, pool, row.table, named)
			if stored["envoy_path"] != "native" || stored["envoy_paths"] != "legacy native" || stored["session"] != "implementer-g1" {
				t.Errorf("the row's claims are %v, want the session's claims with the path in them", stored)
			}
			if after != before {
				t.Errorf("the rewrite left the row %s, want everything but its claims as it was, %s", after, before)
			}
			if again, claims := tokenRow(t, ctx, pool, row.table, other); again != otherBefore || !reflect.DeepEqual(claims, otherClaims) {
				t.Errorf("the rewrite changed another token's row to %s with the claims %v", again, claims)
			}
			if err := s.SetAccessTokenClaims(ctx, "no-such-token", request); err == nil {
				t.Error("the rewrite of a token that no row holds answered no error, and its answer would name a path that the token does not carry")
			}
		})
	}
}

// tokenRow is the stored row of the token whose signature is signature, in table: every column with
// the claims taken out of its request, as text, and those claims.
func tokenRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table, signature string) (string, map[string]any) {
	t.Helper()
	var rest string
	var claims map[string]any
	if err := pool.QueryRow(ctx, `select (to_jsonb(row) #- '{request,session,extra}')::text, row.request #> '{session,extra}'
		from `+table+` row where signature = $1`, signature).Scan(&rest, &claims); err != nil {
		t.Fatalf("read the row of %s: %v", signature, err)
	}
	return rest, claims
}
