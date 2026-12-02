package migrations

import (
	"strings"
	"testing"
)

// No migration above the task copies' TaskCopies but the outbox kinds' OutboxKinds writes
// outbox_kind_check. OutboxKinds replaced the check with a foreign key to the table outbox_kinds,
// so a migration that adds a kind inserts its one row into that table. One that wrote the check
// again would stand it beside the foreign key, and a store that recorded OutboxKinds still applies
// such a migration of a lower version when it lands later, since Migrate applies every unrecorded
// migration: over a pending row of a kind its list leaves out, the upgrade fails (23514), and over
// none, the store ends with the check and the key both standing. What a migration writes is read
// from its statements alone: its header and every other "--" comment line are stripped first.
func TestNoMigrationAboveTheTaskCopiesButTheOutboxKindsWritesTheKindCheck(t *testing.T) {
	all, err := All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version <= TaskCopies || migration.Version == OutboxKinds {
			continue
		}
		if strings.Contains(statements(migration.SQL), "outbox_kind_check") {
			t.Errorf("%s writes outbox_kind_check, which %d replaced with a foreign key to outbox_kinds:"+
				" a migration that adds a kind inserts its row instead, insert into outbox_kinds (kind) values ('<kind>') on conflict do nothing",
				migration.Name, OutboxKinds)
		}
	}
}

// statements is sql without its comment lines, the header's among them.
func statements(sql string) string {
	var kept []string
	for _, line := range strings.Split(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
