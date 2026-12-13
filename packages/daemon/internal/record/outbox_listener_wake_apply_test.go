package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func listenerWakePayload() ListenerWakeApply {
	return ListenerWakeApply{Claim: "legion-legion-legion-208-implementer", Role: claim.RoleImplementer,
		Tree: "LEGION-208", Generation: 7, Session: "session-implementer", Release: 29,
		MarkedAt: time.Date(2026, 11, 2, 8, 59, 0, 0, time.UTC), Report: "report-1",
		Kind: pods.WakeAgentMessage, Detail: "session-implementer", At: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)}
}

func TestADeferredListenerWakeRoundTripsItsResolvedTargetAndOriginalReport(t *testing.T) {
	t.Parallel()
	payload := listenerWakePayload()
	row, err := NewOutboxRow("LEGION-208", payload, payload.At)
	must(t, err)
	decoded, err := DecodeOutboxPayload(row)
	must(t, err)
	if !reflect.DeepEqual(decoded, payload) || string(row.Kind) != "listener_wake_apply" || LaneOf(row.Kind) != LaneLifecycle {
		t.Fatalf("row=%+v decoded=%#v; want the lifecycle effect with its original target and report %#v", row, decoded, payload)
	}
	for _, tc := range []struct {
		name         string
		breakPayload func(*ListenerWakeApply)
	}{
		{"missing claim", func(p *ListenerWakeApply) { p.Claim = "" }},
		{"other issue", func(p *ListenerWakeApply) { p.Claim = "legion-legion-legion-209-implementer" }},
		{"missing role", func(p *ListenerWakeApply) { p.Role = "" }},
		{"missing tree", func(p *ListenerWakeApply) { p.Tree = "" }},
		{"missing run", func(p *ListenerWakeApply) { p.Generation = 0 }},
		{"missing recipient", func(p *ListenerWakeApply) { p.Session = "" }},
		{"negative release", func(p *ListenerWakeApply) { p.Release = -1 }},
		{"missing release time", func(p *ListenerWakeApply) { p.MarkedAt = time.Time{} }},
		{"time without release", func(p *ListenerWakeApply) { p.Release = 0 }},
		{"missing report", func(p *ListenerWakeApply) { p.Report = "" }},
		{"unknown kind", func(p *ListenerWakeApply) { p.Kind = pods.WakeBackstop }},
		{"missing detail", func(p *ListenerWakeApply) { p.Detail = "" }},
		{"missing report time", func(p *ListenerWakeApply) { p.At = time.Time{} }},
		{"role report with session", func(p *ListenerWakeApply) { p.Kind = pods.WakeRoleMessage }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broken := payload
			tc.breakPayload(&broken)
			if _, err := NewOutboxRow("LEGION-208", broken, payload.At); err == nil {
				t.Fatal("invalid deferred wake was accepted")
			}
		})
	}
	payload.Release, payload.MarkedAt = 0, time.Time{}
	if _, err := NewOutboxRow("LEGION-208", payload, payload.At); err != nil {
		t.Fatalf("a later report joining a backlog after the release ended: %v", err)
	}
}

func TestListenerWakePendingIgnoresDueTimesAndOtherClaims(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	payload := listenerWakePayload()
	inTx(t, st, func(tx pgx.Tx) {
		row, err := NewOutboxRow("LEGION-208", payload, payload.At.Add(time.Hour))
		must(t, err)
		must(t, records.Enqueue(ctx, tx, row))
		var id int64
		must(t, tx.QueryRow(ctx, `select id from outbox where kind = 'listener_wake_apply'`).Scan(&id))
		for _, tc := range []struct {
			issue  string
			claim  claim.Token
			before int64
			want   bool
		}{
			{"LEGION-208", payload.Claim, 0, true},
			{"LEGION-208", payload.Claim, id, false},
			{"LEGION-208", payload.Claim, id + 1, true},
			{"LEGION-208", "legion-legion-legion-208-architect", 0, false},
			{"LEGION-209", payload.Claim, 0, false},
		} {
			got, err := records.ListenerWakePending(ctx, tx, tc.issue, tc.claim, tc.before)
			must(t, err)
			if got != tc.want {
				t.Errorf("pending(%s, %s, %d)=%t, want %t", tc.issue, tc.claim, tc.before, got, tc.want)
			}
		}
	})
}

func TestHeldRowsIncludeBothSidesOfAnUnindexedLifecycleLease(t *testing.T) {
	t.Parallel()
	for _, firstWake := range []bool{false, true} {
		st := migratedStore(t)
		ctx := context.Background()
		records := NewStore()
		now := time.Now().UTC().Truncate(time.Microsecond)
		wake := listenerWakePayload()
		var first OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			payloads := []OutboxPayload{SuperviseRequest{Op: "release", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 7}, wake}
			if firstWake {
				payloads[0], payloads[1] = payloads[1], payloads[0]
			}
			for _, payload := range payloads {
				row, err := NewOutboxRow("LEGION-208", payload, now)
				must(t, err)
				must(t, records.Enqueue(ctx, tx, row))
			}
			due, err := records.DueRows(ctx, tx, "LEGION", "LEGION-208", LaneKinds(LaneLifecycle), now)
			must(t, err)
			if len(due) != 2 {
				t.Fatalf("due rows=%+v", due)
			}
			var ok bool
			first, ok, err = records.ClaimRow(ctx, tx, due[0].ID, now, time.Minute)
			must(t, err)
			if !ok {
				t.Fatal("first lifecycle row was not claimed")
			}
		})
		inTx(t, st, func(tx pgx.Tx) {
			held, err := records.HeldRows(ctx, tx, "LEGION", "LEGION-208", now)
			must(t, err)
			want := OutboxKindListenerWakeApply
			if firstWake {
				want = OutboxKindSupervise
			}
			if len(held) != 1 || held[0].WaitsOn != first.ID || held[0].Kind != want {
				t.Fatalf("first=%+v held=%+v; want the %s row held by the lease", first, held, want)
			}
		})
	}
}
