package testpg

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

// WithEarlierTaskStorage runs a predecessor's SQL between the task cutover's way back and reapplication.
func WithEarlierTaskStorage(t *testing.T, sql string) string {
	t.Helper()
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version == migrations.RetainedTaskHistory {
			return fmt.Sprintf("%s\n%s\nbegin;\n%s\ninsert into schema_version (version) values (%d);\ncommit;", back, sql, m.SQL, m.Version)
		}
	}
	t.Fatalf("no embedded migration has the version %d", migrations.RetainedTaskHistory)
	return ""
}
