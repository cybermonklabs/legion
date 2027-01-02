package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
)

const (
	planProber       claim.Role = "prober"
	planProberModel             = "prober-model"
	planProberPrompt            = "# Prober\n\nProbe the change."
	planFuzzer       claim.Role = "fuzzer"
	planFuzzerPrompt            = "# Fuzzer\n\nFuzz the change."
	planFuzzerFile              = "---\ntype: testing\nmodel: " + planProberModel + "\n---\n" + planFuzzerPrompt + "\n"
)

const planRolesMigration = "_plan_roles.up.sql"

func markBuiltinRoleParts(t *testing.T, stateDir string) map[stepplan.Type]string {
	t.Helper()
	roles := stepplan.BuiltinRoles()
	markers := make(map[stepplan.Type]string)
	for _, name := range prompts.ComposedRoles() {
		role, ok := roles[string(name)]
		if !ok {
			continue
		}
		marker := "FIXTURE_BUILTIN_ROLE_" + string(name)
		writeRolePartFixture(t, stateDir, string(name)+".md", marker)
		markers[role.Type] = marker
	}
	return markers
}

func writeRolePartFixture(t *testing.T, stateDir, name, marker string) {
	t.Helper()
	path := filepath.Join(stateDir, "prompts", "roles", name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatalf("open the daemon's prompt part %s: %v", path, err)
	}
	_, writeErr := file.WriteString(marker + "\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write the role prompt fixture %s: write: %v, close: %v", path, writeErr, closeErr)
	}
}
