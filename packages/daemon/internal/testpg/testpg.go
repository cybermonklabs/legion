package testpg

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// WithEarlierTaskStorage runs a predecessor's SQL between the task cutover's way back and reapplication.
// The named view columns come after the cutover, so their way back runs first and they are applied again last.
func WithEarlierTaskStorage(t *testing.T, sql string) string {
	t.Helper()
	versions := []int{migrations.RetainedViewColumns, migrations.RetainedTaskHistory}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var back, forward []string
	for _, version := range versions {
		block, err := migrations.WayBack(version)
		if err != nil {
			t.Fatal(err)
		}
		back = append(back, block)
		at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
		if at < 0 {
			t.Fatalf("no embedded migration has the version %d", version)
		}
		forward = append([]string{fmt.Sprintf("begin;\n%s\ninsert into schema_version (version) values (%d);\ncommit;", all[at].SQL, version)}, forward...)
	}
	return strings.Join(back, "\n") + "\n" + sql + "\n" + strings.Join(forward, "\n")
}
