package tmux

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// runtimeTmuxBlockExtract is the copy of the deployment guide's `runtime.tmux` table committed
// beside this package: the heading of docs/deployment.md's section on that block, and the table
// of every variable the runtime sets, empties or removes in a pane, in the guide's own bytes. The
// rows are read here and never in the guide itself: a test that reads the guide puts the guide in
// this job's filter — a declared read applies to every compiled source file of a run — and a
// documentation edit would then start the whole daemon Go lane. What holds the copy to the guide
// is internal/textcheck's TestTheRuntimeTmuxBlockExtractIsTheGuidesTable, in the job whose
// subject is a file's words; the copy's header says the rest. It is the two-part pattern of the
// troubleshooting page's refusal table (cmd/legion/troubleshooting_refusals_test.go).
const runtimeTmuxBlockExtract = "runtime_tmux_block_extract.txt"

// runtimeTmuxBlockHeading is the heading of the section the table stands under.
const runtimeTmuxBlockHeading = "## The `runtime.tmux` block"

// blockActs are the three things the table says the runtime does to a variable, each the second
// cell of a row: it gives the variable a value of its own, it sets it to the empty value, or it
// keeps the daemon's own out of the pane.
var blockActs = []string{"sets", "empties", "removes"}

// blockVariable is one row of the table: the variable, as the first cell names it (a name, or a
// pattern such as `LEGION_*` for a class), and what the runtime does to it.
type blockVariable struct{ name, act string }

// Every variable the tmux runtime sets, empties or removes in a pane is a row of the
// `runtime.tmux` table in docs/deployment.md, with a reason, and the table names no other.
// The rows are read from the code that sets or removes each name: the runtime's own sets
// (VariablesTheRuntimeSets); PATH, which a launch composes and the pane's own command exports
// (ownedNames); the pointer each launch sets to each launch secret (runtime.LaunchSecrets); the
// identities of the issue's roles, which every workflow launch sets
// (runtime.RoleIdentitiesVariable); the gh names it empties (EmptiedGHVariables); the classes
// legionOwns reads (variablesTheRuntimeRemoves); and, under a pane user, the three names of that
// user's account PaneUserEnvironment sets (paneUserAccountNames) and the names of the daemon's
// own account it removes (daemonAccountNames, and every name xdgPrefix begins). So a variable
// the runtime starts or stops setting fails here until the guide says so, and a row for a
// variable the runtime no longer touches fails too.
// What a reason says is a reader's to judge; that each row has one is this test's.
func TestTheRuntimeTmuxBlockListsEveryVariableItSetsEmptiesOrRemoves(t *testing.T) {
	sets := slices.Concat(VariablesTheRuntimeSets, []string{runtime.RoleIdentitiesVariable}, paneUserAccountNames)
	for name := range ownedNames {
		if !slices.Contains(EmptiedGHVariables, name) {
			sets = append(sets, name)
		}
	}
	for _, secret := range runtime.LaunchSecrets {
		sets = append(sets, secret+"_FILE")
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
// runtimeTmuxBlockExtract in this package's directory: the variable of the first cell and the act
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
