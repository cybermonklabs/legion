package access

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

const (
	alice  = "alice@example.com"
	bob    = "bob@other.example"
	carol  = "carol@example.com"
	dave   = "dave@example.com"
	olga   = "olga@example.com"
	newbie = "newbie@example.com"
)

func seedAccess(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into people (email, member_kind) values
			('alice@example.com', 'full'), ('bob@other.example', 'restricted'), ('carol@example.com', 'full'),
			('dave@example.com', 'full'), ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'olga@example.com', 'public'),
			('PRIV', 'Private', 'olga@example.com', 'private'),
			('OTHER', 'Other', 'olga@example.com', 'private');
		insert into access_groups (name, owner) values ('crew', 'olga@example.com');
		insert into access_group_members (group_name, person) values ('crew', 'bob@other.example'), ('crew', 'dave@example.com');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'bob@other.example', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('OTHER', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed access: %v", err)
	}
	return database
}

func inTx(t *testing.T, database *store.Store, write func(tx pgx.Tx) error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return nil
}

type seededCaller struct {
	name  string
	actor model.Actor
	want  model.Viewer
}

func cookie(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: &model.Credential{Scopes: model.Scopes}}
}

func personalToken(login string, projects ...string) model.Actor {
	return model.Actor{Kind: "session", Owner: new(login), Credential: &model.Credential{Scopes: model.Scopes, TokenID: "token-of-" + login, Projects: projects}}
}

func seededCallers() []seededCaller {
	return []seededCaller{
		{"alice", cookie(alice), model.Viewer{Person: alice, Open: true, Sees: []string{"PUB"}, AnyPrivate: true}},
		{"bob", cookie(bob), model.Viewer{Person: bob, Restricted: true, Sees: []string{"OTHER", "PRIV"}, AnyPrivate: true}},
		{"carol", cookie(carol), model.Viewer{Person: carol, Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true}},
		{"carol's command bar run at her sign-in", commandBarRun(func(a *model.Actor) { a.ID = carol }), model.Viewer{Person: carol, Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true}},
		{"dave", cookie(dave), model.Viewer{Person: dave, Open: true, Sees: []string{"OTHER", "PUB"}, AnyPrivate: true}},
		{"carol's token naming PRIV", personalToken(carol, "PRIV"), model.Viewer{Person: carol, Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true, Lists: []string{"PRIV"}}},
		{"alice's token naming PRIV", personalToken(alice, "PRIV"), model.Viewer{Person: alice, Open: true, Sees: []string{"PUB"}, AnyPrivate: true, Lists: []string{"PRIV"}}},
		{"bob's token naming PRIV", personalToken(bob, "PRIV"), model.Viewer{Person: bob, Restricted: true, Sees: []string{"PRIV"}, AnyPrivate: true, Lists: []string{"PRIV"}, HeldTo: "PRIV"}},
		{"carol's token naming no project", personalToken(carol), model.Viewer{Person: carol, Open: true, Sees: []string{"PUB"}, AnyPrivate: true}},
		{"the shared agent token", model.Actor{Credential: &model.Credential{}}, model.Viewer{Open: true, Sees: []string{"PUB"}, AnyPrivate: true}},
		{"a service-account token naming PRIV", model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: []string{"PRIV"}}},
			model.Viewer{Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true, Lists: []string{"PRIV"}}},
		{"a broker token of a person with no people row", model.Actor{Kind: "session", ID: "ses_newbie", Owner: new(newbie), Credential: &model.Credential{Scopes: model.Scopes, Session: "ses_newbie"}},
			model.Viewer{Person: newbie, Session: "ses_newbie", Open: true, Sees: []string{"PUB"}, AnyPrivate: true}},
		{"alice's token naming no project", personalToken(alice), model.Viewer{Person: alice, Open: true, Sees: []string{"PUB"}, AnyPrivate: true}},
		{"alice's token naming PRIV and OTHER", personalToken(alice, "PRIV", "OTHER"), model.Viewer{Person: alice, Open: true, Sees: []string{"PUB"}, AnyPrivate: true, Lists: []string{"PRIV", "OTHER"}}},
		{"carol's token naming OTHER and PRIV", personalToken(carol, "OTHER", "PRIV"), model.Viewer{Person: carol, Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true, Lists: []string{"OTHER", "PRIV"}}},
		{"dave's token naming no project", personalToken(dave), model.Viewer{Person: dave, Open: true, Sees: []string{"PUB"}, AnyPrivate: true}},
		{"dave's token naming OTHER", personalToken(dave, "OTHER"), model.Viewer{Person: dave, Open: true, Sees: []string{"OTHER", "PUB"}, AnyPrivate: true, Lists: []string{"OTHER"}}},
		{"dave's token naming PRIV and OTHER", personalToken(dave, "PRIV", "OTHER"), model.Viewer{Person: dave, Open: true, Sees: []string{"OTHER", "PUB"}, AnyPrivate: true, Lists: []string{"PRIV", "OTHER"}}},
		{"bob's token naming no project", personalToken(bob), model.Viewer{Person: bob, Restricted: true, Sees: []string{}, AnyPrivate: true}},
		{"bob's token naming OTHER", personalToken(bob, "OTHER"), model.Viewer{Person: bob, Restricted: true, Sees: []string{"OTHER"}, AnyPrivate: true, Lists: []string{"OTHER"}, HeldTo: "OTHER"}},
		{"bob's token naming PUB", personalToken(bob, "PUB"), model.Viewer{Person: bob, Restricted: true, Sees: []string{}, AnyPrivate: true, Lists: []string{"PUB"}, HeldTo: "PUB"}},
		{"bob's token naming PRIV and OTHER", personalToken(bob, "PRIV", "OTHER"), model.Viewer{Person: bob, Restricted: true, Sees: []string{"OTHER", "PRIV"}, AnyPrivate: true, Lists: []string{"PRIV", "OTHER"}}},
		{"bob's token naming OTHER and PRIV", personalToken(bob, "OTHER", "PRIV"), model.Viewer{Person: bob, Restricted: true, Sees: []string{"OTHER", "PRIV"}, AnyPrivate: true, Lists: []string{"OTHER", "PRIV"}}},
		{"a service-account token naming PRIV and OTHER", model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: []string{"PRIV", "OTHER"}}},
			model.Viewer{Open: true, Sees: []string{"OTHER", "PRIV", "PUB"}, AnyPrivate: true, Lists: []string{"PRIV", "OTHER"}}},
		{"a token fixed to PRIV", model.Actor{Project: new("PRIV"), Credential: &model.Credential{Projects: []string{"PRIV"}}},
			model.Viewer{Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true, Lists: []string{"PRIV"}, HeldTo: "PRIV"}},
	}
}

func TestTheRuleOverTheSeededCallers(t *testing.T) {
	database := seedAccess(t)
	inline := "select " + ResolveArgumentSQL("$1") + " = $2::jsonb"
	for _, caller := range seededCallers() {
		t.Run(caller.name, func(t *testing.T) {
			got, err := Resolve(context.Background(), database.Pool, caller.actor)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if !viewersEqual(got, caller.want) {
				t.Errorf("Resolve = %+v, want %+v", got, caller.want)
			}
			credential, err := CredentialArgument(caller.actor)
			if err != nil {
				t.Fatalf("bind credential: %v", err)
			}
			var same bool
			if err := database.Pool.QueryRow(context.Background(), inline, credential, VisibilityArgument(caller.want)).Scan(&same); err != nil || !same {
				t.Errorf("inline visibility matches the expected viewer: %t (error %v)", same, err)
			}
		})
	}
}

func TestAVisibilityArgumentReadsBackAsItsViewer(t *testing.T) {
	t.Parallel()
	for _, caller := range append(seededCallers(), seededCaller{name: "server", want: *model.ServerViewer}) {
		got, err := ArgumentViewer(VisibilityArgument(caller.want))
		if err == nil {
			got.HeldTo = HeldTo(caller.actor, got.Restricted)
		}
		if err != nil || !viewersEqual(got, caller.want) {
			t.Errorf("%s: read the visibility argument: %+v, %v, want %+v", caller.name, got, err, caller.want)
		}
	}
}

type countingQuerier struct {
	store.Queryer
	reads int
}

func (q *countingQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.reads++
	return q.Queryer.QueryRow(ctx, sql, args...)
}

func (q *countingQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.reads++
	return q.Queryer.Query(ctx, sql, args...)
}

func TestResolveRefusesARecordedActor(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	refused := []seededCaller{{name: "carol's token as actingPerson answers its person", actor: model.Actor{
		Kind: "user", ID: carol, Act: &model.ActorAct{TokenID: "token-of-" + carol, Scopes: model.Scopes},
	}}}
	for _, caller := range seededCallers() {
		refused = append(refused, seededCaller{name: caller.name + ", as a write records it", actor: caller.actor.Recorded()})
	}
	for _, caller := range refused {
		q := &countingQuerier{Queryer: database.Pool}
		if got, err := Resolve(ctx, q, caller.actor); !errors.Is(err, ErrUnresolvedActor) || q.reads != 0 {
			t.Errorf("%s: Resolve = %+v, %v after %d reads, want ErrUnresolvedActor and no read", caller.name, got, err, q.reads)
		}
	}
	for _, caller := range seededCallers() {
		if got, err := Resolve(ctx, database.Pool, caller.actor); err != nil || !viewersEqual(got, caller.want) {
			t.Errorf("%s: Resolve = %+v, %v, want %+v", caller.name, got, err, caller.want)
		}
	}
}

func TestCredentialSeesAgreesWithTheSQLRule(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	private := map[string]bool{"PUB": false, "PRIV": true, "OTHER": true}
	for _, caller := range seededCallers() {
		viewer, err := Resolve(ctx, database.Pool, caller.actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", caller.name, err)
		}
		credential := callerCredential{browser: !readsAsAgent(caller.actor)}
		if caller.actor.Credential != nil {
			credential.Listed = caller.actor.Credential.Projects
		}
		if viewer.Person != "" {
			credential.person = true
			person, err := Resolve(ctx, database.Pool, cookie(viewer.Person))
			if err != nil {
				t.Fatalf("%s: Resolve its person: %v", caller.name, err)
			}
			if caller.actor.Credential != nil && caller.actor.Credential.Session != "" {
				person = viewer
			}
			credential.personSees = person.Sees
			credential.Restricted = person.Restricted
		}
		for project, isPrivate := range private {
			got, sql := credential.Sees(project, isPrivate), slices.Contains(viewer.Sees, project)
			if got != sql {
				t.Errorf("%s: Credential.Sees(%s) = %t, the SQL rule answers %t", caller.name, project, got, sql)
			}
			if want := slices.Contains(caller.want.Sees, project); got != want {
				t.Errorf("%s: Credential.Sees(%s) = %t, the rule says %t", caller.name, project, got, want)
			}
		}
	}
}

func TestAProjectBeingMadePrivateCountsAsPrivate(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('alice@example.com', 'full');
		insert into projects (key, name, default_assignee) values ('ONE', 'One', 'alice@example.com'), ('TWO', 'Two', 'alice@example.com')`); err != nil {
		t.Fatalf("seed two public projects: %v", err)
	}
	credential, err := CredentialArgument(cookie(alice))
	if err != nil {
		t.Fatal(err)
	}
	require := func(when string, private bool) {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, cookie(alice))
		if err != nil {
			t.Fatalf("%s: Resolve: %v", when, err)
		}
		var argument bool
		if err := database.Pool.QueryRow(ctx, `select (`+ResolveArgumentSQL("$1")+`->>'private')::boolean`, credential).Scan(&argument); err != nil {
			t.Fatalf("%s: ResolveArgumentSQL: %v", when, err)
		}
		if viewer.AnyPrivate != private || argument != private {
			t.Errorf("%s: Resolve and ResolveArgumentSQL answer %t and %t, want %t", when, viewer.AnyPrivate, argument, private)
		}
	}
	require("with no preparation", false)
	for _, step := range []struct {
		project, state string
		revision       int
		private        bool
	}{
		{"ONE", "preparing", 1, true},
		{"TWO", "cancelled", 1, true},
		{"ONE", "cancelled", 2, false},
		{"TWO", "committed", 2, true},
	} {
		if _, err := database.Pool.Exec(ctx, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ($1, $2, $3, $4, now())`,
			step.project, step.revision, step.state, alice); err != nil {
			t.Fatalf("record %s revision %d: %v", step.project, step.revision, err)
		}
		require(fmt.Sprintf("once %s revision %d is %s", step.project, step.revision, step.state), step.private)
	}
}

func TestALimitedMemberIsAdmittedThroughAGroup(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, test := range []struct {
		person string
		sees   bool
	}{{bob, true}, {dave, true}, {alice, false}} {
		viewer, err := Resolve(ctx, database.Pool, cookie(test.person))
		if err != nil {
			t.Fatalf("Resolve(%s): %v", test.person, err)
		}
		if got := slices.Contains(viewer.Sees, "OTHER"); got != test.sees {
			t.Errorf("%s sees OTHER = %t, want %t: OTHER lists only the group crew, and %s is a member of it", test.person, got, test.sees, test.person)
		}
		var listed bool
		if err := database.Pool.QueryRow(ctx, `select `+accessrule.PersonSeesProjectSQL("$1", "(select member_kind from people where email = $1)", "p")+` from projects p where p.key = 'OTHER'`,
			test.person).Scan(&listed); err != nil {
			t.Fatalf("PersonSeesProjectSQL(%s): %v", test.person, err)
		}
		if listed != test.sees {
			t.Errorf("PersonSeesProjectSQL(%s, OTHER) = %t, want %t", test.person, listed, test.sees)
		}
		answer, err := Answer(ctx, database.Pool, "OTHER", test.person)
		if err != nil || answer.Visible != test.sees {
			t.Errorf("Answer(%s, OTHER) = %+v, %v, want visible %t", test.person, answer, err, test.sees)
		}
	}
}

func TestEverySQLFragmentStartsWithTheMarker(t *testing.T) {
	for name, fragment := range map[string]string{
		"PersonSeesProjectSQL":       accessrule.PersonSeesProjectSQL("$1", "$2", "p"),
		"VisibleProjectsSQL":         VisibleProjectsSQL,
		"ProjectClause":              ProjectClause("p.key", "$1"),
		"EveryProjectClause":         EveryProjectClause("$1"),
		"OpenClause":                 OpenClause("$1"),
		"IssueProjectClause":         IssueProjectClause("i.key", "$1"),
		"ItemOwnerClause":            ItemOwnerClause("c.issue_key", "c.artifact_id", "$1"),
		"OwnedRowClause":             OwnedRowClause("p.key", "a.session_id", "$1"),
		"ConversationFilePostClause": ConversationFilePostClause("p.key", "a.session_id", "$1"),
		"ItemClause":                 ItemClause("c", "$1"),
		"MessageClause":              MessageClause("m", "$1"),
		"PersonClause":               PersonClause("u.email", "$1"),
		"SessionClause":              SessionClause("s.id", "$1"),
		"SessionContentClause":       SessionContentClause("s.id", "$1"),
		"RoleClause":                 RoleClause("r.id", "$1"),
		"RoleProjectClause":          RoleProjectClause("p.key", "$1"),
		"HiddenPrivateProjectClause": HiddenPrivateProjectClause("p.key", "$1"),
		"PartyClause":                PartyClause("n.parties", "$1"),
	} {
		if !strings.HasPrefix(fragment, Marker+name+" */") {
			t.Errorf("%s = %q, want it to start with %q", name, fragment[:min(len(fragment), 60)], Marker+name+" */")
		}
	}
}

func TestConversationFilePostClause(t *testing.T) {
	database := seedAccess(t)
	for _, tc := range []struct {
		name    string
		project any
		session any
		want    bool
	}{
		{"visible project without a file", "PUB", nil, true},
		{"hidden project even with a session", "PRIV", "unregistered", false},
		{"conversation file without session ownership", nil, "unregistered", true},
		{"neither a project nor a file", nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const viewer = `{"sees":["PUB"],"private":true}`
			var got bool
			query := `select ` + ConversationFilePostClause("project", "session", "$1") +
				` from (values ($2::text, $3::text)) as owner(project, session)`
			err := database.Pool.QueryRow(t.Context(), query, viewer, tc.project, tc.session).Scan(&got)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("visible = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestEveryProjectClauseReadsPresentProjects(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	var keys []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(key order by key) from public.projects`).Scan(&keys); err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if len(keys) < 2 {
		t.Fatalf("seed has %d projects, want at least two", len(keys))
	}
	for _, tc := range []struct {
		name   string
		viewer model.Viewer
		want   bool
	}{
		{"all projects", model.Viewer{Sees: keys}, true},
		{"one project missing", model.Viewer{Sees: keys[:len(keys)-1]}, false},
		{"no projects", model.Viewer{}, false},
		{"server", *model.ServerViewer, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got bool
			sql := `with projects as (select 'not-a-present-project'::text as key) select ` + EveryProjectClause("$1")
			if err := database.Pool.QueryRow(ctx, sql, viewerArg(t, tc.viewer)).Scan(&got); err != nil {
				t.Fatalf("query: %v", err)
			}
			if got != tc.want {
				t.Errorf("EveryProjectClause = %v, want %v", got, tc.want)
			}
		})
	}
	var placeholder string
	var all bool
	if err := database.Pool.QueryRow(ctx, `select $1::text, `+EveryProjectClause("$2"),
		"first", viewerArg(t, model.Viewer{Sees: keys})).Scan(&placeholder, &all); err != nil {
		t.Fatalf("query with viewer at $2: %v", err)
	}
	if placeholder != "first" || !all {
		t.Errorf("viewer at $2: got %q, %v; want first, true", placeholder, all)
	}
}

func viewerArg(t *testing.T, viewer model.Viewer) []byte {
	t.Helper()
	return VisibilityArgument(viewer)
}

const (
	byAlice         = "alice"
	byBob           = "bob"
	byBobPriv       = "bob's token naming PRIV"
	byCarol         = "carol"
	byCarolPriv     = "carol's token naming PRIV"
	byCarolUnlisted = "carol's token naming no project"
	byShared        = "the shared agent token"
)

func passes(callers ...string) map[string]bool {
	answers := map[string]bool{}
	for _, caller := range callers {
		answers[caller] = true
	}
	return answers
}

func TestTheClausesOverTheSeededCallers(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('ses_priv', 'PRIV'), ('ses_pub', 'PUB'), ('ses_both', 'PUB'), ('ses_both', 'PRIV'),
			('ses_priv_other', 'PRIV'), ('ses_priv_other', 'OTHER'), ('ses_pub_carol', 'PUB');
		insert into session_owners (session_id, login) values ('ses_pub', 'alice@example.com'), ('ses_priv', 'bob@other.example'),
			('ses_pub_carol', 'carol@example.com');
		insert into route_roster (answered, sessions, sent_at, expires_at) values (true,
			'[{"session_id":"ses_new_priv","projects":["PRIV"]},{"session_id":"ses_new_pub","projects":["PUB"]},{"session_id":"ses_new_mixed","projects":["PRIV","PUB"]},{"session_id":"ses_new_empty","projects":[]},{"session_id":"ses_new_none"},{"session_id":"ses_priv","projects":["PRIV"]}]',
			now(), now() + interval '1 hour');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('role', 'priv-architect', 'held_by', 'session', 'ses_priv', now(), '{}', 0),
			('role', 'pub-architect', 'held_by', 'session', 'ses_priv', now() - interval '1 hour', '{}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('role', 'pub-architect', 'held_by', 'session', 'ses_priv', now(), '{}', 0, false);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('role', 'pub-architect', 'held_by', 'session', 'ses_pub', now(), '{}', 0),
			('role', 'legion-priv-planner', 'held_by', 'session', 'ses_pub', now(), '{}', 0),
			('role', 'mixed-architect', 'held_by', 'session', 'ses_priv', now(), '{}', 0),
			('role', 'mixed-architect', 'held_by', 'session', 'ses_pub', now(), '{}', 0);
	`); err != nil {
		t.Fatalf("seed sessions and roles: %v", err)
	}
	callers := map[string]model.Actor{}
	for _, caller := range seededCallers() {
		switch caller.name {
		case byAlice, byBob, byBobPriv, byCarol, byCarolPriv, byCarolUnlisted, byShared:
			callers[caller.name] = caller.actor
		}
	}
	if len(callers) != 7 {
		t.Fatalf("seededCallers names %d of the seven callers this test reads: %v", len(callers), slices.Collect(maps.Keys(callers)))
	}
	everyone := passes(byAlice, byBob, byBobPriv, byCarol, byCarolPriv, byCarolUnlisted, byShared)
	openAnd := func(callers ...string) map[string]bool {
		return passes(append([]string{byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared}, callers...)...)
	}
	type probe struct {
		name, sql    string
		arg          any
		want, public map[string]bool
	}
	probes := []probe{
		{"ProjectClause PRIV", ProjectClause("$2", "$1"), "PRIV", passes(byBob, byBobPriv, byCarol, byCarolPriv), nil},
		{"ProjectClause PUB", ProjectClause("$2", "$1"), "PUB", passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), nil},
		{"PersonClause carol", PersonClause("$2", "$1"), carol, everyone, nil},
		{"PersonClause alice", PersonClause("$2", "$1"), alice, passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), nil},
		{"PersonClause bob himself", PersonClause("$2", "$1"), bob, everyone, nil},
		{"SessionClause ses_priv", SessionClause("$2", "$1"), "ses_priv", passes(byBob, byBobPriv, byCarol, byCarolPriv), openAnd(byBob, byBobPriv)},
		{"SessionClause ses_pub", SessionClause("$2", "$1"), "ses_pub", passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), openAnd()},
		{"SessionClause ses_both", SessionClause("$2", "$1"), "ses_both", passes(byBob, byBobPriv, byCarol, byCarolPriv), openAnd(byBob, byBobPriv)},
		{"SessionClause ses_priv_other", SessionClause("$2", "$1"), "ses_priv_other", passes(byBob), openAnd(byBob, byBobPriv)},
		{"SessionClause ses_new_priv", SessionClause("$2", "$1"), "ses_new_priv", passes(byBob, byBobPriv, byCarol, byCarolPriv), openAnd()},
		{"SessionClause ses_new_pub", SessionClause("$2", "$1"), "ses_new_pub", passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), openAnd()},
		{"SessionClause ses_new_mixed", SessionClause("$2", "$1"), "ses_new_mixed", passes(byCarol, byCarolPriv), openAnd()},
		{"SessionClause ses_new_empty", SessionClause("$2", "$1"), "ses_new_empty", passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), openAnd()},
		{"SessionClause ses_new_none", SessionClause("$2", "$1"), "ses_new_none", passes(), openAnd()},
		{"SessionClause ses_neither", SessionClause("$2", "$1"), "ses_neither", passes(), openAnd()},
		{"RoleClause priv-architect", RoleClause("$2", "$1"), "priv-architect", passes(byBob, byBobPriv, byCarol, byCarolPriv), openAnd(byBob, byBobPriv)},
		{"RoleClause pub-architect", RoleClause("$2", "$1"), "pub-architect", passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), openAnd()},
		{"RoleClause legion-priv-architect", RoleClause("$2", "$1"), "legion-priv-architect", passes(byCarol, byCarolPriv), openAnd()},
		{"RoleClause legion-priv-planner", RoleClause("$2", "$1"), "legion-priv-planner", passes(byCarol, byCarolPriv), openAnd()},
		{"RoleClause legion-pub-architect", RoleClause("$2", "$1"), "legion-pub-architect", passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), openAnd()},
		{"RoleClause mixed-architect", RoleClause("$2", "$1"), "mixed-architect", everyone, openAnd(byBob, byBobPriv)},
		{"PartyClause bob and ses_pub", PartyClause("$2", "$1"), []string{"person:" + bob, "session:ses_pub"}, passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), openAnd()},
		{"PartyClause bob and ses_priv", PartyClause("$2", "$1"), []string{"person:" + bob, "session:ses_priv"}, passes(byBob, byBobPriv, byCarol, byCarolPriv), openAnd(byBob, byBobPriv)},
		{"PartyClause carol and ses_priv", PartyClause("$2", "$1"), []string{"person:" + carol, "session:ses_priv"}, passes(byCarol, byCarolPriv), openAnd()},
		{"SessionClause ses_pub_carol", SessionClause("$2", "$1"), "ses_pub_carol", passes(byAlice, byCarol, byCarolPriv, byCarolUnlisted, byShared), openAnd()},
		{"PartyClause carol and ses_pub_carol", PartyClause("$2", "$1"), []string{"person:" + carol, "session:ses_pub_carol"}, passes(byCarol, byCarolPriv), openAnd()},
		{"PartyClause alice and ses_pub_carol", PartyClause("$2", "$1"), []string{"person:" + alice, "session:ses_pub_carol"}, passes(byCarol, byCarolPriv), openAnd()},
		{"PartyClause of no stated parties", PartyClause("$2::text[]", "$1"), []string(nil), passes(), openAnd()},
		{"PartyClause of an empty list of parties", PartyClause("$2::text[]", "$1"), []string{}, passes(), openAnd()},
		{"PartyClause of a direct message whose node Dispatch does not hold", PartyClause(MessagePartiesSQL("$2::text"), "$1"),
			"00000000-0000-4000-8000-0000000000d1", passes(), openAnd()},
	}
	read := func(who string, viewer model.Viewer, p probe) bool {
		t.Helper()
		var got bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(`+p.sql+`, false)`, viewerArg(t, viewer), p.arg).Scan(&got); err != nil {
			t.Fatalf("%s for %s: %v", p.name, who, err)
		}
		return got
	}
	resolve := func(name string) model.Viewer {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, callers[name])
		if err != nil {
			t.Fatalf("%s: Resolve: %v", name, err)
		}
		return viewer
	}
	for name := range callers {
		viewer := resolve(name)
		for _, p := range probes {
			if got := read(name, viewer, p); got != p.want[name] {
				t.Errorf("%s for %s = %t, want %t", p.name, name, got, p.want[name])
			}
		}
	}
	for _, p := range probes {
		if !read("the server", *model.ServerViewer, p) {
			t.Errorf("%s for the server's own viewer = false, want true", p.name)
		}
	}

	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	for name := range callers {
		viewer := resolve(name)
		if viewer.AnyPrivate {
			t.Fatalf("%s resolves as %+v with every project public, want no private project", name, viewer)
		}
		for _, p := range probes {
			if p.public == nil {
				continue
			}
			if got := read(name, viewer, p); got != p.public[name] {
				t.Errorf("with no private project: %s for %s = %t, want %t (R9)", p.name, name, got, p.public[name])
			}
		}
	}
}

func TestRoleProjectSQLReadsAsRoleProject(t *testing.T) {
	database := storetest.Open(t)
	for _, role := range []string{
		"legion-priv-architect", "legion-priv-planner-2", "legion-pub-x", "legion-infra-infra-12-architect",
		"legion-ab-x", "legion-a-x", "legion-abcdefghij-x", "legion-abcdefghijk-x", "legion-a1-x", "legion-1a-x",
		"legion-Priv-x", "legion-PRIV-x", "legion-ßk-x", "legion-priv-", "legion-priv", "legion--x", "legion-_-x",
		"priv-architect", "lead-reviewer", "Legion-priv-x", "xlegion-priv-x", "legion-priv-\nx", "",
	} {
		want := contracts.RoleProject(role)
		var got *string
		if err := database.Pool.QueryRow(context.Background(), `select `+roleProjectSQL("$1::text"), role).Scan(&got); err != nil {
			t.Fatalf("roleProjectSQL(%q): %v", role, err)
		}
		switch {
		case want == contracts.NoProject && got != nil:
			t.Errorf("roleProjectSQL(%q) = %q, want null: RoleProject reads it as no project", role, *got)
		case want != contracts.NoProject && (got == nil || *got != want):
			t.Errorf("roleProjectSQL(%q) = %v, want %q as RoleProject reads it", role, got, want)
		}
	}
}

func viewersEqual(a, b model.Viewer) bool {
	return a.Person == b.Person && a.Session == b.Session && a.Restricted == b.Restricted &&
		a.Open == b.Open && a.All == b.All && a.AnyPrivate == b.AnyPrivate && a.HeldTo == b.HeldTo &&
		slices.Equal(a.Sees, b.Sees) && slices.Equal(a.Lists, b.Lists)
}
