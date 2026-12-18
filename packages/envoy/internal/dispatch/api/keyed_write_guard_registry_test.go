//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A Dispatch advisory lock is taken through a registry take (advisorystore.Take), whose methods send
// the take's statement (Statement.sql) on the value they are handed. That statement is one of its
// row's, which the registry declares as literals of Statement, or the caller's statement that Embed
// gives the take in its row's place.
const (
	registryTake           = "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore.Take"
	registryStatementType  = "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore.Statement"
	registryStatementField = registryStatementType + ".sql"
)

// takeSends are the methods of a registry take that send its statement on their second argument.
var takeSends = map[string]bool{"Exec": true, "Scan": true, "Query": true, "Try": true, "TryInExecMode": true, "PollTry": true}

// registryStatement is one statement a row of the registry declares, where it declares it, and its
// text as the guard reads SQL, known false where the guard cannot read it.
type registryStatement struct {
	at, text string
	known    bool
}

// registryStatements is every statement of the registry's rows: each literal of Statement in the
// registry's own source, typed as one or an element of a []Statement literal. The graph records no
// expression's type, so a literal is known by the type its source names.
func (g *keyedWriteGuard) registryStatements() []registryStatement {
	if g.registry != nil {
		return g.registry
	}
	g.registry = []registryStatement{}
	statementType := func(expr ast.Expr) bool {
		ident, ok := ast.Unparen(expr).(*ast.Ident)
		if !ok {
			return false
		}
		name, ok := g.graph.info.Uses[ident].(*types.TypeName)
		return ok && name.Pkg() != nil && name.Pkg().Path()+"."+name.Name() == registryStatementType
	}
	for _, source := range g.graph.sources {
		if source.file.Name.Name != "advisorystore" || strings.HasSuffix(source.path, "_test.go") {
			continue
		}
		add := func(literal *ast.CompositeLit) {
			var sql ast.Expr
			for index, element := range literal.Elts {
				if keyed, isKeyed := element.(*ast.KeyValueExpr); isKeyed {
					if key, isIdent := keyed.Key.(*ast.Ident); isIdent && key.Name == "sql" {
						sql = keyed.Value
					}
				} else if index == 2 {
					sql = element
				}
			}
			if sql != nil {
				text, known := literalText(sql, source.file.Name.Name, g.graph.constants)
				g.registry = append(g.registry, registryStatement{
					g.graph.line(source, literal), sqlWhitespace.ReplaceAllString(strings.ToLower(text), " "), known,
				})
			}
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if statementType(literal.Type) {
				add(literal)
			} else if array, isArray := literal.Type.(*ast.ArrayType); isArray && statementType(array.Elt) {
				for _, element := range literal.Elts {
					if inner, isLiteral := element.(*ast.CompositeLit); isLiteral && inner.Type == nil {
						add(inner)
					}
				}
			}
			return true
		})
	}
	return g.registry
}

// judgedTake judges the statement a registry take sends inside the registry, on a keyed path where
// that may be the pool. The take holds one of its row's statements, or a statement Embed gave it,
// which embeddedTakeStatements judges where Embed names it; the guard does not follow which row a
// take is of, so it reads the statement as every row's, and refuses it where one of them writes or
// cannot be read.
func (g *keyedWriteGuard) judgedTake(fn *lockFunction, call ast.Node) (keyedWriteOffence, bool) {
	for _, statement := range g.registryStatements() {
		switch {
		case !statement.known:
			return g.refused(fn, call, "a registry take whose row's statement at "+statement.at+" the guard cannot read")
		case g.writes(statement.text):
			return g.refused(fn, call, "a registry take whose row's statement at "+statement.at+" writes: "+statement.text)
		}
	}
	return keyedWriteOffence{}, false
}

// embeddedTakeStatements is each statement fn gives a registry take through Embed, to judge. A take
// that fn sends as Embed returns it is judged on the value the send is handed, as a statement sent
// through an interface is (throughInterface), and a transaction leaves it nothing to judge. Any
// other embedded take may be sent anywhere, so its statement is judged as sent on the pool.
func (g *keyedWriteGuard) embeddedTakeStatements(sites map[*lockFunction][]callSite, fn *lockFunction) []judgment {
	const what = "statement a registry take embeds"
	var judged []judgment
	sent := map[*ast.CallExpr]bool{}
	for _, call := range ownCalls(fn) {
		receiver, sql, embed := g.embeddedTake(call)
		if receiver == nil {
			continue
		}
		sent[embed] = true
		if typ := g.staticType(receiver); typ == nil || !runsInside(typ) {
			judged = append(judged, g.throughInterface(sites, fn, call, receiver, sql, what)...)
		}
	}
	for _, call := range ownCalls(fn) {
		if g.isEmbed(call) && !sent[call] {
			judged = append(judged, judgment{fn, call, call.Args[0], what})
		}
	}
	return judged
}

// embeddedTake is the value a send of a registry take (takeSends) is handed, the SQL it sends and
// the Embed call that gave the take that SQL, where the take is Embed's result or the self-test
// plants SQL for the send; nil for any other call.
func (g *keyedWriteGuard) embeddedTake(call *ast.CallExpr) (receiver, sql ast.Expr, embed *ast.CallExpr) {
	method, recv := g.method(call)
	if method == nil || recv != registryTake || !takeSends[method.Name()] || len(call.Args) < 2 {
		return nil, nil, nil
	}
	if planted, ok := g.planted[call]; ok {
		return call.Args[1], planted, nil
	}
	inner, ok := ast.Unparen(ast.Unparen(call.Fun).(*ast.SelectorExpr).X).(*ast.CallExpr)
	if !ok || !g.isEmbed(inner) {
		return nil, nil, nil
	}
	return call.Args[1], inner.Args[0], inner
}

func (g *keyedWriteGuard) isEmbed(call *ast.CallExpr) bool {
	method, recv := g.method(call)
	return method != nil && recv == registryTake && method.Name() == "Embed" && len(call.Args) > 0
}

// checkRegistryTakeControls is TestTheKeyedWriteGuardSeesWhatItGuards's part for a registry take,
// run on that test's guard. An approval's judgment hands the spec terms lock (api.lockSpecTerms)
// its queryer, which may be the pool (specFormJudge.approvedUnder), and lockSpecTerms sends the
// take through it (advisorystore.Take.Scan). With a write, or a statement the guard cannot read,
// planted among the rows' statements, the guard's pass refuses the take's own send; with a write
// planted as the statement lockSpecTerms's take sends, as Embed would give it, the pass refuses
// lockSpecTerms's send.
func checkRegistryTakeControls(t *testing.T, guard *keyedWriteGuard) {
	t.Helper()
	if len(guard.registryStatements()) == 0 {
		t.Error("the guard reads no statement of the registry's rows")
	}
	if guard.interfaceStatements["advisorystore.Take.Scan"] == 0 {
		t.Errorf("the guard's own pass reads no statement advisorystore.Take.Scan sends through an interface: %v", guard.interfaceStatements)
	}
	const write = "insert into planted (id) values (1)"
	refuses := func(offences []keyedWriteOffence, function, why string) bool {
		return slices.ContainsFunc(offences, func(offence keyedWriteOffence) bool {
			return offence.function == function && strings.Contains(offence.why, why)
		})
	}

	for _, planted := range []struct {
		row registryStatement
		why string
	}{
		{registryStatement{"a planted row", write, true}, "a planted row writes"},
		{registryStatement{"an unreadable planted row", "", false}, "an unreadable planted row the guard cannot read"},
	} {
		rows := newKeyedWriteGuard(t)
		rows.registry = append(slices.Clone(rows.registryStatements()), planted.row)
		if !refuses(rows.offences(), "advisorystore.Take.Scan", planted.why) {
			t.Errorf("the guard's pass does not refuse a take sent through queryer on the pool for %q", planted.why)
		}
	}

	embedded := newKeyedWriteGuard(t)
	embedded.planted = map[*ast.CallExpr]ast.Expr{}
	fn := embedded.graph.named["api.lockSpecTerms"]
	if fn == nil || !embedded.reached[fn] {
		t.Fatal("the guard does not reach api.lockSpecTerms")
	}
	for _, call := range ownCalls(fn) {
		if method, recv := embedded.method(call); method != nil && recv == registryTake && takeSends[method.Name()] {
			embedded.planted[call] = &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(write)}
		}
	}
	if len(embedded.planted) == 0 {
		t.Fatal("the guard reads no send of a registry take in api.lockSpecTerms")
	}
	if !refuses(embedded.offences(), "api.lockSpecTerms", "a bare write: "+write) {
		t.Error("the guard's pass refuses no embedded write that api.lockSpecTerms's take sends through queryer on the pool")
	}
}
