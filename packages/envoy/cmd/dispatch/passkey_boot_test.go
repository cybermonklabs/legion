package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPasskeyRoutesAnswerWithNoSetting(t *testing.T) {
	// Not parallel: the eleventh-begin rows send a wall-clock burst, and this check boots one
	for _, mode := range []string{"google_under_a_domain", "google_under_a_cognito_group", "dev_sign_in", "header_identity", "iap", "no_sign_in"} {
		t.Run(mode, func(t *testing.T) {
			database := storetest.Open(t)
			origin := passkeyOrigin
			env := map[string]string{
				"DISPATCH_IDENTITY": "cookie", "DISPATCH_INSECURE_COOKIE": "1",
				"DISPATCH_SERVER_URL": origin, "DISPATCH_ADMINS": passkeyAdmin,
			}
			options := dispatchOptions{SigningKey: passkeySigningKey, Env: env, Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"}}
			serves := false
			switch mode {
			case "google_under_a_domain", "google_under_a_cognito_group":
				issuer := newPasskeyIssuer(t)
				env["DISPATCH_SIGNIN_ISSUER"] = issuer.URL()
				env["DISPATCH_SIGNIN_CLIENT_ID"] = cookieClientID
				env["DISPATCH_SIGNIN_CLIENT_SECRET"] = cookieClientSecret
				if mode == "google_under_a_domain" {
					env["DISPATCH_SIGNIN_DOMAIN"] = "example.com"
					env["DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER"] = "1"
				} else {
					env["DISPATCH_SIGNIN_GROUP"] = cookieGroup
				}
				serves = true
			case "dev_sign_in":
				origin = "http://localhost"
				env["DISPATCH_SERVER_URL"] = origin
				env["DISPATCH_DEV_SIGNIN"] = "1"
				options.SigningKey = ""
				serves = true
			case "header_identity":
				env["DISPATCH_IDENTITY"] = "header:X-Dispatch-User"
				env["DISPATCH_IDENTITY_HEADER_TRUSTED"] = "1"
				options.Without = nil
			case "iap":
				env["DISPATCH_IDENTITY"] = "iap"
				env["DISPATCH_IAP_AUDIENCE"] = "/projects/123456789012/global/backendServices/1"
				env["DISPATCH_SIGNIN_DOMAIN"] = "example.com"
			case "no_sign_in":
			}
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
			process.waitHealthy(t)
			t.Logf("%s boot started at %s", mode, process.address())

			const email = "invited@outside.example"
			if _, err := database.Pool.Exec(testwait.Context(t), `
				insert into people (email) values ('owner@example.com');
				insert into projects (key, name, default_assignee) values ('INVITED', 'Invited', 'owner@example.com');
				insert into project_access (project_key, principal_kind, principal, added_by)
				values ('INVITED', 'person', 'invited@outside.example', '{"kind":"user","id":"owner@example.com"}')`); err != nil {
				t.Fatalf("directly list the invited person on this boot's database: %v", err)
			}
			tokenBytes := make([]byte, 32)
			if _, err := rand.Read(tokenBytes); err != nil {
				t.Fatal(err)
			}
			token := base64.RawURLEncoding.EncodeToString(tokenBytes)
			digest := sha256.Sum256(tokenBytes)
			if _, err := database.Pool.Exec(testwait.Context(t), `insert into passkey_links
				(token_sha256, email, made_by, made_at, expires_at) values ($1, $2, $3, now(), now() + interval '7 days')`,
				digest[:], email, passkeyAdmin); err != nil {
				t.Errorf("seed passkey_links on this boot's database: %v", err)
			}

			var forged *http.Cookie
			if !serves {
				var generation int64
				if err := database.Pool.QueryRow(testwait.Context(t), `insert into user_sessions (login) values ($1) returning generation`, email).Scan(&generation); err != nil {
					t.Fatal(err)
				}
				var err error
				forged, err = http.ParseSetCookie(auth.IssueSessionCookie(email, generation, auth.SingleSigningKey(passkeySigningKey), true))
				if err != nil {
					t.Fatal(err)
				}
			}
			before := map[string]int64{}
			if !serves {
				before = bootPasskeyCounts(t, database)
			}

			for _, kind := range []string{"register", "login"} {
				for _, step := range []string{"begin", "finish"} {
					path := "/auth/passkey/" + kind + "/" + step
					body := "{}"
					if kind == "register" && step == "begin" {
						body = encodedBody(t, map[string]string{"token": token})
					}
					answer := passkeyRequest(t, process, origin, http.MethodPost, path, body, nil, "", "")
					want, code := http.StatusServiceUnavailable, "SIGNIN_UNCONFIGURED"
					if serves {
						want, code = http.StatusOK, ""
						if step == "finish" {
							want, code = http.StatusBadRequest, "CEREMONY_EXPIRED"
						}
					}
					if answer.status != want || answer.code() != code {
						t.Errorf("%s answered %s, want %d %s", path, answer, want, code)
					}
					if !serves && len(answer.header.Values("Set-Cookie")) != 0 {
						t.Errorf("%s set a cookie before refusing this identity: %v", path, answer.header.Values("Set-Cookie"))
					}
					if step == "finish" {
						requireNoPasskeySession(t, answer)
					}
					if serves && step == "begin" && answer.status == http.StatusOK {
						options := readCeremonyOptions(t, answer.body)
						passkeyCookie(t, answer, passkeyCeremonyName)
						public, _ := url.Parse(origin)
						if kind == "login" {
							var shape map[string]json.RawMessage
							if err := json.Unmarshal(answer.body, &shape); err != nil {
								t.Fatal(err)
							}
							var keyShape map[string]json.RawMessage
							if err := json.Unmarshal(shape["publicKey"], &keyShape); err != nil {
								t.Fatal(err)
							}
							if options.PublicKey.RPID != public.Hostname() || options.PublicKey.UserVerification != "required" || shape["email"] != nil || keyShape["allowCredentials"] != nil {
								t.Errorf("discoverable login options = %s, want host %s, verified user, no email or allowCredentials", answer.body, public.Hostname())
							}
						} else if options.Email != email || options.PublicKey.User.Name != email || options.PublicKey.RP.ID != public.Hostname() || options.PublicKey.AuthenticatorSelection.ResidentKey != "required" || options.PublicKey.AuthenticatorSelection.UserVerification != "required" {
							t.Errorf("registration options = %s, want invited email %s, host %s and required resident key/user verification", answer.body, email, public.Hostname())
						}
					}
				}
			}
			if !serves {
				for attempt := 1; attempt <= 11; attempt++ {
					answer := passkeyRequest(t, process, origin, http.MethodPost, "/auth/passkey/login/begin", "{}", nil, "", "")
					if answer.status != http.StatusServiceUnavailable || answer.code() != "SIGNIN_UNCONFIGURED" || len(answer.header.Values("Set-Cookie")) != 0 {
						t.Errorf("begin %d from one address answered %s with %v, want 503 SIGNIN_UNCONFIGURED with no Set-Cookie, never 429", attempt, answer, answer.header.Values("Set-Cookie"))
					}
				}
				after := bootPasskeyCounts(t, database)
				for table, count := range before {
					if after[table] != count {
						t.Errorf("503 changed %s: before %d, after %d", table, count, after[table])
					}
				}
				for _, cookie := range []*http.Cookie{nil, forged} {
					answer := passkeyRequest(t, process, origin, http.MethodGet, "/auth/whoami", "", cookie, "", "")
					if answer.status != http.StatusUnauthorized || answer.code() != "NO_IDENTITY" {
						t.Errorf("whoami with signed session present=%t answered %s, want 401 NO_IDENTITY", cookie != nil, answer)
					}
				}
			}
			for _, route := range []struct{ method, path string }{
				{http.MethodPost, "/api/v2/members/" + email + "/passkey-links"},
				{http.MethodDelete, "/api/v2/members/" + email + "/passkey-set"},
			} {
				answer := passkeyRequest(t, process, origin, route.method, route.path, "{}", nil, "", uuid.NewString())
				media, _, err := mime.ParseMediaType(answer.header.Get("Content-Type"))
				if answer.status != http.StatusUnauthorized || answer.code() != "NO_IDENTITY" || err != nil || media != "application/problem+json" {
					t.Errorf("no credential: %s %s answered %s as %q (%v), want 401 NO_IDENTITY as application/problem+json, the refusal media its OpenAPI path declares",
						route.method, route.path, answer, answer.header.Get("Content-Type"), err)
				}
			}
			if mode == "dev_sign_in" {
				started := passkeyRequest(t, process, origin, http.MethodGet, "/auth/_dev/signin?login="+url.QueryEscape(email), "", nil, "", "")
				requirePasskeyStatus(t, started, http.StatusFound, "")
				session := passkeyCookie(t, started, "dsession")
				if _, err := database.Pool.Exec(testwait.Context(t), `update people set signed_in_at = now() - interval '2 hours' where email = $1`, email); err != nil {
					t.Fatal(err)
				}
				person := readPasskeyWhoami(t, process, origin, session)
				if person.Login != email {
					t.Errorf("dev sign-in with no issuer or refresh token was rechecked: %+v", person)
				}
			}
		})
	}
}

func TestPasskeyIPOriginsKeepOrdinarySignInAndRefuseCeremonies(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"http://127.0.0.1", "http://[::1]"} {
		t.Run(origin, func(t *testing.T) {
			database := storetest.Open(t)
			process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
				Env: map[string]string{
					"DISPATCH_IDENTITY": "cookie", "DISPATCH_DEV_SIGNIN": "1",
					"DISPATCH_INSECURE_COOKIE": "1", "DISPATCH_SERVER_URL": origin,
					"DISPATCH_ADMINS": passkeyAdmin,
				},
				Without: []string{"DISPATCH_IDENTITY_HEADER_TRUSTED"},
			})
			process.waitHealthy(t)
			started := passkeyRequest(t, process, origin, http.MethodGet, "/auth/_dev/signin?login="+url.QueryEscape(passkeyAdmin), "", nil, "", "")
			requirePasskeyStatus(t, started, http.StatusFound, "")
			session := passkeyCookie(t, started, "dsession")
			if person := readPasskeyWhoami(t, process, origin, session); person.Login != passkeyAdmin {
				t.Fatalf("ordinary sign-in at an IP origin read %+v, want %s", person, passkeyAdmin)
			}
			members := passkeyRequest(t, process, origin, http.MethodGet, "/api/v2/members", "", session, "", "")
			requirePasskeyStatus(t, members, http.StatusOK, "")
			var listed struct {
				Items []struct {
					Email string `json:"email"`
				} `json:"items"`
				Total int `json:"total"`
			}
			if err := json.Unmarshal(members.body, &listed); err != nil || listed.Total != 1 || len(listed.Items) != 1 || listed.Items[0].Email != passkeyAdmin {
				t.Fatalf("ordinary member API after sign-in = %s, decode %v; want only %s", members.body, err, passkeyAdmin)
			}
			before := bootPasskeyCounts(t, database)
			for _, kind := range []string{"register", "login"} {
				answer := passkeyRequest(t, process, origin, http.MethodPost, "/auth/passkey/"+kind+"/begin", "{}", nil, "", "")
				requirePasskeyStatus(t, answer, http.StatusBadRequest, "PASSKEY_REFUSED")
				if cookies := answer.header.Values("Set-Cookie"); len(cookies) != 0 {
					t.Errorf("an unusable RP set a challenge cookie: %v", cookies)
				}
			}
			for table, after := range bootPasskeyCounts(t, database) {
				if after != before[table] {
					t.Errorf("refused ceremonies changed %s from %d to %d", table, before[table], after)
				}
			}
			if person := readPasskeyWhoami(t, process, origin, session); person.Login != passkeyAdmin {
				t.Errorf("refused ceremonies ended the ordinary session: %+v", person)
			}
		})
	}
}

func bootPasskeyCounts(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for table, query := range map[string]string{
		"passkey_links":      "select count(*) from passkey_links",
		"passkeys":           "select count(*) from passkeys",
		"passkey handles":    "select count(*) from people where passkey_handle is not null",
		"passkey_ceremonies": "select count(*) from passkey_ceremonies",
		"user_sessions":      "select count(*) from user_sessions",
	} {
		var count int64
		if err := database.Pool.QueryRow(testwait.Context(t), query).Scan(&count); err != nil {
			t.Errorf("count %s on this boot's database: %v", table, err)
			continue
		}
		counts[table] = count
	}
	return counts
}
