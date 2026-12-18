package storetest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// A nonempty explicit directory is serverSearch.programs' only candidate, before all discovery.
// Otherwise it takes the first supported pair from PATH, pg_config --bindir, then installed majors,
// newest first. Each row supplies stand-in programs under its own root without changing the
// machine's PATH or installed files. The explicit rows include valid alternatives that cannot
// replace the selected pair.
// A row with no want finds no pair and wants no programs and a serverUnavailable, which ownServer
// skips its test with outside CI. That error names the path of each program of named, with the
// line the program printed where it printed one. Where the row's pg_config fails, the error also
// names that pg_config's path and what it wrote to stderr. The test checks these facts, not how
// the error words or punctuates them.
func TestServerProgramsTakesOneDirectorysPairOfOneSupportedMajor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// programs is each directory under the row's root and the programs in it, each with the
		// line it prints for --version.
		programs map[string]map[string]string
		// directory is the only candidate when nonempty, relative to the row's root.
		directory string
		// fails is a program under the root whose --version command fails.
		fails string
		// path is the directories under the root the search's PATH holds, in order.
		path []string
		// pgConfig is the directory under the root that a pg_config on the PATH prints for
		// --bindir, or "" for no pg_config unless pgConfigError supplies a failure.
		pgConfig string
		// pgConfigError makes pg_config print this error to stderr and exit 1 for --bindir.
		pgConfigError string
		// want is the directory under the root whose initdb and postgres the search takes, or ""
		// for none.
		want string
		// named is the programs under the root that the serverUnavailable of a row with no want
		// names as tried.
		named []string
	}{
		{
			name: "the explicit pair wins over supported PATH pg_config and installed pairs",
			programs: map[string]map[string]string{
				"selected/bin": serverPair("18.1", "18.2"),
				"usr/bin":      serverPair("17.6", "17.6"),
				"config/bin":   serverPair("19.1", "19.1"),
				"lib/20/bin":   serverPair("20.1", "20.1"),
			},
			directory: "selected/bin",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			want:      "selected/bin",
		},
		{
			name: "an explicit pair at the supported floor wins over a newer installed pair",
			programs: map[string]map[string]string{
				"selected/bin": serverPair("17.6", "17.6"),
				"lib/18/bin":   serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			want:      "selected/bin",
		},
		{
			name: "a missing explicit directory cannot fall back to discovered pairs",
			programs: map[string]map[string]string{
				"usr/bin":    serverPair("17.6", "17.6"),
				"config/bin": serverPair("19.1", "19.1"),
				"lib/18/bin": serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			named:     []string{"selected/bin/initdb", "selected/bin/postgres"},
		},
		{
			name: "an explicit directory without initdb cannot fall back to discovered pairs",
			programs: map[string]map[string]string{
				"selected/bin": {"postgres": "postgres (PostgreSQL) 18.1"},
				"usr/bin":      serverPair("17.6", "17.6"),
				"config/bin":   serverPair("19.1", "19.1"),
				"lib/18/bin":   serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			named:     []string{"selected/bin/initdb", "selected/bin/postgres"},
		},
		{
			name: "an explicit directory without postgres cannot fall back to discovered pairs",
			programs: map[string]map[string]string{
				"selected/bin": {"initdb": "initdb (PostgreSQL) 18.1"},
				"usr/bin":      serverPair("17.6", "17.6"),
				"config/bin":   serverPair("19.1", "19.1"),
				"lib/18/bin":   serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			named:     []string{"selected/bin/initdb", "selected/bin/postgres"},
		},
		{
			name: "an explicit initdb whose version command fails cannot fall back",
			programs: map[string]map[string]string{
				"selected/bin": {"postgres": "postgres (PostgreSQL) 18.1"},
				"usr/bin":      serverPair("17.6", "17.6"),
				"config/bin":   serverPair("19.1", "19.1"),
				"lib/18/bin":   serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			fails:     "selected/bin/initdb",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			named:     []string{"selected/bin/initdb", "selected/bin/postgres"},
		},
		{
			name: "an explicit postgres whose version command fails cannot fall back",
			programs: map[string]map[string]string{
				"selected/bin": {"initdb": "initdb (PostgreSQL) 18.1"},
				"usr/bin":      serverPair("17.6", "17.6"),
				"config/bin":   serverPair("19.1", "19.1"),
				"lib/18/bin":   serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			fails:     "selected/bin/postgres",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			named:     []string{"selected/bin/initdb", "selected/bin/postgres"},
		},
		{
			name: "an explicit pair below the supported floor cannot fall back",
			programs: map[string]map[string]string{
				"selected/bin": serverPair("16.10", "16.10"),
				"usr/bin":      serverPair("17.6", "17.6"),
				"config/bin":   serverPair("19.1", "19.1"),
				"lib/18/bin":   serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			named:     []string{"selected/bin/initdb", "selected/bin/postgres"},
		},
		{
			name: "an explicit pair with mixed majors cannot fall back",
			programs: map[string]map[string]string{
				"selected/bin": serverPair("18.1", "17.6"),
				"usr/bin":      serverPair("17.6", "17.6"),
				"config/bin":   serverPair("19.1", "19.1"),
				"lib/18/bin":   serverPair("18.1", "18.1"),
			},
			directory: "selected/bin",
			path:      []string{"usr/bin"},
			pgConfig:  "config/bin",
			named:     []string{"selected/bin/initdb", "selected/bin/postgres"},
		},
		{
			name:     "an older pg_config directory does not hide a newer installed pair",
			programs: map[string]map[string]string{"lib/16/bin": serverPair("16.10", "16.10"), "lib/18/bin": serverPair("18.1", "18.1")},
			pgConfig: "lib/16/bin",
			want:     "lib/18/bin",
		},
		{
			name:          "a failed pg_config does not hide a supported installed pair",
			programs:      map[string]map[string]string{"lib/18/bin": serverPair("18.1", "18.1")},
			pgConfigError: "pg_config cannot read its installation",
			want:          "lib/18/bin",
		},
		{
			name:          "a failed pg_config is named when no supported installed pair exists",
			programs:      map[string]map[string]string{"lib/16/bin": serverPair("16.10", "16.10")},
			pgConfigError: "pg_config cannot read its installation",
			named:         []string{"lib/16/bin/initdb", "lib/16/bin/postgres"},
		},
		{
			name:     "an older PATH pair does not hide a newer installed pair",
			programs: map[string]map[string]string{"usr/bin": serverPair("16.10", "16.10"), "lib/18/bin": serverPair("18.1", "18.1")},
			path:     []string{"usr/bin"},
			want:     "lib/18/bin",
		},
		{
			name:     "a supported PATH pair is taken before an installed one",
			programs: map[string]map[string]string{"usr/local/bin": serverPair("17.6", "17.6"), "lib/18/bin": serverPair("18.1", "18.1")},
			path:     []string{"usr/local/bin"},
			want:     "usr/local/bin",
		},
		{
			name:     "a supported pg_config directory off the PATH is taken before an installed one",
			programs: map[string]map[string]string{"opt/pgsql-17/bin": serverPair("17.6", "17.6"), "lib/18/bin": serverPair("18.1", "18.1")},
			pgConfig: "opt/pgsql-17/bin",
			want:     "opt/pgsql-17/bin",
		},
		{
			name:     "the newest installed major is taken first",
			programs: map[string]map[string]string{"lib/17/bin": serverPair("17.6", "17.6"), "lib/18/bin": serverPair("18.1", "18.1")},
			want:     "lib/18/bin",
		},
		{
			name: "an installed initdb with no postgres beside it is passed over",
			programs: map[string]map[string]string{
				"lib/18/bin": {"initdb": "initdb (PostgreSQL) 18.1"},
				"lib/17/bin": serverPair("17.6", "17.6"),
			},
			want: "lib/17/bin",
		},
		{
			name:     "an installed initdb and postgres of two majors are passed over",
			programs: map[string]map[string]string{"lib/18/bin": serverPair("17.6", "18.1"), "lib/17/bin": serverPair("17.6", "17.6")},
			want:     "lib/17/bin",
		},
		{
			name: "an initdb and a postgres from two PATH directories are no pair",
			programs: map[string]map[string]string{
				"usr/local/bin": {"initdb": "initdb (PostgreSQL) 18.1"},
				"usr/bin":       {"postgres": "postgres (PostgreSQL) 18.1"},
			},
			path:  []string{"usr/local/bin", "usr/bin"},
			named: []string{"usr/local/bin/initdb", "usr/local/bin/postgres"},
		},
		{
			name:     "only an older major is unavailable, naming each pair tried",
			programs: map[string]map[string]string{"usr/bin": serverPair("16.10", "16.10"), "lib/16/bin": serverPair("16.10", "16.10")},
			path:     []string{"usr/bin"},
			pgConfig: "lib/16/bin",
			named:    []string{"usr/bin/initdb", "usr/bin/postgres", "lib/16/bin/initdb", "lib/16/bin/postgres"},
		},
		{
			name: "no PostgreSQL at all is unavailable",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for directory, programs := range row.programs {
				for name, line := range programs {
					writeStandIn(t, filepath.Join(root, directory), name, "--version", line, false)
				}
			}
			if row.fails != "" {
				writeStandIn(t, filepath.Dir(filepath.Join(root, row.fails)), filepath.Base(row.fails), "--version", "cannot read server version", true)
			}
			path := row.path
			if row.pgConfig != "" || row.pgConfigError != "" {
				line := filepath.Join(root, row.pgConfig)
				if row.pgConfigError != "" {
					line = row.pgConfigError
				}
				writeStandIn(t, filepath.Join(root, "config"), "pg_config", "--bindir", line, row.pgConfigError != "")
				path = slices.Concat(row.path, []string{"config"})
			}
			search := serverSearch{lookPath: lookPathIn(root, path), libraries: filepath.Join(root, "lib")}
			if row.directory != "" {
				search.directory = filepath.Join(root, row.directory)
			}
			initdb, postgres, err := search.programs()
			if row.want != "" {
				wantInitdb, wantPostgres := filepath.Join(root, row.want, "initdb"), filepath.Join(root, row.want, "postgres")
				if err != nil || initdb != wantInitdb || postgres != wantPostgres {
					t.Fatalf("the search answered %q, %q, %v; want %q and %q", initdb, postgres, err, wantInitdb, wantPostgres)
				}
				return
			}
			var unavailable serverUnavailable
			if !errors.As(err, &unavailable) || initdb != "" || postgres != "" {
				t.Fatalf("the search answered %q, %q, %v; want no programs and a serverUnavailable, which ownServer skips its test with outside CI", initdb, postgres, err)
			}
			if row.pgConfigError != "" {
				pgConfig := filepath.Join(root, "config", "pg_config")
				if !strings.Contains(err.Error(), pgConfig) || !strings.Contains(err.Error(), row.pgConfigError) {
					t.Errorf("the serverUnavailable %q does not name %s and what it wrote to stderr, %q", err, pgConfig, row.pgConfigError)
				}
			}
			for _, program := range row.named {
				path := filepath.Join(root, program)
				if !strings.Contains(err.Error(), path) {
					t.Errorf("the serverUnavailable %q does not name %s as tried", err, path)
				}
				if line, ok := row.programs[filepath.Dir(program)][filepath.Base(program)]; ok && !strings.Contains(err.Error(), line) {
					t.Errorf("the serverUnavailable %q does not hold %q, the line %s printed", err, line, path)
				}
			}
		})
	}
}

// serverPair is the lines a stand-in initdb and postgres print for --version, of the versions
// given.
func serverPair(initdb, postgres string) map[string]string {
	return map[string]string{"initdb": "initdb (PostgreSQL) " + initdb, "postgres": "postgres (PostgreSQL) " + postgres}
}

// writeStandIn writes the program name into directory: a script that prints line where its one
// argument is argument, and fails otherwise. With fails, it prints to stderr and exits 1.
func writeStandIn(t *testing.T, directory, name, argument, line string, fails bool) {
	t.Helper()
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\n[ \"$*\" = %s ] || exit 2\necho '%s'", argument, strings.ReplaceAll(line, "'", `'\''`))
	if fails {
		script += " >&2\nexit 1"
	}
	script += "\n"
	if err := testexec.WriteFile(filepath.Join(directory, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// lookPathIn is serverSearch's lookPath over directories under root, in order, as exec.LookPath
// searches the PATH: the first executable file of the name.
func lookPathIn(root string, directories []string) func(string) (string, error) {
	return func(file string) (string, error) {
		for _, directory := range directories {
			if path, err := exec.LookPath(filepath.Join(root, directory, file)); err == nil {
				return path, nil
			}
		}
		return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
	}
}
