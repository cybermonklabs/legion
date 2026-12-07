package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func TestPacedCatchUpMetadataSurvivesEncodingAndIsNotPublished(t *testing.T) {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	let := wakepace.Let{At: at, Queue: wakepace.First, Turns: 7, Class: wakepace.P0,
		P0Waiting: 4, BelowWaiting: 3, P0Run: 2, ResolvedPriority: "P0", PrioritySeq: 42,
		JoinedAt: at.Add(-time.Minute)}
	notice := Notice{Kind: "catch-up", Role: claim.RoleArchitect, CatchUp: &CatchUp{Generation: 1, Launch: 2},
		PacedAt: at, PacedFrom: at.Add(-time.Minute), PacedTurns: let.Turns, PacedLet: &let, ResendOf: 11}
	row, err := NewOutboxRow("LEGION-1", notice, at)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	back := decoded.(Notice)
	if !reflect.DeepEqual(back.PacedLet, &let) || back.PacedTurns != let.Turns {
		t.Fatalf("encoded let-out = %+v turns %d, want %+v", back.PacedLet, back.PacedTurns, let)
	}
	published, key := back.Published(22)
	if published.PacedLet != nil || !published.PacedAt.IsZero() || !published.PacedFrom.IsZero() || published.PacedTurns != 0 || key != OutboxKey(11) {
		t.Fatalf("published notice leaked pacing bookkeeping: %+v, key %s", published, key)
	}
	wire, err := json.Marshal(published)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(wire, &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"paced_let", "paced_at", "paced_from", "paced_turns"} {
		if _, found := fields[field]; found {
			t.Fatalf("published notice contains daemon bookkeeping %s: %s", field, wire)
		}
	}
	// Old rows carry only the old pacing fields, and still decode without a
	// fabricated second-queue or priority observation.
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &stored); err != nil {
		t.Fatal(err)
	}
	delete(stored, "paced_let")
	row.Payload, err = json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := DecodeOutboxPayload(row)
	if err != nil || legacy.(Notice).PacedLet != nil {
		t.Fatalf("legacy notice = %+v, %v; want no invented scheduler turn", legacy, err)
	}
}
