package compat_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clikit/compat"
	"github.com/spf13/cobra"
)

// demo builds a small program: `item list` with an enum flag, a shorthand, output fields and a
// program exit code, `item view ITEM`, and `item create` with a required flag.
func demo() *clikit.Program {
	root := &cobra.Command{Use: "demo", Short: "Demonstrate the compatibility diff"}
	program := &clikit.Program{Root: root, Version: "1.0.0", Environment: "None.", OutputHelp: "Text, or JSON with --json."}
	item := &cobra.Command{Use: "item", Short: "Work with items"}
	root.AddCommand(item)
	run := func(*cobra.Command, []string) error { return nil }
	declare := func(cmd *cobra.Command, decl clikit.Declaration) {
		decl.Source, decl.Description, decl.Input, decl.Output = "local", cmd.Short+".", "None.", "Items."
		decl.Errors, decl.Authority = "Could not reach the item store.", "Local."
		decl.Examples = []clikit.Example{{Command: cmd.CommandPath(), Class: "fake"}}
		program.Declare(cmd, decl)
	}

	list := &cobra.Command{Use: "list", Short: "List items", Args: cobra.NoArgs, RunE: run}
	list.Flags().String("state", "open", "Item state")
	list.Flags().IntP("limit", "l", 20, "Most items to list")
	clikit.AddOutputFlags(list)
	item.AddCommand(list)
	declare(list, clikit.Declaration{
		Kind: clikit.List, Fields: []string{"id", "state"},
		Flags:     map[string]clikit.FlagDetails{"state": {Values: []string{"open", "closed"}}},
		ExitCodes: []clikit.Exit{{Code: 75, Meaning: "The outcome is unknown"}},
	})

	view := &cobra.Command{Use: "view ITEM", Short: "View an item", RunE: run}
	clikit.AddOutputFlags(view)
	item.AddCommand(view)
	declare(view, clikit.Declaration{
		Kind: clikit.Resource, Fields: []string{"id", "state", "title"},
		Arguments: []clikit.Argument{{Name: "ITEM", Binding: "item id", Description: "The item.", Required: true}},
	})

	create := &cobra.Command{Use: "create", Short: "Create an item", Args: cobra.NoArgs, RunE: run}
	create.Flags().String("title", "", "Title")
	_ = create.MarkFlagRequired("title")
	create.Flags().Bool("draft", false, "Create a draft")
	item.AddCommand(create)
	declare(create, clikit.Declaration{Kind: clikit.Resource, Marks: clikit.Marks{Writes: true}})
	return program
}

func head(t *testing.T) *compat.Catalogue {
	t.Helper()
	catalogue, err := compat.FromProgram(demo())
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

func catalogueBytes(t *testing.T) []byte {
	t.Helper()
	program := demo()
	var out bytes.Buffer
	program.Root.SetOut(&out)
	if exit := program.Run(context.Background(), []string{"help", "--json"}); exit != 0 {
		t.Fatalf("demo help --json exited %d", exit)
	}
	return out.Bytes()
}

func keys(changes []compat.Change) []string {
	var out []string
	for _, change := range changes {
		out = append(out, change.String())
	}
	return out
}

func TestFromProgramReadsTheCatalogueThatHelpPrints(t *testing.T) {
	t.Parallel()
	catalogue := head(t)
	if catalogue.Program != "demo" || catalogue.ContractDigest == "" {
		t.Fatalf("program %q, digest %q", catalogue.Program, catalogue.ContractDigest)
	}
	list := catalogue.Command("item", "list")
	if list == nil {
		t.Fatalf("no item list in %d commands", len(catalogue.Commands))
	}
	state := list.Flag("state")
	if state == nil || !slices.Equal(state.Values, []string{"open", "closed"}) {
		t.Fatalf("item list --state: %+v", state)
	}
	if limit := list.Flag("limit"); limit == nil || limit.Shorthand != "l" || limit.Type != "int" || limit.Default != "20" {
		t.Fatalf("item list --limit: %+v", limit)
	}
	if title := catalogue.Command("item", "create").Flag("title"); title == nil || !title.Required {
		t.Fatalf("item create --title is not required: %+v", title)
	}
	if !slices.ContainsFunc(list.ExitCodes, func(exit clikit.Exit) bool { return exit.Code == 75 }) {
		t.Fatalf("item list exit codes: %+v", list.ExitCodes)
	}
}

func TestDecodeRefusesACatalogueWhoseDigestDoesNotMatch(t *testing.T) {
	t.Parallel()
	data := catalogueBytes(t)
	if _, err := compat.Decode(data); err != nil {
		t.Fatalf("the printed catalogue: %v", err)
	}
	for name, plant := range map[string]func([]byte) []byte{
		"a value changed after printing": func(b []byte) []byte { return bytes.Replace(b, []byte(`"closed"`), []byte(`"shut"`), 1) },
		"another schema": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`legion-cli-catalogue/v1`), []byte(`legion-cli-catalogue/v2`), 1)
		},
	} {
		planted := plant(bytes.Clone(data))
		if bytes.Equal(planted, data) {
			t.Fatalf("%s: the plant changed nothing", name)
		}
		if _, err := compat.Decode(planted); err == nil {
			t.Errorf("%s: Decode accepted the catalogue", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
}

func TestTheSameCatalogueHasNoChange(t *testing.T) {
	t.Parallel()
	base := head(t)
	report := compat.Diff(base, base.Clone(), nil)
	if len(report.Breaking)+len(report.Additive)+len(report.Problems) != 0 || report.Failed() {
		t.Fatalf("a copy differs from its catalogue:\n%s", report.Text(nil))
	}
}

func row(old string, names ...compat.Key) compat.Row {
	return compat.Row{Old: old, Class: compat.Retired, New: []string{"demo item list"}, Names: names}
}

// TestEachBreakingKindFailsUnlessARowNamesIt plants each breaking kind of parent R6 in a scratch
// copy of the head. Each fails the diff with no row, and passes when a row names its key.
func TestEachBreakingKindFailsUnlessARowNamesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plant func(*compat.Catalogue)
		want  compat.Key
		old   string
	}{
		{"removed path", func(c *compat.Catalogue) {
			c.Commands = slices.DeleteFunc(c.Commands, func(cmd compat.Command) bool { return strings.Join(cmd.Path, " ") == "item view" })
		}, compat.Key{Kind: compat.PathRemoved, Path: "item view"}, "demo item view ITEM"},
		{"removed operand", func(c *compat.Catalogue) { c.Command("item", "view").Arguments = nil },
			compat.Key{Kind: compat.ArgumentRemoved, Path: "item view", Subject: "ITEM"}, "demo item view ITEM"},
		{"renamed operand binding", func(c *compat.Catalogue) { c.Command("item", "view").Arguments[0].Binding = "item key" },
			compat.Key{Kind: compat.ArgumentRemoved, Path: "item view", Subject: "ITEM"}, "demo item view ITEM"},
		{"new required operand", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.Arguments = append(cmd.Arguments, clikit.Argument{Name: "OWNER", Binding: "owner", Required: true})
		}, compat.Key{Kind: compat.ArgumentRequired, Path: "item list", Subject: "OWNER"}, "demo item list"},
		{"removed flag", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.Flags = slices.DeleteFunc(cmd.Flags, func(f compat.Flag) bool { return f.Name == "state" })
		}, compat.Key{Kind: compat.FlagRemoved, Path: "item list", Subject: "--state"}, "demo item list --state open"},
		{"removed shorthand", func(c *compat.Catalogue) { c.Command("item", "list").Flag("limit").Shorthand = "" },
			compat.Key{Kind: compat.FlagRemoved, Path: "item list", Subject: "-l"}, "demo item list -l 5"},
		{"changed flag type", func(c *compat.Catalogue) { c.Command("item", "list").Flag("limit").Type = "string" },
			compat.Key{Kind: compat.FlagTypeChanged, Path: "item list", Subject: "--limit"}, "demo item list --limit 5"},
		{"changed flag default", func(c *compat.Catalogue) { c.Command("item", "list").Flag("limit").Default = "50" },
			compat.Key{Kind: compat.FlagDefaultChanged, Path: "item list", Subject: "--limit"}, "demo item list"},
		{"new required flag", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.Flags = append(cmd.Flags, compat.Flag{Name: "owner", Type: "string", Required: true})
		}, compat.Key{Kind: compat.FlagRequired, Path: "item list", Subject: "--owner"}, "demo item list"},
		{"flag becomes required", func(c *compat.Catalogue) { c.Command("item", "list").Flag("limit").Required = true },
			compat.Key{Kind: compat.FlagRequired, Path: "item list", Subject: "--limit"}, "demo item list"},
		{"smaller enum", func(c *compat.Catalogue) { c.Command("item", "list").Flag("state").Values = []string{"open"} },
			compat.Key{Kind: compat.ValuesNarrowed, Path: "item list", Subject: "--state=closed"}, "demo item list --state closed"},
		{"values on a free flag", func(c *compat.Catalogue) { c.Command("item", "list").Flag("limit").Values = []string{"10"} },
			compat.Key{Kind: compat.ValuesNarrowed, Path: "item list", Subject: "--limit"}, "demo item list --limit 5"},
		{"removed output field", func(c *compat.Catalogue) { c.Command("item", "view").OutputFields = []string{"id", "state"} },
			compat.Key{Kind: compat.OutputFieldRemoved, Path: "item view", Subject: "title"}, "demo item view ITEM --fields title"},
		{"changed command kind", func(c *compat.Catalogue) { c.Command("item", "view").Kind = clikit.List },
			compat.Key{Kind: compat.OutputFieldRetyped, Path: "item view", Subject: "/"}, "demo item view ITEM --json"},
		{"removed exit code", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.ExitCodes = slices.DeleteFunc(cmd.ExitCodes, func(e clikit.Exit) bool { return e.Code == 75 })
		}, compat.Key{Kind: compat.ExitCodeChanged, Path: "item list", Subject: "75"}, "demo item list"},
		{"new exit code", func(c *compat.Catalogue) {
			cmd := c.Command("item", "view")
			cmd.ExitCodes = append(cmd.ExitCodes, clikit.Exit{Code: 4, Meaning: "Not found"})
		}, compat.Key{Kind: compat.ExitCodeChanged, Path: "item view", Subject: "4"}, "demo item view ITEM"},
		{"changed meaning of a program code", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.ExitCodes[slices.IndexFunc(cmd.ExitCodes, func(e clikit.Exit) bool { return e.Code == 75 })].Meaning = "Timed out"
		}, compat.Key{Kind: compat.ExitCodeChanged, Path: "item list", Subject: "75"}, "demo item list"},
		{"changed operation", func(c *compat.Catalogue) { c.Command("item", "view").Operation = "getItem" },
			compat.Key{Kind: compat.OperationChanged, Path: "item view", Subject: "none"}, "demo item view ITEM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := head(t)
			scratch := base.Clone()
			tc.plant(scratch)
			report := compat.Diff(base, scratch, nil)
			if !slices.Contains(keys(report.Unnamed()), tc.want.String()) || !report.Failed() {
				t.Fatalf("the plant did not fail the diff with %s:\n%s", tc.want, report.Text(nil))
			}
			table := []compat.Row{row(tc.old, report.Breaking[0].Key)}
			for _, change := range report.Breaking[1:] {
				table[0].Names = append(table[0].Names, change.Key)
			}
			named := compat.Diff(base, scratch, table)
			if named.Failed() {
				t.Fatalf("a row that names every change still fails:\n%s", named.Text(table))
			}
			t.Logf("caught %v; passes when row %q names it", keys(report.Breaking), tc.old)
		})
	}
}

func TestOutputSchemaFieldsAreKeyedByPointer(t *testing.T) {
	t.Parallel()
	base := head(t)
	base.Command("item", "view").OutputSchema = map[string]any{"type": "object", "properties": map[string]any{
		"id":    map[string]any{"type": "string"},
		"owner": map[string]any{"type": "object", "properties": map[string]any{"login": map[string]any{"type": "string"}}},
		"tags":  map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}},
	}}
	scratch := base.Clone()
	properties := scratch.Command("item", "view").OutputSchema["properties"].(map[string]any)
	properties["id"] = map[string]any{"type": "integer"}
	delete(properties["owner"].(map[string]any)["properties"].(map[string]any), "login")
	properties["tags"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)["name"] = map[string]any{"type": "array"}
	got := keys(compat.Diff(base, scratch, nil).Breaking)
	for _, want := range []string{
		`output-field-retyped "item view" id`,
		`output-field-removed "item view" /owner/login`,
		`output-field-retyped "item view" /tags/*/name`,
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in %q", want, got)
		}
	}
}

func TestAdditiveChangesPass(t *testing.T) {
	t.Parallel()
	base := head(t)
	scratch := base.Clone()
	list := scratch.Command("item", "list")
	list.Flags = append(list.Flags, compat.Flag{Name: "owner", Type: "string"})
	list.Flag("state").Values = append(list.Flag("state").Values, "archived")
	list.OutputFields = append(list.OutputFields, "owner")
	scratch.Command("item", "create").Flag("title").Required = false
	scratch.Commands = append(scratch.Commands, compat.Command{Path: []string{"item", "delete"}, Kind: clikit.Resource})
	report := compat.Diff(base, scratch, nil)
	if report.Failed() || len(report.Breaking) != 0 {
		t.Fatalf("additive changes failed the diff:\n%s", report.Text(nil))
	}
	got := keys(report.Additive)
	for _, want := range []string{
		`flag-added "item list" --owner`, `values-added "item list" --state=archived`, `output-field-added "item list" owner`,
		`relaxed "item create" --title`, `path-added "item delete"`,
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in %q", want, got)
		}
	}
}

// TestPartTwoControls is spec check c-review-gate part (2) on the demo program: a new required
// flag, a smaller enum, a removed output field and a changed exit code each fail when no row names
// them and pass when a row does; a new optional flag passes. The negative control is a smaller enum
// on a program whose table has no row: the diff fails.
func TestPartTwoControls(t *testing.T) {
	t.Parallel()
	base := head(t)
	plants := []struct {
		name  string
		plant func(*compat.Catalogue)
		old   string
		fails bool
	}{
		{"new required flag", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.Flags = append(cmd.Flags, compat.Flag{Name: "owner", Type: "string", Required: true})
		}, "demo item list", true},
		{"smaller enum", func(c *compat.Catalogue) { c.Command("item", "list").Flag("state").Values = []string{"open"} }, "demo item list --state closed", true},
		{"removed output field", func(c *compat.Catalogue) { c.Command("item", "list").OutputFields = []string{"id"} }, "demo item list --fields state", true},
		{"changed exit code", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.ExitCodes[slices.IndexFunc(cmd.ExitCodes, func(e clikit.Exit) bool { return e.Code == 75 })].Code = 76
		}, "demo item list", true},
		{"new optional flag", func(c *compat.Catalogue) {
			cmd := c.Command("item", "list")
			cmd.Flags = append(cmd.Flags, compat.Flag{Name: "owner", Type: "string"})
		}, "", false},
	}
	for _, tc := range plants {
		scratch := base.Clone()
		tc.plant(scratch)
		bare := compat.Diff(base, scratch, nil)
		if bare.Failed() != tc.fails {
			t.Errorf("%s: failed %t, want %t:\n%s", tc.name, bare.Failed(), tc.fails, bare.Text(nil))
			continue
		}
		if !tc.fails {
			t.Logf("%s: passes, additive %v", tc.name, keys(bare.Additive))
			continue
		}
		table := []compat.Row{{Old: tc.old, Class: compat.Retired, New: []string{"demo item list"}}}
		for _, change := range bare.Breaking {
			table[0].Names = append(table[0].Names, change.Key)
		}
		if named := compat.Diff(base, scratch, table); named.Failed() {
			t.Errorf("%s: a row that names %v still fails:\n%s", tc.name, keys(bare.Breaking), named.Text(table))
		}
		other := []compat.Row{{Old: "demo item view ITEM", Class: compat.Retired, New: []string{"demo item view ITEM --json"},
			Names: []compat.Key{{Kind: compat.PathRemoved, Path: "item view"}}}}
		if wrong := compat.Diff(base, scratch, other); !wrong.Failed() {
			t.Errorf("%s: a row that names another change passed the diff", tc.name)
		}
		t.Logf("%s: caught %v", tc.name, keys(bare.Breaking))
	}

	scratch := base.Clone()
	scratch.Command("item", "list").Flag("state").Values = []string{"open"}
	if negative := compat.Diff(base, scratch, []compat.Row{}); !negative.Failed() {
		t.Fatalf("negative control: a smaller enum on a program with no migration row passed:\n%s", negative.Text(nil))
	}
}

func table(rows ...compat.Row) []compat.Row { return rows }

func TestCheckTableAcceptsWholeCalls(t *testing.T) {
	t.Parallel()
	report := compat.CheckTable(head(t), table(
		compat.Row{Old: "demo help", Class: compat.Unchanged},
		compat.Row{Old: "demo -h", Class: compat.Unchanged},
		compat.Row{Old: "demo --help", Class: compat.Unchanged},
		compat.Row{Old: "demo --version", Class: compat.Unchanged},
		compat.Row{Old: "demo ls --all", Class: compat.Retired, New: []string{"demo item list --state=closed -l 5 --json --fields id,state"}},
		compat.Row{Old: "demo show ID", Class: compat.Split, New: []string{"demo item view ITEM --fields /title", "demo item view --json -- ITEM"}},
		compat.Row{Old: "demo new", Class: compat.Retired, New: []string{"demo item create --title TEXT --draft"}},
		compat.Row{Old: "demo filter STATE", Class: compat.Retired, New: []string{"demo item list --state STATE"}},
	))
	if report.Failed() {
		t.Fatalf("whole calls were refused:\n%s", report.Text(nil))
	}
	if len(report.Checked) != 9 {
		t.Fatalf("checked %d forms, want 9:\n%s", len(report.Checked), report.Text(nil))
	}
}

func TestCheckTableRefusesEachBrokenForm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		row  compat.Row
		want string
	}{
		{compat.Row{Old: "demo ps", Class: compat.Unchanged}, `path-removed "ps"`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item lst"}}, `path-removed "item lst"`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item"}}, `path-removed "item"`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"item list"}}, `path-removed "item list"`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item list --owner me"}}, `flag-removed "item list" --owner`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item list -x"}}, `flag-removed "item list" -x`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item list --state shut"}}, `values-narrowed "item list" --state=shut`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item list --fields id,owner"}}, `output-field-removed "item list" owner`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item create --draft"}}, `flag-required "item create" --title`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item view --json"}}, `argument-required "item view" ITEM`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item list EXTRA"}}, `argument-removed "item list" EXTRA`},
		{compat.Row{Old: "demo a", Class: compat.Retired, New: []string{"demo item list --limit"}}, `flag-type-changed "item list" --limit`},
	} {
		report := compat.CheckTable(head(t), table(tc.row))
		if !slices.Contains(keys(report.Breaking), tc.want) || !report.Failed() {
			t.Errorf("%q: want %s, got:\n%s", append([]string{tc.row.Old}, tc.row.New...), tc.want, report.Text(nil))
		}
	}
}

func TestRowProblems(t *testing.T) {
	t.Parallel()
	name := compat.Key{Kind: compat.FlagRequired, Path: "item list", Subject: "--owner"}
	for _, tc := range []struct {
		rows []compat.Row
		want string
	}{
		{table(compat.Row{Old: "demo a", Class: "renamed", New: []string{"demo item list"}}), `unknown class "renamed"`},
		{table(compat.Row{Old: "demo help", Class: compat.Unchanged, New: []string{"demo item list"}}), "an unchanged row names new forms"},
		{table(compat.Row{Old: "demo a", Class: compat.Retired}), "a retired row names no new form"},
		{table(compat.Row{Old: "demo a", Class: compat.Split, New: []string{"demo item list"}}), "a split row names 1 new forms"},
		{table(compat.Row{Old: "other a", Class: compat.Retired, New: []string{"demo item list"}}), "the old form does not start with demo"},
		{table(row("demo a"), row("demo a")), "row 1 has the same old form"},
		{table(compat.Row{Old: "demo item list", Class: compat.Unchanged, Names: []compat.Key{name}}), "an unchanged row names breaking changes"},
		{table(row("demo item view ITEM", name)), `its old form is not a form of "item list"`},
		{table(row("demo item list", compat.Key{Kind: compat.FlagAdded, Path: "item list", Subject: "--owner"})), "which is not a breaking change"},
	} {
		report := compat.CheckTable(head(t), tc.rows)
		if !slices.ContainsFunc(report.Problems, func(problem string) bool { return strings.Contains(problem, tc.want) }) || !report.Failed() {
			t.Errorf("want a problem holding %q, got %q", tc.want, report.Problems)
		}
	}
}

var demoTable = []clikit.MigrationRow{
	{Old: "demo help", Class: clikit.MigrationUnchanged},
	{Old: "demo ls", Class: clikit.MigrationRetired, New: []string{"demo item list"}},
	{Old: "demo show ID", Class: clikit.MigrationSplit, New: []string{"demo item view ITEM", "demo item list --state STATE"}},
	{Old: "demo ls --all", Class: clikit.MigrationRetired, Note: "The new form of the rest of the call, without --all."},
	{Old: "demo-show [--json] ID", Class: clikit.MigrationRetiredName, New: []string{"demo item view ITEM [--json]"}, Note: "No executable named demo-show ships."},
}

func headWithTable(t *testing.T, rows []clikit.MigrationRow) *compat.Catalogue {
	t.Helper()
	program := demo()
	program.Migration = rows
	catalogue, err := compat.FromProgram(program)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

// TestDecodeReadsTheMigrationTable: Decode reads the catalogue's migration member, and the
// member is part of contract_digest, so a row changed after printing fails Decode.
func TestDecodeReadsTheMigrationTable(t *testing.T) {
	t.Parallel()
	catalogue := headWithTable(t, demoTable)
	if len(catalogue.Migration) != len(demoTable) {
		t.Fatalf("Decode read %d migration rows, want %d: %+v", len(catalogue.Migration), len(demoTable), catalogue.Migration)
	}
	for i, want := range demoTable {
		got := catalogue.Migration[i]
		if got.Old != want.Old || got.Class != want.Class || !slices.Equal(got.New, want.New) || got.Note != want.Note {
			t.Errorf("row %d = %+v, want %+v", i, got, want)
		}
	}
	if rows := compat.TableOf(catalogue); len(rows) != len(demoTable) || rows[2].Class != compat.Split || !slices.Equal(rows[2].New, demoTable[2].New) || rows[4].Class != compat.RetiredName {
		t.Fatalf("TableOf = %+v", rows)
	}
	program := demo()
	program.Migration = demoTable
	var out bytes.Buffer
	program.Root.SetOut(&out)
	if exit := program.Run(context.Background(), []string{"help", "--json"}); exit != 0 {
		t.Fatalf("help --json exited %d", exit)
	}
	planted := bytes.Replace(out.Bytes(), []byte(`"demo item list --state STATE"`), []byte(`"demo item list"`), 1)
	if bytes.Equal(planted, out.Bytes()) {
		t.Fatal("the plant changed nothing")
	}
	if _, err := compat.Decode(planted); err == nil {
		t.Fatal("Decode accepted a migration row changed after printing")
	}
}

// TestCheckTableReadsTheCatalogueTable: with no table given, CheckTable checks the rows the
// catalogue lists, with each optional [part] of a form read with and without it; a given table
// that differs from the catalogue's is a problem.
func TestCheckTableReadsTheCatalogueTable(t *testing.T) {
	t.Parallel()
	report := compat.CheckTable(headWithTable(t, demoTable), nil)
	if report.Failed() || report.Rows != len(demoTable) {
		t.Fatalf("the catalogue's own table: rows %d, want %d:\n%s", report.Rows, len(demoTable), report.Text(nil))
	}
	if len(report.Checked) != 6 {
		t.Fatalf("checked %d forms, want 6 (help, ls, the two of show, and demo-show with and without --json):\n%s", len(report.Checked), report.Text(nil))
	}
	broken := slices.Clone(demoTable)
	broken[4].New = []string{"demo item view ITEM [--owner me]"}
	if report := compat.CheckTable(headWithTable(t, broken), nil); !slices.Contains(keys(report.Breaking), `flag-removed "item view" --owner`) {
		t.Fatalf("a broken optional part of a retired-name row passed:\n%s", report.Text(nil))
	}
	given := compat.TableOf(headWithTable(t, demoTable))
	given[1].New = []string{"demo item list --json"}
	report = compat.CheckTable(headWithTable(t, demoTable), given)
	if !report.Failed() || !slices.ContainsFunc(report.Problems, func(p string) bool { return strings.Contains(p, `"demo ls"`) && strings.Contains(p, "catalogue") }) {
		t.Fatalf("a table that differs from the catalogue's passed:\n%s", report.Text(nil))
	}
}

// TestRowProblemsOfTheNewClasses: a retired-name row names its executable, not the program, and
// needs a new form; a retired row with no new form needs a note that says where the call goes.
func TestRowProblemsOfTheNewClasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		row  compat.Row
		want string
	}{
		{compat.Row{Old: "demo-show ID", Class: compat.RetiredName}, "a retired-name row names no new form"},
		{compat.Row{Old: "demo a", Class: compat.Retired}, "a retired row names no new form"},
	} {
		report := compat.CheckTable(head(t), table(tc.row))
		if !slices.ContainsFunc(report.Problems, func(problem string) bool { return strings.Contains(problem, tc.want) }) {
			t.Errorf("%+v: want a problem holding %q, got %q", tc.row, tc.want, report.Problems)
		}
	}
	for _, ok := range []compat.Row{
		{Old: "demo-show ID", Class: compat.RetiredName, New: []string{"demo item view ITEM"}},
		{Old: "demo a --all", Class: compat.Retired, Note: "The new form of the rest of the call, without --all."},
	} {
		if report := compat.CheckTable(head(t), table(ok)); report.Failed() {
			t.Errorf("%+v was refused:\n%s", ok, report.Text(nil))
		}
	}
}

type fakeT struct{ logs, errors []string }

func (f *fakeT) Helper()         {}
func (f *fakeT) Log(args ...any) { f.logs = append(f.logs, fmt.Sprint(args...)) }
func (f *fakeT) Errorf(format string, args ...any) {
	f.errors = append(f.errors, fmt.Sprintf(format, args...))
}

func TestVerifyWritesTheRecordAndFailsAFailedDiff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := table(compat.Row{Old: "demo ls", Class: compat.Retired, New: []string{"demo item list"}})
	var pass fakeT
	compat.Verify(&pass, compat.Input{Head: head(t), Table: good, RecordDir: dir})
	if len(pass.errors) != 0 {
		t.Fatalf("a passing diff reported errors: %q", pass.errors)
	}
	record, err := os.ReadFile(filepath.Join(dir, "compat-diff-demo.txt"))
	if err != nil || !strings.Contains(string(record), "Result: PASS") || !strings.Contains(strings.Join(pass.logs, ""), "Result: PASS") {
		t.Fatalf("the record holds %q (%v)", record, err)
	}

	release := head(t)
	scratch := release.Clone()
	scratch.Command("item", "list").Flag("state").Values = []string{"open"}
	var fail fakeT
	compat.Verify(&fail, compat.Input{Head: scratch, Table: good, Releases: []compat.Release{{Name: "v1", Catalogue: release}}, RecordDir: dir})
	record, _ = os.ReadFile(filepath.Join(dir, "compat-diff-demo.txt"))
	if len(fail.errors) == 0 || !strings.Contains(string(record), `values-narrowed "item list" --state=closed`) || !strings.Contains(string(record), "NOT NAMED") {
		t.Fatalf("a failed diff: errors %q, record %s", fail.errors, record)
	}

	for name, in := range map[string]compat.Input{
		"no command":         {Head: &compat.Catalogue{Program: "demo"}, Table: good},
		"nothing to compare": {Head: head(t)},
	} {
		var unknown fakeT
		compat.Verify(&unknown, in)
		if len(unknown.errors) == 0 || !strings.Contains(unknown.errors[0], "UNKNOWN") {
			t.Errorf("%s: errors %q, want UNKNOWN", name, unknown.errors)
		}
	}
}

func TestReleaseDiffWithAnOperationIsUnknown(t *testing.T) {
	t.Parallel()
	release := head(t)
	release.Command("item", "view").Operation = "getItem"
	current := release.Clone()
	results := compat.Compare(current, nil, []compat.Release{{Name: "v1", Catalogue: release}})
	if !results.Failed() || !strings.Contains(results.Text(), "UNKNOWN: commands name the OpenAPI operations getItem") {
		t.Fatalf("a release diff with an OpenAPI operation passed:\n%s", results.Text())
	}
}

func TestLoadReleases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "demo-1.0.0.json")
	if err := os.WriteFile(path, catalogueBytes(t), 0o600); err != nil {
		t.Fatal(err)
	}
	releases, err := compat.LoadReleases("v1=" + path + string(os.PathListSeparator) + path)
	if err != nil || len(releases) != 2 || releases[0].Name != "v1" || releases[1].Name != "demo-1.0.0.json" || releases[0].Catalogue.Program != "demo" {
		t.Fatalf("releases %+v, err %v", releases, err)
	}
	if releases, err := compat.LoadReleases(""); err != nil || releases != nil {
		t.Fatalf("an empty list gave %+v, %v", releases, err)
	}
	if _, err := compat.LoadReleases(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("a missing file loaded")
	}
}
