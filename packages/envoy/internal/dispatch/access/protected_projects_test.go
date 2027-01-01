package access

import (
	"slices"
	"testing"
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
	} {
		if got := test.protected.AddTo(event); got != test.want {
			t.Errorf("with %+v the event is %s, want %s", test.protected, got, test.want)
		}
	}
}
