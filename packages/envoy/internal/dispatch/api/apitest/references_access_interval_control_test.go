package apitest

import (
	"bytes"
	"net/http"
	"testing"
	"time"
)

func TestReferencesAccessNormalizeRejectsUnknownTimeWithinWrite(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	world := &ReferencesAccessWorld{
		values: map[string]string{},
		marks:  []referencesAccessMark{{label: "X", at: start, event: 10}},
	}
	world.full = world
	got := world.Normalize(http.StatusOK, []byte(`{"created_at":"2026-12-25T12:00:00.500000Z"}`))
	if !bytes.Contains(got, []byte("{UNLABELLED time ")) {
		t.Fatalf("an uninventoried time inside X's write was accepted: %s", got)
	}
}
