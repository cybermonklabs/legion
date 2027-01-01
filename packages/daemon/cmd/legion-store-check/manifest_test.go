package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func TestThePrecheckNamesEachStopOfItsMigrationAndNoOther(t *testing.T) {
	t.Parallel()
	all, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	stops := map[string]bool{}
	for _, migration := range all {
		if migrationName(migration) == obsoleteHolds {
			for _, stop := range regexp.MustCompile(`raise exception '([^':]+):`).FindAllStringSubmatch(migration.SQL, -1) {
				stops[stop[1]] = false
			}
		}
	}
	if len(stops) == 0 {
		t.Fatal("the migration obsolete_holds stops at nothing")
	}
	for _, named := range regexp.MustCompile(`'((?:obsolete hold|inconsistent obsolete hold|plan of)[^']*)'`).FindAllStringSubmatch(obsoleteHoldsPrecheck, -1) {
		if _, stop := stops[named[1]]; !stop {
			t.Errorf("the precheck names %q, at which the migration does not stop", named[1])
		}
		stops[named[1]] = true
	}
	for stop, named := range stops {
		if !named {
			t.Errorf("the migration stops at %q, which the precheck does not name", stop)
		}
	}
}

func TestTheManifestHoldsTheMigrationsThatItReviewed(t *testing.T) {
	t.Parallel()
	m, err := loadManifest(reviewedJSON)
	if err != nil {
		t.Fatal(err)
	}
	all, err := store.Migrations()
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

func newMigrations(t *testing.T) (count int) {
	t.Helper()
	all, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if migration.Version > oldStoreVersion {
			count++
		}
	}
	return count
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
		"no reason": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","verdict":"no longer needed"}]}`,
			"no reason"},
		"an unknown verdict": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"fine"}]}`,
			"unknown verdict"},
		"a change that its migration does not name": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":"adds"}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"the migration m does not name its change a"},
		"an unknown group": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","match":{"kind":"x"},"migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"which is no group of t"},
		"a hold without the evidence that it needs": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"hold"}]}`,
			"must name the evidence that it needs"},
		"a change without its two values": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"changed","columns":["c"],"migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"from which value to which value"},
		"a row kept nowhere": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"kept elsewhere"}]}`,
			"not where the store then holds it"},
		"an entry that rests on nothing": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"lets its rows go and rests on nothing"},
		"an entry that rests on rows without a condition": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed","basis":"rows"}]}`,
			"must have a condition that they meet"},
		"an entry that cites no decision": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed","basis":"decision"}]}`,
			"must cite the decision on which it rests"},
		"an entry that cites no source": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed","basis":"source"}]}`,
			"must cite the source on which it rests"},
		"a hold that rests on a decision": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"hold","evidence":"e","basis":"decision","cites":"c"}]}`,
			"holds its rows, so it rests on nothing"},
		"an unread kind that does not hold": {`{"unread":[{"name":"k","reason":"r","verdict":"no longer needed"}]}`, "the unread entry k does not hold"},
		"an unknown field":                  {`{"migration":[]}`, "unknown field"},
		"a protected class without a line":  {`{}`, "no line says which rows are the pauses"},
		"a protected class in a table that another one takes over": {`{"maps":{"tables":{"project_pauses":"pauses"}},"classes":[{"name":"pauses","table":"project_pauses","where":"true","source":"s","control":{}}]}`,
			"the pauses are in project_pauses, which another table takes over"},
		"a protected class without a control row": {`{"classes":[{"name":"pauses","table":"project_pauses","where":"true","source":"s"}]}`,
			"lacks its name, table, condition, source or control row"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadManifest([]byte(c.manifest)); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("error %v; want one that says %q", err, c.says)
			}
		})
	}
}
