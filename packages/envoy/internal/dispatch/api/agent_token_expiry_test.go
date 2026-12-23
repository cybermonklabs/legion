package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// agentTokenType is a personal token as an answer carries it.
var agentTokenType = reflect.TypeFor[model.AgentToken]()

// tokenExpiryLogin is the person whose tokens TestEveryAgentTokenAnswerCarriesItsExpiry mints and
// reads.
const tokenExpiryLogin = "alice"

// expiryAnswer is one answer a call of a route gets: what the failure calls it, the answer, and the
// id of each token the answer must hold among its items. A mint's own answer holds the one token it
// made, whose id is not known before it, so it names none and must hold exactly one item.
type expiryAnswer struct {
	what     string
	response *httptest.ResponseRecorder
	holds    []string
}

// agentTokenCalls is how TestEveryAgentTokenAnswerCarriesItsExpiry calls each route whose answer
// holds model.AgentToken (routesAnsweringAgentTokens), by "<method> <pattern>" as the table mounts
// it: the lists, the mints and the scope patches. A route that comes to answer one fails the test
// until it has a call here.
var agentTokenCalls = map[string]func(t *testing.T, handler http.Handler, pattern string) []expiryAnswer{
	"GET /api/v1/me/agent-tokens":        listBothTokens,
	"GET /api/v2/me/agent-tokens":        listBothTokens,
	"POST /api/v1/me/agent-tokens":       mintBothTokens,
	"POST /api/v2/me/agent-tokens":       mintBothTokens,
	"PATCH /api/v1/me/agent-tokens/{id}": patchTheWritingToken,
	"PATCH /api/v2/me/agent-tokens/{id}": patchTheWritingToken,
}

// TestEveryAgentTokenAnswerCarriesItsExpiry checks that every answer holding a personal token
// carries expires_at, over every route whose answer holds one, found by the Go type its
// declaration says it answers (routesAnsweringAgentTokens): the lists, the mints and the scope
// patches of both versions. Each route is called for a token that writes and a read-only one
// (scopes [read]), and each token item of each answer must carry expires_at as a non-zero RFC 3339
// instant after created_at, so that a client reads when the token stops working from the answer
// itself.
//
// The scope patch answers the token that writes alone: no token changes to or from read only, so a
// patch of the read-only one is refused 400 TOKEN_SCOPES_INPUT and its answer holds no token
// (TestAnExistingTokenCannotBeChangedToRead).
func TestEveryAgentTokenAnswerCarriesItsExpiry(t *testing.T) {
	t.Parallel()
	answering := routesAnsweringAgentTokens()
	var uncalled, gone []string
	for name := range answering {
		if _, called := agentTokenCalls[name]; !called {
			uncalled = append(uncalled, name)
		}
	}
	for name := range agentTokenCalls {
		if _, answers := answering[name]; !answers {
			gone = append(gone, name)
		}
	}
	slices.Sort(uncalled)
	slices.Sort(gone)
	if len(uncalled) > 0 {
		t.Errorf("a route whose answer holds model.AgentToken has no call in agentTokenCalls, so no row reads its expiry:\n\t%s",
			strings.Join(uncalled, "\n\t"))
	}
	if len(gone) > 0 {
		t.Errorf("agentTokenCalls calls a route the table does not mount with an answer holding model.AgentToken:\n\t%s\n"+
			"Delete its call, or follow the route.", strings.Join(gone, "\n\t"))
	}

	handler := newTestHandler(t)
	for _, name := range slices.Sorted(maps.Keys(answering)) {
		call, called := agentTokenCalls[name]
		if !called {
			continue
		}
		route := answering[name]
		t.Run(name, func(t *testing.T) {
			for _, answer := range call(t, handler, route.Pattern) {
				holdTokenAnswer(t, route, answer)
			}
		})
	}
}

// routesAnsweringAgentTokens is every route the table mounts, test hooks included, whose success
// answer, or another answer it declares (routeShape.Also), holds model.AgentToken, by
// "<method> <pattern>".
func routesAnsweringAgentTokens() map[string]apiRoute {
	answering := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		bodies := []any{route.Shape.Response}
		for _, also := range route.Shape.Also {
			bodies = append(bodies, also.Body)
		}
		if slices.ContainsFunc(bodies, func(body any) bool { return body != nil && holdsType(reflect.TypeOf(body), agentTokenType) }) {
			answering[route.Method+" "+route.Pattern] = route
		}
	}
	return answering
}

// holdTokenAnswer fails t for an answer of route that is not the one its route declares at its
// status, that holds no item of a token it must hold, or whose token item has no expires_at.
func holdTokenAnswer(t *testing.T, route apiRoute, answer expiryAnswer) {
	t.Helper()
	declared := declaredAnswerType(route.Shape, answer.response.Code)
	if declared == nil || !holdsType(declared, agentTokenType) {
		t.Errorf("%s: answered %d %s, which is no answer holding a token", answer.what, answer.response.Code, answer.response.Body.String())
		return
	}
	var body any
	if err := json.Unmarshal(answer.response.Body.Bytes(), &body); err != nil {
		t.Errorf("%s: the answer %s is no JSON: %v", answer.what, answer.response.Body.String(), err)
		return
	}
	items := agentTokenItems(body, declared)
	if answer.holds == nil && len(items) != 1 {
		t.Errorf("%s: the answer holds %d token items, want the one the mint made: %s", answer.what, len(items), answer.response.Body.String())
	}
	for _, id := range answer.holds {
		if !slices.ContainsFunc(items, func(item map[string]any) bool { return item["id"] == id }) {
			t.Errorf("%s: the answer holds no item of the token %s: %s", answer.what, id, answer.response.Body.String())
		}
	}
	for _, item := range items {
		rawExpiry, _ := item["expires_at"].(string)
		expiresAt, err := time.Parse(time.RFC3339Nano, rawExpiry)
		if err != nil || expiresAt.IsZero() {
			t.Errorf("%s: the item of the token %v (name %v, scopes %v) has expires_at %v, want a non-zero RFC 3339 instant", answer.what, item["id"], item["name"], item["scopes"], item["expires_at"])
			continue
		}
		rawCreated, _ := item["created_at"].(string)
		createdAt, err := time.Parse(time.RFC3339Nano, rawCreated)
		if err != nil || !expiresAt.After(createdAt) {
			t.Errorf("%s: the item of the token %v (name %v, scopes %v) has expires_at %s beside created_at %v, want expires_at after created_at", answer.what, item["id"], item["name"], item["scopes"], rawExpiry, item["created_at"])
		}
	}
}

// declaredAnswerType is the Go type route's shape says it answers at status, and nil for a status
// it declares no body at.
func declaredAnswerType(shape routeShape, status int) reflect.Type {
	if status == shape.Status {
		return reflect.TypeOf(shape.Response)
	}
	for _, also := range shape.Also {
		if also.Status == status {
			return reflect.TypeOf(also.Body)
		}
	}
	return nil
}

// agentTokenItems is every JSON object of value, an answer decoded as any, that stands where its
// declared type ty holds a personal token: model.AgentToken, or a struct that embeds it with no
// member name, as createAgentTokenResponse does, whose members are then the token's own.
func agentTokenItems(value any, ty reflect.Type) []map[string]any {
	var items []map[string]any
	var walk func(value any, ty reflect.Type)
	walk = func(value any, ty reflect.Type) {
		for ty.Kind() == reflect.Pointer {
			ty = ty.Elem()
		}
		switch ty.Kind() {
		case reflect.Slice, reflect.Array:
			list, _ := value.([]any)
			for _, item := range list {
				walk(item, ty.Elem())
			}
		case reflect.Map:
			members, _ := value.(map[string]any)
			for _, member := range members {
				walk(member, ty.Elem())
			}
		case reflect.Struct:
			object, isObject := value.(map[string]any)
			switch {
			case !isObject:
			case isAgentTokenObject(ty):
				items = append(items, object)
			default:
				collectDeclaredMembers(ty, func(name string, field reflect.Type) { walk(object[name], field) })
			}
		}
	}
	walk(value, ty)
	return items
}

// isAgentTokenObject reports whether a JSON object of the struct type ty is a personal token's:
// ty is model.AgentToken, or embeds a struct that is one with no member name.
func isAgentTokenObject(ty reflect.Type) bool {
	if ty == agentTokenType {
		return true
	}
	for index := range ty.NumField() {
		field := ty.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		embedded := field.Type
		for embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		if field.Anonymous && name == "" && embedded.Kind() == reflect.Struct && isAgentTokenObject(embedded) {
			return true
		}
	}
	return false
}

// mintTheTwoTokens mints tokenExpiryLogin a token that writes, holding person, and a read-only one,
// holding read, through the route a person mints one on, and answers their ids.
func mintTheTwoTokens(t *testing.T, handler http.Handler) (writing, readOnly string) {
	t.Helper()
	return mintPersonalToken(t, handler, tokenExpiryLogin, "writing", []string{model.ScopePerson}).ID,
		mintPersonalToken(t, handler, tokenExpiryLogin, "read-only", []string{model.ScopeRead}).ID
}

// listBothTokens mints the two tokens and lists the person's tokens at pattern, whose answer must
// hold both.
func listBothTokens(t *testing.T, handler http.Handler, pattern string) []expiryAnswer {
	t.Helper()
	writing, readOnly := mintTheTwoTokens(t, handler)
	return []expiryAnswer{{
		what:     "the list after the mint of a token that writes and a read-only one",
		response: dispatchRequest(t, handler, http.MethodGet, pattern, nil, tokenExpiryLogin),
		holds:    []string{writing, readOnly},
	}}
}

// mintBothTokens mints a token that writes and a read-only one at pattern, each answer holding the
// token it made.
func mintBothTokens(t *testing.T, handler http.Handler, pattern string) []expiryAnswer {
	t.Helper()
	return []expiryAnswer{{
		what: "the mint of a token that writes",
		response: dispatchRequest(t, handler, http.MethodPost, pattern,
			map[string]any{"name": "writing", "scopes": []string{model.ScopePerson}}, tokenExpiryLogin),
	}, {
		what: "the mint of a read-only token",
		response: dispatchRequest(t, handler, http.MethodPost, pattern,
			map[string]any{"name": "read-only", "scopes": []string{model.ScopeRead}}, tokenExpiryLogin),
	}}
}

// patchTheWritingToken mints a token that writes and gives it person and approve at pattern, whose
// answer must hold it. No read-only token is minted: its patch is refused and answers no token
// (TestEveryAgentTokenAnswerCarriesItsExpiry).
func patchTheWritingToken(t *testing.T, handler http.Handler, pattern string) []expiryAnswer {
	t.Helper()
	writing := mintPersonalToken(t, handler, tokenExpiryLogin, "writing", []string{model.ScopePerson}).ID
	return []expiryAnswer{{
		what: "the scope patch of a token that writes",
		response: dispatchRequest(t, handler, http.MethodPatch, strings.Replace(pattern, "{id}", writing, 1),
			map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}, tokenExpiryLogin),
		holds: []string{writing},
	}}
}

// tokenKind is one of the two kinds of personal token, each kept in a table of its own
// (agentTokenColumns): what a row calls it, the scopes its mint names, and its table.
type tokenKind struct {
	name   string
	scopes []string
	table  string
}

// tokenKinds are a token that writes and a read-only one: each row of these tests runs for both,
// since each table has statements of its own.
var tokenKinds = []tokenKind{
	{name: "a token that writes", scopes: []string{model.ScopePerson}, table: "agent_tokens"},
	{name: "a read-only token", scopes: []string{model.ScopeRead}, table: "agent_read_tokens"},
}

// tokenRouteVersions are the two API versions whose token routes these tests cover, by the prefix
// each mounts its routes under.
var tokenRouteVersions = []string{"/api/v1", "/api/v2"}

// mintRequest asks the mint route at pattern for a token of login's named name, holding scopes and
// naming expiresAt where it is not nil, and answers whatever the route answers.
func mintRequest(t *testing.T, handler http.Handler, pattern, login, name string, scopes []string, expiresAt *time.Time) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"name": name, "scopes": scopes}
	if expiresAt != nil {
		body["expires_at"] = timestampValue(*expiresAt)
	}
	return dispatchRequest(t, handler, http.MethodPost, pattern, body, login)
}

// mintTokenAt is mintRequest that fails t unless the mint answers 201, and answers the token.
func mintTokenAt(t *testing.T, handler http.Handler, pattern, login, name string, scopes []string, expiresAt *time.Time) agentTokenResponse {
	t.Helper()
	minted := mintRequest(t, handler, pattern, login, name, scopes, expiresAt)
	if minted.Code != http.StatusCreated {
		t.Fatalf("POST %s as %s for %q: status=%d body=%s", pattern, login, name, minted.Code, minted.Body.String())
	}
	return decodeBody[agentTokenResponse](t, minted)
}

// listedTokens is login's tokens as the list of the version at prefix answers them: GET
// /api/v1/me/agent-tokens whole, or GET /api/v2/me/agent-tokens's largest page.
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

// listedToken is the token id names as the list of the version at prefix answers it, failing t
// when that list holds no such token of login's.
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

// databaseLater is at plus interval (`90 days`) by the database's own arithmetic: the one a
// column default and a bound of the mint's statement add with, in the time zone the database's
// sessions take.
func databaseLater(t *testing.T, database *store.Store, at time.Time, interval string) time.Time {
	t.Helper()
	var later time.Time
	if err := database.Pool.QueryRow(context.Background(), `select $1::timestamptz + $2::interval`, at, interval).Scan(&later); err != nil {
		t.Fatalf("add %s to %s on the database's clock: %v", interval, timestampValue(at), err)
	}
	return later
}

// databaseClockAt is a store on database whose connections read now() as at, to the microsecond,
// as those of a database host whose clock stands there would: a function now() in a schema of its
// own shadows pg_catalog.now() for a connection whose search_path names that schema first, which
// only this store's connections do. Every other connection, and every column default (created_at's
// and expires_at's among them), still reads pg_catalog's, and each call makes a schema of its own,
// so stores whose clocks stand at different moments share one database. configure makes any
// further change to the store's pool configuration (storetest.Reopened). It is databaseClockAhead
// (database_clock_test.go) with a clock that does not move, so a row can stand a request exactly
// at a bound.
func databaseClockAt(t *testing.T, database *store.Store, at time.Time, configure ...func(*pgxpool.Config)) *store.Store {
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
		for _, change := range configure {
			change(config)
		}
	})
	// Without this check a search_path the store ignored would leave the row judging against the
	// true clock and passing for the wrong reason.
	if now := databaseNow(t, pinned.Pool); !now.Equal(at) {
		t.Fatalf("the pinned clock reads %s, want %s", timestampValue(now), timestampValue(at))
	}
	return pinned
}

// setTokenExpiry moves the expires_at of the token id names, of kind, to expiresAt, as a test
// alone does: Dispatch never changes a token's expiry.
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
	// whoamiAt is GET /api/v1/whoami with token through a fresh server whose database clock
	// stands at at, and whose identity cache's clock stands.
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
//
//nolint:paralleltest // it counts the requests waiting on a token's flight in the whole process (requestsWaitingOnATokenFlight), which would count every parallel test's too.
func TestARequestJoinedToALookupPastTheTokensExpiryIsRefused(t *testing.T) {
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
	waitUntil(t, "the first request's write of the token's use to wait on the row lock", func() bool { return lockWaiters(t, database) > 0 })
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

// requestsWaitingOnATokenFlight counts the goroutines of the process that wait in a select under a
// request's personal-token lookup (personalTokenActor, through identity.Cache.JoinToken). The one
// select on that path is the request's wait on the flight it opened or joined
// (identity.Cache.joinOnce); the flight's read runs on a goroutine of its own, under no request.
func requestsWaitingOnATokenFlight() int {
	return goroutinesParkedIn("select", "identity.(*Cache).joinOnce(", "api.(*server).personalTokenActor(")
}

// A token whose lookup waits for a connection across its last seconds before its expiry is
// admitted: on a store of one connection whose now() stands at the moment the lookup's statement
// starts (databaseClockAt), a token's expiry is a second after that moment. The row holds the
// store's one connection, so the request's lookup waits for it in the pool, and moves the identity
// cache's clock 3 seconds, inside the time an entry stands (identity.IdentityCacheTTL), before it
// lets the connection go: the token had 4 seconds left when its request came, and its statement
// reads the 1 second left from its own start. The request is answered 200: that second counts on
// the cache's clock from the statement's start (KeptToken.ExpiresBy), not from the request's.
//
// Control: lookUpPersonalToken counting ExpiresBy from its join's start (read.After(left)) answers
// 401 TOKEN_EXPIRED.
//
//nolint:paralleltest // it counts the lookups waiting for a connection in the whole process (lookupsWaitingForAConnection), which would count every parallel test's too.
func TestATokenWhoseLookupWaitsForAConnectionAcrossItsLastSecondsIsAdmitted(t *testing.T) {
	database := storetest.Open(t)
	at := databaseNow(t, database.Pool).Add(time.Minute)
	single := databaseClockAt(t, database, at, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
	})
	fake := clocktest.New(time.Now())
	handler, _, _ := newTestServer(t, testServerOptions{store: single, identityCache: identity.NewCache(fake)})
	kind := tokenKinds[0]
	minted := mintTokenAt(t, handler, "/api/v1/me/agent-tokens", tokenExpiryLogin, "waits for a connection", kind.scopes, nil)
	const left, wait = time.Second, 3 * time.Second
	setTokenExpiry(t, database, kind, minted.ID, at.Add(left))

	held, err := single.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the store's one connection: %v", err)
	}
	testcleanup.Add(t, held.Release)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, minted.Token) }()
	waitUntil(t, "the request's lookup to wait for the store's one connection", func() bool { return lookupsWaitingForAConnection() == 1 })
	fake.Advance(wait)
	held.Release()

	if response := testwait.Receive(t, "the request's answer", answer); response.Code != http.StatusOK {
		t.Fatalf("a token whose lookup waited %s for a connection and read %s left from its statement's start got %d %s, want 200",
			wait, left, response.Code, response.Body.String())
	}
}

// lookupsWaitingForAConnection counts the goroutines of the process in which a personal token's
// lookup (lookUpPersonalToken) waits for a connection of a full pool, parked in pgxpool's Acquire
// on the pool's semaphore.
func lookupsWaitingForAConnection() int {
	return goroutinesParkedIn("select", "semaphore.(*Weighted).Acquire(", "pgxpool.(*Pool).Acquire(", "api.(*server).lookUpPersonalToken(")
}

// A request whose token's expiry comes while both of its lookups run late is refused 401
// TOKEN_EXPIRED, not 500: on a store whose now() stands still (databaseClockAt), a transaction
// holds the row of a token whose use is due, so the request's lookup reads the token live and its
// write of the token's use waits. The identity cache's clock moves identity.IdentityCacheTTL, and
// a second transaction asks for the whole table, which queues it behind the first and the waiting
// write. Once the first lets the row go, the write commits and the lookup answers the token live
// but as old as an entry may stand, so the request looks it up once more
// (identity.Cache.JoinToken), and that lookup queues behind the second transaction. It moves the
// token's expires_at to 2 seconds after the database's clock, the cache's clock moves
// IdentityCacheTTL again, and it commits: the lookup answers late and live again, with an
// ExpiresBy the cache's clock has passed, so the request is refused as any past its expiry is.
//
// Control: JoinToken counting a token whose ExpiresBy the cache has reached as admitting answers
// identity.ErrStaleAnswer, and the request 500.
func TestARequestWhoseTwoLookupsOutliveTheTokensExpiryIsRefused401(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	at := databaseNow(t, database.Pool).Add(time.Minute)
	fake := clocktest.New(time.Now())
	handler, _, _ := newTestServer(t, testServerOptions{store: databaseClockAt(t, database, at), identityCache: identity.NewCache(fake)})
	kind := tokenKinds[0]
	minted := mintTokenAt(t, handler, "/api/v1/me/agent-tokens", tokenExpiryLogin, "expires during two late lookups", kind.scopes, nil)

	releaseRow := holdLock(t, database, `select 1 from `+kind.table+` where id = $1 for update`, minted.ID)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, minted.Token) }()
	waitForLockWait(t, database, "update "+kind.table+" set last_used_at%", answer)
	fake.Advance(identity.IdentityCacheTTL)

	table, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that locks the table: %v", err)
	}
	testcleanup.Add(t, func() { _ = table.Rollback(context.Background()) })
	locked := make(chan error, 1)
	go func() {
		_, err := table.Exec(ctx, `lock table `+kind.table+` in access exclusive mode`)
		locked <- err
	}()
	waitForLockWait(t, database, "lock table "+kind.table+"%", answer)
	releaseRow()
	if err := testwait.Receive(t, "the lock of the whole table", locked); err != nil {
		t.Fatalf("lock the whole table: %v", err)
	}
	waitForLockWait(t, database, "%from "+kind.table+"%where token_hash%", answer)
	expiry := at.Add(2 * time.Second)
	if _, err := table.Exec(ctx, `update `+kind.table+` set expires_at = $2 where id = $1`, minted.ID, expiry); err != nil {
		t.Fatalf("move the token's expiry to %s: %v", timestampValue(expiry), err)
	}
	fake.Advance(identity.IdentityCacheTTL)
	if err := table.Commit(ctx); err != nil {
		t.Fatalf("commit the transaction that locks the table: %v", err)
	}

	response := testwait.Receive(t, "the request's answer", answer)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("a request whose two lookups each answered %s after they began, the second past the token's expiry on the cache's clock, got %d %s, want 401 TOKEN_EXPIRED",
			identity.IdentityCacheTTL, response.Code, response.Body.String())
	}
	if code, message := refusalOf(t, response); code != apicode.TokenExpired.V1Name() || !strings.Contains(message, timestampValue(expiry)) {
		t.Fatalf("the request was refused %s %q, want TOKEN_EXPIRED naming the expiry %s", code, message, timestampValue(expiry))
	}
}

// A drop between two misses on a token sends its use once: a transaction holds the row of a token
// whose use is due, so the first request's lookup reads the token and its write of the token's use
// waits. The token's entry is then dropped (identity.Cache.ForgetToken), as a revoke or a scope
// change on this process drops it, and a second request comes, which the drop keeps from joining
// the first one's lookup (identity.Cache.JoinToken): its own lookup reads the use as due too. Once
// the row is let go, both requests answer 200, and the process sent the token's use once between
// them (identity.Cache.TakeTokenUse).
//
// Control: ForgetToken clearing the uses TakeTokenUse took sends it twice, and the row fails.
func TestADropBetweenTwoMissesOnATokenSendsItsUseOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	statements := &statementCounter{}
	cache := identity.NewCache(clocktest.New(time.Now()))
	handler, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, statements), identityCache: cache})
	kind := tokenKinds[0]
	minted := mintTokenAt(t, handler, "/api/v1/me/agent-tokens", tokenExpiryLogin, "dropped between two misses", kind.scopes, nil)
	hash := sha256.Sum256([]byte(minted.Token))
	useWrite := "update " + kind.table + " set last_used_at%"
	since := statements.mark()

	releaseRow := holdLock(t, database, `select 1 from `+kind.table+` where id = $1 for update`, minted.ID)
	whoami := func() <-chan *httptest.ResponseRecorder {
		answer := make(chan *httptest.ResponseRecorder, 1)
		go func() { answer <- agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, minted.Token) }()
		return answer
	}
	first := whoami()
	waitForLockWait(t, database, useWrite, first)
	cache.ForgetToken(minted.ID)
	second := whoami()
	testwait.Until(t, "the second request to answer, or its write of the token's use to wait too (the writes waiting)", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(ctx, database, useWrite)
		if err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, len(second) > 0 || waiting >= 2
	})
	releaseRow()

	for n, answer := range []<-chan *httptest.ResponseRecorder{first, second} {
		if response := testwait.Receive(t, fmt.Sprintf("request %d's answer", n+1), answer); response.Code != http.StatusOK {
			t.Errorf("request %d: status=%d body=%s, want 200", n+1, response.Code, response.Body.String())
		}
	}
	if sent := statements.count(since, "set last_used_at", fmt.Sprint(hash[:])); sent != 1 {
		t.Fatalf("the two requests sent the token's use %d times between them, want once a minute", sent)
	}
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
		// Each statement names its table in its own text, as lookUpPersonalToken's do.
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
