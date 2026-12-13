package store

import (
	"reflect"
	"testing"
)

// The way back restores the previous schema, including its migration version. Removing any
// column drop or the version deletion makes this comparison fail.
func TestTheWayBackOfCompletedPhaseAssignment(t *testing.T) {
	t.Parallel()
	const version = 20261211074433
	current := emptyStore(t)
	migrateThrough(t, current, version)
	before := emptyStore(t)
	migrateThrough(t, before, version-1)

	conn := openWayBackConn(t, current)
	if _, err := conn.run(t, wayBackOf(t, version, "completed phase assignment"), ""); err != nil {
		t.Fatalf("run the completed phase assignment's way back: %v", err)
	}
	if got, want := schemaShape(t, current), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back changed the previous schema: extra %q; missing %q", extra, missing)
	}
}
