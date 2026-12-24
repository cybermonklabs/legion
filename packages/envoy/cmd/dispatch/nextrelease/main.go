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

func edited(m pgmigrate.Migration) []byte {
	return []byte(m.SQL + "\n-- an edit of release N+1\n-- replaces: " + m.Identity().String() + "\n")
}
