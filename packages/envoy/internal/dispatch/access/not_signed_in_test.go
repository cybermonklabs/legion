package access

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheReadsNameWhoHasNotSignedInYet: a list and a group may name a person nobody has signed in
// as yet, whom the rule admits once they sign in (by a group as by a direct listing), so the reads
// say which of their people that is, and the page can show them as not signed in yet.
func TestTheReadsNameWhoHasNotSignedInYet(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind, signed_in_at) values ('newcomer@example.com', 'full', null);
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'newcomer@example.com', '{"kind":"user","id":"olga@example.com"}');
		insert into access_group_members (group_name, person) values ('crew', 'newcomer@example.com');
	`); err != nil {
		t.Fatalf("name a person nobody has signed in as: %v", err)
	}
	if _, err := OwnerAllowed(ctx, database.Pool, "newcomer@example.com"); !errors.Is(err, ErrOwnerNotAllowed) {
		t.Fatalf("OwnerAllowed for a pre-registered full member: %v; want ErrOwnerNotAllowed", err)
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
	groups, total, err := ListGroups(ctx, database.Pool, model.MaxGroupsPerOwner, 0)
	if err != nil || total != 1 || len(groups) != 1 || !slices.Equal(groups[0].NotSignedIn, []string{"newcomer@example.com"}) {
		t.Fatalf("ListGroups = %+v (total %d), %v, want crew naming newcomer@example.com as not signed in", groups, total, err)
	}
}
