package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func wayBackOf(t *testing.T, suffix string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if !strings.HasSuffix(migration.Name, suffix) {
			continue
		}
		block, err := migrations.WayBack(migration.Version)
		if err != nil {
			t.Fatalf("read the way back of %s: %v", migration.Name, err)
		}
		return block
	}
	t.Fatalf("no embedded migration ends %s", suffix)
	return ""
}
