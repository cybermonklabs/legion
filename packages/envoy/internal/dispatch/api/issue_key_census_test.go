package api

import (
	"bufio"
	"cmp"
	"context"
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// issueKeyCensusFile records each JSON path of each request type a write route declares
// (routeShape.Request, and each arm of a body read by kind): "issue" for a field the route takes
// as an issue key, "none" for every other.
const issueKeyCensusFile = "testdata/issue_key_census.txt"

// issueKeyPathType is the census's name for a write route's path: each wildcard is recorded by the
// nearest literal segment before it and its own name, as issues/{key}. The mark's marks/{id}
// takes an issue key where its {kind} is issue (issueKeyMarkRoute).
const issueKeyPathType = "path"

const issueKeyMarkRoute = http.MethodPatch + " /api/v2/me/marks/{kind}/{id}"

// The two tests below send each write that takes an issue key the next key of a project, which no
// issue has yet, while another transaction holds that key's owner lock. Each write answers without
// waiting for the lock and stores nothing under the key. One test covers the wildcards of the
// routes' paths and the other the fields of their bodies; together they cover the census.
func TestEveryPathThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLock(t *testing.T) {
	t.Parallel()
	issues := newUnbornIssues(t)
	tour := issues.tour
	// A /api/v1 route that the server mounts from the same row as its /api/v2 one, with no row of
	// its own below, is sent the request of the /api/v2 route's step.
	twins := map[string]bool{}
	for _, row := range issueKeyV1PathRows() {
		twins[row.route] = true
	}
	t.Run("paths of /api/v2", func(t *testing.T) {
		for _, step := range tourSteps() {
			if step.Method == http.MethodGet || !strings.HasPrefix(step.Pattern, "/issues/{key}") && step.route() != issueKeyMarkRoute {
				continue
			}
			param, setup := "key", step.Setup
			if step.route() == issueKeyMarkRoute {
				marks := step.Setup(t, tour)
				if marks.Path["kind"] != "issue" {
					continue
				}
				param, setup = "id", func(*testing.T, *routeTour) tourRequest { return marks }
			}
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := setup(t, tour)
				unborn := issues.key(t, projectOfKey(t, request.Path[param]))
				request.Path = maps.Clone(request.Path)
				request.Path[param] = unborn
				request.As = issues.reachingCaller(t, request.As)
				row := issueKeyRow{route: route.Method + " " + route.Pattern, field: "{" + param + "}", status: http.StatusNotFound}
				for _, missing := range step.Missing {
					if missing.Param == param {
						row.code = missing.Code.Name()
					}
				}
				issues.run(t, tour.served, row, route, request, unborn)
				twin := route.Method + " /api/v1" + step.Pattern
				if twins[twin] {
					return
				}
				for _, v1 := range tour.served.routes() {
					if v1.Method+" "+v1.Pattern == twin {
						twins[twin] = true
						unborn = issues.key(t, projectOfKey(t, unborn))
						request.Path[param] = unborn
						row.route = twin
						issues.run(t, tour.served, row, v1, request, unborn)
					}
				}
			})
		}
	})
	for _, row := range issueKeyV1PathRows() {
		t.Run(row.name(), func(t *testing.T) {
			route := tour.mountedRoute(t, row.route)
			unborn := issues.key(t, tour.project(t))
			issues.run(t, tour.served, row, route, row.setup(t, tour, unborn), unborn)
		})
	}
	issues.requireCensusCovered(t, true)
}

func TestEveryBodyThatTakesAnIssueKeyAnswersOneNotYetCreatedWithoutItsLock(t *testing.T) {
	t.Parallel()
	issues := newUnbornIssues(t)
	tour := issues.tour
	reviewRow := issueKeyRow{
		route: "PUT /api/v2/going-runs/{id}/plan-review", field: "rows[].values{}",
		status: http.StatusBadRequest, code: "GOING_PLAN_REVIEW_INPUT",
	}
	t.Run(reviewRow.name(), func(t *testing.T) {
		w := newCookieCommandWitness(t, tour.database, false)
		issue, blocker, replacement := tour.issue(t), tour.issue(t), tour.issue(t)
		path, _ := w.propose(t, "Review an issue blocker", agentwire.PlanChange{
			Tool: "dispatch_issue_blocker_add",
			Arguments: commandJSON(t, map[string]any{
				"issue": issue.Key, "blocked_by": []string{blocker.Key},
			}),
		})
		plan := w.readPlan(t, path)
		unborn := issues.key(t, projectOfKey(t, issue.Key))
		ticked := true
		input := goingReviewInput{
			Decision: "approve", Plan: plan.Number, Version: plan.Version,
			Rows: []goingplan.Tick{{
				Row: 0, Tick: &ticked,
				Values: map[string]json.RawMessage{"blocked_by": commandJSON(t, []string{unborn})},
			}},
		}
		issues.run(t, w.server, reviewRow, tour.mountedRoute(t, reviewRow.route), tourRequest{
			Path: map[string]string{"id": plan.Run}, As: tourCaller{Cookie: w.aliceCookie}, Body: input,
		}, unborn)
		if kept := w.readPlan(t, path); kept.State != "waiting" || kept.Version != plan.Version ||
			!goingplan.SameValue(kept.Rows[0].Arguments, plan.Rows[0].Arguments) {
			t.Fatalf("the refused review changed the waiting plan: %+v", kept)
		}
		input.Rows[0].Values["blocked_by"] = commandJSON(t, []string{replacement.Key})
		accepted := dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", input, "")
		requireCommandStatus(t, "review an existing replacement blocker", accepted, http.StatusOK)
		reviewed := decodeBody[goingplan.Plan](t, accepted)
		var arguments struct {
			BlockedBy []string `json:"blocked_by"`
		}
		if err := json.Unmarshal(reviewed.Rows[0].Arguments, &arguments); err != nil ||
			reviewed.State != "approved" || !slices.Equal(arguments.BlockedBy, []string{replacement.Key}) {
			t.Fatalf("the review did not approve the edited blocker: %+v, %v", reviewed, err)
		}
	})
	for _, row := range issueKeyBodyRows() {
		t.Run(row.name(), func(t *testing.T) {
			route := tour.mountedRoute(t, row.route)
			project, request := row.base(t, tour, route)
			if project == "" {
				project = tour.project(t)
			}
			unborn := issues.key(t, project)
			body := tourBodyMap(t, request.Body)
			row.mutate(body, unborn)
			request.Body = body
			issues.run(t, tour.served, row, route, request, unborn)
		})
	}
	issues.requireCensusCovered(t, false)
}

type unbornIssues struct {
	tour    *routeTour
	naming  func(t *testing.T, key string) int64
	covered map[string]bool
}

func newUnbornIssues(t *testing.T) *unbornIssues {
	t.Helper()
	tour := newRouteTour(t)
	return &unbornIssues{tour: tour, naming: keyColumnsCount(t, tour.database), covered: map[string]bool{}}
}

// key is the first key of project from its next number on that no row names: a fixture can store an
// issue of a project without numbering it (seedLegionIssue).
func (u *unbornIssues) key(t *testing.T, project string) string {
	t.Helper()
	var next int64
	if err := u.tour.database.Pool.QueryRow(context.Background(), `select next_number from projects where key = $1`, project).Scan(&next); err != nil {
		t.Fatalf("read %s's next issue number: %v", project, err)
	}
	for ; ; next++ {
		if key := fmt.Sprintf("%s-%d", project, next); u.naming(t, key) == 0 {
			return key
		}
	}
}

// reachingCaller is caller, or for a broker token that names a project its twin scoped to its
// person, as a person's own session token is. For a key no issue has, the project-scope gate refuses
// a credential that names a project before the handler runs (withinProjectScope), so only the twin
// reaches the handler's own reads and owner lock, which the census holds to answering at once.
func (u *unbornIssues) reachingCaller(t *testing.T, caller tourCaller) tourCaller {
	t.Helper()
	u.tour.brokerAnswersMu.Lock()
	answer, told := u.tour.brokerAnswers[caller.Token]
	u.tour.brokerAnswersMu.Unlock()
	if caller.Token == "" || !told || len(answer.Projects) == 0 {
		return caller
	}
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
	twin := caller
	twin.Token = caller.Token + "-person"
	u.tour.brokerSays(twin.Token, answer)
	return twin
}

// run sends row's request naming unborn while another transaction holds unborn's owner lock.
func (u *unbornIssues) run(t *testing.T, served *server, row issueKeyRow, route apiRoute, request tourRequest, unborn string) {
	t.Helper()
	u.covered[row.name()] = true
	awaitBackgroundWrites(t, served)
	hold := lockstep.HoldOwner(t, u.tour.database, &lockstep.Hold{Name: unborn + "'s owner lock"}, store.IssueOwner(unborn))
	answered, backend := sendAlone(t, served.deps, u.tour.request(t, route, request, ""))
	what := row.name() + " naming " + unborn
	answer := requireAnsweredWhileHeld(t, hold, backend, answered, what)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
	code, message := refusal.Code, refusal.Error
	switch {
	case answer.Code != row.status || row.code != "" && code != row.code:
		t.Fatalf("%s answered %d %s, want %d %s", what, answer.Code, answer.Body.String(), row.status, row.code)
	case row.namesKey && !strings.Contains(message, unborn):
		t.Fatalf("%s answered %d %s, whose message does not name %s", what, answer.Code, answer.Body.String(), unborn)
	}
	if written := u.naming(t, unborn); written != 0 {
		t.Fatalf("%s left %d rows naming %s, want none", what, written, unborn)
	}
	hold.Release()
}

// sendAlone serves request on a handler whose store holds one connection, and returns the answer's
// channel and that connection's backend pid.
func sendAlone(t *testing.T, deps Deps, request *http.Request) (<-chan *httptest.ResponseRecorder, uint32) {
	t.Helper()
	handler, pid := oneConnectionHandler(t, deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered, pid
}

// requireAnsweredWhileHeld waits for the request sent on the backend of pid to answer while hold
// still holds its lock, and fails if it queues behind that lock instead.
func requireAnsweredWhileHeld(t *testing.T, hold *lockstep.Hold, pid uint32, answered <-chan *httptest.ResponseRecorder, what string) *httptest.ResponseRecorder {
	t.Helper()
	answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, answered)
	if !early {
		_ = hold.Tx.Rollback(context.Background())
		t.Fatalf("%s queued behind %s, want its answer at once", what, hold.Name)
	}
	return answer
}

// requireCensusCovered holds the rows that ran to the census's rows of the routes' paths, or to its
// rows of their bodies.
func (u *unbornIssues) requireCensusCovered(t *testing.T, paths bool) {
	t.Helper()
	wanted := issueKeyRows(t, u.tour.served, readIssueKeyCensus(t))
	maps.DeleteFunc(wanted, func(name string, _ bool) bool {
		_, field, _ := strings.Cut(name[strings.Index(name, " ")+1:], " ")
		return strings.HasPrefix(field, "{") != paths
	})
	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		if !u.covered[name] {
			t.Errorf("no row ran for %s, which the census records as taking an issue key", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(u.covered)) {
		if !wanted[name] {
			t.Errorf("a row ran for %s, which the census does not record as taking an issue key", name)
		}
	}
}

// issueKeyRow is one write and one place in its request that takes an issue key.
type issueKeyRow struct {
	route  string // METHOD and pattern, /api/vN included
	field  string // a JSON path of its request type, or {wildcard} of its path
	status int
	code   string
	// namesKey asks that the refusal's message name the key the row sent.
	namesKey bool
	// setup builds a path row's request naming unborn.
	setup func(t *testing.T, tour *routeTour, unborn string) tourRequest
	// base builds a valid request of a body row and names the project whose next key it sends.
	base   func(t *testing.T, tour *routeTour, route apiRoute) (string, tourRequest)
	mutate func(body map[string]any, unborn string)
}

func (row issueKeyRow) name() string { return row.route + " " + row.field }

// issueKeyRows reads every write route of the server's table and returns the name of each row the
// census wants: a route and the path wildcard or JSON path that takes an issue key. It fails for
// each wildcard and JSON path the census does not classify, naming the route and the field.
func issueKeyRows(t *testing.T, served *server, census map[string]map[string]string) map[string]bool {
	t.Helper()
	hooks := map[string]bool{}
	for _, declaration := range routeRegistry {
		if declaration.TestHook {
			hooks[declaration.Method+" "+declaration.Pattern] = true
			hooks[declaration.Method+" "+testHookV2Pattern(declaration.Pattern)] = true
		}
	}
	wanted := map[string]bool{}
	seen := map[string]map[string]bool{}
	var unclassified []string
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		if route.Method == http.MethodGet || hooks[name] {
			continue
		}
		classify := func(typeName, path, field string) {
			if seen[typeName] == nil {
				seen[typeName] = map[string]bool{}
			}
			seen[typeName][path] = true
			switch census[typeName][path] {
			case "issue":
				wanted[name+" "+field] = true
			case "none":
			default:
				unclassified = append(unclassified, fmt.Sprintf("%s: %s %s", name, typeName, path))
			}
		}
		literal := ""
		for _, segment := range strings.Split(route.Pattern, "/") {
			if !strings.HasPrefix(segment, "{") {
				literal = segment
				continue
			}
			classify(issueKeyPathType, literal+"/"+segment, segment)
		}
		for _, typ := range requestTypesOf(route) {
			for _, path := range requestJSONPaths(typ) {
				classify(typ.String(), path, path)
			}
		}
	}
	for typeName, paths := range census {
		for path := range paths {
			if !seen[typeName][path] {
				t.Errorf("%s records %s %s, which no write route's request type holds", issueKeyCensusFile, typeName, path)
			}
		}
	}
	slices.Sort(unclassified)
	for _, line := range slices.Compact(unclassified) {
		t.Errorf("%s: %s records this field neither as taking an issue key nor as taking none", line, issueKeyCensusFile)
	}
	return wanted
}

// requestTypesOf is each request type route declares: its body's, and each arm's of a body read
// by kind.
func requestTypesOf(route apiRoute) []reflect.Type {
	var types []reflect.Type
	if request := route.shape().Request; request != nil {
		types = append(types, reflect.TypeOf(request))
	}
	for _, kind := range slices.Sorted(maps.Keys(route.Body.Arms)) {
		if arm := route.Body.Arms[kind]; arm != nil {
			types = append(types, reflect.TypeOf(arm))
		}
	}
	return types
}

var (
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// requestJSONPaths is the JSON path of each field typ decodes: a nested object's fields joined by
// ".", a list's elements by "[]" and a map's values by "{}". A struct's fields are named by their
// json tags, also where the struct decodes itself (json.Unmarshaler). A type decoded from a JSON
// string (encoding.TextUnmarshaler) and any other type that decodes itself is one field, as is a
// struct that decodes itself and declares no field; "." is a body that is not an object.
func requestJSONPaths(typ reflect.Type) []string {
	var paths []string
	var walk func(typ reflect.Type, prefix string, inside []reflect.Type)
	walk = func(typ reflect.Type, prefix string, inside []reflect.Type) {
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		decodesJSON := reflect.PointerTo(typ).Implements(jsonUnmarshaler)
		decodesText := !decodesJSON && reflect.PointerTo(typ).Implements(textUnmarshaler)
		switch {
		case decodesText || decodesJSON && typ.Kind() != reflect.Struct || slices.Contains(inside, typ):
		case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Uint8:
		case typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array:
			walk(typ.Elem(), prefix+"[]", inside)
			return
		case typ.Kind() == reflect.Map:
			walk(typ.Elem(), prefix+"{}", inside)
			return
		case typ.Kind() == reflect.Struct:
			walked := len(paths)
			inside = append(slices.Clone(inside), typ)
			for index := range typ.NumField() {
				field := typ.Field(index)
				tag := field.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				if name == "" && field.Anonymous && field.Type.Kind() == reflect.Struct {
					walk(field.Type, prefix, inside)
					continue
				}
				if !field.IsExported() {
					continue
				}
				if name == "" {
					name = field.Name
				}
				walk(field.Type, strings.TrimPrefix(prefix+"."+name, "."), inside)
			}
			if !decodesJSON || len(paths) > walked {
				return
			}
		}
		paths = append(paths, cmp.Or(prefix, "."))
	}
	walk(typ, "", nil)
	slices.Sort(paths)
	return slices.Compact(paths)
}

func readIssueKeyCensus(t *testing.T) map[string]map[string]string {
	t.Helper()
	file, err := os.Open(issueKeyCensusFile)
	if err != nil {
		t.Fatalf("open the census: %v", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close the census: %v", err)
		}
	}()
	census := map[string]map[string]string{}
	lines := bufio.NewScanner(file)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "issue" && fields[2] != "none" {
			t.Fatalf("%s:%d: %q is not <request type> <JSON path> issue|none", issueKeyCensusFile, number, line)
		}
		if census[fields[0]] == nil {
			census[fields[0]] = map[string]string{}
		}
		if _, twice := census[fields[0]][fields[1]]; twice {
			t.Fatalf("%s:%d: %s %s is recorded twice", issueKeyCensusFile, number, fields[0], fields[1])
		}
		census[fields[0]][fields[1]] = fields[2]
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("read the census: %v", err)
	}
	return census
}

// keyColumnsCount returns a count of the rows whose key column names a given key: every text or
// text[] column of the public schema whose name says it holds a key or an issue.
func keyColumnsCount(t *testing.T, database *store.Store) func(t *testing.T, key string) int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format(case when data_type = 'ARRAY' then '(select count(*) from %I.%I where $1 = any(%I))'
		                   else '(select count(*) from %I.%I where %I = $1)' end,
		              table_schema, table_name, column_name)
		from information_schema.columns
		where table_schema = 'public'
		  and (data_type in ('text', 'character varying') or data_type = 'ARRAY' and udt_name in ('_text', '_varchar'))
		  and (column_name like '%key%' or column_name like '%issue%' or column_name in ('parent', 'blocked_by', 'needs'))
		  and (select relkind from pg_class where oid = format('%I.%I', table_schema, table_name)::regclass) = 'r'
		order by table_name, column_name`)
	if err != nil {
		t.Fatalf("list the key columns: %v", err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the key columns: %v", err)
	}
	if len(counts) == 0 {
		t.Fatal("the schema holds no key column")
	}
	statement := "select " + strings.Join(counts, " + ")
	return func(t *testing.T, key string) int64 {
		t.Helper()
		var count int64
		if err := database.Pool.QueryRow(context.Background(), statement, key).Scan(&count); err != nil {
			t.Fatalf("count the rows naming %s: %v", key, err)
		}
		return count
	}
}

func projectOfKey(t *testing.T, key string) string {
	t.Helper()
	cut := strings.LastIndex(key, "-")
	if cut < 0 {
		t.Fatalf("%q is no issue key", key)
	}
	return key[:cut]
}

func (tour *routeTour) mountedRoute(t *testing.T, name string) apiRoute {
	t.Helper()
	for _, route := range tour.served.routes() {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the server mounts no %s", name)
	return apiRoute{}
}

func tourBodyMap(t *testing.T, body any) map[string]any {
	t.Helper()
	if body == nil {
		return map[string]any{}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the step's body: %v", err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatalf("the step's body %s is no JSON object: %v", encoded, err)
	}
	return object
}

// fromStep is a body row's base: the request of the route tour's step of pattern and name, the
// /api/v2 route itself, or the route a /api/v1 route's successor names, with the same wildcards.
func fromStep(name string, project func(request tourRequest) string) func(*testing.T, *routeTour, apiRoute) (string, tourRequest) {
	return func(t *testing.T, tour *routeTour, route apiRoute) (string, tourRequest) {
		t.Helper()
		method, pattern := route.Method, strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v2"), "/api/v1")
		if route.Version == apiV1 && route.Successor.Pattern != "" {
			method, pattern = route.Successor.Method, route.Successor.Pattern
		}
		for _, step := range tourSteps() {
			if step.Method == method && step.Pattern == pattern && step.Name == name {
				request := step.Setup(t, tour)
				return project(request), request
			}
		}
		t.Fatalf("the route tour has no step %s %s %q", method, pattern, name)
		return "", tourRequest{}
	}
}

func pathIssueProject(request tourRequest) string {
	key := request.Path["key"]
	return key[:strings.LastIndex(key, "-")]
}

func pathProject(request tourRequest) string { return request.Path["key"] }

func setting(fields map[string]any) func(map[string]any, string) {
	return func(body map[string]any, unborn string) {
		for path, value := range fields {
			setJSONPath(body, path, value, unborn)
		}
	}
}

// setJSONPath sets path of body to value, with the key "$" in value replaced by unborn, making
// each object the path passes through.
func setJSONPath(body map[string]any, path string, value any, unborn string) {
	value = withKey(value, unborn)
	parts := strings.Split(path, ".")
	for _, part := range parts[:len(parts)-1] {
		next, _ := body[part].(map[string]any)
		if next == nil {
			next = map[string]any{}
			body[part] = next
		}
		body = next
	}
	body[parts[len(parts)-1]] = value
}

func withKey(value any, unborn string) any {
	switch value := value.(type) {
	case string:
		return strings.ReplaceAll(value, "$", unborn)
	case []any:
		out := make([]any, len(value))
		for index, item := range value {
			out[index] = withKey(item, unborn)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(value))
		for name, item := range value {
			out[name] = withKey(item, unborn)
		}
		return out
	}
	return value
}

// issueKeyBodyRows is a row for each JSON path the census records as taking an issue key, on
// each route whose request type holds it.
func issueKeyBodyRows() []issueKeyRow {
	only := func(fields map[string]any) func(map[string]any, string) {
		return func(body map[string]any, unborn string) {
			clear(body)
			setting(fields)(body, unborn)
		}
	}
	refused := func(route, field string, status int, code string, base func(*testing.T, *routeTour, apiRoute) (string, tourRequest), mutate func(map[string]any, string)) issueKeyRow {
		return issueKeyRow{route: route, field: field, status: status, code: code, namesKey: true, base: base, mutate: mutate}
	}
	answered := func(route, field string, status int, code string, base func(*testing.T, *routeTour, apiRoute) (string, tourRequest), mutate func(map[string]any, string)) issueKeyRow {
		return issueKeyRow{route: route, field: field, status: status, code: code, base: base, mutate: mutate}
	}
	check := "dispatch://$/artifact/verification-md#b-k1"
	block := "dispatch://$/verification-md#b-k1"
	var rows []issueKeyRow
	for _, version := range []string{"v1", "v2"} {
		create := "POST /api/" + version + "/issues"
		patch := "PATCH /api/" + version + "/issues/{key}"
		// A create's key names a project of its own, since the create would number the next key
		// of the project it files in, and refuse that key as the new issue itself.
		inAnother := fromStep("", noProject)
		rows = append(rows,
			refused(create, "parent", http.StatusBadRequest, "PARENT_INPUT", inAnother, setting(map[string]any{"parent": "$"})),
			refused(create, "needs", http.StatusBadRequest, "NEEDS_INPUT", inAnother, setting(map[string]any{"needs": []any{"$"}})),
			refused(create, "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", inAnother, setting(map[string]any{"blocked_by": []any{"$"}})),
			refused(patch, "parent", http.StatusBadRequest, "PARENT_INPUT", fromStep("", pathIssueProject), only(map[string]any{"parent": "$"})),
			answered(patch, "rank.after", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), only(map[string]any{"rank": map[string]any{"after": "$"}})),
			answered(patch, "rank.before", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), only(map[string]any{"rank": map[string]any{"before": "$"}})),
			refused(patch, "needs", http.StatusBadRequest, "NEEDS_INPUT", fromStep("", pathIssueProject), only(map[string]any{"needs": []any{"$"}})),
			refused(patch, "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), only(map[string]any{"blocked_by": []any{"$"}})),
			refused(patch, "needs_add[]", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), only(map[string]any{"needs_add": []any{"$"}})),
			answered(patch, "needs_remove[]", http.StatusOK, "", fromStep("", pathIssueProject), only(map[string]any{"needs_remove": []any{"$"}})),
			refused("POST /api/"+version+"/issues/{key}/results", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/results/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			answered("POST /api/"+version+"/issues/{key}/lenses", "on", http.StatusNotFound, "", fromStep("", pathIssueProject), setting(map[string]any{"on": "dispatch://$/spec"})),
			answered("POST /api/"+version+"/issues/{key}/lenses", "triggered_by", http.StatusNotFound, "", fromStep("", pathIssueProject), setting(map[string]any{"triggered_by": "dispatch://$"})),
			refused("POST /api/"+version+"/issues/{key}/results", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/issues/{key}/results/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			refused("POST /api/"+version+"/issues/{key}/result-carries", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/result-carries/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/result-carries", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/issues/{key}/result-carries/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "returned[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"returned": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "starting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "holding[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"holding": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "waiting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
			answered("POST /api/"+version+"/delivery-rank", "issues[]", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"issues": []any{"$"}})),
			answered("POST /api/"+version+"/search-records/{id}/opened-hits", "id", http.StatusConflict, "OPENED_HIT_NOT_AT_RANK", fromStep("", noProject),
				setting(map[string]any{"kind": "issue", "id": "$"})),
		)
	}
	for _, route := range []string{"POST /api/v1/projects/{key}/related", "POST /api/v2/projects/{key}/related-searches"} {
		rows = append(rows,
			refused(route, "exclude_issue", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issue": "$"})),
			refused(route, "exclude_issues[]", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issues": []any{"$"}})),
		)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for route, through := range map[string]string{
		"POST /api/v1/me/inbox/read": "read_through", "POST /api/v1/me/inbox/read-by-type": "read_through",
		"POST /api/v1/me/inbox/dismiss": "dismiss_through", "POST /api/v1/me/inbox/dismiss-by-type": "dismiss_through",
	} {
		fields := map[string]any{"issue": "$", through: now}
		if strings.HasSuffix(route, "-by-type") {
			fields["type"] = []any{"comment"}
		}
		rows = append(rows, answered(route, "issue", http.StatusOK, "", inboxBase, setting(fields)))
	}
	rows = append(rows,
		issueKeyRow{route: "PUT /api/v2/issues/{key}/role-holder-session-set", field: "holders[].claim", status: http.StatusBadRequest, base: fromStep("", pathIssueProject), mutate: func(body map[string]any, unborn string) {
			holders, _ := body["holders"].([]any)
			if len(holders) > 0 {
				holder, _ := holders[0].(map[string]any)
				holder["claim"] = claimTokenOf(unborn, "implementer")
			}
		}},
		answered("PATCH /api/v2/me/marks", "items[].id", http.StatusNotFound, "", fromStep("named marks of several kinds", noProject),
			only(map[string]any{"items": []any{map[string]any{"kind": "issue", "id": "$", "pinned": true}}})),
		answered("PATCH /api/v2/me/marks", "filter.issue", http.StatusOK, "", fromStep("the narrowing read", noProject), setting(map[string]any{"filter.issue": "$"})),
		answered("POST /api/v1/issues/{key}/risks", "lens", http.StatusNotFound, "", issueBase, setting(map[string]any{
			"lens": "dispatch://$", "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
		})),
		answered("POST /api/v2/issues/{key}/parent-approvals", "divides", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", fromStep("", pathIssueProject), setting(map[string]any{
			"divides": map[string]any{"r1": "dispatch://$/spec#b-r1"},
		})),
		answered("POST /api/v2/issues/{key}/parent-approvals", "carries", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"verification_version": 1, "carries": map[string]any{"c1": "dispatch://$/verification-md#b-c1"},
		})),
		answered("POST /api/v1/issues/{key}/status-change", "parent", http.StatusOK, "", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"status": "done", "dry_run": true, "parent": "$",
		})),
		refused("POST /api/v1/issues/{key}/risks", "prevented_by", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
			return map[string]any{"lens": lens}
		}), setting(map[string]any{
			"heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": block,
		})),
		refused("POST /api/v1/issues/{key}/nodes/{id}/pointers", "to", http.StatusNotFound, "NOT_FOUND", lensBase(func(string) map[string]any {
			return map[string]any{}
		}), setting(map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": block,
		})),
		refused("POST /api/v1/issues/{key}/nodes/{id}/pointers", "from", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
			return map[string]any{"to": lens}
		}), setting(map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": pointerRetarget, "from": block,
		})),
		refused("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", "prevented_by", http.StatusBadRequest, "ARTIFACT_INPUT", premortemBase, setting(map[string]any{
			"dry_run": true, "prevented_by": []any{map[string]any{"risk": 1, "checks": []any{block}, "reason": "It holds."}},
		})),
		answered("POST /api/v2/going-runs", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
		answered("POST /api/v2/going-requests", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
	)
	return rows
}

// withVerification is base with a Verification document on the issue its path names, so a write
// that reviews that document reads the links the row's body names.
func withVerification(base func(*testing.T, *routeTour, apiRoute) (string, tourRequest)) func(*testing.T, *routeTour, apiRoute) (string, tourRequest) {
	return func(t *testing.T, tour *routeTour, route apiRoute) (string, tourRequest) {
		t.Helper()
		project, request := base(t, tour, route)
		tour.issueDocument(t, request.Path["key"], "verification.md", tourChecks)
		return project, request
	}
}

// noProject is the project of a row whose request names none: the row makes a project of its own.
func noProject(tourRequest) string { return "" }

func inboxBase(t *testing.T, tour *routeTour, _ apiRoute) (string, tourRequest) {
	t.Helper()
	return tour.project(t), tourRequest{Body: map[string]any{}, As: tourPerson("alice")}
}

// issueBase is a request under a new issue.
func issueBase(t *testing.T, tour *routeTour, _ apiRoute) (string, tourRequest) {
	t.Helper()
	issue := tour.issue(t)
	return projectOfKey(t, issue.Key), tourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{}, As: tourPerson("alice")}
}

// lensBase is a request under a new issue that names a pre-mortem lens invoked on that issue: the
// node of a node route's path, and the fields body makes of the lens's address, so that the route
// finds what it reads before the row's field and reads that field.
func lensBase(body func(lens string) map[string]any) func(*testing.T, *routeTour, apiRoute) (string, tourRequest) {
	return func(t *testing.T, tour *routeTour, route apiRoute) (string, tourRequest) {
		t.Helper()
		project, request := issueBase(t, tour, route)
		key := request.Path["key"]
		invoked := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+key+"/lenses",
			map[string]any{"on": "dispatch://" + key, "kind": graphstore.LensKindPreMortem}, "alice")
		if invoked.Code != http.StatusCreated {
			t.Fatalf("invoke a pre-mortem on %s: %d %s", key, invoked.Code, invoked.Body.String())
		}
		lens := decodeBody[lensInvoked](t, invoked).Address
		if strings.Contains(route.Pattern, "{id}") {
			request.Path["id"] = lens
		}
		request.Body = body(lens)
		return project, request
	}
}

// premortemBase is a request under a new issue that names a document of the captured pre-mortem's
// text, so that a conversion reads its map's checks.
func premortemBase(t *testing.T, tour *routeTour, route apiRoute) (string, tourRequest) {
	t.Helper()
	project, request := issueBase(t, tour, route)
	document := tour.issueDocument(t, request.Path["key"], "premortem.md", readPremortemCapture(t).Document.Markdown)
	request.Path["slug"] = document.Slug
	return project, request
}

// issueKeyV1PathRows is a row for each /api/v1 write route whose path takes an issue key.
func issueKeyV1PathRows() []issueKeyRow {
	person, agent := tourPerson("alice"), tourBearer("agent-token")
	on := func(as tourCaller, path func(unborn string) map[string]string, body func(unborn string) any) func(*testing.T, *routeTour, string) tourRequest {
		return func(_ *testing.T, _ *routeTour, unborn string) tourRequest {
			return tourRequest{Path: path(unborn), Body: body(unborn), As: as}
		}
	}
	key := func(unborn string) map[string]string { return map[string]string{"key": unborn} }
	keyAnd := func(name, value string) func(string) map[string]string {
		return func(unborn string) map[string]string { return map[string]string{"key": unborn, name: value} }
	}
	fixed := func(body any) func(string) any { return func(string) any { return body } }
	daemon := func(unborn string) map[string]any { return daemonSessionOf(unborn[:strings.LastIndex(unborn, "-")]) }
	lens, check := "dispatch://lens/"+uuid.NewString(), "dispatch://lens/"+uuid.NewString()
	row := func(route string, status int, code string, setup func(*testing.T, *routeTour, string) tourRequest) issueKeyRow {
		return issueKeyRow{route: route, field: "{key}", status: status, code: code, setup: setup}
	}
	// node is a row whose path names an issue that exists and, as its node, the issue not yet created.
	node := func(route string, body map[string]any) issueKeyRow {
		return issueKeyRow{route: route, field: "{id}", status: http.StatusNotFound, setup: func(t *testing.T, tour *routeTour, unborn string) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key, "id": "dispatch://" + unborn}, Body: body, As: person}
		}}
	}
	return []issueKeyRow{
		row("PATCH /api/v1/issues/{key}", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"title": "A title for an issue not yet created"}))),
		row("POST /api/v1/issues/{key}/comments", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"body": "A remark on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/asks", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"question": "Which store do we use?"}))),
		row("POST /api/v1/issues/{key}/handoffs/{phase}", http.StatusNotFound, "NOT_FOUND", on(agent, keyAnd("phase", "test"),
			fixed(map[string]any{"body": `{"tested":"H1"}`, "actor": sessionActor()}))),
		row("POST /api/v1/issues/{key}/messages", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"body": "A note on an issue not yet created."}))),
		row("PUT /api/v1/issues/{key}/role-holders", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, key, func(unborn string) any {
			return map[string]any{"holders": []any{}, "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/design-gates", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, key, fixed(map[string]any{"gates": []any{}}))),
		row("PUT /api/v1/issues/{key}/steps/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, keyAnd("id", uuid.NewString()), fixed(map[string]any{}))),
		row("PUT /api/v1/issues/{key}/steps/{id}/rating", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"rating": 3, "rating_reason": "It held.", "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/steps/{id}/experiment", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"experiment": "e1", "variant": "v1", "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/plans/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"generation": 1, "source": "default", "tasks": []any{}, "actor": daemon(unborn)}
		})),
		row("POST /api/v1/issues/{key}/constraints", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"standard": "A standard", "reference": "Its notes"}))),
		row("POST /api/v1/issues/{key}/risks", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{
			"lens": lens, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": check,
		}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/pointers", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": check}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/findings", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"text": "A finding on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/state", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"state": graphstore.StateOvertaken}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/settle", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens), fixed(map[string]any{}))),
		node("POST /api/v1/issues/{key}/nodes/{id}/findings", map[string]any{"text": "A finding under a node not yet created."}),
		node("POST /api/v1/issues/{key}/nodes/{id}/pointers", map[string]any{"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": check}),
		node("POST /api/v1/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateOvertaken}),
		node("POST /api/v1/issues/{key}/nodes/{id}/settle", map[string]any{}),
		row("POST /api/v1/issues/{key}/lenses", http.StatusNotFound, "NOT_FOUND", on(person, key, func(unborn string) any {
			return map[string]any{"on": "dispatch://" + unborn + "/spec", "kind": "trade-off"}
		})),
		row("POST /api/v1/issues/{key}/artifacts", http.StatusNotFound, "NOT_FOUND", on(person, key,
			fixed(map[string]any{"name": "notes.md", "content": "A note on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/edits", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "spec"),
			fixed(map[string]any{"ops": []map[string]any{{"op": "replace", "find": "A", "with": "B"}}}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/versions", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "spec"),
			fixed(map[string]any{"summary": "A version of a document of an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "premortem"),
			fixed(map[string]any{"prevented_by": []any{}, "dry_run": true}))),
		row("POST /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", on(agent, key, fixed(map[string]any{"actor": sessionActor()}))),
		row("DELETE /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", on(agent, key, fixed(map[string]any{"actor": sessionActor()}))),
		row("POST /api/v1/issues/{key}/results", http.StatusBadRequest, "UNKNOWN_CHECK", on(agent, key,
			fixed(resultBody("k1", "pass", newHeadCommit, map[string]any{"actor": sessionActor()})))),
		row("POST /api/v1/issues/{key}/results/dry-run", http.StatusBadRequest, "UNKNOWN_CHECK", on(agent, key,
			fixed(resultBody("k1", "pass", newHeadCommit, map[string]any{"actor": sessionActor()})))),
		row("POST /api/v1/issues/{key}/status-change", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"status": "in_progress"}))),
		row("PUT /api/v1/me/issues/{key}/state", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"pinned": true}))),
		row("DELETE /api/v1/issues/{key}/subscribers/{session_id}", http.StatusNotFound, "NOT_FOUND", func(_ *testing.T, tour *routeTour, unborn string) tourRequest {
			tour.listener.mu.Lock()
			tour.listener.interests["watcher"] = []string{"notifications.dispatch.issue." + unborn + ".>"}
			tour.listener.mu.Unlock()
			return tourRequest{Path: keyAnd("session_id", "watcher")(unborn), As: person}
		}),
	}
}
