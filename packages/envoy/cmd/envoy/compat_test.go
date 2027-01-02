package main

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clikit/compat"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

func liveCatalogue(t *testing.T) *compat.Catalogue {
	t.Helper()
	catalogue, err := compat.FromProgram(newProgram(migration))
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

// specTableRows is the spec's migration table (the fixed file testdata/migration/table.json) as the
// rows the compatibility diff reads, and as the rows a catalogue lists.
func specTableRows(t *testing.T) ([]compat.Row, []clikit.MigrationRow) {
	t.Helper()
	var rows []compat.Row
	var listed []clikit.MigrationRow
	for _, row := range specMigration(t).Rows {
		rows = append(rows, compat.Row{Old: row.Old, Class: compat.Class(row.Class), New: slices.Clone(row.New), Note: row.Note})
		listed = append(listed, clikit.MigrationRow{Old: row.Old, Class: clikit.MigrationClass(row.Class), New: slices.Clone(row.New), Note: row.Note})
	}
	return rows, listed
}

// TestCompatibilityDiff is spec check c-review-gate part (1) for envoy. Before envoy's first Go
// release it checks the live catalogue against the spec's migration table, read from the fixed file
// testdata/migration/table.json. After that release, a CI step passes the catalogue of each
// supported release in COMPAT_RELEASED_CATALOGUES (NAME=PATH entries separated by the list
// separator), and the head is compared with each. The diff is logged and, under Bazel, written to
// compat-diff-envoy.txt in the test's undeclared outputs.
//
//	go test ./cmd/envoy -run '^TestCompatibilityDiff$' -v
func TestCompatibilityDiff(t *testing.T) {
	t.Parallel()
	releases, err := compat.LoadReleases(os.Getenv("COMPAT_RELEASED_CATALOGUES"))
	if err != nil {
		t.Fatal(err)
	}
	table, _ := specTableRows(t)
	results := compat.Verify(t, compat.Input{
		Head: liveCatalogue(t), Table: table, Releases: releases,
		RecordDir: os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"),
	})
	if len(releases) == 0 && len(results.Reports) == 1 {
		forms := 0
		for _, row := range table {
			if row.Class == compat.Unchanged {
				forms++
			}
			for _, form := range row.New {
				forms++
				if strings.Contains(form, "[") {
					forms++
				}
			}
		}
		if checked := len(results.Reports[0].Checked); checked != forms {
			t.Errorf("checked %d forms, and the spec's %d rows hold %d: UNKNOWN", checked, len(table), forms)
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

// TestCompatibilityDiffTableControls breaks a promise of the spec's migration table in a scratch
// copy of envoy's catalogue, or adds a row to both: part (1) must fail and name what broke, and a
// row whose new form is a whole call of the head passes (cases13-D rows D64, D66 and D67).
func TestCompatibilityDiffTableControls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plant func(*compat.Catalogue)
		row   string
		want  string
	}{
		{"config view loses its path field", func(c *compat.Catalogue) {
			dropOutputField(c.Command("config", "view"), "path")
		}, "", `output-field-removed "config view" path`},
		{"session list gains a required flag", func(c *compat.Catalogue) {
			list := c.Command("session", "list")
			list.Flags = append(list.Flags, compat.Flag{Name: "planted", Type: "string", Required: true})
		}, "", `flag-required "session list" --planted`},
		{"role view is gone", func(c *compat.Catalogue) {
			c.Commands = slices.DeleteFunc(c.Commands, func(cmd compat.Command) bool { return strings.Join(cmd.Path, " ") == "role view" })
		}, "", `path-removed "role view"`},
		{"D66 a new form with a value its flag's type refuses", nil, "envoy session send SESSION --message-file - --expires-at abc", "NOT ACCEPTED"},
		{"D67 a new form with neither SESSION nor --self", nil, "envoy session view", "NOT ACCEPTED"},
		{"D67 control: a new form with the selector", nil, "envoy session view --self", ""},
		{"D67 control: a new form with the operand", nil, "envoy session view SESSION", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			table, listed := specTableRows(t)
			scratch := liveCatalogue(t).Clone()
			if tc.plant != nil {
				tc.plant(scratch)
			}
			if tc.row != "" {
				added := compat.Row{Old: "envoy planted WORD", Class: compat.Retired, New: []string{tc.row}}
				table = append(table, added)
				scratch.Migration = append(listed, clikit.MigrationRow{Old: added.Old, Class: clikit.MigrationRetired, New: added.New})
			}
			report := compat.CheckTable(scratch, table)
			text := report.Text(table)
			if tc.want == "" {
				if report.Failed() {
					t.Fatalf("the control failed part (1):\n%s", text)
				}
				return
			}
			if !report.Failed() || !strings.Contains(text, tc.want) {
				t.Fatalf("the plant passed part (1) or missed %s:\n%s", tc.want, text)
			}
		})
	}
}

// TestCompatibilityDiffPartTwo is spec check c-review-gate part (2) on a scratch copy of envoy's
// catalogue, with the head as the stand-in for a release. Each breaking plant of cases13-D rows D57
// to D63 fails with the keys written here from parent R6, and passes when a row names those keys
// (D65); a new optional flag passes (D61). The table is the spec's, from the fixed file.
func TestCompatibilityDiffPartTwo(t *testing.T) {
	t.Parallel()
	table, _ := specTableRows(t)
	for _, tc := range []struct {
		name  string
		plant func(*compat.Catalogue)
		old   string
		keys  []compat.Key
	}{
		{"D57 new required flag", func(c *compat.Catalogue) {
			send := c.Command("session", "send")
			send.Flags = append(send.Flags, compat.Flag{Name: "planted", Type: "string", Required: true})
		}, "envoy session send SESSION", []compat.Key{compat.Key{Kind: compat.FlagRequired, Path: "session send", Subject: "--planted"}}},
		{"D58 smaller set of accepted values", func(c *compat.Catalogue) {
			urgency := c.Command("session", "send").Flag("urgency")
			urgency.Values = slices.DeleteFunc(slices.Clone(urgency.Values), func(v string) bool { return v == "blocking" })
		}, "envoy session send SESSION --urgency blocking", []compat.Key{compat.Key{Kind: compat.ValuesNarrowed, Path: "session send", Subject: "--urgency=blocking"}}},
		{"D59 removed output field", func(c *compat.Catalogue) {
			dropOutputField(c.Command("session", "send"), "event_id")
		}, "envoy session send SESSION --json", []compat.Key{compat.Key{Kind: compat.OutputFieldRemoved, Path: "session send", Subject: "event_id"}}},
		{"D60 changed exit code", func(c *compat.Catalogue) {
			send := c.Command("session", "send")
			at := slices.IndexFunc(send.ExitCodes, func(exit clikit.Exit) bool { return exit.Code == 75 })
			send.ExitCodes[at].Code = 76
		}, "envoy session send SESSION", []compat.Key{compat.Key{Kind: compat.ExitCodeChanged, Path: "session send", Subject: "75"}, compat.Key{Kind: compat.ExitCodeChanged, Path: "session send", Subject: "76"}}},
		{"D62 changed flag type", func(c *compat.Catalogue) {
			c.Command("session", "send").Flag("expires-at").Type = "string"
		}, "envoy session send SESSION --expires-at MS", []compat.Key{compat.Key{Kind: compat.FlagTypeChanged, Path: "session send", Subject: "--expires-at"}}},
		{"D62 changed default", func(c *compat.Catalogue) {
			c.Command("session", "send").Flag("urgency").Default = "planted"
		}, "envoy session send SESSION --urgency U", []compat.Key{compat.Key{Kind: compat.FlagDefaultChanged, Path: "session send", Subject: "--urgency"}}},
		{"D63 removed selector", func(c *compat.Catalogue) {
			view := c.Command("session", "view")
			view.Flags = slices.DeleteFunc(slices.Clone(view.Flags), func(flag compat.Flag) bool { return flag.Name == "self" })
			view.Arguments = slices.Clone(view.Arguments)
			for i := range view.Arguments {
				view.Arguments[i].Selector = ""
			}
		}, "envoy session view --self", []compat.Key{compat.Key{Kind: compat.FlagRemoved, Path: "session view", Subject: "--self"}}},
		{"D61 new optional flag", func(c *compat.Catalogue) {
			list := c.Command("session", "list")
			list.Flags = append(list.Flags, compat.Flag{Name: "planted", Type: "string"})
		}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			release := liveCatalogue(t)
			scratch := release.Clone()
			tc.plant(scratch)
			bare := compat.Diff(release, scratch, table)
			var got []string
			for _, change := range bare.Unnamed() {
				got = append(got, change.Key.String())
			}
			slices.Sort(got)
			var want []string
			for _, key := range tc.keys {
				want = append(want, key.String())
			}
			slices.Sort(want)
			if !slices.Equal(got, want) || bare.Failed() != (len(tc.keys) > 0) {
				t.Fatalf("unnamed breaking changes %q (failed %t), want %q:\n%s", got, bare.Failed(), want, bare.Text(table))
			}
			if len(tc.keys) == 0 {
				return
			}
			named := append(slices.Clone(table), compat.Row{Old: tc.old, Class: compat.Retired, New: []string{tc.old + " --json"}})
			named[len(named)-1].Names = tc.keys
			if report := compat.Diff(release, scratch, named); report.Failed() {
				t.Fatalf("a row that names each change still fails:\n%s", report.Text(named))
			}
		})
	}
}

func dropOutputField(command *compat.Command, name string) {
	command.OutputFields = slices.DeleteFunc(slices.Clone(command.OutputFields), func(field string) bool { return field == name })
	if properties, ok := command.OutputSchema["properties"].(map[string]any); ok {
		kept := maps.Clone(properties)
		delete(kept, name)
		command.OutputSchema = maps.Clone(command.OutputSchema)
		command.OutputSchema["properties"] = kept
	}
}
