package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// The old layout as main held it the moment routes moved into files of their own (843a9f45),
// frozen: a branch made before the move holds this layout, and the splitter must read it.
const (
	oldTableFixture  = "testdata/old_routes_table.go.txt"
	oldShapesFixture = "testdata/old_routes_shapes.go.txt"
)

// The one row of the frozen table whose pattern is a constant another file of package api declares.
const goingPathsFile = "package api\n\nconst goingCataloguePath = \"/api/v1/going/catalogue\"\n"

// A row of the old layout a branch adds beside GET /api/v1/limits, with its shape: two branches
// that each add one there conflict in the old layout, since both insert at one line.
func addedRoute(name string) (row, shape string) {
	return "\t\t{http.MethodGet, \"/api/v1/adopt-test-" + name + "\", authAny, \"Route " + name + ".\", s.getAdoptTest" + strings.ToUpper(name) + "},\n",
		"\t\"GET /api/v1/adopt-test-" + name + "\": {Status: http.StatusOK, Response: routeIndex{}},\n"
}

// scratchRepo is a git repository holding package api in the old layout on main, with its
// commits made by a fixed author.
type scratchRepo struct {
	t    *testing.T
	root string
}

func newScratchRepo(t *testing.T) *scratchRepo {
	t.Helper()
	for name, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid",
		"JJ_CONFIG": "/dev/null", "JJ_USER": "t", "JJ_EMAIL": "t@example.invalid",
	} {
		t.Setenv(name, value)
	}
	// The root holds a space, so every command a message prints for the person to paste is
	// pasted here as written, through a shell, and must quote the path to work.
	repo := &scratchRepo{t: t, root: filepath.Join(t.TempDir(), "a worktree")}
	if err := os.Mkdir(repo.root, 0o755); err != nil {
		t.Fatal(err)
	}
	repo.git("init", "-q", "-b", "main", ".")
	repo.write(tableFile, fixture(t, oldTableFixture))
	repo.write(shapesFile, fixture(t, oldShapesFixture))
	repo.write("going_paths.go", goingPathsFile)
	repo.commit("the old layout")
	return repo
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	content, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// git runs git in the repository and answers its stdout, failing the test on an error.
func (r *scratchRepo) git(args ...string) string {
	r.t.Helper()
	output, err := r.run("git", args...)
	if err != nil {
		r.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return output
}

// run runs a command in the repository and answers its combined output and error.
func (r *scratchRepo) run(name string, args ...string) (string, error) {
	return runIn(r.root, name, args...)
}

// runIn runs a command in dir and answers its combined output and error.
func runIn(dir, name string, args ...string) (string, error) {
	command := exec.Command(name, args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	return string(output), err
}

func (r *scratchRepo) path(name string) string { return filepath.Join(r.root, apiDir, name) }

func (r *scratchRepo) write(name, content string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.path(name)), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.path(name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *scratchRepo) read(name string) string {
	r.t.Helper()
	content, err := os.ReadFile(r.path(name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(content)
}

func (r *scratchRepo) commit(message string) string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", message)
	return strings.TrimSpace(r.git("rev-parse", "HEAD"))
}

// moveMain makes main the new layout: the old layout split into its route files, and the files
// the split leaves holding shared code alone, read_classes.go among them where the old layout
// holds one (#4557's).
func (r *scratchRepo) moveMain() map[string][]byte {
	r.t.Helper()
	r.git("checkout", "-q", "main")
	files, err := splitOldLayout(dirTree(filepath.Join(r.root, apiDir)))
	if err != nil {
		r.t.Fatalf("split the old layout: %v", err)
	}
	for name, content := range files {
		r.write(name, string(content))
	}
	r.write(tableFile, "package api\n\n// The new layout's shared code.\n")
	r.write(shapesFile, "package api\n\n// The new layout's shared shapes.\n")
	if _, err := os.Stat(r.path(readClassesFile)); err == nil {
		r.write(readClassesFile, "package api\n\n// The new layout's read classes.\n")
	}
	r.commit("one file per route")
	return files
}

// moveTheRead commits, on the branch checked out, the old layout as #4557 left it: a route's read
// is an entry of readClasses in read_classes.go, not a name in readScopeRoutes. It answers the
// commit.
func (r *scratchRepo) moveTheRead() string {
	r.t.Helper()
	r.write(tableFile, fixture(r.t, "testdata/main_routes_table.go.txt"))
	r.write(shapesFile, fixture(r.t, "testdata/main_routes_shapes.go.txt"))
	r.write(readClassesFile, fixture(r.t, "testdata/old_read_classes.go.txt"))
	return r.commit("the read moves into read_classes.go")
}

// The branch's own edits to read_classes.go: the read class of the route it adds, and a helper
// beside the map, which is shared code no route file holds.
const (
	branchReadEntry  = "\t\"GET /api/v1/adopt-test-a\": {Writes: readWritesState, WriteNote: \"The branch's route writes its own row.\"},\n"
	branchReadHelper = "\n// branchReadHelper is the branch's own, beside the map.\nfunc branchReadHelper() string { return \"the branch's read helper\" }\n"
)

// changeReadClassesOn makes a branch from base, which holds read_classes.go, that adds GET
// /api/v1/adopt-test-a with its read class, removes GET /api/v1/limits' read class, and writes a
// helper of its own outside the map. It answers the branch's head.
func (r *scratchRepo) changeReadClassesOn(branch, base string) string {
	r.t.Helper()
	r.addRouteOn(branch, base, "a")
	classes := cutLine(r.t, r.read(readClassesFile), "\t\"GET /api/v1/limits\":")
	hooks := strings.Index(classes, "\t// The test hooks' GET rows")
	if hooks < 0 {
		r.t.Fatal("read_classes.go holds no test hooks' entries to add the branch's read class above")
	}
	r.write(readClassesFile, classes[:hooks]+branchReadEntry+classes[hooks:]+branchReadHelper)
	return r.commit("the branch changes its read classes")
}

// addRouteOn makes a branch from the base commit that adds one route in the old layout.
func (r *scratchRepo) addRouteOn(branch, base, name string) string {
	r.t.Helper()
	r.git("checkout", "-q", "-b", branch, base)
	row, shape := addedRoute(name)
	table, shapes := r.read(tableFile), r.read(shapesFile)
	limitsRow := strings.Index(table, "{http.MethodGet, \"/api/v1/limits\"")
	limitsShape := strings.Index(shapes, "\t\"GET /api/v1/limits\":")
	if limitsRow < 0 || limitsShape < 0 {
		r.t.Fatal("the frozen old layout holds no GET /api/v1/limits row and shape to add beside")
	}
	rowEnd := limitsRow + strings.Index(table[limitsRow:], "\n") + 1
	shapeEnd := limitsShape + strings.Index(shapes[limitsShape:], "\n") + 1
	r.write(tableFile, table[:rowEnd]+row+table[rowEnd:])
	r.write(shapesFile, shapes[:shapeEnd]+shape+shapes[shapeEnd:])
	return r.commit("add GET /api/v1/adopt-test-" + name)
}

// adoptBranch merges main into the branch, runs the adopt step and commits the merge.
func (r *scratchRepo) adoptBranch(branch string) (*adoptReport, string) {
	r.t.Helper()
	r.git("checkout", "-q", branch)
	repo, err := findRepo(r.root)
	if err != nil {
		r.t.Fatal(err)
	}
	report, err := adopt(repo, "main")
	if err != nil {
		r.t.Fatalf("adopt on %s: %v", branch, err)
	}
	r.git("commit", "-q", "--no-edit")
	return report, strings.TrimSpace(r.git("rev-parse", "HEAD"))
}

// Two branches that each add a route beside one row conflict in the old layout. Each takes main's
// move with the adopt step: it writes the route the branch added, leaves nothing for the person,
// and leaves no conflict; and then the two adopted branches merge with each other cleanly, which
// is what the move is for. The control is the merge of the two branches before adoption, which
// must conflict for the clean merge after it to mean anything.
func TestTheAdoptStepCarriesARouteAcrossTheMoveAndTwoAddedRoutesMerge(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	headA := repo.addRouteOn("branch-a", base, "a")
	headB := repo.addRouteOn("branch-b", base, "b")
	if _, err := repo.run("git", "merge-tree", "--write-tree", headA, headB); err == nil {
		t.Fatal("the control failed: the two branches merge cleanly in the old layout, so a clean merge after adoption proves nothing")
	}
	repo.moveMain()

	adopted := map[string]string{}
	for _, name := range []string{"a", "b"} {
		report, head := repo.adoptBranch("branch-" + name)
		file, err := routeFileName("GET", "/api/v1/adopt-test-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(report.written, []string{file}) {
			t.Fatalf("branch %s: the adopt step wrote %v, want only %s", name, report.written, file)
		}
		if report.left() {
			var out bytes.Buffer
			report.print(&out)
			t.Fatalf("branch %s: the adopt step left work for the person:\n%s", name, out.String())
		}
		split, err := splitOldLayout(gitTree{gitRepo{root: repo.root}, map[string]string{"a": headA, "b": headB}[name]})
		if err != nil {
			t.Fatal(err)
		}
		if got := repo.read(file); got != string(split[file]) {
			t.Fatalf("branch %s: %s holds\n%s\nwant the branch's route as the splitter writes it:\n%s", name, file, got, split[file])
		}
		if got := repo.read(tableFile); got != "package api\n\n// The new layout's shared code.\n" {
			t.Fatalf("branch %s: %s is not main's: %q", name, tableFile, got)
		}
		adopted[name] = head
	}
	if output, err := repo.run("git", "merge-tree", "--write-tree", "--name-only", adopted["a"], adopted["b"]); err != nil {
		t.Fatalf("the two adopted branches conflict: %v\n%s", err, output)
	}
}

// editOn makes a branch from the base commit whose one change to the old layout is edit's.
func (r *scratchRepo) editOn(branch, base string, edit func(table, shapes string) (string, string)) {
	r.t.Helper()
	r.git("checkout", "-q", "-b", branch, base)
	table, shapes := edit(r.read(tableFile), r.read(shapesFile))
	r.write(tableFile, table)
	r.write(shapesFile, shapes)
	r.commit("edit " + branch)
}

// adoptMain runs the step on the branch checked out, which makes the merge of main itself.
func (r *scratchRepo) adoptMain() (*adoptReport, error) {
	r.t.Helper()
	found, err := findRepo(r.root)
	if err != nil {
		r.t.Fatal(err)
	}
	return adopt(found, "main")
}

// cutLine removes the one line of text that holds marker.
func cutLine(t *testing.T, text, marker string) string {
	t.Helper()
	at := strings.Index(text, marker)
	if at < 0 {
		t.Fatalf("no line holds %q", marker)
	}
	start := strings.LastIndex(text[:at], "\n") + 1
	return text[:start] + text[at+strings.Index(text[at:], "\n")+1:]
}

// A route the branch removes is a file main's side added, which git's index holds as a staged
// addition; the step removes it, so the merge commit does not hold it.
func TestTheAdoptStepRemovesARouteTheBranchRemoved(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.editOn("branch-removes", base, func(table, shapes string) (string, string) {
		return cutLine(t, table, `{http.MethodGet, "/api/v1/limits"`), cutLine(t, shapes, "\t\"GET /api/v1/limits\":")
	})
	repo.moveMain()
	repo.git("checkout", "-q", "branch-removes")
	report, err := repo.adoptMain()
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	file, _ := routeFileName("GET", "/api/v1/limits")
	if !slices.Equal(report.removed, []string{file}) || report.left() {
		var out bytes.Buffer
		report.print(&out)
		t.Fatalf("the adopt step did not remove %s alone:\n%s", file, out.String())
	}
	if _, err := os.Stat(repo.path(file)); !os.IsNotExist(err) {
		t.Fatalf("%s is still on disk: %v", file, err)
	}
	repo.git("commit", "-q", "--no-edit")
	if listed := repo.git("ls-files", "--", filepath.Join(apiDir, file)); listed != "" {
		t.Fatalf("the merge commit holds %s", listed)
	}
}

// When the move's own branch, which holds the route files, merges a main that still holds the old
// table, main is the side that added or changed each route the step writes, and the report says
// so. It once named the branch whichever side held the old layout, so here it said the branch
// added the route main added. Main adds one route and changes another after the move branched.
func TestTheReportNamesTheRevisionThatAddedARouteWhenTheBranchHoldsTheRouteFiles(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	const limits = "The bounds a write is held to"
	repo.addRouteOn("main-adds", base, "a")
	repo.write(tableFile, strings.Replace(repo.read(tableFile), limits, "Main's bounds a write is held to", 1))
	mainAdds := repo.commit("main changes the limits route")
	repo.moveMain()
	repo.git("checkout", "-q", "-b", "the-move", "main")
	repo.git("branch", "-f", "main", mainAdds)
	report, err := repo.adoptMain()
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	added, _ := routeFileName("GET", "/api/v1/adopt-test-a")
	changed, _ := routeFileName("GET", "/api/v1/limits")
	var out bytes.Buffer
	report.print(&out)
	if !slices.Equal(report.written, []string{added}) || !slices.Equal(report.updated, []string{changed}) {
		t.Fatalf("the step wrote %v and updated %v, want %s and %s:\n%s", report.written, report.updated, added, changed, out.String())
	}
	for _, line := range []string{
		"wrote the route main added: " + apiDir + "/" + added,
		"wrote main's change to a route the branch left as the merge base had it: " + apiDir + "/" + changed,
	} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("the report does not say %q:\n%s", line, out.String())
		}
	}
}

// The step makes the merge itself and refuses a tree it did not start, so a second run over its
// own output cannot happen: the tree is mid-merge, and the refusal names `git merge --abort` and
// what that costs. The conflict it left is git's, so git refuses the commit until the person
// resolves it, and its three index stages are the merge's own sides in git's order: stage 2 holds
// HEAD's side, the branch's route as the branch wrote it, and stage 3 MERGE_HEAD's, main's, never
// the conflict-marked text, so `git checkout --ours` answers the branch's route. The markers in
// the working tree are in the same order: HEAD's side first.
func TestASecondRunIsRefusedBecauseTheStepOwnsTheMerge(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	const limits = "The bounds a write is held to"
	repo.editOn("branch-edits", base, func(table, shapes string) (string, string) {
		return strings.Replace(table, limits, "The branch's bounds a write is held to", 1), shapes
	})
	repo.moveMain()
	file, _ := routeFileName("GET", "/api/v1/limits")
	branchRoute := func() string {
		split, err := splitOldLayout(gitTree{gitRepo{root: repo.root}, strings.TrimSpace(repo.git("rev-parse", "branch-edits"))})
		if err != nil {
			t.Fatal(err)
		}
		return string(split[file])
	}()
	repo.write(file, strings.Replace(repo.read(file), limits, "Main's bounds a write is held to", 1))
	repo.commit("main edits the limits route")
	repo.git("checkout", "-q", "branch-edits")
	report, err := repo.adoptMain()
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if !slices.Equal(report.conflicted, []string{file}) {
		t.Fatalf("the run left %v in conflict, want %s alone", report.conflicted, file)
	}
	if output, err := repo.run("git", "commit", "-q", "--no-edit"); err == nil {
		t.Fatalf("git committed a merge holding an unresolved route: %s", output)
	}
	// The index stages: 1 the merge base, 2 HEAD's (the branch's own bytes), 3 MERGE_HEAD's (main's).
	staged := repo.git("ls-files", "-u", "--", filepath.Join(apiDir, file))
	if strings.Count(staged, "\n") != 3 {
		t.Fatalf("git's index holds %q for %s, want its three stages", staged, file)
	}
	// git's own stage order for a merge made while the branch is checked out: stage 2 is HEAD's
	// side, the branch, and stage 3 is MERGE_HEAD's, what it merges. So `--ours` answers the
	// branch's route, as it does for every other path of this merge, and neither side's stage
	// holds the conflict-marked text the working tree carries.
	ours := strings.TrimSpace(repo.git("show", ":2:"+filepath.Join(apiDir, file)))
	if ours != strings.TrimSpace(branchRoute) {
		t.Fatalf("stage 2 holds\n%s\nwant the branch's own route, which is HEAD's side:\n%s", ours, branchRoute)
	}
	theirs := strings.TrimSpace(repo.git("show", ":3:"+filepath.Join(apiDir, file)))
	if theirs == strings.TrimSpace(branchRoute) {
		t.Fatal("stage 3 holds the branch's route, and git's stage 3 is MERGE_HEAD's side")
	}
	for stage, text := range map[string]string{"2": ours, "3": theirs} {
		if strings.Contains(text, "<<<<<<<") {
			t.Fatalf("stage %s holds conflict markers, so `git checkout --ours`/`--theirs` answer marked text", stage)
		}
	}
	// The working tree's markers put HEAD's side first, labelled HEAD, as git's own conflicts do,
	// so an editor's "current change" is the branch's route here as in every other file.
	marked := repo.read(file)
	at := strings.Index(marked, "<<<<<<< ")
	if at < 0 {
		t.Fatalf("%s holds no conflict marker:\n%s", file, marked)
	}
	top, rest, _ := strings.Cut(marked[at:], "\n")
	if !strings.HasPrefix(top, "<<<<<<< HEAD") {
		t.Fatalf("the first conflict marker of %s is %q, want HEAD's side first", file, top)
	}
	if first, _, _ := strings.Cut(rest, "\n=======\n"); !strings.Contains(first, "The branch's bounds") || strings.Contains(first, "Main's bounds") {
		t.Fatalf("the first side of %s's conflict is not the branch's route:\n%s", file, marked)
	}

	carried := repo.read(tableFile) + "\n// carried by hand\n"
	repo.write(tableFile, carried)
	found, err := findRepo(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = adopt(found, "main")
	if err == nil || !strings.Contains(err.Error(), "a merge is in progress") || !strings.Contains(err.Error(), "git -C "+shellQuoted(repo.root)+" merge --abort") {
		t.Fatalf("a second run was not refused by the merge in progress: %v", err)
	}
	if !strings.Contains(err.Error(), "is lost") {
		t.Fatalf("the refusal does not say what aborting costs: %v", err)
	}
	if repo.read(tableFile) != carried {
		t.Fatal("the refused second run changed what was carried into routes_table.go")
	}
	if markers := strings.Count(repo.read(file), "<<<<<<< "); markers != 1 {
		t.Fatalf("%s holds %d conflict markers after the refused run, want the first run's one", file, markers)
	}
}

// Three states the step leaves alone: a route main removed and the branch changes, a route the
// branch adds exactly as main did, and a route the branch removes that main has changed. Each is
// reported and nothing is written for it, and a run after the step is refused because the step
// owns the merge. Four readings of file content tried to answer "has this run already?" and each
// missed one of these or another state; the step no longer asks.
func TestARouteTheStepLeavesAloneIsNotPendingForEver(t *testing.T) {
	limitsFile, _ := routeFileName("GET", "/api/v1/limits")
	const limits = "The bounds a write is held to"
	addedFile, _ := routeFileName("GET", "/api/v1/adopt-test-same")

	t.Run("main removed the route the branch changes", func(t *testing.T) {
		repo := newScratchRepo(t)
		base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
		repo.editOn("branch-a", base, func(table, shapes string) (string, string) {
			return strings.Replace(table, limits, "The branch's bounds", 1), shapes
		})
		repo.moveMain()
		repo.git("rm", "-q", "--", filepath.Join(apiDir, limitsFile))
		repo.commit("main removes the limits route")
		repo.refusesASecondRun(t, limitsFile, func(t *testing.T, report *adoptReport) {
			if len(report.decide) != 1 || !strings.Contains(report.decide[0], limitsFile) {
				t.Fatalf("the step reported %v, want one decide naming %s", report.decide, limitsFile)
			}
		})
	})

	t.Run("the branch adds the route main added", func(t *testing.T) {
		repo := newScratchRepo(t)
		base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
		head := repo.addRouteOn("branch-a", base, "same")
		// The branch's own route, as the splitter writes it, so main's file and the branch's
		// split are the same bytes.
		split, err := splitOldLayout(gitTree{gitRepo{root: repo.root}, head})
		if err != nil {
			t.Fatal(err)
		}
		repo.git("checkout", "-q", "main")
		repo.moveMain()
		repo.write(addedFile, string(split[addedFile]))
		repo.commit("main adds the same route")
		repo.refusesASecondRun(t, addedFile, func(t *testing.T, report *adoptReport) {
			if written := len(report.written) + len(report.updated) + len(report.merged); written != 0 {
				t.Fatalf("the step wrote %d routes, want none: main added the same one", written)
			}
		})
	})

	t.Run("the branch removes the route main changed", func(t *testing.T) {
		repo := newScratchRepo(t)
		base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
		repo.editOn("branch-a", base, func(table, shapes string) (string, string) {
			return cutLine(t, table, `{http.MethodGet, "/api/v1/limits"`), cutLine(t, shapes, "\t\"GET /api/v1/limits\":")
		})
		repo.moveMain()
		repo.write(limitsFile, strings.Replace(repo.read(limitsFile), limits, "Main's bounds", 1))
		repo.commit("main changes the limits route")
		repo.refusesASecondRun(t, limitsFile, func(t *testing.T, report *adoptReport) {
			if len(report.decide) != 1 || !strings.Contains(report.decide[0], limitsFile) {
				t.Fatalf("the step reported %v, want one decide naming %s", report.decide, limitsFile)
			}
		})
	})
}

// refusesASecondRun merges main into branch-a, runs the step, holds its report to expect, and
// then holds a second run to being refused with nothing carried thrown away.
func (r *scratchRepo) refusesASecondRun(t *testing.T, file string, expect func(*testing.T, *adoptReport)) {
	t.Helper()
	r.git("checkout", "-q", "branch-a")
	report, err := r.adoptMain()
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	expect(t, report)
	onDisk := dirTree(filepath.Join(r.root, apiDir))
	kept, _, err := readIfPresent(onDisk, file)
	if err != nil {
		t.Fatal(err)
	}
	carried := r.read(tableFile) + "\n// carried by hand\n"
	r.write(tableFile, carried)
	found, err := findRepo(r.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adopt(found, "main"); err == nil || !strings.Contains(err.Error(), "a merge is in progress") {
		t.Fatalf("a second run was not refused by the merge in progress: %v", err)
	}
	if r.read(tableFile) != carried {
		t.Fatal("the second run threw away what was carried into routes_table.go")
	}
	if now, _, err := readIfPresent(onDisk, file); err != nil {
		t.Fatal(err)
	} else if string(now) != string(kept) {
		t.Fatalf("the second run changed %s, which the first left alone", file)
	}
}

// A person resolves the conflict this step left in a route file by hand, writing text that is
// neither side's, and then carries an edit into routes_table.go. A second run must be refused:
// the route is nobody's to write again, and the run would take routes_table.go from the new side
// and throw the carried edit away. A route file holding conflict markers and one a person has
// resolved are the same case, and only the markers were covered before.
func TestASecondRunIsRefusedAfterAConflictIsResolvedByHand(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	const limits = "The bounds a write is held to"
	repo.editOn("branch-edits", base, func(table, shapes string) (string, string) {
		return strings.Replace(table, limits, "The branch's bounds a write is held to", 1), shapes
	})
	repo.moveMain()
	file, _ := routeFileName("GET", "/api/v1/limits")
	repo.write(file, strings.Replace(repo.read(file), limits, "Main's bounds a write is held to", 1))
	repo.commit("main edits the limits route")
	repo.git("checkout", "-q", "branch-edits")
	report, err := repo.adoptMain()
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if !slices.Equal(report.conflicted, []string{file}) {
		t.Fatalf("the first run left %v in conflict, want %s alone", report.conflicted, file)
	}

	// The person resolves the route by hand, keeping neither side's words, and stages it as git
	// asks; then carries an edit into the shared file the step took from the new side.
	resolved := strings.Replace(repo.read(file), limits, "The bounds both sides meant", 1)
	for _, marker := range []string{"<<<<<<< ", "||||||| ", "=======", ">>>>>>> "} {
		var kept []string
		for _, line := range strings.Split(resolved, "\n") {
			if !strings.HasPrefix(line, marker) && line != marker {
				kept = append(kept, line)
			}
		}
		resolved = strings.Join(kept, "\n")
	}
	if strings.Contains(resolved, "<<<<<<<") {
		t.Fatal("the hand resolution still holds conflict markers")
	}
	repo.write(file, resolved)
	repo.git("add", "--", filepath.Join(apiDir, file))
	carried := repo.read(tableFile) + "\n// carried by hand\n"
	repo.write(tableFile, carried)

	found, err := findRepo(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adopt(found, "main"); err == nil || !strings.Contains(err.Error(), "a merge is in progress") {
		t.Fatalf("a second run after a hand resolution was not refused: %v", err)
	}
	if repo.read(tableFile) != carried {
		t.Fatal("the refused second run threw away what was carried into routes_table.go")
	}
	if repo.read(file) != resolved {
		t.Fatal("the refused second run overwrote the hand resolution")
	}
}

// The step begins from a tree nobody has touched, so it refuses one that is mid-merge or holds a
// change, and names what the person must do and what it costs. These are the refusals that make a
// second run impossible, rather than a reading of file content that judges one. Each names
// commands that act on the adopted tree, since the person runs the step with -C from wherever they
// are, and running them as written returns a tree the step runs in.
func TestTheStepRefusesATreeItDidNotStart(t *testing.T) {
	t.Run("a merge is in progress", func(t *testing.T) {
		repo := newScratchRepo(t)
		base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
		repo.addRouteOn("branch-a", base, "a")
		repo.moveMain()
		repo.git("checkout", "-q", "branch-a")
		if output, err := repo.run("git", "merge", "--no-edit", "main"); err == nil {
			t.Fatalf("merging main stopped on no conflict: %s", output)
		}
		_, err := repo.adoptMain()
		if err == nil || !strings.Contains(err.Error(), "a merge is in progress") || !strings.Contains(err.Error(), "git -C "+shellQuoted(repo.root)+" merge --abort") || !strings.Contains(err.Error(), "is lost") {
			t.Fatalf("the step ran in a merge it did not start, or said nothing useful: %v", err)
		}
		// And it runs once the merge is ended by the commands the refusal names.
		repo.runNamed(err.Error(), "git")
		if _, err := repo.adoptMain(); err != nil {
			t.Fatalf("adopt after the refusal's own commands: %v", err)
		}
	})

	t.Run("the tree holds a change", func(t *testing.T) {
		repo := newScratchRepo(t)
		base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
		repo.addRouteOn("branch-a", base, "a")
		repo.moveMain()
		repo.git("checkout", "-q", "branch-a")
		repo.write("scratch_note.go", "package api\n\n// A change nobody committed.\n")
		_, err := repo.adoptMain()
		if err == nil || !strings.Contains(err.Error(), "holds changes") || !strings.Contains(err.Error(), "scratch_note.go") {
			t.Fatalf("the step ran in a tree holding a change, or named none: %v", err)
		}
		if !strings.Contains(err.Error(), "git -C "+shellQuoted(repo.root)+" stash -u") {
			t.Fatalf("the refusal names no git command that acts on the adopted tree: %v", err)
		}
		// And it runs once the change is put away by the commands the refusal names. A plain
		// `git stash` would leave the untracked file, and the run after it would be refused again.
		repo.runNamed(err.Error(), "git")
		if _, err := repo.adoptMain(); err != nil {
			t.Fatalf("adopt after the refusal's own commands: %v", err)
		}
	})

	t.Run("@ holds a change under jj", func(t *testing.T) {
		repo := newScratchRepo(t)
		base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
		repo.addRouteOn("branch-a", base, "a")
		repo.moveMain()
		found := repo.jjOn("branch-a")
		repo.write("scratch_note.go", "package api\n\n// A change of the person's own.\n")
		_, err := adopt(found, "main@origin")
		if err == nil || !strings.Contains(err.Error(), "holds changes") || !strings.Contains(err.Error(), "scratch_note.go") {
			t.Fatalf("the step ran on an @ holding a change, or named none: %v", err)
		}
		// A bare `jj new` acts on the repository of the shell it is pasted into, which is not the
		// adopted one where the step ran with -C.
		if !strings.Contains(err.Error(), "jj -R "+shellQuoted(repo.root)+" new") {
			t.Fatalf("the refusal names no jj command that acts on the adopted workspace: %v", err)
		}
		// The person describes the change, as the refusal says, and runs the commands it names.
		if output, err := repo.run("jj", "describe", "-m", "a change of the person's own"); err != nil {
			t.Fatalf("jj describe: %v: %s", err, output)
		}
		repo.runNamed(err.Error(), "jj")
		if _, err := adopt(found, "main@origin"); err != nil {
			t.Fatalf("adopt after the refusal's own commands: %v", err)
		}
	})
}

// A row under any condition but the hooks' own is refused, not split as always mounted: a branch
// that narrowed the hooks' `if` would otherwise have its 15 hooks written ungated, and they mount
// in production. The control is the same table unchanged, which splits.
func TestARowUnderAnotherConditionIsRefused(t *testing.T) {
	t.Parallel()
	table := fixture(t, oldTableFixture)
	if _, err := splitOldLayout(oneFileTree{tableFile: table, shapesFile: fixture(t, oldShapesFixture), "going_paths.go": goingPathsFile}); err != nil {
		t.Fatalf("the control failed: the frozen table does not split: %v", err)
	}
	for _, condition := range []string{
		"s.deps.TestHooksEnabled && s.deps.Store != nil",
		"s.deps.TestHooksEnabled || s.deps.Store == nil",
		"hooksEnabled(s.deps)",
	} {
		narrowed := strings.Replace(table, "if s.deps.TestHooksEnabled {", "if "+condition+" {", 1)
		if narrowed == table {
			t.Fatal("the frozen table has no test hooks' block to narrow")
		}
		_, err := splitOldLayout(oneFileTree{tableFile: narrowed, shapesFile: fixture(t, oldShapesFixture), "going_paths.go": goingPathsFile})
		if err == nil || !strings.Contains(err.Error(), "a condition this reader does not know the meaning of") {
			t.Errorf("splitting a table whose hooks stand under `if %s` answered %v, want a refusal", condition, err)
		}
	}
}

// oneFileTree is package api as a map of file names to their text.
type oneFileTree map[string]string

func (t oneFileTree) read(name string) ([]byte, error) {
	content, held := t[name]
	if !held {
		return nil, os.ErrNotExist
	}
	return []byte(content), nil
}

func (t oneFileTree) filesNaming(word string) ([]string, error) {
	var names []string
	for name, content := range t {
		if strings.Contains(content, word) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// A statement the branch writes in the test hooks' block, beside their rows, is shared code the
// person must carry: the hooks' routeRow operands alone are cut before the comparison, so a
// planted statement and an edit to another append's operands both show, and the rows do not.
func TestAStatementInTheHooksBlockIsSharedCode(t *testing.T) {
	table := fixture(t, oldTableFixture)
	const hooks = "if s.deps.TestHooksEnabled {\n"
	at := strings.Index(table, hooks)
	if at < 0 {
		t.Fatal("the frozen table has no test hooks' block")
	}
	inHooks := func(statement string) string {
		return table[:at+len(hooks)] + "\t\t" + statement + "\n" + table[at+len(hooks):]
	}
	shared := func(text string) string {
		t.Helper()
		code, err := sharedCode(tableFile, []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	before := shared(table)
	if strings.Contains(before, "/api/v1/live/_test/disconnect") {
		t.Fatal("the hooks' rows are not cut out of the shared code")
	}
	if after := shared(inHooks(`panic("shared-hook-change")`)); after == before || !strings.Contains(after, "shared-hook-change") {
		t.Fatal("a statement planted in the hooks' block is cut out with the hooks' rows, so its edit would be dropped unreported")
	}
	noteBefore := shared(inHooks(`notes := append([]string{}, "before-shared-hook-value"); _ = notes`))
	noteAfter := shared(inHooks(`notes := append([]string{}, "after-shared-hook-value"); _ = notes`))
	if noteBefore == noteAfter {
		t.Fatal("an edit to another append's operands in the hooks' block is cut out with the hooks' rows")
	}
}

// The same step under jj, where a merge is the working-copy commit `jj new <branch> main` makes
// and jj reads no git index: the route the branch added is written, routes_table.go and
// routes_shapes.go are main's, and jj holds no conflict afterwards. No merge is made before the
// step: it makes it, as it does with git, from the fresh empty commit over the branch that
// `jj new` sits a person on.
func TestTheAdoptStepResolvesAJJMerge(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.addRouteOn("branch-a", base, "a")
	repo.moveMain()
	found := repo.jjOn("branch-a")
	report, err := adopt(found, "main")
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	file, _ := routeFileName("GET", "/api/v1/adopt-test-a")
	if !slices.Equal(report.written, []string{file}) || report.left() {
		var out bytes.Buffer
		report.print(&out)
		t.Fatalf("the adopt step under jj:\n%s", out.String())
	}
	conflicts, err := repo.run("jj", "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`)
	if err != nil || strings.TrimSpace(conflicts) != "" {
		t.Fatalf("jj still holds conflicts after the adopt step: %v %q", err, conflicts)
	}
	listed, err := repo.run("jj", "file", "list", "-r", "@", "--", filepath.Join(apiDir, file))
	if err != nil || strings.TrimSpace(listed) == "" {
		t.Fatalf("jj's merge commit does not hold %s: %v %q", file, err, listed)
	}
}

// readClassesPath is read_classes.go from the repository's root, as git and the report name it.
const readClassesPath = apiDir + "/" + readClassesFile

// readClassesRun is one run of the step over a merge in which read_classes.go is at stake, with
// the checks the tests of such merges make of it, each written once.
type readClassesRun struct {
	t      *testing.T
	repo   *scratchRepo
	report *adoptReport
	out    string // the report as printed
}

// adoptReadClasses runs the step on branch-a under vcs, "git" or "jj", and fails the test where
// the merge still holds a path in conflict, which no merge of read_classes.go may leave.
func (r *scratchRepo) adoptReadClasses(t *testing.T, vcs string) *readClassesRun {
	t.Helper()
	if vcs == "jj" {
		r.jjOn("branch-a")
	} else {
		r.git("checkout", "-q", "branch-a")
	}
	report, err := r.adoptMain()
	if err != nil {
		t.Fatalf("adopt: %v", err)
	}
	var conflicts string
	if vcs == "jj" {
		if conflicts, err = r.run("jj", "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); err != nil {
			t.Fatalf("jj file list: %v: %s", err, conflicts)
		}
	} else {
		conflicts = r.git("diff", "--name-only", "--diff-filter=U")
	}
	var out bytes.Buffer
	report.print(&out)
	if strings.TrimSpace(conflicts) != "" || len(report.unmerged) > 0 {
		t.Fatalf("the merge still holds in conflict:\n%s\nand the report names %v, want nothing:\n%s", conflicts, report.unmerged, out.String())
	}
	return &readClassesRun{t: t, repo: r, report: report, out: out.String()}
}

// tookItWhole holds read_classes.go to main's, taken whole, and the report's line of what it took
// to naming it, taken from the new side.
func (run *readClassesRun) tookItWhole() {
	run.t.Helper()
	if got, want := run.repo.read(readClassesFile), run.repo.git("show", "main:"+readClassesPath); got != want {
		run.t.Fatalf("%s holds\n%s\nwant main's, taken whole:\n%s", readClassesPath, got, want)
	}
	if took := tookLine(run.out); !strings.Contains(took, readClassesPath) || !strings.Contains(took, run.report.newSide) {
		run.t.Fatalf("the report's line of what it took is %q, want it to name %s, taken from %s:\n%s", took, readClassesPath, run.report.newSide, run.out)
	}
}

// tookItNot holds the report's line of what it took to naming no read_classes.go.
func (run *readClassesRun) tookItNot() {
	run.t.Helper()
	if strings.Contains(tookLine(run.out), readClassesPath) {
		run.t.Fatalf("the report names %s among what it took from %s:\n%s", readClassesPath, run.report.newSide, run.out)
	}
}

// carriesTheHelperAlone holds the report's carry to one edit, the branch's to read_classes.go,
// which holds the branch's helper, and answers that edit.
func (run *readClassesRun) carriesTheHelperAlone() string {
	run.t.Helper()
	carry := run.report.carry
	if len(carry) != 1 || !strings.Contains(carry[0], readClassesPath) || !strings.Contains(carry[0], "branchReadHelper") {
		run.t.Fatalf("the report carries %q, want the branch's helper in %s alone:\n%s", carry, readClassesPath, run.out)
	}
	return carry[0]
}

// A branch made after #4557 changes readClasses in read_classes.go: it adds a route with its read
// class, removes another route's, and writes a helper beside the map. read_classes.go is taken
// whole from main, as routes_table.go and routes_shapes.go are, so under git and under jj the
// merge holds it in conflict nowhere: the branch's read classes are in the route files the step
// wrote, and its helper is the one edit printed for the person to carry by hand. The step once
// took the table and the shapes alone, and left read_classes.go in conflict.
func TestReadClassesIsTakenWholeFromTheNewSide(t *testing.T) {
	for _, vcs := range []string{"git", "jj"} {
		t.Run(vcs, func(t *testing.T) {
			repo := newScratchRepo(t)
			head := repo.changeReadClassesOn("branch-a", repo.moveTheRead())
			repo.moveMain()
			run := repo.adoptReadClasses(t, vcs)
			run.tookItWhole()
			report := run.report
			split, err := splitOldLayout(gitTree{gitRepo{root: repo.root}, head})
			if err != nil {
				t.Fatal(err)
			}
			added, _ := routeFileName("GET", "/api/v1/adopt-test-a")
			limits, _ := routeFileName("GET", "/api/v1/limits")
			if !slices.Equal(report.written, []string{added}) || !slices.Equal(report.updated, []string{limits}) {
				t.Fatalf("the step wrote %v and updated %v, want %s and %s:\n%s", report.written, report.updated, added, limits, run.out)
			}
			if got := repo.read(added); got != string(split[added]) || !strings.Contains(got, "The branch's route writes its own row.") {
				t.Fatalf("%s holds\n%s\nwant the branch's route with its read class:\n%s", added, got, split[added])
			}
			if got := repo.read(limits); got != string(split[limits]) || strings.Contains(got, "Read:") {
				t.Fatalf("%s holds\n%s\nwant the branch's route, whose read class it removed:\n%s", limits, got, split[limits])
			}
			if carried := run.carriesTheHelperAlone(); strings.Contains(carried, "adopt-test-a") || strings.Contains(carried, "/api/v1/limits") {
				t.Fatalf("the carry holds readClasses entries the route files took over:\n%s", carried)
			}
			if len(report.stale) > 0 {
				t.Fatalf("the report names stale lines %v:\n%s", report.stale, run.out)
			}
			// Staged as every file the step writes is: the working tree holds what the index does.
			if vcs == "git" {
				if unstaged := repo.git("diff", "--name-only", "--", readClassesPath); unstaged != "" {
					t.Fatalf("%s is written and not staged", unstaged)
				}
			}
		})
	}
}

// tookLine is the line of a printed report that names the files taken whole from the new side.
func tookLine(report string) string {
	for line := range strings.Lines(report) {
		if strings.HasPrefix(line, "  took ") {
			return line
		}
	}
	return ""
}

// read_classes.go is #4557's, so a side can hold none. Each row is one such merge, and none leaves
// the file in conflict:
//   - a branch made before #4557 merges a main that holds one: main's is taken whole, and nothing
//     is carried from a file the branch never had;
//   - main removed it and the branch changed it: it is removed, as main removed it, which settles
//     git's conflict between the two, and the branch's edit outside the map is printed to carry;
//   - the branch added it with #4557 and main, made before #4557, holds none: the merge adds it as
//     the branch wrote it, nothing is taken for it, and its readClasses is named as stale.
func TestReadClassesWhereASideHoldsNone(t *testing.T) {
	t.Run("the branch was made before #4557", func(t *testing.T) {
		repo := newScratchRepo(t)
		repo.addRouteOn("branch-a", strings.TrimSpace(repo.git("rev-parse", "HEAD")), "a")
		repo.moveMain()
		repo.write(readClassesFile, "package api\n\n// The new layout's read classes.\n")
		repo.commit("main holds read_classes.go")
		run := repo.adoptReadClasses(t, "git")
		run.tookItWhole()
		if run.report.left() {
			t.Fatalf("the report leaves work:\n%s", run.out)
		}
	})

	t.Run("main removed it and the branch changed it", func(t *testing.T) {
		repo := newScratchRepo(t)
		repo.changeReadClassesOn("branch-a", repo.moveTheRead())
		repo.moveMain()
		repo.git("rm", "-q", "--", readClassesPath)
		repo.commit("main removes read_classes.go")
		run := repo.adoptReadClasses(t, "git")
		if _, err := os.Stat(repo.path(readClassesFile)); !os.IsNotExist(err) {
			t.Fatalf("%s is still on disk: %v", readClassesPath, err)
		}
		if listed := repo.git("ls-files", "--", readClassesPath); listed != "" {
			t.Fatalf("git's index still holds %s", listed)
		}
		run.tookItNot()
		if !strings.Contains(run.out, "removed "+readClassesPath) {
			t.Fatalf("the report does not name %s as removed:\n%s", readClassesPath, run.out)
		}
		run.carriesTheHelperAlone()
	})

	t.Run("the branch added it and main holds none", func(t *testing.T) {
		repo := newScratchRepo(t)
		repo.git("checkout", "-q", "-b", "branch-a")
		repo.moveTheRead()
		repo.moveMain()
		run := repo.adoptReadClasses(t, "git")
		if got := repo.read(readClassesFile); got != fixture(t, "testdata/old_read_classes.go.txt") {
			t.Fatalf("%s holds\n%s\nwant the branch's, which the merge added", readClassesPath, got)
		}
		run.tookItNot()
		named := false
		for _, line := range run.report.stale {
			named = named || strings.HasPrefix(line, readClassesPath+":") && strings.Contains(line, "var readClasses")
		}
		if !named {
			t.Fatalf("the report does not name %s's readClasses as stale:\n%s", readClassesPath, run.out)
		}
		for _, carried := range run.report.carry {
			if strings.Contains(carried, readClassesPath) {
				t.Fatalf("the report carries an edit to %s, which the merge adds as the branch wrote it:\n%s", readClassesPath, run.out)
			}
		}
	})
}

// A branch adds read_classes.go, with a helper beside the map, over a merge base that holds none,
// and main's new layout holds one. read_classes.go is taken whole from main, so the branch's code
// outside readClasses is printed for the person to carry by hand: a diff from nothing to the
// branch's shared code, with readClasses' entries cut out as from every carry. The step once read
// a file the merge base lacks as no change, and dropped the helper in silence. Under git and
// under jj the merge holds nothing in conflict.
func TestReadClassesTheMergeBaseLacksIsCarriedFromNothing(t *testing.T) {
	for _, vcs := range []string{"git", "jj"} {
		t.Run(vcs, func(t *testing.T) {
			repo := newScratchRepo(t)
			repo.moveTheRead()
			repo.git("rm", "-q", "--", readClassesPath)
			base := repo.commit("the merge base holds no read_classes.go")
			repo.git("checkout", "-q", "-b", "branch-a", base)
			repo.write(readClassesFile, fixture(t, "testdata/old_read_classes.go.txt")+branchReadHelper)
			repo.commit("the branch adds read_classes.go, with a helper beside the map")
			repo.moveMain()
			repo.write(readClassesFile, "package api\n\n// The new layout's read classes.\n")
			repo.commit("main holds read_classes.go")
			run := repo.adoptReadClasses(t, vcs)
			run.tookItWhole()
			carried := run.carriesTheHelperAlone()
			if want := "carry by hand the branch's edit to " + readClassesPath + " outside the moved entries"; !strings.HasPrefix(carried, want) {
				t.Fatalf("the carry does not begin %q:\n%s", want, carried)
			}
			if !strings.Contains(carried, "\n@@ -0,0 +1,") || strings.Contains(carried, "{Writes: ") {
				t.Fatalf("the carry is no diff from nothing to the branch's %s with readClasses' entries cut out:\n%s", readClassesPath, carried)
			}
		})
	}
}

// Splitting the frozen old layout writes one route file per row, each named by routeFileName and
// no two alike, and splitting it again writes the same bytes.
func TestTheSplitterIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		tableFile: fixture(t, oldTableFixture), shapesFile: fixture(t, oldShapesFixture), "going_paths.go": goingPathsFile,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first, err := splitOldLayout(dirTree(dir))
	if err != nil {
		t.Fatal(err)
	}
	second, err := splitOldLayout(dirTree(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 222 {
		t.Fatalf("the frozen table splits into %d route files, want its 222 rows", len(first))
	}
	for name, content := range first {
		if !isRouteFile(name) {
			t.Errorf("%s is no route file name", name)
		}
		if !bytes.Equal(content, second[name]) {
			t.Errorf("%s: two splits of one table differ", name)
		}
	}
}

// A commit the checkout does not hold is answered as a missing commit, before the split reads any
// file. git show answers a full-length id it does not hold as it answers a file the commit lacks
// ("does not exist in"), so the split said routes_table.go did not exist at a commit it had never
// found. The rows are a commit another checkout holds and forty zeros, which name no object.
func TestTheSplitOfACommitTheCheckoutDoesNotHoldSaysTheCommitIsMissing(t *testing.T) {
	repo := newScratchRepo(t)
	other := newScratchRepo(t)
	other.write("elsewhere.go", "package api\n\n// A file only the other checkout holds.\n")
	elsewhere := other.commit("a commit only the other checkout holds")
	found, err := findRepo(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ why, rev string }{
		{"a commit another checkout holds", elsewhere},
		{"forty zeros", strings.Repeat("0", 40)},
	} {
		t.Run(row.why, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "routes")
			var stdout, stderr bytes.Buffer
			code := runSplit(found, []string{"-rev", row.rev, "-out", out}, &stdout, &stderr)
			says := stderr.String()
			if code != 1 || !strings.Contains(says, row.rev+" names no commit this checkout holds") {
				t.Fatalf("the split exited %d saying %q, want 1 and that %s names no commit this checkout holds", code, says, row.rev)
			}
			if strings.Contains(says, tableFile) || strings.Contains(says, "does not exist") {
				t.Fatalf("the split blames a file for a missing commit: %q", says)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("the split made %s for a commit it could not read: %v", out, err)
			}
		})
	}
}

// The read moved between the two layouts #4557 made: a branch made before it states the read as a
// name in readScopeRoutes, and one made after states it as an entry of readClasses in a file of
// its own. The splitter reads whichever the branch has, and writes the same declaration field,
// so an old-layout branch adopts either way. The controls are a tree holding neither, which is
// refused, and the pre-#4557 fixture, which still splits.
func TestTheSplitterReadsTheReadFromEitherLayout(t *testing.T) {
	t.Parallel()
	before := oneFileTree{
		tableFile: fixture(t, oldTableFixture), shapesFile: fixture(t, oldShapesFixture), "going_paths.go": goingPathsFile,
	}
	after := oneFileTree{
		tableFile: fixture(t, "testdata/main_routes_table.go.txt"), shapesFile: fixture(t, "testdata/main_routes_shapes.go.txt"),
		"read_classes.go": fixture(t, "testdata/old_read_classes.go.txt"), "going_paths.go": goingPathsFile,
	}
	read := func(t *testing.T, src tree, name string) string {
		t.Helper()
		files, err := splitOldLayout(src)
		if err != nil {
			t.Fatalf("split: %v", err)
		}
		file, err := routeFileName("GET", name)
		if err != nil {
			t.Fatal(err)
		}
		content, written := files[file]
		if !written {
			t.Fatalf("the split wrote no %s", file)
		}
		return string(content)
	}
	// A route the list named before #4557 and the map classes as a read after it.
	const listed = "/api/v1/projects/{key}/architecture"
	if got := read(t, before, listed); !strings.Contains(got, "Read:") || !strings.Contains(got, "readWritesNothing") {
		t.Errorf("the pre-#4557 layout wrote %s without a read class:\n%s", listed, got)
	}
	if got := read(t, after, listed); !strings.Contains(got, "Read:") || !strings.Contains(got, "readWritesNothing") {
		t.Errorf("the post-#4557 layout wrote %s without a read class:\n%s", listed, got)
	}
	// A GET the map classes as a write, which the list could not say at all.
	const writes = "/api/v1/delivery/timeline"
	got := read(t, after, writes)
	if !strings.Contains(got, "readWritesState") || !strings.Contains(got, "WriteNote") {
		t.Errorf("the post-#4557 layout wrote %s without its write class and note:\n%s", writes, got)
	}
	// The control: neither the list nor the map, which the splitter refuses rather than writing
	// every route as stating no read.
	neither := oneFileTree{
		tableFile:  strings.Replace(fixture(t, "testdata/main_routes_table.go.txt"), "var routeScopes = map[string]routeScopeSet{", "var readScopeRoutes = []string{}\n\nvar routeScopes = map[string]routeScopeSet{", 1),
		shapesFile: fixture(t, "testdata/main_routes_shapes.go.txt"), "going_paths.go": goingPathsFile,
	}
	if _, err := splitOldLayout(neither); err != nil {
		t.Fatalf("a tree whose read is an empty list is no refusal, and this one answered: %v", err)
	}
}

// The approve list, #5239's approveScopeRoutes, is the second fact the old layout wrote as a list
// of keys rather than as a map entry: every route an approve-only token may call, which is the
// declaration's ApproveOnly field. A branch that holds the list adopts with that field set on its
// routes and on no others. The control is the same tree without the list, where no route states
// the field: that is what this splitter wrote for every branch before this test, and it is why
// main's own route files were written without it.
func TestTheSplitterReadsTheApproveList(t *testing.T) {
	t.Parallel()
	const (
		listed   = "/api/v1/signins/{id}/revoke"
		unlisted = "/api/v1/me/agent-tokens"
	)
	table := fixture(t, "testdata/main_routes_table.go.txt")
	withList := strings.Replace(table, "var routeScopes = map[string]routeScopeSet{",
		"var approveScopeRoutes = []string{\n\t\"POST "+listed+"\",\n}\n\nvar routeScopes = map[string]routeScopeSet{", 1)
	if withList == table {
		t.Fatal("the fixture holds no routeScopes map to write the approve list above")
	}
	split := func(t *testing.T, content string) map[string][]byte {
		t.Helper()
		files, err := splitOldLayout(oneFileTree{
			tableFile: content, shapesFile: fixture(t, "testdata/main_routes_shapes.go.txt"),
			"read_classes.go": fixture(t, "testdata/old_read_classes.go.txt"), "going_paths.go": goingPathsFile,
		})
		if err != nil {
			t.Fatalf("split: %v", err)
		}
		return files
	}
	route := func(t *testing.T, files map[string][]byte, pattern string) string {
		t.Helper()
		name, err := routeFileName("POST", pattern)
		if err != nil {
			t.Fatal(err)
		}
		content, written := files[name]
		if !written {
			t.Fatalf("the split wrote no %s", name)
		}
		return string(content)
	}
	listedFiles := split(t, withList)
	if got := route(t, listedFiles, listed); !strings.Contains(got, "ApproveOnly: true") {
		t.Errorf("a route the approve list names was written without ApproveOnly:\n%s", got)
	}
	if got := route(t, listedFiles, unlisted); strings.Contains(got, "ApproveOnly") {
		t.Errorf("a route the approve list does not name was written with ApproveOnly:\n%s", got)
	}
	// The control: the same table with no approve list states the field nowhere, so the field
	// above came from the list and not from the route.
	for name, content := range split(t, table) {
		if strings.Contains(string(content), "ApproveOnly") {
			t.Errorf("%s states ApproveOnly though the table holds no approve list:\n%s", name, content)
		}
	}
}

// The old row's auth column and its routeScopes entry are written as one field, the route's caller
// rule (Caller), and neither of the two as a field of its own: routeDecl holds
// no Auth and no OAuthScopes, so a file that names either does not compile, and nor does one that
// imports a package it names nothing of, which a route whose scopes alone named model would. Each
// route of the frozen table is held to that; the count of each rule to the table's rows of it, one
// route of each rule to its own, and a scope's comment to standing above Caller. A row no caller
// rule states is refused, naming the route; the control is the frozen table, which splits.
func TestTheSplitterWritesTheCallerRuleOfEachRow(t *testing.T) {
	t.Parallel()
	frozen := func(table string) oneFileTree {
		return oneFileTree{tableFile: table, shapesFile: fixture(t, oldShapesFixture), "going_paths.go": goingPathsFile}
	}
	table := fixture(t, oldTableFixture)
	files, err := splitOldLayout(frozen(table))
	if err != nil {
		t.Fatal(err)
	}
	callerRule := regexp.MustCompile(`^callerRule\{Kind: (caller[A-Za-z]+)\}$`)
	kinds := map[string]string{}
	counts := map[string]int{}
	for name, content := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, content, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		used := map[string]bool{}
		var caller string
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.SelectorExpr:
				if ident, ok := n.X.(*ast.Ident); ok {
					used[ident.Name] = true
				}
			case *ast.CompositeLit:
				if ident, ok := n.Type.(*ast.Ident); !ok || ident.Name != "routeDecl" {
					return true
				}
				for _, element := range n.Elts {
					pair, ok := element.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch key := text(pair.Key); key {
					case "Auth", "OAuthScopes":
						t.Errorf("%s states %s, which routeDecl does not hold:\n%s", name, key, content)
					case "Caller":
						caller = text(pair.Value)
					}
				}
			}
			return true
		})
		match := callerRule.FindStringSubmatch(caller)
		if match == nil {
			t.Errorf("%s states the caller rule %q, want callerRule{Kind: <kind>}:\n%s", name, caller, content)
			continue
		}
		kinds[name] = match[1]
		counts[match[1]]++
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			imported := path.Base(importPath)
			if spec.Name != nil {
				imported = spec.Name.Name
			}
			if !used[imported] {
				t.Errorf("%s imports %s and names nothing of it, so it does not compile:\n%s", name, importPath, content)
			}
		}
	}
	// The frozen table's rows: 2 authPublic, 4 authBearer and 216 authAny, of which routeScopes
	// names 45 with person alone and 12 with person and approve.
	want := map[string]int{"callerNone": 2, "callerBearer": 4, "callerSignedIn": 159, "callerPerson": 45, "callerPersonApprove": 12}
	for kind, count := range want {
		if counts[kind] != count {
			t.Errorf("%d routes state %s, want %d (all counts: %v)", counts[kind], kind, count, counts)
		}
	}
	for _, route := range []struct{ method, pattern, kind string }{
		{"GET", "/api/v1", "callerNone"},
		{"POST", "/api/v1/messages/{id}/reply", "callerBearer"},
		{"GET", "/api/v1/limits", "callerSignedIn"},
		{"GET", "/api/v1/users", "callerPerson"},
		{"POST", "/api/v1/artifacts/{id}/reviews", "callerPersonApprove"},
	} {
		name, err := routeFileName(route.method, route.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if kinds[name] != route.kind {
			t.Errorf("%s %s states %q, want %s", route.method, route.pattern, kinds[name], route.kind)
		}
	}
	reviews, err := routeFileName("POST", "/api/v1/artifacts/{id}/reviews")
	if err != nil {
		t.Fatal(err)
	}
	above := regexp.MustCompile(`(?m)^\t// a personal token's own scopes, which a credential may not widen past its own\.\n\tCaller: +callerRule\{Kind: callerPersonApprove\},$`)
	if !above.Match(files[reviews]) {
		t.Errorf("the comment routeScopes wrote above POST /api/v1/artifacts/{id}/reviews does not stand above its Caller:\n%s", files[reviews])
	}

	const scopes = "var routeScopes = map[string]routeScopeSet{\n"
	for _, row := range []struct{ why, from, to, want string }{
		{"a bearer row with scopes", scopes, scopes + "\t\"POST /api/v1/messages/{id}/reply\": {model.ScopePerson},\n",
			"POST /api/v1/messages/{id}/reply: its auth is authBearer"},
		{"approve without person", scopes, scopes + "\t\"GET /api/v1/limits\": {model.ScopeApprove},\n",
			"GET /api/v1/limits: routeScopes names the scopes {model.ScopeApprove}"},
		{"a scope no caller rule states", scopes, scopes + "\t\"GET /api/v1/limits\": {model.ScopePerson, model.ScopeP0},\n",
			"GET /api/v1/limits: routeScopes names model.ScopeP0"},
		{"an auth this reader does not know", `"/api/v1/limits", authAny,`, `"/api/v1/limits", routeAuth("any"),`,
			`GET /api/v1/limits: its auth is routeAuth("any")`},
	} {
		t.Run(row.why, func(t *testing.T) {
			planted := strings.Replace(table, row.from, row.to, 1)
			if planted == table {
				t.Fatalf("the frozen table holds no %q to plant the row in", row.from)
			}
			_, err := splitOldLayout(frozen(planted))
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the split answered %v, want a refusal saying %q", err, row.want)
			}
		})
	}
}

// The one package renderRoute can find no import for is http, which it adds to every route: a
// route's own packages are only names the imports map holds, since qualifiers keeps no other. So
// an old layout whose files import no net/http is refused, and the refusal names http and every
// file of oldLayoutFiles, since the imports map is read from each of them: read_classes.go too,
// not the table and the shapes alone. The route is as qualifiers leaves it there, naming no
// package of its own: no file imports the http of its method. The control is the same route with
// net/http imported, which renders.
func TestAnOldLayoutImportingNoNetHTTPIsRefusedNamingEveryFile(t *testing.T) {
	t.Parallel()
	route := &oldRoute{
		methodExpr: "http.MethodGet", patternExpr: `"/api/v1/adopt-test-no-net-http"`, authExpr: "authAny",
		descriptionExpr: `"Answers a route of an old layout that imports no net/http."`, handler: "getNoNetHTTP",
	}
	_, err := renderRoute(route, map[string]string{})
	if err == nil {
		t.Fatal("a route rendered though no old-layout file imports net/http")
	}
	for _, want := range append([]string{"http"}, oldLayoutFiles...) {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %s", err.Error(), want)
		}
	}
	if _, err := renderRoute(route, map[string]string{"http": "net/http"}); err != nil {
		t.Fatalf("the control failed: the same route with net/http imported does not render: %v", err)
	}
}

// mainMovesOn gives main a commit past the branch's merge base and checks the branch out again: a
// merge of main is then a real merge, which `git merge --no-commit` leaves in progress, so a step
// that merged before it refused would leave MERGE_HEAD behind.
func (r *scratchRepo) mainMovesOn(branch string) {
	r.t.Helper()
	r.git("checkout", "-q", "main")
	r.write("main_moves_on.go", "package api\n\n// A commit of main's past the merge base.\n")
	r.commit("main moves on")
	r.git("checkout", "-q", branch)
}

// Nothing is merged until both sides are read: a branch the step cannot adopt is refused with the
// tree as it was, not left mid-merge. The rows are the two layout refusals, each with main moved
// past the merge base so that a merge made before the refusal would leave MERGE_HEAD behind; the
// merge base's refusal; and a merge git makes nothing of, which leaves no MERGE_HEAD for the step
// to write into.
func TestTheStepRefusesBeforeItMerges(t *testing.T) {
	for _, row := range []struct {
		why, into, says string
		set             func(repo *scratchRepo)
	}{
		{
			why: "both sides hold the old table", into: "main", says: "neither side has the layout to adopt",
			set: func(repo *scratchRepo) {
				base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
				repo.addRouteOn("branch-a", base, "a")
				repo.mainMovesOn("branch-a")
			},
		},
		{
			why: "both sides hold the route files", into: "main", says: "there is nothing to adopt",
			set: func(repo *scratchRepo) {
				repo.moveMain()
				repo.git("checkout", "-q", "-b", "branch-a", "main")
				repo.write("note.go", "package api\n\n// A change of the branch's own.\n")
				repo.commit("the branch adds a file")
				repo.mainMovesOn("branch-a")
			},
		},
		{
			why: "the revision shares no history", into: "unrelated", says: "share no merge base",
			set: func(repo *scratchRepo) {
				base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
				repo.addRouteOn("branch-a", base, "a")
				repo.moveMain()
				repo.git("checkout", "-q", "--orphan", "unrelated")
				repo.git("rm", "-rqf", "--ignore-unmatch", ".")
				// It holds the new layout, so every other check passes and the missing merge
				// base is the one thing between the step and its writes.
				for _, name := range strings.Fields(repo.git("ls-tree", "-r", "--name-only", "main")) {
					if strings.HasPrefix(name, apiDir+"/") {
						repo.write(strings.TrimPrefix(name, apiDir+"/"), repo.git("show", "main:"+name))
					}
				}
				repo.git("add", "-A")
				repo.git("commit", "-q", "-m", "unrelated")
				repo.git("checkout", "-qf", "branch-a")
			},
		},
		{
			// The branch holds the route files and main is its ancestor in the old layout, so
			// every check of the layouts passes, and `git merge` answers "Already up to date"
			// and leaves no MERGE_HEAD: the step must write nothing into a tree no merge holds.
			why: "git makes no merge", into: "main", says: "left no MERGE_HEAD",
			set: func(repo *scratchRepo) {
				base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
				repo.moveMain()
				repo.git("checkout", "-q", "-b", "branch-moved", "main")
				repo.git("branch", "-f", "main", base)
			},
		},
	} {
		t.Run(row.why, func(t *testing.T) {
			repo := newScratchRepo(t)
			row.set(repo)
			before := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
			found, err := findRepo(repo.root)
			if err != nil {
				t.Fatal(err)
			}
			_, err = adopt(found, row.into)
			if err == nil || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("the step answered %v, want a refusal saying %q", err, row.says)
			}
			if !strings.Contains(err.Error(), "nothing is merged") {
				t.Fatalf("the refusal does not say the tree is untouched: %v", err)
			}
			if _, err := os.Stat(filepath.Join(repo.root, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
				t.Fatal("the step started a merge before refusing")
			}
			if now := strings.TrimSpace(repo.git("rev-parse", "HEAD")); now != before {
				t.Fatalf("HEAD moved from %s to %s", before, now)
			}
			if dirty := repo.git("status", "--porcelain"); strings.TrimSpace(dirty) != "" {
				t.Fatalf("the refused step left the tree dirty:\n%s", dirty)
			}
		})
	}
}

// A merge git cannot read back leaves the step unable to say whether a merge is in progress, so
// its failure names the command that tells and the one that ends it, each acting on the adopted
// tree by its root, as every command the step prints does: the person ran the step with -C, and
// a bare `git status` pasted where they are reads that directory's repository. The failure is
// real git's: git takes every MERGE_HEAD it cannot open - a directory, a dangling or looping
// link, bytes that name no commit - for no merge, exit 1, so a git first on PATH runs the real
// one and, once `git merge` has written MERGE_HEAD, writes a packed-refs file git cannot parse.
// MERGE_HEAD is left as the merge wrote it, and git dies (exit 128) reading the refs the name
// could also mean, refs/tags/MERGE_HEAD among them.
func TestAMergeGitCannotReadBackNamesCommandsOnTheAdoptedTree(t *testing.T) {
	// The files ref store, the one that reads packed-refs, whatever git's default is.
	t.Setenv("GIT_DEFAULT_REF_FORMAT", "files")
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.addRouteOn("branch-a", base, "a")
	repo.moveMain()
	repo.git("checkout", "-q", "branch-a")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(repo.root, ".git")
	wrapper := t.TempDir()
	script := "#!/bin/sh\n" + shellQuoted(realGit) + ` "$@"
status=$?
if [ "$1" = merge ]; then
	echo 'not a packed-refs file' >` + shellQuoted(filepath.Join(gitDir, "packed-refs")) + `
fi
exit $status
`
	if err := testexec.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err = repo.adoptMain()
	if info, statErr := os.Lstat(filepath.Join(gitDir, "MERGE_HEAD")); statErr != nil || !info.Mode().IsRegular() {
		t.Fatalf("git merge left no MERGE_HEAD file, so this row does not test a merge git cannot read back: %v", statErr)
	}
	// The control: real git fails to read MERGE_HEAD, rather than answering that no merge is in
	// progress, which would send the step down another path.
	var exit *exec.ExitError
	if output, readErr := runIn(repo.root, realGit, "rev-parse", "-q", "--verify", "MERGE_HEAD"); !errors.As(readErr, &exit) || exit.ExitCode() == 1 {
		t.Fatalf("the control failed: git's read of MERGE_HEAD answered %v, want an exit other than 1: %s", readErr, output)
	}
	if err == nil {
		t.Fatal("the step went on past a merge git could not read back")
	}
	root := shellQuoted(repo.root)
	for _, command := range []string{"`git -C " + root + " status`", "`git -C " + root + " merge --abort`"} {
		if !strings.Contains(err.Error(), command) {
			t.Fatalf("the failure does not name %s, which acts on the adopted tree: %v", command, err)
		}
	}
	if strings.Contains(err.Error(), "`git status`") {
		t.Fatalf("the failure names a bare `git status`, which reads the repository it is pasted in: %v", err)
	}
}

// jjOn makes the scratch repository a colocated jj workspace sitting on a fresh empty commit over
// branch, with main as a remote would have it, which jj names main@origin. Without jj the row
// skips on a developer's machine and fails on GitHub Actions, where the job that runs this
// package installs jj, so a lane that stopped installing it cannot pass these rows unrun.
func (r *scratchRepo) jjOn(branch string) gitRepo {
	r.t.Helper()
	if _, err := exec.LookPath("jj"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			r.t.Fatal("jj is not installed, and on GitHub Actions the jj rows must run: the job that runs this package installs it with ./.github/actions/install-jj")
		}
		r.t.Skip("jj is not installed; the git path is tested above")
	}
	r.git("update-ref", "refs/remotes/origin/main", "refs/heads/main")
	for _, args := range [][]string{{"git", "init", "--colocate"}, {"new", branch}} {
		if output, err := r.run("jj", args...); err != nil {
			r.t.Fatalf("jj %s: %v: %s", strings.Join(args, " "), err, output)
		}
	}
	found, err := findRepo(r.root)
	if err != nil {
		r.t.Fatal(err)
	}
	if !found.jj {
		r.t.Fatal("findRepo took a jj workspace for a git checkout")
	}
	return found
}

// jjParents is the working-copy commit's parents, in order.
func (r *scratchRepo) jjParents() []string {
	r.t.Helper()
	output, err := r.run("jj", "log", "--no-graph", "-r", "@", "-T", `parents.map(|c| c.commit_id()).join(" ")`)
	if err != nil {
		r.t.Fatalf("jj log: %v: %s", err, output)
	}
	return strings.Fields(output)
}

// runNamed runs each command a message names in backquotes that begins with tool, in order,
// through a shell as a person pasting it would: the recovery a refusal or a failure gives. The
// shell runs in a directory outside the scratch repository, as a person who ran the step with -C
// from another checkout pastes the commands there, so a command that does not name the repository
// by its root has no repository to act on and fails.
func (r *scratchRepo) runNamed(message, tool string) {
	r.t.Helper()
	elsewhere := r.t.TempDir()
	var ran int
	for _, match := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(message, -1) {
		if !strings.HasPrefix(match[1], tool+" ") {
			continue
		}
		if output, err := runIn(elsewhere, "sh", "-c", match[1]); err != nil {
			r.t.Fatalf("%s, which the message names, run from outside the repository: %v: %s", match[1], err, output)
		}
		ran++
	}
	if ran == 0 {
		r.t.Fatalf("the message names no %s command to run:\n%s", tool, message)
	}
}

func TestUnderJJTheStepMergesMainAtOriginByDefault(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.addRouteOn("branch-a", base, "a")
	repo.moveMain()
	want := strings.TrimSpace(repo.git("rev-parse", "refs/heads/main"))
	repo.git("tag", "main", base)
	origin := filepath.Join(t.TempDir(), "origin.git")
	repo.git("clone", "--quiet", "--bare", repo.root, origin)
	repo.git("remote", "add", "origin", origin)
	repo.jjOn("branch-a")
	if out, err := repo.run("jj", "git", "fetch"); err != nil {
		t.Fatalf("fetch origin's tag named main: %v\n%s", err, out)
	}
	// run reads the checkout of its working directory before -C names the one it acts on, so the
	// step runs from the scratch repository: under Bazel the test's own working directory is its
	// runfiles tree, in no checkout.
	t.Chdir(repo.root)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-C", repo.root}, &stdout, &stderr); code != 0 {
		t.Fatalf("the step with no revision exited %d under jj:\n%s%s", code, stdout.String(), stderr.String())
	}
	if parents := repo.jjParents(); len(parents) != 2 || parents[1] != want {
		t.Fatalf("@ has parents %v, want its branch and origin's main %s, not tag %s", parents, want, base)
	}
}

// Under jj a second run is refused because @ is a merge, and the refusal's own commands return the
// tree to the branch side, so the run after them merges again. `jj abandon @` alone would put a
// new working copy on the merge's two parents, and every later run would be refused.
func TestUnderJJTheRefusalReturnsToTheBranchSide(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.addRouteOn("branch-a", base, "a")
	repo.moveMain()
	found := repo.jjOn("branch-a")
	if _, err := adopt(found, "main@origin"); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	_, err := adopt(found, "main@origin")
	if err == nil || !strings.Contains(err.Error(), "is a merge already") || !strings.Contains(err.Error(), "is lost") {
		t.Fatalf("a second run under jj was not refused, or did not say what it costs: %v", err)
	}
	repo.runNamed(err.Error(), "jj")
	if parents := repo.jjParents(); len(parents) != 1 {
		t.Fatalf("after the refusal's commands @ has parents %v, want one: the branch side", parents)
	}
	report, err := adopt(found, "main@origin")
	if err != nil {
		t.Fatalf("the run after the refusal's commands: %v", err)
	}
	file, _ := routeFileName("GET", "/api/v1/adopt-test-a")
	if !slices.Equal(report.written, []string{file}) {
		t.Fatalf("the run after the refusal's commands wrote %v, want %s", report.written, file)
	}
}

// Under jj the merge joins the commit the step read as its own, not whatever @ is when the merge
// is made: a merge on another commit would join a tree whose layout nobody read.
func TestUnderJJTheMergeJoinsTheCommitTheStepRead(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.addRouteOn("branch-a", base, "a")
	repo.moveMain()
	found := repo.jjOn("branch-a")
	here, there, err := found.sidesOf("main@origin")
	if err != nil {
		t.Fatal(err)
	}
	// @ moves between the read and the merge.
	if output, err := repo.run("jj", "new", "-m", "@ moved after the read"); err != nil {
		t.Fatalf("jj new: %v: %s", err, output)
	}
	if err := found.startMerge("main@origin", here, there); err != nil {
		t.Fatalf("startMerge: %v", err)
	}
	if parents := repo.jjParents(); !slices.Equal(parents, []string{here, there}) {
		t.Fatalf("the merge joins %v, want the commit the step read and main@origin, %v", parents, []string{here, there})
	}
}

// A failure after the merge is made names the commands that return the tree to the branch, and
// running them does, leaving no file of the step's behind, ignored or not. The failure is a local
// exclude naming the route file the step writes, so its `git add` fails: nothing the step reads
// from the commits before the merge can foresee it, and the file it leaves is one git ignores.
func TestAFailureAfterTheMergeNamesHowToReturnTheTree(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	head := repo.addRouteOn("branch-a", base, "a")
	repo.moveMain()
	repo.git("checkout", "-q", "branch-a")
	file, _ := routeFileName("GET", "/api/v1/adopt-test-a")
	exclude := filepath.Join(repo.root, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte(apiDir+"/"+file+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := repo.adoptMain()
	if err == nil {
		t.Fatal("the step staged a route file a local exclude names")
	}
	if _, statErr := os.Stat(filepath.Join(repo.root, ".git", "MERGE_HEAD")); statErr != nil {
		t.Fatalf("the failure came before the merge, so this row does not test a failure after it: %v", err)
	}
	if !strings.Contains(err.Error(), "partly written") {
		t.Fatalf("a failure among the writes does not say the route layer is partly written: %v", err)
	}
	repo.runNamed(err.Error(), "git")
	if _, statErr := os.Stat(filepath.Join(repo.root, ".git", "MERGE_HEAD")); !os.IsNotExist(statErr) {
		t.Fatal("the failure's commands left the merge in progress")
	}
	if now := strings.TrimSpace(repo.git("rev-parse", "HEAD")); now != head {
		t.Fatalf("HEAD moved from %s to %s", head, now)
	}
	if left := repo.git("status", "--porcelain", "--ignored"); strings.TrimSpace(left) != "" {
		t.Fatalf("the failure's commands left the tree holding files, ignored ones included:\n%s", left)
	}
}

// A route file the merge added that the step wrote over and had not added yet makes `git merge
// --abort` refuse ("not uptodate. Cannot merge"), so the way back after a failure among the
// writes cannot be that command: this is the state, made by hand, and the commands the step's
// failure names for it, run as written.
func TestTheWayBackHoldsForAWriteNotYetAdded(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	const limits = "The bounds a write is held to"
	repo.editOn("branch-edits", base, func(table, shapes string) (string, string) {
		return strings.Replace(table, limits, "The branch's bounds a write is held to", 1), shapes
	})
	head := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.moveMain()
	repo.git("checkout", "-q", "branch-edits")
	found, err := findRepo(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	_, there, err := found.sidesOf("main")
	if err != nil {
		t.Fatal(err)
	}
	if err := found.startMerge("main", head, there); err != nil {
		t.Fatalf("startMerge: %v", err)
	}
	file, _ := routeFileName("GET", "/api/v1/limits")
	repo.write(file, repo.read(file)+"\n// the step's bytes, not yet added\n")
	if output, err := repo.run("git", "merge", "--abort"); err == nil {
		t.Fatalf("the control failed: `git merge --abort` ended this merge, so the row proves nothing: %s", output)
	}
	repo.runNamed(found.leaveTheMerge(head, []string{file}), "git")
	if _, statErr := os.Stat(filepath.Join(repo.root, ".git", "MERGE_HEAD")); !os.IsNotExist(statErr) {
		t.Fatal("the way back left the merge in progress")
	}
	if left := repo.git("status", "--porcelain", "--ignored"); strings.TrimSpace(left) != "" {
		t.Fatalf("the way back left the tree holding files:\n%s", left)
	}
}

// The report's reads come after the route layer is written and staged whole, so a failure of one
// of them leaves a complete merge, and its error names no way back: the advice to reset the tree
// and run the step again would throw a finished merge away. The failure is a link in package api
// that points at itself, which the report's read of package api's files cannot open and which no
// read before the merge touches.
func TestAFailedReportReadAfterACompleteWriteNamesNoWayBack(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.addRouteOn("branch-a", base, "a")
	if err := os.Symlink("loop.go", repo.path("loop.go")); err != nil {
		t.Fatal(err)
	}
	repo.commit("a link in package api that points at itself")
	repo.moveMain()
	repo.git("checkout", "-q", "branch-a")
	_, err := repo.adoptMain()
	if err == nil || !strings.Contains(err.Error(), "loop.go") {
		t.Fatalf("the report's read of loop.go did not fail: %v", err)
	}
	if strings.Contains(err.Error(), "partly written") || strings.Contains(err.Error(), "reset") || strings.Contains(err.Error(), "merge --abort") {
		t.Fatalf("a failure after the whole write names a way back that would throw the merge away: %v", err)
	}
	file, _ := routeFileName("GET", "/api/v1/adopt-test-a")
	if staged := repo.git("diff", "--cached", "--name-only", "--", filepath.Join(apiDir, file)); strings.TrimSpace(staged) == "" {
		t.Fatalf("%s is not staged, so the write was not whole", file)
	}
}

// Under jj, as under git, a revision the branch holds already makes no merge: jj would make a
// merge commit with a redundant parent, and the step would write into it. The branch holds the
// route files and main@origin is its ancestor in the old layout, so every layout check passes.
func TestUnderJJAnAncestorRevisionMakesNoMerge(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.moveMain()
	repo.git("checkout", "-q", "-b", "branch-moved", "main")
	repo.git("branch", "-f", "main", base)
	found := repo.jjOn("branch-moved")
	_, err := adopt(found, "main@origin")
	if err == nil || !strings.Contains(err.Error(), "nothing is merged") {
		t.Fatalf("the step under jj answered %v, want a refusal saying nothing is merged", err)
	}
	if parents := repo.jjParents(); len(parents) != 1 {
		t.Fatalf("@ has parents %v after the refusal, want the one it began on", parents)
	}
	if empty, err := repo.run("jj", "log", "--no-graph", "-r", "@", "-T", "empty"); err != nil || strings.TrimSpace(empty) != "true" {
		t.Fatalf("@ holds changes after the refusal (%v): empty=%q", err, empty)
	}
}
