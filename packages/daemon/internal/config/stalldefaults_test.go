package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type stallDefaults struct {
	CallGraceMs            int64                `json:"callGraceMs"`
	CallBoundMs            int64                `json:"callBoundMs"`
	StepMs                 int64                `json:"stepMs"`
	DeclaredDeadlineMostMs int64                `json:"declaredDeadlineMostMs"`
	CallBoundMsByRole      map[claim.Role]int64 `json:"callBoundMsByRole"`
}

const publishedWatchdogContract = "docs/site/src/content/docs/legion/running-legion.md"

func TestStallDefaultsGolden(t *testing.T) {
	path := filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", "stall-defaults.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read watchdog contract table transcribed from %s: %v", publishedWatchdogContract, err)
	}
	var want stallDefaults
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}

	byRole := make(map[claim.Role]int64, len(RoleConfigRoles))
	for _, role := range RoleConfigRoles {
		byRole[role] = StallCallBoundFor(role).Milliseconds()
	}
	got := stallDefaults{
		CallGraceMs:            StallCallGrace.Milliseconds(),
		CallBoundMs:            StallCallBoundFor("").Milliseconds(),
		StepMs:                 StallStep.Milliseconds(),
		DeclaredDeadlineMostMs: StallDeclaredDeadlineCap.Milliseconds(),
		CallBoundMsByRole:      byRole,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("watchdog defaults differ from %s:\n got %+v\nwant %+v", publishedWatchdogContract, got, want)
	}
}
