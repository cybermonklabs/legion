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
	project, err := readProject(ctx, database.Pool, "PRIV")
	if err != nil || !slices.Equal(project.NotSignedIn, []string{"newcomer@example.com"}) {
		t.Fatalf("PRIV's not_signed_in = %v, %v, want newcomer@example.com alone", project.NotSignedIn, err)
	}
	if other, err := readProject(ctx, database.Pool, "PUB"); err != nil || other.NotSignedIn == nil || len(other.NotSignedIn) != 0 {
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
