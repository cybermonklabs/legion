package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

type programCall struct {
	exit           int
	stdout, stderr string
}

func callWith(table []clikit.MigrationRow, args ...string) programCall {
	program := newProgram(table)
	var stdout, stderr bytes.Buffer
	program.Root.SetOut(&stdout)
	program.Root.SetErr(&stderr)
	exit := program.Run(context.Background(), args)
	return programCall{exit, stdout.String(), stderr.String()}
}

// specRow is one row of the spec's migration table, as testdata/migration/table.json holds it.
type specRow struct {
	Line  int      `json:"line"`
	Old   string   `json:"old"`
	Class string   `json:"class"`
	New   []string `json:"new"`
	Note  string   `json:"note"`
}

// specCombination is one form rule above the spec's table: the flags a legal call combines.
type specCombination struct {
	Line             int        `json:"line"`
	Command          string     `json:"command"`
	Base             string     `json:"base"`
	Flags            [][]string `json:"flags"`
	Ignored          string     `json:"ignored"`
	BeforeTarget     [][]string `json:"before_target"`
	Targets          []string   `json:"targets"`
	Words            []string   `json:"words"`
	WordsOnlyWithout string     `json:"words_only_without"`
}

type specTable struct {
	Rows         []specRow         `json:"rows"`
	Combinations []specCombination `json:"combinations"`
	byOld        map[string]specRow
}

// specMigration reads the spec's table from its fixture and checks the counts the spec gives
// (line 1824), so a fixture that lost a row fails here before any form is read.
func specMigration(t *testing.T) specTable {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "migration", "table.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table specTable
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	table.byOld = map[string]specRow{}
	for _, row := range table.Rows {
		counts[row.Class]++
		if _, ok := table.byOld[row.Old]; ok {
			t.Fatalf("the fixture holds %q twice", row.Old)
		}
		table.byOld[row.Old] = row
	}
	want := map[string]int{"unchanged": 3, "retired name": 1, "split": 12, "retired": 23}
	if len(table.Rows) != 39 || !sameCounts(counts, want) || len(table.Combinations) != 4 {
		t.Fatalf("the fixture holds %d rows %v and %d form rules; the spec has 39 rows %v and 4 rules", len(table.Rows), counts, len(table.Combinations), want)
	}
	return table
}

func sameCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func (s specTable) row(t *testing.T, old string) specRow {
	t.Helper()
	row, ok := s.byOld[old]
	if !ok {
		t.Fatalf("the fixture has no row %q", old)
	}
	return row
}

const oldSession = "0f8fad5b-d9cb-469f-a165-70867728950e"

// placeholderValues fill a form's placeholders with the words of a call. SESSION is a lower-case
// UUID and any other target is a TOPIC (spec line 1824).
var placeholderValues = map[string][]string{
	"SESSION": {oldSession}, "TOPIC": {topic}, "WORD...": {"hello", "world"}, "WORD": {"extra"},
	"PATH": {"body.txt"}, "ID": {"box-1"}, "SUBSTR": {"src"}, "ROLE": {"ops-lead"}, "FILE": {"envoy.json"},
}

// callArgs gives the words after envoy of a call of the form.
func callArgs(t *testing.T, form string) []string {
	t.Helper()
	words := strings.Fields(form)
	if len(words) < 2 || words[0] != "envoy" {
		t.Fatalf("%q is no call of envoy", form)
	}
	var args []string
	for _, word := range words[1:] {
		if value, ok := placeholderValues[word]; ok {
			args = append(args, value...)
		} else if strings.ToUpper(word) == word && strings.ToLower(word) != word {
			t.Fatalf("%q holds the placeholder %s, which has no value", form, word)
		} else {
			args = append(args, word)
		}
	}
	return args
}

// expected is what a retired or split call must print: each new form, in order, and each note.
type expected struct {
	name  string
	args  []string
	forms []string
	notes []string
}

func refusalProblems(stderr string) ([]string, error) {
	if strings.HasPrefix(stderr, "{") {
		var problem struct {
			Problems []string `json:"problems"`
			Hint     string   `json:"hint"`
		}
		err := json.Unmarshal([]byte(stderr), &problem)
		return append(problem.Problems, strings.Split(problem.Hint, "\n")...), err
	}
	var problems []string
	for line := range strings.Lines(stderr) {
		if text, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "- "); ok {
			problems = append(problems, text)
		}
	}
	return problems, nil
}

// refusalFault says how a call's outcome differs from a refusal that names want's forms and
// notes, or "" when it does not.
func refusalFault(want expected, exit int, stdout, stderr string) string {
	if exit != clikit.BadUsage || stdout != "" {
		return fmt.Sprintf("exit %d, stdout %q, stderr %q; want exit 2 and nothing on stdout", exit, stdout, stderr)
	}
	problems, err := refusalProblems(stderr)
	if err != nil {
		return fmt.Sprintf("stderr %q: %v", stderr, err)
	}
	var forms []string
	for _, problem := range problems {
		if strings.HasPrefix(problem, "envoy ") {
			forms = append(forms, problem)
		}
	}
	if want.forms != nil && !slices.Equal(forms, want.forms) {
		return fmt.Sprintf("names the forms %q; want %q (stderr %q)", forms, want.forms, stderr)
	}
	for _, note := range want.notes {
		if !slices.Contains(problems, note) {
			return fmt.Sprintf("does not give the note %q (stderr %q)", note, stderr)
		}
	}
	return ""
}

func TestAnOldFormRefusalIsOneProblemWithItsNewFormsInTheHint(t *testing.T) {
	const detail = "envoy was not called: 1 problem"
	topicFirst := []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}
	for _, tc := range []struct {
		args  []string
		forms []string
	}{
		{[]string{"ps"}, []string{"envoy session list"}},
		{[]string{"notify", "notifications.team.example", "hello"}, topicFirst},
		{[]string{"send", "--source", "envoy", "notifications.team.example", "hello"}, topicFirst},
	} {
		c := callWith(migration, tc.args...)
		if first, _, _ := strings.Cut(c.stderr, "\n"); c.exit != clikit.BadUsage || first != detail || !strings.Contains(c.stderr, "\n- "+strings.Join(tc.forms, "\n- ")+"\n") {
			t.Errorf("%v: exit %d, stderr %q; want exit 2, %q, then a line \"- FORM\" for each of %q", tc.args, c.exit, c.stderr, detail, tc.forms)
		}
	}
	c := callWith(migration, "ps", "--json")
	var problem struct {
		Detail   string
		Problems []string
		Hint     string
	}
	if err := json.Unmarshal([]byte(c.stderr), &problem); err != nil || problem.Detail != detail || len(problem.Problems) != 1 ||
		!strings.HasPrefix(problem.Hint, "envoy session list --json\nOne page keeps the bare JSON array.\n") {
		t.Errorf("ps --json: stderr %q (%v); want %q, one problem, and a hint that starts with the new form and its note", c.stderr, err, detail)
	}
}

// rowCall is the call of one retired or split row of the table.
func rowCall(t *testing.T, row specRow) expected {
	t.Helper()
	want := expected{name: row.Old, args: callArgs(t, row.Old), forms: row.New}
	if len(row.New) == 0 {
		want.forms = nil
	}
	if row.Note != "" {
		want.notes = []string{row.Note}
	}
	return want
}

// orderings gives every sequence that takes at most one spelling of each group, in any order.
func orderings(groups [][]string) [][]string {
	var out [][]string
	used := make([]bool, len(groups))
	var walk func(prefix []string)
	walk = func(prefix []string) {
		out = append(out, slices.Clone(prefix))
		for g, spellings := range groups {
			if used[g] {
				continue
			}
			used[g] = true
			for _, spelling := range spellings {
				walk(append(prefix, spelling))
			}
			used[g] = false
		}
	}
	walk(nil)
	return out
}

// formPath splits a new form into its command path and the words after it.
func formPath(form string) (path string, rest []string) {
	words := strings.Fields(form)
	end := 0
	for end < len(words) && !strings.HasPrefix(words[end], "-") && strings.ToUpper(words[end]) != words[end] {
		end++
	}
	return strings.Join(words[:end], " "), words[end:]
}

// combined is the new form of a call that combines rows (spec line 1775): the command path the
// rows share, then the further words of each row in the order of the call, each once.
func combined(t *testing.T, rows []specRow) expected {
	t.Helper()
	var want expected
	path := ""
	var parts []string
	for _, row := range rows {
		if len(row.New) != 1 {
			t.Fatalf("row %q has %d new forms; a combined call takes rows with one", row.Old, len(row.New))
		}
		rowPath, rest := formPath(row.New[0])
		if path != "" && rowPath != path {
			t.Fatalf("row %q names %s, and an earlier row of the call names %s", row.Old, rowPath, path)
		}
		path = rowPath
		if part := strings.Join(rest, " "); part != "" && !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
		if row.Note != "" && !slices.Contains(want.notes, row.Note) {
			want.notes = append(want.notes, row.Note)
		}
	}
	want.forms = []string{strings.Join(append([]string{path}, parts...), " ")}
	return want
}

func joinForm(words ...string) string {
	var kept []string
	for _, word := range words {
		if word != "" {
			kept = append(kept, word)
		}
	}
	return strings.Join(kept, " ")
}

// combinations expands each form rule of the fixture into its legal calls, with the forms and
// notes the rows of each call give.
func combinations(t *testing.T, table specTable) map[string][]expected {
	t.Helper()
	out := map[string][]expected{}
	for _, rule := range table.Combinations {
		switch rule.Command {
		case "ps":
			base := table.row(t, rule.Base)
			for _, seq := range orderings(rule.Flags) {
				for at := -1; at <= len(seq); at++ {
					var words []string
					rows := []specRow{base}
					for i := 0; i <= len(seq); i++ {
						if i == at {
							words = append(words, rule.Ignored)
							rows = append(rows, table.row(t, rule.Base+" "+rule.Ignored))
						}
						if i < len(seq) {
							words = append(words, seq[i])
							rows = append(rows, table.row(t, rule.Base+" "+seq[i]))
						}
					}
					form := joinForm(append([]string{rule.Base}, words...)...)
					want := combined(t, rows)
					want.name, want.args = form, callArgs(t, form)
					out[rule.Command] = append(out[rule.Command], want)
				}
			}
		case "send", "notify":
			for _, seq := range orderings(rule.BeforeTarget) {
				file := slices.IndexFunc(seq, func(s string) bool { return strings.HasPrefix(s, rule.WordsOnlyWithout+" ") })
				for _, target := range rule.Targets {
					rest := "envoy " + rule.Command + " " + target + " " + strings.Join(rule.Words, " ")
					call := joinForm(append(append([]string{"envoy", rule.Command}, seq...), target, strings.Join(rule.Words, " "))...)
					if file >= 0 {
						rest = "envoy " + rule.Command + " " + seq[file] + " " + target
						call = joinForm(append(append([]string{"envoy", rule.Command}, seq...), target)...)
					}
					row := table.row(t, rest)
					want := expected{name: call, args: callArgs(t, call), forms: row.New}
					if row.Note != "" {
						want.notes = append(want.notes, row.Note)
					}
					for i, spelling := range seq {
						if i == file {
							continue
						}
						if extra := table.row(t, "envoy "+rule.Command+" "+spelling); extra.Note != "" {
							want.notes = append(want.notes, extra.Note)
						}
					}
					out[rule.Command] = append(out[rule.Command], want)
				}
			}
		case "broadcast":
			for _, seq := range orderings(rule.Flags) {
				var rows []specRow
				file := false
				for _, spelling := range seq {
					rows = append(rows, table.row(t, "envoy broadcast "+spelling))
					file = file || strings.HasPrefix(spelling, rule.WordsOnlyWithout+" ")
				}
				ends := rule.Words
				if file {
					ends = []string{""}
				}
				for _, end := range ends {
					callRows := slices.Clone(rows)
					if end != "" {
						callRows = append(callRows, table.row(t, "envoy broadcast "+end))
					}
					call := joinForm(append(append([]string{"envoy", "broadcast"}, seq...), end)...)
					want := combined(t, callRows)
					want.name, want.args = call, callArgs(t, call)
					out[rule.Command] = append(out[rule.Command], want)
				}
			}
		default:
			t.Fatalf("the fixture has a form rule for %q, which this test does not read", rule.Command)
		}
	}
	return out
}

// envoyRecorder runs the built envoy against a recording listener and counts its requests.
type envoyRecorder struct {
	bin      string
	recorder *clitest.Recorder
	home     string
}

func newEnvoyRecorder(t *testing.T) *envoyRecorder {
	return &envoyRecorder{bin: cmdtest.Build(t, "envoy"), recorder: clitest.NewRecorder(t), home: t.TempDir()}
}

func (r *envoyRecorder) run(t *testing.T, args ...string) (call, []string) {
	t.Helper()
	before := len(r.recorder.Requests())
	c := runEnvoy(t, r.bin, map[string]string{"ENVOY_URL": r.recorder.URL(), "HOME": r.home}, "", args...)
	return c, r.recorder.Requests()[before:]
}

// TestMigrationRowsThroughTheBinary runs each row of the spec's table, read from the fixture,
// through the built envoy: an unchanged row runs and prints help, and a retired or split row
// exits 2, sends no request, and names each new form of its row in order, with its note. Bare
// envoy prints its help on stdout and exits 0 (spec line 1826).
func TestMigrationRowsThroughTheBinary(t *testing.T) {
	table := specMigration(t)
	r := newEnvoyRecorder(t)
	ran := 0
	for _, row := range table.Rows {
		switch row.Class {
		case "retired name":
			continue
		case "unchanged":
			c, requests := r.run(t, callArgs(t, row.Old)...)
			if c.exit != 0 || !strings.Contains(c.stdout, "Usage:") || c.stderr != "" || len(requests) != 0 {
				t.Errorf("%s (line %d): exit %d, stdout %q, stderr %q, requests %q; want help on stdout, exit 0, no request", row.Old, row.Line, c.exit, c.stdout, c.stderr, requests)
			}
		default:
			want := rowCall(t, row)
			c, requests := r.run(t, want.args...)
			if fault := refusalFault(want, c.exit, c.stdout, c.stderr); fault != "" || len(requests) != 0 {
				t.Errorf("%s (line %d): %s; requests %q", row.Old, row.Line, fault, requests)
			}
		}
		ran++
	}
	if ran != 38 {
		t.Fatalf("ran %d rows; the table has 38 rows of envoy", ran)
	}
	if c, requests := r.run(t); c.exit != 0 || !strings.Contains(c.stdout, "Usage:") || c.stderr != "" || len(requests) != 0 {
		t.Errorf("bare envoy: exit %d, stdout %q, stderr %q, requests %q", c.exit, c.stdout, c.stderr, requests)
	}
}

// TestMigrationCombinations reads each legal call that the form rules above the spec's table
// allow (spec lines 1775 to 1780): every mix, order and spelling of the ps flags with and
// without an ignored word, send and notify flags before a session and a topic target, and the
// broadcast flags with the words after -- and with no --. Each exits 2 and names the forms its
// rows give. All of them run in the process; one order of each set of flags also runs through
// the built envoy, which must send no request.
func TestMigrationCombinations(t *testing.T) {
	table := specMigration(t)
	calls := combinations(t, table)
	counts := map[string]int{}
	for command, list := range calls {
		counts[command] = len(list)
	}
	if want := map[string]int{"ps": 114, "send": 16, "notify": 6, "broadcast": 2120}; !sameCounts(counts, want) {
		t.Fatalf("the form rules expand to %v calls; want %v", counts, want)
	}
	program := newProgram(migration)
	var stdout, stderr bytes.Buffer
	program.Root.SetOut(&stdout)
	program.Root.SetErr(&stderr)
	faults := 0
	for _, command := range []string{"ps", "send", "notify", "broadcast"} {
		for _, want := range calls[command] {
			stdout.Reset()
			stderr.Reset()
			exit := program.Run(context.Background(), want.args)
			if fault := refusalFault(want, exit, stdout.String(), stderr.String()); fault != "" {
				if faults++; faults <= 40 {
					t.Errorf("%s: %s", want.name, fault)
				}
			}
		}
	}
	if faults > 40 {
		t.Errorf("%d calls in all were not refused as their rows say; the first 40 are above", faults)
	}

	r := newEnvoyRecorder(t)
	seen := map[string]bool{}
	ran := 0
	for _, command := range []string{"ps", "send", "notify", "broadcast"} {
		for _, want := range calls[command] {
			set := slices.Clone(want.args)
			slices.Sort(set)
			key := strings.Join(set, " ")
			if seen[key] {
				continue
			}
			seen[key] = true
			c, requests := r.run(t, want.args...)
			if fault := refusalFault(want, c.exit, c.stdout, c.stderr); fault != "" || len(requests) != 0 {
				t.Errorf("built envoy %s: %s; requests %q", want.name, fault, requests)
			}
			ran++
		}
	}
	if ran < 100 {
		t.Fatalf("ran %d calls through the built envoy; want one for each set of flags", ran)
	}
	t.Logf("%d calls in the process, %d through the built envoy", counts["ps"]+counts["send"]+counts["notify"]+counts["broadcast"], ran)
}

// TestCatalogueMigrationTable reads the migration member of the built envoy's help --json: the
// same rows as the spec's table, in its order, with the same class, new forms and note. Then each
// retired or split old form that the catalogue lists runs through the built envoy and must exit
// 2, send no request and name the catalogue's new forms, so a row the binary does not refuse as
// it declares fails here.
func TestCatalogueMigrationTable(t *testing.T) {
	table := specMigration(t)
	r := newEnvoyRecorder(t)
	c, _ := r.run(t, "help", "--json")
	var catalogue struct {
		Migration *[]specRow `json:"migration"`
	}
	if c.exit != 0 || json.Unmarshal([]byte(c.stdout), &catalogue) != nil || catalogue.Migration == nil {
		t.Fatalf("help --json: exit %d, no migration member in %.300q", c.exit, c.stdout)
	}
	listed := *catalogue.Migration
	if len(listed) != len(table.Rows) {
		t.Errorf("the catalogue lists %d migration rows; the spec's table has %d", len(listed), len(table.Rows))
	}
	for i, want := range table.Rows {
		if i >= len(listed) {
			t.Errorf("the catalogue lacks row %d, %q (line %d)", i+1, want.Old, want.Line)
			continue
		}
		got := listed[i]
		if got.Old != want.Old || got.Class != want.Class || !slices.Equal(got.New, want.New) || got.Note != want.Note {
			t.Errorf("catalogue row %d = %q %q %q %q; the spec's line %d is %q %q %q %q", i+1, got.Old, got.Class, got.New, got.Note, want.Line, want.Old, want.Class, want.New, want.Note)
		}
	}
	refused := 0
	for _, row := range listed {
		if row.Class != "retired" && row.Class != "split" {
			continue
		}
		want := rowCall(t, row)
		c, requests := r.run(t, want.args...)
		if fault := refusalFault(want, c.exit, c.stdout, c.stderr); fault != "" || len(requests) != 0 {
			t.Errorf("the catalogue's row %q: %s; requests %q", row.Old, fault, requests)
		}
		refused++
	}
	if refused == 0 {
		t.Fatal("the catalogue lists no retired or split row, so no old form ran: UNKNOWN")
	}
}

// TestTheRetiredNameIsNoExecutable is c-tree part (8): a shell whose PATH holds only the built
// envoy answers 127 for envoy-send, and no file of that name is beside envoy. The control runs
// envoy itself through the same shell.
func TestTheRetiredNameIsNoExecutable(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(cmdtest.Build(t, "envoy"), filepath.Join(dir, "envoy")); err != nil {
		t.Fatal(err)
	}
	shell := func(line string) int {
		cmd := exec.Command("/bin/sh", "-c", line)
		cmd.Env, cmd.Dir = []string{"PATH=" + dir, "HOME=" + t.TempDir()}, t.TempDir()
		err := cmd.Run()
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return 0
	}
	if exit := shell("envoy --version >/dev/null"); exit != 0 {
		t.Fatalf("control: envoy --version through the shell exited %d", exit)
	}
	if exit := shell("envoy-send " + oldSession + " hello 2>/dev/null"); exit != 127 {
		t.Errorf("envoy-send exited %d; want 127, no such command", exit)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "envoy" {
		t.Fatalf("the PATH directory holds %v (%v); want envoy alone", entries, err)
	}
}

// TestMigrationScripts runs the scenarios of testdata/migration: old forms that exit 2 before
// any connection to the listener or the socket.
func TestMigrationScripts(t *testing.T) {
	clitest.Scripts(t, cmdtest.Build(t, "envoy", "testhooks"), testscript.Params{
		Dir:  filepath.Join("testdata", "migration"),
		Cmds: map[string]func(*testscript.TestScript, bool, []string){"envoy-exit": envoyExit},
	})
}
