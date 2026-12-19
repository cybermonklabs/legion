package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// broker0063FirstText is the checksum of 0063_oauth_refresh_tokens_redeemable.up.sql's first
// text, which its one replaces line names and every release of the version holds or names.
const broker0063FirstText = "a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201"

// A broker database Migrate creates from empty records 0063's first text as applied, so a release
// before #7055's comment edit of it boots on that database, and 0001's own text.
func TestAFreshBrokerDatabaseRecordsTheFirstTextOf0063(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	set, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		version int
		applied string
	}{{63, broker0063FirstText}, {1, set[0].Checksum}} {
		var applied string
		if err := s.Pool.QueryRow(ctx, "select applied_checksum from broker_schema_migrations where version = $1", want.version).Scan(&applied); err != nil {
			t.Fatalf("read the row of version %d: %v", want.version, err)
		}
		if applied != want.applied {
			t.Errorf("version %d records the applied text %s, want %s", want.version, applied, want.applied)
		}
	}
}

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
	const first = broker0063FirstText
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
