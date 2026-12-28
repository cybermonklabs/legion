package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

const (
	oldTableFixture  = "testdata/old_routes_table.go.txt"
	oldShapesFixture = "testdata/old_routes_shapes.go.txt"
)

const goingPathsFile = "package api\n\nconst goingCataloguePath = \"/api/v1/going/catalogue\"\n"

func addedRoute(name string) (row, shape string) {
	return "\t\t{http.MethodGet, \"/api/v1/adopt-test-" + name + "\", authAny, \"Route " + name + ".\", s.getAdoptTest" + strings.ToUpper(name) + "},\n",
		"\t\"GET /api/v1/adopt-test-" + name + "\": {Status: http.StatusOK, Response: routeIndex{}},\n"
}

type scratchRepo struct {
	t    *testing.T
	root string
}

func TestMain(m *testing.M) {
	for name, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.invalid",
		"JJ_CONFIG": "/dev/null", "JJ_USER": "t", "JJ_EMAIL": "t@example.invalid",
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	os.Exit(testwait.Run(m))
}

func newScratchRepo(t *testing.T) *scratchRepo {
	t.Helper()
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

func (r *scratchRepo) git(args ...string) string {
	r.t.Helper()
	output, err := r.run("git", args...)
	if err != nil {
		r.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return output
}

func (r *scratchRepo) run(name string, args ...string) (string, error) {
	return runIn(r.root, name, args...)
}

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

func (r *scratchRepo) moveTheRead() string {
	r.t.Helper()
	r.write(tableFile, fixture(r.t, "testdata/main_routes_table.go.txt"))
	r.write(shapesFile, fixture(r.t, "testdata/main_routes_shapes.go.txt"))
	r.write(readClassesFile, fixture(r.t, "testdata/old_read_classes.go.txt"))
	return r.commit("the read moves into read_classes.go")
}

const (
	branchReadEntry  = "\t\"GET /api/v1/adopt-test-a\": {Writes: readWritesState, WriteNote: \"The branch's route writes its own row.\"},\n"
	branchReadHelper = "\n// branchReadHelper is the branch's own, beside the map.\nfunc branchReadHelper() string { return \"the branch's read helper\" }\n"
)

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

func TestTheAdoptStepCarriesARouteAcrossTheMoveAndTwoAddedRoutesMerge(t *testing.T) {
	t.Parallel()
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

func TestTheAdoptStepCarriesAnUnrelatedOldLayoutChange(t *testing.T) {
	t.Parallel()
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	files := repo.moveMain()
	repo.git("checkout", "-q", "-b", "branch-unrelated", base)
	const unrelated = "package api\n\nconst unrelatedBranchValue = 1\n"
	repo.write("unrelated.go", unrelated)
	repo.commit("an unrelated old-layout branch change")

	report, _ := repo.adoptBranch("branch-unrelated")
	if len(report.written) != 0 || report.left() {
		var out bytes.Buffer
		report.print(&out)
		t.Fatalf("adopting an unrelated change wrote routes or left work for the person:\n%s", out.String())
	}
	if got := repo.read("unrelated.go"); got != unrelated {
		t.Fatalf("the adopted branch lost its unrelated change: %q", got)
	}
	for name, content := range files {
		if got := repo.read(name); got != string(content) {
			t.Errorf("the unrelated branch changed main's route %s:\n%s", name, got)
		}
	}
}

func (r *scratchRepo) editOn(branch, base string, edit func(table, shapes string) (string, string)) {
	r.t.Helper()
	r.git("checkout", "-q", "-b", branch, base)
	table, shapes := edit(r.read(tableFile), r.read(shapesFile))
	r.write(tableFile, table)
	r.write(shapesFile, shapes)
	r.commit("edit " + branch)
}

func (r *scratchRepo) adoptMain() (*adoptReport, error) {
	r.t.Helper()
	found, err := findRepo(r.root)
	if err != nil {
		r.t.Fatal(err)
	}
	return adopt(found, "main")
}

func cutLine(t *testing.T, text, marker string) string {
	t.Helper()
	at := strings.Index(text, marker)
	if at < 0 {
		t.Fatalf("no line holds %q", marker)
	}
	start := strings.LastIndex(text[:at], "\n") + 1
	return text[:start] + text[at+strings.Index(text[at:], "\n")+1:]
}

func TestTheAdoptStepRemovesARouteTheBranchRemoved(t *testing.T) {
	t.Parallel()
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

func TestTheReportNamesTheRevisionThatAddedARouteWhenTheBranchHoldsTheRouteFiles(t *testing.T) {
	t.Parallel()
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

func TestASecondRunIsRefusedBecauseTheStepOwnsTheMerge(t *testing.T) {
	t.Parallel()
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
	staged := repo.git("ls-files", "-u", "--", filepath.Join(apiDir, file))
	if strings.Count(staged, "\n") != 3 {
		t.Fatalf("git's index holds %q for %s, want its three stages", staged, file)
	}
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

func TestARouteTheStepLeavesAloneIsNotPendingForEver(t *testing.T) {
	t.Parallel()
	limitsFile, _ := routeFileName("GET", "/api/v1/limits")
	const limits = "The bounds a write is held to"
	addedFile, _ := routeFileName("GET", "/api/v1/adopt-test-same")

	t.Run("main removed the route the branch changes", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
		repo := newScratchRepo(t)
		base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
		head := repo.addRouteOn("branch-a", base, "same")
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
		t.Parallel()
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

func TestASecondRunIsRefusedAfterAConflictIsResolvedByHand(t *testing.T) {
	t.Parallel()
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

func TestTheStepRefusesATreeItDidNotStart(t *testing.T) {
	t.Parallel()
	t.Run("a merge is in progress", func(t *testing.T) {
		t.Parallel()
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
		repo.runNamed(err.Error(), "git")
		if _, err := repo.adoptMain(); err != nil {
			t.Fatalf("adopt after the refusal's own commands: %v", err)
		}
	})

	t.Run("the tree holds a change", func(t *testing.T) {
		t.Parallel()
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
		repo.runNamed(err.Error(), "git")
		if _, err := repo.adoptMain(); err != nil {
			t.Fatalf("adopt after the refusal's own commands: %v", err)
		}
	})

	t.Run("@ holds a change under jj", func(t *testing.T) {
		t.Parallel()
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
		if !strings.Contains(err.Error(), "jj -R "+shellQuoted(repo.root)+" new") {
			t.Fatalf("the refusal names no jj command that acts on the adopted workspace: %v", err)
		}
		if output, err := repo.run("jj", "describe", "-m", "a change of the person's own"); err != nil {
			t.Fatalf("jj describe: %v: %s", err, output)
		}
		repo.runNamed(err.Error(), "jj")
		if _, err := adopt(found, "main@origin"); err != nil {
			t.Fatalf("adopt after the refusal's own commands: %v", err)
		}
	})
}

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

func TestAStatementInTheHooksBlockIsSharedCode(t *testing.T) {
	t.Parallel()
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

func TestTheAdoptStepResolvesAJJMerge(t *testing.T) {
	t.Parallel()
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

const readClassesPath = apiDir + "/" + readClassesFile

type readClassesRun struct {
	t      *testing.T
	repo   *scratchRepo
	report *adoptReport
	out    string
}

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

func (run *readClassesRun) tookItWhole() {
	run.t.Helper()
	if got, want := run.repo.read(readClassesFile), run.repo.git("show", "main:"+readClassesPath); got != want {
		run.t.Fatalf("%s holds\n%s\nwant main's, taken whole:\n%s", readClassesPath, got, want)
	}
	if took := tookLine(run.out); !strings.Contains(took, readClassesPath) || !strings.Contains(took, run.report.newSide) {
		run.t.Fatalf("the report's line of what it took is %q, want it to name %s, taken from %s:\n%s", took, readClassesPath, run.report.newSide, run.out)
	}
}

func (run *readClassesRun) tookItNot() {
	run.t.Helper()
	if strings.Contains(tookLine(run.out), readClassesPath) {
		run.t.Fatalf("the report names %s among what it took from %s:\n%s", readClassesPath, run.report.newSide, run.out)
	}
}

func (run *readClassesRun) carriesTheHelperAlone() string {
	run.t.Helper()
	carry := run.report.carry
	if len(carry) != 1 || !strings.Contains(carry[0], readClassesPath) || !strings.Contains(carry[0], "branchReadHelper") {
		run.t.Fatalf("the report carries %q, want the branch's helper in %s alone:\n%s", carry, readClassesPath, run.out)
	}
	return carry[0]
}

func TestReadClassesIsTakenWholeFromTheNewSide(t *testing.T) {
	t.Parallel()
	for _, vcs := range []string{"git", "jj"} {
		t.Run(vcs, func(t *testing.T) {
			t.Parallel()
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
			if vcs == "git" {
				if unstaged := repo.git("diff", "--name-only", "--", readClassesPath); unstaged != "" {
					t.Fatalf("%s is written and not staged", unstaged)
				}
			}
		})
	}
}

func tookLine(report string) string {
	for line := range strings.Lines(report) {
		if strings.HasPrefix(line, "  took ") {
			return line
		}
	}
	return ""
}

func TestReadClassesWhereASideHoldsNone(t *testing.T) {
	t.Parallel()
	t.Run("the branch was made before #4557", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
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
		t.Parallel()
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

func TestReadClassesTheMergeBaseLacksIsCarriedFromNothing(t *testing.T) {
	t.Parallel()
	for _, vcs := range []string{"git", "jj"} {
		t.Run(vcs, func(t *testing.T) {
			t.Parallel()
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

func TestTheSplitterIsDeterministic(t *testing.T) {
	t.Parallel()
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

func TestTheSplitOfACommitTheCheckoutDoesNotHoldSaysTheCommitIsMissing(t *testing.T) {
	t.Parallel()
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

func TestTheCommandsRefuseBearerRoutesBeforeWriting(t *testing.T) {
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.moveMain()
	repo.git("checkout", "-q", "-b", "branch-bearer", base)
	table := repo.read(tableFile)
	const pattern = "/api/v1/adopt-test-unknownbearer"
	row, shape := addedRoute("unknownbearer")
	row = strings.Replace(row, "http.MethodGet", "http.MethodPost", 1)
	row = strings.Replace(row, "authAny", "authBearer", 1)
	shape = strings.Replace(shape, `"GET `, `"POST `, 1)
	const beside = "{http.MethodGet, \"/api/v1/limits\""
	at := strings.Index(table, beside)
	if at < 0 {
		t.Fatal("the fixture holds no GET /api/v1/limits row")
	}
	at += strings.Index(table[at:], "\n") + 1
	repo.write(tableFile, table[:at]+row+table[at:])
	shapes := repo.read(shapesFile)
	const shapeBeside = "\t\"GET /api/v1/limits\":"
	at = strings.Index(shapes, shapeBeside)
	if at < 0 {
		t.Fatal("the fixture holds no GET /api/v1/limits shape")
	}
	at += strings.Index(shapes[at:], "\n") + 1
	repo.write(shapesFile, shapes[:at]+shape+shapes[at:])
	head := repo.commit("the branch adds an ambiguous bearer route")
	found, err := findRepo(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"split", "adopt"} {
		t.Run(command, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "routes")
			var stdout, stderr bytes.Buffer
			var code int
			if command == "split" {
				code = runSplit(found, []string{"-rev", head, "-out", out}, &stdout, &stderr)
			} else {
				t.Chdir(repo.root)
				code = run([]string{"-C", repo.root, "main"}, &stdout, &stderr)
			}
			if code != 1 || stdout.Len() != 0 {
				t.Fatalf("%s exited %d with stdout %q and stderr %q, want refusal without output", command, code, stdout.String(), stderr.String())
			}
			for _, want := range []string{
				"POST " + pattern,
				"authBearer",
				"route-specific Refusal for callerBearer",
				"Convert this route manually",
			} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("%s refusal %q does not say %q", command, stderr.String(), want)
				}
			}
			if command == "split" {
				if _, err := os.Stat(out); !os.IsNotExist(err) {
					t.Fatalf("the refused split created its output directory: %v", err)
				}
			}
			if _, err := os.Stat(filepath.Join(repo.root, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
				t.Fatal("the refused command started a merge")
			}
			if now := strings.TrimSpace(repo.git("rev-parse", "HEAD")); now != head {
				t.Fatalf("the refused command moved HEAD from %s to %s", head, now)
			}
			if dirty := repo.git("status", "--porcelain"); strings.TrimSpace(dirty) != "" {
				t.Fatalf("the refused command changed the tree:\n%s", dirty)
			}
		})
	}
}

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
	const listed = "/api/v1/projects/{key}/architecture"
	if got := read(t, before, listed); !strings.Contains(got, "Read:") || !strings.Contains(got, "readWritesNothing") {
		t.Errorf("the pre-#4557 layout wrote %s without a read class:\n%s", listed, got)
	}
	if got := read(t, after, listed); !strings.Contains(got, "Read:") || !strings.Contains(got, "readWritesNothing") {
		t.Errorf("the post-#4557 layout wrote %s without a read class:\n%s", listed, got)
	}
	const writes = "/api/v1/delivery/timeline"
	got := read(t, after, writes)
	if !strings.Contains(got, "readWritesState") || !strings.Contains(got, "WriteNote") {
		t.Errorf("the post-#4557 layout wrote %s without its write class and note:\n%s", writes, got)
	}
	neither := oneFileTree{
		tableFile:  strings.Replace(fixture(t, "testdata/main_routes_table.go.txt"), "var routeScopes = map[string]routeScopeSet{", "var readScopeRoutes = []string{}\n\nvar routeScopes = map[string]routeScopeSet{", 1),
		shapesFile: fixture(t, "testdata/main_routes_shapes.go.txt"), "going_paths.go": goingPathsFile,
	}
	if _, err := splitOldLayout(neither); err != nil {
		t.Fatalf("a tree whose read is an empty list is no refusal, and this one answered: %v", err)
	}
}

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
	for name, content := range split(t, table) {
		if strings.Contains(string(content), "ApproveOnly") {
			t.Errorf("%s states ApproveOnly though the table holds no approve list:\n%s", name, content)
		}
	}
}

func TestTheSplitterWritesTheCallerRuleOfEachRow(t *testing.T) {
	t.Parallel()
	frozen := func(table string) oneFileTree {
		return oneFileTree{tableFile: table, shapesFile: fixture(t, oldShapesFixture), "going_paths.go": goingPathsFile}
	}
	table := fixture(t, oldTableFixture)
	const rows = "rows := []routeRow{\n"
	planted := strings.Replace(table, rows, rows+"\t\t{http.MethodPost, \"/api/v1/me/heartbeat\", authAny, \"Record a heartbeat.\", s.postHeartbeat},\n", 1)
	if planted == table {
		t.Fatal("the frozen table holds no route rows to plant the heartbeat in")
	}
	const writes = "var writeClasses = map[string]writeScope{\n"
	withSession := strings.Replace(planted, writes, writes+"\t\"POST /api/v1/me/heartbeat\": scopeSession,\n", 1)
	if withSession == planted {
		t.Fatal("the frozen table holds no writeClasses map")
	}
	files, err := splitOldLayout(frozen(withSession))
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]apicode.Code{
		"HandoffForbidden": apicode.HandoffForbidden,
		"AcceptForbidden":  apicode.AcceptForbidden,
		"ReplyForbidden":   apicode.ReplyForbidden,
	}
	kinds := map[string]string{}
	refusals := map[string]apicode.Code{}
	counts := map[string]int{}
	for name, content := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, content, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		imports := map[string]string{}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			imported := path.Base(importPath)
			if spec.Name != nil {
				imported = spec.Name.Name
			}
			imports[imported] = importPath
		}
		used := map[string]bool{}
		var caller ast.Expr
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
						caller = pair.Value
					}
				}
			}
			return true
		})
		literal, ok := caller.(*ast.CompositeLit)
		if !ok {
			t.Errorf("%s states no caller rule literal:\n%s", name, content)
			continue
		}
		if ident, ok := literal.Type.(*ast.Ident); !ok || ident.Name != "callerRule" {
			t.Errorf("%s states a Caller of type %s, want callerRule", name, text(literal.Type))
			continue
		}
		for _, element := range literal.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				t.Errorf("%s states a caller rule field without its name: %s", name, text(element))
				continue
			}
			switch key := text(pair.Key); key {
			case "Kind":
				kind, ok := pair.Value.(*ast.Ident)
				if !ok {
					t.Errorf("%s states a caller kind that is no identifier: %s", name, text(pair.Value))
					continue
				}
				kinds[name] = kind.Name
				counts[kind.Name]++
			case "Refusal":
				selector, ok := pair.Value.(*ast.SelectorExpr)
				if !ok {
					t.Errorf("%s states a refusal that is no error code: %s", name, text(pair.Value))
					continue
				}
				qualifier, ok := selector.X.(*ast.Ident)
				if !ok || imports[qualifier.Name] != "github.com/sjawhar/envoy/internal/dispatch/api/apicode" {
					t.Errorf("%s states a refusal outside apicode: %s", name, text(pair.Value))
					continue
				}
				code, known := codes[selector.Sel.Name]
				if !known {
					t.Errorf("%s states an unknown bearer refusal: %s", name, text(pair.Value))
					continue
				}
				refusals[name] = code
			default:
				t.Errorf("%s states an unexpected caller rule field %s", name, key)
			}
		}
		for imported, importPath := range imports {
			if !used[imported] {
				t.Errorf("%s imports %s and names nothing of it, so it does not compile:\n%s", name, importPath, content)
			}
		}
		if kinds[name] == "callerBearer" {
			code := refusals[name]
			if code.IsZero() || !code.InV1() || code.V1Status() != http.StatusForbidden {
				t.Errorf("%s states a bearer refusal %v, want a nonzero v1 403 code", name, code)
			}
		} else if code := refusals[name]; !code.IsZero() {
			t.Errorf("%s states %s with its own refusal %v, which only callerBearer may name", name, kinds[name], code)
		}
	}
	want := map[string]int{"callerNone": 2, "callerSignedIn": 159, "callerOwnSession": 1, "callerBearer": 4, "callerPerson": 45, "callerPersonApprove": 12}
	for kind, count := range want {
		if counts[kind] != count {
			t.Errorf("%d routes state %s, want %d (all counts: %v)", counts[kind], kind, count, counts)
		}
	}
	for _, route := range []struct{ method, pattern, kind, refusal string }{
		{"GET", "/api/v1", "callerNone", ""},
		{"POST", "/api/v1/issues/{key}/handoffs/{phase}", "callerBearer", "HANDOFF_FORBIDDEN"},
		{"POST", "/api/v1/messages/{id}/deliveries/{attempt}/accept", "callerBearer", "ACCEPT_FORBIDDEN"},
		{"POST", "/api/v1/messages/{id}/reply", "callerBearer", "REPLY_FORBIDDEN"},
		{"POST", "/api/v1/comments/{id}/reply", "callerBearer", "REPLY_FORBIDDEN"},
		{"GET", "/api/v1/limits", "callerSignedIn", ""},
		{"POST", "/api/v1/me/heartbeat", "callerSignedIn", ""},
		{"POST", "/api/v1/agents/{session_id}/artifacts", "callerOwnSession", ""},
		{"GET", "/api/v1/users", "callerPerson", ""},
		{"POST", "/api/v1/artifacts/{id}/reviews", "callerPersonApprove", ""},
	} {
		name, err := routeFileName(route.method, route.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if kinds[name] != route.kind {
			t.Errorf("%s %s states %q, want %s", route.method, route.pattern, kinds[name], route.kind)
		}
		if code := refusals[name]; code.V1Name() != route.refusal {
			t.Errorf("%s %s refuses with %v, want %q", route.method, route.pattern, code, route.refusal)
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
	for _, row := range []struct{ why, auth, scopes, want string }{
		{"a bearer row without a refusal", "authBearer", "",
			"GET /api/v1/limits: authBearer does not identify the route-specific Refusal for callerBearer"},
		{"a bearer row with scopes", "authBearer", "{model.ScopePerson}",
			"GET /api/v1/limits: its auth is authBearer and routeScopes names the scopes {model.ScopePerson} for it, and no caller rule states both"},
		{"a public row with scopes", "authPublic", "{model.ScopePerson}",
			"GET /api/v1/limits: its auth is authPublic and routeScopes names the scopes {model.ScopePerson} for it, and no caller rule states both"},
		{"approve without person", "authAny", "{model.ScopeApprove}",
			"GET /api/v1/limits: routeScopes names the scopes {model.ScopeApprove}"},
		{"a scope no caller rule states", "authAny", "{model.ScopePerson, model.ScopeP0}",
			"GET /api/v1/limits: routeScopes names model.ScopeP0"},
		{"an auth this reader does not know", `routeAuth("any")`, "",
			`GET /api/v1/limits: its auth is routeAuth("any")`},
	} {
		t.Run(row.why, func(t *testing.T) {
			const route = `"/api/v1/limits", authAny,`
			if !strings.Contains(table, route) {
				t.Fatalf("the frozen table holds no %q to plant the row in", route)
			}
			planted := strings.Replace(table, route, `"/api/v1/limits", `+row.auth+",", 1)
			if row.scopes != "" {
				withScopes := strings.Replace(planted, scopes, scopes+"\t\"GET /api/v1/limits\": "+row.scopes+",\n", 1)
				if withScopes == planted {
					t.Fatal("the frozen table holds no routeScopes map")
				}
				planted = withScopes
			}
			_, err := splitOldLayout(frozen(planted))
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the split answered %v, want a refusal saying %q", err, row.want)
			}
		})
	}
}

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

func (r *scratchRepo) mainMovesOn(branch string) {
	r.t.Helper()
	r.git("checkout", "-q", "main")
	r.write("main_moves_on.go", "package api\n\n// A commit of main's past the merge base.\n")
	r.commit("main moves on")
	r.git("checkout", "-q", branch)
}

func TestTheStepRefusesBeforeItMerges(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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

func TestAMergeGitCannotReadBackNamesCommandsOnTheAdoptedTree(t *testing.T) {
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

func (r *scratchRepo) jjOn(branch string) gitRepo {
	r.t.Helper()
	if _, err := exec.LookPath("jj"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			r.t.Fatal("jj is not installed: run //packages/envoy/cmd/dispatch-route-adopt:dispatch-route-adopt_test with Bazel to use the pinned jj")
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

func (r *scratchRepo) jjParents() []string {
	r.t.Helper()
	output, err := r.run("jj", "log", "--no-graph", "-r", "@", "-T", `parents.map(|c| c.commit_id()).join(" ")`)
	if err != nil {
		r.t.Fatalf("jj log: %v: %s", err, output)
	}
	return strings.Fields(output)
}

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
	t.Chdir(repo.root)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-C", repo.root}, &stdout, &stderr); code != 0 {
		t.Fatalf("the step with no revision exited %d under jj:\n%s%s", code, stdout.String(), stderr.String())
	}
	if parents := repo.jjParents(); len(parents) != 2 || parents[1] != want {
		t.Fatalf("@ has parents %v, want its branch and origin's main %s, not tag %s", parents, want, base)
	}
}

func TestUnderJJTheRefusalReturnsToTheBranchSide(t *testing.T) {
	t.Parallel()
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

func TestUnderJJTheMergeJoinsTheCommitTheStepRead(t *testing.T) {
	t.Parallel()
	repo := newScratchRepo(t)
	base := strings.TrimSpace(repo.git("rev-parse", "HEAD"))
	repo.addRouteOn("branch-a", base, "a")
	repo.moveMain()
	found := repo.jjOn("branch-a")
	here, there, err := found.sidesOf("main@origin")
	if err != nil {
		t.Fatal(err)
	}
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

func TestAFailureAfterTheMergeNamesHowToReturnTheTree(t *testing.T) {
	t.Parallel()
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

func TestTheWayBackHoldsForAWriteNotYetAdded(t *testing.T) {
	t.Parallel()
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

func TestAFailedReportReadAfterACompleteWriteNamesNoWayBack(t *testing.T) {
	t.Parallel()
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

func TestUnderJJAnAncestorRevisionMakesNoMerge(t *testing.T) {
	t.Parallel()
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
