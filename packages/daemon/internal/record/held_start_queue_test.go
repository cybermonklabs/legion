package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestEnqueueStartQueuesANewStartBehindTheStartOwedToAHeldClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Now().UTC().Truncate(time.Microsecond)
	keyed := func(key string) claim.Token {
		t.Helper()
		token, err := claim.AgentToken("legion", key, "change-a")
		must(t, err)
		return token
	}
	for _, tc := range []struct {
		name      string
		key       string
		hold      string
		keyed     bool
		holdKeyed bool
		owed      claim.Role
		released  bool
		next      claim.Role
		replaced  bool
		noIssue   bool
		holdRole  claim.Role
	}{
		{name: "a wake of the held claim", key: "LEGION-401", hold: "standing", owed: claim.RoleImplementer, next: claim.RoleImplementer},
		{name: "a start of another role of the held claim's issue", key: "LEGION-402", hold: "standing", owed: claim.RoleImplementer, next: claim.RoleTester},
		{name: "a wake of a held keyed claim", key: "LEGION-403", hold: "standing", keyed: true, owed: claim.RoleImplementer, next: claim.RoleImplementer},
		{name: "a start of another role while the held claim is stopped by a project release", key: "LEGION-406", hold: "standing",
			owed: claim.RoleTester, released: true, next: claim.RoleImplementer},
		{name: "a wake of a claim whose hold was consumed", key: "LEGION-404", hold: "consumed", owed: claim.RoleImplementer, next: claim.RoleImplementer, replaced: true},
		{name: "a wake of a claim with no hold", key: "LEGION-405", owed: claim.RoleImplementer, next: claim.RoleImplementer, replaced: true},
		{name: "a wake of a role's own claim while a keyed claim of that role is held", key: "LEGION-407", hold: "standing", holdKeyed: true,
			owed: claim.RoleImplementer, next: claim.RoleImplementer, replaced: true},
		{name: "a wake of the held claim whose hold names no issue", key: "LEGION-408", hold: "standing", noIssue: true,
			owed: claim.RoleImplementer, next: claim.RoleImplementer},
		{name: "a wake of the held claim whose hold names another role", key: "LEGION-409", hold: "standing", holdRole: claim.RoleTester,
			owed: claim.RoleImplementer, next: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owed := SuperviseRequest{Op: "start", Tree: tc.key, Role: tc.owed, Generation: 1, Phase: phase.Implementing,
				Task: "Carry the change on.", Entry: 1, NeedsSlot: true}
			next := SuperviseRequest{Op: "start", Tree: tc.key, Role: tc.next, Generation: 1, Phase: phase.Implementing,
				Task: "Carry the change on again.", Entry: 2, NeedsSlot: true}
			project, err := claim.ProjectToken("legion")
			must(t, err)
			token, err := claim.NewToken(project, tc.key, tc.owed)
			must(t, err)
			if tc.keyed || tc.holdKeyed {
				token = keyed(tc.key)
			}
			if tc.keyed {
				owed.Claim, next.Claim = token, token
			}
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, issueFixture(tc.key), phase.Implementing)
				putEndedClaimToken(t, tx, tc.key, token, tc.owed, tc.released)
				held, err := NewOutboxRow(tc.key, owed, at)
				must(t, err)
				heldID, err := records.EnqueueID(ctx, tx, held)
				must(t, err)
				if tc.hold != "" {
					consumed := tc.hold == "consumed"
					issue, role := tc.key, tc.owed
					if tc.noIssue {
						issue = ""
					}
					if tc.holdRole != "" {
						role = tc.holdRole
					}
					if _, err := tx.Exec(ctx, `insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch,
							claim_generation, held_at, owed_start_row, consumed_at, consumed_by, consumed_by_session, consumption_id)
						select c.conversion_id, $1, 'operator', 'legion', $2, $6, $5, 1, 1, now(), $3,
							case when $4 then now() end, case when $4 then 'operator' end, case when $4 then '' end, case when $4 then 'resume-1' end
						from upgrade_cutover c where c.state <> 'reversed'`, string(token), tc.key, heldID, consumed, string(role), issue); err != nil {
						t.Fatalf("record the hold of %s: %v", token, err)
					}
				}
				row, err := NewOutboxRow(tc.key, next, at)
				must(t, err)
				must(t, records.EnqueueStart(ctx, tx, row))

				starts := startRows(t, tx, tc.key)
				if tc.replaced {
					if len(starts) != 1 || !reflect.DeepEqual(starts[0].request, next) {
						t.Fatalf("the starts of %s = %+v, want the new start alone in place of the one it replaced", tc.key, starts)
					}
					return
				}
				if len(starts) != 2 || starts[0].id != heldID || !reflect.DeepEqual(starts[0].request, owed) ||
					!reflect.DeepEqual(starts[1].request, next) {
					t.Fatalf("the starts of %s = %+v, want row %d, owed to the held claim, unchanged and the new start queued behind it", tc.key, starts, heldID)
				}
				var attempts int
				var nextAt time.Time
				if err := tx.QueryRow(ctx, `select attempts, next_at from outbox where id = $1`, heldID).Scan(&attempts, &nextAt); err != nil {
					t.Fatal(err)
				}
				if attempts != 0 || !nextAt.Equal(at) {
					t.Fatalf("the held start has %d attempts, due at %s; want it as it was queued, due at %s with none", attempts, nextAt, at)
				}
			})
		})
	}
}

func TestEnqueueStartRefusesAKeyWhoseProjectHasNoToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const key = "_-7"
	start := func(task string) OutboxRow {
		return OutboxRow{Kind: OutboxKindSupervise, Issue: key, NextAt: at,
			Payload: []byte(`{"op":"start","tree":"` + key + `","role":"implementer","task":"` + task + `","phase":"implementing","generation":1}`)}
	}
	inTx(t, st, func(tx pgx.Tx) {
		owedID, err := records.EnqueueID(ctx, tx, start("Carry the change on."))
		must(t, err)
		if err := records.EnqueueStart(ctx, tx, start("Carry the change on again.")); err == nil {
			t.Fatalf("EnqueueStart queued a start of %s, whose project %q has no token; want it refused with an error", key, claim.ProjectOfKey(key))
		}
		var ids []int64
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(id order by id), '{}') from outbox where issue = $1 and kind = 'supervise'`, key).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ids, []int64{owedID}) {
			t.Fatalf("the starts of %s = %v, want row %d alone, as it was before the refused start", key, ids, owedID)
		}
	})
}
