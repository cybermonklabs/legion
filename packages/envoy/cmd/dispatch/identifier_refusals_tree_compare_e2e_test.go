//go:build e2e

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// identifierTreeFiles is one test's dump files on one side, by their path.
type identifierTreeFiles struct{ tables, requests string }

// readIdentifierTreeDumpDir is each test's files under root, by the test's name: its path under
// root without the suffix.
func readIdentifierTreeDumpDir(root string) (map[string]identifierTreeFiles, error) {
	out := map[string]identifierTreeFiles{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if name, ok := strings.CutSuffix(rel, ".tables.json"); ok {
			files := out[name]
			files.tables = path
			out[name] = files
		} else if name, ok := strings.CutSuffix(rel, ".requests.json"); ok {
			files := out[name]
			files.requests = path
			out[name] = files
		}
		return nil
	})
	return out, err
}

// readIdentifierTreeSide reads one side's files; a test that opened no database wrote no tables
// file, and its side has no dump and so no run window.
func readIdentifierTreeSide(role string, files identifierTreeFiles) (identifierTreeSide, error) {
	side := identifierTreeSide{Role: role}
	if files.tables != "" {
		raw, err := os.ReadFile(files.tables)
		if err != nil {
			return side, err
		}
		if err := json.Unmarshal(raw, &side.Dump); err != nil {
			return side, fmt.Errorf("%s: %w", files.tables, err)
		}
	}
	if files.requests != "" {
		raw, err := os.ReadFile(files.requests)
		if err != nil {
			return side, err
		}
		if err := json.Unmarshal(raw, &side.Requests); err != nil {
			return side, fmt.Errorf("%s: %w", files.requests, err)
		}
		if side.Requests == nil {
			side.Requests = []githubtest.Exchange{}
		}
	}
	return side, nil
}

// The owner tests' dumps of B's run, and of the other side's: H's, or a rehearsal tree's, which
// is judged by the rehearsal's own rule and also reads the rehearsal's history. Each run wrote its
// dumps under the directory its variable names: IDENTIFIER_TREE_DUMP_DIR of each test package's
// run, one subdirectory per package.
const (
	identifierTreeDumpBEnv            = "IDENTIFIER_TREE_DUMP_B"
	identifierTreeDumpHEnv            = "IDENTIFIER_TREE_DUMP_H"
	identifierTreeDumpRehearsalEnv    = "IDENTIFIER_TREE_DUMP_REHEARSAL"
	identifierTreeRehearsalHistoryEnv = "IDENTIFIER_TREE_REHEARSAL_HISTORY"
)

// readIdentifierTreeDumps reads B's dumps and the other side's, and names that side: "H", or
// "rehearsal".
func readIdentifierTreeDumps(t *testing.T) ([2]map[string]identifierTreeFiles, string) {
	t.Helper()
	b, h, rehearsal := os.Getenv(identifierTreeDumpBEnv), os.Getenv(identifierTreeDumpHEnv), os.Getenv(identifierTreeDumpRehearsalEnv)
	other, role := h, "H"
	switch {
	case h != "" && rehearsal != "":
		t.Fatalf("%s and %s are both set: the dumps of one tree are judged against B's at a time", identifierTreeDumpHEnv, identifierTreeDumpRehearsalEnv)
	case rehearsal != "":
		other, role = rehearsal, "rehearsal"
	case b == "" && h == "":
		t.Fatalf("%s and %s name no owner tree dumps", identifierTreeDumpBEnv, identifierTreeDumpHEnv)
	}
	var dumps [2]map[string]identifierTreeFiles
	for i, dir := range []string{b, other} {
		if dir == "" {
			t.Fatalf("%s names no dumps beside the %s side's", identifierTreeDumpBEnv, role)
		}
		read, err := readIdentifierTreeDumpDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		if len(read) == 0 {
			t.Fatalf("%s holds no dump", dir)
		}
		dumps[i] = read
	}
	return dumps, role
}

// Each owner tree test's database and stand-in exchanges on H are B's but where H stores GitHub's
// text with each lone CR a line feed, and each comparator control fails on those dumps (controls).
// A rehearsal tree's are judged by the rehearsal's rule instead (judgeIdentifierTreeRehearsalDumps).
func TestIdentifierTreeDumpsCompareBToH(t *testing.T) {
	t.Parallel()
	dumps, role := readIdentifierTreeDumps(t)
	names := sortedMapKeys(dumps[0], dumps[1])
	pair := func(name string) ([2]identifierTreeSide, error) { return identifierTreePair(name, dumps, role) }
	if role == "rehearsal" {
		judgeIdentifierTreeRehearsalDumps(t, names, pair)
		return
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sides, err := pair(name)
			if err != nil {
				t.Fatal(err)
			}
			res := compareIdentifierTreeDumps(sides[0], sides[1], identifierTreeOwnerConfig(name, sides[0], sides[1]))
			res.Bindings = append(res.Bindings, wtobWB43Records(slices.Collect(maps.Keys(sides[0].Dump.Tables)))...)
			kinds := map[string]int{}
			for _, binding := range res.Bindings {
				kinds[binding.Kind]++
			}
			t.Logf("tree-compare %s equal=%t bindings=%v differences=%d", name, res.Equal, kinds, len(res.Differences))
			for _, binding := range res.Bindings {
				if binding.Kind == "taken-out" || binding.Kind == "w-absence" || strings.HasPrefix(binding.Kind, "r4-") {
					t.Logf("tree-compare %s %s %s: %s", name, binding.Kind, binding.Path, binding.Source)
				}
			}
			if !res.Equal {
				t.Errorf("B and H differ beyond R4:\n  %s", strings.Join(res.Differences, "\n  "))
			}
		})
	}
	t.Run("controls", func(t *testing.T) {
		t.Parallel()
		runIdentifierTreeControls(t, names, pair)
	})
}

// judgeIdentifierTreeRehearsalDumps judges each dump of the rehearsal tree against B's by the
// rehearsal's rule (judgeIdentifierTreeRehearsal), with the commits of the rehearsal's history
// that change its pinned test's path, and runs the rehearsal judge's controls on those dumps. A
// dump no pinned test owns is a failure.
func judgeIdentifierTreeRehearsalDumps(t *testing.T, names []string, pair func(name string) ([2]identifierTreeSide, error)) {
	t.Helper()
	list, err := readIdentifierTreeList(identifierTreeListPath)
	if err != nil {
		t.Fatal(err)
	}
	file := os.Getenv(identifierTreeRehearsalHistoryEnv)
	if file == "" {
		t.Fatalf("%s names no history beside the rehearsal's dumps", identifierTreeRehearsalHistoryEnv)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var history identifierTreeHistory
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if history.BCommit == "" || history.ImageCommit == "" {
		t.Fatalf("%s names no B commit or no image commit", file)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test, ok := list.owner(name)
			if !ok {
				t.Fatalf("no pinned owner tree test of %s owns the dump %s", identifierTreeListPath, name)
			}
			sides, err := pair(name)
			if err != nil {
				t.Fatal(err)
			}
			v := judgeIdentifierTreeRehearsal(name, sides[0], sides[1], identifierTreePathChanges(test, history), false)
			on := "B's own path, which no commit after H changes"
			if len(v.Changes) > 0 {
				on = "a path that " + strings.Join(v.Changes, ", ") + " of the history change"
			}
			t.Logf("tree-rehearsal %s (%s) on %s: kept=%d unexplained=%d recorded=%d", name, test.Case, on, len(v.Kept), len(v.Unexplained), len(v.Recorded))
			for _, d := range v.Recorded {
				t.Logf("tree-rehearsal %s recorded with %s: %s", name, strings.Join(v.Changes, ", "), d)
			}
			for _, k := range v.Kept {
				t.Errorf("%s", k)
			}
			if len(v.Unexplained) > 0 {
				t.Errorf("the rehearsal differs from B where no commit after H changes the path of %s:\n  %s", test.Case, strings.Join(v.Unexplained, "\n  "))
			}
		})
	}
	t.Run("controls", func(t *testing.T) {
		t.Parallel()
		runIdentifierTreeRehearsalControls(t, names, pair)
	})
}

// identifierTreePair reads name's dumps on both sides, B's and role's; a file one side holds and
// the other lacks is an error naming it.
func identifierTreePair(name string, dumps [2]map[string]identifierTreeFiles, role string) ([2]identifierTreeSide, error) {
	var sides [2]identifierTreeSide
	var missing []string
	roles := [2]string{"B", role}
	for i, role := range roles {
		files, other := dumps[i][name], dumps[1-i][name]
		if files.tables == "" && other.tables != "" {
			missing = append(missing, fmt.Sprintf("%s holds no %s.tables.json", role, name))
		}
		if files.requests == "" && other.requests != "" {
			missing = append(missing, fmt.Sprintf("%s holds no %s.requests.json", role, name))
		}
	}
	if len(missing) > 0 {
		return sides, errors.New(strings.Join(missing, "; "))
	}
	for i, role := range roles {
		var err error
		if sides[i], err = readIdentifierTreeSide(role, dumps[i][name]); err != nil {
			return sides, err
		}
	}
	return sides, nil
}

// identifierTreeTestFiles is each top-level test function the _test.go files of dir declare, by
// its name, with the file, relative to root, that declares it.
func identifierTreeTestFiles(root, dir string) (map[string]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	declared := map[string]string{}
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return nil, err
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || len(fn.Type.Params.List) != 1 {
				continue
			}
			if star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr); ok {
				if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "T" {
					declared[fn.Name.Name] = filepath.ToSlash(rel)
				}
			}
		}
	}
	return declared, nil
}

// identifierTreeNamedCases are the lone-CR cases that Verification v18 (c-enforcement-production)
// runs as their tree tests on the tree a rehearsal image is built from: the window's head-row and
// queue reads, the code-owners read, the gate fault, the two writes of the log column, the stack
// merge with no recorded request, the outside-merge refusal's merge commit id, and the direct
// RefuseMerge retry over a reason seeded between migrations. The two reads of the window and the
// two writes of the log column are a case each, so the list says which pinned test runs each one.
var identifierTreeNamedCases = []string{
	"the window's head-row reads",
	"the window's queue read",
	"the code-owners read",
	"the gate fault",
	"the log column's write in EndStaging",
	"the log column's write in RecordLandingDeparture",
	"the stack merge with no recorded request",
	"the outside-merge refusal's merge commit id",
	"the direct RefuseMerge retry over a reason seeded between migrations",
}

// identifierTreeListProblems names each way the pinned list does not hold of the tree at root, the
// repository's root: a named case its items do not map, or map twice, an item that is no named case
// or that maps to other than one pinned test, a pinned test that runs no item, two items of one
// test that do not each say which of its subtests run them, a file it copies that the tree lacks,
// a pinned test that no test file of its package declares or that a file the list does not copy
// declares, a selector that does not pick the test alone at its top level or does not compile, and
// a path the tree holds no file of.
func identifierTreeListProblems(list identifierTreeList, root string) []string {
	var problems []string
	if len(list.Tests) == 0 {
		problems = append(problems, "the list pins no test")
	}
	for _, named := range identifierTreeNamedCases {
		if !slices.ContainsFunc(list.Items, func(i identifierTreeListItem) bool { return i.Item == named }) {
			problems = append(problems, fmt.Sprintf("Verification v18 names the case %q, which no item of the list maps", named))
		}
	}
	itemsOf := map[string][]identifierTreeListItem{}
	seenItems := map[string]bool{}
	for _, item := range list.Items {
		if seenItems[item.Item] {
			problems = append(problems, fmt.Sprintf("the case %q is mapped twice", item.Item))
		}
		seenItems[item.Item] = true
		if !slices.Contains(identifierTreeNamedCases, item.Item) {
			problems = append(problems, fmt.Sprintf("the item %q is no case Verification v18 names", item.Item))
		}
		pinned := 0
		for _, e := range list.Tests {
			if e.Package == item.Package && e.Test == item.Test {
				pinned++
			}
		}
		if pinned != 1 {
			problems = append(problems, fmt.Sprintf("the case %q maps to %s of %s, which the list pins %d times", item.Item, item.Test, item.Package, pinned))
		}
		if _, err := regexp.Compile(item.Subtests); err != nil {
			problems = append(problems, fmt.Sprintf("the subtests %q of the case %q: %v", item.Subtests, item.Item, err))
		}
		itemsOf[item.Package+" "+item.Test] = append(itemsOf[item.Package+" "+item.Test], item)
	}
	for _, e := range list.Tests {
		items := itemsOf[e.Package+" "+e.Test]
		if len(items) == 0 {
			problems = append(problems, fmt.Sprintf("the pinned test %s runs no case Verification v18 names", e.Test))
		}
		for _, item := range items {
			if len(items) > 1 && item.Subtests == "" {
				problems = append(problems, fmt.Sprintf("%s runs %d cases, and the case %q does not say which of its subtests run it", e.Test, len(items), item.Item))
			}
		}
	}
	for _, file := range list.Copied {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err != nil {
			problems = append(problems, fmt.Sprintf("the copied file %s is not in the tree", file))
		}
	}
	seen := map[string]bool{}
	for _, e := range list.Tests {
		if seen[e.Package+" "+e.Test] {
			problems = append(problems, fmt.Sprintf("%s of %s is pinned twice", e.Test, e.Package))
		}
		seen[e.Package+" "+e.Test] = true
		declared, err := identifierTreeTestFiles(root, filepath.Join(root, "packages", "envoy", filepath.FromSlash(e.Package)))
		if err != nil {
			problems = append(problems, fmt.Sprintf("read the test files of %s: %v", e.Package, err))
			continue
		}
		if file, ok := declared[e.Test]; !ok {
			problems = append(problems, fmt.Sprintf("the pinned test %s (%s) is declared in no test file of %s", e.Test, e.Case, e.Package))
		} else if !slices.Contains(list.Copied, file) {
			problems = append(problems, fmt.Sprintf("the pinned test %s is declared in %s, which the list does not copy", e.Test, file))
		}
		top, sub, _ := strings.Cut(e.Run, "/")
		if top != "^"+regexp.QuoteMeta(e.Test)+"$" {
			problems = append(problems, fmt.Sprintf("the selector %q of %s does not pick it alone at the top level", e.Run, e.Test))
		}
		for _, part := range []string{top, sub} {
			if _, err := regexp.Compile(part); err != nil {
				problems = append(problems, fmt.Sprintf("the selector %q of %s: %v", e.Run, e.Test, err))
			}
		}
		if e.Case == "" || len(e.Path) == 0 {
			problems = append(problems, fmt.Sprintf("%s names no case or no path", e.Test))
		}
		for _, p := range e.Path {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
				problems = append(problems, fmt.Sprintf("the path %s of %s is not in the tree", p, e.Test))
			}
		}
	}
	return problems
}

// Each case Verification v18 names for the rehearsal tree maps to exactly one pinned owner tree
// test, saying which subtests where a test runs two, and each pinned test is a test of this tree,
// declared in a file the step copies, with a selector that picks it alone. A list that pins a test
// the tree lacks, leaves a case unmapped, maps one to a test it does not pin, or leaves a shared
// test's subtests unsaid fails naming it.
func TestIdentifierTreeListNamesTestsOfTheTree(t *testing.T) {
	t.Parallel()
	list, err := readIdentifierTreeList(identifierTreeListPath)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..", "..", "..")
	if problems := identifierTreeListProblems(list, root); len(problems) > 0 {
		t.Fatalf("the pinned list does not hold of this tree:\n  %s", strings.Join(problems, "\n  "))
	}
	controls := []struct {
		name string
		edit func(l *identifierTreeList) string
	}{
		{"a pinned test the tree lacks", func(l *identifierTreeList) string {
			gone := &l.Tests[0]
			gone.Test += "Gone"
			gone.Run = "^" + gone.Test + "$"
			return fmt.Sprintf("the pinned test %s (%s) is declared in no test file of %s", gone.Test, gone.Case, gone.Package)
		}},
		{"a named case no item maps", func(l *identifierTreeList) string {
			gone := l.Items[len(l.Items)-1].Item
			l.Items = l.Items[:len(l.Items)-1]
			return fmt.Sprintf("Verification v18 names the case %q, which no item of the list maps", gone)
		}},
		{"a case mapped to a test the list does not pin", func(l *identifierTreeList) string {
			item := &l.Items[0]
			item.Test += "Elsewhere"
			return fmt.Sprintf("the case %q maps to %s of %s, which the list pins 0 times", item.Item, item.Test, item.Package)
		}},
		{"a test of two cases that does not say which subtests run one", func(l *identifierTreeList) string {
			item := &l.Items[0]
			item.Subtests = ""
			return fmt.Sprintf("%s runs 2 cases, and the case %q does not say which of its subtests run it", item.Test, item.Item)
		}},
	}
	for _, control := range controls {
		edited := list
		edited.Items, edited.Tests = slices.Clone(list.Items), slices.Clone(list.Tests)
		want := control.edit(&edited)
		if problems := identifierTreeListProblems(edited, root); !slices.Contains(problems, want) {
			t.Errorf("%s was not refused naming it (%q): %q", control.name, want, problems)
		}
	}
}
