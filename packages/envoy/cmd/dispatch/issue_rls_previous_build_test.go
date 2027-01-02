//go:build issuerls_previous

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	issueRLSMigration   = "20261225194950_issue_row_security.up.sql"
	issueRLSProofOrigin = "https://dispatch.example"
)

func TestIssuePolicyKeepsOwnerConnectedPreviousBuildWorking(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	_, candidate := twoBuildCurrentSource(t)
	if candidate == build.commit {
		t.Fatal("the earlier executable and the candidate name the same source")
	}
	earlier, err := os.ReadFile(build.path("envoy-dispatch"))
	if err != nil {
		t.Fatal(err)
	}
	earlierHasRequestRole := bytes.Contains(earlier, []byte(issueRLSMigration))
	currentExecutable := currentTwoBuildExecutable(t)
	database := laneDatabaseAfter(t, build, currentExecutable)
	builds := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: currentExecutable}
	requireEarlierBuildFirst(t, builds.database, build.commit)
	dispatchSlots.reserve(t, 2)

	ownerDSN, owner := issueRLSOwnerLogin(t, builds.database)
	issueRLSRequireOwner(t, ownerDSN, owner)
	storetest.TurnRowSecurityOn(t, builds.database)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	env := map[string]string{
		"DISPATCH_SERVER_URL":                       issueRLSProofOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "issue-rls-account", "dispatch-account-token\n"),
	}
	options := builds.options(env)
	options.WebDist = build.path("web")
	previous := build.executable().start(t, ownerDSN, options)
	waitTwoBuildHealthy(t, previous)
	if backends := migrateRead[int](t, builds.database, `select count(*) from pg_stat_activity where datname = current_database() and usename = $1`, owner); backends == 0 {
		t.Fatal("the earlier server opened no connection as its non-superuser table owner")
	}
	if requestBackends := migrateRead[int](t, builds.database, `select count(*) from pg_stat_activity where datname = current_database() and (usename = $1 or (usename = $2 and query ilike '%dispatch_app%'))`, store.RequestRole, owner); requestBackends != 0 && !earlierHasRequestRole {
		t.Fatalf("the earlier server unexpectedly opened %d %s session(s)", requestBackends, store.RequestRole)
	}
	current := builds.startCurrent(t, env)
	if enabled := migrateRead[bool](t, builds.database, `select relrowsecurity and not relforcerowsecurity from pg_class where oid = 'public.issues'::regclass`); !enabled {
		t.Fatal("issues has no enabled, non-FORCE row policy on the shared migrated database")
	}

	project, other := uniqueProjectKey(t, "RLS"), uniqueProjectKey(t, "RLO")
	previous.createProject(t, project, "Earlier owner and current request role")
	current.createProject(t, other, "Other viewer")
	root, spec := previous.createIssueIn(t, project, "The earlier executable creates this issue", "# Spec\n\nThe complete issue read.\n")
	otherIssue, otherSpec := current.createIssueIn(t, other, "The other project's issue", "# Other\n")
	previous.call(t, http.MethodPatch, "/api/v1/issues/"+root,
		`{"title":"The earlier executable updated this issue","priority":2,"labels":["earlier-owner"],"external_links":[{"url":"https://example.com/earlier-issue"}]}`, http.StatusOK)
	childBody := previous.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": project, "title": "The readable child inherits priority", "parent": root, "force": true,
	}), http.StatusCreated)
	var child struct {
		Key      string `json:"key"`
		Document string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(childBody, &child); err != nil || child.Key == "" || child.Document == "" {
		t.Fatalf("decode the earlier executable's child: %v: %s", err, childBody)
	}
	previous.call(t, http.MethodPost, "/api/v1/issues/"+root+"/comments", `{"body":"The earlier executable's comment."}`, http.StatusCreated)
	previous.call(t, http.MethodPost, "/api/v1/issues/"+root+"/asks", `{"question":"Does the earlier build still work?","options":[{"label":"Yes"},{"label":"No"}]}`, http.StatusCreated)
	for _, document := range []string{spec, otherSpec, child.Document} {
		waitForSettlementOwed(t, builds.database, document, false)
	}
	if title := migrateRead[string](t, builds.database, `select title from issues where key = $1`, root); title != "The earlier executable updated this issue" {
		t.Fatalf("the earlier executable stored title %q", title)
	}
	issueRLSConfinement(t, builds.database, project, other, root, otherIssue)

	removed := []string{"decisions_artifact_id"}
	for _, path := range []string{
		"/api/v1/issues?project=" + project,
		"/api/v2/issues?project=" + project,
		"/api/v2/projects/" + project + "/issues",
		"/api/v1/issues/" + root,
		"/api/v2/issues/" + root,
		"/api/v2/issues/" + root + "?exclude=artifacts",
		"/api/v1/issues/" + child.Key,
		"/api/v2/issues/" + child.Key,
		"/api/v1/issues/" + root + "/map",
		"/api/v2/issues/" + root + "/map",
		"/api/v1/issues/" + root + "/summary",
		"/api/v2/issues/" + root + "/tree",
	} {
		issueRLSSameAnswer(t, previous, current, http.MethodGet, path, "", asUser(dispatchTestLogin), removed)
	}

	previous.call(t, http.MethodPatch, "/api/v1/issues/"+otherIssue, jsonBody(t, map[string]any{"blocked_by": []string{root}}), http.StatusOK)
	migrateSQL(t, builds.database, `update issues set rank = case key when $1 then 'z' when $2 then 'm' else 'a' end where key = any($3)`, root, child.Key, []string{root, child.Key, otherIssue})
	migrateSQL(t, builds.database, `update projects set visibility = 'private' where key = any($1)`, []string{project, other})
	const listed, unlisted = "issue-rank-listed@example.com", "issue-rank-unlisted@example.com"
	for _, person := range []string{listed, unlisted} {
		migrateSQL(t, builds.database, `insert into people (email, member_kind) values ($1, 'full')`, person)
		broker.Says("token-of-"+person, ciphertoken.Introspection{
			Active: true, Person: person, Session: "ses_issuerlsproof", ProjectScope: cipheroauth.ProjectScopeNamed,
			Projects: []string{project}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
			ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID, Thumbprint: caller.JKT(),
		})
	}
	migrateSQL(t, builds.database, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, '{"kind":"user","id":"alice"}'::jsonb)`, project, listed)
	path := "/api/v2/projects/" + project + "/delivery-rank"
	body := jsonBody(t, map[string]any{"returned": []string{}, "starting": []string{root, child.Key}, "holding": []string{root}, "waiting": []string{child.Key}})
	proof := func(person string) http.Header {
		signed := caller.Signed(t, http.MethodPost, issueRLSProofOrigin+path, "token-of-"+person)
		return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
	}
	stop(t, previous)
	testwait.Until(t, "the current server, which publishes once the earlier one has stopped, to raise the revisions that the switch of both projects owes", func() (int, bool) {
		owed := migrateRead[int](t, builds.database, `select count(*) from delivery_rank_order_wakes`)
		return owed, owed == 0
	})
	previous = build.executable().start(t, ownerDSN, options)
	waitTwoBuildHealthy(t, previous)
	before := previous.send(t, http.MethodPost, path, body, proof(listed))
	got := current.send(t, http.MethodPost, path, body, proof(listed))
	issueRLSRequireDecision(t, before, project, otherIssue, child.Key, root)
	issueRLSRequireDecision(t, got, project, otherIssue, child.Key, root)
	issueRLSCompareBodies(t, path, got, before, []string{"read_at"})
	for _, key := range []string{otherIssue, project + "-999999"} {
		invalid := jsonBody(t, map[string]any{"returned": []string{}, "starting": []string{key}})
		old := previous.send(t, http.MethodPost, path, invalid, proof(listed))
		now := current.send(t, http.MethodPost, path, invalid, proof(listed))
		for _, answer := range []httpAnswer{old, now} {
			var unread struct {
				Unread struct {
					Code string `json:"code"`
				} `json:"unread"`
			}
			if err := json.Unmarshal(answer.body, &unread); err != nil || answer.status != http.StatusOK || unread.Unread.Code != "RANK_INPUT_MISSING" {
				t.Fatalf("hidden/missing candidate %s = %s (%v), want 200 RANK_INPUT_MISSING", key, answer, err)
			}
		}
		issueRLSCompareBodies(t, path, now, old, []string{"read_at"})
	}
	var refusal struct {
		Code string `json:"code"`
	}
	refused := current.send(t, http.MethodPost, path, body, proof(unlisted))
	if err := json.Unmarshal(refused.body, &refusal); err != nil || refused.status != http.StatusForbidden || refusal.Code != "PROJECT_SCOPE" {
		t.Fatalf("a rank for a person who is not on the project's list = %s (%v), want 403 PROJECT_SCOPE", refused, err)
	}
	t.Logf("earlier executable %s and candidate %s agree on every field the earlier one answers for core issue/list/map/summary/tree/row and admitted rank on one migrated database; earlier SQL login %s is non-superuser, NOBYPASSRLS and owns issues", build.commit, candidate, owner)
	stop(t, previous, current)
}

func issueRLSOwnerLogin(t *testing.T, database *store.Store) (string, string) {
	t.Helper()
	owner := strings.ToLower(uniqueProjectKey(t, "issue_owner_"))
	quoted := pgx.Identifier{owner}.Sanitize()
	admin := migrateRead[string](t, database, `select current_user::text`)
	migrateSQL(t, database, `create role `+quoted+` login password 'issue-rls-test-only' nosuperuser nobypassrls nocreaterole`)
	t.Cleanup(func() {
		for _, statement := range []string{
			`alter default privileges for role ` + quoted + ` in schema public revoke select, insert, update, delete on tables from dispatch_app`,
			`alter default privileges for role ` + quoted + ` in schema public revoke usage, select, update on sequences from dispatch_app`,
			`reassign owned by ` + quoted + ` to ` + pgx.Identifier{admin}.Sanitize(),
			`drop owned by ` + quoted,
			`drop role ` + quoted,
		} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("remove the earlier executable's isolated owner: %v", err)
			}
		}
	})
	migrateSQL(t, database, `grant usage, create on schema public to `+quoted)
	migrateSQL(t, database, `grant dispatch_app, dispatch_open to `+quoted+` with set true, inherit false`)
	statements := migrateRead[[]string](t, database, `select coalesce(array_agg(statement order by ordering, statement), '{}') from (
		select 1 as ordering, format('alter %s %s owner to %I', case c.relkind when 'v' then 'view' when 'm' then 'materialized view' when 'S' then 'sequence' else 'table' end, c.oid::regclass, $1::text) as statement
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r','p','v','m','S','f')
		and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and (d.deptype = 'e' or c.relkind = 'S' and d.deptype in ('a','i')))
		union all
		select 2, format('alter %s %s owner to %I', case p.prokind when 'a' then 'aggregate' else 'routine' end, p.oid::regprocedure, $1::text)
		from pg_proc p where p.pronamespace = 'public'::regnamespace and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	) ownership`, owner)
	for _, statement := range statements {
		migrateSQL(t, database, statement)
	}
	migrateSQL(t, database, `alter default privileges for role `+quoted+` in schema public grant select, insert, update, delete on tables to dispatch_app`)
	migrateSQL(t, database, `alter default privileges for role `+quoted+` in schema public grant usage, select, update on sequences to dispatch_app`)
	migrateSQL(t, database, `grant select, insert, update, delete on all tables in schema public to `+quoted)
	migrateSQL(t, database, `grant usage, select, update on all sequences in schema public to `+quoted)
	parsed, err := url.Parse(databaseURLOf(t, database))
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(owner, "issue-rls-test-only")
	return parsed.String(), owner
}

func issueRLSRequireOwner(t *testing.T, dsn, owner string) {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), dsn)
	if err != nil {
		t.Fatalf("connect as the earlier executable's table owner: %v", err)
	}
	defer conn.Close(context.Background())
	var actual string
	var superuser, bypass, owns bool
	if err := conn.QueryRow(testwait.Context(t), `select current_user::text, r.rolsuper, r.rolbypassrls, c.relowner = r.oid
		from pg_roles r cross join pg_class c where r.rolname = current_user and c.oid = 'public.issues'::regclass`).Scan(&actual, &superuser, &bypass, &owns); err != nil {
		t.Fatal(err)
	}
	if actual != owner || superuser || bypass || !owns {
		t.Fatalf("earlier executable login %q: superuser=%t bypassrls=%t owns_issues=%t", actual, superuser, bypass, owns)
	}
	t.Logf("earlier executable database login %s: superuser=false bypassrls=false owns_issues=true", actual)
}

func issueRLSConfinement(t *testing.T, database *store.Store, project, hiddenProject, visible, hidden string) {
	t.Helper()
	request, err := store.OpenRequestStore(testwait.Context(t), database)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithViewer(testwait.Context(t), store.Viewer{Sees: []string{project}, Person: dispatchTestLogin})
	var role string
	var superuser, bypass, owns bool
	if err := request.Pool.QueryRow(ctx, `select current_user::text, r.rolsuper, r.rolbypassrls, c.relowner = r.oid
		from pg_roles r cross join pg_class c where r.rolname = current_user and c.oid = 'public.issues'::regclass`).Scan(&role, &superuser, &bypass, &owns); err != nil {
		t.Fatal(err)
	}
	if role != store.RequestRole || superuser || bypass || owns {
		t.Fatalf("current request role %q: superuser=%t bypassrls=%t owns_issues=%t", role, superuser, bypass, owns)
	}
	var keys []string
	if err := request.Pool.QueryRow(ctx, `select coalesce(array_agg(key order by key), '{}') from issues where key = any($1)`, []string{visible, hidden}).Scan(&keys); err != nil || !slices.Equal(keys, []string{visible}) {
		t.Fatalf("unfiltered request read = %v (%v), want [%s]", keys, err, visible)
	}
	for _, sql := range []string{`update issues set title = 'must not change' where key = $1`, `delete from issues where key = $1`} {
		if tag, err := request.Pool.Exec(ctx, sql, hidden); err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("hidden request DML affected %d rows (%v): %s", tag.RowsAffected(), err, sql)
		}
	}
	if _, err := request.Pool.Exec(ctx, `update issues set key = $2 || '-999997', project_key = $2, number = 999997 where key = $1`, visible, hiddenProject); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("request role moving a visible issue into a hidden project = %v, want row-security 42501", err)
	}
	closed := store.WithViewer(testwait.Context(t), store.Viewer{})
	var count int
	if err := request.Pool.QueryRow(closed, `select count(*) from issues`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("closed request role reads %d rows (%v), want none", count, err)
	}
	_, err = request.Pool.Exec(closed, `insert into issues (key, project_key, number, title, rank, created_by)
		values ($1, $2, 999998, 'must not be inserted', 'x', '{"kind":"user","id":"alice"}'::jsonb)`, project+"-999998", project)
	if !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("closed request INSERT = %v, want row-security 42501", err)
	}
	t.Log("current dispatch_app confinement: non-owner/NOBYPASSRLS; unfiltered hidden SELECT/UPDATE/DELETE denied, closed viewer sees none and INSERT refused")
}

func issueRLSSameAnswer(t *testing.T, previous, current *dispatchProcess, method, path, body string, headers http.Header, volatile []string) {
	t.Helper()
	before := previous.send(t, method, path, body, headers)
	got := current.send(t, method, path, body, headers)
	after := previous.send(t, method, path, body, headers)
	issueRLSCompareBodies(t, "earlier stability "+path, after, before, volatile)
	issueRLSCompareBodies(t, path, got, before, volatile)
	t.Logf("compared every field of the earlier body: %s %s (%d/%d bytes)", method, path, len(before.body), len(got.body))
}

func issueRLSCompareBodies(t *testing.T, path string, got, want httpAnswer, volatile []string) {
	t.Helper()
	if got.status != http.StatusOK || want.status != http.StatusOK {
		t.Fatalf("%s: candidate %s; earlier %s; both must be successful 200 answers", path, got, want)
	}
	var candidate, earlier any
	if err := json.Unmarshal(got.body, &candidate); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want.body, &earlier); err != nil {
		t.Fatal(err)
	}
	differ, added := issueRLSDifferences("", candidate, earlier, volatile)
	if len(differ) != 0 {
		t.Errorf("%s: the candidate changed what the earlier executable answers: %s", path, strings.Join(differ, "; "))
	}
	if len(added) != 0 {
		t.Logf("%s: fields only the candidate answers: %s", path, strings.Join(added, ", "))
	}
}

func issueRLSDifferences(at string, candidate, earlier any, volatile []string) (differ, added []string) {
	switch want := earlier.(type) {
	case map[string]any:
		got, ok := candidate.(map[string]any)
		if !ok {
			break
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if at == "" && slices.Contains(volatile, name) {
				continue
			}
			value, held := got[name]
			if !held {
				differ = append(differ, at+"/"+name+" is gone")
				continue
			}
			inner, more := issueRLSDifferences(at+"/"+name, value, want[name], volatile)
			differ, added = append(differ, inner...), append(added, more...)
		}
		for _, name := range slices.Sorted(maps.Keys(got)) {
			if _, held := want[name]; !held {
				added = append(added, at+"/"+name)
			}
		}
		return differ, added
	case []any:
		got, ok := candidate.([]any)
		if !ok || len(got) != len(want) {
			break
		}
		for index := range want {
			inner, more := issueRLSDifferences(fmt.Sprintf("%s/%d", at, index), got[index], want[index], volatile)
			differ, added = append(differ, inner...), append(added, more...)
		}
		return differ, added
	}
	if !reflect.DeepEqual(candidate, earlier) {
		return []string{fmt.Sprintf("%s = %v, earlier %v", at, candidate, earlier)}, nil
	}
	return nil, nil
}

func issueRLSRequireDecision(t *testing.T, answer httpAnswer, project, hidden string, ordered ...string) {
	t.Helper()
	var decision struct {
		Project      string          `json:"project"`
		Unread       json.RawMessage `json:"unread"`
		HiddenInputs bool            `json:"hidden_inputs"`
		ReadSet      struct {
			Issues map[string]json.RawMessage `json:"issues"`
		} `json:"read_set"`
		Bands []struct {
			Band     string   `json:"band"`
			Returned []string `json:"returned"`
			Starting []string `json:"starting"`
		} `json:"bands"`
	}
	if err := json.Unmarshal(answer.body, &decision); err != nil || answer.status != http.StatusOK || decision.Project != project || len(decision.Unread) != 0 || decision.HiddenInputs || len(decision.Bands) != 1 || decision.Bands[0].Band != "all" || !slices.Equal(decision.Bands[0].Starting, ordered) || len(decision.Bands[0].Returned) != 0 {
		t.Fatalf("admitted rank must remain a complete decision ordered %v, not unread: %s (%v)", ordered, answer, err)
	}
	if _, leaked := decision.ReadSet.Issues[hidden]; leaked {
		t.Fatalf("admitted rank read unlisted lender %s: %s", hidden, answer)
	}
}
