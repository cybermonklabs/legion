package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// lockTakers are the calls that take a session's lock or a role's keep guard, each named by the
// field the lock is reached through and the method that takes it: a function whose body makes one
// is where the walk starts, since it and everything it reaches can run with the lock held.
var lockTakers = map[string][]string{
	"locks":          {"lock", "lockWithin"},
	"roleKeepDrains": {"hold", "tryHold"},
}

// handedLocks are the functions that run with a lock a caller took and handed them, which no call
// of a lockTakers method in their own body shows: each is a root of the walk too.
var handedLocks = map[string]string{
	"listenerDeps.registerPass":         "holds the session's lock sessionDelivery.consumerFor takes and hands it (the unlock register returns)",
	"sessionDelivery.confirmRegistered": "runs under the lock registerPass holds, which it releases and takes again around a wait (relockAfterReconnect)",
	"sessionDelivery.repairRegistered":  "runs under the lock its callers hold (confirmRegistered, deleteConsumer)",
	"sessionDelivery.registeredTarget":  "runs under the lock its callers hold (repairRegistered)",
	"sessionDelivery.storedFilterStep":  "runs under the lock its callers hold (storedFilterWrite, settleFilter)",
	"sessionRelays.settleFilter":        "runs under the lock and the turn a restart holds",
	"handOverKeptRole":                  "runs under the role's guard its callers hold (drainKeptRole, handOverTakenRole)",
	"handOverTakenRole":                 "runs under the role's guard runTakenRoleDrain holds",
	"sweptRoleHandover":                 "runs under the role's guard the sweep took (handOverSweptRole)",
	"keptLaneHandover.pass":             "runs under the role's guard handOverKeptLanes's caller holds; handOverKeptLanes calls it on a lane's handover it reads from a slice, which the walk's name-based callee lookup cannot type",
}

// markedScopes are the functions whose calls under a lock are made under a context marked so
// (bus.WithLockHeld), each with the lock scopes its mark covers: a call of one of them made while
// the main client's connection is down sends nothing and answers the loss at once, so the lock is
// let go before the wait for the connection. Each must call bus.WithLockHeld itself.
var markedScopes = map[string][]string{
	"listenerDeps.registerPass":         {"listenerDeps.registerPass"},
	"sessionDelivery.tryDelete":         {"sessionDelivery.tryDelete"},
	"sessionDelivery.storedFilterWrite": {"sessionDelivery.storedFilterWrite"},
	"sessionRelays.restart":             {"sessionRelays.restart"},
	"handOverKeptRole":                  {"drainKeptRole", "runTakenRoleDrain"},
	"handOverTakenRole":                 {"runTakenRoleDrain"},
	"sweptRoleHandover":                 {"handOverSweptRole"},
	"sweepKeptRoleLanes":                {"sweepKeptRoleLanes"},
}

// unmarkedScopes are the lock scopes whose calls need no mark, each with why: none of their calls
// under the lock is a main-client call that could wait for its connection.
var unmarkedScopes = map[string]string{
	"sessionDelivery.consumerFor":          "its one call under the lock is the session consumers' client's, every request of which answers a down connection at once (withLossAtOnce); registerPass marks the calls made under the lock it hands back",
	"sessionDelivery.relockAfterReconnect": "it takes the lock again for its caller, after the wait for the connection, and makes no call under it",
}

// heldFreshContexts are the fresh contexts a function the walk reaches makes, each keyed by the
// function and its call (freshContext.call), with the number of call sites. A count that changes
// fails too, in either direction, so a function here that makes one more, or one fewer, is read
// again rather than let through on the old count.
var heldFreshContexts = map[string]heldFresh{}

// heldFresh is the number of call sites making a fresh context in a function under a lock.
type heldFresh struct {
	sites int
}

// freshContexts are the standard library's ways to make a context that carries none of its caller's:
// its deadline, its cancellation, and its mark of a lock held across the call (bus.WithLockHeld).
var freshContexts = []string{"context.Background", "context.TODO"}

// A context a function makes from context.Background() or context.TODO() while its caller holds a
// session's lock or a role's keep guard carries no mark of that lock (bus.WithLockHeld), nor its
// caller's deadline: a request made under it waits for the main connection, and for a reconnect,
// with the lock held. This check reads the listener's own source (go/parser), walks its static call
// graph from every function that takes a lock (lockTakers) or holds one handed to it (handedLocks),
// and fails on every fresh context it reaches that heldFreshContexts does not hold, naming the call
// site and a path to it. It also requires every scope that takes a lock to be one whose calls are
// marked (markedScopes, each of which must call bus.WithLockHeld) or one that needs no mark
// (unmarkedScopes), so a lock taken in a new place is decided rather than let through.
//
// The walk is name-based and stays inside this package: a call of a package function follows that
// function, a call of a method follows the method of its receiver's type where the source shows
// that type, and the one method of that name where only one has it (callee), and a call into
// another package is read but not followed, since the bus's
// own waits are its rows' to decide (internal/bus's lock-mark rows). A function started on a
// goroutine of its own (a go statement) runs outside the lock and is not walked; a closure is walked
// as part of the function it is written in, since a fence or a walk calls it in line.
//
// It cannot pass by reading nothing: each lock taker must be called by a root, every handed and
// marked scope must still exist, and the control subtest plants a fresh context in each shape a
// path under a lock takes and must see each named: the filter step's row read (a call under the
// lock in a closure the fence runs), the walk's next-copy read (under a role's guard, two calls down
// from the handover), and the registration repair's record read (under the lock registerPass was
// handed). It plants one more, in a goroutine the delete starts, which runs outside the lock, and
// must not see that one named; and it takes the mark out of the consumer delete and must see the
// delete reported unmarked.
func TestNoContextMadeUnderALockIsFresh(t *testing.T) {
	t.Parallel()
	t.Run("this tree", func(t *testing.T) {
		t.Parallel()
		source := readListenerSource(t, nil)
		requireLockScopesMarked(t, source, func(format string, args ...any) { t.Errorf(format, args...) })
		sites := map[string][]freshContext{}
		for _, fresh := range source.freshContextsUnderLocks(t) {
			sites[fresh.call()] = append(sites[fresh.call()], fresh)
		}
		for call, found := range sites {
			held, ok := heldFreshContexts[call]
			switch {
			case !ok:
				for _, fresh := range found {
					t.Errorf("%s makes a fresh context (%s at %s) while its caller holds a lock, so a request under it waits for a reconnect with the lock held; derive it from the caller's context, or add it to heldFreshContexts with why it is no such wait. Reached by: %s",
						fresh.caller, fresh.callee, fresh.site, fresh.path)
				}
			case len(found) != held.sites:
				t.Errorf("heldFreshContexts allows %s at %d call sites, and the walk reaches %d: %v; read them again and set the count", call, held.sites, len(found), found)
			}
		}
		for call := range heldFreshContexts {
			if len(sites[call]) == 0 {
				t.Errorf("heldFreshContexts allows %s, which the walk no longer reaches: remove it only if the code that made it is gone", call)
			}
		}
	})
	t.Run("planted fresh contexts are named", func(t *testing.T) {
		t.Parallel()
		overlay := map[string]string{}
		plantContext(t, overlay, "session_filter_fence.go", "topics, revision, err := storedTopics(ctx, registry, sessionID)",
			"topics, revision, err := storedTopics(context.TODO(), registry, sessionID)")
		plantContext(t, overlay, "session_delivery.go", "entry, err := d.sessions.Refresh(ctx, sessionID)",
			"entry, err := d.sessions.Refresh(context.Background(), sessionID)")
		plantContext(t, overlay, "role_keep.go", "func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, keptLane keptLane, holder string, entry session.SessionEntry, head keptLaneHead, now func() time.Time) (roleKeepDrainResult, error) {\n",
			"func walkKeptRole(ctx context.Context, cfg listenerDeliveryHandlerConfig, keptLane keptLane, holder string, entry session.SessionEntry, head keptLaneHead, now func() time.Time) (roleKeepDrainResult, error) {\n\t_ = context.Background()\n")
		// A goroutine the delete starts runs outside the lock, so a fresh context in it is no
		// context made under the lock, and the check must not name it.
		plantContext(t, overlay, "session_consumer_delete.go", "\tlocked := bus.WithLockHeld(ctx)\n",
			"\tgo func() { _ = context.TODO() }()\n\tlocked := ctx\n")
		source := readListenerSource(t, overlay)
		found := source.freshContextsUnderLocks(t)
		for _, want := range []struct{ what, caller string }{
			{"the filter step's row read, in a closure the fence runs under the lock", "sessionDelivery.storedFilterStep"},
			{"the registration repair's record read, under the lock registerPass was handed", "sessionDelivery.registeredTarget"},
			{"the walk's own context, under a role's guard two calls down from the handover", "walkKeptRole"},
		} {
			if !slices.ContainsFunc(found, func(fresh freshContext) bool { return fresh.caller == want.caller }) {
				t.Errorf("the check did not name %s (%s), so it could pass over a real one; it named: %v", want.what, want.caller, found)
			}
		}
		if started := slices.IndexFunc(found, func(fresh freshContext) bool {
			return fresh.caller == "sessionDelivery.tryDelete"
		}); started >= 0 {
			t.Errorf("the check named %s, a fresh context in a goroutine the delete starts, which runs outside the lock", found[started])
		}
		var unmarked []string
		requireLockScopesMarked(t, source, func(format string, args ...any) { unmarked = append(unmarked, fmt.Sprintf(format, args...)) })
		if !slices.ContainsFunc(unmarked, func(line string) bool { return strings.Contains(line, "sessionDelivery.tryDelete") }) {
			t.Errorf("the check did not report the consumer delete with its mark taken out; it reported: %v", unmarked)
		}
	})
}

// requireLockScopesMarked reports, through fail, every scope that takes a lock and is neither
// marked (markedScopes) nor exempt (unmarkedScopes), and every marked scope whose body no longer
// calls bus.WithLockHeld; it fails t when a handed, marked or exempt scope the tables name is gone.
func requireLockScopesMarked(t *testing.T, source *listenerSource, fail func(format string, args ...any)) {
	t.Helper()
	for _, table := range []map[string]string{handedLocks, unmarkedScopes} {
		for name := range table {
			if source.funcs[name] == nil {
				t.Fatalf("a lock table names %s, which the listener no longer declares", name)
			}
		}
	}
	covered := map[string]bool{}
	for marker, scopes := range markedScopes {
		decl := source.funcs[marker]
		if decl == nil {
			t.Fatalf("markedScopes names %s, which the listener no longer declares", marker)
		}
		if !source.callsMark(decl) {
			fail("%s takes a lock or holds one and makes its calls under it with no bus.WithLockHeld mark, so a call made while the main connection is down waits for it with the lock held", marker)
		}
		for _, scope := range scopes {
			covered[scope] = true
		}
	}
	for _, root := range source.lockTakingFunctions() {
		if !covered[root] && unmarkedScopes[root] == "" {
			fail("%s takes a lock, and neither markedScopes nor unmarkedScopes decides whether its calls under it are marked (bus.WithLockHeld)", root)
		}
	}
}

// plantContext replaces, in overlay's copy of file (a file of this package; the file on disk when
// the overlay holds none yet), the first anchor with replacement.
func plantContext(t *testing.T, overlay map[string]string, file, anchor, replacement string) {
	t.Helper()
	text, planted := overlay[file]
	if !planted {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text = string(source)
	}
	if !strings.Contains(text, anchor) {
		t.Fatalf("%s no longer holds %q, where the control plants its context", file, anchor)
	}
	overlay[file] = strings.Replace(text, anchor, replacement, 1)
}

// listenerSource is the listener's non-test source as go/parser reads it: each function and method
// by its name (funcKey), the import names of the file it is in, the package's methods by name, and
// the fields of its struct types that hold a type of this package, by the name of that type.
type listenerSource struct {
	fset    *token.FileSet
	funcs   map[string]*ast.FuncDecl
	imports map[*ast.FuncDecl]map[string]string
	methods map[string][]string
	fields  map[string]map[string]string
}

// readListenerSource parses every non-test Go file of this package, overlay's text in place of a
// file's own where it holds one.
func readListenerSource(t *testing.T, overlay map[string]string) *listenerSource {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	source := &listenerSource{
		fset:    token.NewFileSet(),
		funcs:   map[string]*ast.FuncDecl{},
		imports: map[*ast.FuncDecl]map[string]string{},
		methods: map[string][]string{},
		fields:  map[string]map[string]string{},
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		var text any
		if planted, ok := overlay[name]; ok {
			text = planted
		}
		file, err := parser.ParseFile(source.fset, name, text, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		imports := map[string]string{}
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			local := path[strings.LastIndex(path, "/")+1:]
			if spec.Name != nil {
				local = spec.Name.Name
			}
			imports[local] = path
		}
		for _, declared := range file.Decls {
			switch decl := declared.(type) {
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					typed, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					structure, ok := typed.Type.(*ast.StructType)
					if !ok {
						continue
					}
					fields := map[string]string{}
					for _, field := range structure.Fields.List {
						for _, named := range field.Names {
							fields[named.Name] = localType(field.Type)
						}
					}
					source.fields[typed.Name.Name] = fields
				}
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				key := funcKey(decl)
				source.funcs[key] = decl
				source.imports[decl] = imports
				if decl.Recv != nil {
					source.methods[decl.Name.Name] = append(source.methods[decl.Name.Name], key)
				}
			}
		}
	}
	return source
}

// localType is the name of the type expr spells when that is a type of this package, a pointer to
// one or one in parentheses, and "" for any other: another package's, a func, a map, a slice.
func localType(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.Ident:
		return typed.Name
	case *ast.StarExpr:
		return localType(typed.X)
	case *ast.ParenExpr:
		return localType(typed.X)
	}
	return ""
}

// funcKey names decl: its name for a function, and its receiver's type and its name, joined by a
// dot, for a method.
func funcKey(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	receiver := decl.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	if index, ok := receiver.(*ast.IndexExpr); ok {
		receiver = index.X
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return ident.Name + "." + decl.Name.Name
	}
	return decl.Name.Name
}

// call is one call a function body makes outside any go statement: a call of another package's
// function (pkg set), of a package function, or of a method by name, with the name of its
// receiver's type when the source shows it (receiver).
type call struct {
	pkg, name, receiver string
	method              bool
	pos                 token.Pos
}

// calls is every call decl's body makes outside the go statements it holds, in source order. A
// method call's receiver type is read from what decl's own source shows of the expression it is
// called on: decl's receiver and parameters, its local variables made from a composite literal of a
// type of this package or declared with one, and the fields of those types (fields).
func (s *listenerSource) calls(decl *ast.FuncDecl) []call {
	imports := s.imports[decl]
	names := map[string]string{}
	for _, list := range []*ast.FieldList{decl.Recv, decl.Type.Params} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			for _, named := range field.Names {
				names[named.Name] = localType(field.Type)
			}
		}
	}
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		switch declared := node.(type) {
		case *ast.AssignStmt:
			if declared.Tok != token.DEFINE || len(declared.Lhs) != len(declared.Rhs) {
				return true
			}
			for i, lhs := range declared.Lhs {
				ident, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				value := declared.Rhs[i]
				if address, ok := value.(*ast.UnaryExpr); ok && address.Op == token.AND {
					value = address.X
				}
				if literal, ok := value.(*ast.CompositeLit); ok {
					names[ident.Name] = localType(literal.Type)
				}
			}
		case *ast.ValueSpec:
			for _, named := range declared.Names {
				names[named.Name] = localType(declared.Type)
			}
		}
		return true
	})
	var typeOf func(expr ast.Expr) string
	typeOf = func(expr ast.Expr) string {
		switch typed := expr.(type) {
		case *ast.Ident:
			return names[typed.Name]
		case *ast.SelectorExpr:
			return s.fields[typeOf(typed.X)][typed.Sel.Name]
		case *ast.ParenExpr:
			return typeOf(typed.X)
		case *ast.StarExpr:
			return typeOf(typed.X)
		}
		return ""
	}
	var found []call
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		if _, started := node.(*ast.GoStmt); started {
			return false
		}
		expr, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := expr.Fun.(type) {
		case *ast.Ident:
			found = append(found, call{name: fun.Name, pos: expr.Pos()})
		case *ast.SelectorExpr:
			if pkg, ok := fun.X.(*ast.Ident); ok && imports[pkg.Name] != "" && names[pkg.Name] == "" {
				found = append(found, call{pkg: imports[pkg.Name], name: fun.Sel.Name, pos: expr.Pos()})
			} else {
				found = append(found, call{name: fun.Sel.Name, receiver: typeOf(fun.X), method: true, pos: expr.Pos()})
			}
		}
		return true
	})
	return found
}

// callee is the function of this package c calls, "" for none the source shows: a package function
// by its name; a method of its receiver's type where the source shows that type; and otherwise the
// one method of the package with its name, where only one has it. A method name several types
// share, on a receiver whose type the source does not show, is followed to none of them, since a
// join of every method of that name reaches code no lock holds (a run, a stop, a wait of another
// type); the control subtest holds the shapes the walk must follow.
func (s *listenerSource) callee(c call) string {
	switch {
	case c.pkg != "":
		return ""
	case !c.method:
		return c.name
	case c.receiver != "":
		return c.receiver + "." + c.name
	case len(s.methods[c.name]) == 1:
		return s.methods[c.name][0]
	}
	return ""
}

// callsMark reports whether decl's body calls bus.WithLockHeld.
func (s *listenerSource) callsMark(decl *ast.FuncDecl) bool {
	return slices.ContainsFunc(s.calls(decl), func(c call) bool {
		return c.pkg == "github.com/sjawhar/envoy/internal/bus" && c.name == "WithLockHeld"
	})
}

// takesALock reports whether decl's body takes a lock (lockTakers), outside its go statements.
func (s *listenerSource) takesALock(decl *ast.FuncDecl) bool {
	taken := false
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		if _, started := node.(*ast.GoStmt); started {
			return false
		}
		expr, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun, ok := expr.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		var field string
		switch through := fun.X.(type) {
		case *ast.SelectorExpr:
			field = through.Sel.Name
		case *ast.Ident:
			field = through.Name
		}
		if slices.Contains(lockTakers[field], fun.Sel.Name) {
			taken = true
		}
		return true
	})
	return taken
}

// lockTakingFunctions is every function of the package whose body takes a lock, sorted.
func (s *listenerSource) lockTakingFunctions() []string {
	var roots []string
	for name, decl := range s.funcs {
		if s.takesALock(decl) {
			roots = append(roots, name)
		}
	}
	sort.Strings(roots)
	return roots
}

// freshContext is one call of a fresh context that code under a lock reaches: the function that
// makes it, what it calls, where, and a path from a root to it.
type freshContext struct {
	caller, callee, site, path string
}

func (f freshContext) String() string { return f.call() + " at " + f.site }

// call is the context's key in heldFreshContexts: the function that makes it and what it calls.
func (f freshContext) call() string { return f.caller + " -> " + f.callee }

// freshContextsUnderLocks walks the package from every function that takes a lock or holds one
// handed to it, and answers every call of a freshContexts function the walk reaches, one per site.
func (s *listenerSource) freshContextsUnderLocks(t *testing.T) []freshContext {
	t.Helper()
	roots := s.lockTakingFunctions()
	for name := range handedLocks {
		roots = append(roots, name)
	}
	sort.Strings(roots)
	for field, methods := range lockTakers {
		called := false
		for _, root := range s.lockTakingFunctions() {
			for _, c := range s.calls(s.funcs[root]) {
				called = called || (c.method && slices.Contains(methods, c.name))
			}
		}
		if !called {
			t.Fatalf("lockTakers names %s's %v, which no function of the listener calls, so the walk starts from no scope that takes it", field, methods)
		}
	}
	parent := map[string]string{}
	seen := map[string]bool{}
	var queue []string
	visit := func(name, from string) {
		if seen[name] || s.funcs[name] == nil {
			return
		}
		seen[name] = true
		parent[name] = from
		queue = append(queue, name)
	}
	for _, root := range roots {
		visit(root, "")
	}
	pathTo := func(name string) string {
		var path []string
		for at := name; at != ""; at = parent[at] {
			path = append(path, at)
		}
		slices.Reverse(path)
		return strings.Join(path, " -> ")
	}
	var fresh []freshContext
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		for _, c := range s.calls(s.funcs[name]) {
			switch {
			case c.pkg != "":
				if callee := c.pkg + "." + c.name; slices.Contains(freshContexts, callee) {
					fresh = append(fresh, freshContext{
						caller: name, callee: callee,
						site: s.fset.Position(c.pos).String(), path: pathTo(name),
					})
				}
			default:
				visit(s.callee(c), name)
			}
		}
	}
	return fresh
}
