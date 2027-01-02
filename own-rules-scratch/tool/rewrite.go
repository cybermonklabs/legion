package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"sort"
	"strings"
)

type edit struct {
	from, to int
	with     string
}

var direct = map[string]string{
	"Parse": "recorded", "ParseRendering": "recorded", "parseUnstamped": "recordedWithoutIDs",
	"ParseForWrite": "uploaded",
}

func rewrite(w *world, want map[string]bool, wrappers map[string]string) {
	sources := map[string][]byte{}
	edits := map[string][]edit{}
	src := func(from, to token.Pos) string {
		p := w.fset.Position(from)
		if sources[p.Filename] == nil {
			b, err := os.ReadFile(p.Filename)
			if err != nil {
				panic(err)
			}
			sources[p.Filename] = b
		}
		return string(sources[p.Filename][p.Offset:w.fset.Position(to).Offset])
	}
	put := func(from, to token.Pos, with string) {
		p := w.fset.Position(from)
		edits[p.Filename] = append(edits[p.Filename], edit{p.Offset, w.fset.Position(to).Offset, with})
	}
	note := func(pos token.Pos, format string, args ...any) {
		p := w.fset.Position(pos)
		fmt.Printf("%s:%d: %s\n", p.Filename[strings.LastIndex(p.Filename, "/")+1:], p.Line, fmt.Sprintf(format, args...))
	}
	readerOf := func(e ast.Expr) (*ast.CallExpr, string) {
		c, ok := e.(*ast.CallExpr)
		if !ok {
			return nil, ""
		}
		id, ok := c.Fun.(*ast.Ident)
		if !ok {
			return nil, ""
		}
		f, ok := w.info.Uses[id].(*types.Func)
		if !ok || f.Pkg() != w.pkg {
			return nil, ""
		}
		if d, ok := direct[id.Name]; ok {
			return c, d
		}
		return nil, ""
	}
	isNilCheck := func(s ast.Stmt, err types.Object) bool {
		i, ok := s.(*ast.IfStmt)
		if !ok || i.Init != nil || i.Else != nil {
			return false
		}
		b, ok := i.Cond.(*ast.BinaryExpr)
		if !ok || b.Op != token.NEQ {
			return false
		}
		x, ok := b.X.(*ast.Ident)
		return ok && (w.info.Uses[x] == err)
	}
	for _, f := range w.tests {
		for _, dd := range f.Decls {
			fd, ok := dd.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !want[fd.Name.Name] {
				continue
			}
			var tnames []string
			var visit func(n ast.Node)
			pushParams := func(ft *ast.FuncType) int {
				k := 0
				for _, p := range ft.Params.List {
					tv := w.info.Types[p.Type]
					if tv.Type == nil {
						continue
					}
					s := tv.Type.String()
					if s == "*testing.T" || s == "testing.TB" || s == "*testing.B" {
						for _, n := range p.Names {
							tnames = append(tnames, n.Name)
							k++
						}
					}
				}
				return k
			}
			tname := func(pos token.Pos) string {
				if len(tnames) == 0 {
					note(pos, "no testing value in scope")
					return "t"
				}
				return tnames[len(tnames)-1]
			}
			args := func(c *ast.CallExpr, name string) string {
				list := c.Args
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "parseUnstamped" {
					list = list[:1]
				}
				return src(list[0].Pos(), list[len(list)-1].End())
			}
			handled := map[ast.Node]bool{}
			stmts := func(list []ast.Stmt) {
				for i, s := range list {
					as, ok := s.(*ast.AssignStmt)
					if !ok || len(as.Rhs) != 1 || len(as.Lhs) != 2 {
						continue
					}
					c, to := readerOf(as.Rhs[0])
					if c == nil {
						continue
					}
					errID, ok := as.Lhs[1].(*ast.Ident)
					if !ok {
						continue
					}
					if errID.Name == "_" {
						put(as.Lhs[0].End(), as.Lhs[1].End(), "")
						put(c.Fun.Pos(), c.End(), to+"("+tname(c.Pos())+", "+args(c, to)+")")
						handled[c] = true
						continue
					}
					err := w.info.Defs[errID]
					defined := err != nil
					if err == nil {
						err = w.info.Uses[errID]
					}
					if i+1 >= len(list) || !isNilCheck(list[i+1], err) {
						note(as.Pos(), "no check of the error follows")
						continue
					}
					handled[c] = true
					op := as.Tok.String()
					if as.Tok == token.DEFINE {
						x, ok := as.Lhs[0].(*ast.Ident)
						if ok && x.Name != "_" && w.info.Defs[x] == nil {
							op = "="
						}
					}
					put(as.Pos(), list[i+1].End(), src(as.Lhs[0].Pos(), as.Lhs[0].End())+" "+op+" "+to+"("+tname(c.Pos())+", "+args(c, to)+")")
					if !defined {
						continue
					}
					// the variable err now has no declaration: give it one where it is next assigned
					for _, later := range list[i+2:] {
						la, ok := later.(*ast.AssignStmt)
						uses := false
						ast.Inspect(later, func(n ast.Node) bool {
							if id, ok := n.(*ast.Ident); ok && (w.info.Uses[id] == err) {
								uses = true
							}
							return true
						})
						if !uses {
							continue
						}
						plain := ok
						if ok {
							for _, l := range la.Lhs {
								id, isID := l.(*ast.Ident)
								if !isID || (id.Name != "_" && w.info.Uses[id] != err && w.info.Defs[id] == nil) {
									plain = false
								}
							}
							for _, r := range la.Rhs {
								ast.Inspect(r, func(n ast.Node) bool {
									if id, ok := n.(*ast.Ident); ok && w.info.Uses[id] == err {
										plain = false
									}
									return true
								})
							}
						}
						if plain && la.Tok == token.ASSIGN {
							// another converted read takes care of itself
							if rc, _ := readerOf(la.Rhs[0]); rc == nil || len(la.Rhs) != 1 {
								put(la.TokPos, la.TokPos+1, ":=")
							}
						} else if !plain {
							note(later.Pos(), "err needs a declaration")
						}
						break
					}
				}
			}
			visit = func(n ast.Node) {
				ast.Inspect(n, func(x ast.Node) bool {
					switch x := x.(type) {
					case *ast.FuncLit:
						k := pushParams(x.Type)
						stmts(x.Body.List)
						for _, s := range x.Body.List {
							visit(s)
						}
						tnames = tnames[:len(tnames)-k]
						return false
					case *ast.BlockStmt:
						if x != fd.Body {
							stmts(x.List)
						}
					case *ast.CaseClause:
						stmts(x.Body)
					case *ast.CallExpr:
						if c, _ := readerOf(x); c != nil && !handled[c] {
							note(c.Pos(), "by hand: %s", src(c.Pos(), c.End()))
						}
						if id, ok := x.Fun.(*ast.Ident); ok {
							if to, ok := wrappers[id.Name]; ok {
								put(id.Pos(), id.End(), to)
							}
						}
					}
					return true
				})
			}
			k := pushParams(fd.Type)
			stmts(fd.Body.List)
			visit(fd.Body)
			tnames = tnames[:len(tnames)-k]
		}
	}
	for name, es := range edits {
		sort.SliceStable(es, func(i, j int) bool { return es[i].from < es[j].from })
		b := sources[name]
		if b == nil {
			b, _ = os.ReadFile(name)
		}
		var out strings.Builder
		at := 0
		for _, e := range es {
			if e.from < at {
				fmt.Printf("%s: an edit inside another at byte %d: %q\n", name, e.from, e.with)
				continue
			}
			out.Write(b[at:e.from])
			out.WriteString(e.with)
			at = e.to
		}
		out.Write(b[at:])
		if err := os.WriteFile(name, []byte(out.String()), 0o644); err != nil {
			panic(err)
		}
	}
}
