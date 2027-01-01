package access

import (
	"context"
	"testing"
)

// A member of a listed group is invited as a person the list names is; owning a group or a project
// invites nobody (olga owns crew).
func TestSignInInvitationIncludesGroupMembership(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, test := range []struct {
		person  string
		invited bool
		sees    bool
	}{
		{alice, false, false},
		{bob, true, true},
		{carol, true, true},
		{dave, true, true},
		{olga, false, true},
		{newbie, false, false},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into people (email, member_kind) values ($1, 'restricted')
			on conflict (email) do update set member_kind = 'restricted'
		`, test.person); err != nil {
			t.Fatalf("read %s as a restricted member: %v", test.person, err)
		}
		invited, err := Invited(ctx, tx, test.person)
		if err != nil {
			t.Fatalf("Invited(%s): %v", test.person, err)
		}
		if invited != test.invited {
			t.Errorf("%s: invited = %t, want %t", test.person, invited, test.invited)
		}
		viewer, err := Resolve(ctx, tx, cookie(test.person))
		if err != nil {
			t.Fatalf("Resolve(%s): %v", test.person, err)
		}
		if seesAny := len(viewer.Sees) > 0; seesAny != test.sees {
			t.Errorf("%s: project visibility = %v, want any project visible %t", test.person, viewer.Sees, test.sees)
		}
		_ = tx.Rollback(ctx)
	}
}
