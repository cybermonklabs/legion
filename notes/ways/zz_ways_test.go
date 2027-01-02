package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestZZEachPrintedWay(t *testing.T) {
	repo := newScratchRepo(t)
	files := crafted{wholeA: "select 1;\n"}
	from := repo.commit(files)
	const gone, other, moved, again, base = "0012_gone.up.sql", "0012_other.up.sql", "0020_other.up.sql", "0021_gone.up.sql", "0007_baseline.up.sql"
	goneText, otherText := "create table gone (id integer);\n", "create table other (id integer);\n"
	old := files.with(crafted{base: baselineBetween(t, from, from, files)})
	replaces := func(name, text string) string {
		return "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(text)) + "\n"
	}
	for _, row := range []struct {
		name string
		now  crafted
	}{
		{"0 nothing done", crafted{other: otherText}},
		{"1 the file of main is the same migration, with a replaces line", crafted{other: replaces(gone, goneText) + goneText}},
		{"2a the deleted file is back beside the other", crafted{other: otherText, gone: goneText}},
		{"2b the other has a new number, and the deleted file is back", crafted{moved: otherText, gone: goneText}},
		{"2c the same, and the moved file names its old self", crafted{moved: replaces(other, otherText) + otherText, gone: goneText}},
		{"3a came back under another number, its own number is free", crafted{again: goneText}},
		{"3b the same, and the deleted file is back too", crafted{again: goneText, gone: goneText}},
		{"3c the deleted file is back with no work and a replaces line", crafted{again: goneText, gone: replaces(gone, goneText) + "select 1;\n"}},
	} {
		own := repo.withMainAt(t, from)
		own.git("checkout", "-q", "-B", "main")
		own.commit(old.with(crafted{gone: goneText}))
		if row.name[0] != '3' {
			own.commit(old.with(crafted{other: otherText}))
		} else {
			own.commit(old.with(crafted{again: goneText}))
		}
		now := old.with(row.now)
		commit := own.commit(now)
		set, err := pgmigrate.Load(now.fs(), "migrations")
		if err != nil {
			t.Logf("@@ %s: the set does not load: %v", row.name, err)
			continue
		}
		newest, _ := pgmigrate.NewestBaseline(set)
		lost, err := lostMigrations(context.Background(), own.dir, &trunk{commit: commit, set: set, newest: newest})
		t.Logf("@@ %s: loads; the command calls lost: %q %v", row.name, lost, err)
	}
}
