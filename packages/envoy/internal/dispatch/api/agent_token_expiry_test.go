package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const tokenExpiryLogin = "alice"

type tokenKind struct {
	name   string
	scopes []string
	table  string
}

var tokenKinds = []tokenKind{
	{name: "a token that writes", scopes: []string{model.ScopePerson}, table: "agent_tokens"},
	{name: "a read-only token", scopes: []string{model.ScopeRead}, table: "agent_read_tokens"},
}

var tokenRouteVersions = []string{"/api/v1", "/api/v2"}

func mintRequest(t *testing.T, handler http.Handler, pattern, login, name string, scopes []string, expiresAt *time.Time) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"name": name, "scopes": scopes}
	if expiresAt != nil {
		body["expires_at"] = timestampValue(*expiresAt)
	}
	return dispatchRequest(t, handler, http.MethodPost, pattern, body, login)
}

func mintTokenAt(t *testing.T, handler http.Handler, pattern, login, name string, scopes []string, expiresAt *time.Time) agentTokenResponse {
	t.Helper()
	minted := mintRequest(t, handler, pattern, login, name, scopes, expiresAt)
	if minted.Code != http.StatusCreated {
		t.Fatalf("POST %s as %s for %q: status=%d body=%s", pattern, login, name, minted.Code, minted.Body.String())
	}
	return decodeBody[agentTokenResponse](t, minted)
}

func listedTokens(t *testing.T, handler http.Handler, prefix, login string) []agentTokenRow {
	t.Helper()
	target := prefix + "/me/agent-tokens"
	if prefix == "/api/v2" {
		target += "?limit=200"
	}
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	if prefix == "/api/v2" {
		return decodeBody[page[agentTokenRow]](t, response).Items
	}
	return decodeBody[[]agentTokenRow](t, response)
}

func listedToken(t *testing.T, handler http.Handler, prefix, login, id string) agentTokenRow {
	t.Helper()
	for _, token := range listedTokens(t, handler, prefix, login) {
		if token.ID == id {
			return token
		}
	}
	t.Fatalf("GET %s/me/agent-tokens as %s lists no token %s", prefix, login, id)
	return agentTokenRow{}
}

func databaseLater(t *testing.T, database *store.Store, at time.Time, interval string) time.Time {
	t.Helper()
	var later time.Time
	if err := database.Pool.QueryRow(context.Background(), `select $1::timestamptz + $2::interval`, at, interval).Scan(&later); err != nil {
		t.Fatalf("add %s to %s on the database's clock: %v", interval, timestampValue(at), err)
	}
	return later
}

func databaseClockAt(t *testing.T, database *store.Store, at time.Time) *store.Store {
	t.Helper()
	ctx := context.Background()
	at = at.UTC().Truncate(time.Microsecond)
	schema := "clock_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := database.Pool.Exec(ctx, "create schema "+schema); err != nil {
		t.Fatalf("create the clock's schema: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(
		`create function %s.now() returns timestamptz language sql stable as $$ select '%s'::timestamptz $$`,
		schema, at.Format(time.RFC3339Nano))); err != nil {
		t.Fatalf("create the clock's now(): %v", err)
	}
	pinned := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = schema + ", public, pg_catalog"
	})
	if now := databaseNow(t, pinned.Pool); !now.Equal(at) {
		t.Fatalf("the pinned clock reads %s, want %s", timestampValue(now), timestampValue(at))
	}
	return pinned
}

func setTokenExpiry(t *testing.T, database *store.Store, kind tokenKind, id string, expiresAt time.Time) {
	t.Helper()
	moved, err := database.Pool.Exec(context.Background(), `update `+kind.table+` set expires_at = $2 where id = $1`, id, expiresAt)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("move the expiry of %s %s to %s: %v (%d rows)", kind.name, id, timestampValue(expiresAt), err, moved.RowsAffected())
	}
}

// A mint that names no expiry gets one 90 days after the mint: the mint of each version, of a
// token that writes and of a read-only one, answers an expires_at 90 days after its created_at by
// the database's own arithmetic, and the list of each version answers the same.
func TestAMintThatNamesNoExpiryGetsNinetyDays(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, version := range tokenRouteVersions {
		for _, kind := range tokenKinds {
			t.Run(version+", "+kind.name, func(t *testing.T) {
				minted := mintTokenAt(t, handler, version+"/me/agent-tokens", tokenExpiryLogin, version+", "+kind.name, kind.scopes, nil)
				want := databaseLater(t, database, minted.CreatedAt, "90 days")
				if !minted.ExpiresAt.Equal(want) {
					t.Errorf("the mint answered expires_at %s for created_at %s, want 90 days after it, %s",
						timestampValue(minted.ExpiresAt), timestampValue(minted.CreatedAt), timestampValue(want))
				}
				for _, list := range tokenRouteVersions {
					if listed := listedToken(t, handler, list, tokenExpiryLogin, minted.ID); !listed.ExpiresAt.Equal(want) {
						t.Errorf("GET %s/me/agent-tokens lists expires_at %s, want %s", list, timestampValue(listed.ExpiresAt), timestampValue(want))
					}
				}
			})
		}
	}
}

// A mint may name the token's expiry as expires_at: the mint of each version, of a token that
// writes and of a read-only one, that names an expiry 10 days ahead answers that time to the
// microsecond, and the list of each version answers the same.
func TestAMintThatNamesAnExpiryStoresIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, version := range tokenRouteVersions {
		for _, kind := range tokenKinds {
			t.Run(version+", "+kind.name, func(t *testing.T) {
				named := databaseNow(t, database.Pool).Add(10*24*time.Hour + 123456*time.Microsecond)
				minted := mintTokenAt(t, handler, version+"/me/agent-tokens", tokenExpiryLogin, version+", "+kind.name, kind.scopes, &named)
				if !minted.ExpiresAt.Equal(named) {
					t.Errorf("the mint answered expires_at %s, want the %s it named", timestampValue(minted.ExpiresAt), timestampValue(named))
				}
				for _, list := range tokenRouteVersions {
					if listed := listedToken(t, handler, list, tokenExpiryLogin, minted.ID); !listed.ExpiresAt.Equal(named) {
						t.Errorf("GET %s/me/agent-tokens lists expires_at %s, want %s", list, timestampValue(listed.ExpiresAt), timestampValue(named))
					}
				}
			})
		}
	}
}

// A mint naming an expiry that is not in the future, or that is more than 366 days after the
// mint, is refused 400 AGENT_TOKEN_INPUT, judged by the database's clock: every mint here runs on
// a database whose now() stands at one moment (databaseClockAt), so each row stands exactly where
// it says. Now and one second ago are refused, and so is 366 days and one second ahead; 366 days
// ahead to the microsecond and 30 seconds ahead are minted with the time named. Each row runs on
// both versions' mints and for both kinds of token, and a refused mint leaves no token behind.
func TestAMintRefusesAnExpiryNotInTheFutureOrPast366Days(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	clock := databaseNow(t, database.Pool)
	handler, _, _ := newTestServer(t, testServerOptions{store: databaseClockAt(t, database, clock)})
	longest := databaseLater(t, database, clock, "366 days")
	rows := []struct {
		name      string
		expiresAt time.Time
		status    int
	}{
		{"now", clock, http.StatusBadRequest},
		{"one second ago", clock.Add(-time.Second), http.StatusBadRequest},
		{"366 days and one second ahead", longest.Add(time.Second), http.StatusBadRequest},
		{"366 days ahead to the microsecond", longest, http.StatusCreated},
		{"30 seconds ahead", clock.Add(30 * time.Second), http.StatusCreated},
	}
	for _, version := range tokenRouteVersions {
		for _, kind := range tokenKinds {
			for _, row := range rows {
				t.Run(version+", "+kind.name+", "+row.name, func(t *testing.T) {
					name := version + ", " + kind.name + ", " + row.name
					response := mintRequest(t, handler, version+"/me/agent-tokens", tokenExpiryLogin, name, kind.scopes, &row.expiresAt)
					if response.Code != row.status {
						t.Fatalf("a mint naming %s, with the database's clock at %s: status=%d body=%s, want %d",
							timestampValue(row.expiresAt), timestampValue(clock), response.Code, response.Body.String(), row.status)
					}
					minted := slices.ContainsFunc(listedTokens(t, handler, "/api/v1", tokenExpiryLogin), func(token agentTokenRow) bool {
						return token.Name == name
					})
					if row.status == http.StatusBadRequest {
						if code, _ := refusalOf(t, response); code != apicode.AgentTokenInput.V1Name() {
							t.Errorf("the refusal's code is %q, want AGENT_TOKEN_INPUT: %s", code, response.Body.String())
						}
						if minted {
							t.Errorf("the refused mint left a token named %q", name)
						}
						return
					}
					if answered := decodeBody[agentTokenResponse](t, response); !answered.ExpiresAt.Equal(row.expiresAt) {
						t.Errorf("the mint answered expires_at %s, want the %s it named", timestampValue(answered.ExpiresAt), timestampValue(row.expiresAt))
					}
					if !minted {
						t.Errorf("the list holds no token named %q after its mint answered 201", name)
					}
				})
			}
		}
	}
}

// From its expiry on, a token gets 401 TOKEN_EXPIRED on each request: a token that writes and
// a read-only one, each with its expiry moved by SQL to an hour ahead, answer GET
// /api/v1/whoami 200 a microsecond before it, and 401 TOKEN_EXPIRED at it and a minute after it,
// with a message that names the expiry. Each moment is read through a server of its own, on a
// store whose now() stands at that moment (databaseClockAt) and an identity cache whose clock
// stands too, so no server answers from an earlier read of the token, and the database's clock
// decides: the time it says is left runs out on the cache's clock no sooner than the clock moves
// (KeptToken.ExpiresBy). A token that is revoked keeps its 401 TOKEN_REVOKED once its expiry has
// passed too.
func TestATokenFromItsExpiryOnGets401TokenExpired(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	whoamiAt := func(t *testing.T, token string, at time.Time) *httptest.ResponseRecorder {
		t.Helper()
		reader, _, _ := newTestServer(t, testServerOptions{store: databaseClockAt(t, database, at), identityCache: identity.NewCache(clocktest.New(at))})
		return agentRequest(t, reader, http.MethodGet, "/api/v1/whoami", nil, token)
	}
	for _, kind := range tokenKinds {
		t.Run(kind.name, func(t *testing.T) {
			minted := mintTokenAt(t, handler, "/api/v1/me/agent-tokens", tokenExpiryLogin, kind.name, kind.scopes, nil)
			expiry := databaseNow(t, database.Pool).Add(time.Hour)
			setTokenExpiry(t, database, kind, minted.ID, expiry)
			for _, moment := range []struct {
				name   string
				at     time.Time
				status int
			}{
				{"a microsecond before its expiry", expiry.Add(-time.Microsecond), http.StatusOK},
				{"at its expiry", expiry, http.StatusUnauthorized},
				{"a minute after its expiry", expiry.Add(time.Minute), http.StatusUnauthorized},
			} {
				response := whoamiAt(t, minted.Token, moment.at)
				if response.Code != moment.status {
					t.Errorf("%s: whoami answered %d %s, want %d", moment.name, response.Code, response.Body.String(), moment.status)
					continue
				}
				if moment.status != http.StatusUnauthorized {
					continue
				}
				if code, message := refusalOf(t, response); code != apicode.TokenExpired.V1Name() || !strings.Contains(message, timestampValue(expiry)) {
					t.Errorf("%s: whoami answered %s %q, want TOKEN_EXPIRED naming the expiry %s", moment.name, code, message, timestampValue(expiry))
				}
			}
		})
	}
	t.Run("a revoked token past its expiry", func(t *testing.T) {
		kind := tokenKinds[0]
		minted := mintTokenAt(t, handler, "/api/v1/me/agent-tokens", tokenExpiryLogin, "revoked, then expired", kind.scopes, nil)
		if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+minted.ID, nil, tokenExpiryLogin); response.Code != http.StatusNoContent {
			t.Fatalf("revoke the token: status=%d body=%s", response.Code, response.Body.String())
		}
		expiry := databaseNow(t, database.Pool).Add(time.Hour)
		setTokenExpiry(t, database, kind, minted.ID, expiry)
		response := whoamiAt(t, minted.Token, expiry.Add(time.Minute))
		if code, _ := refusalOf(t, response); response.Code != http.StatusUnauthorized || code != apicode.TokenRevoked.V1Name() {
			t.Errorf("whoami of a revoked token past its expiry answered %d %s, want 401 TOKEN_REVOKED", response.Code, response.Body.String())
		}
	})
}

// A request that joins a token's lookup after the token's expiry is refused too, though the
// lookup read the token live: on a store whose now() stands still (databaseClockAt), so the
// database never sees the expiry come, a token is three seconds from its expiry, its use due. The
// first request's lookup reads it live and three seconds left, and its write of the token's use
// waits on a row lock the row holds. The identity cache's clock then moves past those three
// seconds, and inside the time an entry stands (identity.IdentityCacheTTL), so the answer is not
// too old to hand on. A second request joins the lookup (identity.Cache.JoinToken), and once the
// lock is let go both requests are answered 401 TOKEN_EXPIRED: the lookup's deadline on the
// cache's clock (KeptToken.ExpiresBy) has passed, whatever the read said.
//
// Control: personalTokenActor reading Expired alone answers both requests 200.
func TestARequestJoinedToALookupPastTheTokensExpiryIsRefused(t *testing.T) {
	// Not parallel: it counts the requests waiting on a token's flight in the whole process
	_, database := newTestHandlerWithStore(t)
	at := databaseNow(t, database.Pool).Add(time.Minute)
	fake := clocktest.New(time.Now())
	handler, _, _ := newTestServer(t, testServerOptions{store: databaseClockAt(t, database, at), identityCache: identity.NewCache(fake)})
	kind := tokenKinds[0]
	minted := mintTokenAt(t, handler, "/api/v1/me/agent-tokens", tokenExpiryLogin, "joined past its expiry", kind.scopes, nil)
	const left = 3 * time.Second
	setTokenExpiry(t, database, kind, minted.ID, at.Add(left))

	lock, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the row lock: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(context.Background(), `select 1 from `+kind.table+` where id = $1 for update`, minted.ID); err != nil {
		t.Fatalf("lock the token's row: %v", err)
	}
	whoami := func() <-chan *httptest.ResponseRecorder {
		answer := make(chan *httptest.ResponseRecorder, 1)
		go func() { answer <- agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, minted.Token) }()
		return answer
	}
	answers := []<-chan *httptest.ResponseRecorder{whoami()}
	waitUntil(t, "the first request's write of the token's use to wait on the row lock", func() bool {
		var waiting int
		err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like 'update `+kind.table+` set last_used_at%'`).Scan(&waiting)
		return err == nil && waiting > 0
	})
	fake.Advance(left + time.Second)
	answers = append(answers, whoami())
	waitUntil(t, "both requests to wait on the first one's lookup", func() bool { return requestsWaitingOnATokenFlight() == 2 })
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatalf("let the row lock go: %v", err)
	}
	for n, answer := range answers {
		response := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer)
		if code, _ := refusalOf(t, response); response.Code != http.StatusUnauthorized || code != apicode.TokenExpired.V1Name() {
			t.Errorf("request %d, answered after the lookup's deadline on the cache's clock, got %d %s, want 401 TOKEN_EXPIRED", n+1, response.Code, response.Body.String())
		}
	}
}

func requestsWaitingOnATokenFlight() int {
	stacks := make([]byte, 1<<20)
	for {
		n := runtime.Stack(stacks, true)
		if n < len(stacks) {
			stacks = stacks[:n]
			break
		}
		stacks = make([]byte, 2*len(stacks))
	}
	waiting := 0
	for stack := range strings.SplitSeq(string(stacks), "\n\n") {
		header, _, _ := strings.Cut(stack, "\n")
		if strings.Contains(header, "[select") && strings.Contains(stack, "identity.(*Cache).joinOnce(") &&
			strings.Contains(stack, "api.(*server).personalTokenActor(") {
			waiting++
		}
	}
	return waiting
}

// A change of a token's scopes keeps its expiry: the scope patch of each version, of a token
// minted naming an expiry and of one minted with the default, answers the expires_at the token
// had, and the list of each version answers it after the patch too.
func TestAScopeChangeKeepsTheExpiry(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	named := databaseNow(t, database.Pool).Add(20 * 24 * time.Hour)
	for _, version := range tokenRouteVersions {
		for _, mint := range []struct {
			name      string
			expiresAt *time.Time
		}{
			{"a token that named its expiry", &named},
			{"a token that took the default expiry", nil},
		} {
			t.Run(version+", "+mint.name, func(t *testing.T) {
				minted := mintTokenAt(t, handler, version+"/me/agent-tokens", tokenExpiryLogin, version+", "+mint.name, []string{model.ScopePerson}, mint.expiresAt)
				patched := dispatchRequest(t, handler, http.MethodPatch, version+"/me/agent-tokens/"+minted.ID,
					map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}, tokenExpiryLogin)
				if patched.Code != http.StatusOK {
					t.Fatalf("PATCH %s/me/agent-tokens/{id}: status=%d body=%s", version, patched.Code, patched.Body.String())
				}
				answered := decodeBody[agentTokenRow](t, patched)
				if !slices.Equal(answered.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
					t.Errorf("the patch answered scopes %q, want person and approve", answered.Scopes)
				}
				if !answered.ExpiresAt.Equal(minted.ExpiresAt) {
					t.Errorf("the patch answered expires_at %s, want the %s the mint gave", timestampValue(answered.ExpiresAt), timestampValue(minted.ExpiresAt))
				}
				for _, list := range tokenRouteVersions {
					if listed := listedToken(t, handler, list, tokenExpiryLogin, minted.ID); !listed.ExpiresAt.Equal(minted.ExpiresAt) {
						t.Errorf("GET %s/me/agent-tokens lists expires_at %s after the patch, want %s", list, timestampValue(listed.ExpiresAt), timestampValue(minted.ExpiresAt))
					}
				}
			})
		}
	}
}

// The use update (agentTokenUse) writes no last use to a token past its expiry, in either table:
// run as lookUpPersonalToken runs it, on a token whose expiry SQL moved a minute into the past, it
// changes no row and leaves last_used_at null. On a token before its expiry, the control, it
// writes the use.
func TestTheUseUpdateSkipsAnExpiredToken(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	for _, kind := range tokenKinds {
		recordUse := `update agent_tokens ` + agentTokenUse
		if kind.table == "agent_read_tokens" {
			recordUse = `update agent_read_tokens ` + agentTokenUse
		}
		for _, row := range []struct {
			name    string
			expired bool
		}{
			{"past its expiry", true},
			{"before its expiry", false},
		} {
			t.Run(kind.name+" "+row.name, func(t *testing.T) {
				minted := mintTokenAt(t, handler, "/api/v1/me/agent-tokens", tokenExpiryLogin, kind.name+" "+row.name, kind.scopes, nil)
				if row.expired {
					setTokenExpiry(t, database, kind, minted.ID, databaseNow(t, database.Pool).Add(-time.Minute))
				}
				hash := sha256.Sum256([]byte(minted.Token))
				written, err := database.Pool.Exec(ctx, recordUse, hash[:])
				if err != nil {
					t.Fatalf("run the use update: %v", err)
				}
				var lastUsed *time.Time
				if err := database.Pool.QueryRow(ctx, `select last_used_at from `+kind.table+` where id = $1`, minted.ID).Scan(&lastUsed); err != nil {
					t.Fatalf("read the token's last use: %v", err)
				}
				if row.expired && (written.RowsAffected() != 0 || lastUsed != nil) {
					t.Errorf("the use update changed %d rows and left last_used_at %v, want none changed and null", written.RowsAffected(), lastUsed)
				}
				if !row.expired && (written.RowsAffected() != 1 || lastUsed == nil) {
					t.Errorf("the use update changed %d rows and left last_used_at %v, want the one row's use written", written.RowsAffected(), lastUsed)
				}
			})
		}
	}
}
