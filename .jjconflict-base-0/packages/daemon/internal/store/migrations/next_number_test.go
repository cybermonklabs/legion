package migrations

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadRefusesANewMigrationNumberedAfterTheShippedSet(t *testing.T) {
	shipped, err := All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	fsys := fstest.MapFS{}
	highest := 0
	for _, migration := range shipped {
		fsys[migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
		if digits, _, _ := strings.Cut(migration.Name, "_"); len(digits) < 14 && migration.Version > highest {
			highest = migration.Version
		}
	}
	next := fmt.Sprintf("%04d_next_number.up.sql", highest+1)
	fsys[next] = &fstest.MapFile{Data: []byte("select 1;")}

	if _, err := Load(fsys); err == nil {
		t.Fatalf("Load accepted the shipped set plus %s: a branch that takes the next number passes on its own, so two open at once both take it", next)
	} else if !strings.Contains(err.Error(), next) {
		t.Errorf("Load refused the set without naming %s, the file to rename: %v", next, err)
	}
}
