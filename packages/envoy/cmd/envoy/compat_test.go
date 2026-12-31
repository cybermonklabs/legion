package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clikit/compat"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// compatTable gives envoy's migration table to the compatibility diff. compat.Row wants each form
// as a whole command line, so the old form gets the program name.
func compatTable(table []migrationRow) []compat.Row {
	rows := make([]compat.Row, 0, len(table))
	for _, row := range table {
		rows = append(rows, compat.Row{Old: "envoy " + row.Old, Class: compat.Class(row.Class), New: row.Replacements})
	}
	return rows
}

func liveCatalogue(t *testing.T) *compat.Catalogue {
	t.Helper()
	catalogue, err := compat.FromProgram(newProgram(migration))
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

// TestCompatibilityDiff is spec check c-review-gate part (1) for envoy. Before envoy's first Go
// release it checks the live catalogue against the migration table. After that release, a CI step
// passes the catalogue of each supported release in COMPAT_RELEASED_CATALOGUES (NAME=PATH entries
// separated by the list separator), and the head is compared with each. The diff is logged and,
// under Bazel, written to compat-diff-envoy.txt in the test's undeclared outputs.
//
//	go test ./cmd/envoy -run '^TestCompatibilityDiff$' -v
func TestCompatibilityDiff(t *testing.T) {
	t.Parallel()
	releases, err := compat.LoadReleases(os.Getenv("COMPAT_RELEASED_CATALOGUES"))
	if err != nil {
		t.Fatal(err)
	}
	results := compat.Verify(t, compat.Input{
		Head: liveCatalogue(t), Table: compatTable(migration), Releases: releases,
		RecordDir: os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"),
	})
	if len(releases) == 0 && len(results.Reports) == 1 {
		forms := 0
		for _, row := range migration {
			forms += max(len(row.Replacements), 1)
		}
		if checked := len(results.Reports[0].Checked); checked != forms {
			t.Errorf("checked %d forms, and the %d rows hold %d: UNKNOWN", checked, len(migration), forms)
		}
	}
}

// TestCompatibilityDiffReadsTheBuiltProgramsCatalogue shows that the catalogue the diff reads in
// the process is the one that the built envoy prints.
func TestCompatibilityDiffReadsTheBuiltProgramsCatalogue(t *testing.T) {
	t.Parallel()
	output, err := frameCall(t, cmdtest.Build(t, "envoy"), "help", "--json")
	if err != nil {
		t.Fatal(err)
	}
	built, err := compat.Decode([]byte(output))
	if err != nil {
		t.Fatal(err)
	}
	if live := liveCatalogue(t); built.ContractDigest != live.ContractDigest || len(built.Commands) != len(live.Commands) {
		t.Fatalf("the built envoy prints contract_digest %s with %d commands; the process gives %s with %d",
			built.ContractDigest, len(built.Commands), live.ContractDigest, len(live.Commands))
	}
}

// TestCompatibilityDiffTableControls breaks a promise of the migration table in a scratch copy of
// envoy's catalogue: part (1) must fail and name the row.
func TestCompatibilityDiffTableControls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plant func(*compat.Catalogue)
		want  string
	}{
		{"config view loses its path field", func(c *compat.Catalogue) {
			view := c.Command("config", "view")
			view.OutputFields = slices.DeleteFunc(slices.Clone(view.OutputFields), func(field string) bool { return field == "path" })
		}, `output-field-removed "config view" path`},
		{"session list gains a required flag", func(c *compat.Catalogue) {
			list := c.Command("session", "list")
			list.Flags = append(list.Flags, compat.Flag{Name: "planted", Type: "string", Required: true})
		}, `flag-required "session list" --planted`},
		{"role view is gone", func(c *compat.Catalogue) {
			c.Commands = slices.DeleteFunc(c.Commands, func(cmd compat.Command) bool { return strings.Join(cmd.Path, " ") == "role view" })
		}, `path-removed "role view"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := liveCatalogue(t).Clone()
			tc.plant(scratch)
			report := compat.CheckTable(scratch, compatTable(migration))
			var got []string
			for _, change := range report.Breaking {
				got = append(got, change.String())
			}
			if !report.Failed() || !slices.Contains(got, tc.want) {
				t.Fatalf("the plant passed part (1) or missed %s:\n%s", tc.want, report.Text(nil))
			}
			t.Logf("caught %q", got)
		})
	}
}

// TestCompatibilityDiffPartTwo is spec check c-review-gate part (2) on a scratch copy of envoy's
// catalogue, with the head as the baseline. A new required flag, a smaller set of accepted values,
// a removed output field and a changed exit code each fail when no row of the migration table names
// them and pass when one does; a new optional flag passes. envoy declares no flag with listed
// values, so the smaller set gives the free --machine of session list one accepted value. The
// negative control plants the smaller set on a table with no row: the diff fails.
func TestCompatibilityDiffPartTwo(t *testing.T) {
	t.Parallel()
	head := liveCatalogue(t)
	table := compatTable(migration)
	for _, tc := range []struct {
		name  string
		plant func(*compat.Catalogue)
		old   string
		fails bool
	}{
		{"new required flag", func(c *compat.Catalogue) {
			list := c.Command("session", "list")
			list.Flags = append(list.Flags, compat.Flag{Name: "planted", Type: "string", Required: true})
		}, "envoy session list", true},
		{"smaller set of accepted values", func(c *compat.Catalogue) {
			c.Command("session", "list").Flag("machine").Values = []string{"box-1"}
		}, "envoy session list --machine ID", true},
		{"removed output field", func(c *compat.Catalogue) {
			view := c.Command("config", "view")
			view.OutputFields = slices.DeleteFunc(slices.Clone(view.OutputFields), func(field string) bool { return field == "path" })
		}, "envoy config view --fields path", true},
		{"changed exit code", func(c *compat.Catalogue) {
			send := c.Command("session", "send")
			at := slices.IndexFunc(send.ExitCodes, func(exit clikit.Exit) bool { return exit.Code == 75 })
			send.ExitCodes[at].Code = 76
		}, "envoy session send SESSION --message-file -", true},
		{"new optional flag", func(c *compat.Catalogue) {
			list := c.Command("session", "list")
			list.Flags = append(list.Flags, compat.Flag{Name: "planted", Type: "string"})
		}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := head.Clone()
			tc.plant(scratch)
			bare := compat.Diff(head, scratch, table)
			if bare.Failed() != tc.fails {
				t.Fatalf("failed %t, want %t:\n%s", bare.Failed(), tc.fails, bare.Text(table))
			}
			if !tc.fails {
				t.Logf("passes; additive changes %d", len(bare.Additive))
				return
			}
			named := append(slices.Clone(table), compat.Row{Old: tc.old, Class: compat.Retired, New: []string{tc.old + " --json"}})
			for _, change := range bare.Breaking {
				named[len(named)-1].Names = append(named[len(named)-1].Names, change.Key)
			}
			if report := compat.Diff(head, scratch, named); report.Failed() {
				t.Fatalf("a row that names each change still fails:\n%s", report.Text(named))
			}
			t.Logf("fails with no row:\n%s", bare.Text(table))
		})
	}

	scratch := head.Clone()
	scratch.Command("session", "list").Flag("machine").Values = []string{"box-1"}
	if negative := compat.Diff(head, scratch, nil); !negative.Failed() {
		t.Fatalf("negative control: a smaller set of accepted values on a table with no row passed:\n%s", negative.Text(nil))
	}
}
