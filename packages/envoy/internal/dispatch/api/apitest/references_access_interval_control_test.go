package apitest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestReferencesAccessIntervalCannotEraseScalarChanges(t *testing.T) {
	start := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	world := &ReferencesAccessWorld{
		values: map[string]string{},
		marks: []referencesAccessMark{{label: "X", at: start, event: 10}},
		end: referencesAccessMark{at: start.Add(time.Second), event: 13},
	}
	world.full = world
	first := start.Add(time.Millisecond).Format(time.RFC3339Nano)
	second := start.Add(2 * time.Millisecond).Format(time.RFC3339Nano)
	body := func(made, edge string, seq int) []byte {
		t.Helper()
		encoded, err := json.Marshal(map[string]any{
			"node": map[string]any{"made_at": made},
			"edges": []map[string]any{{"created_at": edge, "source_seq": seq}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	original := world.Normalize(http.StatusOK, body(first, second, 11))
	if bytes.Equal(original, world.Normalize(http.StatusOK, body(first, first, 11))) {
		t.Error("replacing the distinct spec timestamp with the issue timestamp erased the difference")
	}
	if bytes.Equal(original, world.Normalize(http.StatusOK, body(first, second, 12))) {
		t.Error("replacing one event number with a distinct number erased the difference")
	}
	unknown := world.Normalize(http.StatusOK, body(first, start.Add(3*time.Millisecond).Format(time.RFC3339Nano), 11))
	if !bytes.Contains(unknown, []byte("{UNLABELLED")) {
		t.Error("an unrecorded in-interval timestamp was accepted")
	}
}
