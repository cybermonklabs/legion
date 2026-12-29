// 403 AS_OF_TOKEN_NOT_SERVED (refuseLimitedToken, as_of_token_test.go). GET /ws/doc/{room}
package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func readOnlyProbePath(pattern string) string {
	path := routeProbePath(pattern)
	for _, name := range PatternWildcards(pattern) {
		path = strings.ReplaceAll(path, "{"+name+"}", "x")
		path = strings.ReplaceAll(path, "{"+name+"...}", "x")
	}
	return path
}

const readOnlyProbeKey = "read-only-probe"

func (token readOnlyWalkToken) presenting(t *testing.T, caller *brokerCaller, method, path string, body any) *http.Request {
	t.Helper()
	if token.personal {
		return brokerRequest(t, method, path, body, "Bearer "+token.token, "")
	}
	return caller.presenting(t, method, path, token.token, body)
}

func (token readOnlyWalkToken) probe(t *testing.T, caller *brokerCaller, route apiRoute) *http.Request {
	t.Helper()
	request := token.presenting(t, caller, route.Method, readOnlyProbePath(route.Pattern), routeProbePayload(route))
	if slices.Contains(PatternWildcards(route.Pattern), "session_id") {
		request.SetPathValue("session_id", routeProbePath("{session_id}"))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, readOnlyProbeKey)
	return request
}

var readWalkScopeCode = apicode.OAuthScopeRequired.Name()

const readWalkRuleRefusal = "the caller rule's own refusal"

const readWalkNoSession = "the caller rule's 400 of a bearer that proves no session"

func gateRefusalOf(response *httptest.ResponseRecorder) refusalAnswer {
	var refusal refusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal
}

func notTheGatesRefusal(response *httptest.ResponseRecorder, code, cut string) string {
	refusal := gateRefusalOf(response)
	switch {
	case response.Code != http.StatusForbidden || refusal.Code != code:
		return "answered " + http.StatusText(response.Code) + " " + strings.TrimSpace(response.Body.String())
	case response.Header().Get("WWW-Authenticate") != "":
		return "carries the challenge " + response.Header().Get("WWW-Authenticate")
	case code == contracts.DispatchAsOfTokenNotServed && !strings.Contains(refusal.Error, cut):
		return fmt.Sprintf("refused with the message %q, which does not name the cut %s", refusal.Error, cut)
	}
	return ""
}

func notTheCallerRulesRefusal(response *httptest.ResponseRecorder, route apiRoute) string {
	code, _ := renderCode(route.Version, callerRuleRefusalCode(route.Caller), 0)
	return notTheGatesRefusal(response, code, "")
}

// readOnlyTable is every composed route, the test hooks among them: package api's in the order of
// its own table, since the caller walk deals its lanes by position, and then each route that table
// does not hold.
func readOnlyTable() []apiRoute {
	own := map[string]int{}
	for index, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		own[composedName(route)] = index
	}
	position := func(route apiRoute) int {
		if index, held := own[composedName(route)]; held {
			return index
		}
		return len(own)
	}
	table := composedTable(true)
	slices.SortStableFunc(table, func(a, b apiRoute) int { return cmp.Compare(position(a), position(b)) })
	return table
}

type readOnlyWalkToken struct {
	name                      string
	token                     string
	cut                       string
	actor                     model.Actor
	credential                *model.Credential
	personal                  bool
	servesCoveredRepositories bool
}

var readOnlyServiceAloneTokens = []string{"the token narrowed from a pod-entry-no-person"}

func readOnlyWalkTokens(t *testing.T, rig *brokerTokenRig, caller *brokerCaller) []readOnlyWalkToken {
	t.Helper()
	answers := map[string]ciphertoken.Introspection{"the read entry's token": readOnlyToken(caller.jkt)}
	for kind, answer := range ciphertokentest.NarrowedAnswers(t, caller.jkt, brokerTestSession, time.Now().Add(time.Hour).Unix()) {
		answers["the token narrowed from a "+kind] = answer
	}
	var tokens []readOnlyWalkToken
	cuts := 0
	for index, name := range slices.Sorted(maps.Keys(answers)) {
		token := fmt.Sprintf("a-read-only-token-walking-the-table-%d", index)
		rig.broker.Says(token, answers[name])
		actor, _, err := rig.served.brokerTokenActor(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if err != nil || actor.Credential == nil || !actor.Credential.ReadOnly {
			t.Fatalf("%s: Dispatch's actor is %+v (%v), want a read-only credential", name, actor, err)
		}
		cut := answers[name].AsOf
		var want time.Time
		if cut != "" {
			parsed, err := time.Parse(time.RFC3339Nano, cut)
			if err != nil {
				t.Fatalf("%s: the broker answered the cut %q, which is no RFC 3339 time: %v", name, cut, err)
			}
			want = parsed
		}
		if !actor.Credential.Cut.Equal(want) {
			t.Fatalf("%s: the broker answered the cut %q and the credential carries %v", name, cut, actor.Credential.Cut)
		}
		if cut != "" {
			cuts++
		}
		tokens = append(tokens, readOnlyWalkToken{name: name, token: token, cut: cut, actor: actor, credential: actor.Credential,
			servesCoveredRepositories: slices.Contains(readOnlyServiceAloneTokens, name)})
	}
	if cuts == 0 {
		t.Fatal("no token the walk sends carries a cut, and one must")
	}
	for _, name := range readOnlyServiceAloneTokens {
		if _, sent := answers[name]; !sent {
			t.Fatalf("readOnlyServiceAloneTokens names %q, which is no token the walk sends", name)
		}
	}
	return append(tokens, readOnlyPersonalTokens(t, rig)...)
}

var readOnlyPersonalTokenSets = []struct {
	name           string
	scopes, whoami []string
}{
	{"the read-only personal token holding read", []string{model.ScopeRead}, []string{model.ScopeRead}},
	{"the read-only personal token holding read and person", []string{model.ScopeRead, model.ScopePerson}, []string{model.ScopePerson, model.ScopeRead}},
}

func readOnlyPersonalTokens(t *testing.T, rig *brokerTokenRig) []readOnlyWalkToken {
	t.Helper()
	tokens := make([]readOnlyWalkToken, 0, len(readOnlyPersonalTokenSets))
	for _, set := range readOnlyPersonalTokenSets {
		minted := rig.asPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": set.name, "scopes": set.scopes})
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %s: status=%d body=%s", set.name, minted.Code, minted.Body.String())
		}
		token := decodeBody[agentTokenResponse](t, minted).Token
		actor, _, err := rig.served.optionalActor(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+token, ""))
		if credential := actor.Credential; err != nil || credential == nil || !credential.ReadOnly || !credential.Cut.IsZero() ||
			slices.Contains(credential.Scopes, model.ScopeRead) ||
			credential.Holds(model.ScopePerson) != slices.Contains(set.scopes, model.ScopePerson) {
			t.Fatalf("%s: Dispatch's credential is %+v (%v), want a read-only one with no cut, holding person exactly where the token does and never read",
				set.name, credential, err)
		}
		tokens = append(tokens, readOnlyWalkToken{name: set.name, token: token, actor: actor, credential: actor.Credential, personal: true})
	}
	return tokens
}

func readOnlyAnswer(route apiRoute, token readOnlyWalkToken) string {
	if !route.CallerIntrospection {
		if route.Method != http.MethodGet {
			return contracts.DispatchReadOnlyToken
		}
		name := route.Method + " " + route.Pattern
		read := declaredClass(route)
		switch {
		case read.Writes != readWritesNothing:
			return contracts.DispatchReadOnlyToken
		case token.cut != "" && read.AsOf != asOfAnswers && name != asOfCallerRow && name != asOfCallerV2Row &&
			name != asOfMemberReadsRow && name != asOfMemberReadsV2Row:
			return contracts.DispatchAsOfTokenNotServed
		case read.RefuseReadOnly:
			return contracts.DispatchReadOnlyToken
		}
	}
	for _, scope := range callerRuleScopes(route.Caller) {
		if !token.credential.Holds(scope) {
			return readWalkScopeCode
		}
	}
	switch route.Caller.Kind {
	case callerBrowser, callerBrowserSignIn, callerPrivacyStore, callerProjectRepositoryReader, callerExclusionRosterReader, callerAccessAccount, callerAdmin, callerAdminApprove:
		return readWalkRuleRefusal
	case callerServiceAlone:
		if !token.servesCoveredRepositories {
			return readWalkRuleRefusal
		}
	case callerUnscoped:
		if !token.personal && token.actor.Project != nil && *token.actor.Project != "" {
			return readWalkRuleRefusal
		}
	case callerReportSession, callerReportDaemon:
		if token.personal {
			return readWalkNoSession
		}
		if route.Caller.Kind == callerReportDaemon {
			// The walk's narrowed broker tokens lack the daemon's legion-status scope.
			return readWalkRuleRefusal
		}
	case callerNamedSession:
		if !token.personal {
			return readWalkRuleRefusal
		}
	}
	probe := &v2Request{}
	for _, rule := range route.Authorities {
		if !holdsFor(rule, probe) {
			continue
		}
		for _, scope := range rule.Scopes {
			if !token.credential.Holds(scope) {
				return readWalkScopeCode
			}
		}
	}
	return ""
}

func declaredClass(route apiRoute) readEntry {
	if route.columns {
		return declaredRowReads()[route.Method+" "+strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))]
	}
	name := route.Method + " " + route.Pattern
	for _, declaration := range packageRegistries().declarations() {
		if declaration.Method+" "+declaration.Pattern == name ||
			(declaration.TestHook && declaration.Method+" "+testHookV2Pattern(declaration.Pattern) == name) {
			return declaration.Read
		}
	}
	return readEntry{}
}

var declaredRowReads = sync.OnceValue(func() map[string]readEntry {
	reads := map[string]readEntry{}
	for _, row := range (&server{}).routeRows() {
		reads[row.Method+" "+row.Pattern] = row.Read
	}
	return reads
})

func liveSocketAnswer(token readOnlyWalkToken) string {
	if token.cut != "" {
		return contracts.DispatchAsOfTokenNotServed
	}
	return contracts.DispatchReadOnlyToken
}

type readOnlyTally struct {
	walked, readOnly, cut, scopes, rule, served int
}

func (tally *readOnlyTally) count(want string) {
	tally.walked++
	switch want {
	case contracts.DispatchReadOnlyToken:
		tally.readOnly++
	case contracts.DispatchAsOfTokenNotServed:
		tally.cut++
	case readWalkScopeCode:
		tally.scopes++
	case readWalkRuleRefusal, readWalkNoSession:
		tally.rule++
	case "":
		tally.served++
	}
}

func TestEveryRowAnswersEachReadOnlyTokenByItsClass(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	caller := newBrokerCaller(t)
	tokens := readOnlyWalkTokens(t, rig, caller)
	table := readOnlyTable()
	mounted := len(rig.served.routeIndex) + len(rig.served.routeIndexV2)

	for _, token := range tokens {
		visits := visitsOf(t, true, everyRoute)
		var tally readOnlyTally
		for _, route := range table {
			name := route.Method + " " + route.Pattern
			ran := 0
			route.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran++
				w.WriteHeader(http.StatusNoContent)
			}
			response := httptest.NewRecorder()
			rig.served.routeHandler(route).ServeHTTP(response, token.probe(t, caller, route))
			want := readOnlyAnswer(route, token)
			switch want {
			case "":
				if ran != 1 || response.Code != http.StatusNoContent {
					t.Errorf("%s: %s is a read, and its handler ran %d times (status=%d body=%s), want once",
						token.name, name, ran, response.Code, response.Body.String())
				}
			case readWalkScopeCode:
				if refusal := gateRefusalOf(response); ran != 0 || response.Code != http.StatusForbidden || refusal.Code != readWalkScopeCode {
					t.Errorf("%s: %s ran its handler %d times and answered %d %s, want its scopes' 403 %s and no handler",
						token.name, name, ran, response.Code, response.Body.String(), readWalkScopeCode)
				}
			case readWalkRuleRefusal:
				if ran != 0 {
					t.Errorf("%s: %s ran its handler %d times, want none", token.name, name, ran)
				}
				if why := notTheCallerRulesRefusal(response, route); why != "" {
					t.Errorf("%s: %s %s, want its caller rule's 403 %s with no challenge",
						token.name, name, why, callerRuleRefusalCode(route.Caller))
				}
			case readWalkNoSession:
				if refusal := gateRefusalOf(response); ran != 0 || response.Code != http.StatusBadRequest || refusal.Code != apicode.ActorKind.Name() {
					t.Errorf("%s: %s ran its handler %d times and answered %d %s, want 400 %s and no handler",
						token.name, name, ran, response.Code, response.Body.String(), apicode.ActorKind)
				}
			default:
				if ran != 0 {
					t.Errorf("%s: %s ran its handler %d times, want none", token.name, name, ran)
				}
				if why := notTheGatesRefusal(response, want, token.cut); why != "" {
					t.Errorf("%s: %s %s, want 403 %s", token.name, name, why, want)
				}
			}
			visits.add(route)
			tally.count(want)
		}

		socketOpened := 0
		live := rig.served.liveSocketHandler(func(http.ResponseWriter, *http.Request) { socketOpened++ })
		response := httptest.NewRecorder()
		live.ServeHTTP(response, token.presenting(t, caller, http.MethodGet, liveSocketPattern, nil))
		if socketOpened != 0 {
			t.Errorf("%s: GET %s opened the socket %d times, want none", token.name, liveSocketPattern, socketOpened)
		}
		liveWant := liveSocketAnswer(token)
		if why := notTheGatesRefusal(response, liveWant, token.cut); why != "" {
			t.Errorf("%s: GET %s %s, want 403 %s", token.name, liveSocketPattern, why, liveWant)
		}

		if tally.walked == 0 || tally.walked != mounted {
			t.Fatalf("%s: walked %d rows, want every one of the %d the server mounts", token.name, tally.walked, mounted)
		}
		if classified := tally.readOnly + tally.cut + tally.scopes + tally.rule + tally.served; classified != tally.walked {
			t.Fatalf("%s: classified %d of %d walked rows", token.name, classified, tally.walked)
		}
		t.Logf("%s: walked and classified %d rows: %d read-only refusals, %d cut refusals, %d scope refusals, %d caller-rule refusals, %d served",
			token.name, tally.walked, tally.readOnly, tally.cut, tally.scopes, tally.rule, tally.served)
	}
}

func TestTheLiveSocketRefusesAReadOnlyPersonalToken(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	opened := 0
	live := rig.served.liveSocketHandler(func(w http.ResponseWriter, _ *http.Request) {
		opened++
		w.WriteHeader(http.StatusNoContent)
	})
	for _, token := range readOnlyPersonalTokens(t, rig) {
		response := httptest.NewRecorder()
		live.ServeHTTP(response, token.presenting(t, caller, http.MethodGet, liveSocketPattern, nil))
		if opened != 0 {
			t.Fatalf("%s: GET %s opened the socket %d times, want none", token.name, liveSocketPattern, opened)
		}
		if why := notTheGatesRefusal(response, contracts.DispatchReadOnlyToken, ""); why != "" {
			t.Errorf("%s: GET %s %s, want 403 %s", token.name, liveSocketPattern, why, contracts.DispatchReadOnlyToken)
		}
		if why := notTheGatesRefusal(rig.serve(token.presenting(t, caller, http.MethodGet, liveSocketPattern, nil)), contracts.DispatchReadOnlyToken, ""); why != "" {
			t.Errorf("%s: GET %s on the mounted server %s, want 403 %s", token.name, liveSocketPattern, why, contracts.DispatchReadOnlyToken)
		}
	}

	minted := rig.asPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "a writer", "scopes": []string{model.ScopePerson}})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a personal token that writes: status=%d body=%s", minted.Code, minted.Body.String())
	}
	response := httptest.NewRecorder()
	live.ServeHTTP(response, brokerRequest(t, http.MethodGet, liveSocketPattern, nil, "Bearer "+decodeBody[agentTokenResponse](t, minted).Token, ""))
	if opened != 1 {
		t.Fatalf("GET %s under a personal token that writes opened the socket %d times (status=%d body=%s), want once: the chain admits a token that writes",
			liveSocketPattern, opened, response.Code, response.Body.String())
	}
}

func registerRefusal(t *testing.T) string {
	t.Helper()
	return registerRefusalOf(t, packageRegistries())
}

func registerRefusalOf(t *testing.T, registries routeRegistries) (refusal string) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			refusal, _ = recovered.(string)
			if refusal == "" {
				t.Fatalf("api.Register panicked with %v, want a refusal in words", recovered)
			}
		}
	}()
	registerWith(http.NewServeMux(), t.Context(), Deps{AgentTokens: sharedAgentTokens(t, "agent-token")}, registries)
	return ""
}

func withRouteRegistry(routes []routeDecl) routeRegistries {
	fresh := routeRegistries{
		api:      &routeRegistry{module: apiRegistry.module, defaults: apiRegistry.defaults, rows: apiRegistry.rowBuilders()},
		v1Legacy: &routeRegistry{module: v1LegacyRegistry.module, defaults: v1LegacyRegistry.defaults},
	}
	for _, route := range routes {
		if route.TestHook {
			fresh.api.decls = append(fresh.api.decls, route)
		} else {
			fresh.v1Legacy.decls = append(fresh.v1Legacy.decls, route)
		}
	}
	return fresh
}

type routeChange struct {
	route  string
	change func(*routeDecl)
}

func plantedRefusal(t *testing.T, changes ...routeChange) string {
	t.Helper()
	planted := slices.Clone(packageRegistries().declarations())
	for _, change := range changes {
		index := slices.IndexFunc(planted, func(route routeDecl) bool { return route.Method+" "+route.Pattern == change.route })
		if index < 0 {
			t.Fatalf("no route declares %s", change.route)
		}
		change.change(&planted[index])
	}
	return registerRefusalOf(t, withRouteRegistry(planted))
}

func TestRegisterRefusesARouteThatIsNotClassed(t *testing.T) {
	t.Parallel()
	if refusal := registerRefusal(t); refusal != "" {
		t.Fatalf("api.Register refused the read classes as they stand: %s", refusal)
	}
	const (
		unclassed = asOfCallerRow
		unknown   = "GET /api/v1/limits"
		unnoted   = "GET /api/v1/going/capability"
		write     = "POST /api/v1/issues/{key}/comments"
	)
	changes := []struct {
		why string
		routeChange
	}{
		{"a GET route stating no class", routeChange{unclassed, func(route *routeDecl) { route.Read = readEntry{} }}},
		{"a class that is no class", routeChange{unknown, func(route *routeDecl) { route.Read.Writes = readWrites(99) }}},
		{"a GET that writes with no WriteNote", routeChange{unnoted, func(route *routeDecl) {
			route.Read = readEntry{Writes: readWritesState, AsOf: asOfNoHistory}
		}}},
		{"a write stating a class", routeChange{write, func(route *routeDecl) { route.Read = readEntry{Writes: readWritesNothing} }}},
	}
	refused := func(t *testing.T, refusal, route string) {
		t.Helper()
		if !strings.Contains(refusal, "read class") || !strings.Contains(refusal, route+":") {
			t.Fatalf("api.Register refused %q, want a refusal of the read class naming %s", refusal, route)
		}
	}
	all := make([]routeChange, 0, len(changes))
	for _, change := range changes {
		all = append(all, change.routeChange)
		t.Run(change.why, func(t *testing.T) { refused(t, plantedRefusal(t, change.routeChange), change.route) })
	}
	t.Run("all four at once", func(t *testing.T) {
		refusal := plantedRefusal(t, all...)
		for _, change := range all {
			refused(t, refusal, change.route)
		}
	})
}

// TestRegisterRefusesTargetsPathIssueOnARouteThatIsNoCommentCreate: a route that states
// TargetsPathIssue and creates no comment on an issue (issueTargetRows) is refused at start, by name.
// The sight gate leaves the issue of such a route to what runs behind the hidden-target check, and
// only the comment creates ask there whether their caller sees it: a claim that stated the fact would
// claim a private project's issue for a caller that does not see it.
func TestRegisterRefusesTargetsPathIssueOnARouteThatIsNoCommentCreate(t *testing.T) {
	t.Parallel()
	for _, route := range []string{
		"POST /api/v1/issues/{key}/claim", "GET /api/v1/issues/{key}/comments", "GET /api/v1/issues/{key}",
		"POST /api/v1/projects/{key}/artifacts", "POST /api/v1/priorities",
		"GET /api/v1/asks/{id}", "POST /api/v1/asks/{id}/answer", "PUT /api/v1/me/threads/{id}/read",
	} {
		refusal := plantedRefusal(t, routeChange{route, func(declaration *routeDecl) { declaration.TargetsPathIssue = true }})
		if !strings.Contains(refusal, "states TargetsPathIssue") || !strings.Contains(refusal, route) {
			t.Errorf("api.Register refused %q, want a refusal of a stated TargetsPathIssue naming %s", refusal, route)
		}
	}
}

func TestAReadOnlyTokenIsRefusedBeforeTheIdempotencyKey(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const named = "a-named-token-that-writes"
	tokens := readOnlyWalkTokens(t, rig, caller)
	rig.broker.Says(named, liveNamedToken(caller.jkt))
	own := seedProject(t, rig, brokerTestProject, "Broker")
	if held := countRequestKeys(t, rig.database); held != 0 {
		t.Fatalf("the seed left %d request keys, want none before the test's own requests", held)
	}

	path := "/api/v1/issues/" + own.issue + "/comments"
	const key, body = "read-only-comment-press-1", "Written under the key a read-only token was refused under."
	comment := map[string]any{"body": body}
	post := func(request *http.Request, key string) *httptest.ResponseRecorder {
		t.Helper()
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}

	for _, token := range tokens {
		if why := notTheGatesRefusal(post(token.presenting(t, caller, http.MethodPost, path, comment), key), contracts.DispatchReadOnlyToken, token.cut); why != "" {
			t.Fatalf("%s: a comment under a key %s, want 403 %s", token.name, why, contracts.DispatchReadOnlyToken)
		}
		if held := countRequestKeys(t, rig.database); held != 0 {
			t.Fatalf("%s: the refused request left %d request keys, want none", token.name, held)
		}
		if why := notTheGatesRefusal(post(token.presenting(t, caller, http.MethodPost, path, comment), "not a key"), contracts.DispatchReadOnlyToken, token.cut); why != "" {
			t.Fatalf("%s: a comment under a malformed key %s, want 403 %s and not the key layer's %s",
				token.name, why, contracts.DispatchReadOnlyToken, contracts.IdempotencyKeyInvalid)
		}
		if held := countRequestKeys(t, rig.database); held != 0 {
			t.Fatalf("%s: the refused request left %d request keys, want none", token.name, held)
		}
	}

	written := post(caller.presenting(t, http.MethodPost, path, named, comment), key)
	if written.Code != http.StatusCreated {
		t.Fatalf("the named token's comment under the same key: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
	var comments int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where issue_key = $1 and body = $2`, own.issue, body).Scan(&comments); err != nil {
		t.Fatalf("count the comment: %v", err)
	}
	if comments != 1 {
		t.Fatalf("the issue holds %d of the comment, want the named token's one", comments)
	}
	if held := countRequestKeys(t, rig.database); held != 1 {
		t.Fatalf("the named token's write left %d request keys, want its own one: the key layer ran for it", held)
	}
	t.Logf("%d read-only tokens were refused a keyed comment under a sound key and a malformed one, and claimed no key", len(tokens))
}

var agentTokenLookup = regexp.MustCompile(`(?is)\bfrom\s+agent_(read_)?tokens\s+where\s+token_hash\b`)

func TestAnUnresolvedBearerKeepsTheAnswerItHadBeforeTheGate(t *testing.T) {
	t.Parallel()
	marked := &markedStatements{}
	handler, _, _ := newTestServer(t, testServerOptions{tracer: marked, identityCacheOff: true})

	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "An issue an unresolved bearer reads",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "revoked"}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint agent token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	revoked := decodeBody[agentTokenResponse](t, minted)
	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+revoked.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("revoke agent token: status=%d body=%s", response.Code, response.Body.String())
	}
	revokedReader := mintPersonalToken(t, handler, "alice", "revoked-reader", []string{model.ScopeRead, model.ScopePerson})
	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+revokedReader.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the read-only agent token: status=%d body=%s", response.Code, response.Body.String())
	}
	unknown, _ := newAgentToken()

	rows := []struct {
		method, path string
		body         string
		public       bool
	}{
		{http.MethodGet, "/api/v1", "", true},
		{http.MethodGet, "/api/v1/schema/blocks", "", true},
		{http.MethodGet, "/api/v2/openapi", "", true},
		{http.MethodGet, "/api/v1/limits", "", false},
		{http.MethodGet, "/api/v1/issues/" + issue, "", false},
		{http.MethodPost, "/api/v1/issues", `{"project":"TEST","title":"Never created"}`, false},
	}
	bearers := []struct {
		name, token, code string
	}{
		{"an unknown dsp_ bearer", unknown, "UNAUTHORIZED"},
		{"a revoked dsp_ bearer", revoked.Token, "TOKEN_REVOKED"},
		{"a revoked read-only dsp_ bearer", revokedReader.Token, "TOKEN_REVOKED"},
	}
	for _, bearer := range bearers {
		for _, row := range rows {
			marked.take()
			request := httptest.NewRequestWithContext(context.WithValue(t.Context(), countedRead{}, true),
				row.method, row.path, strings.NewReader(row.body))
			request.Header.Set("Authorization", "Bearer "+bearer.token)
			if row.body != "" {
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, "an-unresolved-bearer-creates-nothing")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			name := bearer.name + " on " + row.method + " " + row.path
			if row.public {
				if response.Code != http.StatusOK {
					t.Errorf("%s: status=%d body=%s, want 200: the row takes no credential", name, response.Code, response.Body.String())
				}
			} else if refusal := gateRefusalOf(response); response.Code != http.StatusUnauthorized || refusal.Code != bearer.code {
				t.Errorf("%s: status=%d body=%s, want 401 %s", name, response.Code, response.Body.String(), bearer.code)
			}
			lookups := 0
			for _, statement := range marked.take() {
				if writes, readable := writesOf(statement); len(writes) > 0 || !readable {
					t.Errorf("%s: the request wrote %v: %s", name, writes, statement)
				}
				if agentTokenLookup.MatchString(statement) {
					lookups++
				}
			}
			if lookups != 1 {
				t.Errorf("%s: the request looked the token up %d times, want once", name, lookups)
			}
		}
	}
}

type markedStatements struct{ sentStatements }

func (m *markedStatements) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	m.record(ctx, "insert into "+data.TableName.Sanitize()+" (copy from)")
	return ctx
}

func (m *markedStatements) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

var (
	tableWrite   = regexp.MustCompile(`(?i)\b(insert\s+into|update|delete\s+from|merge\s+into)\s+"?([a-z_][a-z0-9_."]*)`)
	writeWord    = regexp.MustCompile(`(?i)\b(insert|update|delete|merge)\b`)
	upsertUpdate = regexp.MustCompile(`(?i)\bdo\s+update\b`)
	mergeInto    = regexp.MustCompile(`(?i)\bmerge\s+into\b`)
	mergeAction  = regexp.MustCompile(`(?i)\bthen\s+(update|insert|delete)\b`)
	updateWord   = regexp.MustCompile(`(?i)\bupdate\b`)
)

var writesOfStatements sync.Map

type statementWrites struct {
	writes   []string
	readable bool
}

func writesOf(statement string) ([]string, bool) {
	known, ok := writesOfStatements.Load(statement)
	if !ok {
		writes, readable := readWritesOf(statement)
		known, _ = writesOfStatements.LoadOrStore(statement, statementWrites{writes: writes, readable: readable})
	}
	answer := known.(statementWrites)
	return slices.Clone(answer.writes), answer.readable
}

func TestReadAuditDistinguishesQuotedMergeEvidenceFromWrites(t *testing.T) {
	for _, example := range []struct {
		name, statement string
		writes          []string
	}{
		{name: "only reads", statement: `select jsonb_build_object('merge', head, 'notes', 'don''t update it') from pull_request_heads`},
		{name: "writes despite a quoted verb", statement: `with held as (update issues set title = 'merge' returning key) select key from held`,
			writes: []string{"update issues"}},
		{name: "writes inside a dollar-quoted body", statement: `do $$ begin delete from issues where title = 'merge'; end $$`,
			writes: []string{"delete issues"}},
	} {
		t.Run(example.name, func(t *testing.T) {
			writes, readable := writesOf(example.statement)
			if !readable || !slices.Equal(writes, example.writes) {
				t.Fatalf("writes = %v, readable = %t, want %v and readable", writes, readable, example.writes)
			}
		})
	}
}

func readWritesOf(statement string) ([]string, bool) {
	read := pgmigrate.WithoutCommentsAndStrings(statement)
	read = upsertUpdate.ReplaceAllString(read, "do upsert")
	if mergeInto.MatchString(read) {
		read = mergeAction.ReplaceAllString(read, "then merge_action")
	}
	var unverbed strings.Builder
	last := 0
	for _, at := range updateWord.FindAllStringIndex(read, -1) {
		unverbed.WriteString(read[last:at[0]])
		if updateNoWrite(read, at) {
			unverbed.WriteString("update_word")
		} else {
			unverbed.WriteString(read[at[0]:at[1]])
		}
		last = at[1]
	}
	unverbed.WriteString(read[last:])
	read = unverbed.String()
	matches := tableWrite.FindAllStringSubmatch(read, -1)
	writes := make([]string, 0, len(matches))
	for _, match := range matches {
		verb := strings.ToLower(strings.Fields(match[1])[0])
		table := strings.ToLower(strings.ReplaceAll(match[2], `"`, ""))
		if dot := strings.LastIndexByte(table, '.'); dot >= 0 {
			table = table[dot+1:]
		}
		writes = append(writes, verb+" "+table)
	}
	return writes, len(writeWord.FindAllString(read, -1)) == len(matches)
}

func updateNoWrite(read string, at []int) bool {
	before := strings.TrimRight(read[:at[0]], " \t\r\n")
	after := strings.TrimLeft(read[at[1]:], " \t\r\n")
	previous := strings.ToLower(before[strings.LastIndexFunc(before, func(r rune) bool { return !isSQLWordRune(r) })+1:])
	if previous == "for" || previous == "key" {
		return true
	}
	afterColumn := strings.HasSuffix(before, ".") || strings.HasSuffix(before, ",") || strings.HasSuffix(before, "(") || previous == "select"
	next := strings.ToLower(after)
	beforeColumnEnd := after == "" || strings.HasPrefix(after, ",") || strings.HasPrefix(after, ")") || strings.HasPrefix(after, "::") ||
		startsWithSQLWord(next, "from") || startsWithSQLWord(next, "as")
	return afterColumn && beforeColumnEnd
}

func isSQLWordRune(r rune) bool {
	return r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func startsWithSQLWord(s, word string) bool {
	return strings.HasPrefix(s, word) && (len(s) == len(word) || !isSQLWordRune(rune(s[len(word)])))
}
