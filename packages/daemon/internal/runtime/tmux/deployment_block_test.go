package tmux

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// runtimeTmuxBlockExtract is the copy of the deployment guide's `runtime.tmux` table committed
// in this package's testdata: the heading of docs/deployment.md's section on that block, and the
// table of every variable the runtime sets, empties or removes in a pane, in the guide's own
// bytes. It stands in testdata, which no image's build context holds, so an edit of it reaches no
// worker image. The rows are read here and never in the guide itself: a test that reads the guide
// puts the guide in this job's filter — a declared read applies to every compiled source file of a
// run — and a documentation edit would then start the whole daemon Go lane. This package's
// TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves holds the copy's rows to the
// runtime's own lists; no test compares the copy with the guide, so the copy is changed in the
// same commit as the guide's heading or table. The copy's header says the rest.
const runtimeTmuxBlockExtract = "testdata/runtime_tmux_block_extract.txt"

// runtimeTmuxBlockHeading is the heading of the section the table stands under.
const runtimeTmuxBlockHeading = "## The `runtime.tmux` block"

// blockActs are the three things the table says the runtime does to a variable, each the second
// cell of a row: it gives the variable a value of its own, it sets it to the empty value, or it
// keeps the daemon's own out of the pane.
var blockActs = []string{"sets", "empties", "removes"}

// blockVariable is one row of the table: the variable, as the first cell names it (a name, or a
// pattern such as `LEGION_*` for a class), and what the runtime does to it.
type blockVariable struct{ name, act string }

// launchSpecNamesList is the committed list of the names a launch spec carries
// (runtime.SpawnSpec), one a line: `env <NAME>` for each name of a spec's Env, a numbered name as
// its class (`GIT_CONFIG_KEY_*`), and `secret <NAME>` for each secret of its Secrets. The daemon
// builds the specs, and this package cannot run its builders, so internal/daemon's
// TestTheTmuxRuntimesListOfLaunchSpecNamesIsWhatTheBuildersCarry holds the list to what they put in
// a spec, and this package's test reads the list; the list's header says the rest.
const launchSpecNamesList = "testdata/launch_spec_names.txt"

// paneSudo is the sudo the table's test builds a pane's command with, as boot resolves one under a
// pane user (Options.PaneUser).
const paneSudo = "/usr/bin/sudo"

// Every variable the tmux runtime sets, empties or removes in a pane is a row of the
// `runtime.tmux` table in docs/deployment.md, with a reason, and the table names no other.
// The rows are read from the code that sets or removes each name: the runtime's own sets
// (VariablesTheRuntimeSets); each name the pane's own command exports, which is PATH, read out of
// that command built with a path (shimShellCommand); every name a launch spec carries, which a
// pane is told as it stands, and the `<NAME>_FILE` pointer to each secret it carries, read out of
// the list internal/daemon holds to the daemon's own builders and launch secrets
// (launchSpecNamesList); the gh names it empties (EmptiedGHVariables); the classes legionOwns
// reads (variablesTheRuntimeRemoves); and, under a pane user, the three names of that user's
// account PaneUserEnvironment sets (paneUserAccountNames), the class SUDO_* the sudo that the
// pane's command runs sets, read out of that command built with a pane user (shimShellCommand),
// and the names of the daemon's own account it removes (daemonAccountNames, and every name
// xdgPrefix begins). So a variable the runtime or a launch spec starts or stops setting fails here
// until the guide says so, and a row for a variable nothing sets any more fails too.
// What a reason says is a reader's to judge; that each row has one is this test's.
func TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves(t *testing.T) {
	t.Parallel()
	command := shimShellCommand(shimCommand{
		tmux: "/usr/bin/tmux", socket: "/state/tmux/legion.sock", path: "/state/bin:/usr/bin",
		workspace: "/state/workspaces/LEGION-43", legion: "/usr/local/bin/legion", streamAddress: "127.0.0.1:13371",
		bootTokenFile: "/state/secrets/legion-acme-LEGION-43-implementer", sudo: paneSudo, paneUser: "legion-pane",
		inner: "omp --mode rpc",
	})
	sets := slices.Concat(VariablesTheRuntimeSets, paneUserAccountNames, exportedNames(command), launchSpecVariables(t))
	// The sudo a pane's command runs sets names of its own on the command it runs: sudo 1.9.16p2,
	// Debian 13's, sets SUDO_COMMAND, SUDO_USER, SUDO_UID, SUDO_GID and SUDO_HOME
	// (plugins/sudoers/env.c), and a later sudo may set more, so the row is the class.
	if slices.Contains(strings.Fields(command), paneSudo) {
		sets = append(sets, "SUDO_*")
	}
	want := map[blockVariable]bool{}
	for act, names := range map[string][]string{
		"sets":    sets,
		"empties": EmptiedGHVariables,
		"removes": slices.Concat(daemonAccountNames, []string{xdgPrefix + "*"}),
	} {
		for _, name := range names {
			want[blockVariable{name, act}] = true
		}
	}
	for _, class := range variablesTheRuntimeRemoves {
		for _, row := range class.rows {
			want[blockVariable{row, "removes"}] = true
		}
	}
	if len(want) == 0 {
		t.Fatal("the runtime says it sets, empties and removes nothing; the runtime's lists are the rows of the guide's table")
	}

	got := runtimeTmuxBlockRows(t)

	for row := range maps.Keys(got) {
		if !want[row] {
			t.Errorf("the guide's table says the runtime %s %s, which no list of the runtime's names", row.act, row.name)
		}
	}
	for row := range maps.Keys(want) {
		if !got[row] {
			t.Errorf("the runtime %s %s, which the guide's table does not say; add a row for it with the reason Legion needs it", row.act, row.name)
		}
	}
}

// runtimeTmuxBlockRows is every row of the table under the block's heading, read out of
// runtimeTmuxBlockExtract in this package's testdata: the variable of the first cell and the act
// of the second. A row whose act is none of the three, or whose reason is empty, fails by its
// text.
func runtimeTmuxBlockRows(t *testing.T) map[blockVariable]bool {
	t.Helper()
	body, err := os.ReadFile(runtimeTmuxBlockExtract)
	if err != nil {
		t.Fatalf("read %s: %v", runtimeTmuxBlockExtract, err)
	}
	// The header is the run of `#` lines the copy opens with; what stands under it is the guide's
	// own bytes, the heading's line first.
	page := string(body)
	for strings.HasPrefix(page, "#") {
		_, page, _ = strings.Cut(page, "\n")
	}
	at := strings.Index(page, runtimeTmuxBlockHeading+"\n")
	if at < 0 {
		t.Fatalf("%s has no %q heading", runtimeTmuxBlockExtract, runtimeTmuxBlockHeading)
	}
	rows := map[blockVariable]bool{}
	for _, line := range strings.Split(page[at+len(runtimeTmuxBlockHeading):], "\n") {
		if strings.HasPrefix(line, "## ") {
			break
		}
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) != 5 || strings.TrimSpace(cells[0]) != "" || strings.TrimSpace(cells[4]) != "" {
			t.Fatalf("the row %q is no three-cell row; a cell holding a `|` needs another reader here", line)
		}
		name, act, why := strings.TrimSpace(cells[1]), strings.TrimSpace(cells[2]), strings.TrimSpace(cells[3])
		if name == "Variable" || strings.Trim(name, "- ") == "" {
			continue // the header row and the one under it
		}
		if !slices.Contains(blockActs, act) {
			t.Fatalf("the row %q says the runtime %q; a row says one of %q", line, act, blockActs)
		}
		if why == "" {
			t.Fatalf("the row %q gives no reason; every row says why Legion needs it", line)
		}
		rows[blockVariable{strings.Trim(name, "`"), act}] = true
	}
	if len(rows) == 0 {
		t.Fatalf("%s holds no row under %q", runtimeTmuxBlockExtract, runtimeTmuxBlockHeading)
	}
	return rows
}

// exportedNames is every name command exports: the word after each `export`, up to its `=`.
func exportedNames(command string) []string {
	var names []string
	words := strings.Fields(command)
	for i, word := range words {
		if word == "export" && i+1 < len(words) {
			name, _, _ := strings.Cut(words[i+1], "=")
			names = append(names, name)
		}
	}
	return names
}

// launchSpecVariables is the variable a pane is told for each line of launchSpecNamesList under
// its header, the run of `#` lines it opens with and the blank line under them: an `env` line's
// name, which panePairs tells a pane as the spec holds it, and a `secret` line's `<NAME>_FILE`
// pointer, which panePairs tells for the file secretFiles writes that secret to.
func launchSpecVariables(t *testing.T) []string {
	t.Helper()
	body, err := os.ReadFile(launchSpecNamesList)
	if err != nil {
		t.Fatalf("read %s: %v", launchSpecNamesList, err)
	}
	list := string(body)
	for strings.HasPrefix(list, "#") {
		_, list, _ = strings.Cut(list, "\n")
	}
	var variables []string
	for _, line := range strings.Split(list, "\n") {
		kind, name, _ := strings.Cut(line, " ")
		switch {
		case line == "":
		case kind == "env":
			variables = append(variables, name)
		case kind == "secret":
			variables = append(variables, name+"_FILE")
		default:
			t.Fatalf("the line %q of %s is neither `env <NAME>` nor `secret <NAME>`", line, launchSpecNamesList)
		}
	}
	if len(variables) == 0 {
		t.Fatalf("%s lists no name under its header", launchSpecNamesList)
	}
	return variables
}
