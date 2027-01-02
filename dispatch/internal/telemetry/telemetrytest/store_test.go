package telemetrytest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

// MigrateBase's store holds every version of the base where the change adds a file, one older than
// the base's newest included, so that file runs after the newer ones as a running store applies it;
// where the change adds none, or no base is named, the store lacks the base's two newest, so that one
// pass of the runner applies several. Control: a MigrateBase that left the base's newest out beside a
// change's older file would apply the newest too, which the row of the older file fails on.
func TestMigrateBaseHoldsTheBasesVersions(t *testing.T) {
	t.Parallel()
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil || len(migrations) < 3 {
		t.Fatalf("EmbeddedSchema = %d migrations, %v; want three or more", len(migrations), err)
	}
	names := make([]string, len(migrations))
	versions := make([]int, len(migrations))
	for index, migration := range migrations {
		names[index] = migration.Name
		versions[index] = migration.Version
	}
	newest := len(migrations) - 1
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, statement *http.Request) {
		if _, err := io.Copy(io.Discard, statement.Body); err != nil {
			t.Errorf("read a statement: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	client := eventstoreaccess.NewClient(server.URL, Schema)
	for _, row := range []struct {
		name string
		base []string
		want []int
	}{
		{"no base named", nil, versions[:newest-1]},
		{"the change adds none", names, versions[:newest-1]},
		{"the change adds the newest", names[:newest], versions[:newest]},
		{"the change adds a file older than the base's newest", slices.Delete(slices.Clone(names), newest-1, newest), slices.Delete(slices.Clone(versions), newest-1, newest)},
		{"the change adds two", names[:newest-1], versions[:newest-1]},
	} {
		applied, err := MigrateBase(t.Context(), client, row.base)
		if err != nil {
			t.Fatalf("%s: MigrateBase = %v", row.name, err)
		}
		if !slices.Equal(applied, row.want) {
			t.Errorf("%s: MigrateBase applied %d versions, want %d: lacked %v, want %v", row.name, len(applied), len(row.want), slices.DeleteFunc(slices.Clone(versions), func(version int) bool { return slices.Contains(applied, version) }), slices.DeleteFunc(slices.Clone(versions), func(version int) bool { return slices.Contains(row.want, version) }))
		}
	}
}
