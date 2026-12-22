package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// identifierKeyedRereadsAPI is where a build's tree holds its api package, which declares the keyed
// routes whose replay re-reads its post.
const identifierKeyedRereadsAPI = "packages/envoy/internal/dispatch/api"

// wtobWB4bReplayVary is the Vary WB-4b holds B's keyed answer to: the merged line, except on a
// B-created replay of a route that re-reads its post at B (identifierWToBFixture.RereadRoutes, the
// pinned identifierKeyedRereadRoutesAtB), whose Vary is the lines B's key row stored for the first
// request (StoredHeaders), as stored. Such a replay without the stored headers is an error.
func wtobWB4bReplayVary(c *identifierWToBCase) ([]string, error) {
	route := identifierWToBRouteKey{strings.ToUpper(c.Request.Method), c.Request.Pattern}
	if c.Origin != wtobReplayBCreated || !c.Fixture.RereadRoutes[route] {
		return wtobVaryMerged, nil
	}
	stored := c.Fixture.StoredHeaders.Values("Vary")
	if len(stored) == 0 {
		return nil, fmt.Errorf("WB-4b: a replay of %s %s re-reads its post and sends the Vary its key's row stored, which the case does not give", route.Method, route.Pattern)
	}
	return stored, nil
}

// identifierKeyedRereadRoutes is every keyed route whose replay re-reads its post, as the build
// whose tree is dir declares them (keyedRereads, api/request_keys.go:278-287 at B 222d669e): each
// key of its keyedRereads table, an /api/v1 method and pattern that v1Route copies onto the route
// (api/routes_versions.go:652), and each routeRow of a route file that names its own Reread, which
// that build mounts under /api/v2 alone (Versions: onlyV2). A row naming other versions, or a key
// or row the reader cannot read as a method and a pattern, is an error naming it, never skipped.
func identifierKeyedRereadRoutes(dir string) (map[identifierWToBRouteKey]bool, error) {
	api := filepath.Join(dir, identifierKeyedRereadsAPI)
	routes := map[identifierWToBRouteKey]bool{}
	fset := token.NewFileSet()
	keys, err := parser.ParseFile(fset, filepath.Join(api, "request_keys.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	table := identifierKeyedRereadsTable(keys)
	if table == nil {
		return nil, fmt.Errorf("%s declares no keyedRereads table", filepath.Join(api, "request_keys.go"))
	}
	for _, elt := range table.Elts {
		kv, _ := elt.(*ast.KeyValueExpr)
		bin, _ := kv.Key.(*ast.BinaryExpr)
		if kv == nil || bin == nil || bin.Op != token.ADD {
			return nil, fmt.Errorf("keyedRereads key at %s is no method plus pattern", fset.Position(elt.Pos()))
		}
		method, ok := identifierHTTPMethod(bin.X)
		pattern, isString := identifierStringLit(bin.Y)
		if !ok || !isString {
			return nil, fmt.Errorf("keyedRereads key at %s is no method plus pattern", fset.Position(elt.Pos()))
		}
		routes[identifierWToBRouteKey{method, strings.TrimSpace(pattern)}] = true
	}
	files, err := filepath.Glob(filepath.Join(api, "route_*.go"))
	if err != nil {
		return nil, err
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		var rowErr error
		ast.Inspect(file, func(n ast.Node) bool {
			lit, _ := n.(*ast.CompositeLit)
			if lit == nil || rowErr != nil {
				return rowErr == nil
			}
			if typ, _ := lit.Type.(*ast.Ident); typ == nil || typ.Name != "routeRow" {
				return true
			}
			fields := map[string]ast.Expr{}
			for _, elt := range lit.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok {
						fields[key.Name] = kv.Value
					}
				}
			}
			if _, rereads := fields["Reread"]; !rereads {
				return true
			}
			method, ok := identifierHTTPMethod(fields["Method"])
			pattern, isString := identifierStringLit(fields["Pattern"])
			versions, _ := fields["Versions"].(*ast.Ident)
			switch {
			case !ok || !isString:
				rowErr = fmt.Errorf("routeRow at %s names a Reread but no method and pattern the reader reads", fset.Position(lit.Pos()))
			case versions == nil || versions.Name != "onlyV2":
				rowErr = fmt.Errorf("routeRow at %s names a Reread under versions other than onlyV2", fset.Position(lit.Pos()))
			default:
				routes[identifierWToBRouteKey{method, "/api/v2" + pattern}] = true
			}
			return false
		})
		if rowErr != nil {
			return nil, rowErr
		}
	}
	return routes, nil
}

// identifierKeyedRereadsTable is the composite literal of file's var keyedRereads, nil where it
// declares none.
func identifierKeyedRereadsTable(file *ast.File) *ast.CompositeLit {
	for _, decl := range file.Decls {
		gen, _ := decl.(*ast.GenDecl)
		if gen == nil || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, _ := spec.(*ast.ValueSpec)
			if vs == nil || len(vs.Names) != 1 || vs.Names[0].Name != "keyedRereads" || len(vs.Values) != 1 {
				continue
			}
			lit, _ := vs.Values[0].(*ast.CompositeLit)
			return lit
		}
	}
	return nil
}

// identifierHTTPMethod is the method e names as net/http's constant (http.MethodPost is POST).
func identifierHTTPMethod(e ast.Expr) (string, bool) {
	sel, _ := e.(*ast.SelectorExpr)
	if sel == nil {
		return "", false
	}
	if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "http" || !strings.HasPrefix(sel.Sel.Name, "Method") {
		return "", false
	}
	return strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method")), true
}

func identifierStringLit(e ast.Expr) (string, bool) {
	lit, _ := e.(*ast.BasicLit)
	if lit == nil || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

// identifierKeyedRereadRoutesAtB is every keyed route whose replay re-reads its post at B
// 222d669e, as identifierKeyedRereadRoutes reads B's tree there. WB-4b takes its routes from this
// list, never from a tree, so a rule's values hold no input from B's source;
// identifierKeyedRereadDrift holds the list to B's tree.
var identifierKeyedRereadRoutesAtB = map[identifierWToBRouteKey]bool{
	{http.MethodPatch, "/api/v1/comments/{id}"}:        true, // api/request_keys.go:279
	{http.MethodPost, "/api/v1/comments/{id}/resolve"}: true, // api/request_keys.go:280
	{http.MethodPost, "/api/v1/comments/{id}/reopen"}:  true, // api/request_keys.go:281
	{http.MethodPost, "/api/v1/comments/{id}/accept"}:  true, // api/request_keys.go:282
	{http.MethodPost, "/api/v1/comments/{id}/reject"}:  true, // api/request_keys.go:283
	{http.MethodPost, "/api/v1/comments/{id}/reply"}:   true, // api/request_keys.go:284
	{http.MethodPatch, "/api/v1/messages/{id}"}:        true, // api/request_keys.go:285
	{http.MethodPost, "/api/v1/messages/{id}/reply"}:   true, // api/request_keys.go:286
	{http.MethodDelete, "/api/v2/comments/{id}"}:       true, // api/route_api_v2_comments_{id}+delete.go:11, :37
	{http.MethodPatch, "/api/v2/comments/{id}"}:        true, // api/route_api_v2_comments_{id}+patch.go:9, :28
	{http.MethodPost, "/api/v2/comments/{id}/replies"}: true, // api/route_api_v2_comments_{id}_replies+post.go:12, :40
	{http.MethodPut, "/api/v2/comments/{id}/state"}:    true, // api/route_api_v2_comments_{id}_state+put.go:11, :46
	{http.MethodDelete, "/api/v2/messages/{id}"}:       true, // api/route_api_v2_messages_{id}+delete.go:12, :30
	{http.MethodPatch, "/api/v2/messages/{id}"}:        true, // api/route_api_v2_messages_{id}+patch.go:12, :27
	{http.MethodPost, "/api/v2/messages/{id}/replies"}: true, // api/route_api_v2_messages_{id}_replies+post.go:12, :43
}

// identifierKeyedRereadDrift names each route that the build whose tree is dir declares as
// re-reading its post (identifierKeyedRereadRoutes) and pinned lacks, and each route pinned holds
// that the tree does not declare, or says why the tree is unread; it is empty where the two sets
// are equal. WB-4b would hold B's replay of a route B added or dropped to a Vary B does not send.
func identifierKeyedRereadDrift(pinned map[identifierWToBRouteKey]bool, dir string) []string {
	declared, err := identifierKeyedRereadRoutes(dir)
	if err != nil {
		return []string{fmt.Sprintf("the keyed reread routes of %s are unread: %v", dir, err)}
	}
	var drift []string
	for route := range declared {
		if !pinned[route] {
			drift = append(drift, fmt.Sprintf("B's tree adds %s %s, which the pinned list lacks", route.Method, route.Pattern))
		}
	}
	for route := range pinned {
		if !declared[route] {
			drift = append(drift, fmt.Sprintf("B's tree drops %s %s, which the pinned list holds", route.Method, route.Pattern))
		}
	}
	slices.Sort(drift)
	return drift
}

// TestIdentifierKeyedRereadRoutesReadsTheBuildsRouteTable holds the reader to a tree laid out as
// B's: the table's /api/v1 keys and the /api/v2 rows that name a Reread, and an error naming a row
// it cannot read rather than a route left out.
func TestIdentifierKeyedRereadRoutesReadsTheBuildsRouteTable(t *testing.T) {
	t.Parallel()
	tree := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		api := filepath.Join(dir, identifierKeyedRereadsAPI)
		if err := os.MkdirAll(api, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(api, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	keys := `package api
var keyedRereads = map[string]keyedReread{
	http.MethodPatch + " /api/v1/comments/{id}":      (*server).rereadComment,
	http.MethodPost + " /api/v1/messages/{id}/reply": (*server).rereadMessageReply,
}
`
	replies := `package api
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/messages/{id}/replies", Versions: onlyV2, Reread: (*server).rereadMessageReply}
})
`
	plain := `package api
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/messages", Versions: onlyV2}
})
`
	got, err := identifierKeyedRereadRoutes(tree(t, map[string]string{"request_keys.go": keys, "route_a.go": replies, "route_b.go": plain}))
	if err != nil {
		t.Fatal(err)
	}
	want := []identifierWToBRouteKey{
		{"PATCH", "/api/v1/comments/{id}"}, {"POST", "/api/v1/messages/{id}/reply"}, {"POST", "/api/v2/messages/{id}/replies"},
	}
	if sorted := slices.SortedFunc(maps.Keys(got), func(a, b identifierWToBRouteKey) int { return strings.Compare(a.Method+a.Pattern, b.Method+b.Pattern) }); !slices.Equal(sorted, want) {
		t.Fatalf("routes %v, want %v", sorted, want)
	}
	for name, files := range map[string]map[string]string{
		"no table":                             {"request_keys.go": "package api\n", "route_a.go": replies},
		"a row under both versions":            {"request_keys.go": keys, "route_a.go": strings.Replace(replies, "onlyV2", "bothVersions", 1)},
		"a key that is no method plus pattern": {"request_keys.go": strings.Replace(keys, `http.MethodPatch + " /api/v1/comments/{id}"`, `patchComment`, 1)},
	} {
		if _, err := identifierKeyedRereadRoutes(tree(t, files)); err == nil {
			t.Errorf("%s: the reader must fail naming it", name)
		}
	}
}

// TestIdentifierKeyedRereadDriftNamesEachRouteBAddsOrDrops holds the drift check to a tree laid out
// as B's that declares the pinned list: that tree passes, and its keyedRereads table with one route
// more, or one route fewer, fails naming that route.
func TestIdentifierKeyedRereadDriftNamesEachRouteBAddsOrDrops(t *testing.T) {
	t.Parallel()
	tree := func(t *testing.T, routes map[identifierWToBRouteKey]bool) string {
		t.Helper()
		dir := t.TempDir()
		api := filepath.Join(dir, identifierKeyedRereadsAPI)
		if err := os.MkdirAll(api, 0o755); err != nil {
			t.Fatal(err)
		}
		constant := func(method string) string { return "http.Method" + method[:1] + strings.ToLower(method[1:]) }
		keys := "package api\nvar keyedRereads = map[string]keyedReread{\n"
		for i, route := range slices.SortedFunc(maps.Keys(routes), func(a, b identifierWToBRouteKey) int { return strings.Compare(a.Method+a.Pattern, b.Method+b.Pattern) }) {
			v2, ok := strings.CutPrefix(route.Pattern, "/api/v2")
			if !ok {
				keys += fmt.Sprintf("\t%s + %q: (*server).reread,\n", constant(route.Method), " "+route.Pattern)
				continue
			}
			row := fmt.Sprintf("package api\nvar _ = declareRow(func(s *server) routeRow {\n\treturn routeRow{Method: %s, Pattern: %q, Versions: onlyV2, Reread: (*server).reread}\n})\n", constant(route.Method), v2)
			if err := os.WriteFile(filepath.Join(api, fmt.Sprintf("route_%d.go", i)), []byte(row), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(api, "request_keys.go"), []byte(keys+"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	if drift := identifierKeyedRereadDrift(identifierKeyedRereadRoutesAtB, tree(t, identifierKeyedRereadRoutesAtB)); len(drift) != 0 {
		t.Errorf("a tree that declares the pinned list must pass: %v", drift)
	}
	more := maps.Clone(identifierKeyedRereadRoutesAtB)
	more[identifierWToBRouteKey{http.MethodDelete, "/api/v1/messages/{id}"}] = true
	fewer := maps.Clone(identifierKeyedRereadRoutesAtB)
	delete(fewer, identifierWToBRouteKey{http.MethodPatch, "/api/v1/comments/{id}"})
	for _, c := range []struct {
		name   string
		routes map[identifierWToBRouteKey]bool
		named  string
	}{
		{"a keyedRereads table with one route more", more, "B's tree adds DELETE /api/v1/messages/{id}, which the pinned list lacks"},
		{"a keyedRereads table with one route fewer", fewer, "B's tree drops PATCH /api/v1/comments/{id}, which the pinned list holds"},
	} {
		if drift := identifierKeyedRereadDrift(identifierKeyedRereadRoutesAtB, tree(t, c.routes)); !slices.Equal(drift, []string{c.named}) {
			t.Errorf("%s must fail naming %q alone: %v", c.name, c.named, drift)
		} else {
			t.Logf("must-fail control %s: %s", c.name, drift[0])
		}
	}
}
