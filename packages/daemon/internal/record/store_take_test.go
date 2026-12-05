package record

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAStartsOriginRidesItsOutboxRowAndNotItsPayload(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now()
	start := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1,
		Phase: phase.Testing, Task: "Test it.", Origin: "phase-start"}
	row, err := NewOutboxRow(start.Tree, start, now)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) { must(t, records.Enqueue(ctx, tx, row)) })
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.DueRows(ctx, tx, "LEGION", "", nil, now.Add(time.Minute))
		must(t, err)
		if len(rows) != 1 || rows[0].Origin != start.Origin {
			t.Fatalf("outbox rows = %+v, want one start with origin %q", rows, start.Origin)
		}
		var fields map[string]json.RawMessage
		must(t, json.Unmarshal(rows[0].Payload, &fields))
		if _, found := fields["origin"]; found {
			t.Fatalf("outbox payload carries an origin: %s", rows[0].Payload)
		}
		got, err := DecodeOutboxPayload(rows[0])
		must(t, err)
		start.Origin = ""
		if got != start {
			t.Fatalf("decoded start = %+v, want %+v", got, start)
		}
	})
}

func TestRoleClaimsReadsWhetherATakesTurnStartedAndNotItsText(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	for _, tc := range []struct {
		name        string
		role        claim.Role
		turnStarted bool
	}{
		{name: "awaiting its turn", role: claim.RoleTester},
		{name: "turn started", role: claim.RoleImplementer, turnStarted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := claim.Token("legion-legion-legion-208-" + string(tc.role))
			held := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
				Role: tc.role, Generation: 1, State: supervise.StateIdle, Session: "ses_current",
				TaskWritten: 3, TaskTaken: 3, TaskFinished: 2, TaskFinishedSession: "ses_previous"}
			task := supervise.Delivery{ID: "outbox:17", Task: "Test it.", Generation: 1, Phase: phase.Testing,
				Number: 3, QueuedAt: time.Now(), ConfirmedAt: time.Now(), TakenText: "Your last turn was interrupted.\n\nTest it.", TurnStarted: tc.turnStarted}
			must(t, st.PutClaimAndDelivery(ctx, held, task))
			inTx(t, st, func(tx pgx.Tx) {
				claims, err := records.RoleClaims(ctx, tx, []claim.Token{token})
				must(t, err)
				read := claims[token]
				if read == nil || read.Pending == nil {
					t.Fatalf("RoleClaims read %+v, want a claim with the pending task", read)
				}
				if read.Session != held.Session || read.TaskWritten != held.TaskWritten || read.TaskFinished != held.TaskFinished || read.TaskFinishedSession != held.TaskFinishedSession {
					t.Errorf("RoleClaims read %+v, want session %q, written %d, finished %d in %q", read, held.Session, held.TaskWritten, held.TaskFinished, held.TaskFinishedSession)
				}
				if read.Pending.TurnStarted != tc.turnStarted || read.Pending.TakenText != "" || read.Pending.Task != "" {
					t.Errorf("RoleClaims pending = %+v, want turn started %v and neither text", read.Pending, tc.turnStarted)
				}
			})
		})
	}
}
