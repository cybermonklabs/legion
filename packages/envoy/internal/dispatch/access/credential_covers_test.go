package access

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestCredentialCoversDecidesOnlyPrivateProjects(t *testing.T) {
	private := map[string]bool{"": false, "PUB": false, "PRIV": true, "PRIV2": true}
	for _, test := range []struct {
		name   string
		cred   Credential
		covers []string
	}{
		{"carol's token that lists PRIV", Credential{Listed: []string{"PRIV"}}, []string{"", "PRIV", "PUB"}},
		{"bob's token that lists PRIV", Credential{Listed: []string{"PRIV"}, Restricted: true}, []string{"PRIV"}},
		{"the shared token", Credential{}, []string{"", "PUB"}},
		{"bob's token that lists none", Credential{Restricted: true}, []string{"", "PUB"}},
		{"bob's token that lost its whole list", Credential{Restricted: true, Lost: true}, nil},
		{"carol's token that lost its whole list", Credential{Lost: true}, []string{"", "PUB"}},
		{"a token of no person that lost its whole list", Credential{Lost: true}, []string{"", "PUB"}},
		{"a token of no person that lists PRIV", Credential{Listed: []string{"PRIV"}}, []string{"", "PRIV", "PUB"}},
		{"the token that lists PRIV of a person who does not see it", Credential{Listed: []string{"PRIV"}, Unseen: true}, []string{"", "PUB"}},
		{"the token that lists PUB of a restricted member who is not on its list", Credential{Listed: []string{"PUB"}, Restricted: true, Unseen: true}, []string{"PUB"}},
	} {
		for project, isPrivate := range private {
			if got, want := CredentialCovers(test.cred, project, isPrivate), slices.Contains(test.covers, project); got != want {
				t.Errorf("%s: CredentialCovers(%s, private=%t) = %t, want %t", test.name, project, isPrivate, got, want)
			}
		}
	}
}

func resolvedByArgument(t *testing.T, database *store.Store, actor model.Actor) []string {
	t.Helper()
	credential, err := CredentialArgument(actor)
	if err != nil {
		t.Fatalf("CredentialArgument: %v", err)
	}
	var sees []string
	if err := database.Pool.QueryRow(t.Context(), `select viewer->'sees' from `+ResolveArgumentSQL("$1")+` as argued(viewer)`, credential).Scan(&sees); err != nil {
		t.Fatalf("ResolveArgumentSQL: %v", err)
	}
	return sees
}

type callerCredential struct {
	Credential
	person, browser bool
	personSees      []string
}

func (c callerCredential) Sees(project string, private bool) bool {
	if c.person && !slices.Contains(c.personSees, project) {
		return false
	}
	return c.browser || c.Credential.Sees(project, private)
}

func TestTheListRuleIsOneInGoAndSQL(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const full, restricted = "full@example.com", "restricted@other.example"
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values
			('olga@example.com', 'full'), ('full@example.com', 'full'), ('restricted@other.example', 'restricted');
		insert into projects (key, name, default_assignee, visibility) values
			('PUBSEEN', 'Public seen', 'olga@example.com', 'public'),
			('PUBUNSEEN', 'Public unseen', 'olga@example.com', 'public'),
			('PRIVSEEN', 'Private seen', 'olga@example.com', 'private'),
			('PRIVUNSEEN', 'Private unseen', 'olga@example.com', 'private');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PUBSEEN', 'person', 'full@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PUBSEEN', 'person', 'restricted@other.example', '{"kind":"user","id":"olga@example.com"}'),
			('PRIVSEEN', 'person', 'full@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PRIVSEEN', 'person', 'restricted@other.example', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed the combinations: %v", err)
	}
	projects := []string{"PRIVSEEN", "PRIVUNSEEN", "PUBSEEN", "PUBUNSEEN"}
	private := map[string]bool{"PRIVSEEN": true, "PRIVUNSEEN": true, "PUBSEEN": false, "PUBUNSEEN": false}
	var lists [][]string
	for mask := range 1 << len(projects) {
		var list []string
		for i, project := range projects {
			if mask&(1<<i) != 0 {
				list = append(list, project)
			}
		}
		lists = append(lists, list)
	}
	type caller struct {
		name       string
		actor      model.Actor
		person     string
		restricted bool
		listed     []string
		lost       bool
	}
	withLost := func(actor model.Actor) model.Actor {
		credential := *actor.Credential
		credential.LostProjects = []string{"PRIV"}
		actor.Credential = &credential
		return actor
	}
	var callers []caller
	for _, person := range []string{full, restricted} {
		callers = append(callers, caller{person + "'s browser", cookie(person), person, person == restricted, nil, false})
		callers = append(callers, caller{person + "'s token that lost its whole list", withLost(personalToken(person)), person, person == restricted, nil, true})
		for _, list := range lists {
			callers = append(callers, caller{fmt.Sprintf("%s's token listing %v", person, list), personalToken(person, list...), person, person == restricted, list, false})
		}
	}
	for _, list := range lists {
		callers = append(callers, caller{fmt.Sprintf("a token of no person listing %v", list),
			model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: list}}, "", false, list, false})
	}
	callers = append(callers, caller{"a token of no person that lost its whole list",
		model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{LostProjects: []string{"PRIV"}}}, "", false, nil, true})
	personSees := map[string][]string{}
	for _, person := range []string{full, restricted} {
		viewer, err := Resolve(ctx, database.Pool, cookie(person))
		if err != nil {
			t.Fatalf("Resolve %s's browser: %v", person, err)
		}
		personSees[person] = viewer.Sees
	}
	want := func(c caller, project string) bool {
		listed := slices.Contains(c.listed, project)
		switch {
		case c.actor.Kind == "user":
			return slices.Contains(personSees[c.person], project)
		case c.person == "":
			return !private[project] || listed
		case !slices.Contains(personSees[c.person], project):
			return false
		case c.restricted && (c.lost || len(c.listed) > 0):
			return listed
		}
		return !private[project] || listed
	}
	compared := 0
	for _, c := range callers {
		viewer, err := Resolve(ctx, database.Pool, c.actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", c.name, err)
		}
		if viewer.Open == c.restricted {
			t.Errorf("%s: Resolve answers open %t, want %t: a viewer is open when it is not a restricted member's", c.name, viewer.Open, !c.restricted)
		}
		cred := callerCredential{Credential: Credential{Listed: c.listed, Restricted: c.restricted, Lost: c.lost}, person: c.person != "", browser: c.actor.Kind == "user", personSees: personSees[c.person]}
		argued := resolvedByArgument(t, database, c.actor)
		for _, project := range projects {
			compared++
			goForm, sqlForm := cred.Sees(project, private[project]), slices.Contains(viewer.Sees, project)
			if goForm != sqlForm {
				t.Errorf("%s, %s (private %t): Credential.Sees = %t, VisibleProjectsSQL = %t", c.name, project, private[project], goForm, sqlForm)
			}
			if argument := slices.Contains(argued, project); argument != sqlForm {
				t.Errorf("%s, %s (private %t): ResolveArgumentSQL = %t, VisibleProjectsSQL = %t", c.name, project, private[project], argument, sqlForm)
			}
			if w := want(c, project); goForm != w || sqlForm != w {
				t.Errorf("%s, %s (private %t): Go %t, SQL %t, the rule says %t", c.name, project, private[project], goForm, sqlForm, w)
			}
		}
	}
	if wantCompared := (2*(2+len(lists)) + 1 + len(lists)) * len(projects); compared != wantCompared {
		t.Fatalf("compared %d answers, want %d: not every combination was read", compared, wantCompared)
	}

	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	unlisted := map[string]model.Viewer{}
	for _, c := range callers {
		if c.actor.Kind != "user" && len(c.listed) == 0 && !c.lost {
			viewer, err := Resolve(ctx, database.Pool, c.actor)
			if err != nil {
				t.Fatalf("%s: Resolve: %v", c.name, err)
			}
			unlisted[c.person] = viewer
		}
	}
	for _, c := range callers {
		if c.actor.Kind == "user" || len(c.listed) == 0 {
			continue
		}
		viewer, err := Resolve(ctx, database.Pool, c.actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", c.name, err)
		}
		switch {
		case !slices.Equal(viewer.Lists, c.listed):
			t.Errorf("with no private project, %s resolves Lists %v, want its list %v: a token that is no broker token's is answered its list in every state", c.name, viewer.Lists, c.listed)
		case !c.restricted && !slices.Equal(viewer.Sees, unlisted[c.person].Sees):
			t.Errorf("with no private project, %s resolves %+v, want what its token listing none sees, %v (R9)", c.name, viewer, unlisted[c.person].Sees)
		}
		if c.person == "" || c.restricted {
			continue
		}
		broker := model.Actor{Kind: "session", ID: "ses_broker", Owner: new(c.person),
			Credential: &model.Credential{Scopes: model.Scopes, Session: "ses_broker", Projects: c.listed}}
		brokered, err := Resolve(ctx, database.Pool, broker)
		if err != nil {
			t.Fatalf("%s's broker token listing %v: Resolve: %v", c.person, c.listed, err)
		}
		if brokered.Lists != nil || !slices.Equal(brokered.Sees, unlisted[c.person].Sees) {
			t.Errorf("with no private project, %s's broker token listing %v resolves %+v, want what its token listing none sees, %v, and no Lists (R9)",
				c.person, c.listed, brokered, unlisted[c.person].Sees)
		}
	}
}
