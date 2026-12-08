package testwait

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// This file holds every exported function and method of the package in one table, which says of
// each whether it gives up and prints the goroutine stacks, whether it hands out a bound the watch
// reads, or why it is neither, and a row of a child for each that gives up or hands out such a
// bound, which reads in the child's output that the stacks really print. It uses only what the
// package had before the stacks, and go/parser, so the same file run at a commit without them
// fails by name.

// inventoryRowEnv names, to TestGiveUpInventoryChild, the row it runs.
const inventoryRowEnv = "TESTWAIT_INVENTORY_ROW"

// inventoryFile is this file, whose lines a watched row's dump names.
const inventoryFile = "giveup_inventory_test.go"

// inventoryChild is the test the rows' children run, whose name their output carries.
const inventoryChild = "TestGiveUpInventoryChild"

// boundEnds is the -timeout of a watched row's child whose bound ends at the test binary's
// deadline less the margin: the margin and two seconds, so the bound ends two seconds after the
// child began its tests, whenever the machine runs it.
const boundEnds = margin + 2*time.Second

// spentTimeout is the -timeout of the spent row's child: less than the margin, so Remaining finds no
// span left to wait as soon as the child asks it.
const spentTimeout = margin / 3

// inventoryKind is what an entry of the table says of its member.
type inventoryKind int

const (
	// entryGivesUp is a member whose wait gives up through the shared tail, which prints the
	// goroutine stacks after its failure, or, for a wait begun past its end, the collateral line
	// (remaining_spent's, which prints no stacks of its own); its row is a give-up row.
	entryGivesUp inventoryKind = iota
	// entryWatched is a member that hands its caller a bound the watch reads, which prints the
	// stacks when a wait of the caller's own that took it fails; its row is a watched row.
	entryWatched
	// entryNeither is a member that does neither, for the reason its why gives.
	entryNeither
)

// inventoryEntry is what the table says of one exported function, or of one exported method of an
// exported type (Type.Method). A member that gives up and also hands out a bound has an entry for
// each.
type inventoryEntry struct {
	member string
	kind   inventoryKind
	// row is the member's row in inventoryRows, for a give-up or a watched entry.
	row string
	// why says why the member neither gives up nor hands out a watched bound.
	why string
}

// giveUpInventory is the table: every exported function and method of the package
// (TestTheGiveUpTableNamesEveryExportedFunction).
var giveUpInventory = []inventoryEntry{
	{member: "Until", kind: entryGivesUp, row: "until"},
	{member: "Eventually", kind: entryGivesUp, row: "eventually"},
	{member: "Receive", kind: entryGivesUp, row: "receive"},
	{member: "Remaining", kind: entryGivesUp, row: "remaining_spent"},
	{member: "Remaining", kind: entryWatched, row: "remaining"},
	{member: "Bounded", kind: entryWatched, row: "bounded_clamp"},
	{member: "Bounded", kind: entryWatched, row: "bounded_span"},
	{member: "Context", kind: entryWatched, row: "context"},
	{member: "BinaryDeadline", kind: entryNeither, why: "reads the test binary's deadline, for a TestMain, and waits for nothing"},
	{member: "TeardownDeadline", kind: entryNeither, why: "gives the deadline of the teardown a binary runs after m.Run, and waits for nothing"},
	{member: "TeardownContext", kind: entryNeither, why: "gives a cleanup that drops its database a context whose deadline is the test binary's less a reserve, and waits for nothing: the cleanup fails with a text of its own"},
	{member: "StandInDeadline", kind: entryNeither, why: "gives a context whose deadline the test passes by hand, and waits for nothing"},
	{member: "Holds", kind: entryNeither, why: "answers whether its condition held within the caller's bound and pace, and fails nothing: its caller fails with a text of its own"},
	{member: "ReceiveWithin", kind: entryNeither, why: "the caller's bound is its verdict: an answer that comes late is the failure, not a give-up at the test binary's deadline"},
	{member: "RequireGaveUp", kind: entryNeither, why: "an assertion on a child's output, not a wait"},
	{member: "WaitsOnAFlock", kind: entryNeither, why: "reads /proc/locks once, and waits for nothing"},
	{member: "WithinPolling", kind: entryNeither, why: "keeps its own fixed bound and fails with its own text, \"timed out waiting for\", as Envoy's does"},
	{member: "NewPassedDeadline", kind: entryNeither, why: "makes a context whose deadline a test passes by hand, and waits for nothing"},
	{member: "PassedDeadline.Pass", kind: entryNeither, why: "passes the context's deadline, and waits for nothing"},
	{member: "PassedDeadline.Done", kind: entryNeither, why: "answers the context's channel, and waits for nothing"},
	{member: "PassedDeadline.Err", kind: entryNeither, why: "answers the context's error, and waits for nothing"},
}

// inventoryRow is one row of the child, TestGiveUpInventoryChild.
type inventoryRow struct {
	// run is what the child runs: a wait whose fact never comes.
	run func(t *testing.T)
	// waiter is the function of this file that waits, which the first stack of the dump names. A
	// watched row's waiter is also where it calls its member, at the line the dump names, which the
	// child logs (atThisLine).
	waiter string
	// failure is what the line the wait fails with holds.
	failure string
	// bound is, for a watched row, the function whose bound the watch names (testwait.<bound> gave
	// at).
	bound string
	// timeout is the child's -timeout: boundEnds or spentTimeout where the row needs it, and the
	// parent's hang guard (Remaining) where it is 0.
	timeout time.Duration
	// spent says the row's give-up begins after its own end: its child gives up once first, so that
	// give-up prints the stacks, and then the spent wait prints the collateral line and no stacks.
	spent bool
}

// inventoryRows is the child's list of rows, by name.
var inventoryRows = map[string]inventoryRow{
	"until": {run: waitsInUntil, waiter: "waitsInUntil",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a reading that never holds 30s before the test binary's deadline; last read: 0"},
	"eventually": {run: waitsInEventually, waiter: "waitsInEventually",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a condition that never holds 30s before the test binary's deadline"},
	"receive": {run: waitsInReceive, waiter: "waitsInReceive",
		failure: "testwait: " + inventoryChild + ": gave up waiting for a value nothing sends after "},
	"remaining_spent": {run: waitsInASpentRemaining, waiter: "waitsInASpentRemaining", timeout: spentTimeout, spent: true,
		failure: "testwait.Remaining: the test binary's deadline "},
	"remaining": {run: waitsOnRemaining, waiter: "waitsOnRemaining", bound: "Remaining", timeout: boundEnds,
		failure: "the fact never came within the span Remaining gave the row"},
	"bounded_clamp": {run: waitsOnBoundedsClamp, waiter: "waitsOnBoundedsClamp", bound: "Bounded", timeout: boundEnds,
		failure: "the fact never came within the clamp Bounded gave the row"},
	"bounded_span": {run: waitsOnBoundedsSpan, waiter: "waitsOnBoundedsSpan", bound: "Bounded",
		failure: "the fact never came within the span of its own, 2s, Bounded gave the row"},
	"context": {run: waitsOnContext, waiter: "waitsOnContext", bound: "Context", timeout: boundEnds,
		failure: "the call under testwait.Context ended: context deadline exceeded"},
}

// The package lists every exported function and every exported method of an exported type in its
// non-test files, and the table says of each whether it gives up and prints the stacks, whether it
// hands out a watched bound, or why it is neither. A member the table does not hold, an entry whose
// member the package no longer has, a give-up or watched entry whose row the child does not hold,
// and an entry that is neither with no reason each fail this test by name, so a wait a later change
// adds is in the table before it merges, and in a row of TestEachWaitThatGivesUpPrintsTheStacks
// where it gives up or hands out a watched bound.
func TestTheGiveUpTableNamesEveryExportedFunction(t *testing.T) {
	exported := exportedMembers(t)
	held := make(map[string]bool, len(giveUpInventory))
	for _, entry := range giveUpInventory {
		held[entry.member] = true
		if _, ok := exported[entry.member]; !ok {
			t.Errorf("the table holds %s, which the package no longer has", entry.member)
		}
		switch entry.kind {
		case entryGivesUp, entryWatched:
			if _, ok := inventoryRows[entry.row]; !ok || entry.row == "" {
				t.Errorf("the table's entry for %s names the row %q, which %s does not hold", entry.member, entry.row, inventoryChild)
			}
		case entryNeither:
			if strings.TrimSpace(entry.why) == "" {
				t.Errorf("the table says %s neither gives up nor hands out a watched bound, and not why", entry.member)
			}
		}
	}
	for _, member := range slices.Sorted(maps.Keys(exported)) {
		if !held[member] {
			t.Errorf("%s (%s) is exported, and the table does not say whether it gives up and prints the stacks, hands out a watched bound, or why it is neither", member, exported[member])
		}
	}
}

// exportedMembers is every exported function, and every exported method of an exported type as
// Type.Method, of the package's non-test files, each with where it is declared.
func exportedMembers(t *testing.T) map[string]string {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	members := make(map[string]string)
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() {
				continue
			}
			member := fn.Name.Name
			if fn.Recv != nil {
				receiver := receiverType(fn.Recv.List[0].Type)
				if !ast.IsExported(receiver) {
					continue
				}
				member = receiver + "." + member
			}
			members[member] = fset.Position(fn.Pos()).String()
		}
	}
	if len(members) == 0 {
		t.Fatal("the package's non-test files declare no exported function: the test runs outside the package's directory")
	}
	return members
}

// receiverType is the name of a method's receiver type: T of T, *T, T[P] and *T[P].
func receiverType(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// Each wait of the table that gives up prints the goroutine stacks, and each bound it hands out is
// watched, read in a child of this binary that runs that row alone (TestGiveUpInventoryChild).
//
// A give-up row's fact never comes, and the moment its wait gives up passes at a step of a clock
// the child moves: Until and Eventually take a deadline the child plants (plantedDeadline) 50 ms of
// a stepped clock (steppedClock) past the margin, and Receive, which takes a *testing.T, reads a
// deadline the child plants where Receive reads it (deadlineOf), as TestReceiveFailsNamingWhenItGaveUp
// does. So the row reads no span of the machine's time: its output holds, in this order and before
// the child's --- FAIL line, the wait's failure line, the stacks as the wait gave up, whose first
// stack is the waiting goroutine's and names the function of this file that waited, and the
// stacks' last line. The spent row's wait begins after its own end: its child gives up once before
// it, which prints the stacks, and the spent wait then prints the collateral line, which names that
// earlier give-up, and no stacks of its own.
//
// A watched row's wait has a failure text of its own and takes its bound from the member; the fact
// never comes, and the wait fails with its own text when the bound ends. Its output holds, after
// that failure and before the --- FAIL line, the watch's dump: a first line naming the bound and the
// line of this file that called the member, which the child logs as it calls it (atThisLine); a
// first stack naming the row's waiting function; and the stacks' last line. Where the bound ends at
// the test binary's deadline less the margin the child runs under -timeout boundEnds, so each such
// row ends two seconds after its child began.
//
// Remaining reads the binary's deadline itself, not the clock the child moves, so its rows run under
// a short -timeout (spentTimeout, boundEnds). Each child's whole output is logged. The row reads
// its lines from the child, not from this file, which a run through an overlay does not hold on
// disk. The rows run in parallel: each runs a child of its own and reads only its output.
func TestEachWaitThatGivesUpPrintsTheStacks(t *testing.T) {
	guard := Remaining(t)
	if guard < boundEnds {
		t.Fatalf("this test's deadline leaves its children %s, less than the %s a watched row's child runs under", guard, boundEnds)
	}
	for _, entry := range giveUpInventory {
		if entry.kind == entryNeither {
			continue
		}
		t.Run(entry.row, func(t *testing.T) {
			t.Parallel()
			row, ok := inventoryRows[entry.row]
			if !ok {
				t.Fatalf("%s holds no row %q (TestTheGiveUpTableNamesEveryExportedFunction)", inventoryChild, entry.row)
			}
			timeout := row.timeout
			if timeout == 0 {
				timeout = guard
			}
			out := runInventoryChild(t, entry.row, timeout)
			switch {
			case row.spent:
				requireCollateralAfterAnEarlierDump(t, out, row)
			case entry.kind == entryGivesUp:
				requireInventoryDump(t, out, row, "testwait: "+inventoryChild+": the goroutine stacks as the wait gave up: ")
			default:
				site := "testwait." + row.bound + " gave at " + loggedSite(t, out) + " at "
				requireInventoryDump(t, out, row, "testwait: "+inventoryChild+": the goroutine stacks read at ", site)
			}
		})
	}
}

// runInventoryChild runs row in a child of this binary under -timeout timeout, logs its whole
// output, and returns what it wrote to stdout. It fails t unless the child failed, with exit status
// 1, before its alarm and with no report of the race detector.
func runInventoryChild(t *testing.T, row string, timeout time.Duration) string {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^"+inventoryChild+"$", "-test.timeout="+timeout.String(), "-test.v")
	child.Env = append(os.Environ(), inventoryRowEnv+"="+row)
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the %s child's output under -timeout %s (%v):\n%s\nits stderr:\n%s", row, timeout, err, &stdout, &stderr)
	// A child meant to fail fails whatever the race detector finds, so the row reads its report
	// itself, as the Envoy module's rows do (requireNoRace). The check is written here, not in a
	// helper of the package's tests, because this file must build alone, through an overlay, at a
	// commit without this change, where its rows are the control.
	for _, text := range []string{stdout.String(), stderr.String()} {
		if strings.Contains(text, "WARNING: DATA RACE") {
			t.Fatalf("the child reported a data race:\n%s", text)
		}
	}
	if strings.Contains(stdout.String()+stderr.String(), "panic: test timed out") {
		t.Fatalf("the %s child ran into its -timeout %s rather than failing at its wait", row, timeout)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the %s child = %v, want exit status 1: its wait never sees its fact", row, err)
	}
	return stdout.String()
}

// requireInventoryDump fails t unless out holds, in this order, a line holding row's failure, a
// line holding each of header, the last line of the stacks of the child's test, and that test's
// --- FAIL line, and the first stack after that first line names row's waiter.
func requireInventoryDump(t *testing.T, out string, row inventoryRow, header ...string) {
	t.Helper()
	lines := strings.Split(out, "\n")
	at := inOrder(lines,
		func(line string) bool { return strings.Contains(line, row.failure) },
		func(line string) bool {
			return !slices.ContainsFunc(header, func(part string) bool { return !strings.Contains(line, part) })
		},
		func(line string) bool {
			return strings.Contains(line, "testwait: "+inventoryChild+": end of the goroutine stacks: ")
		},
		func(line string) bool {
			return strings.HasPrefix(strings.TrimSpace(line), "--- FAIL: "+inventoryChild+" (")
		},
	)
	if slices.Contains(at, -1) {
		t.Fatalf("the child's output holds no stacks whose first line holds %q after its failure %q and before its --- FAIL line: the failure at line %d, the first line of the stacks at %d, their last at %d, --- FAIL at %d",
			header, row.failure, at[0], at[1], at[2], at[3])
	}
	if waiting := firstStack(lines[at[1]+1 : at[2]]); !strings.Contains(waiting, "."+row.waiter+"(") {
		t.Errorf("the first stack of the dump, the waiting goroutine's, names no %s:\n%s", row.waiter, waiting)
	}
}

// requireCollateralAfterAnEarlierDump fails t unless out, the spent row's output, holds the stacks
// of the child's first give-up, then the spent wait's failure, then its collateral line, which names
// that first give-up, then its --- FAIL line, and no stacks between the spent wait's failure and
// that line.
func requireCollateralAfterAnEarlierDump(t *testing.T, out string, row inventoryRow) {
	t.Helper()
	earlier, spent := inventoryChild+"/first", inventoryChild+"/spent"
	lines := strings.Split(out, "\n")
	at := inOrder(lines,
		func(line string) bool {
			return strings.Contains(line, "testwait: "+earlier+": the goroutine stacks as the wait gave up: ")
		},
		func(line string) bool { return strings.Contains(line, row.failure) },
		func(line string) bool {
			return strings.Contains(line, "testwait: "+spent+": this give-up is collateral: ")
		},
		func(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "--- FAIL: "+spent+" (") },
	)
	if slices.Contains(at, -1) {
		t.Fatalf("the child's output holds no collateral line after the spent wait's failure %q, after the stacks of an earlier give-up and before its --- FAIL line: the earlier stacks at line %d, the failure at %d, the collateral line at %d, --- FAIL at %d",
			row.failure, at[0], at[1], at[2], at[3])
	}
	failure, collateral, failed := at[1], at[2], at[3]
	if names := earlier + ", waiting for " + spentRowFirstWhat; !strings.Contains(lines[collateral], names) {
		t.Errorf("the collateral line does not name the earlier give-up, %q:\n%s", names, lines[collateral])
	}
	if stacks := slices.IndexFunc(lines[failure:failed], func(line string) bool { return strings.Contains(line, "the goroutine stacks") }); stacks >= 0 {
		t.Errorf("the spent wait, after an earlier give-up printed the stacks, printed stacks of its own: %s", lines[failure+stacks])
	}
}

// inOrder is, for each of holds in turn, the index of the first of lines after the line the one
// before it found that holds it, and -1 for it and for each after it once one is not found.
func inOrder(lines []string, holds ...func(string) bool) []int {
	at := make([]int, len(holds))
	from := 0
	for i, h := range holds {
		at[i] = -1
		if from < 0 {
			continue
		}
		found := slices.IndexFunc(lines[from:], h)
		if found < 0 {
			from = -1
			continue
		}
		at[i] = from + found
		from = at[i] + 1
	}
	return at
}

// firstStack is the first goroutine's stack of a dump's lines: those up to its first blank line.
func firstStack(lines []string) string {
	if end := slices.IndexFunc(lines, func(line string) bool { return strings.TrimSpace(line) == "" }); end >= 0 {
		lines = lines[:end]
	}
	return strings.Join(lines, "\n")
}

// inventorySiteLog begins the line a watched row's child logs as it calls its member (atThisLine).
const inventorySiteLog = "the row calls its member at "

// atThisLine logs the line of this file that calls it, the line of the member call it is an
// argument of, and returns t: the line a watched row's dump names as the one that took its bound.
func atThisLine(t *testing.T) *testing.T {
	t.Helper()
	_, file, line, _ := runtime.Caller(1)
	t.Logf("%s%s:%d", inventorySiteLog, filepath.Base(file), line)
	return t
}

// loggedSite is the line of this file a watched row's child logged as the one that called its
// member (atThisLine).
func loggedSite(t *testing.T, out string) string {
	t.Helper()
	for line := range strings.Lines(out) {
		if _, site, found := strings.Cut(strings.TrimSpace(line), inventorySiteLog); found && strings.HasPrefix(site, inventoryFile+":") {
			return site
		}
	}
	t.Fatalf("the child logged no line of %s at which it called its member", inventoryFile)
	return ""
}

// TestGiveUpInventoryChild is the child of TestEachWaitThatGivesUpPrintsTheStacks: it runs the row
// inventoryRowEnv names. It runs only when the parent re-executes this binary.
func TestGiveUpInventoryChild(t *testing.T) {
	name := os.Getenv(inventoryRowEnv)
	if name == "" {
		t.Skip(inventoryRowEnv + " is not set: this test is the child of TestEachWaitThatGivesUpPrintsTheStacks")
	}
	row, ok := inventoryRows[name]
	if !ok {
		t.Fatalf("no row %q", name)
	}
	row.run(t)
}

// inventoryPlanted gives the waits a clock that moves only as they wait (steppedClock), and returns
// t with a deadline planted 50 ms of that clock past the margin, so a wait of it gives up at a
// step of the clock.
func inventoryPlanted(t *testing.T) plantedDeadline {
	t.Helper()
	c := &steppedClock{now: time.Now()}
	onClock(t, c)
	return plantedDeadline{t, c.Now().Add(margin + 50*time.Millisecond)}
}

func waitsInUntil(t *testing.T) {
	Until(inventoryPlanted(t), "a reading that never holds", func() (int, bool) { return 0, false })
}

func waitsInEventually(t *testing.T) {
	Eventually(inventoryPlanted(t), "a condition that never holds", func() bool { return false })
}

// waitsInReceive plants the deadline Receive reads (deadlineOf) 5 s of a stepped clock past its
// margin, as TestReceiveFailsNamingWhenItGaveUp's child does: its timer moves that clock there.
func waitsInReceive(t *testing.T) {
	c := &steppedClock{now: time.Now()}
	onClock(t, c)
	at := c.Now().Add(marginOf(timeoutFlag()) + 5*time.Second)
	read := deadlineOf
	t.Cleanup(func() { deadlineOf = read })
	deadlineOf = func(*testing.T) (time.Time, bool) { return at, true }
	Receive(t, "a value nothing sends", make(chan int))
}

// spentRowFirstWhat is what the spent row's first give-up waits for, which its collateral line names.
const spentRowFirstWhat = "a reading that never holds before the spent wait"

// waitsInASpentRemaining gives up once, at a planted deadline, and then asks Remaining for a span
// under spentTimeout, which leaves less than the margin: that wait begins after its own end.
func waitsInASpentRemaining(t *testing.T) {
	t.Run("first", func(t *testing.T) {
		Until(inventoryPlanted(t), spentRowFirstWhat, func() (int, bool) { return 0, false })
	})
	t.Run("spent", func(t *testing.T) {
		Remaining(t)
		t.Error("Remaining returned, though the deadline leaves less than the margin")
	})
}

// failsWhenItEnds waits for a fact that never comes until bound ends, then fails t with its own text,
// naming what gave the bound.
func failsWhenItEnds(t *testing.T, bound time.Duration, gave string) {
	t.Helper()
	select {
	case <-make(chan struct{}):
	// A span of real time is the subject of the watched rows that wait here: the member's bound
	// must end on the wall clock the watch reads, for the stacks to print under it as the row fails.
	case <-time.After(bound):
		t.Fatalf("the fact never came within %s the row", gave)
	}
}

func waitsOnRemaining(t *testing.T) {
	failsWhenItEnds(t, Remaining(atThisLine(t)), "the span Remaining gave")
}

func waitsOnBoundedsClamp(t *testing.T) {
	failsWhenItEnds(t, Bounded(atThisLine(t), 1<<60, margin), "the clamp Bounded gave")
}

// waitsOnBoundedsSpan takes a span of its own, 2 s, which Bounded does not clamp under the parent's
// hang guard.
func waitsOnBoundedsSpan(t *testing.T) {
	failsWhenItEnds(t, Bounded(atThisLine(t), 2*time.Second, time.Second), "the span of its own, 2s, Bounded gave")
}

func waitsOnContext(t *testing.T) {
	ctx := Context(atThisLine(t))
	// A span of real time is this row's subject: the deadline of the context Context gave must
	// pass on the wall clock the watch reads, for the stacks to print under it as the row fails.
	<-ctx.Done()
	t.Fatalf("the call under testwait.Context ended: %v", ctx.Err())
}
