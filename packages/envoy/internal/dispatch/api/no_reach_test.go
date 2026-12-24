package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const personNodesRoute = "GET /api/v1/people/{login}/nodes"

var traversalWords = []string{
	"depth", "direction", "edge", "edges", "filter", "kind", "kinds",
	"node", "nodes", "relation", "relations", "traverse", "via",
}

const (
	contractsModule          = "packages/contracts/src/dispatch-api.ts"
	contractsModuleV2        = "packages/contracts/src/dispatch-api-v2.ts"
	contractsModuleTestHooks = "packages/contracts/src/dispatch-api-test-hooks.ts"
)

type versionContracts struct{ module, generated string }

var contractsOf = map[apiVersion]versionContracts{
	apiV1: {module: contractsModule, generated: "./dispatch-api.generated"},
	apiV2: {module: contractsModuleV2, generated: "./dispatch-api-v2.generated"},
}

var testHookContracts = versionContracts{module: contractsModuleTestHooks, generated: "./dispatch-api-test-hooks.generated"}

// TestTheStoreAddsNoReachAndNoReadChangesShape is this child's negative control. The node and
// tuple store is a second way to hold what Dispatch already held, so the risk it carries is
// reach: a new read that answers more than the read it stands beside, or an old read that
// quietly answers something else. Each sub-test holds one half of that.
func TestTheStoreAddsNoReachAndNoReadChangesShape(t *testing.T) {
	t.Parallel()
	t.Run("the person read is one route and takes no kind, filter or traversal", onePersonRead)
	t.Run("the person read admits a person and nobody else", personReadReach)
	t.Run("every route the table held before this child keeps the shape the contracts declare", declaredShapesUnchanged)
	t.Run("a declared shape is not an authorization", threeBadRequests)
	t.Run("a build that cannot address the new kinds reads what it read before", olderBuildReadsTheGraph)
	t.Run("the comment read and the block read are unchanged, in answer and in plan", readsUnchanged)
	t.Run("an ask's followers who never commented read the same before and after the backfill", followersAcrossTheBackfill)
}

func onePersonRead(t *testing.T) {
	rows := (&server{deps: everyRouteDeps()}).routes()
	var found []apiRoute
	for _, route := range rows {
		if strings.HasPrefix(route.Pattern, "/api/v1/people/") {
			found = append(found, route)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the table holds %d person route(s), want exactly one: %v", len(found), routeNames(found))
	}
	read := found[0]
	if name := read.Method + " " + read.Pattern; name != personNodesRoute {
		t.Fatalf("the person read is %q, want %q", name, personNodesRoute)
	}
	if strings.TrimSpace(read.Description) == "" {
		t.Fatal("the person read carries no description")
	}
	for _, other := range rows {
		if other.Pattern != read.Pattern && other.Description == read.Description {
			t.Fatalf("%s %s shares its description with the person read", other.Method, other.Pattern)
		}
	}
	if read.Auth != authAny {
		t.Fatalf("the person read is %q, want %q: a person reaches it and nobody else", read.Auth, authAny)
	}
	if want := []string{model.ScopePerson}; !slices.Equal([]string(read.OAuthScopes), want) {
		t.Fatalf("the person read needs %v, want %v, which is how gateRouteScopes refuses the shared token",
			read.OAuthScopes, want)
	}
	if !read.Shape.stated() {
		t.Fatalf("%s declares no shape", personNodesRoute)
	}
	shape := read.Shape
	keys := queryTagsOf(shape.Params)
	sort.Strings(keys)
	if want := []string{"limit", "offset"}; !slices.Equal(keys, want) {
		t.Fatalf("the person read takes the query %v, want %v", keys, want)
	}
}

func personReadReach(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A person's page", "Spec.\n")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "Alice wrote this."}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("seed a comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	personal := personalTokenHolding(t, database, model.ScopePerson)
	const page = "/api/v1/people/alice/nodes"

	anonymous := personPageRequest(t, handler, page, "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous caller: status=%d body=%s, want 401", anonymous.Code, anonymous.Body.String())
	}
	shared := personPageRequest(t, handler, page, "agent-token")
	if shared.Code != http.StatusForbidden {
		t.Fatalf("the shared agent bearer: status=%d body=%s, want 403", shared.Code, shared.Body.String())
	}
	if refusal := decodeBody[refusalAnswer](t, shared); refusal.Code != apicode.OAuthScopeRequired.V1Name() {
		t.Fatalf("the shared agent bearer is refused %+v, want %s", refusal, apicode.OAuthScopeRequired.V1Name())
	}

	answered := personPageRequest(t, handler, page, personal)
	if answered.Code != http.StatusOK {
		t.Fatalf("a person-scoped credential: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	read := decodeBody[personNodes](t, answered)
	if read.Person != "alice" || read.Total != 1 || len(read.Rows) != 1 {
		t.Fatalf("the page = %+v, want alice's one authored comment", read)
	}
	row := read.Rows[0]
	if row.Kind != "comment" || row.ID != comment.ID {
		t.Fatalf("the row = %+v, want the comment %s", row, comment.ID)
	}
	if !slices.Equal(row.Relations, []string{"authored_by"}) {
		t.Fatalf("the row's relations = %v, want authored_by alone", row.Relations)
	}
	if want := "/issues/" + issue.Key + "/comments/" + comment.ID; row.Href != want {
		t.Fatalf("the row opens at %q, want %q", row.Href, want)
	}
	if cookie := dispatchRequest(t, handler, http.MethodGet, page, nil, "alice"); cookie.Code != http.StatusOK {
		t.Fatalf("alice reading her own page: status=%d body=%s, want 200", cookie.Code, cookie.Body.String())
	}

	unknown := personPageRequest(t, handler, "/api/v1/people/nobody-at-all/nodes", personal)
	signedIn := personPageRequest(t, handler, "/api/v1/people/bob/nodes", personal)
	for _, answer := range []*httptest.ResponseRecorder{unknown, signedIn} {
		if answer.Code != http.StatusNotFound {
			t.Fatalf("an unknown login: status=%d body=%s, want 404", answer.Code, answer.Body.String())
		}
	}
	if unknown.Body.String() != signedIn.Body.String() {
		t.Fatalf("the two 404s differ:\n %s\n %s", unknown.Body.String(), signedIn.Body.String())
	}
	if body := unknown.Body.String(); strings.Contains(body, "nobody-at-all") || strings.Contains(body, "person") {
		t.Fatalf("the 404 tells the caller something: %s", body)
	}

	carol := personalTokenOwnedBy(t, database, "carol", model.ScopePerson)
	for _, own := range []*httptest.ResponseRecorder{
		personPageRequest(t, handler, "/api/v1/people/carol/nodes", carol),
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/people/Carol/nodes", nil, "carol"),
	} {
		if own.Code != http.StatusOK {
			t.Fatalf("carol reading her own page with no node: status=%d body=%s, want 200", own.Code, own.Body.String())
		}
		if read := decodeBody[personNodes](t, own); read.Person != "carol" || read.Total != 0 || len(read.Rows) != 0 {
			t.Fatalf("carol's own page with no node = %+v, want carol's page with no rows", read)
		}
	}
	if other := personPageRequest(t, handler, "/api/v1/people/carol/nodes", personal); other.Code != http.StatusNotFound ||
		other.Body.String() != unknown.Body.String() {
		t.Fatalf("alice reading carol's page with no node: status=%d body=%s, want the same 404 an unknown login reads",
			other.Code, other.Body.String())
	}
}

func followersAcrossTheBackfill(t *testing.T) {
	ctx := context.Background()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Followers", "Spec.\n")
	asker := map[string]any{"kind": "session", "id": "019a1c0c-1111-7000-8000-000000000001"}
	follower := "019a1c0c-1111-7000-8000-000000000002"
	opened := decodeBody[model.Ask](t, created(t, "a session's ask", sessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Who follows?", "actor": asker})))
	if followed := sessionRequest(t, handler, http.MethodPut, "/api/v1/asks/"+opened.ID+"/followers/"+follower,
		map[string]any{"actor": map[string]any{"kind": "session", "id": follower}}); followed.Code != http.StatusNoContent {
		t.Fatalf("follow the ask as %s: status=%d body=%s", follower, followed.Code, followed.Body.String())
	}

	previousAsker, previousFollower := "019a1c0c-2222-7000-8000-000000000001", "019a1c0c-2222-7000-8000-000000000002"
	var previous string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question) values ($1, $2, 'Who followed before?') returning id::text
	`, issue.Key, `{"kind":"session","id":"`+previousAsker+`"}`).Scan(&previous); err != nil {
		t.Fatalf("write the previous release's ask: %v", err)
	}
	for _, session := range []string{previousAsker, previousFollower} {
		if _, err := database.Pool.Exec(ctx,
			`insert into ask_followers (ask_id, session_id) values ($1, $2)`, previous, session); err != nil {
			t.Fatalf("write the previous release's follower %s: %v", session, err)
		}
	}

	type answer struct{ edges, followers string }
	read := func(ask string) answer {
		t.Helper()
		edges := readGraph(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/ask/" + ask}, "kind": {"followed_by"}}).Edges
		encodedEdges, err := json.Marshal(edges)
		if err != nil {
			t.Fatalf("encode the followed_by edges of %s: %v", ask, err)
		}
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask+"/followers", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list the followers of %s: status=%d body=%s", ask, listed.Code, listed.Body.String())
		}
		return answer{edges: string(encodedEdges), followers: listed.Body.String()}
	}
	followedBy := func(ask string) []string {
		t.Helper()
		var sessions []string
		for _, edge := range readGraph(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/ask/" + ask}, "kind": {"followed_by"}}).Edges {
			sessions = append(sessions, edge.Node.Kind+":"+edge.Node.ID)
		}
		sort.Strings(sessions)
		return sessions
	}
	followerRows := func(ask string) []string {
		t.Helper()
		var sessions []string
		for _, row := range decodeBody[askFollowersRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask+"/followers", nil, "alice")).Followers {
			sessions = append(sessions, "session:"+row.SessionID)
		}
		sort.Strings(sessions)
		return sessions
	}

	apiBefore, previousBefore := read(opened.ID), read(previous)
	if got, want := followedBy(opened.ID), []string{"session:" + asker["id"].(string), "session:" + follower}; !slices.Equal(got, want) {
		t.Fatalf("the ask opened and followed through the API answers followed_by %v before the backfill, want %v", got, want)
	}
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	apiAfter, previousAfter := read(opened.ID), read(previous)
	if apiAfter != apiBefore {
		t.Fatalf("the ask opened through the API reads differently after the backfill:\nbefore %+v\nafter  %+v", apiBefore, apiAfter)
	}
	if previousAfter.followers != previousBefore.followers {
		t.Fatalf("the previous release's ask lists other Follower rows after the backfill:\nbefore %s\nafter  %s",
			previousBefore.followers, previousAfter.followers)
	}
	if got, want := followedBy(previous), followerRows(previous); len(want) != 2 || !slices.Equal(got, want) {
		t.Fatalf("the previous release's ask answers followed_by %v after the backfill, want one edge per Follower row %v, as the previous release answered them",
			got, want)
	}
}

func personPageRequest(t *testing.T, handler http.Handler, target, credential string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if credential != "" {
		request.Header.Set("Authorization", "Bearer "+credential)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func routeNames(routes []apiRoute) []string {
	names := make([]string, len(routes))
	for i, route := range routes {
		names[i] = route.Method + " " + route.Pattern
	}
	return names
}

func routesBeforeThisChild(t *testing.T, testHooks bool) []apiRoute {
	t.Helper()
	deps := Deps{}
	if testHooks {
		deps = everyRouteDeps()
	}
	var rows []apiRoute
	for _, route := range (&server{deps: deps}).routes() {
		if route.Method+" "+route.Pattern == personNodesRoute {
			continue
		}
		rows = append(rows, route)
	}
	if len(rows) < 100 {
		t.Fatalf("the table holds %d rows before this child, which is too few to be the table", len(rows))
	}
	return rows
}

func declaredShapesUnchanged(t *testing.T) {
	root := repositoryRoot(t)
	public := routesBeforeThisChild(t, false)
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		holdRoutesToContracts(t, root, contractsOf[version], openAPIDocumentPathOf(version),
			committedDocument(t, root, version), servedAt(version, public))
	})
	served := map[string]bool{}
	for _, route := range public {
		served[route.Method+" "+route.Pattern] = true
	}
	hooks := slices.DeleteFunc(routesBeforeThisChild(t, true), func(route apiRoute) bool {
		return served[route.Method+" "+route.Pattern]
	})
	if len(hooks) == 0 {
		return
	}
	t.Run("test hooks", func(t *testing.T) {
		document := committedDocumentAt(t, root, OpenAPITestHooksDocumentPath,
			renderOpenAPIAt(t, OpenAPITestHooksDocumentPath), "go run -tags testhooks ./cmd/dispatch openapi")
		holdRoutesToContracts(t, root, testHookContracts, OpenAPITestHooksDocumentPath, document, hooks)
	})
}

func holdRoutesToContracts(t *testing.T, root string, files versionContracts, documentPath string, document committedOpenAPIShapes, routes []apiRoute) {
	t.Helper()
	module := readRepositoryFile(t, root, files.module)
	if !strings.Contains(module, `export type * from "`+files.generated+`";`) {
		t.Fatalf("%s no longer re-exports the generated module, so what it declares is not what the table answers",
			files.module)
	}
	for _, route := range routes {
		operations, held := document.Paths[route.Pattern]
		if !held {
			t.Errorf("%s %s is in the table and in no path of %s", route.Method, route.Pattern, documentPath)
			continue
		}
		if _, served := operations[strings.ToLower(route.Method)]; !served {
			t.Errorf("%s %s is in the table and %s declares no %s for it",
				route.Method, route.Pattern, documentPath, strings.ToLower(route.Method))
		}
	}
}

type committedOpenAPIShapes struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]openAPISchema `json:"schemas"`
	} `json:"components"`
}

type openAPISchema struct {
	Ref        string                   `json:"$ref"`
	Properties map[string]openAPISchema `json:"properties"`
	Required   []string                 `json:"required"`
	Items      *openAPISchema           `json:"items"`
	AnyOf      []openAPISchema          `json:"anyOf"`
	OneOf      []openAPISchema          `json:"oneOf"`
}

func committedDocument(t *testing.T, root string, version apiVersion) committedOpenAPIShapes {
	t.Helper()
	return committedDocumentAt(t, root, openAPIDocumentPathOf(version), renderOpenAPI(t, version),
		fmt.Sprintf("envoy-dispatch openapi --version %d", version))
}

func committedDocumentAt(t *testing.T, root, documentPath string, rendered []byte, command string) committedOpenAPIShapes {
	t.Helper()
	committed, err := openapifiles.Read(filepath.Join(root, filepath.FromSlash(documentPath)))
	if err != nil {
		t.Fatalf("read the committed %s: %v", documentPath, err)
	}
	if !bytes.Equal(committed, rendered) {
		t.Fatalf("%s is not what the table renders: run `%s`", documentPath, command)
	}
	var document committedOpenAPIShapes
	if err := json.Unmarshal(committed, &document); err != nil {
		t.Fatalf("decode the committed %s: %v", documentPath, err)
	}
	return document
}

func schemaFields(document committedOpenAPIShapes) map[string][]string {
	schemas := make(map[string][]string, len(document.Components.Schemas))
	for name, schema := range document.Components.Schemas {
		schemas[name] = slices.Sorted(maps.Keys(schema.Properties))
	}
	return schemas
}

func readRepositoryFile(t *testing.T, root, path string) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(source)
}

func threeBadRequests(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		dashboardAssets: holdingSourceMap(storedSourceMapName),
		ciStamps:        stampedCIStamps{},
	})
	rows := routesBeforeThisChild(t, false)

	for _, route := range rows {
		if route.Auth == authPublic {
			continue
		}
		response := personPageRequest(t, handler, routeProbePath(route.Pattern), "")
		if route.Method != http.MethodGet {
			response = probeWithoutCredential(t, handler, route)
		}
		if refused, _ := authRefusal(response); !refused {
			t.Errorf("%s %s answers an anonymous caller %d %s, want a refusal",
				route.Method, route.Pattern, response.Code, firstLine(response.Body.String()))
		}
	}

	owned := seedTwoProjects(t, handler, database)
	setDefaultRepository(t, handler, "TEST", "acme/widgets")
	reasoning := reasoningCrossProject(owned)
	fillCoverageCounts(t, database)
	var probed []string
	for _, route := range rows {
		name := route.Method + " " + route.Pattern
		if request, ours := reasoning[name]; ours {
			delete(reasoning, name)
			probed = append(probed, name)
			probeAcrossProjects(t, handler, name, request, owned)
			continue
		}
		target, addressable := crossProjectPath(t, route, owned)
		if !addressable {
			continue
		}
		probed = append(probed, route.Method+" "+target)
		response := crossProjectRequest(t, handler, route, target, owned)
		if strings.Contains(route.Pattern, "/architecture-sources/{owner}/{repo}") {
			if code := responseCode(t, response); response.Code != http.StatusNotFound || code != "SOURCE_NOT_FOUND" {
				t.Errorf("%s answers %d %s for another project's architecture source, want 404 SOURCE_NOT_FOUND: %s",
					route.Method+" "+target, response.Code, code, firstLine(response.Body.String()))
			}
			continue
		}
		if response.Code < 400 {
			t.Errorf("%s answers %d for an identifier of another project: %s",
				route.Method+" "+target, response.Code, firstLine(response.Body.String()))
			continue
		}
		if response.Code >= 500 {
			t.Errorf("%s fails %d for an identifier of another project rather than refusing it: %s",
				route.Method+" "+target, response.Code, firstLine(response.Body.String()))
			continue
		}
		if code := responseCode(t, response); code == contracts.StepWriterCode {
			t.Errorf("%s refuses the probe's caller %d %s before it reads the identifier, so the probe proves nothing about it",
				route.Method+" "+target, response.Code, code)
		} else if code == contracts.StepInputCode {
			t.Errorf("%s refuses the probe's body %d %s rather than the identifier's project, so the probe proves nothing about it: %s",
				route.Method+" "+target, response.Code, code, firstLine(response.Body.String()))
		} else if refused, why := authRefusal(response); refused {
			t.Errorf("%s refuses the probe's caller %s before it reads the identifier, so the probe proves nothing about it",
				route.Method+" "+target, why)
		}
	}
	if sources := listSources(t, handler, "TEST"); !slices.ContainsFunc(sources, func(source architectureSourceResponse) bool {
		return source.Repo == owned.architectureSource
	}) {
		t.Errorf("GET /api/v1/projects/TEST/architecture-sources lists %q after the probe, without the source %s it sent under OTH",
			sourceStrings(sources), owned.architectureSource)
	}
	if len(reasoning) > 0 {
		t.Fatalf("the table holds no row of %v, so the request about another project each was written for went to no route",
			slices.Sorted(maps.Keys(reasoning)))
	}
	if sources := listSpecSources(t, handler, "TEST"); !slices.ContainsFunc(sources, func(source specSourceRead) bool {
		return source.Repo == owned.specSource
	}) {
		t.Errorf("GET /api/v1/projects/TEST/spec-sources lists %v after the probe, without the source %s it sent under OTH", specSourceStrings(sources), owned.specSource)
	}
	if len(probed) < 5 {
		t.Fatalf("only %d route(s) were probed with another project's identifier, which is too few to prove anything", len(probed))
	}
	t.Logf("%d routes were probed with another project's identifier: %s", len(probed), strings.Join(probed, ", "))

	if _, err := served.horizon().Await(t.Context()); err != nil {
		t.Fatalf("await an event horizon above the seeded events: %v", err)
	}
	queries := routeProbeQueries(owned)
	answered := 0
	for _, route := range rows {
		if route.Method != http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		target := seededProbePath(route.Pattern, owned)
		if query, held := queries[name]; held {
			target += "?" + query
		}
		plain := dispatchRequest(t, handler, route.Method, target, nil, "alice")
		walk := undeclaredTraversal(route)
		if bound, grows := growingReads[name]; grows && plain.Code < 400 {
			held, readRows := bound(plain.Body.Bytes())
			if !readRows {
				t.Errorf("%s answers %s at %s on its own, so no bound holds its traversal probe to the rows it read",
					name, answerShape(plain.Body.Bytes()), target)
				continue
			}
			walk = held + "&" + walk
		}
		walkedTarget := target + "?" + walk
		if _, held := queries[name]; held {
			walkedTarget = target + "&" + walk
		}
		walked := dispatchRequest(t, handler, route.Method, walkedTarget, nil, "alice")
		if reason, exempt := routesNoSeedAnswers[name]; exempt {
			if plain.Code < 400 {
				t.Errorf("%s answers %d at %s, and routesNoSeedAnswers holds it as a route no seed answers (%s): take it off that list",
					name, plain.Code, target, reason)
			}
		} else if plain.Code >= 400 {
			t.Errorf("%s answers %d at %s on its own, so its traversal probe reads no row: %s",
				name, plain.Code, target, firstLine(plain.Body.String()))
		} else {
			answered++
		}
		if route.decoded() {
			code, _, _ := codePair(route.Version, apicode.QueryKeyUnknown)
			sent, _ := url.ParseQuery(walk)
			var refusal queryKeyUnknownBody
			_ = json.Unmarshal(walked.Body.Bytes(), &refusal)
			if declared := declaredQueryOf(route); walked.Code != http.StatusBadRequest || refusal.Code != code ||
				!sent.Has(refusal.Key) || !slices.Equal(refusal.Declared, declared) {
				t.Errorf("%s answers %d at %s with a traversal parameter, want 400 %s naming one of the words it was sent and %v: %s",
					name, walked.Code, target, code, declared, firstLine(walked.Body.String()))
			}
			continue
		}
		if plain.Code != walked.Code {
			t.Errorf("%s answers %d at %s on its own and %d with a traversal parameter: %s",
				name, plain.Code, target, walked.Code, firstLine(walked.Body.String()))
			continue
		}
		if before, after := answerShape(plain.Body.Bytes()), answerShape(walked.Body.Bytes()); before != after {
			t.Errorf("%s answers %s at %s on its own and %s with a traversal parameter",
				name, before, target, after)
		}
	}
	if answered < 60 {
		t.Fatalf("only %d read answered a row for the traversal probe, which is too few to prove anything", answered)
	}
	t.Logf("%d reads answered a row for the traversal probe", answered)
}

var routesNoSeedAnswers = map[string]string{
	"GET /api/v1/github/app-installation/{owner}/{repo}":                 "a GitHub App private key",
	"GET /api/v1/delivery/timeline":                                      "delivery settings",
	"GET /api/v1/delivery/measures":                                      "delivery settings",
	"GET /api/v1/delivery/pipeline":                                      "delivery settings",
	"GET /api/v1/delivery/runs/{id}":                                     "a delivery run",
	"GET /api/v1/issues/{key}/subscribers":                               "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/artifacts/{id}/subscribers":                             "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/agents":                                                 "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/agents/states":                                          "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest":                   "a handoff",
	"GET /api/v1/handoffs/{id}":                                          "a handoff",
	"GET /api/v1/going/requests/{id}/stream":                             "a going request's answer run",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}":                   "a session's own document",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": "a session's own document",
	"GET /api/v1/agents/{session_id}/stream/history":                     "a live session that answers its cursor through the agent stream relay (NATS)",
	"GET /api/v1/broadcasts/{id}":                                        "a broadcast",
	"GET /api/v1/credential-grants":                                      "the agent-secrets broker",
	"GET /api/v1/machine-logins":                                         "the agent-secrets broker",
	"GET /api/v1/signins":                                                "the agent-secrets broker",
	"GET /api/v1/projects/{key}/results":                                 "a stored result of a spec check, which a CI run's results token or Dispatch's read of a CI-results run writes, and the commit it is read by (?commit=)",
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail":                 "a repository the merge window serves (DISPATCH_MERGE_WINDOW_REPOS)",
	"GET /api/v1/covered-repositories":                                   "a verified service-account token, or the broker token of an account entry that names no person and no project, which the probe's person is not",

	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "a GitHub App private key",
	"GET /api/v2/delivery/timeline":                            "delivery settings",
	"GET /api/v2/delivery/measures":                            "delivery settings",
	"GET /api/v2/delivery/pipeline":                            "delivery settings",
	"GET /api/v2/deploy-runs/{id}":                             "a run of the deploy repository",
	"GET /api/v2/issues/{key}/subscribers":                     "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/artifacts/{id}/subscribers":                   "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents":                                       "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/states":                                "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/{session_id}/stream/history":           "a live session that answers its cursor through the agent stream relay (NATS)",
	"GET /api/v2/handoffs/{id}":                                "a handoff",
	"GET /api/v2/going-requests/{id}/stream":                   "a going request's answer run",
	"GET /api/v2/broadcasts/{id}":                              "a broadcast",
	"GET /api/v2/credential-grants":                            "the agent-secrets broker",
	"GET /api/v2/merge-bot/groups":                             "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the recorded-group read",
	"GET /api/v2/merge-bot/shadow":                             "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the records or GitHub reads",
	"GET /api/v2/credential-requests":                          "the agent-secrets broker",
	"GET /api/v2/machine-logins":                               "the agent-secrets broker",
	"GET /api/v2/me/signins":                                   "the agent-secrets broker",
	"GET /api/v2/artifacts/{id}/changes":                       "two stored versions of one document",
	"GET /api/v2/covered-repositories":                         "a verified service-account token, or the broker token of an account entry that names no person and no project, which the probe's person is not",
	"GET /api/v2/projects/{key}/exclusion-roster":              "a configured read-only broker service, which the probe's person is not",

	"GET /api/v1/definitions/{id}": "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v2/definitions/{id}": "a definition of alice's, which only a Define on a model group writes",

	"GET /api/v1/me/github-account": "a verified browser principal, which a header identity never names",
	"GET /api/v2/me/github-account": "a verified browser principal, which a header identity never names",

	"GET /api/v1/members":                            "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v2/members":                            "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v1/access/person":                      "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/access/person":                      "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v1/projects/{key}/membership":          "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/projects/{key}/membership":          "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/access/projects/{key}/repositories": "a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names, which the probe's person is not",
}

func routeProbeQueries(owned crossProject) map[string]string {
	spec := "dispatch://" + owned.issue + "/spec"
	referenceReads := url.Values{"read": {
		"/api/v1/issues/" + owned.issue + "/summary",
		"/api/v1/asks/" + owned.ask,
		"/api/v1/comments/" + owned.comment,
		"/api/v1/references/questions?" + url.Values{"kind": {"comment"}, "id": {owned.comment}}.Encode(),
	}}.Encode()
	now := time.Now().UTC()
	searchedWindow := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	stampQuery := url.Values{
		"issue": {owned.issue}, "owner": {"acme"}, "repo": {"widgets"},
		"number": {"17"}, "sha": {strings.Repeat("a", 40)},
	}.Encode()
	return map[string]string{
		"GET /api/v1/search-records":               searchedWindow,
		"GET /api/v1/search":                       url.Values{"q": {"project"}}.Encode(),
		"GET /api/v1/search/results":               url.Values{"q": {"project"}}.Encode(),
		"GET /api/v1/references":                   url.Values{"to": {"dispatch://" + owned.issue}}.Encode(),
		"GET /api/v1/references/questions":         url.Values{"kind": {"comment"}, "id": {owned.comment}}.Encode(),
		"GET /api/v1/reference-reads":              referenceReads,
		"GET /api/v1/reference-targets":            url.Values{"ref": {"dispatch://" + owned.issue, spec}}.Encode(),
		"GET /api/v1/block-links":                  url.Values{"from": {spec}, "to": {spec}}.Encode(),
		"GET /api/v1/lenses":                       url.Values{"on": {spec}}.Encode(),
		"GET /api/v1/issues/resolve":               url.Values{"ref": {owned.issue}}.Encode(),
		"GET /api/v1/asks/open":                    url.Values{"project": {"TEST"}}.Encode(),
		"GET /api/v1/credential-requests":          url.Values{"approver": {"me"}}.Encode(),
		"GET /api/v1/near-copy-checks":             url.Values{"project": {"TEST"}}.Encode(),
		"GET /api/v1/deploys":                      url.Values{"repo": {owned.deployRepo}}.Encode(),
		"GET /api/v1/ci-verification":              stampQuery,
		"GET /api/v1/artifacts/{id}/changes":       url.Values{"from": {"1"}, "to": {"2"}}.Encode(),
		"GET /api/v1/agents/known":                 url.Values{"id": {sessionActor()["id"].(string)}}.Encode(),
		"GET /api/v1/agents/states":                url.Values{"id": {sessionActor()["id"].(string)}}.Encode(),
		"GET /api/v1/issues/{key}/handoffs/bodies": url.Values{"ids": {"00000000-0000-0000-0000-000000000001"}}.Encode(),

		"GET /api/v2/search-results":        url.Values{"q": {"project"}}.Encode(),
		"GET /api/v2/references":            url.Values{"to": {"dispatch://" + owned.issue}}.Encode(),
		"GET /api/v2/reference-reads":       referenceReads,
		"GET /api/v2/reference-targets":     url.Values{"ref": {"dispatch://" + owned.issue}}.Encode(),
		"GET /api/v2/block-links":           url.Values{"from": {spec}, "to": {spec}}.Encode(),
		"GET /api/v2/lenses":                url.Values{"on": {spec}}.Encode(),
		"GET /api/v2/nodes":                 url.Values{"person": {"alice"}}.Encode(),
		"GET /api/v2/known-sessions":        url.Values{"id": {sessionActor()["id"].(string)}}.Encode(),
		"GET /api/v2/agents/states":         url.Values{"id": {sessionActor()["id"].(string)}}.Encode(),
		"GET /api/v2/deploys":               url.Values{"repo": {owned.deployRepo}}.Encode(),
		"GET /api/v2/ci-verification":       stampQuery,
		"GET /api/v2/search-records":        searchedWindow,
		"GET /api/v2/events/pages":          url.Values{"issue": {owned.issue}}.Encode(),
		"GET /api/v2/merge-bot/staging":     url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/merge-bot/tree-checks": url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/merge-bot/journal":     url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/workflow-changes":      url.Values{"day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/repositories/{owner}/{repo}/forward-merge": url.Values{
			"base": {"main"},
			"from": {"1111111111111111111111111111111111111111"},
			"to":   {"2222222222222222222222222222222222222222"},
		}.Encode(),
		"GET /api/v2/merge-window/decisions": url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/design-gate-changes":    url.Values{"day": {"2026-12-07"}}.Encode(),

		"GET /api/v1/agents/{session_id}/stream/history": url.Values{"before": {"probe"}}.Encode(),
		"GET /api/v2/agents/{session_id}/stream/history": url.Values{"before": {"probe"}}.Encode(),
		"GET /api/v1/words": url.Values{"reader": {"alice"}}.Encode(),
		"GET /api/v2/words": url.Values{"reader": {"alice"}}.Encode(),
		"GET /api/v1/projects/{key}/legion/observations": searchedWindow,
		"GET /api/v2/projects/{key}/legion/observations": searchedWindow,

		"GET /api/v1/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
		"GET /api/v2/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
	}
}

var growingReads = map[string]func(answered []byte) (string, bool){
	"GET /api/v1/events/log":            eventLogBound,
	"GET /api/v1/issues/{key}/events":   eventFeedBound,
	"GET /api/v1/artifacts/{id}/events": eventFeedBound,
}

func eventFeedBound(answered []byte) (string, bool) {
	var events []struct {
		Seq int `json:"seq"`
	}
	if err := json.Unmarshal(answered, &events); err != nil || len(events) == 0 {
		return "", false
	}
	newest := 0
	for _, event := range events {
		newest = max(newest, event.Seq)
	}
	return url.Values{"before": {strconv.Itoa(newest + 1)}}.Encode(), true
}

func eventLogBound(answered []byte) (string, bool) {
	var events []json.RawMessage
	if err := json.Unmarshal(answered, &events); err != nil || len(events) == 0 {
		return "", false
	}
	return url.Values{"limit": {strconv.Itoa(len(events))}}.Encode(), true
}

func seededProbePath(pattern string, owned crossProject) string {
	path := pattern
	for _, replacement := range []struct{ from, to string }{
		{"/issues/{key}/artifacts/{slug}", "/issues/" + owned.issue + "/artifacts/" + owned.slug},
		{"/projects/{key}/artifacts/{slug}", "/projects/TEST/artifacts/" + owned.documentSlug},
		{"/projects/{key}", "/projects/TEST"},
		{"/issues/{key}", "/issues/" + owned.issue},
		{"/comments/{id}", "/comments/" + owned.comment},
		{"/asks/{id}", "/asks/" + owned.ask},
		{"/messages/{id}", "/messages/" + owned.message},
		{"/artifacts/{id}", "/artifacts/" + owned.document},
		{"/documents/{id}", "/documents/" + owned.document},
		{"/priorities/{id}", "/priorities/" + owned.priority},
		{"/near-copy-checks/{id}", "/near-copy-checks/" + owned.nearCopyCheck},
		{"{block_id}", owned.documentBlock},
		{"/me/marks/{kind}/{id}", "/me/marks/issue/" + owned.issue},
		{"/source-maps/{file}", "/source-maps/" + storedSourceMapName},
		{"/going-runs/{id}", "/going-runs/" + owned.goingRun},
		{"/agents/{session_id}/stream/history", "/agents/" + plannerSessionID + "/stream/history"},
	} {
		path = strings.ReplaceAll(path, replacement.from, replacement.to)
	}
	return routeProbePath(path)
}

func undeclaredTraversal(route apiRoute) string {
	declared := declaredQueryOf(route)
	query := url.Values{}
	for _, word := range traversalWords {
		if !slices.Contains(declared, word) {
			query.Set(word, "comment")
		}
	}
	return query.Encode()
}

func declaredQueryOf(route apiRoute) []string {
	if route.decoded() {
		return declaredQueryKeys(route.Query)
	}
	return queryTagsOf(route.shape().Params)
}

func probeWithoutCredential(t *testing.T, handler http.Handler, route apiRoute) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), route.Method,
		routeProbePath(route.Pattern), strings.NewReader(routeProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func routeProbeBodyValue(route apiRoute) any {
	if route.Method == http.MethodGet {
		return nil
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(routeProbeBody(route)), &body); err != nil {
		return nil
	}
	return body
}

type crossProject struct {
	otherKey, otherIssue                           string
	issue, comment, ask                            string
	artifact, slug, block                          string
	message, document, documentSlug, documentBlock string
	step, retro, plan                              string
	priority                                       string
	architectureSource                             string
	specSource                                     string
	nearCopyCheck                                  string
	deployRepo                                     string
	goingRun                                       string
	tradeoff, premortem, constraint                lensOrConstraint
}

type lensOrConstraint struct{ address, id string }

func (node lensOrConstraint) storeAddress() string {
	return strings.TrimPrefix(node.address, "dispatch://")
}

func seedTwoProjects(t *testing.T, handler http.Handler, database *store.Store) crossProject {
	t.Helper()
	createDuplicateTestProject(t, handler, "OTH")
	other := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "OTH", "title": "Another project's issue", "spec": "Other.\n"}, "alice"))
	issue := createInteractionIssue(t, handler, "TEST", "A project's own issue", "Introduction.\n\nTarget passage.\n")
	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "design.md", "content": "A design of this project.\n"}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("seed a document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	design := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	owned := crossProject{
		otherKey: "OTH", otherIssue: other.Key,
		issue: issue.Key, artifact: issue.PrimaryArtifactID, slug: design.Slug,
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "A comment of this project."}, "alice"))
	owned.comment = comment.ID
	owned.ask = createIssueAsk(t, handler, issue.Key, "A question of this project?")
	owned.block = firstBlockOf(t, handler, issue.PrimaryArtifactID)
	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "A message of this project."}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("seed a message: status=%d body=%s", message.Code, message.Body.String())
	}
	owned.message = decodeBody[struct {
		ID string `json:"id"`
	}](t, message).ID
	owned.step = uuid.NewString()
	putStepOK(t, handler, issue.Key, owned.step, implementerStart(daemonSessionOf("TEST")))
	owned.retro = uuid.NewString()
	putStepOK(t, handler, issue.Key, owned.retro, withFields(retroIdentity(daemonSessionOf("TEST"), 1), map[string]any{"started_at": stepStart}))
	owned.plan = uuid.NewString()
	putPlanRecordOK(t, handler, issue.Key, owned.plan, defaultPlanBody(daemonSessionOf("TEST"), 1))
	document := createProjectDocument(t, handler, "TEST", "Notes", "# Notes\n\nA passage of the project's own document.\n")
	owned.document, owned.documentSlug = document.ID, document.Slug
	if revised := uploadDocument(t, handler, "/api/v1/projects/TEST", "Notes",
		"# Notes\n\nA passage of the project's own document, revised.\n"); revised.Version.Number != 2 {
		t.Fatalf("the project document's second upload = version %d, want 2", revised.Version.Number)
	}
	owned.documentBlock = firstBlockOf(t, handler, document.ID)
	owned.architectureSource = "acme/arch"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('TEST', $1, 'main', 1, '{"kind":"system","id":"test"}')`, owned.architectureSource); err != nil {
		t.Fatalf("seed an architecture source: %v", err)
	}
	owned.specSource = "acme/spec"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into spec_sources (project_key, repo, branch, created_by)
		values ('TEST', $1, 'main', '{"kind":"system","id":"test"}')`, owned.specSource); err != nil {
		t.Fatalf("seed a spec source: %v", err)
	}
	owned.priority = createTestPriority(t, handler, map[string]any{"title": "A priority of the deployment"}, "alice").ID
	owned.deployRepo = "acme/widgets"
	postDeploy(t, handler, map[string]any{"repo": owned.deployRepo, "program": "worker", "commit": headCommit}, http.StatusCreated)
	owned.goingRun = startCommandBarRun(t, handler, "alice")
	if stopped := dispatchRequest(t, handler, http.MethodPut, commandBarRuns+"/"+owned.goingRun+"/state",
		map[string]string{"state": "stopped"}, "alice"); stopped.Code != http.StatusOK {
		t.Fatalf("stop the seeded command-bar run: status=%d body=%s", stopped.Code, stopped.Body.String())
	}
	checks := decodeBody[model.NearCopyChecksPage](t, dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/near-copy-checks?project=TEST", nil, "alice"))
	if len(checks.Checks) == 0 {
		t.Fatalf("the project's creates left no near-copy check record, so its read by id has no row to answer")
	}
	owned.nearCopyCheck = checks.Checks[0].ID
	reasoned := func(path string, body map[string]any) lensOrConstraint {
		t.Helper()
		written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+path, body, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("seed %s: status=%d body=%s", path, written.Code, written.Body.String())
		}
		node := decodeBody[struct {
			Address string `json:"address"`
			ID      string `json:"id"`
		}](t, written)
		return lensOrConstraint{address: node.Address, id: node.ID}
	}
	spec := "dispatch://" + issue.Key + "/spec"
	owned.tradeoff = reasoned("/lenses", map[string]any{"on": spec, "kind": "trade-off"})
	owned.premortem = reasoned("/lenses", map[string]any{"on": spec, "kind": graphstore.LensKindPreMortem})
	owned.constraint = reasoned("/constraints", map[string]any{"standard": "A standard of this project", "reference": "Its own notes"})
	if proposed := dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+nodePath(owned.tradeoff.storeAddress(), "state"),
		map[string]any{"state": graphstore.StateProposed}, "alice"); proposed.Code != http.StatusOK {
		t.Fatalf("seed the proposed trade-off analysis: status=%d body=%s", proposed.Code, proposed.Body.String())
	}
	nameLegionDaemon(t, handler, "TEST", "http://legion.invalid:13370")
	sampled := time.Now().UTC()
	seedLegionObservation(t, database, "TEST", issue.Key, legion.FieldPhase, `"implementing"`, sampled)
	seedLegionRead(t, database, "TEST", sampled, "")
	return owned
}

func firstBlockOf(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	blocks := decodeBody[[]struct {
		ID string `json:"id"`
	}](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
	if len(blocks) == 0 {
		t.Fatalf("the seeded document %s holds no block", artifactID)
	}
	return blocks[0].ID
}

func crossProjectPath(t *testing.T, route apiRoute, owned crossProject) (string, bool) {
	t.Helper()
	pattern := route.Pattern
	addressesObject := func(path string) bool {
		return slices.ContainsFunc([]string{"{slug}", "{id}", "{owner}/{repo}"}, func(place string) bool {
			return strings.Contains(path, place)
		})
	}
	if !strings.Contains(pattern, "{key}") || !addressesObject(pattern) {
		return "", false
	}
	switch unversionedRoute(route) {
	case "PUT /projects/{key}/architecture-sources/{owner}/{repo}", "PUT /projects/{key}/spec-sources/{owner}/{repo}":
		return "", false
	}
	for _, place := range []struct{ named, wildcard, object string }{
		{"/issues/{key}/artifacts/{slug}", "{slug}", owned.slug},
		{"/projects/{key}/artifacts/{slug}", "{slug}", owned.documentSlug},
		{"/artifacts/{slug}/versions/{number}", "{number}", "1"},
		{"/issues/{key}/messages/{id}", "{id}", owned.message},
		{"/issues/{key}/steps/{id}/rating", "{id}", owned.retro},
		{"/issues/{key}/steps/{id}", "{id}", owned.step},
		{"/issues/{key}/plans/{id}", "{id}", owned.plan},
		{"/projects/{key}/architecture-sources/{owner}/{repo}", "{owner}/{repo}", owned.architectureSource},
		{"/projects/{key}/spec-sources/{owner}/{repo}", "{owner}/{repo}", owned.specSource},
	} {
		if strings.Contains(route.Pattern, place.named) {
			pattern = strings.ReplaceAll(pattern, place.wildcard, place.object)
		}
	}
	if addressesObject(pattern) {
		t.Errorf("%s %s addresses an object under a key of a kind crossProjectPath sends none of: seed one (seedTwoProjects) and name its place there",
			route.Method, route.Pattern)
		return "", false
	}
	switch {
	case strings.Contains(pattern, "/issues/{key}"), strings.Contains(pattern, "/me/issues/{key}"):
		pattern = strings.ReplaceAll(pattern, "{key}", owned.otherIssue)
	default:
		pattern = strings.ReplaceAll(pattern, "{key}", owned.otherKey)
	}
	if strings.Contains(pattern, "{") {
		return "", false
	}
	return pattern, true
}

type reasoningProbe struct {
	target  string
	body    map[string]any
	refused string
}

func reasoningCrossProject(owned crossProject) map[string]reasoningProbe {
	under := "/api/v1/issues/" + owned.otherIssue
	node := func(of lensOrConstraint, route string) string { return under + nodePath(of.storeAddress(), route) }
	return map[string]reasoningProbe{
		"POST /api/v1/issues/{key}/lenses": {target: under + "/lenses", refused: "NOT_FOUND",
			body: map[string]any{"on": "dispatch://" + owned.issue + "/spec", "kind": "trade-off"}},
		"POST /api/v1/issues/{key}/risks": {target: under + "/risks", refused: "NOT_FOUND", body: map[string]any{
			"lens": owned.premortem.address, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
		}},
		"POST /api/v1/issues/{key}/nodes/{id}/findings": {target: node(owned.tradeoff, "findings"), refused: "NOT_FOUND",
			body: map[string]any{"text": "A finding written under another project's issue."}},
		"POST /api/v1/issues/{key}/nodes/{id}/pointers": {target: node(owned.tradeoff, "pointers"), refused: "NOT_FOUND",
			body: map[string]any{"kind": graphstore.TupleHasKind, "action": "retarget", "from": "trade-off", "to": "botec"}},
		"POST /api/v1/issues/{key}/nodes/{id}/state": {target: node(owned.premortem, "state"), refused: "NOT_FOUND",
			body: map[string]any{"state": graphstore.StateOvertaken}},
		"POST /api/v1/issues/{key}/nodes/{id}/settle": {target: node(owned.tradeoff, "settle"), refused: "NOT_FOUND",
			body: map[string]any{}},
		"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": {
			target: under + "/artifacts/" + owned.slug + "/premortem-convert", refused: "ARTIFACT_NOT_FOUND",
			body: map[string]any{"prevented_by": []any{}, "dry_run": true},
		},
		"POST /api/v1/issues/{key}/constraints": {target: under + "/constraints",
			body: map[string]any{"standard": "A standard of the other project", "reference": "Its notes"}},
		"GET /api/v1/issues/{key}/constraints": {target: under + "/constraints"},
		"GET /api/v1/issues/{key}/proposed":    {target: under + "/proposed"},
	}
}

func probeAcrossProjects(t *testing.T, handler http.Handler, route string, request reasoningProbe, owned crossProject) {
	t.Helper()
	method, _, _ := strings.Cut(route, " ")
	var body any
	if request.body != nil {
		body = request.body
	}
	response := dispatchRequest(t, handler, method, request.target, body, "alice")
	t.Logf("%s at %s: status=%d body=%s", route, request.target, response.Code, firstLine(response.Body.String()))
	if request.refused == "" {
		if response.Code >= 400 {
			t.Errorf("%s answers %d at %s, under another project's issue: %s; want what it answers under its own",
				route, response.Code, request.target, firstLine(response.Body.String()))
		} else if named := ownedNamed(response.Body.String(), owned); named != "" {
			t.Errorf("%s answers %s under another project's issue, naming %s of this project", route, firstLine(response.Body.String()), named)
		}
		return
	}
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusNotFound || refusal.Code != request.refused {
		t.Errorf("%s answers %d %s at %s, for an object of another project, want 404 %s",
			route, response.Code, firstLine(response.Body.String()), request.target, request.refused)
	}
}

func ownedNamed(answer string, owned crossProject) string {
	for _, named := range []string{owned.issue, owned.tradeoff.id, owned.premortem.id, owned.constraint.id} {
		if strings.Contains(answer, named) {
			return named
		}
	}
	return ""
}

func crossProjectRequest(t *testing.T, handler http.Handler, route apiRoute, target string, owned crossProject) *httptest.ResponseRecorder {
	t.Helper()
	switch unversionedRoute(route) {
	case "PUT /issues/{key}/steps/{id}", "PUT /issues/{key}/steps/{id}/commit-set":
		return sessionRequest(t, handler, route.Method, target, map[string]any{"actor": daemonSessionOf(owned.otherKey)})
	case "PUT /issues/{key}/steps/{id}/rating":
		return sessionRequest(t, handler, route.Method, target, map[string]any{
			"actor": daemonSessionOf(owned.otherKey), "rating": 3, "rating_reason": "A rating under another project's key.",
		})
	case "PUT /issues/{key}/steps/{id}/experiment":
		return sessionRequest(t, handler, route.Method, target, map[string]any{
			"actor": daemonSessionOf(owned.otherKey), "experiment": "planning", "variant": "b",
		})
	case "PUT /issues/{key}/plans/{id}":
		return sessionRequest(t, handler, route.Method, target, defaultPlanBody(daemonSessionOf(owned.otherKey), 1))
	case "POST /issues/{key}/artifacts/{slug}/versions", "POST /projects/{key}/artifacts/{slug}/versions":
		return dispatchRequest(t, handler, route.Method, target, map[string]any{"summary": "A version under another project's key."}, "alice")
	}
	return dispatchRequest(t, handler, route.Method, target, routeProbeBodyValue(route), "alice")
}

func unversionedRoute(route apiRoute) string {
	return route.Method + " " + strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))
}

func answerShape(body []byte) string {
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		return "not JSON"
	}
	switch value := answer.(type) {
	case map[string]any:
		return "{" + strings.Join(slices.Sorted(maps.Keys(value)), ",") + "}"
	case []any:
		return fmt.Sprintf("[%d rows]", len(value))
	default:
		return fmt.Sprintf("%T", answer)
	}
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func olderBuildReadsTheGraph(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A graph read", "Introduction.\n\nTarget passage.\n")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "Target passage"},
		"body":   "Please clarify this.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("seed a comment: status=%d body=%s", created.Code, created.Body.String())
	}
	address := "dispatch://" + issue.Key
	read := func(when string) [2]string {
		t.Helper()
		var answers [2]string
		for index, direction := range []string{"to", "from"} {
			response := dispatchRequest(t, handler, http.MethodGet,
				"/api/v1/references?"+url.Values{direction: {address}}.Encode(), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the issue's edges (%s) %s: status=%d body=%s", direction, when, response.Code, response.Body.String())
			}
			answers[index] = response.Body.String()
		}
		return answers
	}
	now := read("before any unknown kind")

	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('telepathy', 'a-kind-no-build-knows', 'telepathy', 'project', 'live', now(), '{}'::jsonb, 0)`); err != nil {
		t.Fatalf("write a node of an unknown kind: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values
			('telepathy', 'a-kind-no-build-knows', 'mentions', 'issue', $1),
			('issue', $1, 'mentions', 'telepathy', 'a-kind-no-build-knows')`, issue.Key); err != nil {
		t.Fatalf("write the edges of an unknown kind: %v", err)
	}
	var listed int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_edges
		where (from_kind = 'telepathy' and to_kind = 'issue' and to_id = $1)
		   or (from_kind = 'issue' and from_id = $1 and to_kind = 'telepathy')`, issue.Key).Scan(&listed); err != nil {
		t.Fatalf("read the unknown kind's edges out of graph_edges: %v", err)
	}
	if listed != 2 {
		t.Fatalf("graph_edges holds %d of the two edges of the unknown kind, so the read below never meets them", listed)
	}
	if after := read("beside an unknown kind"); after != now {
		t.Fatalf("the unknown kind changed the read:\n before %v\n after  %v", now, after)
	}

	other := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "An issue this build addresses", "spec": "Other.\n"}, "alice"))
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('issue', $1, 'mentions', 'issue', $2)`,
		other.Key, issue.Key); err != nil {
		t.Fatalf("write an edge of a known kind: %v", err)
	}
	if known := read("beside a known kind"); known[0] == now[0] {
		t.Fatalf("an edge from an issue this build addresses left the read unchanged, so the comparison above read nothing the refs table holds:\n %s", known[0])
	}
	for _, kind := range []string{"person", "session", "role", "page"} {
		if !slices.Contains(refs.VisibilityKinds(), kind) {
			t.Errorf("the kind %s answers no visibility predicate", kind)
		}
	}
	if slices.Contains(refs.VisibilityKinds(), "telepathy") {
		t.Error("the registry holds a predicate for the kind this test invented")
	}
}

// document check, which read the project of the document its path names (withinSeenDocument,
var readRelations = map[string][]string{
	"GET /api/v1/comments/{id}":         {"artifact_deletions", "comment_deliveries", "comment_mentions", "comments", "doc_updates"},
	"GET /api/v1/artifacts/{id}/blocks": {"artifact_deletions", "artifact_retirements", "artifacts", "asks", "comments", "doc_updates", "embeddings"},
}

var readAnswerPaths = map[string][]string{
	"GET /api/v1/comments/{id}": {
		"comment",
		"comment.anchor", "comment.anchor.artifact_id", "comment.anchor.block_id", "comment.anchor.mark_id",
		"comment.anchor.orphaned", "comment.anchor.quote", "comment.anchor.version",
		"comment.anchor_block", "comment.anchor_block.id", "comment.anchor_block.type",
		"comment.anchor_block.path", "comment.anchor_block.path[].id", "comment.anchor_block.path[].index",
		"comment.anchor_block.path[].type",
		"comment.anchor_block.table", "comment.anchor_block.table.cells", "comment.anchor_block.table.column",
		"comment.anchor_block.table.header", "comment.anchor_block.table.id", "comment.anchor_block.table.row",
		"comment.answers", "comment.artifact_id", "comment.ask_id",
		"comment.author", "comment.author.id", "comment.author.kind", "comment.author.proven",
		"comment.body", "comment.created_at",
		"comment.deleted_at", "comment.deleted_by",
		"comment.deliveries", "comment.deliveries[].attempt", "comment.deliveries[].comment_id",
		"comment.deliveries[].created_at", "comment.deliveries[].delivery", "comment.deliveries[].duplicate",
		"comment.deliveries[].envelope_id", "comment.deliveries[].error", "comment.deliveries[].reply_id",
		"comment.deliveries[].resolve_error", "comment.deliveries[].session_id", "comment.deliveries[].state",
		"comment.deliveries[].target",
		"comment.edited_at", "comment.id", "comment.issue_key",
		"comment.mentions", "comment.mentions[].delivery", "comment.mentions[].session_id", "comment.mentions[].target",
		"comment.reply_block", "comment.reply_to", "comment.resolved", "comment.resolved_at",
		"comment.resolved_by", "comment.resolved_by.id", "comment.resolved_by.kind", "comment.resolved_by.proven",
		"comment.suggestion", "comment.suggestion.accepted", "comment.suggestion.replace_with",
		"comment.turn",
		"replies",
		"replies[].anchor", "replies[].answers", "replies[].artifact_id", "replies[].ask_id",
		"replies[].author", "replies[].author.id", "replies[].author.kind", "replies[].author.proven",
		"replies[].body", "replies[].created_at", "replies[].deliveries", "replies[].edited_at", "replies[].id",
		"replies[].deleted_at", "replies[].deleted_by",
		"replies[].issue_key", "replies[].mentions", "replies[].reply_block", "replies[].reply_to",
		"replies[].resolved", "replies[].resolved_at", "replies[].resolved_by", "replies[].suggestion",
		"replies[].turn",
	},
	"GET /api/v1/artifacts/{id}/blocks": {
		"[].id", "[].type", "[].from", "[].to", "[].token", "[].embedding",
		"[].attributes", "[].attributes[].kind", "[].attributes[].name", "[].attributes[].value",
		"[].references", "[].references.asks", "[].references.comments",
		"[].table", "[].table.rows", "[].table.rows[].id", "[].table.rows[].index", "[].table.rows[].cells",
		"[].table.rows[].cells[].column", "[].table.rows[].cells[].header", "[].table.rows[].cells[].id",
		"[].table.rows[].cells[].row", "[].table.rows[].cells[].text",
	},
}

const readsUnchangedSpec = "Introduction.\n\n" +
	"| Step | Due |\n| --- | --- |\n| Target passage | Today |\n\n" +
	":::callout{kind=\"note\" title=\"Heads up\"}\nA note.\n:::\n"

func readsUnchanged(t *testing.T) {
	recorder := &statementRecorder{}
	database := storetest.TracedStore(t, storetest.Open(t), recorder)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "TEST", "An unchanged read", readsUnchangedSpec)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor":     map[string]string{"artifact": "spec", "quote": "Target passage"},
		"body":       "Please clarify this.",
		"suggestion": map[string]string{"replace_with": "Clearer passage"},
		"mentions":   []map[string]string{{"target": "session:gone"}},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("seed a comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	if reply := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "It reads clearly to me.", "reply_to": comment.ID,
	}, "bob"); reply.Code != http.StatusCreated {
		t.Fatalf("seed a reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	if rejected := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reject", nil, "alice"); rejected.Code != http.StatusOK {
		t.Fatalf("reject the suggestion: status=%d body=%s", rejected.Code, rejected.Body.String())
	}
	settledCommentDeliveries(t, database, comment.ID)

	root := repositoryRoot(t)
	document := committedDocument(t, root, apiV1)
	declared := schemaFields(document)
	for _, read := range []struct{ name, target string }{
		{"GET /api/v1/comments/{id}", "/api/v1/comments/" + comment.ID},
		{"GET /api/v1/artifacts/{id}/blocks", "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/blocks"},
	} {
		t.Run(read.name, func(t *testing.T) {
			var answered []string
			statements := recorder.record(func() {
				answer := recordedRequest(t, handler, read.target, recorder)
				if answer.Code != http.StatusOK {
					t.Fatalf("%s: status=%d body=%s", read.name, answer.Code, answer.Body.String())
				}
				answered = answerFieldPaths(t, document, declared, read.name, answer.Body.Bytes())
			})
			want := readAnswerPaths[read.name]
			for _, path := range want {
				if !slices.Contains(answered, path) {
					t.Errorf("%s no longer carries %s, which it answered for this seed before this child", read.name, path)
				}
			}
			for _, path := range answered {
				if !slices.Contains(want, path) {
					t.Errorf("%s carries %s, which it did not answer for this seed before this child", read.name, path)
				}
			}
			if len(statements) == 0 {
				t.Fatalf("%s issued no statement", read.name)
			}
			relations := relationsOf(t, database, statements)
			if want := readRelations[read.name]; !slices.Equal(relations, want) {
				t.Fatalf("%s reads %v, and read %v before this child", read.name, relations, want)
			}
		})
	}
}

const componentSchemaRef = "#/components/schemas/"

func answerFieldPaths(t *testing.T, document committedOpenAPIShapes, declared map[string][]string, route string, body []byte) []string {
	t.Helper()
	method, pattern, _ := strings.Cut(route, " ")
	operation, served := document.Paths[pattern][strings.ToLower(method)]
	if !served {
		t.Fatalf("the document declares no %s", route)
	}
	var declaration struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema openAPISchema `json:"schema"`
			} `json:"content"`
		} `json:"responses"`
	}
	if err := json.Unmarshal(operation, &declaration); err != nil {
		t.Fatalf("decode the document's %s: %v", route, err)
	}
	success, declaresSuccess := declaration.Responses["200"].Content["application/json"]
	if !declaresSuccess {
		t.Fatalf("the document declares no JSON answer of %s for 200", route)
	}
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer of %s: %v", route, err)
	}
	walk := answerWalk{t: t, document: document, declared: declared, paths: map[string]bool{}}
	walk.value("", answer, success.Schema)
	return slices.Sorted(maps.Keys(walk.paths))
}

type answerWalk struct {
	t        *testing.T
	document committedOpenAPIShapes
	declared map[string][]string
	paths    map[string]bool
}

func (w *answerWalk) value(path string, value any, schema openAPISchema) {
	if value == nil {
		return
	}
	schema, name := w.resolve(path, schema, value)
	switch typed := value.(type) {
	case map[string]any:
		w.object(path, typed, schema, name)
	case []any:
		if schema.Items == nil {
			w.t.Errorf("the answer carries an array at %s, where the contracts declare none", path)
			return
		}
		for _, row := range typed {
			w.value(path+"[]", row, *schema.Items)
		}
	}
}

func (w *answerWalk) resolve(path string, schema openAPISchema, value any) (openAPISchema, string) {
	if schema.Ref != "" {
		name, local := strings.CutPrefix(schema.Ref, componentSchemaRef)
		component, held := w.document.Components.Schemas[name]
		if !local || !held {
			w.t.Fatalf("the schema at %s refers to %s, which the document does not declare", path, schema.Ref)
		}
		resolved, inner := w.resolve(path, component, value)
		if inner != "" {
			return resolved, inner
		}
		return resolved, name
	}
	_, isList := value.([]any)
	for _, branch := range slices.Concat(schema.AnyOf, schema.OneOf) {
		resolved, name := w.resolve(path, branch, value)
		if (isList && resolved.Items != nil) || (!isList && resolved.Properties != nil) {
			return resolved, name
		}
	}
	return schema, ""
}

func (w *answerWalk) object(path string, object map[string]any, schema openAPISchema, name string) {
	holder := name
	if holder == "" {
		holder = "the object at " + cmp.Or(path, "the top")
	}
	for _, field := range slices.Sorted(maps.Keys(object)) {
		fieldPath := field
		if path != "" {
			fieldPath = path + "." + field
		}
		fieldSchema, held := schema.Properties[field]
		if !held || (name != "" && !slices.Contains(w.declared[name], field)) {
			w.t.Errorf("the answer carries %s, which %s does not declare for %s", fieldPath, OpenAPIDocumentPath, holder)
			continue
		}
		w.paths[fieldPath] = true
		w.value(fieldPath, object[field], fieldSchema)
	}
	for _, field := range schema.Required {
		if _, answered := object[field]; !answered {
			w.t.Errorf("%s declares %s.%s, which the answer does not carry at %s", OpenAPIDocumentPath, holder, field, cmp.Or(path, "the top"))
		}
	}
}

type statementRecorder struct {
	mu         sync.Mutex
	statements []recordedStatement
}

type recordedStatement struct {
	SQL  string
	Args []any
}

type recordingKey struct{}

func (r *statementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(recordingKey{}) == nil {
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, recordedStatement{SQL: data.SQL, Args: data.Args})
	return ctx
}

func (r *statementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *statementRecorder) record(read func()) []recordedStatement {
	r.mu.Lock()
	r.statements = nil
	r.mu.Unlock()
	read()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}

func recordedRequest(t *testing.T, handler http.Handler, target string, _ *statementRecorder) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(t.Context(), recordingKey{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func relationsOf(t *testing.T, database *store.Store, statements []recordedStatement) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, statement := range statements {
		opening := strings.ToLower(strings.TrimSpace(statement.SQL))
		if !strings.HasPrefix(opening, "select") && !strings.HasPrefix(opening, "with") {
			continue
		}
		for _, relation := range planRelations(planWithoutSeqScans(t, database, statement.SQL, statement.Args...)) {
			seen[relation] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func planRelations(plan json.RawMessage) []string {
	var node any
	if err := json.Unmarshal(plan, &node); err != nil {
		return nil
	}
	var found []string
	var walk func(value any)
	walk = func(value any) {
		switch typed := value.(type) {
		case map[string]any:
			if name, named := typed["Relation Name"].(string); named {
				found = append(found, name)
			}
			for _, key := range slices.Sorted(maps.Keys(typed)) {
				walk(typed[key])
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(node)
	return found
}
