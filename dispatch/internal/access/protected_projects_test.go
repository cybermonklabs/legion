package access

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestTheHiddenProjectsThatProtectAnItem(t *testing.T) {
	database := seedAccess(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('SOON', 'Soon', 'olga@example.com'), ('BACK', 'Back', 'olga@example.com');
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values
			('SOON', 1, 'cancelled', 'olga@example.com', now()), ('SOON', 2, 'preparing', 'olga@example.com', now()),
			('BACK', 1, 'preparing', 'olga@example.com', now()), ('BACK', 2, 'cancelled', 'olga@example.com', now())
	`); err != nil {
		t.Fatalf("prepare two projects: %v", err)
	}
	const owner = "person:alice@example.com"
	for _, test := range []struct {
		name                            string
		project, owner, targets, copied any
		keys                            []string
		undecided                       bool
	}{
		{name: "a public project", project: "PUB", targets: "{}", copied: "{}"},
		{name: "a private project", project: "PRIV", targets: "{}", copied: "{}", keys: []string{"PRIV"}},
		{name: "a project that is being prepared", project: "SOON", targets: "{}", copied: "{}", keys: []string{"SOON"}},
		{name: "a project whose preparation was cancelled", project: "BACK", targets: "{}", copied: "{}"},
		{name: "each place, with a repeat and a public one", project: "PRIV", targets: "{SOON,PUB,PRIV}", copied: "{OTHER,SOON}", keys: []string{"OTHER", "PRIV", "SOON"}},
		{name: "no project, with an owner", owner: owner, targets: "{}", copied: "{}"},
		{name: "no project and no owner", targets: "{}", copied: "{}", undecided: true},
		{name: "no second projects yet", project: "PUB", copied: "{OTHER}", keys: []string{"OTHER"}, undecided: true},
		{name: "no copied projects yet", project: "PUB", targets: "{OTHER}", keys: []string{"OTHER"}, undecided: true},
		{name: "one second project of an unknown source", project: "PUB", targets: "{OTHER,null}", copied: "{}", keys: []string{"OTHER"}, undecided: true},
		{name: "the mark for nobody", project: "PRIV", targets: "{!}", copied: "{}", keys: []string{"PRIV"}, undecided: true},
		{name: "the mark for every project", project: "PUB", targets: "{*}", copied: "{}", keys: []string{"OTHER", "PRIV", "SOON"}},
		{name: "the copied mark for every project", owner: owner, targets: "{}", copied: "{*}", keys: []string{"OTHER", "PRIV", "SOON"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var protected ProtectedProjects
			if err := database.Pool.QueryRow(t.Context(), `
				with `+HiddenProjectsCTE+`
				select `+ProtectedProjectsSQL("item.project", "item.owner", "item.targets", "item.copied")+`
				from (select $1::text, $2::text, $3::text::text[], $4::text::text[]) item (project, owner, targets, copied)
			`, test.project, test.owner, test.targets, test.copied).Scan(&protected.Keys, &protected.Undecided); err != nil {
				t.Fatalf("read the projects that protect the item: %v", err)
			}
			if !slices.Equal(protected.Keys, test.keys) || protected.Undecided != test.undecided {
				t.Errorf("the item is protected by %+v, want the keys %q and undecided %t", protected, test.keys, test.undecided)
			}
		})
	}
}

func TestAnEventTakesTheProjectsThatProtectItAsItsLastMember(t *testing.T) {
	const event = `{"project":"PUB","payload":{}}`
	for _, test := range []struct {
		protected ProtectedProjects
		want      string
	}{
		{ProtectedProjects{Keys: []string{}, Undecided: true}, event},
		{ProtectedProjects{Keys: []string{"OTHER", "PRIV"}}, `{"project":"PUB","payload":{},"protected_projects":["OTHER","PRIV"]}`},
		{ProtectedProjects{Login: []string{"PUB"}}, `{"project":"PUB","payload":{},"protected_projects":["login:PUB"]}`},
		{ProtectedProjects{Keys: []string{"PRIV"}, Login: []string{"OTHER", "PRIV"}}, `{"project":"PUB","payload":{},"protected_projects":["PRIV","login:OTHER,PRIV"]}`},
		{ProtectedProjects{Login: []string{}}, `{"project":"PUB","payload":{},"protected_projects":["login:"]}`},
	} {
		if got := test.protected.AddTo(event); got != test.want {
			t.Errorf("with %+v the event is %s, want %s", test.protected, got, test.want)
		}
	}
}

func TestTheLoginEntryNamesNobodyWhereTheListWouldHoldTooManyKeys(t *testing.T) {
	many := make([]string, native.CopyProtectedProjectsMax-1)
	for index := range many {
		many[index] = fmt.Sprintf("P%d", index)
	}
	slices.Sort(many)
	for _, test := range []struct {
		protected ProtectedProjects
		want      native.LoginEntry
	}{
		{ProtectedProjects{Keys: many}, ""},
		{ProtectedProjects{Keys: many, Login: []string{"PUB"}}, "login:PUB"},
		{ProtectedProjects{Keys: many, Login: []string{"OTHER", "PUB"}}, "login:"},
		{ProtectedProjects{Keys: []string{"PUB"}, Login: many}, native.LoginEntry("login:" + strings.Join(many, ","))},
		{ProtectedProjects{Keys: []string{"OTHER", "PUB"}, Login: many}, "login:"},
	} {
		if got := test.protected.LoginEntry(); got != test.want {
			t.Errorf("with %d keys and %d projects of a login the entry is %.40q, want %.40q", len(test.protected.Keys), len(test.protected.Login), got, test.want)
		}
	}
}

func TestACopyForATopicNamesTheProjectOfThatTopicAlone(t *testing.T) {
	const event = `{"payload":{}}`
	for _, test := range []struct {
		protected   ProtectedProjects
		wakes, want string
	}{
		{ProtectedProjects{Keys: []string{"PRIV"}}, "", event},
		{ProtectedProjects{Keys: []string{"PRIV"}}, "OTHER", event},
		{ProtectedProjects{Keys: []string{"PRIV"}, Login: []string{"PUB"}}, "", `{"payload":{},"protected_projects":["login:PUB"]}`},
		{ProtectedProjects{Keys: []string{"PRIV"}, Login: []string{"PUB"}}, "OTHER", `{"payload":{},"protected_projects":["login:OTHER"]}`},
	} {
		if got := test.protected.OnTopic(test.wakes).AddTo(event); got != test.want {
			t.Errorf("with %+v the copy for a topic of %q is %s, want %s", test.protected, test.wakes, got, test.want)
		}
	}
}

func TestOnlyAnItemThatALimitedMemberWroteNamesTheProjectsOfALogin(t *testing.T) {
	database := seedAccess(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('aaron@other.example', 'restricted'), ('zoe@other.example', 'restricted');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('OTHER', 'person', 'zoe@other.example', '{"kind":"user","id":"olga@example.com"}')
	`); err != nil {
		t.Fatalf("add a limited member who sees no project and one who sees OTHER: %v", err)
	}
	const service = `{"kind":"system","id":"dispatch-service"}`
	for _, test := range []struct {
		name, actor    string
		cause, project any
		login          []string
	}{
		{name: "a full member", actor: `{"kind":"user","id":"carol@example.com"}`, project: "PUB"},
		{name: "a full member, in no project", actor: `{"kind":"user","id":"carol@example.com"}`},
		{name: "a stranger", actor: `{"kind":"user","id":"stranger@example.com"}`, project: "PUB"},
		{name: "a limited member", actor: `{"kind":"user","id":" Bob@Other.example"}`, project: "PUB", login: []string{"PUB"}},
		{name: "a limited member, in no project", actor: `{"kind":"user","id":"bob@other.example"}`, login: []string{"OTHER", "PRIV"}},
		{name: "a limited member who sees no project, in none", actor: `{"kind":"user","id":"aaron@other.example"}`, login: []string{}},
		{name: "an agent of a full member", actor: `{"kind":"session","id":"ses_writer","owner":"carol@example.com"}`, project: "PUB"},
		{name: "an agent of a limited member", actor: `{"kind":"session","id":"ses_writer","owner":"bob@other.example"}`, project: "PRIV", login: []string{"PRIV"}},
		{name: "an agent of nobody known", actor: `{"kind":"session","id":"bob@other.example"}`, project: "PUB"},
		{name: "a service of its own accord", actor: service, project: "PUB"},
		{name: "a service after a full member", actor: service, cause: "{carol@example.com}", project: "PUB"},
		{name: "a service after a limited member", actor: service, cause: "{bob@other.example}", project: "PUB", login: []string{"PUB"}},
		{name: "a service after a full and a limited member, in no project", actor: service, cause: "{bob@other.example,carol@example.com}", login: []string{"OTHER", "PRIV"}},
		{name: "a service after two limited members with no project in common, in no project", actor: service, cause: "{bob@other.example,aaron@other.example}", login: []string{}},
		{name: "a service after two limited members with one project in common, in no project", actor: service, cause: "{bob@other.example,zoe@other.example}", login: []string{"OTHER"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var login []string
			if err := database.Pool.QueryRow(t.Context(), `
				with `+LimitedPeopleCTE+`
				select `+LoginProjectsSQL(WriterLoginsSQL("item.actor", "item.cause"), "item.project")+`
				from (select $1::text::jsonb, $2::text::text[], $3::text) item (actor, cause, project)
			`, test.actor, test.cause, test.project).Scan(&login); err != nil {
				t.Fatalf("read the projects of the login: %v", err)
			}
			if (login == nil) != (test.login == nil) || !slices.Equal(login, test.login) {
				t.Errorf("the item names %#v, want %#v", login, test.login)
			}
		})
	}
}

func TestAnAgentReadsALimitedMembersItemOnlyWithALoginThatNamesItsProject(t *testing.T) {
	database := seedAccess(t)
	viewers := []model.Viewer{
		{Open: true}, {Open: true, LoginProjects: []string{}}, {Open: true, LoginProjects: []string{"PUB"}}, {Open: true, LoginProjects: []string{"NOPE", "OTHER"}},
	}
	for _, test := range []struct {
		name, login string
		project     any
		passes      []bool
	}{
		{"a full member's item in a project", carol, "PUB", []bool{true, true, true, true}},
		{"a full member's item in no project", carol, nil, []bool{true, true, true, true}},
		{"a limited member's item in a project", bob, "PUB", []bool{true, false, true, false}},
		{"a limited member's item in no project", bob, nil, []bool{true, false, false, true}},
	} {
		for index, viewer := range viewers {
			var passes bool
			if err := database.Pool.QueryRow(t.Context(), `with `+LimitedPeopleCTE+` select `+LoginClause("array[$1::text]", "$2::text", "$3"),
				test.login, test.project, VisibilityArgument(viewer)).Scan(&passes); err != nil {
				t.Fatalf("judge %s: %v", test.name, err)
			}
			if passes != test.passes[index] {
				t.Errorf("%s passes the viewer whose login names %#v: %t, want %t", test.name, viewer.LoginProjects, passes, test.passes[index])
			}
		}
	}
}
