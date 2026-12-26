package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type relationshipSQLObservation struct {
	mu        sync.Mutex
	states    []store.RequestViewerStateForTest
	baselines []relationshipSQLBaseline
}

type relationshipSQLBaseline struct {
	viewer store.Viewer
	route  *apiRoute
	err    error
}

func (o *relationshipSQLObservation) observe(ctx context.Context, state store.RequestViewerStateForTest) {
	baseline := relationshipSQLBaseline{}
	baseline.route, _ = mountedRoute(ctx)
	if tx, ok := state.Queryer.(pgx.Tx); ok {
		if boundary := store.TransactionContext(tx); boundary != nil {
			ctx = boundary
		}
	}
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	switch {
	case !carried:
		baseline.err = errNoRequestViewer
	case !lazy.held && !lazy.read.Load():
		baseline.err = errors.New("the authoritative request viewer has not been resolved")
	case lazy.err != nil:
		baseline.err = lazy.err
	default:
		baseline.viewer = store.Viewer{
			Sees: slices.Clone(lazy.viewer.Sees), Person: lazy.viewer.Person, Session: lazy.viewer.Session,
			HeldTo: lazy.viewer.HeldTo, Open: lazy.viewer.Open,
		}
	}
	state.Viewer.Sees = slices.Clone(state.Viewer.Sees)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.states = append(o.states, state)
	o.baselines = append(o.baselines, baseline)
}

func relationshipObservedRequest(request *http.Request, observation *relationshipSQLObservation) *http.Request {
	return request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), observation.observe))
}

func (o *relationshipSQLObservation) require(t *testing.T, name, person string, hidden bool) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.states) == 0 {
		t.Fatalf("%s observed no actual request SQL", name)
	}
	for _, state := range o.states {
		if state.Role != store.RequestRole {
			t.Errorf("%s ran caller SQL as %q, want %s: %s", name, state.Role, store.RequestRole, state.SQL)
		}
		if state.Viewer.Person != model.CanonicalLogin(person) {
			t.Errorf("%s installed person %q, want %q", name, state.Viewer.Person, model.CanonicalLogin(person))
		}
		if hidden && slices.Contains(state.Viewer.Sees, sightHidden) {
			t.Errorf("%s installed hidden project in viewer: %+v", name, state.Viewer)
		}
		if person == sightRestricted && state.Viewer.Open {
			t.Errorf("%s installed full membership for the limited reader", name)
		}
	}
}

type relationshipOwnerReads struct {
	role, settings, groups, group, issueKeys string
}

type relationshipOwnerStatement struct {
	sql  string
	rule store.OwnerRule
}

type relationshipOwnerReadQueryer struct {
	store.Queryer
	statements *[]relationshipOwnerStatement
	rule       store.OwnerRule
}

func (q relationshipOwnerReadQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	*q.statements = append(*q.statements, relationshipOwnerStatement{sql: sql, rule: q.rule})
	return q.Queryer.Query(ctx, sql, args...)
}

func (q relationshipOwnerReadQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	*q.statements = append(*q.statements, relationshipOwnerStatement{sql: sql, rule: q.rule})
	return q.Queryer.QueryRow(ctx, sql, args...)
}

func (q relationshipOwnerReadQueryer) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, q.Queryer, rule, func(authorized store.Queryer) error {
		return read(relationshipOwnerReadQueryer{Queryer: authorized, statements: q.statements, rule: rule})
	})
}

func relationshipDeclaredOwnerReads(t *testing.T, database *store.Store) relationshipOwnerReads {
	t.Helper()
	reads := relationshipOwnerReads{
		settings: "select " + delivery.SettingsColumns + " from delivery_settings where singleton",
	}
	if err := database.Pool.QueryRow(t.Context(), `select current_user::text`).Scan(&reads.role); err != nil {
		t.Fatal(err)
	}
	if reads.role == "" || reads.role == store.RequestRole {
		t.Fatalf("the owner-read fixture runs as %q, want the actual table owner rather than %s", reads.role, store.RequestRole)
	}
	t.Logf("independently measured fixture owner: %q", reads.role)
	ctx := store.WithOwnerRules(t.Context(), "relationship owner-read statements", []store.OwnerRule{delivery.OwnerManagesSessionGroups, store.OwnerFiltersIssueKeys})
	capture := func(wantRule store.OwnerRule, read func(store.Queryer) error) string {
		t.Helper()
		var statements []relationshipOwnerStatement
		q := relationshipOwnerReadQueryer{Queryer: database.Pool, statements: &statements}
		if err := read(q); err != nil {
			t.Fatal(err)
		}
		if len(statements) != 1 || statements[0].rule != wantRule || statements[0].sql == "" {
			t.Fatalf("the bounded owner operation %q sent %+v, want exactly one declared read", wantRule, statements)
		}
		t.Logf("bounded owner rule %q, exact SQL: %q", statements[0].rule, statements[0].sql)
		return statements[0].sql
	}
	reads.groups = capture(delivery.OwnerManagesSessionGroups, func(q store.Queryer) error {
		_, err := delivery.ListSessionGroups(ctx, q)
		return err
	})
	reads.group = capture(delivery.OwnerManagesSessionGroups, func(q store.Queryer) error {
		_, err := delivery.SessionGroupExists(ctx, q, "00000000-0000-4000-8000-000000000001")
		return err
	})
	filterCtx := withHeldViewer(ctx, model.Viewer{Person: "owner-capture", Sees: []string{}, Open: true, AnyPrivate: true})
	reads.issueKeys = capture(store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		_, err := seenIssueKeys(filterCtx, q, []string{"CAPTURE-1"})
		return err
	})
	distinct := []string{reads.settings, reads.groups, reads.group, reads.issueKeys}
	slices.Sort(distinct)
	if len(slices.Compact(distinct)) != 4 {
		t.Fatal("settings, session-group listing, session-group lookup and issue-key filtering do not have distinct statements")
	}
	return reads
}

func (o *relationshipSQLObservation) requireDeclared(t *testing.T, route apiRoute, reads relationshipOwnerReads, person string, hidden bool) {
	t.Helper()
	if err := o.declaredError(route, reads, person, hidden); err != nil {
		t.Error(err)
	}
}

func (o *relationshipSQLObservation) declaredError(route apiRoute, reads relationshipOwnerReads, person string, hidden bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	name := relationshipRouteName(route)
	if len(o.states) == 0 {
		return fmt.Errorf("%s observed no actual request SQL", name)
	}
	if len(o.baselines) != len(o.states) {
		return fmt.Errorf("%s has %d actual SQL states but %d authoritative viewer baselines", name, len(o.states), len(o.baselines))
	}
	if reads.role == "" || reads.role == store.RequestRole || reads.settings == "" || reads.groups == "" || reads.group == "" || reads.issueKeys == "" {
		return fmt.Errorf("%s has no bounded owner-read fixture", name)
	}
	effectiveRules := append(slices.Clone(everyRouteOwnerRules), route.OwnerRules...)
	var faults []error
	counts := map[string]int{}
	settingsAt, groupsAt := -1, -1
	for index, state := range o.states {
		baseline := o.baselines[index]
		if baseline.err != nil {
			faults = append(faults, fmt.Errorf("%s has no authoritative viewer for %s: %w", name, state.SQL, baseline.err))
		}
		if !slices.Equal(state.Viewer.Sees, baseline.viewer.Sees) || state.Viewer.Person != baseline.viewer.Person ||
			state.Viewer.Session != baseline.viewer.Session || state.Viewer.HeldTo != baseline.viewer.HeldTo ||
			state.Viewer.Open != baseline.viewer.Open {
			faults = append(faults, fmt.Errorf("%s installed viewer %+v, want authoritative viewer %+v: %s", name, state.Viewer, baseline.viewer, state.SQL))
		}
		if state.Viewer.Person != model.CanonicalLogin(person) {
			faults = append(faults, fmt.Errorf("%s installed person %q, want %q", name, state.Viewer.Person, model.CanonicalLogin(person)))
		}
		if hidden && slices.Contains(state.Viewer.Sees, sightHidden) {
			faults = append(faults, fmt.Errorf("%s installed hidden project in viewer: %+v", name, state.Viewer))
		}
		if person == sightRestricted && state.Viewer.Open {
			faults = append(faults, fmt.Errorf("%s installed full membership for the limited reader", name))
		}
		var rule store.OwnerRule
		singleCall := true
		switch state.SQL {
		case reads.settings:
			rule = delivery.OwnerReadsDeliverySettings
			settingsAt = index
		case reads.groups:
			rule = delivery.OwnerManagesSessionGroups
			groupsAt = index
		case reads.group:
			rule = delivery.OwnerManagesSessionGroups
		case reads.issueKeys:
			rule = store.OwnerFiltersIssueKeys
			singleCall = false
		}
		wantRole := store.RequestRole
		if rule != "" {
			if baseline.route == nil || baseline.route.Method != route.Method || baseline.route.Pattern != route.Pattern ||
				!slices.Equal(baseline.route.OwnerRules, route.OwnerRules) {
				faults = append(faults, fmt.Errorf("%s observed an owner operation outside its exact mounted route declaration: %s", name, state.SQL))
			}
			if singleCall {
				counts[state.SQL]++
			}
			if !slices.Contains(effectiveRules, rule) {
				faults = append(faults, fmt.Errorf("%s does not declare owner rule %q for %s", name, rule, state.SQL))
			} else {
				wantRole = reads.role
			}
		}
		if state.Role != wantRole {
			faults = append(faults, fmt.Errorf("%s ran caller SQL as %q, want %s: %s", name, state.Role, wantRole, state.SQL))
		}
	}
	for sql, count := range counts {
		if count != 1 {
			faults = append(faults, fmt.Errorf("%s made %d copies of one bounded owner read, want one: %s", name, count, sql))
		}
	}
	if route.Method == http.MethodGet {
		if slices.Contains(route.OwnerRules, delivery.OwnerReadsDeliverySettings) && counts[reads.settings] != 1 {
			faults = append(faults, fmt.Errorf("%s made %d declared settings reads, want one", name, counts[reads.settings]))
		}
		if slices.Contains(route.OwnerRules, delivery.OwnerManagesSessionGroups) && counts[reads.groups] != 1 {
			faults = append(faults, fmt.Errorf("%s made %d declared complete session-group listings, want one", name, counts[reads.groups]))
		}
	}
	if settingsAt >= 0 && groupsAt >= 0 && settingsAt >= groupsAt {
		faults = append(faults, fmt.Errorf("%s listed session groups before reading delivery settings", name))
	}
	return errors.Join(faults...)
}

func TestRelationshipDeclaredOwnerReadsRejectLaterOwnerSQL(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("the owner-boundary server does not run its routes on a request pool")
	}
	seedOwnerDeliveryProjects(t, database, deps)
	hideOwnerDeliveryProject(t, database, deps, true)
	seedExec(t, database, "an owner-boundary session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('owner-boundary-hidden-session', 'PRIV', true, 'alice')`)
	if _, err := delivery.PutSettings(t.Context(), database.Pool, delivery.DeliverySettings{
		DeployRepo: "example/owner-boundary", DeployWorkflowPath: "deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: "checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	reads := relationshipDeclaredOwnerReads(t, database)
	var route apiRoute
	for _, mounted := range served.routes() {
		if mounted.Method == http.MethodGet && mounted.Pattern == "/api/v2/settings/delivery" {
			route = mounted
		}
	}
	if route.Pattern == "" {
		t.Fatal("the settings owner-boundary control has no mounted settings GET")
	}
	var groupRoute apiRoute
	for _, mounted := range served.routes() {
		if mounted.Method == http.MethodGet && mounted.Pattern == "/api/v2/delivery/timeline" {
			groupRoute = mounted
		}
	}
	if groupRoute.Pattern == "" || !slices.Contains(groupRoute.OwnerRules, delivery.OwnerReadsDeliverySettings) ||
		!slices.Contains(groupRoute.OwnerRules, delivery.OwnerManagesSessionGroups) {
		t.Fatal("the timeline owner-boundary control does not declare both settings and session-group reads")
	}
	observation := &relationshipSQLObservation{}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, relationshipObservedRequest(newDispatchRequest(t, route.Method, route.Pattern, nil, "bob"), observation))
	wantStatus(t, "the mounted owner-boundary settings read", response, http.StatusOK)
	observation.requireDeclared(t, route, reads, "bob", false)
	timelineObservation := &relationshipSQLObservation{}
	timelineResponse := httptest.NewRecorder()
	handler.ServeHTTP(timelineResponse, relationshipObservedRequest(newDispatchRequest(t, groupRoute.Method, groupRoute.Pattern, nil, "bob"), timelineObservation))
	wantStatus(t, "the mounted owner-boundary timeline read", timelineResponse, http.StatusOK)
	timelineObservation.requireDeclared(t, groupRoute, reads, "bob", false)
	settingsOnly := groupRoute
	settingsOnly.OwnerRules = []store.OwnerRule{delivery.OwnerReadsDeliverySettings}
	if err := timelineObservation.declaredError(settingsOnly, reads, "bob", false); err == nil || !strings.Contains(err.Error(), "does not declare owner rule") {
		t.Fatalf("settings-only authority accepted a session-group read: %v", err)
	}
	wrongOwner := reads
	wrongOwner.role = store.RequestRole + "_not_the_fixture_owner"
	if err := observation.declaredError(route, wrongOwner, "bob", false); err == nil || !strings.Contains(err.Error(), "ran caller SQL") {
		t.Fatalf("a wrong expected owner returned %v, want an exact owner-role violation", err)
	}
	undeclaredRoute := route
	undeclaredRoute.OwnerRules = nil
	if err := observation.declaredError(undeclaredRoute, reads, "bob", false); err == nil || !strings.Contains(err.Error(), "does not declare owner rule") {
		t.Fatalf("an observed owner read without its exact route declaration returned %v, want refusal", err)
	}
	effectiveRules := append(slices.Clone(everyRouteOwnerRules), route.OwnerRules...)
	baseCtx := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{"PUB"}, Open: true})
	baseCtx = withHeldViewer(baseCtx, model.Viewer{Person: "bob", Sees: []string{"PUB"}, Open: true, AnyPrivate: true})
	baseCtx = store.WithOwnerRules(baseCtx, relationshipRouteName(route), effectiveRules)
	baseCtx = context.WithValue(baseCtx, mountKey{}, &mount{version: route.Version, route: &route, name: relationshipRouteName(route)})
	readHidden := func(ctx context.Context, q store.Queryer) int {
		t.Helper()
		var count int
		if err := q.QueryRow(ctx, `select count(*) from agent_sessions where id = 'owner-boundary-hidden-session'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	ctx := store.WithRequestViewerObserverForTest(baseCtx, observation.observe)
	if count := readHidden(ctx, served.deps.Store.Pool); count != 0 {
		t.Fatalf("ordinary protected read returned %d hidden sessions, want none", count)
	}
	observation.requireDeclared(t, route, reads, "bob", false)
	filterInput := []string{"PUB-99", "PRIV-1", "MISSING-1", "PRIV-99", "PUB-1"}
	wantVisible := []string{"PUB-99", "MISSING-1", "PUB-1"}
	for pass := range 2 {
		got, err := seenIssueKeys(ctx, served.deps.Store.Pool, filterInput)
		if err != nil || !slices.Equal(got, wantVisible) {
			t.Fatalf("seenIssueKeys pass %d = %v (%v), want %v", pass, got, err, wantVisible)
		}
	}
	observation.requireDeclared(t, route, reads, "bob", false)
	if count := readHidden(ctx, served.deps.Store.Pool); count != 0 {
		t.Fatalf("ordinary protected read after seenIssueKeys returned %d hidden sessions, want none", count)
	}
	filterTx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer filterTx.Rollback(context.WithoutCancel(ctx))
	assertSnapshotSettings(t, ctx, filterTx, "PUB", "bob", "", "", true)
	if got, err := seenIssueKeys(ctx, filterTx, filterInput); err != nil || !slices.Equal(got, wantVisible) {
		t.Fatalf("snapshot issue-key filtering = %v (%v), want %v", got, err, wantVisible)
	}
	assertSnapshotSettings(t, ctx, filterTx, "PUB", "bob", "", "", true)
	filterUndeclared := store.WithOwnerRules(ctx, relationshipRouteName(route), nil)
	if _, err := seenIssueKeys(filterUndeclared, filterTx, filterInput); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("snapshot undeclared issue-key filtering = %v, want ErrOwnerRuleNotDeclared", err)
	}
	assertSnapshotSettings(t, ctx, filterTx, "PUB", "bob", "", "", true)
	if count := readHidden(ctx, filterTx); count != 0 {
		t.Fatalf("snapshot protected read after issue-key filtering returned %d hidden sessions, want none", count)
	}
	if err := filterTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []store.OwnerRule{delivery.OwnerReadsDeliverySettings, store.OwnerFiltersIssueKeys} {
		mutation := &relationshipSQLObservation{}
		mutationCtx := store.WithRequestViewerObserverForTest(baseCtx, mutation.observe)
		if err := store.AsOwnerIn(mutationCtx, served.deps.Store.Pool, rule, func(q store.Queryer) error {
			if count := readHidden(mutationCtx, q); count != 1 {
				t.Fatalf("the %q owner mutation returned %d hidden sessions, want one", rule, count)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := mutation.declaredError(route, reads, "bob", false); err == nil || !strings.Contains(err.Error(), "ran caller SQL") {
			t.Fatalf("an ordinary protected read run as owner under %q returned %v, want a caller-role violation", rule, err)
		}
		if count := readHidden(mutationCtx, served.deps.Store.Pool); count != 0 {
			t.Fatalf("ordinary protected read after the %q owner mutation returned %d hidden sessions, want none", rule, count)
		}
	}
	undeclared := store.WithOwnerRules(ctx, relationshipRouteName(route), nil)
	if _, err := delivery.GetSettings(undeclared, served.deps.Store.Pool); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("the settings read without its route declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
	observation.mu.Lock()
	beforeRefusal := len(observation.states)
	observation.mu.Unlock()
	if _, err := seenIssueKeys(undeclared, served.deps.Store.Pool, filterInput); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("seenIssueKeys without its route declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
	observation.mu.Lock()
	afterRefusal := len(observation.states)
	observation.mu.Unlock()
	if afterRefusal != beforeRefusal {
		t.Fatalf("undeclared issue-key filtering sent %d SQL statements, want none", afterRefusal-beforeRefusal)
	}
	for _, read := range []func(context.Context, store.Queryer) error{
		func(ctx context.Context, q store.Queryer) error {
			_, err := delivery.ListSessionGroups(ctx, q)
			return err
		},
		func(ctx context.Context, q store.Queryer) error {
			_, err := delivery.SessionGroupExists(ctx, q, "00000000-0000-4000-8000-000000000001")
			return err
		},
	} {
		if err := read(undeclared, served.deps.Store.Pool); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Fatalf("the group read without its route declaration returned %v, want ErrOwnerRuleNotDeclared", err)
		}
	}
}

func TestRelationshipDeclaredGroupReadsRestoreRequestRole(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("the group owner-boundary server does not run its routes on a request pool")
	}
	seedOwnerDeliveryProjects(t, database, deps)
	for _, row := range []struct{ session, project string }{
		{"owner-group-visible-session", "PUB"},
		{"owner-group-hidden-session", "PRIV"},
	} {
		seedExec(t, database, "a canonical owner-boundary group session", `
			insert into agent_sessions (id, project_key, placed_by_broker, person)
			values ($1, $2, true, 'alice')`, row.session, row.project)
	}
	visible := createSessionGroup(t, handler, "Owner-boundary visible crew", "owner-group-visible-session")
	mixed := createSessionGroup(t, handler, "Owner-boundary mixed crew", "owner-group-hidden-session")
	seedExec(t, database, "a mixed group's visible session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('owner-group-mixed-visible', 'PUB', true, 'alice')`)
	seedExec(t, database, "a mixed group's visible member", `
		insert into delivery_session_group_members (session_id, group_id)
		values ('owner-group-mixed-visible', $1::uuid)`, mixed.ID)
	hideOwnerDeliveryProject(t, database, deps, true)
	reads := relationshipDeclaredOwnerReads(t, database)
	var route apiRoute
	for _, mounted := range served.routes() {
		if mounted.Method == http.MethodGet && mounted.Pattern == "/api/v2/delivery/timeline" {
			route = mounted
		}
	}
	if route.Pattern == "" || !slices.Contains(route.OwnerRules, delivery.OwnerManagesSessionGroups) {
		t.Fatal("the mounted timeline does not declare its complete session-group reader")
	}
	var lookupRoute apiRoute
	for _, mounted := range served.routes() {
		if mounted.Method == http.MethodPatch && mounted.Pattern == "/api/v2/session-groups/{id}" {
			lookupRoute = mounted
		}
	}
	if lookupRoute.Pattern == "" {
		t.Fatal("the group owner-boundary control has no mounted group PATCH")
	}
	lookupObservation := &relationshipSQLObservation{}
	lookupResponse := httptest.NewRecorder()
	lookupRequest := newDispatchRequest(t, lookupRoute.Method, "/api/v2/session-groups/"+visible.ID, map[string]any{}, "bob")
	handler.ServeHTTP(lookupResponse, relationshipObservedRequest(lookupRequest, lookupObservation))
	wantStatus(t, "the mounted complete group lookup", lookupResponse, http.StatusOK)
	lookupObservation.requireDeclared(t, lookupRoute, reads, "bob", false)
	lookupObservation.mu.Lock()
	lookups := 0
	for _, state := range lookupObservation.states {
		if state.SQL == reads.group {
			lookups++
		}
	}
	lookupObservation.mu.Unlock()
	if lookups != 1 {
		t.Fatalf("the mounted group PATCH made %d pool-level complete group lookups, want one", lookups)
	}
	viewer := store.Viewer{
		Person: "bob", Session: "owner-group-reader", Sees: []string{"PUB"}, HeldTo: "PUB", Open: true,
	}
	ctx := store.WithViewer(t.Context(), viewer)
	ctx = store.WithOwnerRules(ctx, relationshipRouteName(route), route.OwnerRules)
	requireRaw := func(q store.Queryer) {
		t.Helper()
		var role string
		var groups, hidden, members int
		if err := q.QueryRow(ctx, `select current_user::text,
			(select count(*) from delivery_session_groups),
			(select count(*) from agent_sessions where id = 'owner-group-hidden-session'),
			(select count(*) from delivery_session_group_members where group_id = $1::uuid)`, mixed.ID).
			Scan(&role, &groups, &hidden, &members); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || groups != 0 || hidden != 0 || members != 1 {
			t.Fatalf("raw group boundary: role=%q groups=%d hidden_sessions=%d mixed_members=%d, want %s, 0, 0, 1", role, groups, hidden, members, store.RequestRole)
		}
	}
	requireGroups := func(q store.Queryer, person string, wantMixed bool) {
		t.Helper()
		groups, err := delivery.ListSessionGroups(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if wantMixed {
			want = 2
		}
		if len(groups) != want {
			t.Fatalf("complete groups as %s = %+v, want %d groups", person, groups, want)
		}
		foundVisible, foundMixed := false, false
		for _, group := range groups {
			switch group.ID {
			case visible.ID:
				foundVisible = slices.Equal(group.Sessions, []string{"owner-group-visible-session"})
			case mixed.ID:
				foundMixed = slices.Equal(group.Sessions, []string{"owner-group-hidden-session", "owner-group-mixed-visible"})
			default:
				t.Fatalf("complete group read returned an unseeded group %+v", group)
			}
		}
		if !foundVisible || foundMixed != wantMixed {
			t.Fatalf("complete groups as %s lost a visible group or returned incomplete membership: %+v", person, groups)
		}
		for _, probe := range []struct {
			id   string
			want bool
		}{{visible.ID, true}, {mixed.ID, wantMixed}, {"00000000-0000-4000-8000-000000000001", false}} {
			if found, err := delivery.SessionGroupExists(ctx, q, probe.id); err != nil || found != probe.want {
				t.Fatalf("session group %s as %s exists=%t (%v), want %t", probe.id, person, found, err, probe.want)
			}
		}
	}
	requireRaw(served.deps.Store.Pool)
	requireGroups(served.deps.Store.Pool, "bob", false)
	requireRaw(served.deps.Store.Pool)
	tx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	assertSnapshotSettings(t, ctx, tx, "PUB", "bob", "owner-group-reader", "PUB", true)
	requireRaw(tx)
	requireGroups(tx, "bob", false)
	assertSnapshotSettings(t, ctx, tx, "PUB", "bob", "owner-group-reader", "PUB", true)
	requireRaw(tx)
	for _, read := range []func(context.Context, store.Queryer) error{
		func(ctx context.Context, q store.Queryer) error {
			_, err := delivery.ListSessionGroups(ctx, q)
			return err
		},
		func(ctx context.Context, q store.Queryer) error {
			_, err := delivery.SessionGroupExists(ctx, q, visible.ID)
			return err
		},
	} {
		undeclared := store.WithOwnerRules(ctx, relationshipRouteName(route), nil)
		if err := read(undeclared, tx); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Fatalf("a same-transaction group read without its declaration returned %v, want ErrOwnerRuleNotDeclared", err)
		}
	}
	assertSnapshotSettings(t, ctx, tx, "PUB", "bob", "owner-group-reader", "PUB", true)
	requireRaw(tx)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireRaw(served.deps.Store.Pool)
	ctx = store.WithViewer(ctx, store.Viewer{Person: "alice", Sees: []string{"PRIV", "PUB"}, Open: true})
	requireGroups(served.deps.Store.Pool, "alice", true)
	if reads.groups == "" || reads.group == "" {
		t.Fatal("the complete group operations provided no exact owner SQL")
	}
}
