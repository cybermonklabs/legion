package clikit_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func declaration() clikit.Declaration {
	return clikit.Declaration{
		Kind: clikit.Resource, Source: "local", Description: "Send one item.", Input: "None.", Output: "The item.",
		Fields: []string{"id", "name", "owner"}, Errors: "The server refused the item.", Authority: "The caller's credential.", Right: clikit.NoRight,
		Examples:  []clikit.Example{{Command: "tool item send example", Class: "fake"}},
		Arguments: []clikit.Argument{{Name: "ITEM", Binding: "item", Required: true, Description: "The item."}},
		ExitCodes: []clikit.Exit{{Code: 75, Meaning: "The write may have landed."}},
		Marks:     clikit.Marks{Writes: true, Idempotent: true},
		Operation: "sendItem",
	}
}

type tool struct {
	program        *clikit.Program
	root, group    *cobra.Command
	leaf           *cobra.Command
	stdout, stderr bytes.Buffer
}

func newTool(path []string, run func(*cobra.Command, []string) error, decl clikit.Declaration) *tool {
	tl := &tool{}
	tl.root = &cobra.Command{Use: "tool", Short: "A test tool"}
	tl.program = &clikit.Program{Root: tl.root, Version: "1.2.3", Build: "build-a", Environment: "Environment\n  TOOL_URL  The server.", OutputHelp: "Output\n  --json prints bytes.", Settings: &clikit.Settings{}}
	parent := tl.root
	for _, word := range path[:len(path)-1] {
		group := &cobra.Command{Use: word, Short: "Group " + word}
		parent.AddCommand(group)
		parent = group
		if tl.group == nil {
			tl.group = group
		}
	}
	use := path[len(path)-1]
	if len(decl.Arguments) != 0 {
		use += " " + decl.Arguments[0].Name
	}
	tl.leaf = &cobra.Command{Use: use, Short: "Send one item.", RunE: run}
	clikit.AddOutputFlags(tl.leaf)
	parent.AddCommand(tl.leaf)
	tl.program.Declare(tl.leaf, decl)
	tl.root.SetOut(&tl.stdout)
	tl.root.SetErr(&tl.stderr)
	return tl
}

func (tl *tool) run(args ...string) int {
	tl.stdout.Reset()
	tl.stderr.Reset()
	return tl.program.Run(context.Background(), args)
}

func done(*cobra.Command, []string) error { return nil }

func TestCheckRefusesIncompleteOrMisnamedLeaves(t *testing.T) {
	if err := newTool([]string{"item", "send"}, done, declaration()).program.Check(); err != nil {
		t.Fatalf("a complete declaration fails the check: %v", err)
	}
	for _, tc := range []struct {
		name string
		path []string
		edit func(*clikit.Declaration)
		want string
	}{
		{"missing description", []string{"item", "send"}, func(d *clikit.Declaration) { d.Description = "" }, "missing description"},
		{"missing authority", []string{"item", "send"}, func(d *clikit.Declaration) { d.Authority = " " }, "missing authority"},
		{"missing examples", []string{"item", "send"}, func(d *clikit.Declaration) { d.Examples = nil }, "missing examples"},
		{"syntax example without reason", []string{"item", "send"}, func(d *clikit.Declaration) { d.Examples[0].Class = "syntax" }, "invalid example"},
		{"unknown kind", []string{"item", "send"}, func(d *clikit.Declaration) { d.Kind = "thing" }, "command kind"},
		{"redeclared exit", []string{"item", "send"}, func(d *clikit.Declaration) { d.ExitCodes = []clikit.Exit{{Code: 1, Meaning: "again"}} }, "exit 1"},
		{"refused flag it takes", []string{"item", "send"}, func(d *clikit.Declaration) { d.RefusedFlags = map[string]string{"json": "item list"} }, "refused flag --json"},
		{"last word not a verb", []string{"item", "frobnicate"}, nil, "want an entity and a verb"},
		{"verb alone", []string{"send"}, nil, "want an entity and a verb"},
		{"four words", []string{"space", "item", "part", "send"}, nil, "want an entity and a verb"},
		{"verb in the middle", []string{"item", "list", "send"}, nil, "must be a fixed grouping noun"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decl := declaration()
			if tc.edit != nil {
				tc.edit(&decl)
			}
			err := newTool(tc.path, done, decl).program.Check()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("check = %v, want an error naming %q", err, tc.want)
			}
		})
	}
	undeclared := newTool([]string{"item", "send"}, done, declaration())
	undeclared.group.AddCommand(&cobra.Command{Use: "view", RunE: done})
	if err := undeclared.program.Check(); err == nil || !strings.Contains(err.Error(), "tool item view: missing declaration") {
		t.Fatalf("check of an undeclared leaf = %v", err)
	}
}

func TestUsageRefusalNamesEveryProblem(t *testing.T) {
	ran := false
	tl := newTool([]string{"item", "send"}, func(*cobra.Command, []string) error { ran = true; return nil }, declaration())
	if exit := tl.run("item", "send", "a", "b", "--fields", "id,absent"); exit != clikit.BadUsage || ran {
		t.Fatalf("exit = %d, ran = %t, want 2 and no run", exit, ran)
	}
	if tl.stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing", tl.stdout.String())
	}
	for _, want := range []string{
		"tool item send was not called: 2 problems\n",
		"\n- Name one ITEM.\n",
		"\n- --fields selection 2 is not in the output schema. Available fields: id, name, owner\n",
		"\n- Allowed flags: --fields, --help, --json\n",
		"\n- Example: tool item send example\n",
	} {
		if !strings.Contains("\n"+tl.stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, tl.stderr.String())
		}
	}
	tl = newTool([]string{"item", "send"}, done, declaration())
	if exit := tl.run("item", "send", "a", "b", "--json"); exit != clikit.BadUsage || tl.stdout.Len() != 0 {
		t.Fatalf("--json refusal exit = %d, stdout = %q", exit, tl.stdout.String())
	}
	var problem map[string]any
	decoder := json.NewDecoder(&tl.stderr)
	if err := decoder.Decode(&problem); err != nil || decoder.More() {
		t.Fatalf("stderr is not one JSON object: %v", err)
	}
	if problem["type"] != "urn:legion:cli:problem:USAGE" || problem["code"] != "USAGE" || problem["title"] == "" ||
		problem["detail"] != "tool item send was not called: 1 problem" || len(problem["problems"].([]any)) != 1 {
		t.Fatalf("problem = %v", problem)
	}
	tl = newTool([]string{"item", "send"}, done, declaration())
	if exit := tl.run("item", "send", "a", "--unknown-flag"); exit != clikit.BadUsage || !strings.Contains(tl.stderr.String(), "Unknown flag --unknown-flag.") {
		t.Fatalf("unknown flag exit = %d, stderr = %q", exit, tl.stderr.String())
	}
}

func TestUsageRefusalCountsOneProblemAndTwoProblems(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"item", "send", "a", "b"}, "tool item send was not called: 1 problem"},
		{[]string{"item", "send", "a", "b", "--fields", "id,absent"}, "tool item send was not called: 2 problems"},
	} {
		tl := newTool([]string{"item", "send"}, done, declaration())
		if exit := tl.run(tc.args...); exit != clikit.BadUsage {
			t.Fatalf("%v: exit = %d, want %d", tc.args, exit, clikit.BadUsage)
		}
		if first, _, _ := strings.Cut(tl.stderr.String(), "\n"); first != tc.want {
			t.Errorf("%v: the first line is %q, want %q", tc.args, first, tc.want)
		}
		tl = newTool([]string{"item", "send"}, done, declaration())
		if exit := tl.run(append(tc.args, "--json")...); exit != clikit.BadUsage {
			t.Fatalf("%v --json: exit = %d, want %d", tc.args, exit, clikit.BadUsage)
		}
		var problem struct{ Detail string }
		if err := json.Unmarshal(tl.stderr.Bytes(), &problem); err != nil || problem.Detail != tc.want {
			t.Errorf("%v --json: detail %q (%v), want %q", tc.args, problem.Detail, err, tc.want)
		}
	}
}

func TestUsageRefusalTextPutsADashBeforeEachHintLine(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	if exit := tl.run("item", "send", "a", "b"); exit != clikit.BadUsage {
		t.Fatalf("exit = %d, want %d", exit, clikit.BadUsage)
	}
	if want := "tool item send was not called: 1 problem\n- Name one ITEM.\n- Allowed flags: --fields, --help, --json\n- Example: tool item send example\n"; tl.stderr.String() != want {
		t.Errorf("stderr = %q, want %q", tl.stderr.String(), want)
	}
	tl = newTool([]string{"item", "send"}, done, declaration())
	if exit := tl.run("item", "send", "a", "b", "--json"); exit != clikit.BadUsage {
		t.Fatalf("--json: exit = %d, want %d", exit, clikit.BadUsage)
	}
	var problem struct{ Hint string }
	if want := "Allowed flags: --fields, --help, --json\nExample: tool item send example"; json.Unmarshal(tl.stderr.Bytes(), &problem) != nil || problem.Hint != want {
		t.Errorf("--json: hint %q, want %q", problem.Hint, want)
	}
}

func TestGroupRefusalKeepsTheHintOfItsGroupError(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	tl.program.GroupError = func(*cobra.Command, []string) error {
		refusal := clikit.Usage("The old command tool item sxnd is retired. Use its new form:")
		refusal.Problem.Hint = "tool item send ITEM"
		return refusal
	}
	if exit := tl.run("item", "sxnd"); exit != clikit.BadUsage {
		t.Fatalf("exit = %d, want %d", exit, clikit.BadUsage)
	}
	want := "tool item was not called: 2 problems\n" +
		"- Unknown command \"sxnd\" for \"tool item\".\n" +
		"- The old command tool item sxnd is retired. Use its new form:\n" +
		"- tool item send ITEM\n" +
		"- Did you mean this?\n  send\n"
	if !strings.HasPrefix(tl.stderr.String(), want) {
		t.Errorf("stderr = %q, want it to start %q", tl.stderr.String(), want)
	}
}

func TestFailuresWriteOneProblemAndNoOutput(t *testing.T) {
	fail := func(err error) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, _ []string) error {
			_, _ = cmd.ErrOrStderr().Write(nil)
			return err
		}
	}
	tl := newTool([]string{"item", "send"}, fail(clikit.Failure(clikit.Problem{Code: "KEPT", Title: "Kept", Detail: "No live session took the message.", Status: 202, Applied: clikit.AppliedYes})), declaration())
	if exit := tl.run("item", "send", "a"); exit != clikit.Failed || tl.stdout.Len() != 0 {
		t.Fatalf("exit = %d, stdout = %q", exit, tl.stdout.String())
	}
	if got := tl.stderr.String(); got != "KEPT: No live session took the message.\nHTTP status: 202\nApplied: yes\n" {
		t.Fatalf("text problem = %q", got)
	}
	tl = newTool([]string{"item", "send"}, fail(clikit.UnknownOutcome(75, clikit.Problem{Code: "TRANSPORT", Detail: "The answer was lost.", IdempotencyKey: "k-1"})), declaration())
	if exit := tl.run("item", "send", "a", "--json"); exit != 75 || tl.stdout.Len() != 0 {
		t.Fatalf("exit = %d, stdout = %q", exit, tl.stdout.String())
	}
	var problem map[string]any
	if err := json.Unmarshal(tl.stderr.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem["applied"] != "unknown" || problem["idempotency_key"] != "k-1" || problem["type"] != "urn:legion:cli:problem:TRANSPORT" {
		t.Fatalf("problem = %v", problem)
	}
}

func TestGroupsHelpTopicsAndVersion(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	tl.program.GroupError = func(cmd *cobra.Command, args []string) error {
		if cmd.Name() == "item" {
			return clikit.Usage("Use tool item send " + strings.ToUpper("item") + ".")
		}
		return nil
	}
	if exit := tl.run("item"); exit != 0 || !strings.Contains(tl.stdout.String(), "Available Commands:") {
		t.Fatalf("group with no word: exit %d, stdout %q", exit, tl.stdout.String())
	}
	if exit := tl.run("item", "sxnd"); exit != clikit.BadUsage || tl.stdout.Len() != 0 {
		t.Fatalf("group with a word: exit %d, stdout %q", exit, tl.stdout.String())
	}
	for _, want := range []string{`Unknown command "sxnd" for "tool item".`, "- Use tool item send ITEM.", "Did you mean this?\n  send\n"} {
		if !strings.Contains(tl.stderr.String(), want) {
			t.Errorf("group refusal lacks %q:\n%s", want, tl.stderr.String())
		}
	}
	if exit := tl.run("hepl"); exit != clikit.BadUsage || !strings.Contains(tl.stderr.String(), "Did you mean this?\n  help\n") {
		t.Fatalf("root typo of help: exit %d, stderr %q", exit, tl.stderr.String())
	}
	for topic, want := range map[string]string{"environment": "TOOL_URL  The server.", "output": "--json prints bytes.", "exit-codes": "tool item send\n  0  Completed\n  1  The server refused the item.\n  2  Invalid usage before any request\n  75  The write may have landed.\n"} {
		if exit := tl.run("help", topic); exit != 0 || !strings.Contains(tl.stdout.String(), want) {
			t.Errorf("help %s: exit %d, stdout %q", topic, exit, tl.stdout.String())
		}
	}
	if exit := tl.run("help", "nonesuch"); exit != clikit.BadUsage || !strings.Contains(tl.stderr.String(), `"nonesuch"`) || tl.stdout.Len() != 0 {
		t.Fatalf("unknown topic: exit %d, stderr %q", exit, tl.stderr.String())
	}
	if exit := tl.run("help", "item", "send"); exit != 0 {
		t.Fatalf("help item send: exit %d", exit)
	}
	sections := []string{"Send one item.", "Usage:", "Description:", "Arguments:", "Flags:", "Input:", "Output:", "Errors and exit codes:", "Authority:", "Examples:"}
	last := -1
	for _, section := range sections {
		at := strings.Index(tl.stdout.String(), section)
		if at <= last {
			t.Fatalf("help sections out of order or missing at %q:\n%s", section, tl.stdout.String())
		}
		last = at
	}
	if exit := tl.run("--version"); exit != 0 || tl.stdout.String() != "tool 1.2.3\n" || tl.stderr.Len() != 0 {
		t.Fatalf("--version: exit %d, stdout %q, stderr %q", exit, tl.stdout.String(), tl.stderr.String())
	}
}

func catalogue(t *testing.T, tl *tool) (map[string]json.RawMessage, string) {
	t.Helper()
	if exit := tl.run("help", "--json"); exit != 0 {
		t.Fatalf("help --json: exit %d, stderr %q", exit, tl.stderr.String())
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(tl.stdout.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	var digest string
	if err := json.Unmarshal(doc["contract_digest"], &digest); err != nil {
		t.Fatal(err)
	}
	return doc, digest
}

func TestCatalogueDigestCoversTheContractOnly(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	doc, digest := catalogue(t, tl)
	var schema string
	_ = json.Unmarshal(doc["schema"], &schema)
	if schema != clikit.CatalogueSchema || !strings.Contains(string(doc["build"]), "build-a") {
		t.Fatalf("schema %s, build %s", doc["schema"], doc["build"])
	}
	delete(doc, "contract_digest")
	delete(doc, "build")
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	value := jsontext.Value(data)
	if err := value.Canonicalize(); err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(value); hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("contract_digest %s does not recompute from the printed catalogue", digest)
	}
	var commands []struct {
		Path      []string      `json:"path"`
		Kind      string        `json:"kind"`
		Writes    bool          `json:"writes"`
		ExitCodes []clikit.Exit `json:"exit_codes"`
	}
	if err := json.Unmarshal(doc["commands"], &commands); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, command := range commands {
		if strings.Join(command.Path, " ") == "item send" {
			found = command.Kind == "resource" && command.Writes && len(command.ExitCodes) == 4 && command.ExitCodes[3].Code == 75
		}
	}
	if !found {
		t.Fatalf("catalogue lacks item send as declared: %s", doc["commands"])
	}
	rebuilt := newTool([]string{"item", "send"}, done, declaration())
	rebuilt.program.Build = "build-b"
	if _, other := catalogue(t, rebuilt); other != digest {
		t.Fatalf("a different build changed contract_digest: %s, %s", digest, other)
	}
	changed := declaration()
	changed.Description = "Send one item, differently."
	if _, other := catalogue(t, newTool([]string{"item", "send"}, done, changed)); other == digest {
		t.Fatal("a changed description kept contract_digest")
	}
}

// TestCatalogueListsTheMigrationTable: help --json lists the program's migration table whole as
// its migration member, one row for each row with its old form, class and new forms, and an empty
// list for a program with no table. The member is part of the contract, so contract_digest covers
// it.
func TestCatalogueListsTheMigrationTable(t *testing.T) {
	table := []clikit.MigrationRow{
		{Old: "tool help", Class: clikit.MigrationUnchanged},
		{Old: "tool send ITEM", Class: clikit.MigrationSplit, New: []string{"tool item send ITEM", "tool note send ITEM"}},
		{Old: "tool-send ITEM", Class: clikit.MigrationRetiredName, New: []string{"tool item send ITEM"}, Note: "No executable named tool-send ships."},
	}
	type row struct {
		Old   string   `json:"old"`
		Class string   `json:"class"`
		New   []string `json:"new"`
		Note  string   `json:"note"`
	}
	read := func(tl *tool) ([]row, string) {
		doc, digest := catalogue(t, tl)
		raw, ok := doc["migration"]
		if !ok {
			t.Fatalf("help --json has no migration member: %s", tl.stdout.String())
		}
		var rows []row
		if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
			t.Fatalf("migration member %s: %v; want a list", raw, err)
		}
		return rows, digest
	}
	none, bare := read(newTool([]string{"item", "send"}, done, declaration()))
	if len(none) != 0 {
		t.Fatalf("a program with no table lists %d migration rows", len(none))
	}
	tl := newTool([]string{"item", "send"}, done, declaration())
	tl.program.Migration = table
	rows, digest := read(tl)
	if len(rows) != len(table) {
		t.Fatalf("help --json lists %d migration rows, want %d: %+v", len(rows), len(table), rows)
	}
	for i, want := range table {
		got := rows[i]
		if got.Old != want.Old || got.Class != string(want.Class) || strings.Join(got.New, "|") != strings.Join(want.New, "|") || got.New == nil || got.Note != want.Note {
			t.Errorf("migration row %d = %+v, want %+v with new forms as a list", i, got, want)
		}
	}
	if digest == bare {
		t.Fatal("contract_digest did not change with the migration table")
	}
	changed := newTool([]string{"item", "send"}, done, declaration())
	changed.program.Migration = append([]clikit.MigrationRow{}, table...)
	changed.program.Migration[1].New = []string{"tool note send ITEM", "tool item send ITEM"}
	if _, other := read(changed); other == digest {
		t.Fatal("a reordered split row kept contract_digest")
	}
}

// TestARefusedFlagNamesTheCommandThatTakesIt: a flag of another command exits 2 before the leaf
// runs, names the command that takes the flag, in text and with --json, and an unknown flag still
// gets the plain refusal.
func TestARefusedFlagNamesTheCommandThatTakesIt(t *testing.T) {
	ran := 0
	decl := declaration()
	decl.RefusedFlags = map[string]string{"all-items": "item broadcast"}
	tl := newTool([]string{"item", "send"}, func(*cobra.Command, []string) error { ran++; return nil }, decl)
	for _, args := range [][]string{
		{"item", "send", "example", "--all-items"},
		{"item", "send", "--all-items=true", "example", "--json"},
	} {
		if exit := tl.run(args...); exit != clikit.BadUsage || tl.stdout.Len() != 0 {
			t.Fatalf("%q: exit %d, stdout %q; want exit 2 and no output", args, exit, tl.stdout.String())
		}
		if !strings.Contains(tl.stderr.String(), "--all-items is a flag of tool item broadcast") {
			t.Errorf("%q: stderr %q does not name tool item broadcast", args, tl.stderr.String())
		}
	}
	if exit := tl.run("item", "send", "example", "--no-such-flag"); exit != clikit.BadUsage || !strings.Contains(tl.stderr.String(), "Unknown flag --no-such-flag.") {
		t.Errorf("an unknown flag: exit %d, stderr %q", exit, tl.stderr.String())
	}
	if ran != 0 {
		t.Fatalf("the leaf ran %d times", ran)
	}
}

func TestUserAgentNamesProgramVersionAndPath(t *testing.T) {
	tl := newTool([]string{"item", "send"}, done, declaration())
	if got := clikit.UserAgent(tl.leaf, "1.2.3"); got != "tool/1.2.3 (item send)" {
		t.Fatalf("leaf user agent = %q", got)
	}
	if got := clikit.UserAgent(tl.root, "1.2.3 extra"); got != "tool/1.2.3" {
		t.Fatalf("root user agent = %q", got)
	}
}
