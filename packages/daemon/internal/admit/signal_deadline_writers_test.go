package admit

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// writerSite is one call in admission's source that leads to a write of the signal deadline, as
// the source spells it: callee, promoteHolds or signalFactMoved, called in the function caller,
// naming arg, the kind of pass (signals.PassTick, signals.PassDeadline, signals.PassEvent) or the
// input (signals.Provider, signals.Idle).
type writerSite struct {
	callee, caller, arg string
}

func (s writerSite) String() string { return s.caller + "'s " + s.callee + "(" + s.arg + ")" }

// deadlineWriter is one writer of the signal deadline, applied at or past the moment of the
// deadline T a kill committed: site is the call it comes through, keeps whether it leaves T as it
// stands, and why says what decides it. arrange readies the row before the writer, write applies
// the writer, and neither applies T's firing.
type deadlineWriter struct {
	name    string
	site    writerSite
	keeps   bool
	why     string
	arrange func(t *testing.T, pool *pgxpool.Pool, run *writerRun)
	write   func(t *testing.T, pool *pgxpool.Pool, run *writerRun)
}

// writerRun is one row's run: lt, the live test whose admission applies T's firing after the
// writer (a writer that boots a daemon again hands its own), the deadline T, and the turn edge an
// arrange hands its writer.
type writerRun struct {
	lt   *liveTest
	due  record.SignalDeadline
	edge intake.TurnEdge
}

// writersHolder is the slot holder of every row, idle since 10:30 (idleHolderTest).
const writersHolder = "ACME-350"

// passKinds is each kind of pass by the name the source gives it.
var passKinds = map[string]signals.PassKind{"signals.PassTick": signals.PassTick, "signals.PassDeadline": signals.PassDeadline,
	"signals.PassEvent": signals.PassEvent}

// passesFrom is each pass committed from the from-th on, in order.
func (lt *liveTest) passesFrom(from int) []signals.PassKind {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return slices.Clone(lt.passes[from:])
}

// deadlineWriters is one row for each writer of the signal deadline (commitDeadline): each pass
// promoteHolds runs, by the function that calls it and the kind it names, and each fact that
// runs signalFactMoved, by the input it names. Only a pass that may start an issue below P0
// replaces a deadline that is due (commitDeadline's startsBelowP0).
func deadlineWriters() []deadlineWriter {
	tick := func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
		t.Helper()
		tickThrough(t, pool, run.lt.admission, "tick-at-the-deadline")
	}
	fire := func(id string) func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
		return func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
			t.Helper()
			applyThrough(t, pool, run.lt.admission, "signals", id, intake.SignalDeadline{At: run.due.Due, Fence: run.due.Fence})
		}
	}
	event := writerSite{"promoteHolds", "promote", "signals.PassEvent"}
	return []deadlineWriter{
		{name: "a tick's pass with the rule on", site: writerSite{"promoteHolds", "applyFact", "signals.PassTick"}, keeps: true,
			why:   "signals.Decide holds every start below P0 at a tick (signals.HeldByTick, record.PassedTick), so the pass the crossing is owed is the firing's",
			write: tick},
		{name: "a report of model requests that moves no series", site: writerSite{"signalFactMoved", "keepSignalFacts", "signals.Provider"}, keeps: true,
			why:     "it runs no pass, so it starts nothing; the tick's pass before it recorded the series past the crossing, so nothing moved",
			arrange: tick,
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.at(run.due.Due.Add(5 * time.Second))
				run.lt.request(t, pool, "r1", run.due.Due.Add(time.Second), 10)
			}},
		{name: "a slot holder's turn edge that moves no series", site: writerSite{"signalFactMoved", "keepSignalFacts", "signals.Idle"}, keeps: true,
			why: "it runs no pass, so it starts nothing; the tick's pass before it read the holder's turn, which the claim recorded, so nothing moved",
			arrange: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.edge = holderTurnStarts(t, pool, writersHolder)
				tick(t, pool, run)
			},
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				applyThrough(t, pool, run.lt.admission, "supervise", "turn-start", run.edge)
			}},
		{name: "the deadline's own pass", site: writerSite{"promoteHolds", "applyFact", "signals.PassDeadline"},
			why:   "the firing's pass starts below P0 (signals.Decide decides a deadline's pass by the signals), and is the pass the crossing is owed",
			write: fire("fire-at-the-deadline")},
		{name: "a setting change's pass", site: event,
			why: "an event's pass starts below P0 by the signals, as the firing's would",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.settings.set(on(map[string]float64{signals.Kills: 1, signals.Queue: 2}))
				applyThrough(t, pool, run.lt.admission, "api", "setting-queue-limit", intake.SignalSettingChanged{Change: settingChange(signals.Queue, new(2.0),
					store.PauseActor{Kind: store.PauseByOperator}, run.due.Due, "the owner set the merge queue's limit at 2 hours")})
			}},
		{name: "the resume's pass after a firing spent while paused", site: event,
			why: "the firing's pass returned at the pause and wrote nothing, and the resume's pass, an event's, starts below P0 by the signals",
			arrange: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				t.Helper()
				pause := pauseProject(t, pool, acmeProject, run.due.Due.Add(-time.Minute))
				passes := run.lt.passCount()
				fire("fire-while-paused")(t, pool, run)
				if got := run.lt.passCount(); got != passes {
					t.Errorf("the firing while the project is paused committed %d passes, want none: a paused project's pass returns at the pause", got-passes)
				}
				if got := committedDeadline(t, pool); got != run.due {
					t.Errorf("the firing while the project is paused left the committed deadline at %+v, want %+v as it stood", got, run.due)
				}
				if got := openedWord(t, pool, gateQueued); got != "the trees open of [ACME-301] are []" {
					t.Errorf("after the firing while the project is paused: %s, want the root still waiting for the resume's pass", got)
				}
				endTestPause(t, pool, pause, run.due.Due)
			},
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.resume(t, pool, "resume-after-the-pause")
			}},
		{name: "a queue event's pass", site: event,
			why: "an event's pass starts below P0 by the signals, as the firing's would",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.queued(t, pool, 7, run.due.Due.Add(-30*time.Minute), run.due.Due.Add(-10*time.Minute))
			}},
		{name: "the boot's pass", site: event,
			why: "a daemon that boots again at or past the deadline runs its boot's pass, an event's, which starts below P0 by the signals",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				restarted := newLiveTest(t, 2, nil, on(map[string]float64{signals.Kills: 1}))
				restarted.at(run.due.Due)
				applyThrough(t, pool, restarted.admission, "daemon", "boot-again", intake.DaemonBooted{Boot: 2})
				run.lt = restarted
			}},
		{name: "the Dispatch consumer's position's pass", site: writerSite{"promoteHolds", "release", "signals.PassEvent"},
			why: "the release runs an event's pass whatever it releases, which starts below P0 by the signals",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				applyThrough(t, pool, run.lt.admission, "dispatch", "position", intake.DispatchConsumerPosition{AckFloorStream: 1, Idle: true})
			}},
	}
}

// deadlineWriterSites reads admission's source, its files but its tests, with go/parser, and
// answers each call of promoteHolds and of signalFactMoved as a writerSite, with where it stands.
// It fails, naming the place, where commitDeadline is called anywhere but afterSignalPass and
// signalFactMoved, afterSignalPass anywhere but promoteHolds, the store's write of the deadline's
// row (record.Store.PutSignalDeadline) anywhere but commitDeadline, where one of the five is taken
// as a value rather than called, and where a call of promoteHolds or signalFactMoved names its
// kind or input other than as signals.<Name>. It reads the daemon module's other packages too, but
// their tests and testdata (moduleWritesOfTheDeadline).
func deadlineWriterSites(t *testing.T) map[writerSite][]string {
	t.Helper()
	callers := map[string][]string{
		"commitDeadline":    {"afterSignalPass", "signalFactMoved"},
		"afterSignalPass":   {"promoteHolds"},
		"PutSignalDeadline": {"commitDeadline"},
	}
	named := map[string]int{"promoteHolds": 3, "signalFactMoved": 2}
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list admission's source: %v", err)
	}
	fset := token.NewFileSet()
	sites := map[writerSite][]string{}
	read := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		read++
		for _, decl := range file.Decls {
			caller := "the package's declarations"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				caller = fn.Name.Name
			}
			calls := map[*ast.SelectorExpr]*ast.CallExpr{}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					if sel, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok {
						calls[sel] = node
					}
				case *ast.SelectorExpr:
					callee := node.Sel.Name
					_, isCaller := callers[callee]
					index, isSite := named[callee]
					if !isCaller && !isSite {
						return true
					}
					at := fset.Position(node.Sel.Pos()).String()
					call, called := calls[node]
					switch {
					case !called:
						t.Errorf("%s: %s takes %s as a value, not a call: each writer of the signal deadline is read from its call", at, caller, callee)
					case isCaller && !slices.Contains(callers[callee], caller):
						t.Errorf("%s: %s calls %s, which only %s call: it writes the signal deadline past the rule commitDeadline keeps, with no row of TestSignalDeadlineWriterInventory",
							at, caller, callee, strings.Join(callers[callee], " and "))
					case isSite:
						arg := "no argument"
						if len(call.Args) > index {
							if sel, ok := call.Args[index].(*ast.SelectorExpr); ok {
								if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "signals" {
									arg = "signals." + sel.Sel.Name
								}
							}
						}
						if !strings.HasPrefix(arg, "signals.") {
							t.Errorf("%s: %s calls %s with a kind or an input that is not a signals.<Name>, so no row can cover it", at, caller, callee)
							return true
						}
						site := writerSite{callee, caller, arg}
						sites[site] = append(sites[site], at)
					}
				}
				return true
			})
		}
	}
	if read == 0 || len(sites) == 0 {
		t.Fatalf("read %d files of admission's source and found %d calls of promoteHolds and signalFactMoved, want the package's", read, len(sites))
	}
	moduleWritesOfTheDeadline(t)
	return sites
}

// moduleWritesOfTheDeadline reads the daemon module's packages other than admission, their files
// but their tests and testdata, and fails, naming the place, where one of them names
// PutSignalDeadline anywhere but in its declaration, since only admission's commitDeadline writes
// the deadline's row. It parses only a file that spells the name, so the walk reads each file's
// bytes and parses a few, and it fails where no file spells it, since record declares it.
func moduleWritesOfTheDeadline(t *testing.T) {
	t.Helper()
	const write = "PutSignalDeadline"
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("find the daemon module's root at %s: %v", root, err)
	}
	admission, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("find admission's directory: %v", err)
	}
	fset := token.NewFileSet()
	spelled := 0
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			abs, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			if abs == admission || path != root && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(src, []byte(write)) {
			return err
		}
		spelled++
		file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == write {
				t.Errorf("%s: package %s names %s, the write of the signal deadline's row, which only admission's commitDeadline calls: a write here passes by the rule commitDeadline keeps",
					fset.Position(sel.Sel.Pos()), file.Name.Name, write)
			}
			return true
		})
		return nil
	}); err != nil {
		t.Fatalf("read the daemon module's source: %v", err)
	}
	if spelled == 0 {
		t.Fatalf("no file of the daemon module's other packages spells %s, want at least record's declaration of it", write)
	}
}

// S5: each writer of the project's one signal deadline either leaves a committed deadline that is
// due as it stands, at its moment and under its fence, so its firing still runs its pass, or runs
// the crossing's start itself: only a pass that may start an issue below P0 replaces it
// (commitDeadline's startsBelowP0). Each row commits the deadline T of a kill that holds
// a root below P0 with a slot free, sets the clock at or past T, applies its writer and then T's
// firing, and the root has started. A row that keeps finds T committed after its writer, and T's
// firing runs its pass, which starts the root; a row that replaces finds the root started by its
// writer's own pass and T no longer committed, so T's firing is stale and runs no pass. It fails
// where a call in admission's source that writes the deadline has no row, naming the call.
func TestSignalDeadlineWriterInventory(t *testing.T) {
	rows := deadlineWriters()
	t.Run("every writer has a row", func(t *testing.T) {
		covered := map[writerSite]bool{}
		for _, row := range rows {
			covered[row.site] = true
		}
		sites := deadlineWriterSites(t)
		for _, site := range slices.SortedFunc(maps.Keys(sites), func(a, b writerSite) int { return strings.Compare(a.String(), b.String()) }) {
			if !covered[site] {
				t.Errorf("%s at %s writes the signal deadline and has no row: add one that says whether it keeps a deadline that is due or replaces it",
					site, strings.Join(sites[site], ", "))
			}
		}
		for _, row := range rows {
			if _, ok := sites[row.site]; !ok {
				t.Errorf("the row %q names %s, which admission's source does not call", row.name, row.site)
			}
		}
	})
	started := "the trees open of [ACME-301] are [ACME-301]"
	waiting := "the trees open of [ACME-301] are []"
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			lt, _ := idleHolderTest(t, pool, on(map[string]float64{signals.Kills: 1}), writersHolder)
			acmeQueuedRoot(t, pool, gateQueued, "b")
			lt.kill(t, pool, 1, clockAt(11, 25, 0))
			if got := openedWord(t, pool, gateQueued); got != waiting {
				t.Fatalf("after the kill's pass: %s, want the root held by the kills at their limit", got)
			}
			due := committedDeadline(t, pool)
			if !due.Set || !due.Due.Equal(clockAt(12, 25, 0)) {
				t.Fatalf("the committed deadline is %+v, want 12:25:00, where the kill leaves its hour", due)
			}
			lt.at(due.Due)
			run := &writerRun{lt: lt, due: due}
			if row.arrange != nil {
				row.arrange(t, pool, run)
				if got := committedDeadline(t, pool); got != due {
					t.Fatalf("before the writer the committed deadline is %+v, want %+v: the row's arrangement must leave T to its writer", got, due)
				}
			}
			if now := run.lt.admission.now(); now.Before(due.Due) {
				t.Fatalf("the writer runs at %s, before the deadline's moment %s", now, due.Due)
			}
			daemon, from := run.lt, run.lt.passCount()
			row.write(t, pool, run)
			if run.lt != daemon {
				from = 0
			}
			wrote := run.lt.passesFrom(from)
			var want []signals.PassKind
			if row.site.callee == "promoteHolds" {
				want = []signals.PassKind{passKinds[row.site.arg]}
			}
			if !slices.Equal(wrote, want) {
				t.Errorf("the writer committed the passes %v, want %v, the passes of %s", wrote, want, row.site)
			}
			after := committedDeadline(t, pool)
			if row.keeps {
				if after != due {
					t.Errorf("after the writer the committed deadline is %+v, want T, %+v, at its moment and under its fence: %s", after, due, row.why)
				}
				if got := openedWord(t, pool, gateQueued); got != waiting {
					t.Errorf("after the writer: %s, want the root left to the firing's pass", got)
				}
			} else {
				if after == due {
					t.Errorf("after the writer the committed deadline is still T, %+v, want a new fence or none: %s", due, row.why)
				}
				if got := openedWord(t, pool, gateQueued); got != started {
					t.Errorf("after the writer: %s, want the root started by the writer's own pass: %s", got, row.why)
				}
			}
			from = run.lt.passCount()
			applyThrough(t, pool, run.lt.admission, "signals", "fire-after-the-writer", intake.SignalDeadline{At: due.Due, Fence: due.Fence})
			fired := run.lt.passesFrom(from)
			if row.keeps && !slices.Equal(fired, []signals.PassKind{signals.PassDeadline}) {
				t.Errorf("T's firing after the writer committed the passes %v, want its deadline's pass", fired)
			}
			if !row.keeps && len(fired) != 0 {
				t.Errorf("T's firing after the writer committed the passes %v, want none: the writer replaced T, so its firing is stale", fired)
			}
			if got := openedWord(t, pool, gateQueued); got != started {
				t.Errorf("after the writer and T's firing: %s, want the root started", got)
			}
		})
	}
}
