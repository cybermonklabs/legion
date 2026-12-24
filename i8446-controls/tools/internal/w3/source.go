package w3

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"sort"
	"strconv"
	"strings"
)

type Item struct {
	ID, PR, File, Decl, Kind, Label, Row, Table, Text, Before, After string
	Ordinal, OldLine, NewLine, Hunk, GlobalHunk                      int
	Deleted, Check                                                   bool
}

func Norm(s string) string { return strings.Join(strings.Fields(s), " ") }

// OrderedIn reports whether the statement list holds text between the neighbours it had; a
// neighbour the list no longer holds constrains nothing.
func OrderedIn(list []string, text, before, after string) bool {
	text, before, after = Norm(text), Norm(before), Norm(after)
	index := func(want string) []int {
		var at []int
		for i, s := range list {
			if Norm(s) == want {
				at = append(at, i)
			}
		}
		return at
	}
	befores, afters := index(before), index(after)
	for _, i := range index(text) {
		ok := before == "" || len(befores) == 0 || befores[0] < i
		ok = ok && (after == "" || len(afters) == 0 || afters[len(afters)-1] > i)
		if ok {
			return true
		}
	}
	return false
}

// Unit is one unit of a file. For a statement, skip holds the lines strictly inside the bodies of
// function literals it contains, which are units of their own, so an edit there is not an edit of
// the statement around it.
type Unit struct {
	Decl, Kind, Label, Row, Table, Text, Before, After string
	Start, End                                         int
	Check                                              bool
	pos, end                                           token.Pos
	skip                                               [][2]int
}

type Source struct {
	Set   *token.FileSet
	AST   *ast.File
	Data  []byte
	Units []Unit
	Decls map[string]Decl
}

type Decl struct {
	Name, Header, Text string
	Start, End         int
	Node               ast.Node
}

// TypeIndex maps a package's type names to their declared types, so a table whose element type is
// declared in another file of the package is still read as a table.
type TypeIndex map[string]ast.Expr

func Receiver(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.StarExpr:
		return Receiver(x.X)
	case *ast.IndexExpr:
		return Receiver(x.X)
	case *ast.IndexListExpr:
		return Receiver(x.X)
	case *ast.SelectorExpr:
		return Receiver(x.X) + "." + x.Sel.Name
	}
	return ""
}

func FuncName(f *ast.FuncDecl) string {
	if f.Recv != nil && len(f.Recv.List) > 0 {
		return Receiver(f.Recv.List[0].Type) + "." + f.Name.Name
	}
	return f.Name.Name
}

func CallName(c *ast.CallExpr) string {
	switch x := c.Fun.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	}
	return ""
}

// testingValue reports whether x is a variable declared with a type of package testing, such as a
// test's t. A method called on it is testing's, so its name says nothing about the module.
func testingValue(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok || id.Obj == nil {
		return false
	}
	var typ ast.Expr
	switch d := id.Obj.Decl.(type) {
	case *ast.Field:
		typ = d.Type
	case *ast.ValueSpec:
		typ = d.Type
	}
	if s, ok := typ.(*ast.StarExpr); ok {
		typ = s.X
	}
	sel, ok := typ.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "testing"
}

// importNames maps each package name a file's imports bind to the name its package declares,
// taken as the import path's last element.
func importNames(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		parts := strings.Split(p, "/")
		last := parts[len(parts)-1]
		if _, err := strconv.Atoi(strings.TrimPrefix(last, "v")); err == nil && strings.HasPrefix(last, "v") && len(parts) > 1 {
			last = parts[len(parts)-2]
		}
		pkg := strings.TrimSuffix(strings.TrimPrefix(last, "go-"), ".go")
		local := pkg
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local != "_" && local != "." {
			out[local] = pkg
		}
	}
	return out
}

var builtins = map[string]bool{"append": true, "cap": true, "clear": true, "close": true, "complex": true, "copy": true, "delete": true, "imag": true, "len": true, "make": true, "max": true, "min": true, "new": true, "panic": true, "print": true, "println": true, "real": true, "recover": true}

// callKey is the name an assertion-helper set holds a call's target under: "pkg:<package>.<name>"
// for a function of an imported package, the bare name otherwise, and "" for a method of a value
// declared with a testing type or a builtin no declaration of the file shadows.
func callKey(c *ast.CallExpr, imports map[string]string) string {
	switch x := c.Fun.(type) {
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Obj == nil {
			if pkg, ok := imports[id.Name]; ok {
				return "pkg:" + pkg + "." + x.Sel.Name
			}
		}
		if testingValue(x.X) {
			return ""
		}
	case *ast.Ident:
		if x.Obj == nil && builtins[x.Name] {
			return ""
		}
	}
	return CallName(c)
}

// directAssertion is a call of Fatal, Fatalf, Errorf or Error on a value, such as t.Fatalf or a rig's
// r.t.Errorf; fmt.Errorf and log.Fatal are calls of packages, not of a test's value.
func directAssertion(c *ast.CallExpr, imports map[string]string) bool {
	x, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if id, ok := x.X.(*ast.Ident); ok && id.Obj == nil {
		if _, ok := imports[id.Name]; ok {
			return false
		}
	}
	name := x.Sel.Name
	return name == "Fatal" || name == "Fatalf" || name == "Errorf" || (name == "Error" && len(c.Args) > 0)
}

// AssertionCall resolves a call by name only: without a module importer an ambiguous name counts as
// an assertion rather than being dropped. A function of an imported package is resolved within that
// package, and a method of a value declared with a testing type is testing's.
func AssertionCall(c *ast.CallExpr, helpers map[string]bool, imports map[string]string) bool {
	if directAssertion(c, imports) {
		return true
	}
	key := callKey(c, imports)
	return key != "" && helpers[key]
}

func containsAssertion(n ast.Node, helpers map[string]bool, imports map[string]string) bool {
	if n == nil {
		return false
	}
	found := false
	ast.Inspect(n, func(child ast.Node) bool {
		if found {
			return false
		}
		if _, ok := child.(*ast.FuncLit); ok {
			return false
		}
		if c, ok := child.(*ast.CallExpr); ok && AssertionCall(c, helpers, imports) {
			found = true
		}
		return true
	})
	return found
}

func ParseSource(name string, data []byte, helpers map[string]bool) (*Source, error) {
	return ParseSourceWith(name, data, helpers, nil)
}

func rangeVar(r *ast.RangeStmt) string {
	if id, ok := r.Value.(*ast.Ident); ok && id.Name != "_" {
		return id.Name
	}
	if id, ok := r.Key.(*ast.Ident); ok && id.Name != "_" {
		return id.Name
	}
	return ""
}

// rowValue is the composite literal a table element holds, through a map key and an address-of.
func rowValue(e ast.Expr) *ast.CompositeLit {
	if kv, ok := e.(*ast.KeyValueExpr); ok {
		e = kv.Value
	}
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	c, _ := e.(*ast.CompositeLit)
	return c
}

func rowLabel(n ast.Node) string {
	label := ""
	ast.Inspect(n, func(n ast.Node) bool {
		if label != "" {
			return false
		}
		if x, ok := n.(*ast.BasicLit); ok && x.Kind == token.STRING {
			label, _ = strconv.Unquote(x.Value)
			return false
		}
		return true
	})
	return label
}

// elementField is the expression an element gives field, by key or by position.
func elementField(c *ast.CompositeLit, fields []string, field string) (ast.Expr, bool) {
	for i, el := range c.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if Receiver(kv.Key) == field {
				return kv.Value, true
			}
			continue
		}
		if i < len(fields) && fields[i] == field {
			return el, true
		}
	}
	return nil, false
}

func isNilLiteral(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

func ParseSourceWith(name string, data []byte, helpers map[string]bool, types TypeIndex) (*Source, error) {
	s := &Source{Set: token.NewFileSet(), Data: data, Decls: map[string]Decl{}}
	f, err := parser.ParseFile(s.Set, name, data, parser.ParseComments|parser.AllErrors)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	s.AST = f
	line := func(p token.Pos) int { return s.Set.Position(p).Line }
	text := func(a, b token.Pos) string { return string(data[s.Set.Position(a).Offset:s.Set.Position(b).Offset]) }
	local := TypeIndex{}
	for k, v := range types {
		local[k] = v
	}
	addDecl := func(name string, n ast.Node, end token.Pos) {
		s.Decls[name] = Decl{Name: name, Header: text(n.Pos(), end), Text: text(n.Pos(), n.End()), Start: line(n.Pos()), End: line(n.End()), Node: n}
	}
	for _, n := range f.Decls {
		switch x := n.(type) {
		case *ast.FuncDecl:
			end := x.End()
			if x.Body != nil {
				end = x.Body.Lbrace
			}
			addDecl(FuncName(x), x, end)
		case *ast.GenDecl:
			for _, spec := range x.Specs {
				switch v := spec.(type) {
				case *ast.TypeSpec:
					local[v.Name.Name] = v.Type
					addDecl(v.Name.Name, v, v.End())
				case *ast.ValueSpec:
					for _, id := range v.Names {
						addDecl(id.Name, v, v.End())
					}
				case *ast.ImportSpec:
					key := v.Path.Value
					if v.Name != nil {
						key = v.Name.Name
					}
					addDecl("import:"+key, v, v.End())
				}
			}
		}
	}
	owner := func(pos token.Pos) string {
		at := line(pos)
		best, span := "file", int(^uint(0)>>1)
		for _, d := range s.Decls {
			if d.Start <= at && at <= d.End && d.End-d.Start < span {
				best, span = d.Name, d.End-d.Start
			}
		}
		return best
	}
	addUnit := func(u Unit) {
		u.Start, u.End = line(u.pos), line(u.end)
		s.Units = append(s.Units, u)
	}
	for _, c := range f.Comments {
		o := owner(c.Pos())
		if o == "file" {
			nearest := int(^uint(0) >> 1)
			for _, d := range s.Decls {
				if d.Start >= line(c.End()) && d.Start < nearest {
					nearest, o = d.Start, d.Name
				}
			}
		}
		addUnit(Unit{Decl: o, Kind: "comment", Text: text(c.Pos(), c.End()), pos: c.Pos(), end: c.End()})
	}
	isTest := strings.HasSuffix(name, "_test.go")
	imports := importNames(f)

	var structFields func(t ast.Expr, depth int) ([]string, bool)
	structFields = func(t ast.Expr, depth int) ([]string, bool) {
		if depth > 8 {
			return nil, false
		}
		switch x := t.(type) {
		case *ast.StructType:
			var names []string
			for _, field := range x.Fields.List {
				if len(field.Names) == 0 {
					embedded := Receiver(field.Type)
					if i := strings.LastIndex(embedded, "."); i >= 0 {
						embedded = embedded[i+1:]
					}
					names = append(names, embedded)
					continue
				}
				for _, id := range field.Names {
					names = append(names, id.Name)
				}
			}
			return names, true
		case *ast.StarExpr:
			return structFields(x.X, depth+1)
		case *ast.Ident:
			if def, ok := local[x.Name]; ok {
				return structFields(def, depth+1)
			}
		}
		return nil, false
	}
	var elementType func(t ast.Expr, depth int) (ast.Expr, bool)
	elementType = func(t ast.Expr, depth int) (ast.Expr, bool) {
		if depth > 8 {
			return nil, false
		}
		switch x := t.(type) {
		case *ast.ArrayType:
			return x.Elt, true
		case *ast.MapType:
			return x.Value, true
		case *ast.Ident:
			if def, ok := local[x.Name]; ok {
				return elementType(def, depth+1)
			}
		}
		return nil, false
	}

	type rowSpan struct {
		label, table string
		pos, end     token.Pos
	}
	var rows []rowSpan
	tables := map[*ast.CompositeLit][]string{}
	tableNames := map[*ast.CompositeLit]string{}
	ranged := map[*ast.CompositeLit]bool{}
	// boundLiteral is the table literal an identifier was assigned, so a range over that identifier
	// expands over the literal's elements.
	boundLiteral := func(e ast.Expr) *ast.CompositeLit {
		if c, ok := e.(*ast.CompositeLit); ok {
			return c
		}
		id, ok := e.(*ast.Ident)
		if !ok || id.Obj == nil {
			return nil
		}
		switch d := id.Obj.Decl.(type) {
		case *ast.AssignStmt:
			for i, lhs := range d.Lhs {
				if l, ok := lhs.(*ast.Ident); ok && l.Name == id.Name && i < len(d.Rhs) {
					c, _ := d.Rhs[i].(*ast.CompositeLit)
					return c
				}
			}
		case *ast.ValueSpec:
			for i, n := range d.Names {
				if n.Name == id.Name && i < len(d.Values) {
					c, _ := d.Values[i].(*ast.CompositeLit)
					return c
				}
			}
		}
		return nil
	}
	if isTest {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.RangeStmt:
				if c, ok := x.X.(*ast.CompositeLit); ok {
					ranged[c] = true
					tableNames[c] = rangeVar(x)
				} else if c := boundLiteral(x.X); c != nil {
					ranged[c] = true
				}
			case *ast.AssignStmt:
				if len(x.Lhs) == len(x.Rhs) {
					for i, rhs := range x.Rhs {
						if c, ok := rhs.(*ast.CompositeLit); ok {
							if id, ok := x.Lhs[i].(*ast.Ident); ok {
								tableNames[c] = id.Name
							}
						}
					}
				}
			case *ast.ValueSpec:
				for i, v := range x.Values {
					if c, ok := v.(*ast.CompositeLit); ok && i < len(x.Names) {
						tableNames[c] = x.Names[i].Name
					}
				}
			}
			return true
		})
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CompositeLit)
			if !ok || c.Type == nil {
				return true
			}
			elem, ok := elementType(c.Type, 0)
			if !ok {
				return true
			}
			fields, isStruct := structFields(elem, 0)
			if !isStruct && !ranged[c] {
				return true
			}
			tables[c] = fields
			for _, e := range c.Elts {
				if rowValue(e) == nil && !ranged[c] {
					continue
				}
				label := rowLabel(e)
				addUnit(Unit{Decl: owner(e.Pos()), Kind: "row", Label: label, Table: tableNames[c], Text: text(e.Pos(), e.End()), Check: true, pos: e.Pos(), end: e.End()})
				rows = append(rows, rowSpan{label, tableNames[c], e.Pos(), e.End()})
			}
			return true
		})

		// A sub-row is a row a loop appends; it gives one item per element of each ranged table its
		// guards read, and of the innermost enclosing range.
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			stack = append(stack, n)
			a, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			isRowAppend := false
			for _, rhs := range a.Rhs {
				call, ok := rhs.(*ast.CallExpr)
				if !ok || CallName(call) != "append" || len(call.Args) < 2 || call.Ellipsis.IsValid() {
					continue
				}
				for _, arg := range call.Args[1:] {
					if rowValue(arg) != nil {
						isRowAppend = true
					}
				}
			}
			if !isRowAppend {
				return true
			}
			type loop struct {
				r      *ast.RangeStmt
				guards []ast.Expr
			}
			var loops []loop
			for i := 0; i+1 < len(stack); i++ {
				switch x := stack[i].(type) {
				case *ast.RangeStmt:
					if stack[i+1] == x.Body {
						loops = append(loops, loop{r: x})
					}
				case *ast.IfStmt:
					if len(loops) > 0 && (stack[i+1] == x.Body || stack[i+1] == x.Else) {
						for k := range loops {
							loops[k].guards = append(loops[k].guards, x.Cond)
							if init, ok := x.Init.(*ast.AssignStmt); ok {
								loops[k].guards = append(loops[k].guards, init.Rhs...)
							}
						}
					}
				}
			}
			if len(loops) == 0 {
				return true
			}
			type dimension struct {
				table    string
				labels   []string
				excluded []bool
			}
			var dims []dimension
			for k, l := range loops {
				v := rangeVar(l.r)
				deps := map[string]map[string]bool{}
				for changed := true; changed; {
					changed = false
					ast.Inspect(l.r.Body, func(n ast.Node) bool {
						as, ok := n.(*ast.AssignStmt)
						if !ok || len(as.Lhs) != len(as.Rhs) {
							return true
						}
						for i, lhs := range as.Lhs {
							id, ok := lhs.(*ast.Ident)
							if !ok {
								continue
							}
							ast.Inspect(as.Rhs[i], func(n ast.Node) bool {
								add := func(field string) {
									if deps[id.Name] == nil {
										deps[id.Name] = map[string]bool{}
									}
									if !deps[id.Name][field] {
										deps[id.Name][field] = true
										changed = true
									}
								}
								switch x := n.(type) {
								case *ast.SelectorExpr:
									if root, ok := x.X.(*ast.Ident); ok && root.Name == v && v != "" {
										add(x.Sel.Name)
									}
								case *ast.Ident:
									for field := range deps[x.Name] {
										add(field)
									}
								}
								return true
							})
						}
						return true
					})
				}
				read := map[string]bool{}
				for _, g := range l.guards {
					ast.Inspect(g, func(n ast.Node) bool {
						switch x := n.(type) {
						case *ast.SelectorExpr:
							if root, ok := x.X.(*ast.Ident); ok && root.Name == v && v != "" {
								read[x.Sel.Name] = true
							}
						case *ast.Ident:
							for field := range deps[x.Name] {
								read[field] = true
							}
						}
						return true
					})
				}
				if len(read) == 0 && k != len(loops)-1 {
					continue
				}
				literal := boundLiteral(l.r.X)
				if literal == nil {
					dims = append(dims, dimension{table: text(l.r.X.Pos(), l.r.X.End()), labels: []string{"range " + text(l.r.X.Pos(), l.r.X.End())}, excluded: []bool{false}})
					continue
				}
				d := dimension{table: tableNames[literal]}
				if d.table == "" {
					d.table = text(l.r.X.Pos(), l.r.X.End())
				}
				for _, e := range literal.Elts {
					d.labels = append(d.labels, rowLabel(e))
					all := len(read) > 0
					c := rowValue(e)
					for field := range read {
						if c == nil {
							all = false
							break
						}
						value, ok := elementField(c, tables[literal], field)
						if !ok || !isNilLiteral(value) {
							all = false
						}
					}
					d.excluded = append(d.excluded, all)
				}
				dims = append(dims, d)
			}
			var names []string
			for _, d := range dims {
				names = append(names, d.table)
			}
			var expand func(k int, labels []string)
			expand = func(k int, labels []string) {
				if k == len(dims) {
					addUnit(Unit{Decl: owner(a.Pos()), Kind: "subrow", Label: strings.Join(labels, " / "), Table: strings.Join(names, "/"), Text: text(a.Pos(), a.End()), Check: true, pos: a.Pos(), end: a.End()})
					return
				}
				for i, label := range dims[k].labels {
					if !dims[k].excluded[i] {
						expand(k+1, append(append([]string(nil), labels...), label))
					}
				}
			}
			expand(0, nil)
			return true
		})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		stmt, ok := n.(ast.Stmt)
		if !ok {
			return true
		}
		switch stmt.(type) {
		case *ast.BlockStmt, *ast.EmptyStmt:
			return true
		}
		end := stmt.End()
		switch x := stmt.(type) {
		case *ast.IfStmt:
			end = x.Body.Lbrace
		case *ast.RangeStmt:
			end = x.Body.Lbrace
		case *ast.ForStmt:
			end = x.Body.Lbrace
		case *ast.SwitchStmt:
			end = x.Body.Lbrace
		case *ast.TypeSwitchStmt:
			end = x.Body.Lbrace
		case *ast.SelectStmt:
			end = x.Body.Lbrace
		case *ast.CaseClause:
			end = x.Colon
		case *ast.CommClause:
			end = x.Colon
		case *ast.LabeledStmt:
			end = x.Colon
		}
		var bodies []*ast.BlockStmt
		ast.Inspect(stmt, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok {
				if fl.Body.Rbrace < end {
					bodies = append(bodies, fl.Body)
				}
				return false
			}
			return true
		})
		var own strings.Builder
		var skip [][2]int
		at := stmt.Pos()
		for _, body := range bodies {
			own.WriteString(text(at, body.Lbrace+1))
			own.WriteString("…")
			at = body.Rbrace
			if line(body.Rbrace)-line(body.Lbrace) > 1 {
				skip = append(skip, [2]int{line(body.Lbrace) + 1, line(body.Rbrace) - 1})
			}
		}
		own.WriteString(text(at, end))
		kind, check := "stmt", false
		if isTest {
			ast.Inspect(stmt, func(n ast.Node) bool {
				if n != stmt {
					if _, ok := n.(*ast.BlockStmt); ok {
						return false
					}
					if _, ok := n.(*ast.FuncLit); ok {
						return false
					}
				}
				if c, ok := n.(*ast.CallExpr); ok {
					if AssertionCall(c, helpers, imports) {
						kind, check = "assert", true
					}
					if x, ok := c.Fun.(*ast.SelectorExpr); ok && x.Sel.Name == "Run" && len(c.Args) == 2 {
						kind, check = "run", true
					}
				}
				return true
			})
		}
		addUnit(Unit{Decl: owner(stmt.Pos()), Kind: kind, Text: own.String(), Check: check, pos: stmt.Pos(), end: end, skip: skip})
		return true
	})
	for i := range s.Units {
		u := &s.Units[i]
		if u.Kind == "subrow" {
			continue
		}
		best := -1
		for k, r := range rows {
			if r.pos <= u.pos && u.end <= r.end && !(r.pos == u.pos && r.end == u.end) {
				if best < 0 || r.end-r.pos < rows[best].end-rows[best].pos {
					best = k
				}
			}
		}
		if best >= 0 {
			u.Row = rows[best].label
			if u.Table == "" {
				u.Table = rows[best].table
			}
		}
	}
	sort.SliceStable(s.Units, func(i, j int) bool {
		a, b := s.Units[i], s.Units[j]
		if a.Start != b.Start {
			return a.Start < b.Start
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Label < b.Label
	})
	byDecl := map[string][]int{}
	for i, u := range s.Units {
		if u.Kind == "stmt" || u.Kind == "assert" || u.Kind == "run" {
			byDecl[u.Decl] = append(byDecl[u.Decl], i)
		}
	}
	for _, idx := range byDecl {
		for k, i := range idx {
			if k > 0 {
				s.Units[i].Before = s.Units[idx[k-1]].Text
			}
			if k+1 < len(idx) {
				s.Units[i].After = s.Units[idx[k+1]].Text
			}
		}
	}
	return s, nil
}

func hit(changes map[int]int, start, end int) int {
	return hitUnit(changes, Unit{Start: start, End: end})
}

func hitUnit(changes map[int]int, u Unit) int {
	for n := u.Start; n <= u.End; n++ {
		inside := false
		for _, s := range u.skip {
			if s[0] <= n && n <= s[1] {
				inside = true
			}
		}
		if h := changes[n]; h != 0 && !inside {
			return h
		}
	}
	return 0
}

func statementKind(kind string) bool { return kind == "stmt" || kind == "assert" || kind == "run" }

// unitTexts holds, per declaration, the normalised text of each statement unit.
func unitTexts(s *Source) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, u := range s.Units {
		if !statementKind(u.Kind) {
			continue
		}
		if out[u.Decl] == nil {
			out[u.Decl] = map[string]bool{}
		}
		out[u.Decl][Norm(u.Text)] = true
	}
	return out
}

func ExtractFile(pr, name string, old, new []byte, removed, added map[int]int, helpers map[string]bool, global map[int]int) ([]Item, error) {
	return ExtractFileWith(pr, name, old, new, removed, added, helpers, nil, nil, global)
}

func ExtractFileWith(pr, name string, old, new []byte, removed, added map[int]int, helpers map[string]bool, oldTypes, newTypes TypeIndex, global map[int]int) ([]Item, error) {
	var items []Item
	emit := func(u Unit, h int, deleted bool) {
		it := Item{PR: pr, File: name, Decl: u.Decl, Kind: u.Kind, Label: u.Label, Row: u.Row, Table: u.Table, Text: u.Text, Before: u.Before, After: u.After, Hunk: h, GlobalHunk: global[h], Deleted: deleted, Check: u.Check}
		if deleted {
			it.OldLine = u.Start
			it.Kind += "-"
		} else {
			it.NewLine = u.Start
		}
		items = append(items, it)
	}
	if !strings.HasSuffix(name, ".go") {
		paragraphs := func(data []byte, changes map[int]int, deleted bool, other []byte) {
			start := 1
			lines := strings.Split(string(data), "\n")
			for i := 0; i <= len(lines); i++ {
				if i < len(lines) && strings.TrimSpace(lines[i]) != "" {
					continue
				}
				if i >= start {
					txt := strings.Join(lines[start-1:i], "\n")
					if h := hit(changes, start, i); h != 0 && (!deleted || !bytes.Contains(other, []byte(txt))) {
						emit(Unit{Decl: "document", Kind: "paragraph", Text: txt, Start: start, End: i}, h, deleted)
					}
				}
				start = i + 2
			}
		}
		paragraphs(new, added, false, old)
		paragraphs(old, removed, true, new)
	} else {
		a, b := &Source{Decls: map[string]Decl{}}, &Source{Decls: map[string]Decl{}}
		var err error
		if len(old) > 0 {
			if a, err = ParseSourceWith(name, old, helpers, oldTypes); err != nil {
				return nil, err
			}
		}
		if len(new) > 0 {
			if b, err = ParseSourceWith(name, new, helpers, newTypes); err != nil {
				return nil, err
			}
		}
		for _, d := range b.Decls {
			before, ok := a.Decls[d.Name]
			if !ok || Norm(before.Header) != Norm(d.Header) {
				if h := hit(added, d.Start, d.End); h != 0 {
					kind := "declaration"
					if ok {
						kind = "declaration-change"
					}
					emit(Unit{Decl: d.Name, Kind: kind, Text: d.Header, Start: d.Start, End: d.End}, h, false)
				}
			}
		}
		for _, d := range a.Decls {
			if _, ok := b.Decls[d.Name]; !ok {
				if h := hit(removed, d.Start, d.End); h != 0 {
					emit(Unit{Decl: d.Name, Kind: "declaration", Text: d.Header, Start: d.Start, End: d.End}, h, true)
				}
			}
		}
		for _, u := range b.Units {
			if h := hitUnit(added, u); h != 0 {
				emit(u, h, false)
			}
		}
		kept := unitTexts(b)
		for _, u := range a.Units {
			if h := hitUnit(removed, u); h != 0 {
				if statementKind(u.Kind) && kept[u.Decl][Norm(u.Text)] {
					continue
				}
				body := ""
				if d, ok := b.Decls[u.Decl]; ok {
					body = d.Text
				}
				if !strings.Contains(Norm(body), Norm(u.Text)) {
					emit(u, h, true)
				}
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Hunk != b.Hunk {
			return a.Hunk < b.Hunk
		}
		if a.Deleted != b.Deleted {
			return a.Deleted
		}
		la, lb := a.NewLine+a.OldLine, b.NewLine+b.OldLine
		if la != lb {
			return la < lb
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Label < b.Label
	})
	ord := map[string]int{}
	for i := range items {
		it := &items[i]
		key := it.Decl + "|" + it.Kind
		ord[key]++
		it.Ordinal = ord[key]
		it.ID = fmt.Sprintf("%s|%s|%s|%s|%04d", pr, path.Clean(name), it.Decl, it.Kind, it.Ordinal)
	}
	return items, nil
}
