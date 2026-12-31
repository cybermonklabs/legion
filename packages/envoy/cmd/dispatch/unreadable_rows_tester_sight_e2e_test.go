//go:build e2e

package main

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
	caller, sight, scope, idKind     string
	adminsReach, accessAccountsReach bool
	successor, bodyKind, source      string
	bodyArms                         []string
	row, testHook                    bool
	inventoryErr                     error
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
	case slices.Contains([]string{"callerAccessAccount", "callerReportSession", "callerReportDaemon"}, declaration.caller):
		t.Fatalf("%s refuses a browser sign-in late: the hold hands one on there, and the proof names no caller a sign-in", route.name())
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

type unreadableRouteVariant struct {
	arm, rowKind string
}

func unreadableRequiredRouteInventory(askKinds []string) (map[string][]unreadableRouteVariant, error) {
	declarations, err := unreadableReadDeclarations(unreadableRouteSource)
	if err != nil {
		return nil, fmt.Errorf("read unreadable-row route declarations: %w", err)
	}
	design := []string{
		"PATCH /api/v1/comments/{id}",
		"DELETE /api/v1/comments/{id}",
		"POST /api/v1/comments/{id}/resolve",
		"POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/reject",
		"POST /api/v1/comments/{id}/reopen",
		"PATCH /api/v1/messages/{id}",
		"DELETE /api/v1/messages/{id}",
		"POST /api/v1/results/{id}/retract",
		"PATCH /api/v1/asks/{id}",
		"POST /api/v1/asks/{id}/resolve",
		"POST /api/v1/asks/{id}/answer",
		"POST /api/v1/asks/{id}/decline",
		"PUT /api/v1/asks/{id}/asked-of",
	}
	required := map[string][]string{
		"PUT /api/v2/comments/{id}/body": nil,
	}
	for _, name := range design {
		declaration, ok := declarations[name]
		if !ok {
			return nil, fmt.Errorf("Design route %s has no mounted declaration", name)
		}
		if declaration.successor == "" {
			return nil, fmt.Errorf("Design route %s has no supported declared successor: %v", name, declaration.inventoryErr)
		}
		required[name] = nil
		required[declaration.successor] = nil
	}
	inventory := make(map[string][]unreadableRouteVariant, len(required))
	for name := range required {
		declaration, ok := declarations[name]
		if !ok {
			return nil, fmt.Errorf("required unreadable-row route %s has no mounted declaration", name)
		}
		if declaration.inventoryErr != nil {
			return nil, fmt.Errorf("required unreadable-row route %s at %s: %w", name, declaration.source, declaration.inventoryErr)
		}
		if declaration.testHook {
			return nil, fmt.Errorf("required unreadable-row route %s is a test hook", name)
		}
		switch {
		case name == "POST /api/v1/asks/{id}/resolve":
			required[name] = []string{"resolved", "retracted"}
		case strings.HasPrefix(declaration.pattern, "/api/v1/"):
			required[name] = []string{""}
		case !declaration.row:
			return nil, fmt.Errorf("required unreadable-row successor %s is not a mounted routeRow", name)
		case declaration.bodyKind == "bodyStateUnion":
			required[name] = declaration.bodyArms
		case declaration.bodyKind != "bodyJSON":
			return nil, fmt.Errorf("required unreadable-row route %s has unsupported body kind %q", name, declaration.bodyKind)
		case name == "PATCH /api/v2/asks/{id}":
			required[name] = []string{"question", "asked_of"}
		default:
			required[name] = []string{""}
		}
		var kinds []string
		switch {
		case strings.Contains(declaration.pattern, "/comments/"):
			kinds = []string{"comment"}
		case strings.Contains(declaration.pattern, "/messages/"):
			kinds = []string{"message"}
		case strings.Contains(declaration.pattern, "/results/"):
			kinds = []string{"result"}
		case strings.Contains(declaration.pattern, "/asks/"):
			kinds = askKinds
		default:
			return nil, fmt.Errorf("required unreadable-row route %s has no row kind", name)
		}
		for _, arm := range required[name] {
			for _, kind := range kinds {
				inventory[name] = append(inventory[name], unreadableRouteVariant{arm: arm, rowKind: kind})
			}
		}
	}
	return inventory, nil
}

func unreadableCheckRouteInventory(actual, required map[string][]unreadableRouteVariant) error {
	var differences []string
	for name, variants := range required {
		selected, ok := actual[name]
		if !ok {
			differences = append(differences, "missing required route "+name)
			continue
		}
		if len(selected) == 0 {
			differences = append(differences, "empty body-arm/row-kind selection for "+name)
			continue
		}
		distinct := map[unreadableRouteVariant]bool{}
		for _, variant := range selected {
			distinct[variant] = true
		}
		for _, variant := range variants {
			if !distinct[variant] {
				differences = append(differences, fmt.Sprintf("missing body arm %q row kind %q for %s", variant.arm, variant.rowKind, name))
			}
		}
		for variant := range distinct {
			if !slices.Contains(variants, variant) {
				differences = append(differences, fmt.Sprintf("unexpected body arm %q row kind %q for %s", variant.arm, variant.rowKind, name))
			}
		}
	}
	for name := range actual {
		if _, ok := required[name]; !ok {
			differences = append(differences, "unexpected route "+name)
		}
	}
	slices.Sort(differences)
	if len(differences) > 0 {
		return errors.New(strings.Join(differences, "\n"))
	}
	return nil
}

// unreadableRouteFolders are the folders under api whose route files api's routes are declared in
// beside api's own.
var unreadableRouteFolders = []string{"github", "platform", "access", "search", "graph", "inbox", "issues",
	"conversations", "documents", "legion", "checks", "delivery", "going", "usecases"}

func unreadableReadDeclarations(dir string) (map[string]unreadableDeclaration, error) {
	files := token.NewFileSet()
	var names []string
	for _, folder := range append([]string{""}, unreadableRouteFolders...) {
		matches, err := filepath.Glob(filepath.Join(dir, folder, "*.go"))
		if err != nil {
			return nil, err
		}
		names = append(names, matches...)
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
			typeName := unreadableIdent(literal.Type)
			if typeName != "routeDecl" && typeName != "routeRow" {
				return true
			}
			declaration := unreadableDeclaration{
				row: typeName == "routeRow", source: files.Position(literal.Pos()).String(),
			}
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
				case "Successor":
					var err error
					declaration.successor, err = unreadableSuccessor(field.Value)
					declaration.inventoryErr = errors.Join(declaration.inventoryErr, err)
				case "Body":
					var err error
					declaration.bodyKind, declaration.bodyArms, err = unreadableBodyArms(field.Value)
					declaration.inventoryErr = errors.Join(declaration.inventoryErr, err)
				case "TestHook":
					declaration.testHook = unreadableIdent(field.Value) == "true"
				case "Caller":
					declaration.caller = unreadableCallerKind(field.Value)
				case "Sight":
					declaration.sight = unreadableIdent(field.Value)
				case "Scope", "WriteClass":
					declaration.scope = unreadableIdent(field.Value)
				case "Versions":
					version := unreadableIdent(field.Value)
					onlyV2 = version == "onlyV2"
					if version != "onlyV2" {
						declaration.inventoryErr = errors.Join(declaration.inventoryErr, errors.New("unsupported Versions declaration"))
					}
				case "AdminsReach":
					declaration.adminsReach = unreadableIdent(field.Value) == "true"
				case "AccessAccountsReach":
					declaration.accessAccountsReach = unreadableIdent(field.Value) == "true"
				case "ID", "IDs":
					if kind, found := unreadableIDKind(field.Value); found {
						declaration.idKind = kind
					} else if call, ok := field.Value.(*ast.CallExpr); ok {
						declaration.idKind = idKinds[unreadableIdent(call.Fun)]
					}
				}
			}
			if declaration.method == "" || declaration.pattern == "" {
				return true
			}
			patterns := []string{declaration.pattern}
			if typeName == "routeRow" {
				patterns = []string{"/api/v2" + declaration.pattern}
				if !onlyV2 {
					patterns = append(patterns, "/api/v1"+declaration.pattern)
				}
			}
			for _, pattern := range patterns {
				mounted := declaration
				mounted.pattern = pattern
				if declaration.row && strings.HasPrefix(pattern, "/api/v1/") {
					mounted.successor = declaration.method + " /api/v2" + declaration.pattern
				}
				name := mounted.method + " " + mounted.pattern
				if previous, ok := declarations[name]; ok {
					mounted.inventoryErr = errors.Join(previous.inventoryErr, mounted.inventoryErr,
						fmt.Errorf("ambiguous mounted declaration, also declared at %s", previous.source))
				}
				declarations[name] = mounted
			}
			return false
		})
	}
	if len(declarations) == 0 {
		unparsed = append(unparsed, fmt.Errorf("no route declaration found in %s", dir))
	}
	return declarations, errors.Join(unparsed...)
}

func unreadableSuccessor(node ast.Expr) (string, error) {
	call, ok := node.(*ast.CallExpr)
	if !ok || unreadableIdent(call.Fun) != "successorIs" || len(call.Args) != 2 || call.Ellipsis.IsValid() {
		return "", errors.New("unsupported Successor declaration")
	}
	method, pattern := unreadableHTTPMethod(call.Args[0]), unreadableString(call.Args[1])
	switch method {
	case http.MethodPatch, http.MethodDelete, http.MethodPost, http.MethodPut:
	default:
		return "", fmt.Errorf("unsupported successor method %q", method)
	}
	if !strings.HasPrefix(pattern, "/") || strings.HasPrefix(pattern, "/api/") || strings.ContainsAny(pattern, "?#") {
		return "", fmt.Errorf("unsupported successor pattern %q", pattern)
	}
	return method + " /api/v2" + pattern, nil
}

func unreadableBodyArms(node ast.Expr) (string, []string, error) {
	body, ok := node.(*ast.CompositeLit)
	if !ok || unreadableIdent(body.Type) != "requestBody" {
		return "", nil, errors.New("unsupported Body declaration")
	}
	var kind string
	var arms ast.Expr
	for _, element := range body.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return "", nil, errors.New("unsupported unkeyed Body declaration")
		}
		switch unreadableIdent(field.Key) {
		case "Kind":
			kind = unreadableIdent(field.Value)
		case "Arms":
			arms = field.Value
		}
	}
	switch kind {
	case "bodyJSON":
		if arms != nil {
			return "", nil, errors.New("bodyJSON unexpectedly declares Arms")
		}
		return kind, nil, nil
	case "bodyStateUnion":
	default:
		return "", nil, fmt.Errorf("unsupported Body.Kind %q", kind)
	}
	union, ok := arms.(*ast.CompositeLit)
	if !ok {
		return "", nil, errors.New("Body.Arms is not a literal map")
	}
	mapType, ok := union.Type.(*ast.MapType)
	if !ok || unreadableIdent(mapType.Key) != "string" || len(union.Elts) == 0 {
		return "", nil, errors.New("Body.Arms is not a nonempty string-keyed map")
	}
	names := make([]string, 0, len(union.Elts))
	for _, element := range union.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return "", nil, errors.New("Body.Arms contains an unsupported entry")
		}
		name := unreadableString(field.Key)
		if name == "" || slices.Contains(names, name) {
			return "", nil, fmt.Errorf("Body.Arms contains an empty or duplicate arm %q", name)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return kind, names, nil
}

func unreadableIDKind(node ast.Node) (kind string, found bool) {
	ast.Inspect(node, func(each ast.Node) bool {
		literal, ok := each.(*ast.CompositeLit)
		if found || !ok {
			return !found
		}
		if unreadableIdent(literal.Type) != "idRoute" {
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

func unreadableCallerKind(node ast.Expr) string {
	rule, ok := node.(*ast.CompositeLit)
	if !ok {
		return ""
	}
	for _, element := range rule.Elts {
		if field, ok := element.(*ast.KeyValueExpr); ok && unreadableIdent(field.Key) == "Kind" {
			return unreadableIdent(field.Value)
		}
	}
	return ""
}

func unreadableIdent(node ast.Expr) string {
	switch name := node.(type) {
	case *ast.Ident:
		return name.Name
	case *ast.SelectorExpr:
		if exported := strings.TrimSuffix(name.Sel.Name, "ForAPI"); unreadableIdent(name.X) == "core" && exported != "" {
			return strings.ToLower(exported[:1]) + exported[1:]
		}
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
			lines = append(lines, "declaration\t"+name+"\tsight="+d.sight+"\tscope="+d.scope+"\tcaller="+d.caller+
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
