package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestOnlyTheEndsOfOneStopAreLeasedTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	end := func(role claim.Role) SuperviseRequest {
		token, err := claim.NewToken("legion", "LEGION-208", role)
		must(t, err)
		return SuperviseRequest{Op: "end_session", Tree: "LEGION-208", Role: role, Claim: token, Generation: 1,
			Reason: "a person moved LEGION-208 to Backlog", CutsTurn: true, Release: true}
	}
	stop, tester := end(claim.RoleImplementer), end(claim.RoleTester)
	with := func(change func(*SuperviseRequest)) SuperviseRequest {
		request := tester
		change(&request)
		return request
	}
	for _, each := range []struct {
		name     string
		payload  OutboxPayload
		written  time.Time
		together bool
	}{
		{"another claim of the stop", tester, now, true},
		{"another claim of the stop, named by its role alone", with(func(r *SuperviseRequest) { r.Claim = "" }), now, true},
		{"the same claim", stop, now, false},
		{"the same claim, named by its role alone", with(func(r *SuperviseRequest) { r.Role, r.Claim = stop.Role, "" }), now, false},
		{"a stop of another transaction", tester, now.Add(time.Microsecond), false},
		{"a stop with another reason", with(func(r *SuperviseRequest) { r.Reason = "the tree of LEGION-208 lingers" }), now, false},
		{"a stop of another tree", with(func(r *SuperviseRequest) { r.Tree = "LEGION-207" }), now, false},
		{"an end that cuts no turn", with(func(r *SuperviseRequest) { r.CutsTurn = false }), now, false},
		{"the stop of one step", with(func(r *SuperviseRequest) { r.Op = "step_stop" }), now, false},
		{"a start", SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1}, now, false},
		{"the removal of the workspace", WorkspaceRemove{Linger: 1}, now, false},
	} {
		for _, order := range []struct {
			name        string
			first, then OutboxPayload
			at, next    time.Time
		}{
			{"behind", stop, each.payload, now, each.written},
			{"before", each.payload, stop, each.written, now},
		} {
			inTx(t, st, func(tx pgx.Tx) {
				var rows []OutboxRow
				for _, entry := range []struct {
					payload OutboxPayload
					written time.Time
				}{{order.first, order.at}, {order.then, order.next}} {
					row, err := NewOutboxRow("LEGION-208", entry.payload, now)
					must(t, err)
					row.CreatedAt = entry.written
					row.ID, err = records.EnqueueID(ctx, tx, row)
					must(t, err)
					rows = append(rows, row)
				}
				if got := LeadingEndsOfOneStop("legion", rows) == 2; got != each.together {
					t.Errorf("%s %s the end of the implementer is delivered beside it = %v, want %v", each.name, order.name, got, each.together)
				}
				_, leased, err := records.ClaimRow(ctx, tx, rows[0].ID, now, time.Minute)
				must(t, err)
				if !leased {
					t.Errorf("%s %s the end of the implementer: the first row was refused with nothing leased", each.name, order.name)
				}
				_, got, err := records.ClaimRow(ctx, tx, rows[1].ID, now, time.Minute)
				must(t, err)
				if got != each.together {
					t.Errorf("%s %s the end of the implementer is leased beside it = %v, want %v", each.name, order.name, got, each.together)
				}
				_, err = tx.Exec(ctx, "delete from outbox")
				must(t, err)
			})
		}
	}
}
