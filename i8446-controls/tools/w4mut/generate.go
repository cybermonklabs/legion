package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

type source struct {
	path string
	body []byte
	file *ast.File
}
type function struct {
	src  *source
	decl *ast.FuncDecl
	key  string
}
type program struct {
	fs      *token.FileSet
	sources []*source
	funcs   []*function
}
type patch struct {
	Start, End int
	Text       string
}
type mutation struct {
	ID, Kind, File, Site, Change string
	Line                         int
	Body                         []byte
	Patches                      []patch
}
type site struct {
	fn    *function
	block *ast.BlockStmt
	index int
	call  *ast.CallExpr
}

func parseSources(inputs map[string][]byte) (*program, error) {
	p := &program{fs: token.NewFileSet()}
	names := make([]string, 0, len(inputs))
	for s := range inputs {
		names = append(names, s)
	}
	sort.Strings(names)
	for _, path := range names {
		f, err := parser.ParseFile(p.fs, path, inputs[path], parser.ParseComments)
		if err != nil {
			return nil, err
		}
		s := &source{path, inputs[path], f}
		p.sources = append(p.sources, s)
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := fn.Name.Name
			if fn.Recv != nil {
				r := fn.Recv.List[0].Type
				if star, ok := r.(*ast.StarExpr); ok {
					r = star.X
				}
				if id, ok := r.(*ast.Ident); ok {
					key = id.Name + "." + key
				}
			}
			p.funcs = append(p.funcs, &function{s, fn, key})
		}
	}
	return p, nil
}
func (p *program) text(fn *function, n ast.Node) string {
	return string(fn.src.body[p.fs.Position(n.Pos()).Offset:p.fs.Position(n.End()).Offset])
}
func callName(c *ast.CallExpr) string {
	switch x := c.Fun.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	}
	return ""
}
func mainCall(s ast.Stmt) *ast.CallExpr {
	switch x := s.(type) {
	case *ast.IfStmt:
		if x.Init != nil {
			return mainCall(x.Init)
		}
		if c, ok := x.Cond.(*ast.CallExpr); ok {
			return c
		}
	case *ast.AssignStmt:
		for _, e := range x.Rhs {
			if c, ok := e.(*ast.CallExpr); ok {
				return c
			}
		}
	case *ast.ReturnStmt:
		for _, e := range x.Results {
			if c, ok := e.(*ast.CallExpr); ok {
				return c
			}
		}
	case *ast.ExprStmt:
		if c, ok := x.X.(*ast.CallExpr); ok {
			return c
		}
	}
	return nil
}
func (p *program) sites() []site {
	var out []site
	for _, fn := range p.funcs {
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			b, ok := n.(*ast.BlockStmt)
			if !ok {
				return true
			}
			for i, s := range b.List {
				c := mainCall(s)
				if c != nil && (callName(c) == "checkEnvelopePayload" || callName(c) == "checkPayload") {
					out = append(out, site{fn, b, i, c})
				}
			}
			return true
		})
	}
	return out
}
func (p *program) bounds(fn *function, n ast.Node) (int, int) {
	start := p.fs.Position(n.Pos()).Offset
	end := p.fs.Position(n.End()).Offset
	for start > 0 && fn.src.body[start-1] != '\n' {
		start--
	}
	if end < len(fn.src.body) && fn.src.body[end] == '\n' {
		end++
	}
	return start, end
}
func apply(head []byte, edits []patch) ([]byte, error) {
	es := append([]patch(nil), edits...)
	sort.SliceStable(es, func(i, j int) bool { return es[i].Start < es[j].Start })
	var out bytes.Buffer
	at := 0
	for _, e := range es {
		if e.Start < at || e.End < e.Start || e.End > len(head) {
			return nil, fmt.Errorf("overlapping or out-of-range edit")
		}
		out.Write(head[at:e.Start])
		out.WriteString(e.Text)
		at = e.End
	}
	out.Write(head[at:])
	return out.Bytes(), nil
}
func verify(head, body []byte, edits []patch) error {
	want, err := apply(head, edits)
	if err != nil {
		return err
	}
	if !bytes.Equal(want, body) {
		return fmt.Errorf("overlay contains changes outside its single mutation")
	}
	if bytes.Equal(head, body) {
		return fmt.Errorf("mutation has no effect")
	}
	return nil
}
func slug(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
func (p *program) make(s site, kind, detail string, edits []patch) (mutation, error) {
	m := mutation{Kind: kind, File: s.fn.src.path, Site: s.fn.key, Line: p.fs.Position(s.call.Pos()).Line, Change: detail, Patches: edits}
	sum := sha256.Sum256([]byte(m.File + ":" + m.Site + ":" + strconv.Itoa(m.Line) + ":" + kind + ":" + detail))
	m.ID = slug(s.fn.key) + "-" + kind + "-" + fmt.Sprintf("%x", sum[:4])
	if kind == "blocked" {
		return m, nil
	}
	raw, err := apply(s.fn.src.body, edits)
	if err != nil {
		return m, err
	}
	if err = verify(s.fn.src.body, raw, edits); err != nil {
		return m, err
	}
	if _, err := parser.ParseFile(token.NewFileSet(), m.File, raw, 0); err != nil {
		return m, fmt.Errorf("%s: %w", m.ID, err)
	}
	m.Body = raw
	return m, nil
}
func hasReturn(s ast.Stmt) bool {
	found := false
	ast.Inspect(s, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if _, ok := n.(*ast.ReturnStmt); ok {
			found = true
		}
		return true
	})
	return found
}
func builtin(c *ast.CallExpr) bool {
	switch callName(c) {
	case "make", "len", "cap", "new", "append", "copy", "delete", "close", "min", "max", "clear":
		return true
	}
	return false
}
func gate(list []ast.Stmt, i int) (int, *ast.CallExpr) {
	s := list[i]
	c := mainCall(s)
	if c == nil || builtin(c) {
		return i, nil
	}
	switch s.(type) {
	case *ast.IfStmt:
		if !hasReturn(s) {
			return i, nil
		}
	case *ast.ReturnStmt:
	case *ast.AssignStmt:
		if i+1 >= len(list) || !hasReturn(list[i+1]) {
			return i, nil
		}
		if g, ok := list[i+1].(*ast.IfStmt); ok && g.Init == nil && mainCall(g) == nil {
			if a, ok := s.(*ast.AssignStmt); ok {
				if b, ok := g.Cond.(*ast.BinaryExpr); ok && b.Op == token.NEQ {
					if id, ok := b.X.(*ast.Ident); ok {
						for _, lhs := range a.Lhs {
							if x, ok := lhs.(*ast.Ident); ok && x.Name == id.Name {
								return i + 1, c
							}
						}
					}
				}
			}
		}
	default:
		return i, nil
	}
	return i, c
}
func (p *program) isDeadline(c *ast.CallExpr) bool {
	if callName(c) == "expired" {
		return true
	}
	for _, fn := range p.funcs {
		if fn.decl.Name.Name != callName(c) {
			continue
		}
		direct := false
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			if _, ok := n.(*ast.CallExpr); ok {
				return true
			}
			id, ok := n.(*ast.Ident)
			if ok && id.Name == "ErrWindowDeadline" {
				direct = true
			}
			return true
		})
		if direct && callName(c) != "pinToSend" {
			return true
		}
	}
	return false
}
func identifiers(n ast.Node) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			out[id.Name] = true
		}
		return true
	})
	return out
}
func (p *program) dependency(s site, target int) string {
	reads := identifiers(s.call)
	list := s.block.List
	for i := target; i < s.index; i++ {
		var reason string
		ast.Inspect(list[i], func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, lhs := range a.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && reads[id.Name] {
					reason = fmt.Sprintf("%s defined at %s:%d", id.Name, s.fn.src.path, p.fs.Position(a.Pos()).Line)
					return false
				}
				if sel, ok := lhs.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && reads[id.Name] {
						reason = fmt.Sprintf("%s updated at %s:%d", p.text(s.fn, sel), s.fn.src.path, p.fs.Position(a.Pos()).Line)
						return false
					}
				}
			}
			return reason == ""
		})
		if reason != "" {
			return reason
		}
	}
	return ""
}
func (p *program) release(s site, from, to int) string {
	var vars []string
	for i := from; i <= to; i++ {
		a, ok := s.block.List[i].(*ast.AssignStmt)
		if !ok || len(a.Lhs) == 0 {
			continue
		}
		c := mainCall(a)
		if c == nil {
			continue
		}
		if callName(c) == "ChanSubscribe" || callName(c) == "SubscribeSync" || callName(c) == "Subscribe" {
			vars = append(vars, p.text(s.fn, a.Lhs[0]))
		}
	}
	out := ""
	for i := len(vars) - 1; i >= 0; i-- {
		out += "\t\t_ = " + vars[i] + ".Unsubscribe()\n"
	}
	return out
}
func (p *program) checkText(s site, release string) string {
	return p.withRelease(s.fn, s.block.List[s.index], release)
}

// withRelease is stmt's text, with release written first in its body when stmt is an if.
func (p *program) withRelease(fn *function, stmt ast.Stmt, release string) string {
	a, b := p.bounds(fn, stmt)
	text := string(fn.src.body[a:b])
	if release == "" {
		return text
	}
	g, ok := stmt.(*ast.IfStmt)
	if !ok {
		return text
	}
	at := p.fs.Position(g.Body.Lbrace).Offset - a + 1
	rest := text[at:]
	if !strings.HasPrefix(rest, "\n") {
		return text[:at] + "\n" + release + rest
	}
	return text[:at] + "\n" + strings.TrimSuffix(release, "\n") + rest
}

// verdict is the index of the statement that returns the size verdict a check saves
// (`name := check(...)` ... `if name != nil { return ... }`), or -1 where the check returns its own.
func (p *program) verdict(s site) int {
	a, ok := s.block.List[s.index].(*ast.AssignStmt)
	if !ok || len(a.Lhs) != 1 {
		return -1
	}
	name, ok := a.Lhs[0].(*ast.Ident)
	if !ok {
		return -1
	}
	for i := s.index + 1; i < len(s.block.List); i++ {
		g, ok := s.block.List[i].(*ast.IfStmt)
		if !ok || g.Init != nil || !hasReturn(g) {
			continue
		}
		c, ok := g.Cond.(*ast.BinaryExpr)
		if !ok || c.Op != token.NEQ {
			continue
		}
		if x, ok := c.X.(*ast.Ident); ok && x.Name == name.Name {
			if y, ok := c.Y.(*ast.Ident); ok && y.Name == "nil" {
				return i
			}
		}
	}
	return -1
}
func (p *program) move(s site, target, end int, before bool, kind string) (mutation, error) {
	start, stop := p.bounds(s.fn, s.block.List[s.index])
	ta, tb := p.bounds(s.fn, s.block.List[target])
	if end != target {
		_, tb = p.bounds(s.fn, s.block.List[end])
	}
	detail := fmt.Sprintf("%s %s:%d %s", map[bool]string{true: "before", false: "after"}[before], s.fn.src.path, p.fs.Position(s.block.List[target].Pos()).Line, p.text(s.fn, mainCall(s.block.List[target])))
	if before {
		if reason := p.dependency(s, target); reason != "" {
			return p.make(s, "blocked", detail+"; "+reason, nil)
		}
	}
	at := tb
	if before {
		at = ta
	}
	release := ""
	if !before {
		release = p.release(s, s.index+1, end)
	}
	text := p.checkText(s, release)
	edits := []patch{{start, stop, ""}}
	// A check that saves its verdict for a later return takes that return with it when the move
	// passes it, or the mutant would not build.
	if v := p.verdict(s); !before && v > s.index && v < target {
		va, vb := p.bounds(s.fn, s.block.List[v])
		text += p.withRelease(s.fn, s.block.List[v], release)
		edits = append(edits, patch{va, vb, ""})
	}
	if !before {
		if ret, ok := s.block.List[target].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			c, ok := ret.Results[0].(*ast.CallExpr)
			if !ok {
				return mutation{}, fmt.Errorf("return target is not a call")
			}
			count := 0
			if s.fn.decl.Type.Results != nil {
				for _, r := range s.fn.decl.Type.Results.List {
					n := len(r.Names)
					if n == 0 {
						n = 1
					}
					count += n
				}
			}
			var names []string
			for i := range count {
				name := fmt.Sprintf("mutationResult%d", i)
				if strings.Contains(string(s.fn.src.body), name) {
					return mutation{}, fmt.Errorf("result name collision %s", name)
				}
				names = append(names, name)
			}
			replacement := "\t" + strings.Join(names, ", ") + " := " + p.text(s.fn, c) + "\n" + text + "\treturn " + strings.Join(names, ", ") + "\n"
			edits = append(edits, patch{ta, tb, replacement})
			return p.make(s, kind, detail, edits)
		}
	}
	edits = append(edits, patch{at, at, text})
	return p.make(s, kind, detail, edits)
}
func (p *program) headerKeys(expr ast.Expr, fn *function, seen map[string]bool) map[string]bool {
	out := map[string]bool{}
	merge := func(m map[string]bool) {
		for k := range m {
			out[k] = true
		}
	}
	key := fn.key + ":" + p.text(fn, expr)
	if seen[key] {
		return out
	}
	seen[key] = true
	defer delete(seen, key)
	switch x := expr.(type) {
	case *ast.UnaryExpr:
		merge(p.headerKeys(x.X, fn, seen))
	case *ast.CompositeLit:
		typ := p.text(fn, x.Type)
		for _, el := range x.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if typ == "nats.Header" {
				out[p.text(fn, kv.Key)] = true
			} else if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Header" {
				merge(p.headerKeys(kv.Value, fn, seen))
			}
		}
	case *ast.Ident:
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, lhs := range a.Lhs {
				if i >= len(a.Rhs) {
					continue
				}
				if id, ok := lhs.(*ast.Ident); ok && id.Name == x.Name {
					merge(p.headerKeys(a.Rhs[i], fn, seen))
				}
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Header" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == x.Name {
						merge(p.headerKeys(a.Rhs[i], fn, seen))
					}
				}
			}
			return true
		})
		paramIndex := 0
		for _, field := range fn.decl.Type.Params.List {
			for _, id := range field.Names {
				if id.Name == x.Name {
					for _, caller := range p.funcs {
						ast.Inspect(caller.decl.Body, func(n ast.Node) bool {
							c, ok := n.(*ast.CallExpr)
							if ok && callName(c) == fn.decl.Name.Name && paramIndex < len(c.Args) {
								merge(p.headerKeys(c.Args[paramIndex], caller, seen))
							}
							return true
						})
					}
				}
				paramIndex++
			}
		}
	case *ast.CallExpr:
		if callName(x) == "Clone" && len(x.Args) > 0 {
			merge(p.headerKeys(x.Args[0], fn, seen))
		}
		for _, callee := range p.funcs {
			if callee.decl.Name.Name != callName(x) {
				continue
			}
			ast.Inspect(callee.decl.Body, func(n ast.Node) bool {
				if r, ok := n.(*ast.ReturnStmt); ok {
					for _, e := range r.Results {
						merge(p.headerKeys(e, callee, seen))
					}
				}
				return true
			})
		}
	}
	ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if ok && callName(c) == "Set" && len(c.Args) > 0 {
			key := p.text(fn, c.Args[0])
			if strings.HasSuffix(key, "Hdr") || strings.HasSuffix(key, "Header") {
				out[key] = true
			}
		}
		return true
	})
	return out
}
func (p *program) drop(s site, key string) (mutation, error) {
	msg := s.call.Args[len(s.call.Args)-1]
	arg := p.text(s.fn, msg)
	weighed := "func() *nats.Msg { copy := *" + arg + "; copy.Header = make(nats.Header, len(" + arg + ".Header)); for key, value := range " + arg + ".Header { if key != " + key + " { copy.Header[key] = value } }; return &copy }()"
	a := p.fs.Position(msg.Pos()).Offset
	b := p.fs.Position(msg.End()).Offset
	return p.make(s, "drop-header", "weigh without "+key, []patch{{a, b, weighed}})
}
func (p *program) deadlineFirst(s site, target int) (mutation, error) {
	gate, ok := s.block.List[target].(*ast.IfStmt)
	if !ok || len(gate.Body.List) == 0 {
		return p.make(s, "blocked", "deadline read cannot carry a guarded pinned check", nil)
	}
	recv := ""
	if s.fn.decl.Recv != nil {
		recv = s.fn.decl.Recv.List[0].Names[0].Name
	}
	if recv == "" {
		return p.make(s, "blocked", "deadline swap lacks a pinned receiver", nil)
	}
	guard := recv + ".lifeEnded() != nil"
	msg := s.call.Args[len(s.call.Args)-1]
	needed := identifiers(msg)
	var selected []ast.Stmt
	for i := s.index - 1; i > target; i-- {
		st := s.block.List[i]
		take := false
		if a, ok := st.(*ast.AssignStmt); ok {
			for _, lhs := range a.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && needed[id.Name] {
					take = true
				}
			}
		}
		if g, ok := st.(*ast.IfStmt); ok && g.Init == nil && !hasReturn(g) {
			for id := range identifiers(g) {
				if needed[id] {
					take = true
				}
			}
		}
		if take {
			prefix := []ast.Stmt{st}
			for id := range identifiers(st) {
				needed[id] = true
			}
			if i+1 < s.index {
				if g, ok := s.block.List[i+1].(*ast.IfStmt); ok && g.Init == nil && hasReturn(g) {
					already := false
					for _, v := range selected {
						already = already || v == g
					}
					if !already {
						prefix = append(prefix, g)
					}
				}
			}
			selected = append(prefix, selected...)
		}
	}
	var body strings.Builder
	body.WriteString("\n\t\tif " + guard + " {\n")
	for _, st := range selected {
		body.WriteString(p.text(s.fn, st))
		body.WriteByte('\n')
	}
	body.WriteString(p.text(s.fn, s.block.List[s.index]))
	if v := p.verdict(s); v > s.index {
		body.WriteByte('\n')
		body.WriteString(p.text(s.fn, s.block.List[v]))
	}
	body.WriteString("\n\t\t}\n")
	at := p.fs.Position(gate.Body.Lbrace).Offset + 1
	return p.make(s, "swap-deadline", fmt.Sprintf("size verdict before %s on an already pinned window; earlier move blocked by message/pin definitions", p.text(s.fn, mainCall(gate))), []patch{{at, at, body.String()}})
}
func (p *program) sharedPrecedence(s site) (mutation, bool, error) {
	assignment, ok := s.block.List[s.index].(*ast.AssignStmt)
	if !ok || len(assignment.Lhs) != 1 {
		return mutation{}, false, nil
	}
	name, ok := assignment.Lhs[0].(*ast.Ident)
	if !ok {
		return mutation{}, false, nil
	}
	for _, statement := range s.block.List[s.index+1:] {
		if gate, ok := statement.(*ast.IfStmt); ok {
			if call := mainCall(gate); call != nil && p.isDeadline(call) {
				at, _ := p.bounds(s.fn, statement)
				m, err := p.make(s, "swap-deadline", "return the saved size verdict before the following deadline read", []patch{{at, at, "\tif " + name.Name + " != nil { return " + name.Name + " }\n"}})
				return m, true, err
			}
		}
	}
	return mutation{}, false, nil
}
func generate(p *program) ([]mutation, error) {
	var out []mutation
	seen := map[string]bool{}
	add := func(m mutation, err error) error {
		if err != nil {
			return err
		}
		sum := sha256.Sum256(m.Body)
		key := m.File + fmt.Sprintf("%x", sum)
		if m.Kind == "blocked" {
			key = m.ID
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, m)
		}
		return nil
	}
	for _, s := range p.sites() {
		if s.fn.key == "window.checkPayload" {
			m, ok, err := p.sharedPrecedence(s)
			if err != nil {
				return nil, err
			}
			if ok {
				if err := add(m, nil); err != nil {
					return nil, err
				}
			}
			continue
		}
		list := s.block.List
		for i := s.index - 1; i >= 0; i-- {
			end, c := gate(list, i)
			if c == nil {
				continue
			}
			if end >= s.index {
				continue
			}
			if p.isDeadline(c) {
				if err := add(p.deadlineFirst(s, i)); err != nil {
					return nil, err
				}
				continue
			}
			if err := add(p.move(s, i, end, true, "move-before")); err != nil {
				return nil, err
			}
			break
		}
		for i := s.index + 1; i < len(list); i++ {
			end, c := gate(list, i)
			if c == nil {
				continue
			}
			kind := "move-after"
			if p.isDeadline(c) {
				kind = "swap-deadline"
			}
			if err := add(p.move(s, i, end, false, kind)); err != nil {
				return nil, err
			}
			if kind != "swap-deadline" {
				break
			}
		}
		// The nearest earlier deadline remains a precedence claim even across a pin gate.
		for i := s.index - 1; i >= 0; i-- {
			_, c := gate(list, i)
			if c != nil && p.isDeadline(c) {
				if err := add(p.deadlineFirst(s, i)); err != nil {
					return nil, err
				}
				break
			}
		}
		keys := p.headerKeys(s.call.Args[len(s.call.Args)-1], s.fn, map[string]bool{})
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, key := range sorted {
			if err := add(p.drop(s, key)); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
