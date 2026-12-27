package main

import "testing"

func TestAConcurrentBuildCannotPassWithNoTableWitness(t *testing.T) {
	t.Parallel()
	table := savedTable(101, "existing")
	catalog := savedCatalog{relations: map[uint32]savedRelation{table.OID: table}}
	for _, row := range []struct {
		name       string
		tag        string
		facts      migrationFacts
		wantUnseen bool
	}{
		{"build_without_table_or_index", buildTag, migrationFacts{}, true},
		{"drop_of_absent_index", "DROP INDEX", migrationFacts{}, false},
		{"build_with_live_table_lock", buildTag, migrationFacts{Transactions: heldInOneTransaction(existingLock{table, shareUpdateExclusive})}, false},
		{"build_with_created_index", buildTag, migrationFacts{Indexes: []indexChange{{OID: 102, TableOID: table.OID, Created: true}}}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := unseenBuild([]witnessRow{{Tag: row.tag}}, row.facts, catalog); got != row.wantUnseen {
				t.Errorf("the operation has no table witness = %t, want %t", got, row.wantUnseen)
			}
		})
	}
}
