package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestThePrecheckIsTheBuildsOwn(t *testing.T) {
	t.Parallel()
	own, err := os.ReadFile("../../internal/store/obsolete_holds_precheck.sql")
	if err != nil {
		t.Fatal(err)
	}
	if string(own) != obsoleteHoldsPrecheck {
		t.Error("obsolete_holds_precheck.sql differs from the build's own: copy packages/daemon/internal/store/obsolete_holds_precheck.sql here")
	}
}

func TestTheManifestHoldsTheMigrationsThatItReviewed(t *testing.T) {
	t.Parallel()
	m, err := loadManifest(reviewedJSON)
	if err != nil {
		t.Fatal(err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string][]string{}
	for _, migration := range all {
		digests[migrationName(migration)] = append(digests[migrationName(migration)], migrationDigest(migration))
	}
	for _, reviewed := range m.Migrations {
		if !slices.Contains(digests[reviewed.Name], reviewed.SHA256) {
			t.Errorf("reviewed.json reviews %s with the sha256 %s, and the build has it with %q", reviewed.Name, reviewed.SHA256, digests[reviewed.Name])
		}
	}
}

func unreviewedMigrations(t *testing.T) (added []any) {
	t.Helper()
	m, err := loadManifest(reviewedJSON)
	if err != nil {
		t.Fatal(err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		name, digest := migrationName(migration), migrationDigest(migration)
		if _, same := m.reviewed(name, digest); migration.Version > oldStoreVersion && !same {
			added = append(added, map[string]any{"name": name, "sha256": digest, "effect": "adds"})
		}
	}
	return added
}

func TestADigestKeepsItsValueUnderANewNumberAndNewComments(t *testing.T) {
	t.Parallel()
	was := migrations.Migration{Name: "20260101000000_a_change.up.sql", SQL: "-- why\nselect 1;\n  -- more\nselect 2;\n"}
	is := migrations.Migration{Name: "20270101000000_a_change.up.sql", SQL: "-- another why\n-- 20260101000000\nselect 1;\nselect 2;\n"}
	other := migrations.Migration{Name: is.Name, SQL: "select 1;\nselect 3;\n"}
	if migrationName(was) != "a_change" || migrationName(was) != migrationName(is) || migrationDigest(was) != migrationDigest(is) {
		t.Error("a new number or new comments change what the manifest compares")
	}
	if migrationDigest(is) == migrationDigest(other) {
		t.Error("another statement keeps the digest")
	}
}

func TestAnIncompleteManifestDoesNotLoad(t *testing.T) {
	t.Parallel()
	const digest = `"0000000000000000000000000000000000000000000000000000000000000000"`
	for name, c := range map[string]struct{ manifest, says string }{
		"no reason": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","verdict":"UNSURE"}]}`,
			"no reason"},
		"an unknown verdict": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"fine"}]}`,
			"unknown verdict"},
		"a change that its migration does not name": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":"adds"}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"UNSURE"}]}`,
			"the migration m does not name its change a"},
		"an unknown group": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","match":{"kind":"x"},"migration":"m","reason":"r","verdict":"UNSURE"}]}`,
			"which is no group of t"},
		"an unknown field": {`{"migration":[]}`, "unknown field"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadManifest([]byte(c.manifest)); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("error %v; want one that says %q", err, c.says)
			}
		})
	}
}
