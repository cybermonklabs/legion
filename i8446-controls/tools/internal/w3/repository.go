package w3

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

const DefaultHead = "3bd920b6ae84f565708dcfc68ed80822b90c9d49"
const DefaultPlannerMerge = "e36680f91d1a6125eaad1895fd01de0ef7dfadb1"

type PullRequest struct{ Number, Head, Base string }

var ClosedPRs = []PullRequest{{"5701", "940ad3a2b1fb", ""}, {"5734", "26bc6a24f5f9", ""}, {"5052", "9f9fed491c1e", ""}, {"5200", "d6289a6f2de7", ""}}

type Repository struct {
	Git       *gitobj.Repo
	blobs     map[string][]byte
	sources   map[string]*Source
	ancestors map[string]bool
	resolved  map[string]string
	touches   map[string]bool
	helpers   map[string]map[string]bool
	types     map[string]TypeIndex
	blames    map[string][]string
	diffs     map[string]string
}

func Open(dir string) (*Repository, error) {
	g, err := gitobj.Open(dir)
	if err != nil {
		return nil, err
	}
	return &Repository{Git: g, blobs: map[string][]byte{}, sources: map[string]*Source{}, ancestors: map[string]bool{}, resolved: map[string]string{}, touches: map[string]bool{}, helpers: map[string]map[string]bool{}, types: map[string]TypeIndex{}, blames: map[string][]string{}}, nil
}

func (r *Repository) Close() error { return r.Git.Close() }

var blameHeaderRE = regexp.MustCompile(`^([0-9a-f]{40}) [0-9]+ ([0-9]+)`)

// Blame returns, for each line of name at commit (index 0 is line 1), the commit that last changed
// it, as git blame finds it.
func (r *Repository) Blame(commit, name string) ([]string, error) {
	key := commit + ":" + name
	if b, ok := r.blames[key]; ok {
		return b, nil
	}
	out, err := r.Git.Git("blame", "--porcelain", commit, "--", name)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		m := blameHeaderRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		for len(lines) < n {
			lines = append(lines, "")
		}
		lines[n-1] = m[1]
	}
	r.blames[key] = lines
	return lines, nil
}

func (r *Repository) File(commit, name string) ([]byte, error) {
	key := commit + ":" + name
	if b, ok := r.blobs[key]; ok {
		return b, nil
	}
	b, err := r.Git.File(commit, name)
	if err != nil {
		return nil, err
	}
	r.blobs[key] = b
	return b, nil
}

func (r *Repository) Source(commit, name string) (*Source, error) {
	key := commit + ":" + name
	if s, ok := r.sources[key]; ok {
		return s, nil
	}
	b, err := r.File(commit, name)
	if err != nil {
		return nil, err
	}
	s, err := ParseSource(name, b, nil)
	if err != nil {
		return nil, err
	}
	r.sources[key] = s
	return s, nil
}

func (r *Repository) SHA(rev string) (string, error) {
	if sha, ok := r.resolved[rev]; ok {
		return sha, nil
	}
	s, err := r.Git.Git("rev-parse", "--verify", rev+"^{commit}")
	s = strings.TrimSpace(s)
	if err == nil {
		r.resolved[rev] = s
	}
	return s, err
}

func (r *Repository) Ancestor(a, b string) bool {
	key := a + ":" + b
	if yes, ok := r.ancestors[key]; ok {
		return yes
	}
	_, err := r.Git.Git("merge-base", "--is-ancestor", a, b)
	r.ancestors[key] = err == nil
	return err == nil
}

func (r *Repository) MergeBase(a, b string) (string, error) {
	s, err := r.Git.Git("merge-base", a, b)
	return strings.TrimSpace(s), err
}

// Touches reports whether commit changes name. A merge changes the files whose result differs from
// every parent (diff-tree -c), which a plain diff-tree of a merge does not list.
func (r *Repository) Touches(commit, name string) bool {
	key := commit + ":" + name
	if value, ok := r.touches[key]; ok {
		return value
	}
	s, err := r.Git.Git("diff-tree", "-c", "--root", "--no-commit-id", "--name-only", "-r", commit, "--", name)
	value := err == nil && strings.TrimSpace(s) != ""
	r.touches[key] = value
	return value
}

// ChangedPaths lists the files that differ between commits from and to.
func (r *Repository) ChangedPaths(from, to string) ([]string, error) {
	out, err := r.Git.Git("diff", "--name-only", from, to)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func (r *Repository) Paths(commit string, prefix ...string) ([]string, error) {
	args := append([]string{"ls-tree", "-r", "--name-only", commit, "--"}, prefix...)
	out, err := r.Git.Git(args...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// Lines is lines start..end of name at commit, or "" when the file or the lines are absent.
func (r *Repository) Lines(commit, name string, start, end int) string {
	b, err := r.File(commit, name)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	if start < 1 || end < start || end > len(lines) {
		return ""
	}
	return strings.Join(lines[start-1:end], "\n")
}

// MapLine is line n of name at from in to's numbering, through the diff between the two; ok is
// false where a hunk of that diff changes the line.
func (r *Repository) MapLine(from, to, name string, n int) (int, bool) {
	if SameSHA(from, to) {
		return n, true
	}
	key := from + " " + to + " " + name
	diff, ok := r.diffs[key]
	if !ok {
		out, err := r.Git.Git("diff", "--no-ext-diff", "--no-color", "--unified=0", from, to, "--", name)
		if err != nil {
			return 0, false
		}
		diff = out
		if r.diffs == nil {
			r.diffs = map[string]string{}
		}
		r.diffs[key] = diff
	}
	return mapLine(diff, n)
}

// mapLine maps line n of a diff's old side to its new side, with diff in --unified=0 form.
func mapLine(diff string, n int) (int, bool) {
	shift := 0
	for _, line := range strings.Split(diff, "\n") {
		m := hunkRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		oldStart, _ := strconv.Atoi(m[1])
		oldCount, newCount := 1, 1
		if m[2] != "" {
			oldCount, _ = strconv.Atoi(m[2])
		}
		if m[4] != "" {
			newCount, _ = strconv.Atoi(m[4])
		}
		switch {
		case oldCount == 0 && n > oldStart, oldCount > 0 && n >= oldStart+oldCount:
			shift += newCount - oldCount
		case oldCount > 0 && n >= oldStart:
			return 0, false
		}
	}
	return n + shift, true
}

// FindBlock is where text's lines stand in name at commit, compared with whitespace normalised.
func (r *Repository) FindBlock(commit, name, text string) (int, int, bool) {
	b, err := r.File(commit, name)
	if err != nil || strings.TrimSpace(text) == "" {
		return 0, 0, false
	}
	lines := strings.Split(string(b), "\n")
	want := strings.Split(text, "\n")
	for i := 0; i+len(want) <= len(lines); i++ {
		match := true
		for k := range want {
			if Norm(lines[i+k]) != Norm(want[k]) {
				match = false
				break
			}
		}
		if match {
			return i + 1, i + len(want), true
		}
	}
	return 0, 0, false
}

// FirstChange is the first commit on the first-parent path from..to whose lines start..end of name
// differ from the commit before it, or "" when none does within limit commits.
func (r *Repository) FirstChange(name string, start, end int, from, to string, limit int) string {
	if from == "" || SameSHA(from, to) {
		return ""
	}
	out, err := r.Git.Git("rev-list", "--first-parent", "--reverse", from+".."+to)
	if err != nil {
		return ""
	}
	commits := strings.Fields(out)
	if len(commits) > limit {
		return ""
	}
	previous := Norm(r.Lines(from, name, start, end))
	for _, c := range commits {
		now := Norm(r.Lines(c, name, start, end))
		if now != previous {
			return c
		}
		previous = now
	}
	return ""
}

type FileChange struct {
	Old, New       string
	Removed, Added map[int]int
	Global         map[int]int
	DeletedOnly    map[int]string
}

var hunkRE = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func ParseDiff(diff string) []FileChange {
	var files []FileChange
	var f *FileChange
	var oldLine, newLine, hunk, global int
	additions := map[int]int{}
	deletions := map[int][]string{}
	finish := func() {
		if f == nil {
			return
		}
		for h, text := range deletions {
			if additions[h] == 0 {
				f.DeletedOnly[h] = strings.Join(text, "\n")
			}
		}
		files = append(files, *f)
	}
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			finish()
			f = &FileChange{Removed: map[int]int{}, Added: map[int]int{}, Global: map[int]int{}, DeletedOnly: map[int]string{}}
			hunk = 0
			additions = map[int]int{}
			deletions = map[int][]string{}
			continue
		}
		if f == nil {
			continue
		}
		if hunk == 0 && strings.HasPrefix(line, "--- ") {
			f.Old = strings.TrimPrefix(strings.TrimPrefix(line, "--- "), "a/")
			continue
		}
		if hunk == 0 && strings.HasPrefix(line, "+++ ") {
			f.New = strings.TrimPrefix(strings.TrimPrefix(line, "+++ "), "b/")
			continue
		}
		if m := hunkRE.FindStringSubmatch(line); m != nil {
			oldLine, _ = strconv.Atoi(m[1])
			newLine, _ = strconv.Atoi(m[3])
			hunk++
			global++
			f.Global[hunk] = global
			continue
		}
		if hunk == 0 || line == "" {
			continue
		}
		switch line[0] {
		case '-':
			f.Removed[oldLine] = hunk
			deletions[hunk] = append(deletions[hunk], line[1:])
			oldLine++
		case '+':
			f.Added[newLine] = hunk
			additions[hunk]++
			newLine++
		case ' ':
			oldLine++
			newLine++
		}
	}
	finish()
	return files
}

// Helpers names every function or method of the two modules whose body asserts, directly or through
// another such name, under its bare name and, for a function, as "pkg:<package>.<name>". A bare
// name shared by several declarations counts if any of them asserts. Only test files and files that
// import testing can hold a test's value, so only they are read.
func (r *Repository) Helpers(commit string) (map[string]bool, error) {
	if h, ok := r.helpers[commit]; ok {
		return h, nil
	}
	paths, err := r.Paths(commit, "packages/envoy", "packages/daemon")
	if err != nil {
		return nil, err
	}
	type function struct {
		keys   []string
		calls  []string
		direct bool
	}
	var funcs []function
	for _, name := range paths {
		if !strings.HasSuffix(name, ".go") || strings.Contains(name, "/vendor/") || strings.Contains(name, "/testdata/") {
			continue
		}
		b, err := r.File(commit, name)
		if err != nil {
			return nil, err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, b, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s at %s: %w", name, commit, err)
		}
		imports := importNames(file)
		if _, ok := imports["testing"]; !ok && !strings.HasSuffix(name, "_test.go") {
			continue
		}
		pkg := strings.TrimSuffix(file.Name.Name, "_test")
		for _, d := range file.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok || f.Body == nil {
				continue
			}
			entry := function{keys: []string{f.Name.Name}}
			if f.Recv == nil {
				entry.keys = append(entry.keys, "pkg:"+pkg+"."+f.Name.Name)
			}
			ast.Inspect(f.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if key := callKey(c, imports); key != "" {
						entry.calls = append(entry.calls, key)
					}
					if directAssertion(c, imports) {
						entry.direct = true
					}
				}
				return true
			})
			funcs = append(funcs, entry)
		}
	}
	helpers := map[string]bool{}
	done := make([]bool, len(funcs))
	for changed := true; changed; {
		changed = false
		for i, f := range funcs {
			if done[i] {
				continue
			}
			asserts := f.direct
			for _, key := range f.calls {
				asserts = asserts || helpers[key]
			}
			if asserts {
				done[i] = true
				changed = true
				for _, key := range f.keys {
					helpers[key] = true
				}
			}
		}
	}
	r.helpers[commit] = helpers
	return helpers, nil
}

// Types indexes the type declarations of the package in dir at commit.
func (r *Repository) Types(commit, dir string) (TypeIndex, error) {
	key := commit + ":" + dir
	if t, ok := r.types[key]; ok {
		return t, nil
	}
	out, err := r.Git.Git("ls-tree", "--name-only", commit, "--", dir+"/")
	if err != nil {
		return nil, err
	}
	index := TypeIndex{}
	for _, name := range strings.Fields(out) {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		b, err := r.File(commit, name)
		if err != nil {
			return nil, err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, b, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s at %s: %w", name, commit, err)
		}
		for _, d := range file.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range g.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok {
					index[ts.Name.Name] = ts.Type
				}
			}
		}
	}
	r.types[key] = index
	return index, nil
}

func (r *Repository) Inventory(main string) ([]Item, []PullRequest, error) {
	var items []Item
	prs := append([]PullRequest(nil), ClosedPRs...)
	for i := range prs {
		pr := &prs[i]
		var err error
		if pr.Head, err = r.SHA(pr.Head); err != nil {
			return nil, nil, err
		}
		if pr.Base, err = r.MergeBase(pr.Head, main); err != nil {
			return nil, nil, err
		}
		diff, err := r.Git.Git("diff", "--no-ext-diff", "--no-color", "--unified=3", "-M", pr.Base, pr.Head)
		if err != nil {
			return nil, nil, err
		}
		helpers, err := r.Helpers(pr.Head)
		if err != nil {
			return nil, nil, err
		}
		for _, change := range ParseDiff(diff) {
			name := change.New
			if name == "/dev/null" {
				name = change.Old
			}
			var old, new []byte
			var oldTypes, newTypes TypeIndex
			if change.Old != "/dev/null" {
				if old, err = r.File(pr.Base, change.Old); err != nil {
					return nil, nil, err
				}
				if strings.HasSuffix(change.Old, ".go") {
					if oldTypes, err = r.Types(pr.Base, path.Dir(change.Old)); err != nil {
						return nil, nil, err
					}
				}
			}
			if change.New != "/dev/null" {
				if new, err = r.File(pr.Head, change.New); err != nil {
					return nil, nil, err
				}
				if strings.HasSuffix(change.New, ".go") {
					if newTypes, err = r.Types(pr.Head, path.Dir(change.New)); err != nil {
						return nil, nil, err
					}
				}
			}
			got, err := ExtractFileWith(pr.Number, name, old, new, change.Removed, change.Added, helpers, oldTypes, newTypes, change.Global)
			if err != nil {
				return nil, nil, err
			}
			for _, item := range got {
				if _, only := change.DeletedOnly[item.Hunk]; !only {
					items = append(items, item)
				}
			}
			for h, text := range change.DeletedOnly {
				first := 0
				for n, k := range change.Removed {
					if k == h && (first == 0 || n < first) {
						first = n
					}
				}
				owner := "document"
				if strings.HasSuffix(name, ".go") {
					s, err := ParseSource(name, old, helpers)
					if err != nil {
						return nil, nil, err
					}
					owner = "file"
					for _, d := range s.Decls {
						if d.Start <= first && first <= d.End {
							owner = d.Name
							break
						}
					}
				}
				items = append(items, Item{PR: pr.Number, File: name, Decl: owner, Kind: "deletion", Text: text, OldLine: first, Hunk: h, GlobalHunk: change.Global[h], Deleted: true})
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.PR != b.PR {
			return a.PR < b.PR
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Decl != b.Decl {
			return a.Decl < b.Decl
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.OldLine+a.NewLine != b.OldLine+b.NewLine {
			return a.OldLine+a.NewLine < b.OldLine+b.NewLine
		}
		return a.Label < b.Label
	})
	ord := map[string]int{}
	for i := range items {
		it := &items[i]
		prefix := fmt.Sprintf("%s|%s|%s|%s", it.PR, it.File, it.Decl, it.Kind)
		ord[prefix]++
		it.Ordinal = ord[prefix]
		it.ID = fmt.Sprintf("%s|%04d", prefix, it.Ordinal)
	}
	return items, prs, nil
}

func (r *Repository) Symbol(commit, ref string) (Decl, error) {
	pair := strings.SplitN(ref, "#", 2)
	if len(pair) != 2 {
		return Decl{}, fmt.Errorf("symbol must be file#declaration: %q", ref)
	}
	name, symbol := pair[0], pair[1]
	// A slash ends a test's name at its subtest; an import's path keeps its own.
	if slash := strings.Index(symbol, "/"); slash >= 0 && !strings.HasPrefix(symbol, "import:") {
		symbol = symbol[:slash]
	}
	b, err := r.File(commit, name)
	if err != nil {
		return Decl{}, err
	}
	if symbol == "document" || symbol == "file" {
		return Decl{Name: symbol, Text: string(b), Header: string(b), Start: 1, End: strings.Count(string(b), "\n") + 1}, nil
	}
	s, err := r.Source(commit, name)
	if err != nil {
		return Decl{}, err
	}
	d, ok := s.Decls[symbol]
	if !ok {
		return Decl{}, fmt.Errorf("%s absent at %s", ref, commit)
	}
	return d, nil
}

// TestFile is the test file at commit that declares test, or "" when none does.
func (r *Repository) TestFile(commit, test string) (string, error) {
	if test == "" {
		return "", nil
	}
	out, err := r.Git.Git("grep", "-l", "-F", "-e", "func "+test+"(", commit, "--", "packages")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name := strings.TrimPrefix(line, commit+":")
		if strings.HasSuffix(name, "_test.go") {
			return name, nil
		}
	}
	return "", nil
}

type RemovedAssertion struct {
	File       string
	Start, End int
	Text       string
}

// assertionSite is one assertion of a test's code: an if statement with the assertions directly in
// its body, or a statement that makes an assertion call. It is known by its messages (each call's
// first string literal), which survive a guard's renamed variables; by its guard when it has none;
// and with neither, by the function it calls.
type assertionSite struct {
	start, end int
	text       string
	guard      string
	messages   []string
	callee     string
}

func firstLiteral(c *ast.CallExpr) string {
	for _, a := range c.Args {
		if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING && len(lit.Value) >= 2 {
			return lit.Value[1 : len(lit.Value)-1]
		}
	}
	return ""
}

// assertionSites reads the assertions of test, and of the functions of its file it calls, and
// counts their assertion calls by target.
func assertionSites(name string, data []byte, test string, helpers map[string]bool) ([]assertionSite, map[string]int, error) {
	set := token.NewFileSet()
	f, err := parser.ParseFile(set, name, data, 0)
	if err != nil {
		return nil, nil, err
	}
	imports := importNames(f)
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
			funcs[fn.Name.Name] = fn
		}
	}
	reach := map[string]bool{}
	for queue := []string{test}; len(queue) > 0; {
		fname := queue[0]
		queue = queue[1:]
		fn, ok := funcs[fname]
		if !ok || reach[fname] {
			continue
		}
		reach[fname] = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok {
					queue = append(queue, id.Name)
				}
			}
			return true
		})
	}
	text := func(a, b token.Pos) string { return string(data[set.Position(a).Offset:set.Position(b).Offset]) }
	line := func(p token.Pos) int { return set.Position(p).Line }
	var names []string
	for fname := range reach {
		names = append(names, fname)
	}
	sort.Strings(names)
	calls := map[string]int{}
	var sites []assertionSite
	for _, fname := range names {
		consumed := map[ast.Node]bool{}
		ast.Inspect(funcs[fname].Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && AssertionCall(c, helpers, imports) {
				calls[callKey(c, imports)]++
			}
			switch x := n.(type) {
			case *ast.IfStmt:
				var inner []ast.Stmt
				for _, s := range x.Body.List {
					if e, ok := s.(*ast.ExprStmt); ok {
						if c, ok := e.X.(*ast.CallExpr); ok && AssertionCall(c, helpers, imports) {
							inner = append(inner, s)
						}
					}
				}
				if len(inner) == 0 && !containsAssertion(x.Init, helpers, imports) && !containsAssertion(x.Cond, helpers, imports) {
					return true
				}
				site := assertionSite{start: line(x.Pos()), end: line(x.Body.Lbrace), guard: text(x.Pos(), x.Body.Lbrace)}
				parts := []string{site.guard}
				for _, s := range inner {
					consumed[s] = true
					site.end = line(s.End())
					parts = append(parts, text(s.Pos(), s.End()))
					c := s.(*ast.ExprStmt).X.(*ast.CallExpr)
					message := firstLiteral(c)
					if message == "" {
						message = text(c.Pos(), c.End())
					}
					site.messages = append(site.messages, message)
				}
				site.text = Norm(strings.Join(parts, " … "))
				sites = append(sites, site)
			case *ast.ExprStmt, *ast.AssignStmt, *ast.DeclStmt, *ast.ReturnStmt, *ast.GoStmt, *ast.DeferStmt:
				if consumed[n] {
					return true
				}
				var call *ast.CallExpr
				ast.Inspect(n, func(child ast.Node) bool {
					if call != nil {
						return false
					}
					if _, ok := child.(*ast.FuncLit); ok {
						return false
					}
					if c, ok := child.(*ast.CallExpr); ok && AssertionCall(c, helpers, imports) {
						call = c
					}
					return true
				})
				if call == nil {
					return true
				}
				site := assertionSite{start: line(n.Pos()), end: line(n.End()), text: Norm(text(n.Pos(), n.End()))}
				if message := firstLiteral(call); message != "" {
					site.messages = []string{message}
				} else {
					site.callee = callKey(call, imports)
				}
				sites = append(sites, site)
			}
			return true
		})
	}
	return sites, calls, nil
}

// RemovedAssertions lists the assertions of test, and of the functions of its file it calls, at
// base that the head no longer makes: a message, or a guard with no message, the head's file does
// not hold, or a call of an assertion function the head's same code makes fewer times.
func (r *Repository) RemovedAssertions(base, head, test string) (string, []RemovedAssertion, error) {
	file, err := r.TestFile(head, test)
	if err != nil || file == "" {
		return file, nil, err
	}
	oldData, err := r.File(base, file)
	if errors.Is(err, gitobj.ErrMissing) {
		return file, nil, nil
	}
	if err != nil {
		return file, nil, err
	}
	newData, err := r.File(head, file)
	if err != nil {
		return file, nil, err
	}
	baseHelpers, err := r.Helpers(base)
	if err != nil {
		return file, nil, err
	}
	headHelpers, err := r.Helpers(head)
	if err != nil {
		return file, nil, err
	}
	sites, baseCalls, err := assertionSites(file, oldData, test, baseHelpers)
	if err != nil {
		return file, nil, err
	}
	_, headCalls, err := assertionSites(file, newData, test, headHelpers)
	if err != nil {
		return file, nil, err
	}
	headText := Norm(string(newData))
	deficit := map[string]int{}
	for key, n := range baseCalls {
		if d := n - headCalls[key]; d > 0 {
			deficit[key] = d
		}
	}
	var removed []RemovedAssertion
	for _, s := range sites {
		gone := false
		switch {
		case len(s.messages) > 0:
			for _, m := range s.messages {
				gone = gone || !strings.Contains(headText, Norm(m))
			}
		case s.guard != "":
			gone = !strings.Contains(headText, Norm(s.guard))
		case deficit[s.callee] > 0 && !strings.Contains(headText, s.text):
			deficit[s.callee]--
			gone = true
		}
		if gone {
			removed = append(removed, RemovedAssertion{File: file, Start: s.start, End: s.end, Text: s.text})
		}
	}
	sort.SliceStable(removed, func(i, j int) bool { return removed[i].Start < removed[j].Start })
	return file, removed, nil
}
