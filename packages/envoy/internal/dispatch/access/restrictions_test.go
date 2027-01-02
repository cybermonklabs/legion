package access

import (
	"context"
	"slices"
	"testing"
)

// Faults: an answer that leaves out a project that is only being prepared to be private, or a limited member while every
// project is public, and one that hides rows from a full member because another is limited.
func TestRestrictionsHideFromExactlyTheCallersWhoDoNotSeeEveryRow(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, state := range []struct {
		name, change string
		private      bool
		limited      []string
	}{
		{"private projects and a limited member", `select 1`, true, []string{bob}},
		{"everything public and a limited member", `update projects set visibility = 'public'`, false, []string{bob}},
		{"everything public and nobody limited", `update people set member_kind = 'full'`, false, nil},
		{"a project being prepared to be private", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('PUB', 1, 'preparing', 'olga@example.com', now())`, true, nil},
	} {
		if _, err := database.Pool.Exec(ctx, state.change); err != nil {
			t.Fatalf("%s: %v", state.name, err)
		}
		restrictions, err := ReadRestrictions(ctx, database.Pool)
		if err != nil {
			t.Fatalf("%s: %v", state.name, err)
		}
		if restrictions.AnyPrivate != state.private || !slices.Equal(restrictions.Limited, state.limited) {
			t.Errorf("%s: the restrictions are %+v, want private %t and limited %v", state.name, restrictions, state.private, state.limited)
		}
		for _, caller := range seededCallers() {
			viewer, err := Resolve(ctx, database.Pool, caller.actor)
			if err != nil {
				t.Fatalf("%s: Resolve %s: %v", state.name, caller.name, err)
			}
			if hides := restrictions.HideFrom(viewer); hides == SeesEveryRow(viewer) {
				t.Errorf("%s: the restrictions hide a row from %s: %t, and Resolve answers a viewer who sees every row: %t", state.name, caller.name, hides, SeesEveryRow(viewer))
			}
		}
	}
}
