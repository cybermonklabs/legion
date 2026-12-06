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
	turns := let.Turns
	notice := Notice{Kind: "catch-up", Role: claim.RoleArchitect, CatchUp: &CatchUp{Generation: 1, Launch: 2},
		PacedAt: at, PacedFrom: at.Add(-time.Minute), PacedTurns: &turns, PacedLet: &let, ResendOf: 11}
	row, err := NewOutboxRow("LEGION-1", notice, at)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	back := decoded.(Notice)
	if !reflect.DeepEqual(back.PacedLet, &let) || back.PacedTurns == nil || *back.PacedTurns != let.Turns {
		t.Fatalf("encoded let-out = %+v turns %v, want %+v", back.PacedLet, back.PacedTurns, let)
	}
	published, key := back.Published(22)
	if published.PacedLet != nil || !published.PacedAt.IsZero() || !published.PacedFrom.IsZero() || published.PacedTurns != nil || key != OutboxKey(11) {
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

// A recorded count of zero turns is kept as recorded, apart from a count never written: a typed
// notice re-encoded for a re-held copy writes paced_turns 0 again, where a row a release before
// the count wrote decodes with none (Notice.PacedTurns).
func TestARecordedZeroTurnCountSurvivesReEncodingApartFromNoCount(t *testing.T) {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	zero := 0
	for _, tc := range []struct {
		name  string
		turns *int
	}{
		{name: "recorded zero", turns: &zero},
		{name: "no count", turns: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := Notice{Kind: "catch-up", Role: claim.RoleArchitect, CatchUp: &CatchUp{Generation: 1, Launch: 2},
				PacedAt: at, PacedFrom: at.Add(-time.Minute), PacedTurns: tc.turns}
			row, err := NewOutboxRow("LEGION-1", notice, at)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			back := decoded.(Notice).PacedTurns
			if (back == nil) != (tc.turns == nil) || back != nil && *back != *tc.turns {
				t.Fatalf("decoded turns = %v, want %v", back, tc.turns)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			if _, written := fields["paced_turns"]; written != (tc.turns != nil) {
				t.Fatalf("payload %s writes paced_turns %t, want %t", row.Payload, written, tc.turns != nil)
			}
		})
	}
}
