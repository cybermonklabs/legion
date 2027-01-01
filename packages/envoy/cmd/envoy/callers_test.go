// Package main includes a caller check that reads envoy's command tree in-process.
// When the check adds dispatch, it will read both command trees through help --json.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	retiredExecutable = "envoy-send"
	retiredScript     = "scripts/envoy"
)

var commandWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

type word struct {
	text                   string
	quoted, opaque, assign bool
	at, end                int
	source                 span
}

type textForm struct {
	path         string
	line, column int
	text         string
	problem      string
	replacements []string
	// row says that the form is an old form of a row of the migration table: a form the table
	// retires or splits, or the retired executable of its retired-name row.
	row bool
}

type notCommand struct{ path, text, why string }

var notCommands = []notCommand{
	{"packages/envoy/internal/bus/role_lane.go", "envoy role lane:", "a log message of the listener's role lane"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy message ID key`", "the startup log line of each NATS client that reads the message ID key"},
	{"packages/envoy/cmd/envoy/examples_test.go", "envoy topic follow --no-such-flag notifications.team.example", "a test that holds envoy to refuse an unknown flag"},
	{"packages/claude-envoy/.changes/unreleased/INFRA-3469-Removed-20261231-025838.yaml", "`bin/envoy-send.ts` is gone", "this change's release note, which says that envoy-send is gone"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper restored the stream`", "the stream keeper's success log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper raised a bucket`", "the stream keeper's bucket replication log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper could not restore the stream`", "the stream keeper's failed restore log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper could not raise a bucket`", "the stream keeper's failed bucket replication log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper's grant now covers a bucket the server refused it`", "the stream keeper's log when a grant resumes"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats older retention durable deleted`", "the stream keeper's cleanup log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats older retention durable left in place:", "the stream keeper's warning when it keeps an older durable"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats async error`", "the listener's log during a missing grant"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper may not raise a bucket under its grant;", "the stream keeper's warning when its grant refuses a bucket, quoted across two lines"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "logs `envoy nats keeper could not raise a", "the stream keeper's failed bucket replication log, quoted across two lines"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats stream retention switched; the", "the stream keeper's log when it switches the stream to interest retention"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "leaves the stream as it is (`envoy nats stream", "the stream keeper's warning when no retention durable covers a subject"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "blocks the switch (`envoy", "the stream keeper's error when a durable of this build's name has other settings"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "is logged (`envoy nats", "the stream keeper's log when the grant refuses the retention durable"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "logs one of `envoy nats", "the stream keeper's warning when the durable is not created before the stream's ensure"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats retention durable not", "the stream keeper's warning when the durable is not created before its stream pass"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats stream not ensured once its retention", "the stream keeper's warning when the stream is not ensured after it takes the durable on"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "or `envoy nats stream retention", "the stream keeper's warning when the switch to interest retention fails"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats stream runs interest retention at a lower generation", "the log of a listener that leaves a lower generation's interest stream as it is"},
	{"docs/testing/a-test-that-deletes-a-kv-watchers-consumer.md", "`envoy nats disconnected`", "the bus log that the test reads as evidence of disconnection"},
	{"docs/testing/a-test-that-deletes-a-kv-watchers-consumer.md", "`envoy nats reconnected`", "the bus log that the test reads as evidence of reconnection"},
	{"docs/testing/the-store-audit.md", "`envoy nats reconnected`", "the reconnect log that the store audit reads"},
	{"packages/envoy/cmd/listener/README.md", "`envoy nats credential refused at start; trying again`", "the listener's retry warning at startup"},
	{"packages/envoy/docs/architecture.md", "`envoy census record`", "the listener's census log message"},
	{"packages/envoy/docs/architecture.md", "`envoy nats reconnect hooks have not succeeded`", "the listener log that triggers the reconnect alarm"},
	{"packages/envoy/.changes/unreleased/INFRA-8286-Added-20261222-120000.yaml", "`envoy census record`", "the listener's census log message, which this change's release note names"},
	{"packages/envoy/.changes/unreleased/pr4296-Fixed-20261117-004543.yaml", "`envoy nats async error`", "the connection's warning for a refused bucket read, which this change's release note names"},
	{"packages/envoy/.changes/unreleased/pr4343-start-waits-on-the-cluster.yaml", "`envoy nats kv bucket not applied yet, waiting`", "the start's log while a bucket's raised copies apply, which this change's release note names"},
	{"packages/envoy/.changes/unreleased/pr4343-start-waits-on-the-cluster.yaml", "`envoy nats stream has no leader yet, waiting`", "the start's log while the raised stream elects its leader, which this change's release note names"},
	{"packages/envoy/infra/gcp/natshub_listener_test.go", "example.invalid/envoy --privileged x", "a listener image name with a space, which the test holds the image check to refuse; envoy is the image's last path segment, not a command"},
	{"packages/envoy/cmd/envoy/startup_test.go", "the path of scripts/envoy of sjawhar/dotfiles", "c-requests part (4) names the old script that it times the new forms against"},
	{"packages/envoy/cmd/envoy/startup_test.go", "repos/sjawhar/dotfiles/contents/scripts/envoy?ref=4e960e1ed1cf", "the gh api call that fetches the old script that c-requests part (4) times"},
	{"packages/envoy/cmd/envoy/startup_test.go", `"envoy role view ROLE --message TEXT"`, "a new form with an inline body that TestStartupCasesNameEachLeafWithAnOldForm writes on purpose, to show that startupCases takes a leaf's row without one"},
	{"scripts/e2e/docs/dispatch-compose-credential.md", "`envoy nats reconnect attempt failed`", "the NATS client's reconnect log, in which the Compose credential proof reads the hub's Authorization Violation"},
	{"packages/envoy/cmd/envoy/testdata/tree/inventory.json", "the new form of the retired name envoy-send.ts", "a source of the tree tests' path inventory, which cites the spec row whose new form is the path session send"},
}

type unreadPath struct{ prefix, why string }

var unreadPaths = []unreadPath{
	{"bazel/casecap/fragments/", "bazel/casecap/graph.py lets no test but their owner read the case-cap files, which hold test labels, case names and seconds that this check reads in the tests themselves"},
	{"bazel/test-case-exceptions.tsv", "the case-cap graph's own table, which bazel/casecap/graph.py lets no other test read"},
	{"bazel/go/testdata/node_modules/hidden/go.mod", "a module file below node_modules, which REPO.bazel hides from every package's tree; it is visible only to bazel/go's module check and holds no envoy text"},
}

// migrationFile is a file of the migration table or of its tests. It names old forms on purpose, so
// the check reads it and excuses each old form of a table row that it finds there: the task's
// done-means is no old form outside the migration table and its tests. An unknown path or flag in
// such a file still fails, unless notCommands excuses its text.
type migrationFile struct{ path, why string }

var migrationFiles = []migrationFile{
	{"packages/envoy/cmd/envoy/migration.go", "the migration table, and the refusal that reads each old form by it"},
	{"packages/envoy/cmd/envoy/migration_test.go", "the tests of the refusal of each old form, the retired envoy-send among them"},
	{"packages/envoy/cmd/envoy/startup_test.go", "c-requests part (4), which times each old form of the table against its new form, and its test of the rows it takes"},
	{"packages/envoy/cmd/envoy/testdata/migration/table.json", "the spec's migration table, which the migration tests read"},
}

// inMigrationFiles takes out the old forms of table rows found in files, and gives each listed
// file that held none.
func inMigrationFiles(forms []textForm, files []migrationFile) (left []textForm, unused []migrationFile) {
	used := make([]bool, len(files))
	for _, form := range forms {
		k := slices.IndexFunc(files, func(f migrationFile) bool { return f.path == form.path })
		if k < 0 || !form.row {
			left = append(left, form)
			continue
		}
		used[k] = true
	}
	for i, f := range files {
		if !used[i] {
			unused = append(unused, f)
		}
	}
	return left, unused
}

var checkFiles = []string{"callers_test.go", "callers_cases_test.go", "callers_reader_test.go", "callers_literals_test.go", "callers_docker_test.go", "callers_recipe_test.go"}

func skippedPath(path string) bool {
	dir, file := filepath.Split(path)
	return (dir == "packages/envoy/cmd/envoy/" && slices.Contains(checkFiles, file)) ||
		file == "CHANGELOG.md" ||
		(slices.Contains(strings.Split(path, "/"), ".changes") && !strings.Contains(path, "/unreleased/"))
}

type formCheck struct {
	root *cobra.Command
	// program is the envoy program whose command tree root is. The check asks its refusal of an old
	// form for the new forms to name.
	program *clikit.Program
	table   []clikit.MigrationRow
}

func newFormCheck(table []clikit.MigrationRow) formCheck {
	program := newProgram(table)
	return formCheck{root: program.Root, program: program, table: table}
}

// oldCommand gives the word after envoy in the old form of a row of the migration table, or "" for
// a row whose old form does not run envoy, such as the retired executable's.
func oldCommand(row clikit.MigrationRow) string {
	words := strings.Fields(row.Old)
	if len(words) < 2 || words[0] != "envoy" {
		return ""
	}
	return words[1]
}

// retiresCommand says whether a row of the migration table retires or splits the old command.
func retiresCommand(row clikit.MigrationRow, command string) bool {
	return command != "" && oldCommand(row) == command && row.Class != unchanged
}

// retires says whether a row of the migration table retires or splits the old command.
func (c formCheck) retires(command string) bool {
	return slices.ContainsFunc(c.table, func(row clikit.MigrationRow) bool { return retiresCommand(row, command) })
}

// tableRefusal gives the lines of the program's own refusal of args (refusalLines), in the order it
// prints them. It asks Before, which runs refuseOldForm, the refusal by the migration table, and,
// where that refuses nothing, refuseSourceEnvoy, which reads no table. Where Before refuses nothing
// and the words reach a group whose flags parse and leave words after it, it asks GroupError,
// groupRefusal, which the program reaches only there and which refuses a word after envoy role by
// the table. group and words are that group and those words, from the Find and the strict parse
// that the check's problem has already made. It gives nil where neither refuses args.
func (c formCheck) tableRefusal(args []string, group *cobra.Command, words []string) []string {
	if c.program == nil {
		return nil
	}
	_, err := c.program.Before(args)
	if err == nil && c.program.GroupError != nil && group != nil && len(words) > 0 {
		err = c.program.GroupError(group, words)
	}
	var refusal *clikit.CommandError
	if !errors.As(err, &refusal) {
		return nil
	}
	return refusalLines(refusal)
}

// refusalLines gives the lines of a usage refusal that envoy prints, in its order: each problem,
// then each non-empty line of its hint. It leaves out what envoy adds as it prints any usage
// refusal (clikit's refuse): the detail "<command> was not called: <n> problems" above the lines,
// and the hint lines "Allowed flags: ..." and "Example: ..." below them. A table refusal puts its
// header in the problems and the new forms and notes in the hint, one to a line.
func refusalLines(refusal *clikit.CommandError) []string {
	lines := slices.Clone(refusal.Problem.Problems)
	for line := range strings.SplitSeq(refusal.Problem.Hint, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// newPath says whether a line of the program's refusal is a new form: its command path, as the
// program's splitForm reads it, is the command path of a new form of the table.
func (c formCheck) newPath(line string) bool {
	path, _ := splitForm(line)
	return slices.ContainsFunc(c.table, func(row clikit.MigrationRow) bool {
		return slices.ContainsFunc(row.New, func(form string) bool {
			formPath, _ := splitForm(form)
			return formPath == path
		})
	})
}

// paths gives the command path of each new form of the rows that retire or split the old command,
// each path once, in the order of the table.
func (c formCheck) paths(command string) []string {
	var paths []string
	for _, row := range c.table {
		if !retiresCommand(row, command) {
			continue
		}
		for _, form := range row.New {
			if path, _ := splitForm(form); !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}
	return paths
}

// executableRow gives the row of the migration table whose old form runs the retired executable.
func (c formCheck) executableRow() (clikit.MigrationRow, bool) {
	for _, row := range c.table {
		if row.Class == retiredName && strings.Contains(row.Old, retiredExecutable) {
			return row, true
		}
	}
	return clikit.MigrationRow{}, false
}

// oldForm is what the check says of a call of an old command: what lines, the program's own refusal
// of the same words (tableRefusal), says. It names the new forms of the rows that the program picks
// for those words, and calls the old command split when they are more than one (a split row names
// each new form, a retired row its one). A refusal that names no new form, such as that of a
// --source other than envoy, is quoted. Where the program refuses nothing by the table, as envoy
// role --json with no ROLE, the check names the command path of each new form of the command's
// rows.
func (c formCheck) oldForm(command string, lines []string) formVerdict {
	forms := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return !c.newPath(line) })
	switch {
	case len(forms) == 0 && len(lines) > 0:
		return formVerdict{problem: fmt.Sprintf("envoy %s is refused: %s", command, strings.Join(lines, " ")), row: true}
	case len(forms) == 0:
		forms = c.paths(command)
	}
	class := retired
	if len(forms) > 1 {
		class = split
	}
	return formVerdict{problem: fmt.Sprintf("envoy %s is %s: use %s", command, class, strings.Join(forms, " or ")), replacements: forms, row: true}
}

func trimmed(token string) string {
	token, _, _ = strings.Cut(token, `\`)
	return strings.TrimRight(token, ".,:;!?")
}

func name(w word) string {
	if w.quoted {
		return w.text
	}
	return trimmed(w.text)
}

// noWord stands for a word that names no command and no flag of envoy: a placeholder, a quoted --,
// or a dash word that isFlag refuses.
const noWord = "\x00"

// argument gives the word that the program's parser reads for w.
func argument(w word, p place) string {
	switch {
	case w.text == "--":
		if w.quoted {
			return noWord
		}
		return "--"
	case placeholderWord(w, p):
		return noWord
	case isFlag(w):
		if before, after, ok := strings.Cut(w.text, "="); ok {
			return trimmed(before) + "=" + after
		}
		dashes := "-"
		if strings.HasPrefix(w.text, "--") {
			dashes = "--"
		}
		return dashes + trimmed(strings.TrimLeft(w.text, "-"))
	case strings.HasPrefix(w.text, "-") && w.text != "-":
		return noWord
	default:
		return name(w)
	}
}

// anyValue takes any text: the check judges which flags a command has, not their values.
type anyValue string

func (v *anyValue) String() string     { return string(*v) }
func (v *anyValue) Set(s string) error { *v = anyValue(s); return nil }
func (*anyValue) Type() string         { return "string" }

// flagsOf copies the flags that cmd takes, its own and those its ancestors share with it: names,
// shorthands and NoOptDefVal, with values that take any text, and no hidden flag. A copy keeps each
// text apart from the next and from the program's own flags.
func flagsOf(cmd *cobra.Command) *pflag.FlagSet {
	flags := pflag.NewFlagSet(cmd.CommandPath(), pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	add := func(f *pflag.Flag) {
		if f.Hidden || flags.Lookup(f.Name) != nil {
			return
		}
		short := f.Shorthand
		if flags.ShorthandLookup(short) != nil {
			short = ""
		}
		flags.AddFlag(&pflag.Flag{Name: f.Name, Shorthand: short, Value: new(anyValue), NoOptDefVal: f.NoOptDefVal})
	}
	cmd.LocalFlags().VisitAll(add)
	cmd.InheritedFlags().VisitAll(add)
	return flags
}

// unknownFlagName names the flag of a *pflag.NotExistError as envoy does, or gives "" for any
// other result.
func unknownFlagName(err error) string {
	var unknown *pflag.NotExistError
	switch {
	case !errors.As(err, &unknown):
		return ""
	case unknown.GetSpecifiedShortnames() != "":
		return "-" + unknown.GetSpecifiedName()
	default:
		return "--" + unknown.GetSpecifiedName()
	}
}

var metavariable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func placeholderWord(w word, p place) bool {
	return w.opaque || (p != shellCommand && !w.quoted && (w.text == "..." || w.text == "…" || metavariable.MatchString(trimmed(w.text))))
}

func isFlag(w word) bool {
	t := w.text
	if strings.ContainsAny(t, " \t") {
		return false
	}
	return len(t) > 1 && t[0] == '-' && t != "--" && !strings.ContainsAny(t[1:2], "0123456789")
}

func showsCommand(words []word, p place) bool {
	if p != literalString && p != argumentList {
		return true
	}
	return slices.ContainsFunc(words, isFlag) || (len(words) > 0 && strings.HasPrefix(words[0].text, "--") && !words[0].quoted)
}

type formVerdict struct {
	problem      string
	replacements []string
	row          bool
}

// problem judges the words after envoy as the program's own parser reads them: cobra's Find gives
// the command, and pflag, on a copy of that command's flags, gives its positional words and its
// first unknown flag. Then the contract's policy: a placeholder where a subcommand goes passes, a
// group named alone passes in a code span (a mention of the group) and, in another text that shows
// a command, fails when the program's migration table refuses its bare call, a retired form fails
// with the new forms that the program's own refusal of the same words names (oldForm), an unknown
// first word fails only where the text shows a command (decision 78), an unknown path fails with
// --help too, and a leaf's operands and the flags' values are not judged. Of an unknown path and
// an unknown flag, it names the one that the text writes first.
func (c formCheck) problem(words []word, p place) formVerdict {
	first := showsCommand(words, p)
	if first && len(words) > 1 && words[0].text == "--" && !words[0].quoted {
		return formVerdict{problem: "envoy runs no command after --"}
	}
	args := make([]string, len(words))
	for i, w := range words {
		args[i] = argument(w, p)
	}
	// Find fails only at a root with no Args, such as the small tree of
	// TestAValuedFlagTakesTheNextWord, and then for the word that the policy below judges.
	cmd, rest, findErr := c.root.Find(args)
	loose := flagsOf(cmd)
	loose.ParseErrorsAllowlist.UnknownFlags = true
	_ = loose.Parse(rest)
	strict := flagsOf(cmd)
	strictErr := strict.Parse(rest)
	unknown := unknownFlagName(strictErr)
	// refusal is the program's own refusal of the same words (tableRefusal), asked at most once,
	// with the group and the words after it from the Find and the strict parse above.
	refusal := sync.OnceValue(func() []string {
		var group *cobra.Command
		if findErr == nil && cmd.HasSubCommands() && strictErr == nil {
			group = cmd
		}
		return c.tableRefusal(args, group, strict.Args())
	})
	retiredGroup := func() (formVerdict, bool) {
		if c.retires(cmd.Name()) && cmd.Parent() == c.root && cmd.HasSubCommands() {
			return c.oldForm(cmd.Name(), refusal()), true
		}
		return formVerdict{}, false
	}
	noFlag := func() formVerdict {
		if v, ok := retiredGroup(); ok {
			return v
		}
		return formVerdict{problem: fmt.Sprintf("%s has no flag %s", cmd.CommandPath(), unknown)}
	}
	if positional := loose.Args(); cmd.HasSubCommands() && len(positional) > 0 {
		next := positional[0]
		// The strict parse stops at the unknown flag, so the words it kept come before that flag.
		flagFirst := unknown != "" && len(strict.Args()) == 0
		switch {
		case next == noWord:
			if v, ok := retiredGroup(); ok {
				return v
			}
			return formVerdict{}
		case cmd == c.root:
			if c.retires(next) {
				return c.oldForm(next, refusal())
			}
			if flagFirst {
				return noFlag()
			}
			if first && commandWord.MatchString(next) {
				return formVerdict{problem: "envoy has no command " + next}
			}
		case flagFirst:
			return noFlag()
		default:
			if v, ok := retiredGroup(); ok {
				return v
			}
			return formVerdict{problem: fmt.Sprintf("%s has no command %s", cmd.CommandPath(), next)}
		}
	}
	if unknown != "" {
		return noFlag()
	}
	// A group named alone shows its help, and in a code span it is a mention of the group, such as
	// the `envoy role` group. Where a text shows a command, the program runs the call, and its
	// migration table refuses the bare call of a retired group, as envoy role with no ROLE since
	// base 2535d44: that call is the old command with no word.
	if first && p != codeSpan && cmd != c.root && len(loose.Args()) == 0 && refusal() != nil {
		if v, ok := retiredGroup(); ok {
			return v
		}
	}
	return formVerdict{}
}

type textScan struct {
	forms  []textForm
	texts  int
	values int
}

type reading struct {
	line, column int
	words        []word
	place        place
	retired      string
}

func isRetiredScript(text string, s, e int) bool {
	return s >= 0 && text[s:e] == retiredScript &&
		(s == 0 || !boundaryByte(text[s-1], ".-")) &&
		(e == len(text) || !boundaryByte(text[e], "/-")) &&
		(e+1 >= len(text) || text[e] != '.' || !boundaryByte(text[e+1], ""))
}

func commandText(head string, words []word) string {
	parts := []string{head}
	for _, w := range words {
		switch {
		case w.quoted && w.opaque:
			parts = append(parts, `"`+w.text+`"`)
		case (w.quoted && (w.text == "" || strings.ContainsAny(w.text, " \t\r\n\"'\\$`|;&()<>*?[]{}#~!"))) || strings.ContainsAny(w.text, " \t\r\n"):
			parts = append(parts, "'"+strings.ReplaceAll(w.text, "'", `'\''`)+"'")
		default:
			parts = append(parts, w.text)
		}
	}
	return strings.Join(parts, " ")
}

func readText(path string, content []byte) ([]reading, bool) {
	if !bytes.Contains(content, []byte("envoy")) {
		return nil, true
	}
	src := string(content)
	starts := lineStarts(src)
	locate := func(at int) (int, int) {
		n := sort.Search(len(starts), func(i int) bool { return starts[i] > at })
		return n, at - starts[n-1]
	}
	bare := func(ws []word) []word {
		ws = slices.Clone(ws)
		for k := range ws {
			ws[k].source = span{}
		}
		return ws
	}
	var out []reading
	retired := map[int][]word{}
	calls, parsed := readCalls(path, src)
	for _, c := range calls {
		if c.retired {
			retired[c.end] = bare(c.words)
			continue
		}
		line, column := locate(c.at)
		out = append(out, reading{line: line, column: column, words: bare(c.words), place: c.place})
	}
	for _, name := range []string{retiredExecutable, retiredScript} {
		for at := 0; ; {
			k := strings.Index(src[at:], name)
			if k < 0 {
				break
			}
			s := at + k
			e := s + len(name)
			at = e
			if name == retiredScript && !isRetiredScript(src, s, e) {
				continue
			}
			if name == retiredExecutable && ((s > 0 && boundaryByte(src[s-1], ".@-")) || (e < len(src) && boundaryByte(src[e], "-"))) {
				continue
			}
			line, column := locate(s)
			out = append(out, reading{line: line, column: column, words: retired[e], retired: name})
		}
	}
	return out, parsed
}

func (c formCheck) judge(path string, readings []reading) textScan {
	var scan textScan
	for _, r := range readings {
		scan.texts++
		if r.place == literalString || r.place == argumentList || r.place == commandObject {
			scan.values++
		}
		form := textForm{path: path, line: r.line, column: r.column, text: r.retired}
		switch r.retired {
		case "":
			v := c.problem(r.words, r.place)
			if v.problem == "" {
				continue
			}
			form.text, form.problem, form.replacements, form.row = commandText("envoy", r.words), v.problem, v.replacements, v.row
		case retiredScript:
			invocation := commandText("envoy", r.words)
			form.problem = retiredScript + " is retired: use " + invocation + " from PATH"
			if v := c.problem(r.words, shellCommand); v.problem != "" {
				form.problem, form.replacements = retiredScript+" is retired: "+v.problem, v.replacements
			} else if len(r.words) != 0 {
				form.replacements = []string{invocation}
			}
		default:
			form.problem = retiredExecutable + " is retired"
			if row, ok := c.executableRow(); ok && len(row.New) > 0 {
				form.replacements, form.row = row.New[:1], true
				form.problem += ": use " + form.replacements[0]
			}
		}
		scan.forms = append(scan.forms, form)
	}
	return scan
}

func (c formCheck) text(path string, content []byte) textScan {
	readings, _ := readText(path, content)
	return c.judge(path, readings)
}

func boundaryByte(b byte, extra string) bool {
	return b == '_' || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || ('0' <= b && b <= '9') || strings.IndexByte(extra, b) >= 0
}

type treeScan struct {
	files        int
	skipped      int
	texts        int
	values       int
	forms        []textForm
	unreadCounts []int
}

type fileRead struct {
	skipped, found, unread, refused bool
	readings                        []reading
}

func readTree(root string, tracked []string) []fileRead {
	files := make([]fileRead, len(tracked))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(tracked) {
					return
				}
				f, path := &files[i], tracked[i]
				if skippedPath(path) {
					f.skipped = true
					continue
				}
				at := filepath.Join(root, filepath.FromSlash(path))
				info, err := os.Stat(at)
				if err != nil {
					f.unread = true
					continue
				}
				f.found = true
				if info.IsDir() {
					continue
				}
				content, err := os.ReadFile(at)
				if err != nil {
					f.unread = true
					continue
				}
				if bytes.IndexByte(content[:min(len(content), 8000)], 0) < 0 {
					readings, parsed := readText(path, content)
					f.readings, f.refused = readings, !parsed
				}
			}
		}()
	}
	wg.Wait()
	return files
}

func (c formCheck) tree(root string, tracked []string) (treeScan, error) {
	return c.judgeTree(root, tracked, readTree(root, tracked))
}

// judgeTree judges the files that readTree read from tracked under root, one for each tracked path.
func (c formCheck) judgeTree(root string, tracked []string, files []fileRead) (treeScan, error) {
	scan := treeScan{unreadCounts: make([]int, len(unreadPaths))}
	if len(tracked) == 0 {
		return scan, errors.New("UNKNOWN: the list of tracked files is empty, so the check read no file")
	}
	var unread, refused []string
	for i, f := range files {
		path := tracked[i]
		switch {
		case f.skipped:
			scan.skipped++
			continue
		case f.found:
			scan.files++
		}
		if f.unread {
			if k := slices.IndexFunc(unreadPaths, func(u unreadPath) bool { return strings.HasPrefix(path, u.prefix) }); k >= 0 {
				scan.unreadCounts[k]++
			} else {
				unread = append(unread, path)
			}
		}
		if f.refused {
			refused = append(refused, path)
		}
		found := c.judge(path, f.readings)
		scan.texts += found.texts
		scan.values += found.values
		scan.forms = append(scan.forms, found.forms...)
	}
	switch {
	case len(unread) > 0:
		return scan, fmt.Errorf("UNKNOWN: the check could not read %d tracked files under %s, among them %s", len(unread), root, strings.Join(unread[:min(len(unread), 10)], ", "))
	case len(refused) > 0:
		return scan, fmt.Errorf("UNKNOWN: the YAML parser refused %d tracked files that hold envoy: %s", len(refused), strings.Join(refused[:min(len(refused), 10)], ", "))
	case scan.files == 0:
		return scan, errors.New("UNKNOWN: the check read no file")
	case scan.texts == 0:
		return scan, fmt.Errorf("UNKNOWN: the check read %d files and no envoy text", scan.files)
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
			if e.path != form.path {
				return false
			}
			for from := 0; ; {
				k := strings.Index(line[from:], e.text)
				if k < 0 {
					return false
				}
				if from+k <= form.column && form.column < from+k+len(e.text) {
					return true
				}
				from += k + 1
			}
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

func trackedFiles(root string) ([]string, error) {
	var listed []byte
	var err error
	if runfile := os.Getenv("ENVOY_TRACKED_FILES"); runfile != "" {
		listed, err = os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), runfile))
	} else {
		listed, err = exec.Command("git", "-C", root, "ls-files", "-z", "--deduplicate").Output()
	}
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(string(listed), func(r rune) bool { return r == 0 }), nil
}

// repositoryRead is a read of the repository: its tracked paths under root, and for each path what
// readTree read there.
type repositoryRead struct {
	root    string
	tracked []string
	files   []fileRead
	err     error
	by      string
	took    time.Duration
}

// sharedRepository holds the one read of the repository that the tests of a process share, so
// that TestEveryTextNamesACurrentEnvoyForm and TestTheFormCheckAgreesWithTheProgram judge the same
// readings and a run of both reads each tracked file once.
var sharedRepository struct {
	once sync.Once
	read repositoryRead
}

// readRepository gives the process's read of the repository, which the first test that calls it
// makes. Each test that calls it fails with UNKNOWN when the tracked files could not be listed.
func readRepository(t *testing.T) repositoryRead {
	t.Helper()
	root := testcheckout.RepositoryRoot(t)
	sharedRepository.once.Do(func() {
		started := time.Now()
		read := repositoryRead{root: root, by: t.Name()}
		read.tracked, read.err = trackedFiles(root)
		if read.err == nil {
			read.files = readTree(root, read.tracked)
		}
		read.took = time.Since(started)
		sharedRepository.read = read
	})
	read := sharedRepository.read
	if read.err != nil {
		t.Fatalf("UNKNOWN: read the tracked files: %v", read.err)
	}
	t.Logf("the %d tracked files under %s were read once in this process, by %s in %v", len(read.tracked), read.root, read.by, read.took.Round(time.Millisecond))
	return read
}

// TestEveryTextNamesACurrentEnvoyForm reads every tracked file of the repository and fails on each
// text that runs envoy with a form the migration table retires or splits, with a path or flag the
// envoy command lacks, or that names the retired envoy-send or scripts/envoy. It reads envoy in four
// places: Markdown code spans and fences, shell commands, string literals, and argument lists. In
// the first two an unknown first word fails too; in the last two it fails when the text shows a
// command (a flag word, -- after envoy, or the args of a command object), and other such texts are
// data. The check's own files and the changelogs, which record the forms that a release changed,
// are not read; the old forms of table rows in the migration table and its tests (migrationFiles)
// are excused. It judges the process's one read of the repository (readRepository).
func TestEveryTextNamesACurrentEnvoyForm(t *testing.T) {
	repository := readRepository(t)
	root, tracked := repository.root, repository.tracked
	scan, err := newFormCheck(migration).judgeTree(root, tracked, repository.files)
	if err != nil {
		t.Fatal(err)
	}
	revision := ""
	if os.Getenv("ENVOY_TRACKED_FILES") == "" {
		head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatalf("UNKNOWN: read the commit: %v", err)
		}
		revision = " at " + strings.TrimSpace(string(head))
	}
	t.Logf("read %d of %d tracked files under %s%s and skipped %d; %d envoy texts, %d of them in string literals and argument lists", scan.files, len(tracked), root, revision, scan.skipped, scan.texts, scan.values)
	left, unused := excused(scan.forms, func(path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	}, notCommands)
	rest, unusedFiles := inMigrationFiles(left, migrationFiles)
	t.Logf("excused %d old forms of table rows in %d files of the migration table and its tests", len(left)-len(rest), len(migrationFiles)-len(unusedFiles))
	for _, form := range rest {
		t.Errorf("%s:%d: %q: %s", form.path, form.line, form.text, form.problem)
	}
	for _, e := range unused {
		t.Errorf("%s: no text %q runs an envoy form there any more; remove it from notCommands", e.path, e.text)
	}
	for _, f := range unusedFiles {
		t.Errorf("%s: the check finds no old form of a table row there any more; remove it from migrationFiles (%s)", f.path, f.why)
	}
	if os.Getenv("ENVOY_TRACKED_FILES") != "" {
		for i, u := range unreadPaths {
			if scan.unreadCounts[i] == 0 {
				t.Errorf("no unread tracked path was excused by %s; remove it from unreadPaths (%s)", u.prefix, u.why)
			}
		}
	}
}

// TestAValuedFlagTakesTheNextWord holds the check to pflag's rules on a small tree: a flag that
// takes a value takes the next word as its value, before the command path is complete and after
// it, in long and short form, and a Boolean flag takes no word.
func TestAValuedFlagTakesTheNextWord(t *testing.T) {
	root := &cobra.Command{Use: "envoy"}
	root.PersistentFlags().StringP("profile", "p", "", "a valued flag of the root")
	group := &cobra.Command{Use: "session"}
	leaf := &cobra.Command{Use: "list", Run: func(*cobra.Command, []string) {}}
	leaf.Flags().BoolP("json", "j", false, "a Boolean flag")
	leaf.Flags().StringP("message", "m", "", "a valued flag")
	group.AddCommand(leaf)
	root.AddCommand(group)
	check := formCheck{root: root}
	for _, tc := range []struct{ text, want string }{
		{"--profile list session list", ""},
		{"-p list session list", ""},
		{"session --profile list list", ""},
		{"session list --message --bogus", ""},
		{"session list -m --bogus", ""},
		{"session list -jm --bogus", ""},
		{"session list -mj --bogus", "envoy session list has no flag --bogus"},
		{"session list --json --bogus", "envoy session list has no flag --bogus"},
		{"session list -j --bogus", "envoy session list has no flag --bogus"},
		{"session list --message=--x --bogus", "envoy session list has no flag --bogus"},
		{"session list --message x --bogus", "envoy session list has no flag --bogus"},
	} {
		var words []word
		for _, w := range strings.Fields(tc.text) {
			words = append(words, word{text: w})
		}
		if got := check.problem(words, shellCommand).problem; got != tc.want {
			t.Errorf("envoy %s: the check said %q, want %q", tc.text, got, tc.want)
		}
	}
}

// programRefuses says whether a fresh envoy refuses args before a command runs, and what it does
// with them: the migration table and --source envoy (Before), the path (Root.Find), an unknown flag
// (ParseFlags), --help, and a group's Args. A leaf's operands and the flags' values are not in the
// contract. Of a refusal by Before or by a group's Args it quotes the lines that envoy prints
// (refusalReason).
func programRefuses(args []string) (bool, string) {
	program := newProgram(migration)
	if _, err := program.Before(args); err != nil {
		return true, "refuses it by the migration table: " + refusalReason(err)
	}
	cmd, rest, err := program.Root.Find(args)
	if err != nil {
		return true, "finds no command: " + err.Error()
	}
	if err := cmd.ParseFlags(rest); err != nil {
		var unknown *pflag.NotExistError
		if errors.As(err, &unknown) {
			return true, "refuses a flag of " + cmd.CommandPath() + ": " + err.Error()
		}
		return false, "runs " + cmd.CommandPath() + " with a flag value that the contract does not judge: " + err.Error()
	}
	if help, _ := cmd.Flags().GetBool("help"); help {
		return false, "prints the help of " + cmd.CommandPath()
	}
	if cmd.HasSubCommands() {
		if err := cmd.ValidateArgs(cmd.Flags().Args()); err != nil {
			return true, "refuses a word after " + cmd.CommandPath() + ": " + refusalReason(err)
		}
	}
	return false, "runs " + cmd.CommandPath()
}

// refusalReason gives the words of a refusal: for a usage error, which carries no detail, so that
// its Error text is empty, the lines that envoy prints for it (refusalLines); else its Error text.
func refusalReason(err error) string {
	var refusal *clikit.CommandError
	if errors.As(err, &refusal) && refusal.Problem.Detail == "" {
		return strings.Join(refusalLines(refusal), " ")
	}
	return err.Error()
}

// agreementException excuses, in the agreement test, the texts of one row of the case table whose
// words after envoy are words, where the contract's policy differs from the program: the check
// finds the text, and envoy does not refuse it.
type agreementException struct {
	id    string
	words []string
	why   string
}

// excuses says whether e excuses a text of row id whose words after envoy are args, where found is
// the problem that the check gives for it and refused says whether envoy refuses args.
func (e agreementException) excuses(id string, args []string, found string, refused bool) bool {
	return found != "" && !refused && e.id == id && slices.Equal(e.words, args)
}

// TestTheFormCheckAgreesWithTheProgram holds the check to the program's own parser. For each text of
// the table and of the repository that shows a command (decision 78), holds no placeholder and is
// not a retired script or executable, the check finds it exactly when a fresh envoy refuses it
// (programRefuses). Where the contract's policy differs from the program, the test excuses a text
// by its shape or by its row: a code span that names a group alone, which the check passes and
// envoy refuses, in the table and in the repository alike, and each exception (agreementException).
// The shape and each exception fail when they excuse no text. The repository's texts come from the
// process's one read of the repository (readRepository).
func TestTheFormCheckAgreesWithTheProgram(t *testing.T) {
	exceptions := []agreementException{
		{"c5-lower-case-word", []string{"session", "whoami", "--help"}, "an unknown path fails with --help too (decision 70), where envoy prints the group's help"},
	}
	type source struct {
		id, path string
		readings []reading
	}
	var table, repository []source
	for _, c := range callerCases {
		readings, _ := readText(c.path, []byte(c.text))
		table = append(table, source{c.id, c.path, readings})
	}
	read := readRepository(t)
	for i, f := range read.files {
		repository = append(repository, source{"", read.tracked[i], f.readings})
	}
	check := newFormCheck(migration)
	// mention is a code span that names a group alone, such as the `envoy role` group: the contract
	// reads it as a mention of the group, where the program runs the group's bare call, and since
	// base 2535d44 refuses a bare envoy role with a usage error.
	mention := func(r reading, args []string) bool {
		if r.place != codeSpan || len(args) != 1 {
			return false
		}
		cmd, rest, err := check.root.Find(args)
		return err == nil && len(rest) == 0 && cmd != check.root && cmd.HasSubCommands()
	}
	used := make([]bool, len(exceptions))
	mentions := 0
	for _, group := range []struct {
		name    string
		sources []source
	}{{"table", table}, {"repository", repository}} {
		compared, bare, left, mentioned := 0, 0, 0, 0
		for _, s := range group.sources {
			for _, r := range s.readings {
				args := make([]string, len(r.words))
				for i, w := range r.words {
					args[i] = argument(w, r.place)
				}
				if r.retired != "" || !showsCommand(r.words, r.place) || slices.Contains(args, noWord) {
					left++
					continue
				}
				compared++
				if len(args) == 0 {
					bare++
				}
				found := check.problem(r.words, r.place).problem
				refused, why := programRefuses(args)
				if (found != "") == refused {
					continue
				}
				if found == "" && mention(r, args) {
					mentioned++
					continue
				}
				if k := slices.IndexFunc(exceptions, func(e agreementException) bool { return e.excuses(s.id, args, found, refused) }); k >= 0 {
					used[k] = true
					continue
				}
				t.Errorf("%s %s %s:%d: envoy %s: the check finds %q, and envoy %s", group.name, s.id, s.path, r.line, strings.Join(args, " "), found, why)
			}
		}
		if compared == bare {
			t.Errorf("UNKNOWN: the test compared no %s text that has a word after envoy (it compared %d of envoy alone and left out %d)", group.name, bare, left)
		}
		t.Logf("%s: compared %d texts with the program, %d of them envoy alone, and left out %d", group.name, compared, bare, left)
		t.Logf("%s: excused %d code spans that name a group alone", group.name, mentioned)
		mentions += mentioned
	}
	if mentions == 0 {
		t.Errorf("no code span that names a group alone differed from the program; remove the shape that excuses it")
	}
	for i, e := range exceptions {
		if !used[i] {
			t.Errorf("the exception for %s, envoy %s (%s), excused no text; remove it", e.id, strings.Join(e.words, " "), e.why)
		}
	}
}

// TestAnAgreementExceptionExcusesOnlyItsOwnDisagreement holds a fixture exception to the
// disagreement it is for: a text of its row, with its words word for word, that the check finds and
// envoy does not refuse. The other direction, another row and other words with the same text when
// joined are not excused.
func TestAnAgreementExceptionExcusesOnlyItsOwnDisagreement(t *testing.T) {
	e := agreementException{id: "zz-row", words: []string{"zz", "yy --help"}, why: "a fixture"}
	for _, tc := range []struct {
		name, id string
		args     []string
		found    string
		refused  bool
		want     bool
	}{
		{"the check finds, envoy runs", "zz-row", []string{"zz", "yy --help"}, "envoy has no command zz", false, true},
		{"the check passes, envoy refuses", "zz-row", []string{"zz", "yy --help"}, "", true, false},
		{"another row", "zz-other", []string{"zz", "yy --help"}, "envoy has no command zz", false, false},
		{"other words, same joined text", "zz-row", []string{"zz", "yy", "--help"}, "envoy has no command zz", false, false},
	} {
		if got := e.excuses(tc.id, tc.args, tc.found, tc.refused); got != tc.want {
			t.Errorf("%s: %s %q (found %q, refused %t): excused %t, want %t", tc.name, tc.id, tc.args, tc.found, tc.refused, got, tc.want)
		}
	}
}

// TestProgramRefusesQuotesTheTableRefusal holds the reason that the agreement test prints to the
// lines that envoy prints (refusalLines) for an old form, for a bare envoy role and for a word that
// a group does not know, of envoy role and of envoy session: each problem, then each line of the
// hint, such as the new form and the note of envoy ps --json.
func TestProgramRefusesQuotesTheTableRefusal(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"ps", "--json"}, "refuses it by the migration table: The old command envoy ps is retired. Use its new form: envoy session list --json One page keeps the bare JSON array."},
		{[]string{"role"}, "refuses it by the migration table: envoy role names no ROLE. Use envoy role view ROLE to look up a role, or envoy role --help for the role commands."},
		{[]string{"role", "ops-lead"}, "refuses a word after envoy role: Unknown command \"ops-lead\" for \"envoy role\". The old command envoy role is retired. Use its new form: envoy role view ROLE"},
		{[]string{"session", "zz"}, "refuses a word after envoy session: Unknown command \"zz\" for \"envoy session\"."},
	} {
		if refused, why := programRefuses(tc.args); !refused || why != tc.want {
			t.Errorf("envoy %s: programRefuses gave %t, %q, want true, %q", strings.Join(tc.args, " "), refused, why, tc.want)
		}
	}
}

// TestTheFormCheckReadsTheMigrationTable shows that the old forms come from the table: without its
// ps rows, the check reads envoy ps in a code span as no command of envoy.
func TestTheFormCheckReadsTheMigrationTable(t *testing.T) {
	text := []byte("Run `envoy ps` for the list.\n")
	if found := newFormCheck(migration).text("docs/example.md", text); len(found.forms) != 1 || !strings.HasPrefix(found.forms[0].problem, "envoy ps ") {
		t.Fatalf("with the table the check found %+v, want envoy ps", found.forms)
	}
	table := slices.DeleteFunc(slices.Clone(migration), func(row clikit.MigrationRow) bool { return oldCommand(row) == "ps" })
	if found := newFormCheck(table).text("docs/example.md", text); len(found.forms) != 1 || found.forms[0].problem != "envoy has no command ps" {
		t.Fatalf("without the ps row the check found %+v, want no command ps", found.forms)
	}
}

// TestTheFormCheckNamesTheCommandPathsWhereTheProgramPicksNoRow builds the check from a fixture
// table, whose new forms no real table holds, and reads old forms for which the program picks no
// row of it: envoy broadcast alone, and envoy role --json with no ROLE. The check names the command
// path of each new form of the command's rows, each path once and in the order of the table.
func TestTheFormCheckNamesTheCommandPathsWhereTheProgramPicksNoRow(t *testing.T) {
	check := newFormCheck([]clikit.MigrationRow{
		{Old: "envoy broadcast WORD...", Class: retired, New: []string{"envoy zz yy --message TEXT"}},
		{Old: "envoy broadcast --all-machines", Class: retired, New: []string{"envoy zz yy --all-machines"}},
		{Old: "envoy role ROLE", Class: retired, New: []string{"envoy zz xx ROLE"}},
		{Old: "envoy role --json ROLE", Class: retired, New: []string{"envoy ww ROLE --json"}},
	})
	for _, tc := range []struct{ path, text, want string }{
		{"cmd/a/main.go", "cmd := exec.Command(\"envoy\", \"broadcast\")\n", "envoy broadcast is retired: use envoy zz yy"},
		{"docs/a.md", "Run `envoy role --json`.\n", "envoy role is split: use envoy zz xx or envoy ww"},
	} {
		if found := check.text(tc.path, []byte(tc.text)); len(found.forms) != 1 || found.forms[0].problem != tc.want {
			t.Errorf("the check found %+v in %q, want one form: %s", found.forms, tc.text, tc.want)
		}
	}
}

// TestTheFormCheckAsksForTheProgramsRefusalOnce counts the check's calls of the program's Before
// while it judges one old form: a bare envoy role in a shell command, an old form of the root, an
// old group with an unknown flag and an old group with a word that the group does not know. The
// check asks for the program's refusal of the words once for each.
func TestTheFormCheckAsksForTheProgramsRefusalOnce(t *testing.T) {
	for _, text := range []string{"envoy role", "envoy ps --json", "envoy role --json", "envoy role ops-lead"} {
		check := newFormCheck(migration)
		before, calls := check.program.Before, 0
		check.program.Before = func(args []string) (*cobra.Command, error) {
			calls++
			return before(args)
		}
		if found := check.text("scripts/a.sh", []byte("#!/bin/sh\n"+text+"\n")); len(found.forms) != 1 || calls != 1 {
			t.Errorf("%s: the check found %+v and called Before %d times, want one form and one call", text, found.forms, calls)
		}
	}
}

// TestTheFormCheckSaysUnknownWhenItReadsNothing runs the check over an empty list, a tracked path it
// cannot read, files with no envoy text, and a YAML file with envoy that the YAML parser refuses.
func TestTheFormCheckSaysUnknownWhenItReadsNothing(t *testing.T) {
	root := t.TempDir()
	for path, text := range map[string]string{
		"README.md":                "# Example\n",
		".github/workflows/c.yaml": "a: [\njobs:\n  a:\n    steps:\n      - run: envoy ps\n",
	} {
		at := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		tracked []string
		want    string
	}{
		{nil, "UNKNOWN: the list of tracked files is empty"},
		{[]string{"README.md", "docs/gone.md"}, "UNKNOWN: the check could not read 1 tracked files"},
		{[]string{"README.md"}, "UNKNOWN: the check read 1 files and no envoy text"},
		{[]string{"README.md", ".github/workflows/c.yaml"}, "UNKNOWN: the YAML parser refused 1 tracked files that hold envoy: .github/workflows/c.yaml"},
	} {
		if _, err := newFormCheck(migration).tree(root, tc.tracked); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("the check of %v returned %v, want %s", tc.tracked, err, tc.want)
		}
	}
}

// TestTheFormCheckReadsALongLineInLinearTime reads lines of about a megabyte in each place, so a
// reader that slows down on long lines, such as the 731 KB single-line file in the repository,
// fails here.
func TestTheFormCheckReadsALongLineInLinearTime(t *testing.T) {
	check := newFormCheck(migration)
	for _, tc := range []struct{ path, text string }{
		{"docs/a.md", strings.Repeat("Run `envoy session list --json` now. ", 28000) + "\n"},
		{"scripts/a.sh", strings.Repeat("envoy session list --dir /a/b; ", 34000) + "\n"},
		{"cmd/a/main.go", `s := "` + strings.Repeat(`envoy session list --dir /a/b\n`, 34000) + "\"\n"},
		{"src/a.ts", "const s = [" + strings.Repeat(`"envoy", "session", "list", `, 34000) + "]\n"},
		{"scripts/a.py", "s = '" + strings.Repeat(`envoy session list \"x\" `, 40000) + "'\n"},
		{"deploy/a.json", `{"a": "` + strings.Repeat("envoy ps is the old form. ", 40000) + `", "command": ["envoy", "session", "list"]}` + "\n"},
		{"deploy/a.yaml", "a: [" + strings.Repeat("envoy, session, list, ", 45000) + "]\n"},
	} {
		started := time.Now()
		found := check.text(tc.path, []byte(tc.text))
		if took := time.Since(started); took > 10*time.Second || len(found.forms) != 0 {
			t.Errorf("%s: the check read %d bytes in %v and found %d forms, want under 10s and none", tc.path, len(tc.text), took, len(found.forms))
		}
	}
}

// TestTheTreeCheckFindsAFormInAFile plants an old form in a file of a tree and runs the check over
// that tree as the repository test runs it, with the check's own files skipped.
func TestTheTreeCheckFindsAFormInAFile(t *testing.T) {
	root := t.TempDir()
	for path, text := range map[string]string{
		"scripts/a.sh": "#!/bin/sh\nenvoy session list --json\nenvoy ps --json\n",
		"packages/envoy/cmd/envoy/callers_test.go": "Run `envoy ps`.\n",
	} {
		at := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scan, err := newFormCheck(migration).tree(root, []string{"scripts/a.sh", "packages/envoy/cmd/envoy/callers_test.go"})
	if err != nil || scan.files != 1 || scan.skipped != 1 || scan.texts != 2 || len(scan.forms) != 1 || scan.forms[0].line != 3 || !strings.HasPrefix(scan.forms[0].problem, "envoy ps ") {
		t.Fatalf("the check read %d files, skipped %d, read %d texts and found %+v (err %v); want 1 file, 1 skipped, 2 texts and envoy ps at line 3", scan.files, scan.skipped, scan.texts, scan.forms, err)
	}
}

// TestAnExceptionExcusesOnlyItsOwnText holds notCommands to the text at the form's own column and
// to texts that are still there.
func TestAnExceptionExcusesOnlyItsOwnText(t *testing.T) {
	line := `log("envoy role lane: ..."); run("envoy ps")`
	forms := []textForm{
		{path: "a.go", line: 1, column: strings.Index(line, "envoy role"), text: "envoy role lane:", problem: "envoy role is retired"},
		{path: "a.go", line: 1, column: strings.Index(line, "envoy ps"), text: "envoy ps", problem: "envoy ps is retired"},
	}
	read := func(string) ([]byte, error) { return []byte(line), nil }
	left, unused := excused(forms, read, []notCommand{{"a.go", "envoy role lane:", "a log"}, {"b.go", "envoy ps", "gone"}})
	if len(left) != 1 || left[0].text != "envoy ps" || len(unused) != 1 || unused[0].path != "b.go" {
		t.Fatalf("excused left %+v and unused %+v, want envoy ps left and b.go unused", left, unused)
	}
}

// TestAMigrationFileExcusesOnlyOldForms holds migrationFiles to the old forms of table rows in the
// listed files: an unknown flag there is left, and so are an old form in another file and
// envoy-send in the tree tests' path inventory, which is no file of the migration table or of its
// tests. A listed file that held no old form is named.
func TestAMigrationFileExcusesOnlyOldForms(t *testing.T) {
	check := newFormCheck(migration)
	table := "packages/envoy/cmd/envoy/migration.go"
	inventory := "packages/envoy/cmd/envoy/testdata/tree/inventory.json"
	forms := check.text(table, []byte("var rows = []string{\"envoy ps --json\", \"envoy session list --bogus\"}\n// envoy-send is gone.\n")).forms
	forms = append(forms, check.text("docs/a.md", []byte("Run `envoy ps`.\n")).forms...)
	forms = append(forms, check.text(inventory, []byte("{\"sources\": [\"the new form of the retired name envoy-send.ts\"]}\n")).forms...)
	if len(forms) != 5 {
		t.Fatalf("the check found %+v, want envoy ps --json, the unknown flag and envoy-send in %s, envoy ps in docs/a.md, and envoy-send in %s", forms, table, inventory)
	}
	left, _ := inMigrationFiles(forms, migrationFiles)
	var texts []string
	for _, form := range left {
		texts = append(texts, form.path+": "+form.text)
	}
	want := []string{table + ": envoy session list --bogus", "docs/a.md: envoy ps", inventory + ": envoy-send"}
	if !slices.Equal(texts, want) {
		t.Fatalf("migration files left %q, want %q", texts, want)
	}
	gone := "packages/envoy/cmd/envoy/gone_test.go"
	if _, unused := inMigrationFiles(forms, []migrationFile{{table, "the table"}, {gone, "gone"}}); len(unused) != 1 || unused[0].path != gone {
		t.Fatalf("the files %s and %s left %+v unused, want %s", table, gone, unused, gone)
	}
}

// TestAnExceptionCountsOnlyUnreadPaths checks that a readable file cannot keep an unread exception alive.
func TestAnExceptionCountsOnlyUnreadPaths(t *testing.T) {
	root := t.TempDir()
	current := []byte("Run `envoy session list`.\n")
	if err := os.WriteFile(filepath.Join(root, "README.md"), current, 0o644); err != nil {
		t.Fatal(err)
	}
	path := "bazel/casecap/fragments/example.txt"
	at := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	exception := slices.IndexFunc(unreadPaths, func(u unreadPath) bool { return strings.HasPrefix(path, u.prefix) })
	want := make([]int, len(unreadPaths))
	want[exception] = 1
	check := newFormCheck(migration)
	tracked := []string{"README.md", path}
	scan, err := check.tree(root, tracked)
	if err != nil || !slices.Equal(scan.unreadCounts, want) {
		t.Fatalf("unread %s: exception counts %v, err %v; want %v and no error", path, scan.unreadCounts, err, want)
	}
	if err := os.WriteFile(at, current, 0o644); err != nil {
		t.Fatal(err)
	}
	scan, err = check.tree(root, tracked)
	if err != nil || slices.ContainsFunc(scan.unreadCounts, func(n int) bool { return n != 0 }) {
		t.Fatalf("readable %s: exception counts %v, err %v; want none and no error", path, scan.unreadCounts, err)
	}
}
