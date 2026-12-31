package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/spf13/cobra"
)

const retiredExecutable = "envoy-send"

var (
	envoyWord     = regexp.MustCompile(`(?:^|[^\w.@-])envoy(?:[ \t]+|["'` + "`" + `]?[ \t]*,[ \t]*["'` + "`" + `]|[ \t]*\\?\r?\n(?:[ \t]*(?://|#|\*|>))?[ \t]*)`)
	retiredWord   = regexp.MustCompile(`(?:^|[^\w.@-])` + retiredExecutable + `(?:[^\w-]|$)`)
	commandEnd    = regexp.MustCompile("[`|;&)\\]}]|[0-9]*[<>]|\r?\n")
	spokenEnd     = regexp.MustCompile("[`|;&)\\]}]|[0-9]*[<>]|\r?\n|[\"'][ \t]*,|,[ \t]")
	continuedLine = regexp.MustCompile(`\\\r?\n`)
)

type textForm struct {
	path    string
	line    int
	text    string
	problem string
}

type notCommand struct{ path, text, why string }

var notCommands = []notCommand{
	{"packages/envoy/internal/bus/role_lane.go", "envoy role lane:", "a log message of the listener's role lane"},
	{"scripts/e2e/envoy-role-epoch-two-builds.sh", "envoy role epoch two builds e2e:", "the script's name in its PASS and FAIL lines"},
	{"scripts/e2e/envoy-session-states.sh", "envoy session states e2e:", "the script's name in its PASS and FAIL lines"},
	{"packages/pi-envoy/extensions/envoy.test.ts", "fix envoy ps titles", "a session title in a test"},
	{"packages/envoy/internal/codesurvival/testdata/diffs/removed-dashdash.diff", "the `envoy broadcast` script", "the diff of commit 2802db4c929 as it was, the diff parser's test data"},
	{"packages/envoy/infra/routes/kubectl_test.go", "--namespace envoy config view", "kubectl's config view in the namespace envoy"},
	{"packages/envoy/cmd/listener/source_refusal_test.go", `"envoy", "slack", "whatsapp"`, "the listener's message sources in a test"},
}

func skippedPath(path string) bool {
	return strings.HasPrefix(path, "packages/envoy/cmd/envoy/") ||
		filepath.Base(path) == "CHANGELOG.md" ||
		slices.Contains(strings.Split(path, "/"), ".changes")
}

type formCheck struct {
	root  *cobra.Command
	table []migrationRow
}

func newFormCheck(table []migrationRow) formCheck {
	return formCheck{root: newProgram(table).Root, table: table}
}

func (c formCheck) row(command string) (migrationRow, bool) {
	for _, row := range c.table {
		if row.Command == command && row.Class != unchanged {
			return row, true
		}
	}
	return migrationRow{}, false
}

func oldFormProblem(row migrationRow) string {
	return fmt.Sprintf("envoy %s is %s: use %s", row.Command, row.Class, strings.Join(row.Replacements, " or "))
}

func word(token string) string {
	token, _, _ = strings.Cut(token, `\`)
	return strings.TrimRight(token, ".,:;!?")
}

func subcommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, sub := range cmd.Commands() {
		if sub.Name() == name || slices.Contains(sub.Aliases, name) {
			return sub
		}
	}
	return nil
}

func hasFlag(cmd *cobra.Command, token string) bool {
	name, _, _ := strings.Cut(strings.TrimLeft(token, "-"), "=")
	name = word(name)
	if strings.HasPrefix(token, "--") {
		return name == "help" || cmd.Flags().Lookup(name) != nil || cmd.InheritedFlags().Lookup(name) != nil
	}
	for _, short := range name {
		letter := string(short)
		if letter != "h" && cmd.Flags().ShorthandLookup(letter) == nil && cmd.InheritedFlags().ShorthandLookup(letter) == nil {
			return false
		}
	}
	return true
}

func flagToken(token string) bool {
	return len(token) > 1 && token[0] == '-' && token != "--" && !strings.ContainsAny(token[1:2], "0123456789")
}

func (c formCheck) problem(command string) string {
	tokens := strings.Fields(strings.NewReplacer(`"`, " ", "'", " ", ",", " ").Replace(command))
	if last := slices.IndexFunc(tokens, func(token string) bool { return strings.ContainsAny(token[len(token)-1:], ".:!?") }); last >= 0 {
		tokens = tokens[:last+1]
	}
	cmd, i := c.root, 0
	var flags []string
	for ; i < len(tokens); i++ {
		if tokens[i] == "--" {
			break
		}
		if flagToken(tokens[i]) {
			flags = append(flags, tokens[i])
			continue
		}
		sub := subcommand(cmd, word(tokens[i]))
		if sub == nil {
			break
		}
		cmd = sub
		if !cmd.HasSubCommands() {
			i++
			break
		}
	}
	next := ""
	if i < len(tokens) && tokens[i] != "--" {
		next = word(tokens[i])
	}
	if cmd == c.root {
		if row, ok := c.row(next); ok && next != "" {
			return oldFormProblem(row)
		}
		return ""
	}
	if cmd.HasSubCommands() {
		lacking := slices.DeleteFunc(flags, func(flag string) bool { return hasFlag(cmd, flag) })
		if next == "" && len(lacking) == 0 {
			return ""
		}
		if row, ok := c.row(cmd.Name()); ok && cmd.Parent() == c.root {
			return oldFormProblem(row)
		}
		if next == "" {
			return fmt.Sprintf("%s has no flag %s", cmd.CommandPath(), word(lacking[0]))
		}
		return fmt.Sprintf("%s has no command %s", cmd.CommandPath(), next)
	}
	for _, token := range tokens[i:] {
		if token == "--" {
			break
		}
		if flagToken(token) {
			flags = append(flags, token)
		}
	}
	for _, flag := range flags {
		if !hasFlag(cmd, flag) {
			return fmt.Sprintf("%s has no flag %s", cmd.CommandPath(), word(flag))
		}
	}
	return ""
}

func (c formCheck) text(path string, text []byte) []textForm {
	if !bytes.Contains(text, []byte("envoy")) {
		return nil
	}
	lineOf := func(offset int) int { return bytes.Count(text[:offset], []byte("\n")) + 1 }
	var forms []textForm
	for _, at := range envoyWord.FindAllIndex(text, -1) {
		start := at[0] + bytes.Index(text[at[0]:at[1]], []byte("envoy"))
		tail := continuedLine.ReplaceAllString(string(text[at[1]:min(len(text), at[1]+1000)]), "  ")
		end := spokenEnd
		if bytes.ContainsRune(text[start:at[1]], ',') {
			end = commandEnd
		}
		if loc := end.FindStringIndex(tail); loc != nil {
			tail = tail[:loc[0]]
		}
		if problem := c.problem(tail); problem != "" {
			forms = append(forms, textForm{path, lineOf(start), strings.TrimSpace("envoy " + tail), problem})
		}
	}
	for _, at := range retiredWord.FindAllIndex(text, -1) {
		start := at[0] + bytes.Index(text[at[0]:at[1]], []byte(retiredExecutable))
		forms = append(forms, textForm{path, lineOf(start), retiredExecutable, retiredExecutable + " is retired: use envoy session send SESSION --message-file -"})
	}
	return forms
}

type treeScan struct {
	files int
	paths map[string]bool
	forms []textForm
}

func (c formCheck) tree(root string) (treeScan, error) {
	scan := treeScan{paths: map[string]bool{}}
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if at != root && (name == ".git" || name == ".jj" || name == "node_modules") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(at)
			if err != nil || info.IsDir() {
				return nil
			}
		}
		rel, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		scan.files++
		scan.paths[rel] = true
		if skippedPath(rel) {
			return nil
		}
		text, err := os.ReadFile(at)
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		if bytes.IndexByte(text[:min(len(text), 8000)], 0) >= 0 {
			return nil
		}
		scan.forms = append(scan.forms, c.text(rel, text)...)
		return nil
	})
	if err != nil {
		return scan, err
	}
	if scan.files == 0 {
		return scan, errors.New("UNKNOWN: the check read no file")
	}
	return scan, nil
}

func excused(forms []textForm, read func(string) ([]byte, error), exceptions []notCommand) (left []textForm, unused []notCommand) {
	used := make([]bool, len(exceptions))
	lines := map[string][]string{}
	for _, form := range forms {
		if _, ok := lines[form.path]; !ok {
			text, _ := read(form.path)
			lines[form.path] = strings.Split(string(text), "\n")
		}
		line := ""
		if form.line-1 < len(lines[form.path]) {
			line = lines[form.path][form.line-1]
		}
		excuse := slices.IndexFunc(exceptions, func(e notCommand) bool {
			return e.path == form.path && strings.Contains(line, e.text)
		})
		if excuse < 0 {
			left = append(left, form)
			continue
		}
		used[excuse] = true
	}
	for i, e := range exceptions {
		if !used[i] {
			unused = append(unused, e)
		}
	}
	return left, unused
}

// TestEveryTextNamesACurrentEnvoyForm reads every file of the repository, the skills, role prompts,
// docs, scripts and string literals among them, and fails on each text that runs envoy with a form
// the migration table retires or splits, with a path or flag the envoy command lacks, or that names
// the retired envoy-send. The program's own directory, its migration table and their tests, and the
// changelogs, which record the forms that a release changed, are not read.
func TestEveryTextNamesACurrentEnvoyForm(t *testing.T) {
	root := testcheckout.RepositoryRoot(t)
	scan, err := newFormCheck(migration).tree(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, sentinel := range []string{"AGENTS.md", "packages/envoy/cmd/envoy/migration.go"} {
		if !scan.paths[sentinel] {
			t.Fatalf("UNKNOWN: the check read %d files under %s and not %s, so it did not read the repository", scan.files, root, sentinel)
		}
	}
	t.Logf("read %d files under %s", scan.files, root)
	left, unused := excused(scan.forms, func(path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	}, notCommands)
	for _, form := range left {
		t.Errorf("%s:%d: %q: %s", form.path, form.line, form.text, form.problem)
	}
	for _, e := range unused {
		t.Errorf("%s: no text %q runs an envoy form there any more; remove it from notCommands", e.path, e.text)
	}
}

// TestTheFormCheckFindsPlantedForms plants one text in a tree of its own for each case and runs the
// check over that tree as the repository test runs it.
func TestTheFormCheckFindsPlantedForms(t *testing.T) {
	check := newFormCheck(migration)
	for _, tc := range []struct {
		name, path, text string
		line             int
		problem          string
	}{
		{"an old form in a skill", "skills/example/SKILL.md", "# Sessions\n\nList the sessions with `envoy ps --json`.\n", 3, "envoy ps is retired: "},
		{"an old form in a TypeScript string literal", "packages/example/src/send.ts", "spawn(\"sh\", [\"-c\", \"envoy send \" + target + \" ready\"])\n", 1, "envoy send is split: "},
		{"an old form in a shell script", "scripts/example.sh", "#!/bin/sh\nholder=$(envoy role --json ops-lead | jq -r .holder)\n", 2, "envoy role is retired: "},
		{"an argv list", "scripts/example.py", "import subprocess\nsubprocess.run([\"envoy\", \"notify\", topic, text])\n", 2, "envoy notify is retired: "},
		{"a form continued on the next line", "scripts/example.sh", "#!/bin/sh\nenvoy \\\n  config-path\n", 2, "envoy config-path is retired: "},
		{"a flag the leaf lacks", "docs/example.md", "Run `envoy topic publish example --source envoy --message-file -`.\n", 1, "envoy topic publish has no flag --source"},
		{"a command the group lacks", "docs/example.md", "Run `envoy session whoami`.\n", 1, "envoy session has no command whoami"},
		{"the retired executable", "packages/example/README.md", "Send it with `bun bin/envoy-send.ts SESSION hello`.\n", 1, "envoy-send is retired: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			at := filepath.Join(root, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at, []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			scan, err := check.tree(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(scan.forms) != 1 || scan.forms[0].path != tc.path || scan.forms[0].line != tc.line || !strings.HasPrefix(scan.forms[0].problem, tc.problem) {
				t.Fatalf("the check found %+v in %q, want one form at %s:%d: %s", scan.forms, tc.text, tc.path, tc.line, tc.problem)
			}
		})
	}
}

// TestTheFormCheckPassesCurrentForms holds texts that name envoy without running an old form, so
// the check passes them.
func TestTheFormCheckPassesCurrentForms(t *testing.T) {
	check := newFormCheck(migration)
	for _, text := range []string{
		"Read the holder with `envoy role view ops-lead --json`.",
		"title=$(envoy session view \"$session\" --json 2>/dev/null | jq -r .title)",
		"envoy session send 11111111-1111-1111-1111-111111111111 --message-file - <body.txt",
		"[\"envoy\", \"topic\", \"publish\", topic, \"--message-file\", \"-\"]",
		"`envoy session list --limit=10 --all-machines`, `envoy topic unfollow --all` and `envoy help --json`",
		"envoy --version; envoy -h; envoy help session send",
		"The envoy nats keeper restored the stream; the envoy listener answered; an Envoy session sends.",
		"cd packages/envoy && go test ./cmd/envoy/; ENVOY_URL=http://envoy:9020; envoy.json; envoy_send; claude-envoy-send",
		"the `envoy role` group and the `envoy session` commands",
		"return fmt.Errorf(\"envoy config: %v\", err)",
		"logger.Warn(\"envoy config\", \"error\", err)",
		"sources := []string{\"envoy slack\", \"whatsapp\", \"ghostwispr\"}",
		"Each envoy session, whatever its state, has a title. The envoy session.",
		"envoy session list --fields session_id,title --json",
	} {
		if forms := check.text("docs/example.md", []byte(text)); len(forms) != 0 {
			t.Errorf("the check found %+v in %q, a current form", forms, text)
		}
	}
}

// TestTheFormCheckReadsTheMigrationTable shows that the old forms come from the table: without its
// ps row, the check reads envoy ps as no command of envoy.
func TestTheFormCheckReadsTheMigrationTable(t *testing.T) {
	text := []byte("envoy ps --json\n")
	if forms := newFormCheck(migration).text("scripts/example.sh", text); len(forms) != 1 {
		t.Fatalf("with the table the check found %+v, want envoy ps", forms)
	}
	table := slices.DeleteFunc(slices.Clone(migration), func(row migrationRow) bool { return row.Command == "ps" })
	if forms := newFormCheck(table).text("scripts/example.sh", text); len(forms) != 0 {
		t.Fatalf("without the ps row the check found %+v, want none", forms)
	}
}

// TestTheFormCheckSaysUnknownForAnEmptyTree runs the check over a tree with no file.
func TestTheFormCheckSaysUnknownForAnEmptyTree(t *testing.T) {
	_, err := newFormCheck(migration).tree(t.TempDir())
	if err == nil || !strings.HasPrefix(err.Error(), "UNKNOWN:") {
		t.Fatalf("the check of an empty tree returned %v, want UNKNOWN", err)
	}
}

// TestAnExceptionThatExcusesNothingFails holds notCommands to texts that are still there.
func TestAnExceptionThatExcusesNothingFails(t *testing.T) {
	forms := []textForm{{"a.go", 1, "envoy role lane:", "envoy role is retired"}}
	read := func(string) ([]byte, error) { return []byte(`log("envoy role lane: ...")`), nil }
	left, unused := excused(forms, read, []notCommand{{"a.go", "envoy role lane:", "a log"}, {"b.go", "envoy ps", "gone"}})
	if len(left) != 0 || len(unused) != 1 || unused[0].path != "b.go" {
		t.Fatalf("excused left %+v and unused %+v, want none left and b.go unused", left, unused)
	}
}
