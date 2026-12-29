package access

import (
	"context"
	"slices"
	"testing"
)

// TestAValueThatNobodyKnowsCountsAsHidden: a later migration can allow a visibility or a kind of member that this code does
// not name. A person without a row is none of these, and stays an open reader.
func TestAValueThatNobodyKnowsCountsAsHidden(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedAccess(t)
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	requires := func(when string, want bool) {
		t.Helper()
		if required, err := RecipientAccessRequired(ctx, database.Pool); err != nil || required != want {
			t.Errorf("%s, something is hidden from somebody: %t (%v), want %t", when, required, err, want)
		}
	}
	exec(`alter table projects drop constraint projects_visibility_check; alter table people drop constraint people_member_kind_check;
		update projects set visibility = 'public'; update people set member_kind = 'full'`)
	requires("with every project public and every member full", false)

	exec(`update projects set visibility = 'unlisted' where key = 'PUB'`)
	requires("with a project of an unknown visibility", true)
	viewer, err := Resolve(ctx, database.Pool, cookie(alice))
	if err != nil {
		t.Fatal(err)
	}
	if !viewer.AnyPrivate || slices.Contains(viewer.Sees, "PUB") {
		t.Errorf("a person who is not listed on it resolves to %+v, want a private project in the deployment and PUB not seen", viewer)
	}
	listed, err := PrivateProjects(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Project != "PUB" {
		t.Errorf("the private projects are %+v, want PUB alone", listed)
	}

	exec(`update projects set visibility = 'public'; update people set member_kind = 'guest' where email = 'dave@example.com'`)
	requires("with a person of an unknown kind", true)
	for login, open := range map[string]bool{"dave@example.com": false, alice: true, newbie: true} {
		viewer, err := Resolve(ctx, database.Pool, cookie(login))
		if err != nil {
			t.Fatal(err)
		}
		if viewer.Open != open || viewer.Restricted == open {
			t.Errorf("%s resolves to %+v, want an open reader: %t", login, viewer, open)
		}
	}
}
