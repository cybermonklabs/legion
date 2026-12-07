package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// 20261207091021_check_b adds the table check_b, and its way back, its header's last paragraph, takes the store
// back to the schema of the release before it.
func TestTheCheckBMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, 20261207091021-1)
	before := schemaShape(t, store)
	migrateThrough(t, store, 20261207091021)
	if !slices.Contains(schemaShape(t, store), "column check_b.id bigint NO ") {
		t.Fatalf("after 20261207091021 the store holds no column check_b.id")
	}
	block, err := migrations.WayBack(20261207091021)
	if err != nil {
		t.Fatalf("read the way back of 20261207091021: %v", err)
	}
	if _, err := openWayBackConn(t, store).run(t, block, ""); err != nil {
		t.Fatalf("run the way back of 20261207091021: %v", err)
	}
	if after := schemaShape(t, store); !slices.Equal(after, before) {
		t.Fatalf("after the way back of 20261207091021 the schema is\n%v\nwant the release before's\n%v", after, before)
	}
}
