package access

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGlobalProjectFactsUseTheSuppliedViewerBeyondRequestRLS(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	allProjects := []string{"OTHER", "PRIV", "PUB"}
	for _, c := range []struct {
		name     string
		ambient  store.Viewer
		supplied model.Viewer
		rows     int
		complete bool
		private  bool
		other    bool
	}{
		{"partial request", store.Viewer{Open: true, Sees: []string{"PUB"}}, model.Viewer{Sees: []string{"PUB"}}, 1, false, true, true},
		{"all ambient projects do not widen supplied viewer", store.Viewer{Open: true, Sees: allProjects}, model.Viewer{Sees: []string{"PUB"}}, 3, false, true, true},
		{"complete supplied viewer under partial request", store.Viewer{Open: true, Sees: []string{"PUB"}}, model.Viewer{Sees: allProjects}, 1, true, false, false},
		{"supplied private project", store.Viewer{Sees: []string{"PUB"}}, model.Viewer{Sees: []string{"PRIV", "PUB"}}, 1, false, false, true},
		{"closed supplied viewer under complete request", store.Viewer{Open: true, Sees: allProjects}, model.Viewer{}, 3, false, true, true},
		{"closed request with complete supplied viewer", store.Viewer{}, model.Viewer{Sees: allProjects}, 0, true, false, false},
		{"server supplied viewer under closed request", store.Viewer{}, *model.ServerViewer, 0, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := store.WithViewer(t.Context(), c.ambient)
			tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var role string
			var count int
			var complete, private, other, public, missing, nullKey bool
			statement := `with projects as (select 'PRIV'::text as key, 'public'::text as visibility)
				select current_user::text, (select count(*) from public.projects), ` + EveryProjectClause("$1") + `, ` +
				HiddenPrivateProjectClause("'PRIV'", "$1") + `, ` + HiddenPrivateProjectClause("'OTHER'", "$1") + `, ` +
				HiddenPrivateProjectClause("'PUB'", "$1") + `, ` + HiddenPrivateProjectClause("'MISSING'", "$1") + `, ` +
				HiddenPrivateProjectClause("null::text", "$1")
			if err := tx.QueryRow(ctx, statement, VisibilityArgument(c.supplied)).Scan(&role, &count, &complete, &private, &other, &public, &missing, &nullKey); err != nil {
				t.Fatal(err)
			}
			if role != store.RequestRole || count != c.rows || complete != c.complete || private != c.private || other != c.other || public || missing || nullKey {
				t.Fatalf("role=%q rows=%d complete=%t private=%t other=%t public=%t missing=%t null=%t; want dispatch_app rows=%d complete=%t private=%t other=%t and no other hidden project", role, count, complete, private, other, public, missing, nullKey, c.rows, c.complete, c.private, c.other)
			}
		})
	}
}

func TestTheInlineViewerUnderRequestRLSIsTheResolvedViewer(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	compare := func(t *testing.T, actor model.Actor) model.Viewer {
		t.Helper()
		want, err := Resolve(t.Context(), database.Pool, actor)
		if err != nil {
			t.Fatal(err)
		}
		credential, err := CredentialArgument(actor)
		if err != nil {
			t.Fatal(err)
		}
		ctx := store.WithViewer(t.Context(), store.Viewer{
			Sees: want.Sees, EveryProject: want.EveryProject, Person: want.Person, Session: want.Session,
			HeldTo: want.HeldTo, Open: want.Open,
		})
		var role, inline string
		var same bool
		if err := requests.Pool.QueryRow(ctx, `select current_user::text, viewer.arg::text, viewer.arg = $2::jsonb
			from (select `+ResolveArgumentSQL("$1")+` as arg) viewer`, credential, VisibilityArgument(want)).Scan(&role, &inline, &same); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || !same {
			t.Errorf("inline viewer as %s = %s, want %s", role, inline, VisibilityArgument(want))
		}
		return want
	}
	for _, caller := range seededCallers() {
		t.Run(caller.name, func(t *testing.T) { compare(t, caller.actor) })
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public'`); err != nil {
		t.Fatal(err)
	}
	for _, caller := range seededCallers() {
		t.Run("every project public/"+caller.name, func(t *testing.T) {
			if viewer := compare(t, caller.actor); viewer.AnyPrivate {
				t.Errorf("a deployment of public projects resolves as holding a private one: %+v", viewer)
			}
		})
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Sees: []string{"PUB"}})
	tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	readPrivate := func(q store.Queryer) bool {
		t.Helper()
		var private bool
		if err := q.QueryRow(ctx, `select public.dispatch_any_project_private()`).Scan(&private); err != nil {
			t.Fatal(err)
		}
		return private
	}
	if readPrivate(tx) {
		t.Fatal("the public deployment was private before the concurrent change")
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
		t.Fatal(err)
	}
	if readPrivate(tx) {
		t.Fatal("the fixed snapshot observed a later privacy change")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !readPrivate(requests.Pool) {
		t.Fatal("a fresh statement missed the committed private project")
	}
	var requestExecutes, limitedExecutes, publicExecutes bool
	if err := database.Pool.QueryRow(t.Context(), `select
		has_function_privilege('dispatch_app', 'public.dispatch_any_project_private()', 'EXECUTE'),
		has_function_privilege('dispatch_row_limited', 'public.dispatch_any_project_private()', 'EXECUTE'),
		exists (select from pg_proc p cross join lateral aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) acl
			where p.oid = 'public.dispatch_any_project_private()'::regprocedure and acl.grantee = 0 and acl.privilege_type = 'EXECUTE')`).
		Scan(&requestExecutes, &limitedExecutes, &publicExecutes); err != nil {
		t.Fatal(err)
	}
	if !requestExecutes || limitedExecutes || publicExecutes {
		t.Fatalf("privacy fact EXECUTE request=%t limited=%t public=%t; want true false false", requestExecutes, limitedExecutes, publicExecutes)
	}
}

func TestGlobalProjectFactsReadPresentProjectsAtAnAsOfCut(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `update projects set created_at = '2026-01-01';
		insert into projects (key, name, default_assignee, visibility, created_at)
		values ('LATER', 'After the cut', 'olga@example.com', 'private', '2026-03-01')`); err != nil {
		t.Fatal(err)
	}
	cut, err := asof.ParseCut("2026-02-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	atCut := store.WithViewer(asof.WithCut(ctx, cut), store.Viewer{Open: true, Sees: []string{"PUB"}})
	tx, err := requests.Pool.BeginTx(atCut, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(atCut)
	var role string
	var visible []string
	var complete, hiddenLater, hiddenPrivate bool
	statement := `select current_user::text, coalesce((select array_agg(key order by key) from projects), '{}'::text[]), ` +
		EveryProjectClause("$1") + `, ` + HiddenPrivateProjectClause("'LATER'", "$1") + `, ` + HiddenPrivateProjectClause("'PRIV'", "$1")
	if err := tx.QueryRow(atCut, statement, VisibilityArgument(model.Viewer{Sees: []string{"OTHER", "PRIV", "PUB"}})).Scan(&role, &visible, &complete, &hiddenLater, &hiddenPrivate); err != nil {
		t.Fatal(err)
	}
	if role != store.RequestRole || !slices.Equal(visible, []string{"PUB"}) || complete || !hiddenLater || hiddenPrivate {
		t.Fatalf("as-of request: role=%q visible=%v complete=%t later-hidden=%t private-hidden=%t; want dispatch_app, PUB, false, true, false", role, visible, complete, hiddenLater, hiddenPrivate)
	}
	if err := tx.QueryRow(atCut, `select `+HiddenPrivateProjectClause("'PRIV'", "$1"),
		VisibilityArgument(model.Viewer{Sees: []string{"PUB"}})).Scan(&hiddenPrivate); err != nil {
		t.Fatal(err)
	}
	if !hiddenPrivate {
		t.Fatal("as-of project privacy ignored the present private project")
	}
	var projectedCount int
	var laterExists bool
	if err := tx.QueryRow(atCut, `select (select count(*) from projects), exists (select 1 from public.projects where key = 'LATER')`).Scan(&projectedCount, &laterExists); err != nil {
		t.Fatal(err)
	}
	if projectedCount != 1 || laterExists {
		t.Fatalf("ordinary as-of request reads escaped RLS: count=%d later=%t", projectedCount, laterExists)
	}
}

func TestGlobalProjectFactsKeepTheRequestSnapshotAndFunctionPrivileges(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Sees: []string{"PUB"}})
	tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	viewer := VisibilityArgument(model.Viewer{Sees: []string{"OTHER", "PRIV", "PUB"}})
	read := func(q store.Queryer) (bool, bool) {
		t.Helper()
		var complete, hidden bool
		if err := q.QueryRow(ctx, `select `+EveryProjectClause("$1")+`, `+HiddenPrivateProjectClause("'NEWER'", "$1"), viewer).Scan(&complete, &hidden); err != nil {
			t.Fatal(err)
		}
		return complete, hidden
	}
	if complete, hidden := read(tx); !complete || hidden {
		t.Fatalf("before concurrent project: complete=%t hidden=%t", complete, hidden)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility)
		values ('NEWER', 'After snapshot', 'olga@example.com', 'private')`); err != nil {
		t.Fatal(err)
	}
	if complete, hidden := read(tx); !complete || hidden {
		t.Fatalf("fixed snapshot observed a later project: complete=%t hidden=%t", complete, hidden)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if complete, hidden := read(requests.Pool); complete || !hidden {
		t.Fatalf("fresh statement missed committed project: complete=%t hidden=%t", complete, hidden)
	}
	var requestExecutes, limitedExecutes, publicExecutes bool
	if err := database.Pool.QueryRow(t.Context(), `select
		has_function_privilege('dispatch_app', 'public.dispatch_project_hidden_private(text,text[])', 'EXECUTE'),
		has_function_privilege('dispatch_row_limited', 'public.dispatch_project_hidden_private(text,text[])', 'EXECUTE'),
		exists (select 1 from pg_proc p cross join lateral aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) acl
			where p.oid = 'public.dispatch_project_hidden_private(text,text[])'::regprocedure and acl.grantee = 0 and acl.privilege_type = 'EXECUTE')`).Scan(&requestExecutes, &limitedExecutes, &publicExecutes); err != nil {
		t.Fatal(err)
	}
	if !requestExecutes || limitedExecutes || publicExecutes {
		t.Fatalf("helper EXECUTE request=%t limited=%t public=%t; want true false false", requestExecutes, limitedExecutes, publicExecutes)
	}
}

func TestTheResolvingReadAnswersWhetherTheCallerSeesEveryProject(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('PUB', 'person', 'bob@other.example', '{"kind":"user","id":"olga@example.com"}')`); err != nil {
		t.Fatal(err)
	}
	service := func(projects ...string) model.Actor {
		return model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: projects}}
	}
	type fact struct {
		Sees         []string `json:"sees"`
		EveryProject bool     `json:"every_project"`
	}
	type caller struct {
		name  string
		actor model.Actor
		want  bool
	}
	check := func(state string, callers ...caller) {
		t.Helper()
		for _, c := range callers {
			t.Run(state+"/"+c.name, func(t *testing.T) {
				viewer, err := Resolve(ctx, database.Pool, c.actor)
				if err != nil {
					t.Fatal(err)
				}
				credential, err := CredentialArgument(c.actor)
				if err != nil {
					t.Fatal(err)
				}
				var inline []byte
				var covers bool
				if err := database.Pool.QueryRow(ctx, `select `+ResolveArgumentSQL("$1")+`,
					not exists (select from projects p where p.key <> all($2::text[]))`, credential, viewer.Sees).Scan(&inline, &covers); err != nil {
					t.Fatal(err)
				}
				if covers != c.want {
					t.Fatalf("fixture: %v holds every project = %t, want %t", viewer.Sees, covers, c.want)
				}
				for form, argument := range map[string][]byte{"Resolve": VisibilityArgument(viewer), "ResolveArgumentSQL": inline} {
					var got fact
					if err := json.Unmarshal(argument, &got); err != nil {
						t.Fatal(err)
					}
					if got.EveryProject != c.want || !slices.Equal(got.Sees, viewer.Sees) || slices.Contains(got.Sees, "*") {
						t.Errorf("%s answers %s, want every_project %t beside the real projects %v", form, argument, c.want, viewer.Sees)
					}
				}
			})
		}
	}
	check("private",
		caller{"a limited member of every project", cookie(bob), true},
		caller{"an owner of every project", cookie(olga), true},
		caller{"a token listing each private project", service("OTHER", "PRIV"), true},
		caller{"a full member who misses one", cookie(carol), false},
		caller{"a limited member's narrower token", personalToken(bob, "OTHER", "PRIV"), false},
		caller{"a token listing the reserved key", service("*"), false},
		caller{"a limited member's token listing the reserved key", personalToken(bob, "*"), false},
		caller{"a token held to the reserved key", model.Actor{Project: new("*"), Credential: &model.Credential{Projects: []string{"*"}}}, false},
	)
	recorded := func(login string) bool {
		t.Helper()
		viewer, err := RecordedViewer(ctx, database.Pool, model.Actor{Kind: "user", ID: login})
		if err != nil {
			t.Fatal(err)
		}
		var got fact
		if err := json.Unmarshal(VisibilityArgument(viewer), &got); err != nil {
			t.Fatal(err)
		}
		return got.EveryProject
	}
	if owner, outsider := recorded(olga), recorded(carol); !owner || outsider {
		t.Errorf("recorded authors see every project: olga %t, carol %t; want true and false", owner, outsider)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatal(err)
	}
	check("public",
		caller{"a full member", cookie(alice), true},
		caller{"a credential of no person", service(), true},
		caller{"a limited member's narrower token", personalToken(bob, "OTHER"), false},
	)
}

func TestAReservedKeyInTheProjectListGivesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, c := range []struct {
		name   string
		viewer model.Viewer
		want   []string
	}{
		{"named in the list", model.Viewer{Sees: []string{"*", "PUB"}}, []string{"PUB"}},
		{"given by the resolving read", model.Viewer{Sees: []string{"PUB"}, EveryProject: true}, []string{"*", "PUB"}},
		{"no projects", model.Viewer{}, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			if err := database.Pool.QueryRow(t.Context(), `select `+ViewerProjects("$1"), VisibilityArgument(c.viewer)).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("ViewerProjects = %v, want %v", got, c.want)
			}
		})
	}
}
