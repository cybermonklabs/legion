package access

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheReadsNameWhoHasNotSignedInYet(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'newcomer@example.com', '{"kind":"user","id":"olga@example.com"}');
		insert into access_group_members (group_name, person) values ('crew', 'newcomer@example.com');
	`); err != nil {
		t.Fatalf("name a person nobody has signed in as: %v", err)
	}
	server := viewerArg(t, *model.ServerViewer)
	project, err := ReadProject(ctx, database.Pool, "PRIV", server)
	if err != nil || !slices.Equal(project.NotSignedIn, []string{"newcomer@example.com"}) {
		t.Fatalf("PRIV's not_signed_in = %v, %v, want newcomer@example.com alone", project.NotSignedIn, err)
	}
	if other, err := ReadProject(ctx, database.Pool, "PUB", server); err != nil || other.NotSignedIn == nil || len(other.NotSignedIn) != 0 {
		t.Fatalf("PUB's not_signed_in = %#v, %v, want the empty list", other.NotSignedIn, err)
	}
	group, err := ReadGroup(ctx, database.Pool, "crew")
	if err != nil || !slices.Equal(group.NotSignedIn, []string{"newcomer@example.com"}) {
		t.Fatalf("crew's not_signed_in = %v, %v, want newcomer@example.com alone", group.NotSignedIn, err)
	}
	page, err := ListGroups(ctx, database.Pool, "", model.MaxGroupsPerOwner)
	if err != nil || len(page.Groups) != 1 || !slices.Equal(page.Groups[0].NotSignedIn, []string{"newcomer@example.com"}) {
		t.Fatalf("ListGroups = %+v, %v, want crew naming newcomer@example.com as not signed in", page, err)
	}
}

func TestAGroupAdmitsAMemberWhoHasNotSignedIn(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `insert into access_group_members (group_name, person) values ('crew', $1)`, newbie); err != nil {
		t.Fatalf("put a person nobody has signed in as in crew: %v", err)
	}
	for _, test := range []struct {
		name  string
		actor model.Actor
		sees  []string
	}{
		{"at a browser", cookie(newbie), []string{"OTHER"}},
		{"through a broker token that lists OTHER", model.Actor{Kind: "session", ID: "ses_newbie", Owner: new(newbie),
			Credential: &model.Credential{Scopes: model.Scopes, Session: "ses_newbie", Projects: []string{"OTHER"}}}, []string{"OTHER", "PUB"}},
	} {
		if viewer, err := Resolve(ctx, database.Pool, test.actor); err != nil || viewer.Restricted || !slices.Equal(viewer.Sees, test.sees) {
			t.Errorf("a member of crew with no people row, %s, reads as %+v, %v, want one who sees %v and is no restricted member", test.name, viewer, err, test.sees)
		}
	}
	answer, err := Answer(ctx, database.Pool, "OTHER", newbie)
	if err != nil || !answer.Visible || answer.MemberKind != model.MemberAnswerNone {
		t.Errorf("Answer(%s, OTHER) = %+v, %v, want visible and of no member kind", newbie, answer, err)
	}
}
