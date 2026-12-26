package oauthstore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	brokerstore "github.com/sjawhar/envoy/internal/cipher/store"
)

// claimsRun is a result entry's run, every field in the form ParseCIRun reads.
var claimsRun = oauthwire.CIRun{
	Repository: "example-org/example-repo", WorkflowRef: "example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/main",
	JobWorkflowSHA: "89abcdef0123456789abcdef0123456789abcdef", Ref: "refs/heads/topic", SHA: "0123456789abcdef0123456789abcdef01234567",
	EventName: "push", RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97",
}

// claimsCase is one set of claims each store is asked to keep.
type claimsCase struct {
	name   string
	claims oauthwire.Claims
}

// claimsCases are every claim held at once, the claims a writer holds empty, and the claims a
// session that holds them does not: each names the live launcher credential, which a machine
// login's rows require.
func claimsCases(credential string) []claimsCase {
	scopes, none := []string{oauthwire.ScopePerson}, []string{}
	return []claimsCase{{
		name: "every claim held",
		claims: oauthwire.Claims{
			Session: "implementer-g1", Person: "ada@example.com", Service: "example-service",
			Machine: "example-fleet@example-project.iam.gserviceaccount.com", ProjectScope: oauthwire.ProjectScopeNamed,
			Projects: []string{"ACME", "BETA"}, LegacyProject: "ACME", AccountIssuer: "https://accounts.google.com",
			AccountSubject: "109000000000000000001", CredentialCreatedAt: 1794900000, AsOf: "2026-11-18T09:30:00.123456Z",
			HeldFor: "ada@example.com",
			CI:      &claimsRun, CredentialID: credential, Operator: "ada@example.com", RecordID: "22222222-3333-4444-8555-666666666666",
			Host: "example-host", DispatchScopes: &scopes,
			Act:           &oauthwire.Actor{Subject: "109000000000000000002", ClientID: "example-client", Act: &oauthwire.Actor{Subject: "prior-actor"}},
			PersonPod:     true,
			SandboxUID:    "sandbox-uid-1",
			Introspectors: []string{"kubernetes:system:serviceaccount:example-ns:example-dispatch", "kubernetes:system:serviceaccount:example-ns:example-listener"},
		},
	}, {
		name: "claims held empty",
		claims: oauthwire.Claims{ProjectScope: oauthwire.ProjectScopeNone, Projects: []string{}, CredentialID: credential,
			RecordID: "22222222-3333-4444-8555-666666666666", DispatchScopes: &none},
	}, {
		name:   "claims missing",
		claims: oauthwire.Claims{CredentialID: credential},
	}}
}

// claimsStore is one of the stores a token session's claims are kept in: write keeps claims
// under id, and the claims read back through that store's own read and the stored object its row
// holds are answered.
type claimsStore struct {
	name  string
	write func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any)
}

// claimsStores are the default (a machine login's *oauth2.DefaultSession) and exchange sessions,
// an ordinary and a narrowed access token, a refresh token, a device code, and the approve and
// result minted grants.
func claimsStores(s *oauthstore.Store, pool *pgxpool.Pool, credential string) []claimsStore {
	stored := func(t *testing.T, ctx context.Context, query, id string) map[string]any {
		t.Helper()
		var raw []byte
		if err := pool.QueryRow(ctx, query, id).Scan(&raw); err != nil {
			t.Fatalf("read the stored claims: %v", err)
		}
		var object map[string]any
		if err := json.Unmarshal(raw, &object); err != nil {
			t.Fatalf("decode the stored claims %s: %v", raw, err)
		}
		return object
	}
	exchanged := func(t *testing.T, id string, claims oauthwire.Claims, read bool) *oauth2.Request {
		t.Helper()
		request := exchangeRequest(t, s, id)
		session := request.Session.(*oauthstore.ExchangeSession)
		session.Extra = map[string]any{}
		session.SetClaims(claims)
		if read {
			request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
			request.GrantScope(oauthwire.ScopeRead)
		}
		return request
	}
	readExchanged := func(t *testing.T, ctx context.Context, id string) oauthwire.Claims {
		t.Helper()
		back := oauthstore.NewExchangeSession()
		if _, err := s.GetAccessTokenSession(ctx, id, back); err != nil {
			t.Fatalf("GetAccessTokenSession: %v", err)
		}
		claims, err := back.Claims()
		if err != nil {
			t.Fatalf("the read claims do not read: %v", err)
		}
		return claims
	}
	readDefault := func(t *testing.T, extra map[string]any) oauthwire.Claims {
		t.Helper()
		claims, err := oauthwire.ReadClaims(extra)
		if err != nil {
			t.Fatalf("the read claims do not read: %v", err)
		}
		return claims
	}
	grant := func(id string, claims oauthwire.Claims) oauthstore.MintedGrant {
		return oauthstore.MintedGrant{
			ID: uuid.NewString(), PlaceholderSHA256: "hash-" + id, Subject: "person:ada@example.com", Session: "implementer-g1",
			Principal: "person:ada@example.com", Scopes: []string{oauthwire.ScopeApprove}, Claims: claims,
			ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond), EntryDigest: entryDigest,
		}
	}
	return []claimsStore{{
		name: "a machine login's access token (default session)",
		write: func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any) {
			request := tokenRequest(t, s, id, credential)
			request.Session.(*oauth2.DefaultSession).Extra = claims.Extra()
			if err := s.CreateAccessTokenSession(ctx, id, request); err != nil {
				t.Fatalf("CreateAccessTokenSession: %v", err)
			}
			back := &oauth2.DefaultSession{}
			if _, err := s.GetAccessTokenSession(ctx, id, back); err != nil {
				t.Fatalf("GetAccessTokenSession: %v", err)
			}
			return readDefault(t, back.Extra), stored(t, ctx, `select request #> '{session,extra}' from oauth_access_tokens where signature = $1`, id)
		},
	}, {
		name: "an exchanged access token (exchange session)",
		write: func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any) {
			if err := s.CreateAccessTokenSession(ctx, id, exchanged(t, id, claims, false)); err != nil {
				t.Fatalf("CreateAccessTokenSession: %v", err)
			}
			return readExchanged(t, ctx, id), stored(t, ctx, `select request #> '{session,extra}' from oauth_access_tokens where signature = $1`, id)
		},
	}, {
		name: "a narrowed access token",
		write: func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any) {
			if err := s.CreateAccessTokenSession(ctx, id, exchanged(t, id, claims, true)); err != nil {
				t.Fatalf("CreateAccessTokenSession of a narrowed token: %v", err)
			}
			return readExchanged(t, ctx, id), stored(t, ctx, `select request #> '{session,extra}' from oauth_narrowed_access_tokens where signature = $1`, id)
		},
	}, {
		name: "a refresh token",
		write: func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any) {
			request := tokenRequest(t, s, id, credential)
			request.Session.(*oauth2.DefaultSession).Extra = claims.Extra()
			if err := s.CreateRefreshTokenSession(ctx, id, "", request); err != nil {
				t.Fatalf("CreateRefreshTokenSession: %v", err)
			}
			back := &oauth2.DefaultSession{}
			if _, err := s.GetRefreshTokenSession(ctx, id, back); err != nil {
				t.Fatalf("GetRefreshTokenSession: %v", err)
			}
			return readDefault(t, back.Extra), stored(t, ctx, `select request #> '{session,extra}' from oauth_refresh_tokens where signature = $1`, id)
		},
	}, {
		name: "a device code",
		write: func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any) {
			request := deviceRequest(t, s, id, time.Now().Add(time.Hour))
			request.GetSession().(*oauth2.DefaultSession).Extra = claims.Extra()
			if err := s.CreateDeviceCodeSession(ctx, id, request); err != nil {
				t.Fatalf("CreateDeviceCodeSession: %v", err)
			}
			back, err := s.GetDeviceCodeSession(ctx, id, nil)
			if err != nil {
				t.Fatalf("GetDeviceCodeSession: %v", err)
			}
			return readDefault(t, back.GetSession().(*oauth2.DefaultSession).Extra),
				stored(t, ctx, `select request #> '{session,extra}' from oauth_device_codes where signature = $1`, id)
		},
	}, {
		name: "an approve grant",
		write: func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any) {
			written, err := s.CreateApproveGrant(ctx, grant(id, claims), credential, "placeholder-"+id)
			if err != nil {
				t.Fatalf("CreateApproveGrant: %v", err)
			}
			back, err := oauthstore.ApproveGrants{Store: s}.MintedByID(ctx, written.ID)
			if err != nil {
				t.Fatalf("MintedByID: %v", err)
			}
			return back.Claims, stored(t, ctx, `select extra from approve_grants where id = $1::uuid`, written.ID)
		},
	}, {
		name: "a result grant",
		write: func(t *testing.T, ctx context.Context, id string, claims oauthwire.Claims) (oauthwire.Claims, map[string]any) {
			written := grant(id, claims)
			written.Scopes = []string{oauthwire.ScopeResults}
			if err := s.CreateResultGrant(ctx, written); err != nil {
				t.Fatalf("CreateResultGrant: %v", err)
			}
			back, err := s.ResultGrants().MintedByID(ctx, written.ID)
			if err != nil {
				t.Fatalf("MintedByID: %v", err)
			}
			return back.Claims, stored(t, ctx, `select extra from result_grants where id = $1::uuid`, written.ID)
		},
	}}
}

// TestEveryClaimRoundTripsThroughTheStore: each store a token session's claims are kept in keeps
// them whole. Each case's claims are written through the one writer, stored by the store's own
// write, read back by its own read out of Postgres, where JSON decodes every number as a float64,
// and read through the one reader: every claim reads back as it was written, projects a []string
// and the credential's creation time an int64, each missing claim missing and each empty one
// empty. The row holds them in their stored form: the object the writer writes, projects as their
// joined string and the time as a number.
//
// Control: drop one claim from oauthwire.Claims.WriteExtra or ReadClaims; every store fails the
// case that holds it.
func TestEveryClaimRoundTripsThroughTheStore(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	ctx = pinIssuer(t, s, ctx)
	credential := newCredential(t, pool)
	for _, store := range claimsStores(s, pool, credential) {
		for i, c := range claimsCases(credential) {
			t.Run(store.name+"/"+c.name, func(t *testing.T) {
				read, stored := store.write(t, ctx, fmt.Sprintf("claims-%s-%d", uuid.NewString(), i), c.claims)
				if !reflect.DeepEqual(read, c.claims) {
					t.Errorf("the claims read back as %#v, want %#v", read, c.claims)
				}
				raw, err := json.Marshal(c.claims.Extra())
				if err != nil {
					t.Fatal(err)
				}
				var want map[string]any
				if err := json.Unmarshal(raw, &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(stored, want) {
					t.Errorf("the row stores %#v, want the stored form %s", stored, raw)
				}
				if c.claims.Projects != nil {
					if _, joined := stored[oauthwire.ClaimProjects].(string); !joined {
						t.Errorf("the row stores projects as %#v, want their joined string", stored[oauthwire.ClaimProjects])
					}
				}
				if c.claims.CredentialCreatedAt != 0 {
					if _, number := stored[oauthwire.ClaimCredentialCreatedAt].(float64); !number {
						t.Errorf("the row stores the credential's creation time as %#v, want a number", stored[oauthwire.ClaimCredentialCreatedAt])
					}
				}
			})
		}
	}
}

// existingShape is the stored claims form written by oauth.Provider.decide and writeProjectScope
// (session, person and service always, the machine only beside an actor, project_scope, projects
// as their joined string and a named token's one project under project), personSignIn and
// approverAccount (the account, and the credential's creation time as Unix seconds),
// machineCredential and its neighbours (credential_id), machine.Service.decideDevice (record_id,
// operator, host, and a Dispatch sign-in's dispatch_scopes as a list), the library's
// SetClaimActor (act), a result entry's run (ci), a person's pod's mark (person_pod as true), a
// bound entry's listed callers (introspectors as their space-joined names) and the enrolled-key
// rule's holder (held_for). The values are neutral examples with the stored JSON types. typed is
// what each reads as.
type existingShape struct {
	name, stored string
	typed        oauthwire.Claims
}

func existingShapes() []existingShape {
	scopes := []string{oauthwire.ScopePerson}
	return []existingShape{{
		name:   "a pod's named token, its one project under the legacy claim too",
		stored: `{"session":"implementer-g1","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME","project":"ACME"}`,
		typed: oauthwire.Claims{Session: "implementer-g1", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed,
			Projects: []string{"ACME"}, LegacyProject: "ACME"},
	}, {
		name:   "a read entry's token",
		stored: `{"session":"reader-1","person":"","service":"example-reader","project_scope":"none","projects":""}`,
		typed:  oauthwire.Claims{Session: "reader-1", Service: "example-reader", ProjectScope: oauthwire.ProjectScopeNone, Projects: []string{}},
	}, {
		name: "a person's sign-in on a machine",
		stored: `{"session":"ada-box-1","person":"ada@example.com","service":"","machine":"example-fleet@example-project.iam.gserviceaccount.com",` +
			`"project_scope":"person","projects":"ACME BETA","account_issuer":"https://accounts.google.com","account_subject":"109000000000000000001",` +
			`"credential_created_at":1794900000,"credential_id":"11111111-2222-4333-8444-555555555555","act":{"sub":"109000000000000000002"}}`,
		typed: oauthwire.Claims{Session: "ada-box-1", Person: "ada@example.com", Machine: "example-fleet@example-project.iam.gserviceaccount.com",
			ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME", "BETA"}, AccountIssuer: "https://accounts.google.com",
			AccountSubject: "109000000000000000001", CredentialCreatedAt: 1794900000, CredentialID: "11111111-2222-4333-8444-555555555555",
			Act: &oauthwire.Actor{Subject: "109000000000000000002"}},
	}, {
		name:   "a token narrowed to reading at a cut",
		stored: `{"session":"ada-read","person":"ada@example.com","service":"","project_scope":"read-person","projects":"","as_of":"2026-11-18T09:30:00.123456Z"}`,
		typed: oauthwire.Claims{Session: "ada-read", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeReadPerson,
			Projects: []string{}, AsOf: "2026-11-18T09:30:00.123456Z"},
	}, {
		name: "a result entry's run",
		stored: `{"session":"ci-results:example-org/example-repo/.github/workflows/ci-results.yaml","person":"ada@example.com","service":"",` +
			`"project_scope":"results","projects":"ACME","ci":{"repository":"example-org/example-repo",` +
			`"workflow_ref":"example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/main",` +
			`"job_workflow_sha":"89abcdef0123456789abcdef0123456789abcdef","ref":"refs/heads/topic",` +
			`"sha":"0123456789abcdef0123456789abcdef01234567","event_name":"push","run_id":"7","run_attempt":"1",` +
			`"runner_environment":"github-hosted","check_run_id":"97"}}`,
		typed: oauthwire.Claims{Session: "ci-results:example-org/example-repo/.github/workflows/ci-results.yaml", Person: "ada@example.com",
			ProjectScope: oauthwire.ProjectScopeResults, Projects: []string{"ACME"}, CI: &claimsRun},
	}, {
		name: "a Dispatch sign-in's approval",
		stored: `{"record_id":"22222222-3333-4444-8555-666666666666","operator":"ada@example.com","host":"example-host",` +
			`"credential_id":"11111111-2222-4333-8444-555555555555","dispatch_scopes":["person"]}`,
		typed: oauthwire.Claims{RecordID: "22222222-3333-4444-8555-666666666666", Operator: "ada@example.com", Host: "example-host",
			CredentialID: "11111111-2222-4333-8444-555555555555", DispatchScopes: &scopes},
	}, {
		name:   "a token an exchange decided before the list, with no projects claim",
		stored: `{"session":"old-1","person":"ada@example.com","service":"","project_scope":"person"}`,
		typed:  oauthwire.Claims{Session: "old-1", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson},
	}, {
		name:   "a person's pod's token",
		stored: `{"session":"agent-1","person":"ada@example.com","person_pod":true,"service":"","project_scope":"person","projects":""}`,
		typed: oauthwire.Claims{Session: "agent-1", Person: "ada@example.com", PersonPod: true, ProjectScope: oauthwire.ProjectScopePerson,
			Projects: []string{}},
	}, {
		name: "a person's pod's token attested to its controller Sandbox",
		stored: `{"session":"agent-2","person":"ada@example.com","person_pod":true,"sandbox_uid":"sandbox-uid-1","service":"",` +
			`"project_scope":"person","projects":""}`,
		typed: oauthwire.Claims{Session: "agent-2", Person: "ada@example.com", PersonPod: true, SandboxUID: "sandbox-uid-1",
			ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{}},
	}, {
		name: "a read entry's token bound to two listed callers",
		stored: `{"session":"reader-1","person":"","service":"example-reader","project_scope":"none","projects":"",` +
			`"introspectors":"kubernetes:system:serviceaccount:example-ns:example-dispatch kubernetes:system:serviceaccount:example-ns:example-listener"}`,
		typed: oauthwire.Claims{Session: "reader-1", Service: "example-reader", ProjectScope: oauthwire.ProjectScopeNone, Projects: []string{},
			Introspectors: []string{"kubernetes:system:serviceaccount:example-ns:example-dispatch", "kubernetes:system:serviceaccount:example-ns:example-listener"}},
	}, {
		name: "an agent box's token traded under its person's session name, held to that person",
		stored: `{"session":"ada-box-1","person":"","service":"example-fleet@example-project.iam.gserviceaccount.com",` +
			`"project_scope":"person","projects":"","held_for":"ada@example.com"}`,
		typed: oauthwire.Claims{Session: "ada-box-1", Service: "example-fleet@example-project.iam.gserviceaccount.com",
			ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{}, HeldFor: "ada@example.com"},
	}}
}

// TestANewClaimsWriterIsReadByTheExistingStoredShape: the typed boundary changes no stored form,
// in either direction, through Postgres.
//
//   - A row the earlier broker stored reads through the one reader as the claims it meant: each
//     existing shape, stored as it was, reads back typed, a named token's legacy project and a
//     token with no projects claim among them.
//   - A row the one writer stores is the existing shape itself, compared as jsonb, with projects a
//     JSON string: a broker already deployed reads its projects only as their string
//     (introspectionAnswer refuses any other type as ErrStoredClaimMalformed), so this is
//     what keeps a rolling update readable on both sides.
//   - The SQL that reads a stored claim by its path reads the writer's rows: KeyHoldsReadToken
//     finds a read entry's token by its project_scope, the sign-in revoke (endSignInTokensSQL,
//     through store.RevokePersonSignInTx) ends a sign-in's token by its person, and migration
//     0048's trigger refuses a change to a token's recorded account or creation time and lets an
//     update that keeps them pass.
//
// Control: make Claims.WriteExtra store projects as a list (extra[ClaimProjects] =
// slices.Clone(c.Projects)); the jsonb comparison and the string check fail.
func TestANewClaimsWriterIsReadByTheExistingStoredShape(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	ctx = pinIssuer(t, s, ctx)
	write := func(t *testing.T, signature, thumbprint string, extra map[string]any) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
			values ('11111111-2222-4333-8444-555555555555', 'ada@example.com', 'example-host', 'thumbprint-of-the-shapes-credential', '{}'::jsonb, now() + interval '30 days')
			on conflict (id) do nothing`); err != nil {
			t.Fatalf("insert the shapes' launcher credential: %v", err)
		}
		request := exchangeRequest(t, s, signature)
		session := request.Session.(*oauthstore.ExchangeSession)
		session.Extra = extra
		if thumbprint != "" {
			session.JWKThumbprint = thumbprint
		}
		if err := s.CreateAccessTokenSession(ctx, signature, request); err != nil {
			t.Fatalf("CreateAccessTokenSession: %v", err)
		}
	}
	for i, shape := range existingShapes() {
		t.Run(shape.name, func(t *testing.T) {
			var existing map[string]any
			if err := json.Unmarshal([]byte(shape.stored), &existing); err != nil {
				t.Fatal(err)
			}
			old := fmt.Sprintf("existing-%d", i)
			write(t, old, "", existing)
			back := oauthstore.NewExchangeSession()
			if _, err := s.GetAccessTokenSession(ctx, old, back); err != nil {
				t.Fatalf("GetAccessTokenSession: %v", err)
			}
			if read, err := back.Claims(); err != nil || !reflect.DeepEqual(read, shape.typed) {
				t.Errorf("the existing shape reads as %#v, %v; want %#v", read, err, shape.typed)
			}
			written := fmt.Sprintf("written-%d", i)
			write(t, written, "", shape.typed.Extra())
			var same bool
			var stored, projectsType string
			if err := pool.QueryRow(ctx, `select (request #> '{session,extra}') = $2::jsonb, (request #> '{session,extra}')::text,
				coalesce(jsonb_typeof(request #> '{session,extra,projects}'), 'missing') from oauth_access_tokens where signature = $1`,
				written, shape.stored).Scan(&same, &stored, &projectsType); err != nil {
				t.Fatalf("read the written row: %v", err)
			}
			if !same {
				t.Errorf("the writer stores %s, want the existing shape %s, which a deployed broker reads", stored, shape.stored)
			}
			if shape.typed.Projects != nil && projectsType != "string" {
				t.Errorf("the writer stores projects as a JSON %s, and a deployed broker reads them only as their string", projectsType)
			}
		})
	}
	t.Run("KeyHoldsReadToken finds the writer's read token", func(t *testing.T) {
		write(t, "written-read-token", "read-token-key", existingShapes()[1].typed.Extra())
		for key, want := range map[string]bool{"read-token-key": true, "no-token-key": false} {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			held, err := oauthstore.KeyHoldsReadToken(ctx, tx, key)
			_ = tx.Rollback(ctx)
			if err != nil || held != want {
				t.Errorf("KeyHoldsReadToken(%s) = %t, %v; want %t", key, held, err, want)
			}
		}
	})
	t.Run("a sign-in's revoke ends the writer's token by its person", func(t *testing.T) {
		signIn := existingShapes()[2].typed
		const boxKey = "signInBoxKeyThumbprint00000000000000000000A"
		write(t, "written-sign-in", boxKey, signIn.Extra())
		ended := revokeSignIn(t, ctx, pool, signIn.Person, boxKey)
		var active bool
		if err := pool.QueryRow(ctx, `select active from oauth_access_tokens where signature = 'written-sign-in'`).Scan(&active); err != nil {
			t.Fatal(err)
		}
		if ended != 1 || active {
			t.Errorf("the revoke ended %d tokens and left the writer's token active %t; want it ended", ended, active)
		}
	})
	t.Run("the recorded account and creation time cannot change", func(t *testing.T) {
		write(t, "written-account", "account-key", existingShapes()[2].typed.Extra())
		for _, c := range []struct {
			name, set string
			refused   bool
		}{
			{"another subject", `jsonb_set(request, '{session,extra,account_subject}', '"109000000000000000009"')`, true},
			{"another creation time", `jsonb_set(request, '{session,extra,credential_created_at}', '1794900001')`, true},
			{"the same creation time", `jsonb_set(request, '{session,extra,credential_created_at}', '1794900000')`, false},
		} {
			_, err := pool.Exec(ctx, `update oauth_access_tokens set request = `+c.set+` where signature = 'written-account'`)
			if refused := err != nil; refused != c.refused {
				t.Errorf("the update of %s answered %v, want refused %t", c.name, err, c.refused)
			}
		}
	})
}

// revokeSignIn records a sign-in of person on box key thumbprint and revokes it, as a person's
// revoke does (store.RevokePersonSignInTx, which ends the sign-in's tokens through
// endSignInTokensSQL), answering how many tokens the revoke ended.
func revokeSignIn(t *testing.T, ctx context.Context, pool *pgxpool.Pool, person, thumbprint string) int {
	t.Helper()
	var id string
	if err := pool.QueryRow(ctx, `insert into person_signins (person, thumbprint, machine_account) values ($1, $2, $3) returning id::text`,
		person, thumbprint, "example-fleet@example-project.iam.gserviceaccount.com").Scan(&id); err != nil {
		t.Fatalf("insert the sign-in: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	revoked, ended, err := brokerstore.RevokePersonSignInTx(ctx, tx, id, person)
	if err != nil || revoked != thumbprint {
		t.Fatalf("RevokePersonSignInTx = %q, %d, %v; want the sign-in's key revoked", revoked, ended, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ended
}
