package w3

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"strings"
)

// A ledger line names code by its backticked Go identifiers and says which commits of this pull
// request carry a fix. A merge of main can delete or rename that code, or make main's copy of a
// fix stand where this pull request's commit did, and the line still reads as before: these checks
// read each claim at the head (StaleClaims).

var backtickedIdentRE = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_]*(?:\\.[A-Za-z_][A-Za-z0-9_]*)*)`")
var shaTokenRE = regexp.MustCompile("`([0-9a-f]{12,40})`")
var backtickedRE = regexp.MustCompile("`([^`]+)`")
var endTwoRE = regexp.MustCompile(`[:;] end 2\b`)
var fileSymbolRE = regexp.MustCompile("`([A-Za-z0-9_./-]+\\.go)#([A-Za-z_][A-Za-z0-9_]*(?:\\.[A-Za-z_][A-Za-z0-9_]*)?)`( at `([0-9a-f]{12,40})`)?")

// rowTestRE is a row line's first clause, which names the row's test; testDeletedRE is the clause
// that says main deleted that test, which names it only as "the test itself".
var rowTestRE = regexp.MustCompile("^- [^ ]+ at `[^`]+`: `([A-Za-z_][A-Za-z0-9_]*)`;")
var testDeletedRE = regexp.MustCompile("`main` deleted the test itself in `[0-9a-f]{12,40}`")

// fileExtensions are the last dotted parts that make a backticked token a file name, not code.
var fileExtensions = map[string]bool{"go": true, "md": true, "yaml": true, "yml": true, "tsv": true, "json": true, "sh": true, "bazel": true, "bzl": true, "txt": true, "ts": true, "py": true, "mod": true, "sum": true}

// GoIdentifiers is each backticked token of line that names Go code: a dotted selector, or a name
// with a capital past its first letter. All-capital tokens are environment variables, labels and
// run names, and review-thread ids are GitHub's; neither is code.
func GoIdentifiers(line string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range backtickedIdentRE.FindAllStringSubmatch(line, -1) {
		tok := m[1]
		parts := strings.Split(tok, ".")
		switch {
		case seen[tok], strings.HasPrefix(tok, "PRRT_"), tok == strings.ToUpper(tok):
			continue
		case len(parts) > 1 && fileExtensions[parts[len(parts)-1]]:
			continue
		case len(parts) == 1 && !strings.ContainsAny(tok[1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ"):
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

// CodeIndex is what a commit's Go code declares and uses: every identifier outside comments and
// strings, and every two-part name a selector, a method, a struct field or a package's own
// declaration makes (bus.ErrTooLarge, Client.refused, window.unsent).
type CodeIndex struct{ Names, Pairs map[string]bool }

// Resolves reports whether ident names code the index holds: a plain name used anywhere in the
// code, or a dotted name whose every adjacent pair is a selector, method, field or package
// declaration.
func (x *CodeIndex) Resolves(ident string) bool {
	parts := strings.Split(ident, ".")
	if len(parts) == 1 {
		return x.Names[ident]
	}
	for i := 0; i+1 < len(parts); i++ {
		if !x.Pairs[parts[i]+"."+parts[i+1]] {
			return false
		}
	}
	return true
}

// codeIndexes keeps one index per commit for the life of the process: a ledger reads two commits.
var codeIndexes = map[string]*CodeIndex{}

// CodeIndexAt parses every Go file under packages/ at commit, testdata left out.
func (r *Repository) CodeIndexAt(commit string) (*CodeIndex, error) {
	if x, ok := codeIndexes[commit]; ok {
		return x, nil
	}
	files, err := r.Paths(commit, "packages")
	if err != nil {
		return nil, err
	}
	x := &CodeIndex{Names: map[string]bool{}, Pairs: map[string]bool{}}
	fset := token.NewFileSet()
	for _, name := range files {
		if !strings.HasSuffix(name, ".go") || strings.Contains(name, "/testdata/") || strings.Contains(name, "/node_modules/") {
			continue
		}
		src, err := r.Git.File(commit, name)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		indexFile(x, f)
	}
	codeIndexes[commit] = x
	return x, nil
}

func indexFile(x *CodeIndex, f *ast.File) {
	pkg := f.Name.Name
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			x.Names[n.Name] = true
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok {
				x.Pairs[id.Name+"."+n.Sel.Name] = true
			}
		case *ast.FuncDecl:
			x.Pairs[pkg+"."+n.Name.Name] = true
			if n.Recv != nil && len(n.Recv.List) == 1 {
				if recv := receiverType(n.Recv.List[0].Type); recv != "" {
					x.Pairs[recv+"."+n.Name.Name] = true
				}
			}
		case *ast.TypeSpec:
			x.Pairs[pkg+"."+n.Name.Name] = true
			if st, ok := n.Type.(*ast.StructType); ok {
				for _, field := range st.Fields.List {
					for _, fn := range field.Names {
						x.Pairs[n.Name.Name+"."+fn.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, vn := range n.Names {
				x.Pairs[pkg+"."+vn.Name] = true
			}
		}
		return true
	})
}

func receiverType(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return receiverType(t.X)
	case *ast.IndexExpr:
		return receiverType(t.X)
	case *ast.IndexListExpr:
		return receiverType(t.X)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

// mainHoldsIt reports whether a ledger line ends by main's copy: R2's or R3's second end, where the
// code it names is main's and may stand only on main.
func mainHoldsIt(line string) bool {
	return strings.Contains(line, "on `main`") || strings.Contains(line, "`main` holds") || endTwoRE.MatchString(line)
}

// FileSymbols is each backticked file#declaration token of line (the ledger's symbols), with the
// commit a following "at `sha`" pins it to, if any.
func FileSymbols(line string) []FileSymbol {
	var out []FileSymbol
	for _, m := range fileSymbolRE.FindAllStringSubmatch(line, -1) {
		out = append(out, FileSymbol{File: m[1], Decl: m[2], At: m[4]})
	}
	return out
}

type FileSymbol struct{ File, Decl, At string }

// Declares reports whether file at commit declares decl: a function, a Recv.Method, a type, a
// struct field of a type, a var or a const. file may be short of the module's directory.
func (r *Repository) Declares(commit, file, decl string) bool {
	for _, name := range []string{file, "packages/envoy/" + file, "packages/" + file} {
		src, err := r.Git.File(commit, name)
		if err != nil {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return false
		}
		x := &CodeIndex{Names: map[string]bool{}, Pairs: map[string]bool{}}
		indexFile(x, f)
		if strings.Contains(decl, ".") {
			return x.Pairs[decl]
		}
		return x.Pairs[f.Name.Name+"."+decl]
	}
	return false
}

// LedgerLines is each line of the body's ledger section, by its line number in the body, but the
// Controls subsection's: a control's test can live only in the control's own files, which the
// manifest checks name, not the head.
func LedgerLines(body string) map[int]string {
	out := map[int]string{}
	in, controls := false, false
	for i, line := range strings.Split(body, "\n") {
		switch {
		case strings.HasPrefix(line, "## "):
			in = line == "## Ledger"
		case strings.HasPrefix(line, "### "):
			controls = line == "### Controls"
		case in && !controls && strings.HasPrefix(line, "- "):
			out[i+1] = line
		}
	}
	return out
}

// pinnedAt reports whether ident is written at one of the commits clause names, or in the parent of
// one, for a clause that cites code as it stood at a commit ("at `sha`", "merge commit `sha`", or
// "deleted ... in `sha`", whose code stood in the parent).
func (r *Repository) pinnedAt(clause, ident string) bool {
	name := ident[strings.LastIndex(ident, ".")+1:]
	for _, m := range shaTokenRE.FindAllStringSubmatch(clause, -1) {
		for _, at := range []string{m[1], m[1] + "^"} {
			if _, err := r.Git.Git("grep", "-q", "-w", "-e", name, at, "--", "packages/"); err == nil {
				return true
			}
		}
	}
	return false
}

// clauseOf is the part of line between the "; " before at and the one after it.
func clauseOf(line string, at int) string {
	if at < 0 {
		return line
	}
	start := strings.LastIndex(line[:at], "; ") + 1
	end := len(line)
	if k := strings.Index(line[at:], "; "); k >= 0 {
		end = at + k
	}
	return line[start:end]
}

// identClause is the clause that pins ident: the one ident stands in, and for a row's test also the
// line's clause that says main deleted the test itself.
func identClause(line, ident string) string {
	clause := clauseOf(line, strings.Index(line, "`"+ident+"`"))
	if m := rowTestRE.FindStringSubmatch(line); m != nil && m[1] == ident {
		if deleted := testDeletedRE.FindString(line); deleted != "" {
			clause += "; " + deleted
		}
	}
	return clause
}

// PullRequestFixes is each clause of line that says this pull request carries a fix ("fixed in
// this pull request"), with the commits and the files that clause names. A clause runs to the
// line's next "; " or its evidence link.
func PullRequestFixes(line string) []PullRequestFix {
	var out []PullRequestFix
	rest := line
	for {
		at := strings.Index(rest, "fixed in this pull request")
		if at < 0 {
			return out
		}
		clause := rest[at:]
		end := len(clause)
		for _, stop := range []string{"; ", ": dispatch://"} {
			if k := strings.Index(clause, stop); k >= 0 && k < end {
				end = k
			}
		}
		clause = clause[:end]
		fix := PullRequestFix{Clause: clause}
		for _, m := range shaTokenRE.FindAllStringSubmatchIndex(clause, -1) {
			// "`file:lines` at `sha`" pins a citation to a commit; it names no fixing commit.
			if strings.HasSuffix(clause[:m[0]], " at ") {
				continue
			}
			fix.Commits = append(fix.Commits, clause[m[2]:m[3]])
		}
		for _, m := range backtickedRE.FindAllStringSubmatch(clause, -1) {
			name, _, _ := strings.Cut(m[1], ":")
			parts := strings.Split(path.Base(name), ".")
			if len(parts) > 1 && fileExtensions[parts[len(parts)-1]] {
				fix.Files = append(fix.Files, name)
			}
		}
		out = append(out, fix)
		rest = rest[at+len("fixed in this pull request"):]
	}
}

type PullRequestFix struct {
	Clause         string
	Commits, Files []string
}

// StaleClaims checks each ledger line of body against the head: its Go identifiers resolve in the
// head's code, or in main's for a line that ends by main's copy (stale-symbol), and each commit it
// says carries this pull request's fix is reachable from the head and leaves a file the clause
// names, or one the commit changes, in the head's diff from main (stale-fix).
func StaleClaims(repo *Repository, result *CheckResult, body, head, main string) error {
	atHead, err := repo.CodeIndexAt(head)
	if err != nil {
		return err
	}
	atMain, err := repo.CodeIndexAt(main)
	if err != nil {
		return err
	}
	base, err := repo.MergeBase(main, head)
	if err != nil {
		return err
	}
	out, err := repo.Git.Git("diff", "--name-only", base, head)
	if err != nil {
		return err
	}
	changed := map[string]bool{}
	for _, name := range strings.Fields(out) {
		changed[name] = true
	}
	inDiff := func(name string) bool {
		for c := range changed {
			if c == name || strings.HasSuffix(c, "/"+name) {
				return true
			}
		}
		return false
	}
	for n, line := range LedgerLines(body) {
		input := fmt.Sprintf("body:%d", n)
		if strings.Contains(line, "absent at the head") {
			// The spec-test lines say which tests the head lacks; naming them is the point.
			continue
		}
		for _, ident := range GoIdentifiers(line) {
			if atHead.Resolves(ident) || mainHoldsIt(line) && atMain.Resolves(ident) || repo.pinnedAt(identClause(line, ident), ident) {
				continue
			}
			where := "the head's code"
			if mainHoldsIt(line) {
				where = "the head's or main's code"
			}
			result.Fail("stale-symbol", input, "`%s` names nothing in %s, nor at a commit its clause names", ident, where)
		}
		for _, sym := range FileSymbols(line) {
			if sym.Decl == "file" {
				continue
			}
			if sym.Decl == "absent" {
				// The line says main deleted the file.
				if _, err := repo.File(main, sym.File); err != nil {
					continue
				}
				result.Fail("stale-symbol", input, "`%s#absent` says main deleted the file, but main holds it", sym.File)
				continue
			}
			at, where := head, "the head"
			if sym.At != "" {
				at, where = sym.At, short(sym.At)
			}
			if repo.Declares(at, sym.File, sym.Decl) || sym.At == "" && mainHoldsIt(line) && repo.Declares(main, sym.File, sym.Decl) {
				continue
			}
			result.Fail("stale-symbol", input, "`%s#%s` is not declared at %s", sym.File, sym.Decl, where)
		}
		for _, fix := range PullRequestFixes(line) {
			for _, sha := range fix.Commits {
				if !repo.Ancestor(sha, head) {
					result.Fail("stale-fix", input, "%s is not reachable from the head, but the line says it carries this pull request's fix", sha)
					continue
				}
				files := fix.Files
				if len(files) == 0 {
					// The commit's own changes, a merge's against its first parent.
					s, err := repo.Git.Git("diff", "--name-only", sha+"^", sha)
					if err != nil {
						return err
					}
					files = strings.Fields(s)
				}
				kept := false
				for _, name := range files {
					if inDiff(name) {
						kept = true
						break
					}
				}
				if !kept {
					result.Fail("stale-fix", input, "%s is said to carry this pull request's fix, but none of %s is in the head's diff from main", short(sha), strings.Join(files, ", "))
				}
			}
		}
	}
	return nil
}
