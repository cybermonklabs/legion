package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type checkStateChangedFixture struct {
	Type      string          `json:"type"`
	CheckForm json.RawMessage `json:"check_form"`
}

func readCheckStateChangedFixture(t *testing.T) checkStateChangedFixture {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-events", "check-state-changed.json"))
	if err != nil {
		t.Fatalf("read the shared fixture of check.state_changed: %v", err)
	}
	var fixture checkStateChangedFixture
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared fixture of check.state_changed: %v", err)
	}
	if fixture.Type == "" || len(fixture.CheckForm) == 0 {
		t.Fatalf("the shared fixture of check.state_changed = %+v, want its type and check form", fixture)
	}
	return fixture
}
