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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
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
			Sees: slices.Clone(lazy.viewer.Sees), EveryProject: lazy.viewer.EveryProject, Person: lazy.viewer.Person,
			Session: lazy.viewer.Session, HeldTo: lazy.viewer.HeldTo, Open: lazy.viewer.Open,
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

type relationshipOwnerReads struct {
	role, settings, groups, issueKeys, items, everyProject, answeredHeads, snippetAuthority, snippetFile string
}

func (reads relationshipOwnerReads) statements() []string {
	return []string{reads.settings, reads.groups, reads.issueKeys, reads.items, reads.everyProject, reads.answeredHeads,
		reads.snippetAuthority, reads.snippetFile}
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
	if reads.role == "" || store.IsRequestRole(reads.role) {
		t.Fatalf("the owner-read fixture runs as %q, want the actual table owner rather than a request's role", reads.role)
	}
	t.Logf("independently measured fixture owner: %q", reads.role)
	ctx := store.WithOwnerRules(t.Context(), "relationship owner-read statements", []store.OwnerRule{
		delivery.OwnerManagesSessionGroups, store.OwnerFiltersIssueKeys, store.OwnerReadsRepositoryReferences,
		store.OwnerReadsAccess, store.OwnerJudgesCheckStanding,
	})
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
	filterCtx := withHeldViewer(ctx, model.Viewer{Person: "owner-capture", Sees: []string{}, Open: true, AnyPrivate: true})
	reads.issueKeys = capture(store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		_, err := seenIssueKeys(filterCtx, q, []string{"CAPTURE-1"})
		return err
	})
	reads.items = capture(store.OwnerReadsRepositoryReferences, func(q store.Queryer) error {
		_, err := (&server{}).readPullRequestItemUses(ctx, q, model.Viewer{Open: true}, []delivery.PullRequestKey{{Repo: "example/owner-capture", Number: 1}})
		return err
	})
	reads.everyProject = capture(store.OwnerReadsAccess, func(q store.Queryer) error {
		_, err := seesEveryProject(filterCtx, q, model.Viewer{Open: true, AnyPrivate: true})
		return err
	})
	reads.answeredHeads = capture(store.OwnerJudgesCheckStanding, func(q store.Queryer) error {
		_, err := judgedRead(ctx, q, func(q store.Queryer) (map[[2]string]bool, error) {
			return delivery.AnsweredCommitPulls(ctx, q, []string{"owner-capture"}, time.Now())
		})
		return err
	})
	reads.snippetAuthority = relationshipSnippetRead(t, database, reads.role, store.OwnerReadsGitHubSnippetAuthority, func(ctx context.Context, snippets store.GitHubSnippets) error {
		_, err := snippets.Authority(ctx, "example/owner-capture", githubauthority.Reader{})
		return err
	})
	reads.snippetFile = relationshipSnippetRead(t, database, reads.role, store.OwnerReadsGitHubSnippetCache, func(ctx context.Context, snippets store.GitHubSnippets) error {
		_, _, err := snippets.File(ctx, "example/owner-capture", strings.Repeat("a", 40), "main.go")
		return err
	})
	distinct := reads.statements()
	slices.Sort(distinct)
	if len(slices.Compact(distinct)) != len(reads.statements()) {
		t.Fatalf("two of the declared owner reads send one statement: %q", reads.statements())
	}
	return reads
}

// relationshipSnippetRead is the one statement that read sends under rule, as a request pool sends it. The store takes
// its own pool for a snippet's reads and no Queryer, so the statement is observed and not captured.
func relationshipSnippetRead(t *testing.T, database *store.Store, owner string, rule store.OwnerRule, read func(context.Context, store.GitHubSnippets) error) string {
	t.Helper()
	var states []store.RequestViewerStateForTest
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "owner-capture", Open: true})
	ctx = store.WithOwnerRules(ctx, "relationship snippet read", []store.OwnerRule{rule})
	ctx = store.WithRequestViewerObserverForTest(ctx, func(_ context.Context, state store.RequestViewerStateForTest) {
		states = append(states, state)
	})
	if err := read(ctx, store.GitHubSnippets{Pool: storetest.Request(t, database).Pool}); err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[0].Role != owner || states[0].SQL == "" {
		t.Fatalf("the snippet read under %q sent %+v, want one statement as %q", rule, states, owner)
	}
	return states[0].SQL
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
	if reads.role == "" || store.IsRequestRole(reads.role) || slices.Contains(reads.statements(), "") {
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
		if !slices.Equal(state.Viewer.Sees, baseline.viewer.Sees) || state.Viewer.EveryProject != baseline.viewer.EveryProject ||
			state.Viewer.Person != baseline.viewer.Person ||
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
		case reads.issueKeys:
			rule = store.OwnerFiltersIssueKeys
			singleCall = false
		case reads.items:
			rule = store.OwnerReadsRepositoryReferences
			singleCall = false
		case reads.everyProject:
			// The function that this calls reads the projects with its owner's rights, so both roles are told the same
			// (TestTheRequestIsToldOfAProjectItMissesAsTheOwnerIs).
			if state.Role != store.RequestRole {
				rule = store.OwnerReadsAccess
			}
			singleCall = false
		case reads.answeredHeads:
			// The standing read asks one statement twice, as the request and as the owner.
			if state.Role != store.RequestRole {
				rule = store.OwnerJudgesCheckStanding
			}
			singleCall = false
		case reads.snippetAuthority:
			rule = store.OwnerReadsGitHubSnippetAuthority
			singleCall = false
		case reads.snippetFile:
			rule = store.OwnerReadsGitHubSnippetCache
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
	observation := &relationshipSQLObservation{}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, relationshipObservedRequest(newDispatchRequest(t, route.Method, route.Pattern, nil, "bob"), observation))
	wantStatus(t, "the mounted owner-boundary settings read", response, http.StatusOK)
	observation.requireDeclared(t, route, reads, "bob", false)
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
	liveRoute := apiRoute{Method: http.MethodGet, Pattern: liveSocketPattern, OwnerRules: []store.OwnerRule{
		delivery.OwnerReadsDeliverySettings, delivery.OwnerManagesSessionGroups, store.OwnerReadsRepositoryReferences,
	}}
	liveObservation := &relationshipSQLObservation{}
	liveCtx := context.WithValue(baseCtx, mountKey{}, &mount{route: &liveRoute, name: relationshipRouteName(liveRoute)})
	liveCtx = deliveryViewContext(liveCtx)
	liveCtx = store.WithRequestViewerObserverForTest(poolguard.WithTransactionTracking(liveCtx), liveObservation.observe)
	settings, err := delivery.GetSettings(liveCtx, served.deps.Store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// The live page reads these rows in one transaction, whose begin alone the observer sees. On the pool it sees each statement.
	if _, err := served.readDeliveryRowsOn(liveCtx, served.deps.Store.Pool, settings, now.Add(-time.Hour), now, nil, true, true); err != nil {
		t.Fatalf("the live delivery reader, given no group rule by its caller: %v", err)
	}
	liveObservation.requireDeclared(t, liveRoute, reads, "bob", false)
	settingsOnly := liveRoute
	settingsOnly.OwnerRules = []store.OwnerRule{delivery.OwnerReadsDeliverySettings}
	if err := liveObservation.declaredError(settingsOnly, reads, "bob", false); err == nil {
		t.Fatal("settings-only authority accepted a session-group read")
	}
	// The observation hears a transaction once, as it begins, so the reads inside the live reader's are recorded on it.
	liveTxCtx, liveTx, _, err := served.beginItemRead(liveCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer liveTx.Rollback(context.WithoutCancel(liveTxCtx))
	var sent []relationshipOwnerStatement
	if _, err := served.readDeliveryRowsOn(liveTxCtx, relationshipOwnerReadQueryer{Queryer: liveTx, statements: &sent}, settings, now.Add(-time.Hour), now, nil, true, true); err != nil {
		t.Fatalf("the live delivery reader on its own transaction: %v", err)
	}
	var listings []store.OwnerRule
	for _, statement := range sent {
		if statement.sql == reads.groups {
			listings = append(listings, statement.rule)
		}
	}
	if !slices.Equal(listings, []store.OwnerRule{delivery.OwnerManagesSessionGroups}) {
		t.Fatalf("the live reader listed the complete session groups under the rules %q, want once under %q", listings, delivery.OwnerManagesSessionGroups)
	}
	groupCtx := store.WithOwnerRules(liveTxCtx, relationshipRouteName(liveRoute), []store.OwnerRule{delivery.OwnerManagesSessionGroups})
	if err := store.AsOwnerIn(groupCtx, liveTx, delivery.OwnerManagesSessionGroups, func(q store.Queryer) error {
		var role string
		if err := q.QueryRow(groupCtx, `select current_user::text`).Scan(&role); err != nil {
			return err
		}
		if role != reads.role {
			return fmt.Errorf("the group rule runs as %q, want the tables' owner %q", role, reads.role)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertSnapshotSettings(t, liveTxCtx, liveTx, "PUB", "bob", "", "", true)
	for name, q := range map[string]store.Queryer{"pool": served.deps.Store.Pool, "transaction": liveTx} {
		if _, err := delivery.ListSessionGroups(expectRuleRefusal(t, liveTxCtx, delivery.OwnerManagesSessionGroups), q); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Fatalf("a group read on the %s beside the live reader's own returned %v, want ErrOwnerRuleNotDeclared", name, err)
		}
	}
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
	if _, err := seenIssueKeys(expectRuleRefusal(t, filterUndeclared, store.OwnerFiltersIssueKeys), filterTx, filterInput); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("snapshot undeclared issue-key filtering = %v, want ErrOwnerRuleNotDeclared", err)
	}
	assertSnapshotSettings(t, ctx, filterTx, "PUB", "bob", "", "", true)
	if count := readHidden(ctx, filterTx); count != 0 {
		t.Fatalf("snapshot protected read after issue-key filtering returned %d hidden sessions, want none", count)
	}
	if err := filterTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []store.OwnerRule{delivery.OwnerReadsDeliverySettings, store.OwnerFiltersIssueKeys, store.OwnerReadsRepositoryReferences} {
		mutation := &relationshipSQLObservation{}
		mutationCtx := store.WithOwnerRules(baseCtx, relationshipRouteName(route), append(slices.Clone(effectiveRules), rule))
		mutationCtx = store.WithRequestViewerObserverForTest(mutationCtx, mutation.observe)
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
	if _, err := delivery.GetSettings(expectRuleRefusal(t, undeclared, delivery.OwnerReadsDeliverySettings), served.deps.Store.Pool); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("the settings read without its route declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
	observation.mu.Lock()
	beforeRefusal := len(observation.states)
	observation.mu.Unlock()
	if _, err := seenIssueKeys(expectRuleRefusal(t, undeclared, store.OwnerFiltersIssueKeys), served.deps.Store.Pool, filterInput); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("seenIssueKeys without its route declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
	observation.mu.Lock()
	afterRefusal := len(observation.states)
	observation.mu.Unlock()
	if afterRefusal != beforeRefusal {
		t.Fatalf("undeclared issue-key filtering sent %d SQL statements, want none", afterRefusal-beforeRefusal)
	}
	if _, err := delivery.ListSessionGroups(expectRuleRefusal(t, undeclared, delivery.OwnerManagesSessionGroups), served.deps.Store.Pool); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("the group read without its route declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
	if _, err := served.readPullRequestItemUses(expectRuleRefusal(t, undeclared, store.OwnerReadsRepositoryReferences), served.deps.Store.Pool, model.Viewer{Open: true}, []delivery.PullRequestKey{{Repo: "example/owner-capture", Number: 1}}); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("item metadata without its route declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
}

func TestRelationshipDeclaredGroupReadsRestoreRequestRole(t *testing.T) {
	t.Parallel()
	_, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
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
	visible := createSessionGroup(t, database, "Owner-boundary visible crew", "owner-group-visible-session")
	mixed := createSessionGroup(t, database, "Owner-boundary mixed crew", "owner-group-hidden-session")
	seedExec(t, database, "a mixed group's visible session", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('owner-group-mixed-visible', 'PUB', true, 'alice')`)
	seedExec(t, database, "a mixed group's visible member", `
		insert into delivery_session_group_members (session_id, group_id)
		values ('owner-group-mixed-visible', $1::uuid)`, mixed.ID)
	hideOwnerDeliveryProject(t, database, deps, true)
	route := apiRoute{Method: http.MethodGet, Pattern: liveSocketPattern, OwnerRules: []store.OwnerRule{delivery.OwnerManagesSessionGroups}}
	viewer := store.Viewer{
		Person: "bob", Session: "owner-group-reader", Sees: []string{"PUB"}, HeldTo: "PUB", Open: true,
	}
	ctx := store.WithViewer(t.Context(), viewer)
	ctx = store.WithOwnerRules(ctx, relationshipRouteName(route), route.OwnerRules)
	requireRaw := func(q store.Queryer) {
		t.Helper()
		var role string
		var groups, members bool
		var hidden int
		if err := q.QueryRow(ctx, `select current_user::text,
			has_any_column_privilege(current_user, 'delivery_session_groups', 'select'),
			(select count(*) from agent_sessions where id = 'owner-group-hidden-session'),
			has_any_column_privilege(current_user, 'delivery_session_group_members', 'select')`).
			Scan(&role, &groups, &hidden, &members); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || groups || hidden != 0 || members {
			t.Fatalf("raw group boundary: role=%q reads_groups=%t hidden_sessions=%d reads_members=%t, want %s, false, 0, false", role, groups, hidden, members, store.RequestRole)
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
	undeclared := store.WithOwnerRules(ctx, relationshipRouteName(route), nil)
	if _, err := delivery.ListSessionGroups(expectRuleRefusal(t, undeclared, delivery.OwnerManagesSessionGroups), tx); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a same-transaction group read without its declaration returned %v, want ErrOwnerRuleNotDeclared", err)
	}
	assertSnapshotSettings(t, ctx, tx, "PUB", "bob", "owner-group-reader", "PUB", true)
	requireRaw(tx)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireRaw(served.deps.Store.Pool)
	ctx = store.WithViewer(ctx, store.Viewer{Person: "alice", Sees: []string{"PRIV", "PUB"}, Open: true})
	requireGroups(served.deps.Store.Pool, "alice", true)
}
