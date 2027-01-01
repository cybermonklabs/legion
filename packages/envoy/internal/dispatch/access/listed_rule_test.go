package access

import (
	"context"
	"testing"
)

func TestDirectSignInAdmissionDoesNotIncludeGroupMembership(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, test := range []struct {
		person string
		listed bool
		sees   bool
	}{
		{alice, false, false},
		{bob, true, true},
		{carol, true, true},
		{dave, false, true},
		{olga, true, true},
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
		listed, err := Listed(ctx, tx, test.person)
		if err != nil {
			t.Fatalf("Listed(%s): %v", test.person, err)
		}
		if listed != test.listed {
			t.Errorf("%s: direct sign-in admission = %t, want %t", test.person, listed, test.listed)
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
