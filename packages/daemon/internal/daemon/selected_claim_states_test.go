package daemon

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestSelectedClaimPresenceChangesKeepRecordedPhases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		known, recorded       bool
		before, after         bool
		wantBefore, wantAfter string
	}{
		{name: "first shown claim", after: true, wantBefore: "null", wantAfter: `"unrecorded"`},
		{name: "first hidden claim", wantBefore: `"unrecorded"`, wantAfter: "null"},
		{name: "last shown claim disappears", known: true, before: true, wantBefore: `"unrecorded"`, wantAfter: "null"},
		{name: "a hidden claim returns", known: true, after: true, wantBefore: "null", wantAfter: `"unrecorded"`},
		{name: "unchanged synthetic presence", known: true, before: true, after: true},
		{name: "unchanged absence", known: true},
		{name: "first publication of a recorded done issue", recorded: true},
		{name: "synthetic issue becomes recorded", known: true, recorded: true, before: true},
		{name: "recorded issue becomes synthetic with unchanged roles", known: true, after: true, wantBefore: "null", wantAfter: `"unrecorded"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			states := map[claim.Role]supervise.ClaimState{claim.RoleImplementer: supervise.StateQueued}
			changes, err := selectedClaimChanges(record.SelectedClaimBaseline{States: states, Unrecorded: tc.before},
				record.SelectedClaimBaseline{States: states, Unrecorded: tc.after}, tc.known, tc.recorded)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantAfter == "" {
				if len(changes) != 0 {
					t.Fatalf("changes = %+v, want no change over the retained phase", changes)
				}
				return
			}
			want := []stateevent.FieldChange{{Field: stateevent.FieldPhase, Old: []byte(tc.wantBefore), New: []byte(tc.wantAfter)}}
			if !reflect.DeepEqual(changes, want) {
				t.Fatalf("changes = %+v, want %+v", changes, want)
			}
		})
	}
}

func TestSelectedClaimPresenceUsesEveryKeysLocalMembership(t *testing.T) {
	t.Parallel()
	r := newStateGoldenRig(t)
	ctx := t.Context()
	if _, err := r.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('OTHER-81', 'OTHER-81', 'LEGION', 'local without a claim', 'done', 1, 'done', '1', 0),
		('OTHER-82', 'OTHER-82', 'LEGION', 'local with a hidden claim', 'done', 1, 'done', '2', 0),
		('LEGION-83', 'LEGION-83', 'OTHER', 'foreign', 'done', 1, 'done', '3', 0)`); err != nil {
		t.Fatal(err)
	}
	shown := map[string]store.ShownIssue{
		"OTHER-82":  {Hidden: []*supervise.Claim{{Issue: "OTHER-82", Tree: "OTHER-82", Role: claim.RoleTester, State: supervise.StateQueued}}},
		"LEGION-83": {Claims: []*supervise.Claim{{Issue: "LEGION-83", Tree: "LEGION-83", Role: claim.RoleArchitect, State: supervise.StateIdle}}},
	}
	keys := []string{"OTHER-81", "OTHER-82", "LEGION-83"}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := r.records.SelectedClaimRecordedIssues(ctx, tx, "LEGION", keys)
		if err != nil {
			return err
		}
		if want := map[string]bool{"OTHER-81": true, "OTHER-82": true}; !reflect.DeepEqual(recorded, want) {
			t.Fatalf("local membership = %v, want %v regardless of key prefixes or shown claims", recorded, want)
		}
		selected, _, err := r.workflow.selectedClaims.selected(ctx, tx, keys, shown, recorded, nil, false)
		if err != nil {
			return err
		}
		controller, _, err := r.workflow.selectedClaims.selected(ctx, tx, []string{""},
			map[string]store.ShownIssue{"": {Claims: []*supervise.Claim{{Role: claim.RoleController}}}}, nil, nil, false)
		if err != nil {
			return err
		}
		if controller[0].Unrecorded {
			t.Error("the project controller creates a synthetic issue")
		}
		for _, baseline := range selected {
			if want := baseline.Issue == "LEGION-83"; baseline.Unrecorded != want {
				t.Errorf("%s synthetic presence = %t, want %t", baseline.Issue, baseline.Unrecorded, want)
			}
			changes, err := selectedClaimChanges(record.SelectedClaimBaseline{}, baseline, false, recorded[baseline.Issue])
			if err != nil {
				return err
			}
			for _, change := range changes {
				if recorded[baseline.Issue] && change.Field == stateevent.FieldPhase {
					t.Errorf("the first publication changes recorded %s's done phase: %+v", baseline.Issue, change)
				}
			}
		}
		if _, err := r.records.LockSelectedClaimOwners(ctx, tx, nil, []string{"LEGION"}); err != nil {
			return err
		}
		if err := r.records.PutSelectedClaimBaselines(ctx, tx, "LEGION", selected); err != nil {
			return err
		}
		saved, err := r.records.SelectedClaimBaselines(ctx, tx, "LEGION", keys)
		if err != nil {
			return err
		}
		for _, baseline := range selected {
			got, known := saved[baseline.Issue]
			if !known || got.Unrecorded != baseline.Unrecorded {
				t.Errorf("saved %s synthetic presence = %t, known %t, want %t", baseline.Issue, got.Unrecorded, known, baseline.Unrecorded)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
