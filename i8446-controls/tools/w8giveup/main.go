// Command w8giveup lists the give-up class of ruling d2a4003e. Its waits are every testwait wait
// (Until, Receive, Holds, Eventually and their kin), every call of a test helper that hands a
// callback of its caller to such a wait or calls it in a loop, and every hand-written wait loop or
// select, in the Go files a change touches. For each, it prints every call that its callback, its
// loop, a local closure or test helper they call, or a goroutine that feeds its channel makes on a
// value bounded by the give-up (a context that ends there, one a struct field holds, a deadline or
// arm made from it, or a client whose requests it bounds), where the call's failure fails the
// test, is sent to a channel or is read some other way; and each channel value the wait takes, as
// its own value or a read in its callback or loop, that a goroutine made on such a value
// ("value"), that a struct field carries ("value-field") or that its function was handed
// ("value-param"). Each printed line is one to judge: a failure at or after the give-up must
// report the wait's give-up, an earlier failure fails at once. A wait in a file the change does
// not touch is printed as "out" only where the failing call is in a changed file. It reads git
// objects and runs no build, resolving calls by name, so a method is matched by its name among the
// test side's methods: the listing may hold calls that are not reached, never fewer than are.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path"
	"sort"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

const module, moduleDir = "github.com/sjawhar/envoy", "packages/envoy"

// waits are the testwait functions that wait until the test's give-up, or within a span of it,
// and call back into the test or read a channel a test goroutine feeds.
var waits = map[string]bool{"Until": true, "UntilChanged": true, "UntilPolling": true, "Eventually": true,
	"Receive": true, "ReceiveInHelper": true, "Returns": true, "Next": true, "Holds": true,
	"HoldsOnChange": true, "WithinPolling": true, "Quiet": true}

// channelWaits are the waits whose value comes from a channel a goroutine feeds.
var channelWaits = map[string]bool{"Receive": true, "ReceiveInHelper": true, "Quiet": true}

// inWait are the helpers whose own failure at or after the give-up is handed back to the wait.
var inWait = map[string]bool{"doInWait": true, "callListenerInWait": true, "callInWait": true,
	"tradeInWait": true, "StoredOnInWait": true, "failIfReturnedWithin": true, "readKeptRoleCopyOrError": true,
	"requireNotAcknowledged": true}

// giveUpValues are the functions whose value the give-up bounds: what is left before it, its
// moment, and an arm that ends there.
var giveUpValues = map[string]bool{"UntilGiveUp": true, "GiveUpAt": true, "BoundArm": true}

// boundOptions are the helpers whose options bound a client's requests at the give-up.
var boundOptions = map[string]bool{"Answered": true, "AnsweredOnTheWallClock": true, "Held": true, "answered": true}

// ctxFields are the struct fields assigned a value the give-up bounds anywhere in the packages
// read, so a read of one (s.flushes) is such a value too.
var ctxFields = map[string]bool{}

type funcRef struct {
	decl *ast.FuncDecl
	pkg  *pkg
	file string
}

type pkg struct {
	dir     string
	files   map[string]*ast.File
	imports map[string]map[string]string // file -> alias -> import path
	funcs   map[string][]funcRef         // name (function or method) -> declarations
}

type lister struct {
	repo    *gitobj.Repo
	head    string
	fset    *token.FileSet
	listing map[string][]string // dir -> .go files at head
	pkgs    map[string]*pkg     // dir -> package (test files included)
	creates map[*ast.FuncDecl]int
	helpers map[*ast.FuncDecl]int
	changed map[string]bool
	rows    []row
	printed map[string]bool
}

type row struct {
	scope, waitAt, kind, chain, siteAt, site, hint string
}

// visit carries one wait's scan: the wait, its function's body (for local closures) and the
// declarations and closures already followed on this path.
type visit struct {
	scope, waitAt, kind string
	outer               *ast.BlockStmt
	seen                map[ast.Node]bool
}

func main() {
	repoDir := flag.String("repo", "", "repository to read")
	head := flag.String("head", "", "head commit")
	base := flag.String("base", "", "merge base")
	flag.Parse()
	if *repoDir == "" || *head == "" || *base == "" {
		fmt.Fprintln(os.Stderr, "usage: w8giveup -repo <dir> -head <sha> -base <merge base>")
		os.Exit(2)
	}
	if err := run(*repoDir, *head, *base); err != nil {
		fmt.Fprintln(os.Stderr, "w8giveup:", err)
		os.Exit(1)
	}
}

func run(repoDir, head, base string) error {
	r, err := gitobj.Open(repoDir)
	if err != nil {
		return err
	}
	defer r.Close()
	l := &lister{repo: r, head: head, fset: token.NewFileSet(), listing: map[string][]string{}, pkgs: map[string]*pkg{},
		creates: map[*ast.FuncDecl]int{}, helpers: map[*ast.FuncDecl]int{}, changed: map[string]bool{}, printed: map[string]bool{}}
	names, err := r.Git("diff", "--no-ext-diff", "--name-only", base, head, "--", moduleDir)
	if err != nil {
		return err
	}
	dirs := map[string]bool{}
	for _, name := range strings.Split(strings.TrimSpace(names), "\n") {
		if strings.HasSuffix(name, ".go") {
			l.changed[name] = true
			dirs[path.Dir(name)] = true
		}
	}
	all, err := r.Git("ls-tree", "-r", "-z", "--name-only", head, "--", moduleDir)
	if err != nil {
		return err
	}
	for _, name := range strings.Split(all, "\x00") {
		if strings.HasSuffix(name, ".go") {
			l.listing[path.Dir(name)] = append(l.listing[path.Dir(name)], name)
			// Every directory with tests: a wait outside the change is listed where it reaches a
			// failing call of a changed file.
			if strings.HasSuffix(name, "_test.go") {
				dirs[path.Dir(name)] = true
			}
		}
	}
	sorted := make([]string, 0, len(dirs))
	for dir := range dirs {
		sorted = append(sorted, dir)
	}
	sort.Strings(sorted)
	for _, dir := range sorted {
		if _, err := l.load(dir); err != nil {
			return err
		}
	}
	for _, dir := range sorted {
		p := l.pkgs[dir]
		files := make([]string, 0, len(p.files))
		for name := range p.files {
			files = append(files, name)
		}
		sort.Strings(files)
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") || l.changed[name] {
				l.scanFile(p, name)
			}
		}
	}
	fmt.Printf("# w8giveup\thead=%s\tbase=%s\twaits in changed files and every call they make on a give-up context\n", head, base)
	fmt.Println("scope\twait\tkind\tvia\tsite\tcall\thint")
	counts := map[string]int{}
	for _, row := range l.rows {
		fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\t%s\n", row.scope, row.waitAt, row.kind, row.chain, row.siteAt, row.site, row.hint)
		counts[row.scope+" "+row.hint]++
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Printf("# %s: %d\n", key, counts[key])
	}
	return nil
}

// load parses every Go file of dir at the head, test files included, indexed by function name.
func (l *lister) load(dir string) (*pkg, error) {
	if p, ok := l.pkgs[dir]; ok {
		return p, nil
	}
	p := &pkg{dir: dir, files: map[string]*ast.File{}, imports: map[string]map[string]string{}, funcs: map[string][]funcRef{}}
	l.pkgs[dir] = p
	for _, name := range l.listing[dir] {
		body, err := l.repo.File(l.head, name)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(l.fset, name, body, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		p.files[name] = f
		aliases := map[string]string{}
		for _, spec := range f.Imports {
			ip := strings.Trim(spec.Path.Value, `"`)
			alias := path.Base(ip)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			aliases[alias] = ip
		}
		p.imports[name] = aliases
		// A field of the test side assigned a give-up value, from a call or a name the function
		// bound to one, is such a value wherever it is read.
		if strings.HasSuffix(name, "_test.go") || strings.Contains(path.Base(dir), "test") {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				names := l.ctxNames(fd.Body, aliases, nil)
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					switch node := n.(type) {
					case *ast.KeyValueExpr:
						if key, ok := node.Key.(*ast.Ident); ok && isCtx(node.Value, aliases, names) {
							ctxFields[key.Name] = true
						}
					case *ast.AssignStmt:
						for i, lhs := range node.Lhs {
							if sel, ok := lhs.(*ast.SelectorExpr); ok && i < len(node.Rhs) && isCtx(node.Rhs[i], aliases, names) {
								ctxFields[sel.Sel.Name] = true
							}
						}
					}
					return true
				})
			}
		}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				p.funcs[fd.Name.Name] = append(p.funcs[fd.Name.Name], funcRef{fd, p, name})
			}
		}
	}
	return p, nil
}

func (l *lister) at(pos token.Pos) string {
	position := l.fset.Position(pos)
	return strings.TrimPrefix(position.Filename, moduleDir+"/") + ":" + fmt.Sprint(position.Line)
}

func (l *lister) text(n ast.Node) string {
	var b strings.Builder
	_ = printer.Fprint(&b, l.fset, n)
	s := strings.Join(strings.Fields(b.String()), " ")
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

func (l *lister) add(r row) {
	key := r.scope + "\t" + r.waitAt + "\t" + r.kind + "\t" + r.siteAt
	if l.printed[key] {
		return
	}
	l.printed[key] = true
	l.rows = append(l.rows, r)
}

func unwrap(fun ast.Expr) ast.Expr {
	switch f := fun.(type) {
	case *ast.IndexExpr:
		return f.X
	case *ast.IndexListExpr:
		return f.X
	}
	return fun
}

// waitName returns the testwait wait a call makes, or "".
func waitName(call *ast.CallExpr, aliases map[string]string) string {
	sel, ok := unwrap(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || aliases[id.Name] != module+"/internal/testwait" || !waits[sel.Sel.Name] {
		return ""
	}
	return sel.Sel.Name
}

func calleeName(call *ast.CallExpr) string {
	switch f := unwrap(call.Fun).(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// scanFile finds each wait, each hand-written wait loop and each hand-written select in one file.
func (l *lister) scanFile(p *pkg, name string) {
	f := p.files[name]
	scope := "in"
	if !l.changed[name] {
		scope = "out"
	}
	aliases := p.imports[name]
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		ctx := l.ctxNames(fd.Body, aliases, ctxParams(fd.Type, aliases))
		covered := map[*ast.SelectStmt]bool{}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				kind := waitName(node, aliases)
				if kind == "" {
					for _, ref := range l.resolve(p, name, node) {
						if l.waitHelper(ref) {
							kind = "via " + ref.decl.Name.Name
							break
						}
					}
				}
				if kind != "" {
					l.wait(p, name, fd, node, kind, ctx, scope)
				}
			case *ast.ForStmt:
				if handWrittenWait(node) {
					ast.Inspect(node, func(m ast.Node) bool {
						if s, ok := m.(*ast.SelectStmt); ok {
							covered[s] = true
						}
						return true
					})
					where := l.at(node.Pos())
					v := visit{scope, where, "loop", fd.Body, map[ast.Node]bool{}}
					// The loop's header calls too: a read in its post statement repeats each turn.
					l.sites(p, name, loopBlock(node), ctx, v, fd.Name.Name, 0)
					l.reads(p, name, fd, node, where, "loop", ctx, scope)
				}
			case *ast.SelectStmt:
				if !covered[node] && timedSelect(node) {
					where := l.at(node.Pos())
					v := visit{scope, where, "select", fd.Body, map[ast.Node]bool{}}
					l.sites(p, name, &ast.BlockStmt{List: []ast.Stmt{node}}, ctx, v, fd.Name.Name, 0)
					l.reads(p, name, fd, node, where, "select", ctx, scope)
				}
			}
			return true
		})
	}
}

// loopBlock holds a for loop's init, condition, post and body as one block, for a scan of every
// call the loop makes.
func loopBlock(loop *ast.ForStmt) *ast.BlockStmt {
	var list []ast.Stmt
	if loop.Init != nil {
		list = append(list, loop.Init)
	}
	if loop.Cond != nil {
		list = append(list, &ast.ExprStmt{X: loop.Cond})
	}
	if loop.Post != nil {
		list = append(list, loop.Post)
	}
	return &ast.BlockStmt{List: append(list, loop.Body)}
}

// timedSelect reports whether a select outside a loop waits by hand: one of its cases ends it on a
// timer, a deadline or a context's end.
func timedSelect(s *ast.SelectStmt) bool {
	for _, clause := range s.Body.List {
		cc, ok := clause.(*ast.CommClause)
		if !ok || cc.Comm == nil {
			continue
		}
		found := false
		ast.Inspect(cc.Comm, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				switch calleeName(node) {
				case "After", "Done", "Tick":
					found = true
				}
			case *ast.SelectorExpr:
				if node.Sel.Name == "C" {
					found = true
				}
			case *ast.Ident:
				if node.Name == "deadline" || node.Name == "timeout" {
					found = true
				}
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// ctxParams returns the names of a function's context.Context parameters, which its callers in
// a wait hand a give-up context.
func ctxParams(ft *ast.FuncType, aliases map[string]string) map[string]bool {
	names := map[string]bool{}
	if ft.Params == nil {
		return names
	}
	for _, field := range ft.Params.List {
		sel, ok := field.Type.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if id, ok := sel.X.(*ast.Ident); ok && aliases[id.Name] == "context" && sel.Sel.Name == "Context" {
			for _, n := range field.Names {
				names[n.Name] = true
			}
		}
	}
	return names
}

// handWrittenWait reports whether a for loop waits by hand: it reads the clock, a deadline or a
// context's end, or selects.
func handWrittenWait(loop *ast.ForStmt) bool {
	found := false
	ast.Inspect(loop, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectStmt:
			found = true
		case *ast.Ident:
			if node.Name == "deadline" {
				found = true
			}
		case *ast.SelectorExpr:
			if id, ok := node.X.(*ast.Ident); ok && id.Name == "time" && (node.Sel.Name == "Now" || node.Sel.Name == "Sleep" || node.Sel.Name == "Since") {
				found = true
			}
		}
		return !found
	})
	return found
}

// waitHelper reports whether a test-side function hands one of its function parameters to a
// testwait wait or to another wait helper, calls it in a loop, or runs it on a goroutine of its
// own while it waits.
func (l *lister) waitHelper(ref funcRef) bool {
	switch l.helpers[ref.decl] {
	case 1:
		return true
	case 2, 3:
		return false
	}
	l.helpers[ref.decl] = 3
	params := map[string]bool{}
	if ref.decl.Type.Params != nil {
		for _, field := range ref.decl.Type.Params.List {
			if _, ok := field.Type.(*ast.FuncType); ok {
				for _, n := range field.Names {
					params[n.Name] = true
				}
			}
		}
	}
	found := false
	if len(params) > 0 {
		aliases := ref.pkg.imports[ref.file]
		ast.Inspect(ref.decl.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				handsParam := false
				for _, arg := range node.Args {
					if id, ok := arg.(*ast.Ident); ok && params[id.Name] {
						handsParam = true
					}
					// A callback of the wait's own that calls the parameter hands it on too.
					if lit, ok := arg.(*ast.FuncLit); ok {
						ast.Inspect(lit.Body, func(m ast.Node) bool {
							if c, ok := m.(*ast.CallExpr); ok {
								if id, ok := c.Fun.(*ast.Ident); ok && params[id.Name] {
									handsParam = true
								}
							}
							return !handsParam
						})
					}
				}
				if handsParam && waitName(node, aliases) != "" {
					found = true
				}
				if handsParam && !found {
					for _, next := range l.resolve(ref.pkg, ref.file, node) {
						if next.decl != ref.decl && l.waitHelper(next) {
							found = true
						}
					}
				}
			case *ast.GoStmt:
				// A parameter the goroutine calls or hands on, in a helper that waits: the wait
				// waits on what the callback does.
				ast.Inspect(node, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok && params[id.Name] && hasWait(ref.decl.Body, aliases) {
						found = true
					}
					return !found
				})
			case *ast.ForStmt:
				ast.Inspect(node, func(m ast.Node) bool {
					if c, ok := m.(*ast.CallExpr); ok {
						if id, ok := c.Fun.(*ast.Ident); ok && params[id.Name] {
							found = true
						}
					}
					return !found
				})
			}
			return !found
		})
	}
	if found {
		l.helpers[ref.decl] = 1
	} else {
		l.helpers[ref.decl] = 2
	}
	return found
}

// hasWait reports whether body makes a testwait wait.
func hasWait(body *ast.BlockStmt, aliases map[string]string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && waitName(call, aliases) != "" {
			found = true
		}
		return !found
	})
	return found
}

// wait lists one wait's callbacks, the goroutines that feed its channel, and, for a Receive or a
// Returns, the wait itself where its value is made on a give-up context; and the channels its
// callbacks read (reads).
func (l *lister) wait(p *pkg, file string, fd *ast.FuncDecl, call *ast.CallExpr, kind string, ctx map[string]bool, scope string) {
	where := l.at(call.Pos())
	aliases := p.imports[file]
	v := visit{scope, where, kind, fd.Body, map[ast.Node]bool{}}
	for _, arg := range call.Args {
		switch a := arg.(type) {
		case *ast.FuncLit:
			l.sites(p, file, a.Body, ctx, v, fd.Name.Name, 0)
			l.reads(p, file, fd, a.Body, where, kind, ctx, scope)
			if kind == "Returns" && l.usesCtx(p, file, a.Body, ctx) {
				l.value(scope, where, kind, fd.Name.Name, call, l.at(a.Pos()))
			}
		case *ast.Ident:
			if a.Name == "t" || ctx[a.Name] {
				continue
			}
			for _, ref := range p.funcs[a.Name] {
				if ref.decl.Recv == nil {
					l.sites(ref.pkg, ref.file, ref.decl.Body, l.ctxNames(ref.decl.Body, ref.pkg.imports[ref.file], nil), v, fd.Name.Name+">"+a.Name, 1)
				}
			}
			if lit := literalOf(fd.Body, a.Name); lit != nil {
				l.sites(p, file, lit.Body, ctx, v, fd.Name.Name+">"+a.Name, 0)
				l.reads(p, file, fd, lit.Body, where, kind, ctx, scope)
			}
			for _, g := range feeders(fd.Body, a.Name) {
				vs := v
				vs.kind = kind + "-source"
				l.sites(p, file, g.Call.Fun.(*ast.FuncLit).Body, ctx, vs, fd.Name.Name+">go", 0)
				if channelWaits[kind] && l.usesCtx(p, file, g.Call.Fun.(*ast.FuncLit).Body, ctx) {
					l.value(scope, where, kind, fd.Name.Name+">go", call, l.at(g.Pos()))
				}
			}
			// A channel a helper returned into the variable.
			if channelWaits[kind] {
				for _, init := range initializers(fd.Body, a.Name) {
					l.channelFrom(p, file, fd, where, call, kind, ctx, scope, init)
				}
			}
		case *ast.CallExpr:
			if channelWaits[kind] && waitName(a, aliases) == "" {
				l.channelFrom(p, file, fd, where, call, kind, ctx, scope, a)
			}
		case *ast.SelectorExpr:
			// A channel a struct holds, fed by code this scan cannot follow, product code included
			// (a socket a check closes on an arm that ends at the give-up).
			if channelWaits[kind] && scope == "in" {
				l.add(row{scope, where, kind + "-value", fd.Name.Name, l.at(a.Pos()), l.text(call), "value-field"})
			}
		}
	}
}

// reads lists the channels a wait's callback, loop or select reads (a receive, a select case, a
// len of a channel, or a channel handed to a helper) as a channel wait's own channel is listed.
func (l *lister) reads(p *pkg, file string, fd *ast.FuncDecl, body ast.Node, where, kind string, ctx map[string]bool, scope string) {
	if scope != "in" {
		return
	}
	params := chanParams(fd.Type)
	v := visit{scope, where, kind + "-read", fd.Body, map[ast.Node]bool{}}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.GoStmt:
			return false // a goroutine of the callback feeds a channel; it reads none for the wait
		case *ast.UnaryExpr:
			if node.Op == token.ARROW {
				l.channel(p, file, fd, v, node.X, ctx, params)
			}
		case *ast.CallExpr:
			name := calleeName(node)
			for _, arg := range node.Args {
				id, ok := arg.(*ast.Ident)
				if !ok || id.Name == "t" {
					continue
				}
				if params[id.Name] && (name == "len" || name == "cap") || len(feeders(fd.Body, id.Name)) > 0 {
					l.channel(p, file, fd, v, id, ctx, params)
				}
			}
		}
		return true
	})
}

// channel lists one channel a wait reads: the failing calls of the goroutines that feed it, and a
// value line where a goroutine makes its value on a give-up value ("value"), a helper returns it
// (channelFrom), a struct field carries it ("value-field"), or the wait's function was handed it
// ("value-param").
func (l *lister) channel(p *pkg, file string, fd *ast.FuncDecl, v visit, ch ast.Expr, ctx map[string]bool, params map[string]bool) {
	switch c := ch.(type) {
	case *ast.ParenExpr:
		l.channel(p, file, fd, v, c.X, ctx, params)
	case *ast.Ident:
		for _, g := range feeders(fd.Body, c.Name) {
			vs := v
			vs.kind = v.kind + "-source"
			body := g.Call.Fun.(*ast.FuncLit).Body
			l.sites(p, file, body, ctx, vs, fd.Name.Name+">go", 0)
			if l.usesCtx(p, file, body, ctx) {
				l.value(v.scope, v.waitAt, v.kind, fd.Name.Name+">go", ch, l.at(g.Pos()))
			}
		}
		for _, init := range initializers(fd.Body, c.Name) {
			l.channelFrom(p, file, fd, v.waitAt, ch, v.kind, ctx, v.scope, init)
		}
		if params[c.Name] {
			l.add(row{v.scope, v.waitAt, v.kind + "-value", fd.Name.Name, l.at(c.Pos()), l.text(ch), "value-param"})
		}
	case *ast.SelectorExpr:
		if c.Sel.Name != "C" { // a timer's or ticker's channel carries the time
			l.add(row{v.scope, v.waitAt, v.kind + "-value", fd.Name.Name, l.at(c.Pos()), l.text(ch), "value-field"})
		}
	case *ast.CallExpr:
		switch calleeName(c) {
		case "After", "Done", "Tick", "Held":
			return
		}
		l.channelFrom(p, file, fd, v.waitAt, ch, v.kind, ctx, v.scope, c)
	}
}

// chanParams returns the names of a function's channel parameters.
func chanParams(ft *ast.FuncType) map[string]bool {
	names := map[string]bool{}
	if ft.Params == nil {
		return names
	}
	for _, field := range ft.Params.List {
		if _, ok := field.Type.(*ast.ChanType); ok {
			for _, n := range field.Names {
				names[n.Name] = true
			}
		}
	}
	return names
}

// channelFrom lists a channel a wait at where reads (read) whose channel a helper call returns,
// where the helper is handed a give-up context (or a request that carries one) or makes one.
func (l *lister) channelFrom(p *pkg, file string, fd *ast.FuncDecl, where string, read ast.Node, kind string, ctx map[string]bool, scope string, from *ast.CallExpr) {
	aliases := p.imports[file]
	passes := false
	for _, x := range from.Args {
		if isCtx(x, aliases, ctx) || isCarrier(x, aliases, ctx) {
			passes = true
		}
	}
	for _, ref := range l.resolve(p, file, from) {
		if passes || l.makesCtx(ref) {
			l.value(scope, where, kind, fd.Name.Name+">"+ref.decl.Name.Name, read, l.at(from.Pos()))
			return
		}
	}
	if passes {
		l.value(scope, where, kind, fd.Name.Name+">"+calleeName(from), read, l.at(from.Pos()))
	}
}

// initializers returns the calls a name is assigned from in body.
func initializers(body *ast.BlockStmt, name string) []*ast.CallExpr {
	var out []*ast.CallExpr
	ast.Inspect(body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
			for _, lhs := range as.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
					if c, ok := as.Rhs[0].(*ast.CallExpr); ok {
						out = append(out, c)
					}
				}
			}
		}
		return true
	})
	return out
}

// value lists a wait whose value is made on a give-up context; a wait outside the change is listed
// only through a failing call of a changed file, so it gets no such line.
func (l *lister) value(scope, where, kind, chain string, read ast.Node, siteAt string) {
	if scope == "in" {
		l.add(row{scope, where, kind + "-value", chain, siteAt, l.text(read), "value"})
	}
}

// usesCtx reports whether body makes a call on a give-up value, a request that carries one or a
// handle it bounds.
func (l *lister) usesCtx(p *pkg, file string, body *ast.BlockStmt, ctx map[string]bool) bool {
	aliases := p.imports[file]
	names := l.ctxNames(body, aliases, ctx)
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			for _, arg := range call.Args {
				if isCtx(arg, aliases, names) || isCarrier(arg, aliases, names) {
					found = true
				}
			}
			if onBoundHandle(call, names) {
				found = true
			}
			for _, ref := range l.resolve(p, file, call) {
				if l.makesCtx(ref) {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// onBoundHandle reports whether call is a method call on a handle whose requests end at the
// give-up (boundHandle), which ctxNames marks "@" + its name.
func onBoundHandle(call *ast.CallExpr, names map[string]bool) bool {
	sel, ok := unwrap(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && names["@"+id.Name]
}

// boundHandle reports whether e makes a client or handle whose requests end at the give-up: a call
// handed options that bound them there (boundOptions).
func boundHandle(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	for _, arg := range call.Args {
		if c, ok := arg.(*ast.CallExpr); ok && boundOptions[calleeName(c)] {
			return true
		}
	}
	return false
}

// literalOf returns the function literal a name is assigned in body, if any.
func literalOf(body *ast.BlockStmt, name string) *ast.FuncLit {
	var lit *ast.FuncLit
	ast.Inspect(body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			for i, lhs := range as.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == name && i < len(as.Rhs) {
					if fl, ok := as.Rhs[i].(*ast.FuncLit); ok {
						lit = fl
					}
				}
			}
		}
		return lit == nil
	})
	return lit
}

// feeders returns the goroutines (function literals) in body that send on, or are handed, the
// channel.
func feeders(body *ast.BlockStmt, channel string) []*ast.GoStmt {
	var out []*ast.GoStmt
	ast.Inspect(body, func(n ast.Node) bool {
		g, ok := n.(*ast.GoStmt)
		if !ok {
			return true
		}
		lit, ok := g.Call.Fun.(*ast.FuncLit)
		if !ok {
			return true
		}
		uses := false
		ast.Inspect(lit.Body, func(m ast.Node) bool {
			switch node := m.(type) {
			case *ast.SendStmt:
				if id, ok := node.Chan.(*ast.Ident); ok && id.Name == channel {
					uses = true
				}
			case *ast.CallExpr:
				for _, arg := range node.Args {
					if id, ok := arg.(*ast.Ident); ok && id.Name == channel {
						uses = true
					}
				}
			}
			return !uses
		})
		for _, arg := range g.Call.Args {
			if id, ok := arg.(*ast.Ident); ok && id.Name == channel {
				uses = true
			}
		}
		if uses {
			out = append(out, g)
		}
		return true
	})
	return out
}

// ctxNames returns the names in body bound to a value the give-up bounds: given ones, ones assigned
// such a value, or a context derived from such a name, to a fixed point; and a handle whose
// requests it bounds (boundHandle) under its name and "@" + its name, whose method calls count too.
func (l *lister) ctxNames(body *ast.BlockStmt, aliases map[string]string, given map[string]bool) map[string]bool {
	names := map[string]bool{}
	for name := range given {
		names[name] = true
	}
	for changed := true; changed; {
		changed = false
		ast.Inspect(body, func(n ast.Node) bool {
			var lhs, rhs []ast.Expr
			switch node := n.(type) {
			case *ast.AssignStmt:
				lhs, rhs = node.Lhs, node.Rhs
			case *ast.ValueSpec:
				for _, id := range node.Names {
					lhs = append(lhs, id)
				}
				rhs = node.Values
			default:
				return true
			}
			if len(rhs) == 0 {
				return true
			}
			handle := boundHandle(rhs[0])
			if !handle && !isCtx(rhs[0], aliases, names) {
				return true
			}
			if id, ok := lhs[0].(*ast.Ident); ok && id.Name != "_" && !names[id.Name] {
				names[id.Name] = true
				if handle {
					names["@"+id.Name] = true
				}
				changed = true
			}
			return true
		})
	}
	return names
}

// isCtx reports whether e is a value the give-up bounds: testwait.Context, a context of a module
// package's Context helper (testnats.Context) or of a helper named <x>Context (callContext), a
// context whose deadline is the give-up (testwait.GiveUpAt), one derived from any of these, one a
// struct field holds (ctxFields), what is left before the give-up, its moment or an arm that ends
// there (giveUpValues), or a deadline made from one of those (time.Now().Add(left)).
func isCtx(e ast.Expr, aliases map[string]string, names map[string]bool) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return names[x.Name]
	case *ast.ParenExpr:
		return isCtx(x.X, aliases, names)
	case *ast.SelectorExpr:
		return ctxFields[x.Sel.Name]
	case *ast.CallExpr:
		switch f := x.Fun.(type) {
		case *ast.Ident:
			// A package's own Context helper (testnats' Context in testnats), or <x>Context.
			return strings.HasSuffix(f.Name, "Context") || giveUpValues[f.Name]
		case *ast.SelectorExpr:
			if giveUpValues[f.Sel.Name] {
				return true
			}
			if f.Sel.Name == "Add" && len(x.Args) == 1 {
				return isCtx(x.Args[0], aliases, names)
			}
			id, ok := f.X.(*ast.Ident)
			if !ok {
				return false
			}
			switch {
			case strings.HasPrefix(aliases[id.Name], module+"/") && f.Sel.Name == "Context":
				return true
			case aliases[id.Name] == "context" && f.Sel.Name == "WithDeadline" && len(x.Args) == 2 && mentions(x.Args[1], "GiveUpAt"):
				return true
			case strings.HasPrefix(f.Sel.Name, "With") && len(x.Args) > 0:
				// context.With*, or a clock's WithTimeout or WithShownDeadline of a given context.
				for _, arg := range x.Args {
					if isCtx(arg, aliases, names) {
						return true
					}
				}
				return false
			case f.Sel.Name == "Context" && len(x.Args) == 0 && (id.Name == "request" || id.Name == "req" || id.Name == "r"):
				return names["ctx"]
			}
		}
	}
	return false
}

// isCarrier reports whether e is a request that carries a give-up context: one built with it, or
// given it by WithContext.
func isCarrier(e ast.Expr, aliases map[string]string, names map[string]bool) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch calleeName(call) {
	case "WithContext", "NewRequestWithContext":
		for _, arg := range call.Args {
			if isCtx(arg, aliases, names) {
				return true
			}
		}
	}
	return false
}

// mentions reports whether e names an identifier ending in name.
func mentions(e ast.Expr, name string) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && strings.HasSuffix(id.Name, name) {
			found = true
		}
		return !found
	})
	return found
}

// sites prints each call in body that takes a give-up context and whose failure fails the test at
// once, is sent to a channel, is kept in a variable its function does not read, or is read some
// other way; a failure the function returns is judged at its caller, and an ignored one cannot
// fail. It follows local closures of the wait's function and test helpers that are handed such a
// context or make one.
func (l *lister) sites(p *pkg, file string, body *ast.BlockStmt, ctx map[string]bool, v visit, chain string, depth int) {
	if body == nil {
		return
	}
	aliases := p.imports[file]
	ctx = l.ctxNames(body, aliases, ctx)
	parents := parentsOf(body)
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if waitName(call, aliases) != "" && depth > 0 {
			return true // a wait inside a helper is listed where its file is scanned
		}
		passes := map[int]bool{}
		for i, arg := range call.Args {
			if isCtx(arg, aliases, ctx) || isCarrier(arg, aliases, ctx) {
				passes[i] = true
			}
		}
		if onBoundHandle(call, ctx) {
			passes[-1] = true // the call is made on a handle whose requests end at the give-up
		}
		refs := l.resolve(p, file, call)
		makes := false
		for _, ref := range refs {
			if l.makesCtx(ref) {
				makes = true
			}
		}
		if (len(passes) > 0 || makes) && (v.scope == "in" || l.changed[file]) {
			outcome, guarded := outcomeOf(call, parents)
			hint := outcome
			switch {
			case inWait[calleeName(call)]:
				hint = "wait-form"
			case guarded:
				hint = outcome + "-guarded"
			}
			// A call handed the context directly is listed unless its failure is returned or
			// ignored; a call to a helper that makes its own is listed only where its caller fails
			// on it, since the helper's own failures are listed inside it. A failure a wait
			// helper's callback returns goes into the helper, which this scan does not judge, so
			// it is listed too.
			returnsToHelper := outcome == "returns" && depth == 0 && strings.HasPrefix(v.kind, "via ")
			if (len(passes) > 0 && (outcome != "returns" || returnsToHelper) && outcome != "ignored") || outcome == "fails" {
				l.add(row{v.scope, v.waitAt, v.kind, chain, l.at(call.Pos()), l.text(call), hint})
			}
		}
		if depth >= 5 {
			return true
		}
		if id, ok := unwrap(call.Fun).(*ast.Ident); ok && v.outer != nil {
			if lit := literalOf(v.outer, id.Name); lit != nil && !v.seen[lit] {
				v.seen[lit] = true
				l.sites(p, file, lit.Body, ctx, v, chain+">"+id.Name, depth+1)
			}
		}
		for _, ref := range refs {
			if v.seen[ref.decl] {
				continue
			}
			given := map[string]bool{}
			if ref.decl.Type.Params != nil {
				i := 0
				for _, field := range ref.decl.Type.Params.List {
					count := len(field.Names)
					if count == 0 {
						count = 1
					}
					for j := range count {
						if passes[i] && j < len(field.Names) {
							given[field.Names[j].Name] = true
						}
						i++
					}
				}
			}
			if len(given) == 0 && !l.makesCtx(ref) {
				continue
			}
			v.seen[ref.decl] = true
			step := ">" + ref.decl.Name.Name
			if l.changed[ref.file] {
				step += "*" // a function of a changed file
			}
			inner := v
			inner.outer = ref.decl.Body
			l.sites(ref.pkg, ref.file, ref.decl.Body, given, inner, chain+step, depth+1)
		}
		return true
	})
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

// outcomeOf says what a call's failure does in its function: "fails" (it reaches a test failure),
// "returns" (the function hands it to its caller), "sent" (it goes to a channel), "captured" (it is
// kept in a variable of an enclosing function), "ignored" (no result is read), or "other" (read
// some other way, which the rule must judge); and whether the failing branch tells a failure at or
// after the give-up apart.
func outcomeOf(call *ast.CallExpr, parents map[ast.Node]ast.Node) (string, bool) {
	var node ast.Node = call
	for {
		parent := parents[node]
		switch p := parent.(type) {
		case nil:
			return "other", false
		case *ast.ReturnStmt:
			return "returns", false
		case *ast.SendStmt:
			return "sent", false
		case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
			return "ignored", false
		case *ast.IfStmt:
			if node == p.Cond {
				return branchOutcome(p.Body)
			}
		case *ast.AssignStmt:
			return assignedOutcome(p, parents)
		case *ast.ValueSpec:
			return "other", false
		case *ast.CallExpr:
			if isFailure(p) {
				return "fails", false
			}
		case ast.Stmt:
			return "other", false
		}
		node = parent
	}
}

// assignedOutcome follows the variables an assignment of the call binds to the if statements that
// read them: the one whose Init it is (with its else-if chain), or each later if of its block. A
// branch that fails decides; else one that returns; else any other read is "other"; a plain
// assignment no later statement of its block reads keeps the value for an enclosing function.
func assignedOutcome(as *ast.AssignStmt, parents map[ast.Node]ast.Node) (string, bool) {
	vars := map[string]bool{}
	for _, lhs := range as.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
			vars[id.Name] = true
		}
	}
	if len(vars) == 0 {
		return "ignored", false
	}
	reads := func(e ast.Node) bool {
		found := false
		ast.Inspect(e, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && vars[id.Name] {
				found = true
			}
			return !found
		})
		return found
	}
	returns, other := false, false
	var judge func(ifs *ast.IfStmt) (bool, bool)
	judge = func(ifs *ast.IfStmt) (bool, bool) { // fails, guarded
		outcome, guarded := branchOutcome(ifs.Body)
		switch outcome {
		case "fails":
			return true, guarded
		case "returns":
			returns = true
		default:
			other = true
		}
		if next, ok := ifs.Else.(*ast.IfStmt); ok {
			return judge(next)
		}
		if block, ok := ifs.Else.(*ast.BlockStmt); ok {
			if outcome, guarded := branchOutcome(block); outcome == "fails" {
				return true, guarded
			}
		}
		return false, false
	}
	if ifs, ok := parents[as].(*ast.IfStmt); ok && ifs.Init == as {
		if fails, guarded := judge(ifs); fails {
			return "fails", guarded
		}
	} else if block, ok := parents[as].(*ast.BlockStmt); ok {
		for i, stmt := range block.List {
			if stmt != as {
				continue
			}
			for _, next := range block.List[i+1:] {
				if ifs, ok := next.(*ast.IfStmt); ok && reads(ifs.Cond) {
					if fails, guarded := judge(ifs); fails {
						return "fails", guarded
					}
				} else if reads(next) {
					other = true
				}
			}
		}
	} else {
		return "other", false
	}
	switch {
	case returns:
		return "returns", false
	case other:
		return "other", false
	case as.Tok == token.ASSIGN:
		return "captured", false
	}
	return "ignored", false
}

// branchOutcome says what an if body does with the failure it reads.
func branchOutcome(body *ast.BlockStmt) (string, bool) {
	fails, returns, guarded := false, false, false
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if isFailure(node) {
				fails = true
			}
		case *ast.ReturnStmt:
			returns = true
		case *ast.SelectorExpr:
			if node.Sel.Name == "PastGiveUp" || node.Sel.Name == "Deadline" {
				guarded = true
			}
		}
		return true
	})
	switch {
	case fails:
		return "fails", guarded
	case returns:
		return "returns", guarded
	}
	return "other", guarded
}

// isFailure reports whether a call fails the test or the process.
func isFailure(call *ast.CallExpr) bool {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name == "panic"
	case *ast.SelectorExpr:
		switch f.Sel.Name {
		case "Fatal", "Fatalf", "Error", "Errorf", "FailNow", "Fail":
			return true
		}
	}
	return false
}

// resolve returns the test-side declarations a call may reach, by name: a function of the same
// package, a function or method of an imported package of the module whose directory is test
// support, or a method of the same package's test side or of a test-support package the file
// imports (a method's receiver type is not known without a build, so every method of that name).
func (l *lister) resolve(p *pkg, file string, call *ast.CallExpr) []funcRef {
	var out []funcRef
	testSide := func(ref funcRef) bool {
		return strings.HasSuffix(ref.file, "_test.go") || strings.Contains(path.Base(ref.pkg.dir), "test")
	}
	switch f := unwrap(call.Fun).(type) {
	case *ast.Ident:
		for _, ref := range p.funcs[f.Name] {
			if ref.decl.Recv == nil && testSide(ref) {
				out = append(out, ref)
			}
		}
	case *ast.SelectorExpr:
		if id, ok := f.X.(*ast.Ident); ok {
			if ip, ok := p.imports[file][id.Name]; ok {
				if !strings.HasPrefix(ip, module+"/") {
					return nil
				}
				q, err := l.load(path.Join(moduleDir, strings.TrimPrefix(ip, module+"/")))
				if err != nil {
					return nil
				}
				for _, ref := range q.funcs[f.Sel.Name] {
					if ref.decl.Recv == nil && !strings.HasSuffix(ref.file, "_test.go") && testSide(ref) {
						out = append(out, ref)
					}
				}
				return out
			}
		}
		for _, ref := range p.funcs[f.Sel.Name] {
			if ref.decl.Recv != nil && testSide(ref) {
				out = append(out, ref)
			}
		}
		for _, ip := range p.imports[file] {
			if !strings.HasPrefix(ip, module+"/") || !strings.Contains(path.Base(ip), "test") {
				continue
			}
			q, err := l.load(path.Join(moduleDir, strings.TrimPrefix(ip, module+"/")))
			if err != nil {
				continue
			}
			for _, ref := range q.funcs[f.Sel.Name] {
				if ref.decl.Recv != nil && !strings.HasSuffix(ref.file, "_test.go") {
					out = append(out, ref)
				}
			}
		}
	}
	return out
}

// makesCtx reports whether a helper makes a give-up context itself or calls one that does.
func (l *lister) makesCtx(ref funcRef) bool {
	switch l.creates[ref.decl] {
	case 1:
		return true
	case 2, 3:
		return false
	}
	l.creates[ref.decl] = 3 // in progress
	aliases := ref.pkg.imports[ref.file]
	found := false
	ast.Inspect(ref.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		if isCtx(call, aliases, nil) {
			found = true
			return false
		}
		// A helper that acts on a give-up value a struct field holds (s.flushes) acts on one.
		for _, arg := range call.Args {
			if _, ok := arg.(*ast.SelectorExpr); ok && isCtx(arg, aliases, nil) {
				found = true
				return false
			}
		}
		for _, next := range l.resolve(ref.pkg, ref.file, call) {
			if l.makesCtx(next) {
				found = true
				return false
			}
		}
		return true
	})
	if found {
		l.creates[ref.decl] = 1
	} else {
		l.creates[ref.decl] = 2
	}
	return found
}
