//go:build e2e

package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

const unreadableOuterSightEnv = "UNREADABLE_ROWS_OUTER_SIGHT"

const unreadableOuterSightOutEnv = "UNREADABLE_ROWS_OUTER_SIGHT_OUT"

const unreadableRouteSource = "../../internal/dispatch/api"

type unreadableDeclaration struct {
	method, pattern                  string
	auth, sight, scope, idKind       string
	adminsReach, accessAccountsReach bool
}

var (
	unreadableDeclarationsOnce sync.Once
	unreadableDeclarations     map[string]unreadableDeclaration
	unreadableDeclarationsErr  error
)

func unreadableOuterSight(t *testing.T, route unreadableRoute, caller unreadableCaller) bool {
	t.Helper()
	outer, _ := unreadableOuterSightOf(t, route, caller)
	return outer
}

func unreadableOuterSightOf(t *testing.T, route unreadableRoute, caller unreadableCaller) (bool, string) {
	t.Helper()
	if unreadableOuterSightBypassed(t) {
		return false, "this build's writes skip the outer sight hold"
	}
	declaration := unreadableDeclarationOf(t, route)
	held := unreadableHiddenTarget(declaration)
	switch {
	case declaration.method == http.MethodGet:
		return false, "a read"
	case caller.approveOnly && !route.approve:
		return false, "the limited-token gate answers an approve-only token off the routes it may call, before the hold"
	case caller.delegated && !route.delegation:
		return false, "the limited-token gate answers a delegation off the routes the delegation policy admits, before the hold"
	case declaration.sight != "sightPath":
		return false, "classed " + declaration.sight + ", not sightPath"
	case declaration.auth == "authBearer":
		t.Fatalf("%s takes bearer credentials alone: the hold hands a sign-in on there, and the proof names no caller a sign-in", route.name())
	case held != "":
		return false, "the hidden-target check holds " + held
	case (caller.scoped || caller.delegated) && declaration.scope == "scopeProject":
		return false, "a token naming one project is handed on to the project gate (scope " + declaration.scope + ")"
	}
	why := "sightPath, scope " + declaration.scope + ", no hidden-target check, and no gate before the hold answers this caller"
	if declaration.adminsReach || declaration.accessAccountsReach {
		why += "; the hold hands on administrators and access accounts, and the caller is neither"
	}
	return true, why
}

func unreadableHiddenTarget(declaration unreadableDeclaration) string {
	switch {
	case declaration.method == http.MethodPost && strings.HasSuffix(declaration.pattern, "/issues/{key}/comments"):
		return "an issue's comment create"
	case declaration.idKind == "ask", strings.Contains(declaration.pattern, "/me/threads/{id}"):
		return "an ask's route"
	case strings.Contains(declaration.pattern, "/marks/{kind}/{id}"):
		return "a marked ask's route"
	}
	return ""
}

func unreadableOuterSightBypassed(t *testing.T) bool {
	t.Helper()
	switch value := os.Getenv(unreadableOuterSightEnv); value {
	case "":
		return false
	case "bypassed":
		return true
	default:
		t.Fatalf("%s is %q: unset, or bypassed for the scratch build", unreadableOuterSightEnv, value)
		return false
	}
}

func unreadableDeclarationOf(t *testing.T, route unreadableRoute) unreadableDeclaration {
	t.Helper()
	unreadableDeclarationsOnce.Do(func() {
		unreadableDeclarations, unreadableDeclarationsErr = unreadableReadDeclarations(unreadableRouteSource)
	})
	if unreadableDeclarationsErr != nil {
		t.Fatalf("read the route declarations of %s: %v", unreadableRouteSource, unreadableDeclarationsErr)
	}
	declaration, ok := unreadableDeclarations[route.method+" "+route.pattern]
	if !ok {
		t.Fatalf("no route file of %s declares %s %s", unreadableRouteSource, route.method, route.pattern)
	}
	return declaration
}

func unreadableReadDeclarations(dir string) (map[string]unreadableDeclaration, error) {
	files := token.NewFileSet()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	var routeFiles []*ast.File
	var unparsed []error
	idKinds := map[string]string{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
		if err != nil {
			unparsed = append(unparsed, err)
			continue
		}
		if strings.HasPrefix(filepath.Base(name), "route_api_") {
			routeFiles = append(routeFiles, file)
		}
		for _, decl := range file.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok && function.Recv == nil && function.Body != nil {
				if kind, found := unreadableIDKind(function.Body); found {
					idKinds[function.Name.Name] = kind
				}
			}
		}
	}
	declarations := map[string]unreadableDeclaration{}
	for _, file := range routeFiles {
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			typeName, ok := literal.Type.(*ast.Ident)
			if !ok || (typeName.Name != "routeDecl" && typeName.Name != "routeRow") {
				return true
			}
			var declaration unreadableDeclaration
			onlyV2 := false
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := field.Key.(*ast.Ident)
				if !ok {
					continue
				}
				switch key.Name {
				case "Method":
					declaration.method = unreadableHTTPMethod(field.Value)
				case "Pattern":
					declaration.pattern = unreadableString(field.Value)
				case "Auth":
					declaration.auth = unreadableIdent(field.Value)
				case "Sight":
					declaration.sight = unreadableIdent(field.Value)
				case "Scope", "WriteClass":
					declaration.scope = unreadableIdent(field.Value)
				case "Versions":
					onlyV2 = unreadableIdent(field.Value) == "onlyV2"
				case "AdminsReach":
					declaration.adminsReach = unreadableIdent(field.Value) == "true"
				case "AccessAccountsReach":
					declaration.accessAccountsReach = unreadableIdent(field.Value) == "true"
				case "ID", "IDs":
					if kind, found := unreadableIDKind(field.Value); found {
						declaration.idKind = kind
					} else if call, ok := field.Value.(*ast.CallExpr); ok {
						if name, ok := call.Fun.(*ast.Ident); ok {
							declaration.idKind = idKinds[name.Name]
						}
					}
				}
			}
			if declaration.method == "" || declaration.pattern == "" {
				return true
			}
			patterns := []string{declaration.pattern}
			if typeName.Name == "routeRow" {
				patterns = []string{"/api/v2" + declaration.pattern}
				if !onlyV2 {
					patterns = append(patterns, "/api/v1"+declaration.pattern)
				}
			}
			for _, pattern := range patterns {
				mounted := declaration
				mounted.pattern = pattern
				declarations[mounted.method+" "+mounted.pattern] = mounted
			}
			return false
		})
	}
	return declarations, errors.Join(unparsed...)
}

func unreadableIDKind(node ast.Node) (kind string, found bool) {
	ast.Inspect(node, func(each ast.Node) bool {
		literal, ok := each.(*ast.CompositeLit)
		if found || !ok {
			return !found
		}
		if name, ok := literal.Type.(*ast.Ident); !ok || name.Name != "idRoute" {
			return true
		}
		found = true
		for _, element := range literal.Elts {
			if field, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Kind" {
					kind = unreadableString(field.Value)
				}
			}
		}
		return false
	})
	return kind, found
}

func unreadableHTTPMethod(node ast.Expr) string {
	selector, ok := node.(*ast.SelectorExpr)
	if !ok {
		return unreadableString(node)
	}
	return strings.ToUpper(strings.TrimPrefix(selector.Sel.Name, "Method"))
}

func unreadableIdent(node ast.Expr) string {
	if ident, ok := node.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

func unreadableString(node ast.Expr) string {
	literal, ok := node.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		return ""
	}
	return value
}

func (p *unreadableProof) unreadableKeyRows(t *testing.T, keys ...string) string {
	t.Helper()
	var named []string
	for _, key := range keys {
		if key != "" {
			named = append(named, key, strconv.Quote(key))
		}
	}
	if len(named) == 0 {
		return ""
	}
	conn, err := pgx.Connect(t.Context(), p.server.process.databaseURL)
	if err != nil {
		t.Fatalf("connect to the process's database to read the keys %q: %v", keys, err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(t.Context(), `select row_to_json(k)::text from request_keys k
		where idempotency_key = any($1) order by idempotency_key, login`, named)
	if err != nil {
		t.Fatalf("read the keys %q: %v", keys, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keys %q: %v", keys, err)
	}
	return strings.Join(lines, "\n")
}

func (p *unreadableProof) requireUnreadableOuterRefusal(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, before string, keys ...string) {
	t.Helper()
	for _, answer := range []serviceDescReply{missing, unseen} {
		if key, replayed := answer.header.Get("Idempotency-Key"), answer.header.Get("Idempotency-Replayed"); key != "" || replayed != "" {
			t.Errorf("%s as the %s with %s: %s, which the outer sight hold answers, answered Idempotency-Key %q and Idempotency-Replayed %q, want neither",
				route.name(), caller.name, sent, answer.request, key, replayed)
		}
	}
	if after := p.unreadableKeyRows(t, keys...); after != before {
		t.Errorf("%s as the %s with %s: the outer sight hold answers both requests, and the keys %q changed:\nbefore %s\nafter %s",
			route.name(), caller.name, sent, keys, before, after)
	}
}

func requireUnreadableEchoes(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, answer serviceDescReply, key string) {
	t.Helper()
	if key == "" || !route.keepsKeys() {
		return
	}
	if got := answer.header.Get("Idempotency-Key"); got != key && got != strconv.Quote(key) {
		t.Errorf("%s as the %s with %s: %s answered Idempotency-Key %q, want the key it sent, %q: it did not reach the keyed layer",
			route.name(), caller.name, sent, answer.request, got, key)
	}
}

func unreadableOuterSightList(t *testing.T, routes []unreadableRoute, callers ...unreadableCaller) string {
	t.Helper()
	var lines []string
	declared := map[string]bool{}
	for _, route := range routes {
		name := route.method + " " + route.pattern
		if !declared[name] {
			declared[name] = true
			d := unreadableDeclarationOf(t, route)
			lines = append(lines, "declaration\t"+name+"\tsight="+d.sight+"\tscope="+d.scope+"\tauth="+d.auth+
				"\thidden-target="+strconv.FormatBool(unreadableHiddenTarget(d) != "")+
				"\tadmins-reach="+strconv.FormatBool(d.adminsReach)+"\taccess-accounts-reach="+strconv.FormatBool(d.accessAccountsReach))
		}
		for _, caller := range callers {
			outer, why := unreadableOuterSightOf(t, route, caller)
			kind := "not outer sight"
			if outer {
				kind = "outer sight"
			}
			lines = append(lines, kind+"\t"+name+"\t"+caller.name+"\t"+why)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}
