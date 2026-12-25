// Command r1clock lists, for R1, every real-clock wait or bound in the functions a change adds or
// alters: each call of the time package's waits and timers, a context timeout or deadline, a
// conn deadline, testwait's bounded and named-span waits, and a helper named for a wait bound. A
// function is altered when its printed declaration at the head differs from the one of the same
// receiver and name at the base, compared by its syntax tree, so a wait copied unchanged into a
// new or altered function is listed even where git diff matches its lines as context. It reads git
// objects and runs no build.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"sort"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

func main() {
	repoDir := flag.String("repo", "", "repository")
	head := flag.String("head", "", "head commit")
	base := flag.String("base", "", "base commit (the merge base with main)")
	prefix := flag.String("prefix", "packages/", "path prefix of the files to read")
	flag.Parse()
	if *repoDir == "" || *head == "" || *base == "" {
		fmt.Fprintln(os.Stderr, "usage: r1clock -repo <dir> -head <sha> -base <sha> [-prefix packages/]")
		os.Exit(64)
	}
	if err := run(*repoDir, *head, *base, *prefix); err != nil {
		fmt.Fprintln(os.Stderr, "r1clock:", err)
		os.Exit(1)
	}
}

// clockCalls are the selector calls that wait on, or bound by, the real clock.
var clockCalls = map[string]bool{
	"time.After": true, "time.Sleep": true, "time.NewTimer": true, "time.NewTicker": true, "time.Tick": true,
	"time.AfterFunc": true, "context.WithTimeout": true, "context.WithDeadline": true,
	"context.WithTimeoutCause": true, "context.WithDeadlineCause": true,
	"testwait.Bounded": true, "testwait.Holds": true, "testwait.Span": true, "testwait.Quiet": true,
}

// deadlineMethods are the methods that set a connection's deadline.
var deadlineMethods = map[string]bool{"SetDeadline": true, "SetReadDeadline": true, "SetWriteDeadline": true, "WriteControl": true}

type site struct {
	file, fn, change, origin string
	line                     int
	call, hint               string
	helpers                  []string // the functions its callback and arguments call
	boundNew                 bool     // an argument, a local closure it calls, the select or loop around it, or a use of the variable it sets is new in the change
	why                      string
}

func run(repoDir, head, base, prefix string) error {
	r, err := gitobj.Open(repoDir)
	if err != nil {
		return err
	}
	defer r.Close()
	names, err := r.Git("diff", "--no-ext-diff", "--name-only", base, head, "--", prefix)
	if err != nil {
		return err
	}
	var sites []site
	altered, added, files := 0, 0, 0
	changedFuncs := map[string]bool{} // the bare names of every function added or altered
	for _, name := range strings.Fields(names) {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		src, err := r.File(head, name)
		if err != nil {
			continue // deleted at the head
		}
		files++
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s at %s: %w", name, head, err)
		}
		before := map[string]string{}
		if old, err := r.File(base, name); err == nil {
			bset := token.NewFileSet()
			if bf, err := parser.ParseFile(bset, name, old, parser.SkipObjectResolution); err == nil {
				for _, d := range bf.Decls {
					if fd, ok := d.(*ast.FuncDecl); ok {
						before[key(fd)] = printed(bset, fd)
					}
				}
			}
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			k := key(fd)
			was, existed := before[k]
			change := "added"
			if existed {
				if was == printed(fset, fd) {
					continue
				}
				change = "altered"
				altered++
			} else {
				added++
			}
			changedFuncs[fd.Name.Name] = true
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := callName(call)
				clock := clockCalls[name]
				if !clock {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && deadlineMethods[sel.Sel.Name] {
						clock = true
					}
					if strings.HasSuffix(strings.ToLower(lastPart(name)), "waitbound") {
						clock = true
					}
				}
				if !clock {
					return true
				}
				text := printed(fset, call)
				// A call whose printed text the base's function of the same name already holds is
				// that function's own; any other is new in the change.
				origin := "new"
				if existed && strings.Contains(squash(was), squash(text)) {
					origin = "kept"
				}
				var helpers []string
				ast.Inspect(call, func(m ast.Node) bool {
					if inner, ok := m.(*ast.CallExpr); ok && inner != call {
						helpers = append(helpers, lastPart(callName(inner)))
					}
					return true
				})
				boundNew, why := false, ""
				isNew := func(n ast.Node) bool { return n != nil && !strings.Contains(squash(was), squash(printed(fset, n))) }
				if existed {
					for _, arg := range call.Args {
						if id, ok := arg.(*ast.Ident); ok && isNew(definition(fd.Body, id.Name)) {
							boundNew, why = true, "its argument "+id.Name+" is defined anew"
						}
					}
					for _, h := range helpers {
						if def := definition(fd.Body, h); def != nil && isNew(def) {
							boundNew, why = true, "its local closure "+h+" is new"
						}
					}
					parents := parentsOf(fd.Body)
					for p := parents[call]; p != nil; p = parents[p] {
						switch p.(type) {
						case *ast.SelectStmt, *ast.ForStmt, *ast.RangeStmt:
							if isNew(p) {
								boundNew, why = true, "the select or loop around it is new"
							}
						case *ast.AssignStmt, *ast.ValueSpec:
							for _, v := range assigned(p) {
								for _, use := range usesOf(fd.Body, v, parents) {
									if isNew(use) {
										boundNew, why = true, "a statement using "+v+", which it sets, is new"
									}
								}
							}
						}
						if _, ok := p.(*ast.FuncLit); ok {
							break
						}
					}
				}
				sites = append(sites, site{name0(fset, call), k, change, origin, fset.Position(call.Pos()).Line, oneLine(text), hint(name, text), helpers, boundNew, why})
				return true
			})
		}
	}
	// A kept call is still the change's where its callback calls, or its arguments name, code the
	// change added or altered: the wait's fact or bound is then new.
	for i := range sites {
		if sites[i].origin != "kept" {
			continue
		}
		if sites[i].boundNew {
			sites[i].origin = "new-wait: " + sites[i].why
			continue
		}
		for _, h := range sites[i].helpers {
			if changedFuncs[h] {
				sites[i].origin = "new-helper:" + h
				break
			}
		}
	}
	sort.Slice(sites, func(i, j int) bool {
		if sites[i].file != sites[j].file {
			return sites[i].file < sites[j].file
		}
		return sites[i].line < sites[j].line
	})
	fmt.Printf("# r1clock\thead=%s\tbase=%s\t%d changed Go files at the head, %d functions added, %d altered (by syntax tree)\n", head, base, files, added, altered)
	fmt.Println("site\tfunction\tchange\torigin\tcall\thint")
	counts := map[string]int{}
	for _, s := range sites {
		fmt.Printf("%s:%d\t%s\t%s\t%s\t%s\t%s\n", s.file, s.line, s.fn, s.change, s.origin, s.call, s.hint)
		counts[s.origin+" "+s.hint]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("# %s: %d\n", k, counts[k])
	}
	return nil
}

// parentsOf maps each node of body to its parent.
func parentsOf(body *ast.BlockStmt) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	return parents
}

// assigned is each name an assignment or value spec sets.
func assigned(n ast.Node) []string {
	var out []string
	switch st := n.(type) {
	case *ast.AssignStmt:
		for _, lhs := range st.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
				out = append(out, id.Name)
			}
		}
	case *ast.ValueSpec:
		for _, id := range st.Names {
			out = append(out, id.Name)
		}
	}
	return out
}

// usesOf is the statement around each use of name in body.
func usesOf(body *ast.BlockStmt, name string, parents map[ast.Node]ast.Node) []ast.Node {
	var out []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || id.Name != name {
			return true
		}
		for p := parents[id]; p != nil; p = parents[p] {
			if st, ok := p.(ast.Stmt); ok {
				if _, block := st.(*ast.BlockStmt); !block {
					out = append(out, st)
					break
				}
			}
		}
		return true
	})
	return out
}

// definition is the statement of body that defines or assigns name, if any.
func definition(body *ast.BlockStmt, name string) ast.Node {
	var found ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range st.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
					found = st
				}
			}
		case *ast.ValueSpec:
			for _, id := range st.Names {
				if id.Name == name {
					found = st
				}
			}
		}
		return true
	})
	return found
}

func key(fd *ast.FuncDecl) string {
	if fd.Recv != nil && len(fd.Recv.List) == 1 {
		return recv(fd.Recv.List[0].Type) + "." + fd.Name.Name
	}
	return fd.Name.Name
}

func recv(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recv(t.X)
	case *ast.IndexExpr:
		return recv(t.X)
	case *ast.IndexListExpr:
		return recv(t.X)
	case *ast.Ident:
		return t.Name
	}
	return "?"
}

func printed(fset *token.FileSet, n ast.Node) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, fset, n); err != nil {
		return ""
	}
	return b.String()
}

func callName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		if id, ok := fn.X.(*ast.Ident); ok {
			return id.Name + "." + fn.Sel.Name
		}
		return "?." + fn.Sel.Name
	case *ast.Ident:
		return fn.Name
	case *ast.IndexExpr:
		if id, ok := fn.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

// squash collapses each run of white space to one space: a call printed alone and the same call
// printed inside its function differ only in their indentation.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func lastPart(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

func name0(fset *token.FileSet, n ast.Node) string { return fset.Position(n.Pos()).Filename }

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

// hint is the class the call's own text shows; "judge" is a call whose text shows none.
func hint(name, text string) string {
	switch {
	case strings.Contains(text, "UntilGiveUp") || strings.Contains(text, "GiveUpAt") || strings.Contains(text, "giveUp"):
		return "give-up"
	case name == "testwait.Span" || name == "testwait.Quiet":
		return "named-span"
	}
	return "judge"
}
