package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The broker's embedded set records, of 0063, whose #7055 edit changed comments alone, its first
// text, which every release of the version holds or names, and of every other file its own text,
// since the broker's pre-merge check lets an edit change a statement. It reads no database.
func TestTheBrokerRecordsTheFirstTextOf0063AndItsOwnOfTheRest(t *testing.T) {
	t.Parallel()
	set, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded set: %v", err)
	}
	if err := pgmigrate.RecordEarlierTexts(set, earlierTexts); err != nil {
		t.Fatalf("pgmigrate.RecordEarlierTexts refused the embedded set: %v", err)
	}
	const first = "a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201"
	seen := false
	for _, m := range set {
		if m.Version != 63 {
			if m.AppliedChecksum() != m.Checksum {
				t.Errorf("%s records %s, want its own text %s", m.Name, m.AppliedChecksum(), m.Checksum)
			}
			continue
		}
		seen = true
		if len(m.Replaces) == 0 || m.Replaces[0].Checksum != first || m.AppliedChecksum() != first || m.Checksum == first {
			t.Errorf("%s (own %s, replaces %v) records %s, want its first text %s", m.Name, m.Checksum, m.Replaces, m.AppliedChecksum(), first)
		}
	}
	if !seen {
		t.Error("the embedded set holds no version 63")
	}
}
