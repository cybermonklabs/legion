// Command nextrelease writes the migration files of release N+1 that the two-build tests' next-release
// rows boot (nextRelease in packages/envoy/cmd/dispatch/twobuild_migrations_test.go): this tree's
// shipped migrations, each edited in place as a pull request edits one, declaring the file's own
// identity in the replaces line the pre-merge check requires (pgmigrate.CheckEdits).
//
//	nextrelease --store <dir> --out <dir> <names>...
//
// <dir>/migrations holds this tree's migrations, which pgmigrate.Load reads. Each <names> is a set of
// migration file names joined with commas, the set one row edits; for each, nextrelease writes
// <out>/<names>/<name>, N+1's text of each, which dispatch_next_release_build
// (packages/envoy/scripts/defs.bzl) builds release N+1 from. The text is the row's: the file's text,
// then "-- an edit of release N+1" and "-- replaces: <the file's identity>" on lines of their own.
// Beside the directory it writes <out>/<names>.left-out, the name of each baseline that covers an
// edited file, one a line, which the build leaves out of release N+1: a database N+1 migrates from
// empty then applies each edited file, where it would otherwise take the baseline's pinned rows.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("nextrelease", flag.ContinueOnError)
	flags.SetOutput(stderr)
	store := flags.String("store", "", "the store directory whose migrations directory holds this tree's migrations")
	out := flags.String("out", "", "the directory each set's edited files go into")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *store == "" || *out == "" || flags.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: nextrelease --store <dir> --out <dir> <name>[,<name>]...")
		return 2
	}
	if err := write(*store, *out, flags.Args()); err != nil {
		fmt.Fprintf(stderr, "nextrelease: %v\n", err)
		return 1
	}
	return 0
}

// write writes each set's edited files under out, and the baselines its build leaves out.
func write(store, out string, sets []string) error {
	migrations, err := pgmigrate.Load(os.DirFS(store), "migrations")
	if err != nil {
		return fmt.Errorf("load the migrations of %s: %w", store, err)
	}
	for _, set := range sets {
		dir := filepath.Join(out, set)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		editedVersions := map[int]bool{}
		for _, name := range strings.Split(set, ",") {
			index := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Name == name })
			if index < 0 {
				return fmt.Errorf("%s has no migration %s", store, name)
			}
			if err := os.WriteFile(filepath.Join(dir, name), edited(migrations[index]), 0o644); err != nil {
				return err
			}
			editedVersions[migrations[index].Version] = true
		}
		var leftOut strings.Builder
		for _, m := range migrations {
			if m.Baseline != nil && slices.ContainsFunc(m.Baseline.Covers, func(covered pgmigrate.Covered) bool { return editedVersions[covered.Version] }) {
				leftOut.WriteString(m.Name + "\n")
			}
		}
		if err := os.WriteFile(dir+".left-out", []byte(leftOut.String()), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// edited is release N+1's text of m: m's text, then the comment that marks the edit and the
// replaces line that declares m's identity.
func edited(m pgmigrate.Migration) []byte {
	return []byte(m.SQL + "\n-- an edit of release N+1\n-- replaces: " + m.Identity().String() + "\n")
}
