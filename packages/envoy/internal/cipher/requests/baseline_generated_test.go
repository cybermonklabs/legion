package requests

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type baselineSelection struct {
	query    string
	bindings []string
}

type baselineQueries struct {
	statements map[string]string
	pageAPI    bool
	selections map[pendingSelectionShape]baselineSelection
	loads      map[PendingStates]baselineSelection
	// nil means the selected reader does not bind a generation. A nonnil value
	// comes from that reader's store declaration, never this build's constant.
	generation *int64
}

// pendingPage pairs the baseline's actual statement with its own bindings. Only
// a source with no page API may substitute its complete-list counterpart.
func (b baselineQueries) pendingPage(t testing.TB, login string, groups []string, states PendingStates, key pendingKey) (string, []any) {
	t.Helper()
	if b.selections != nil {
		shape := pendingSelectionShape{states: states, after: key.ID != "", expired: key.Expired}
		selection, ok := b.selections[shape]
		if !ok {
			t.Fatalf("baseline generated selection is missing shape %+v", shape)
		}
		args := make([]any, 0, len(selection.bindings))
		for _, role := range selection.bindings {
			switch role {
			case "identities":
				args = append(args, pendingIdentities(login, groups))
			case "size":
				args = append(args, MaxPendingPage+1)
			case "created_at":
				args = append(args, key.CreatedAt)
			case "id":
				args = append(args, key.ID)
			case "generation":
				args = append(args, *b.generation)
			default:
				t.Fatalf("unsupported baseline binding role %q", role)
			}
		}
		return selection.query, args
	}
	args := []any{login, record.AnyoneApprover, groups}
	name := "pendingForApproverQuery"
	pageName := "pendingPage"
	if states != (PendingStates{}) {
		name = "pendingOrExpiredForApproverQuery"
		pageName = "pendingStatesPage"
		args = append(args, states.Pending, states.Expired)
	}
	if b.pageAPI {
		if key.ID == "" {
			pageName += "FirstQuery"
		} else {
			pageName += "AfterQuery"
			if states != (PendingStates{}) {
				args = append(args, key.Expired)
			}
			args = append(args, key.CreatedAt, key.ID)
		}
		name = pageName
		args = append(args, MaxPendingPage+1)
	}
	query, ok := b.statements[name]
	if !ok {
		t.Fatalf("baseline page API is missing %s; refusing a complete-list substitute", name)
	}
	return query, args
}

// pendingPlanStatements captures a generated baseline's complete SQL read, using
// that selector's own candidates for its source-derived loader in one snapshot.
// Historical pages already load in one statement. The explicit lookahead case
// compares selectors only, never one side's selector with the other's full read.
func (b baselineQueries) pendingPlanStatements(t *testing.T, m *Machine, login string, page pendingPlanCase) []explaintest.Statement {
	t.Helper()
	query, args := b.pendingPage(t, login, m.groupApprovers(login, true), page.states, page.key)
	if b.selections != nil {
		selection := b.selections[pendingSelectionShape{states: page.states, after: page.key.ID != "", expired: page.key.Expired}]
		for i, role := range selection.bindings {
			if role == "size" {
				args[i] = page.limit + 1
			}
		}
	} else if b.pageAPI {
		args[len(args)-1] = page.limit + 1
	}
	statements := []explaintest.Statement{{SQL: query, Args: args}}
	if page.selectionOnly || b.selections == nil {
		return statements
	}
	load, ok := b.loads[page.states]
	if !ok || strings.TrimSpace(load.query) == "" {
		t.Fatalf("baseline generated page is missing its loader for states %+v; refusing a head-source substitute", page.states)
	}
	tx, err := m.Store.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	ids := accountingReadCandidates(t, tx, statements[0])
	if len(ids) == 0 {
		return statements
	}
	loadArgs := make([]any, len(load.bindings))
	for i, role := range load.bindings {
		if role != "ids" {
			t.Fatalf("unsupported baseline loading binding role %q", role)
		}
		loadArgs[i] = ids
	}
	loading := explaintest.Statement{SQL: load.query, Args: loadArgs}
	rows, err := tx.Query(t.Context(), loading.SQL, loading.Args...)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	return append(statements, loading)
}

func currentReadQuerySources(t testing.TB) map[string][]byte {
	t.Helper()
	sources := map[string][]byte{}
	for name, path := range map[string]string{
		"machine_read.go":       "machine_read.go",
		"pending_page.go":       "pending_page.go",
		"pending_membership.go": "../store/pending_membership.go",
	} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sources[name] = source
	}
	return sources
}

func requireRuntimeSelections(t testing.TB, current baselineQueries) {
	t.Helper()
	if len(current.selections) != len(pendingSelections) || len(current.selections) != 16 {
		t.Fatal("generated SQL source extraction differs from the sixteen executed pendingSelections")
	}
	for shape, query := range pendingSelections {
		if current.selections[shape].query != query {
			t.Fatalf("generated SQL source extraction differs from executed shape %+v", shape)
		}
	}
	if current.generation == nil || *current.generation != store.PendingMembershipGeneration {
		t.Fatal("generated source binding differs from this build's pending membership generation")
	}
	if len(current.loads) != 4 {
		t.Fatal("generated SQL source extraction differs from the four executed loading shapes")
	}
	for _, shape := range accountingLists {
		query := pendingLoadQuery
		if shape.states != (PendingStates{}) {
			query = pendingStatesLoadQuery
		}
		if load := current.loads[shape.states]; load.query != query || !reflect.DeepEqual(load.bindings, []string{"ids"}) {
			t.Fatalf("generated SQL source extraction differs from executed loading shape %+v", shape.states)
		}
	}
}

// extractGeneratedSelections executes the selected generator and loader declarations,
// pendingCandidates' actual query prefix, and the page's actual loading dispatch.
// Sentinel arguments identify binding roles without prescribing allocation or
// statement layout. Unknown dependencies and missing loaders fail extraction.
func extractGeneratedSelections(t testing.TB, sources map[string][]byte, listFrom string) (map[pendingSelectionShape]baselineSelection, map[PendingStates]baselineSelection, *int64) {
	t.Helper()
	set := token.NewFileSet()
	type declaration struct {
		node ast.Node
		text string
	}
	decls := map[string]declaration{}
	var pages []*ast.FuncDecl
	text := func(node ast.Node) string {
		position := set.Position(node.Pos())
		return string(sources[position.Filename][position.Offset:set.Position(node.End()).Offset])
	}
	for name, source := range sources {
		file, err := parser.ParseFile(set, name, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		add := func(name, prefix string, node ast.Node) {
			name = file.Name.Name + "." + name
			if _, exists := decls[name]; exists {
				t.Fatalf("duplicate baseline declaration %s", name)
			}
			decls[name] = declaration{node: node, text: prefix + text(node)}
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					add(decl.Name.Name, "", decl)
				} else if decl.Name.Name == "pendingPage" || decl.Name.Name == "PendingPageForApprover" {
					pages = append(pages, decl)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						add(spec.Name.Name, "type ", spec)
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							add(name.Name, decl.Tok.String()+" ", spec)
						}
					}
				}
			}
		}
	}
	fn, ok := decls["requests.pendingCandidates"].node.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		t.Fatal("baseline generated selections are missing pendingCandidates bindings")
	}
	params := map[string]string{}
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			params[name.Name] = types.ExprString(field.Type)
		}
	}
	if !maps.Equal(params, map[string]string{"ctx": "context.Context", "tx": "pgx.Tx", "identities": "[]string", "states": "PendingStates", "key": "pendingKey", "size": "int"}) {
		t.Fatal("unsupported baseline pendingCandidates input types")
	}
	var prefix strings.Builder
	var query *ast.CallExpr
	usesGeneration := false
	for _, statement := range fn.Body.List {
		if assignment, ok := statement.(*ast.AssignStmt); ok && len(assignment.Rhs) == 1 {
			if call, ok := assignment.Rhs[0].(*ast.CallExpr); ok {
				if method, ok := call.Fun.(*ast.SelectorExpr); ok && types.ExprString(method.X) == "tx" && method.Sel.Name == "Query" {
					query = call
					break
				}
			}
		}
		ast.Inspect(statement, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && types.ExprString(selector.X) == "store" && selector.Sel.Name == "PendingMembershipGeneration" {
				usesGeneration = true
			}
			return true
		})
		prefix.WriteString(text(statement))
		prefix.WriteByte('\n')
	}
	if query == nil || len(query.Args) != 3 || !query.Ellipsis.IsValid() || types.ExprString(query.Args[0]) != "ctx" {
		t.Fatal("unsupported baseline pendingCandidates query arguments")
	}
	var loadPrefix string
	var loadCall *ast.CallExpr
	for _, page := range pages {
		if page.Body == nil {
			continue
		}
		var prefix strings.Builder
		started := false
		for _, statement := range page.Body.List {
			if assignment, ok := statement.(*ast.AssignStmt); ok {
				if assignment.Tok == token.DEFINE && len(assignment.Lhs) == 1 && types.ExprString(assignment.Lhs[0]) == "load" {
					started = true
				}
				if len(assignment.Rhs) == 1 {
					if call, ok := assignment.Rhs[0].(*ast.CallExpr); ok {
						if method, ok := call.Fun.(*ast.SelectorExpr); ok && types.ExprString(method.X) == "m" && method.Sel.Name == "pendingRows" && started {
							if loadCall != nil || len(call.Args) != 6 || types.ExprString(call.Args[2]) != "states" {
								t.Fatal("unsupported or ambiguous baseline page loading dispatch")
							}
							loadPrefix, loadCall = prefix.String(), call
							break
						}
					}
				}
			}
			if started {
				prefix.WriteString(text(statement))
				prefix.WriteByte('\n')
			}
		}
	}
	if loadCall == nil {
		t.Fatal("baseline generated page is missing its loading dispatch")
	}
	var probe strings.Builder
	probe.WriteString("package main\nimport (\"strings\"; \"time\")\n")
	if usesGeneration {
		probe.WriteString("import \"baselineprobe/store\"\n")
	}
	probe.WriteString("const pendingListFrom = " + strconv.Quote(listFrom) + "\n")
	for _, name := range []string{"PendingStates", "pendingKey", "pendingAnchorArm", "pendingAnchorSplitExpiredArm", "pendingAnchorSelectionSQL", "pendingSelectionShape", "pendingSelections", "pendingLoadFrom", "pendingLoadQuery", "pendingStatesLoadQuery"} {
		decl, ok := decls["requests."+name]
		if !ok {
			t.Fatalf("baseline generated selections are missing declaration %s", name)
		}
		probe.WriteString(decl.text)
		probe.WriteByte('\n')
	}
	probe.WriteString("func probeBindings(identities []string, states PendingStates, key pendingKey, size int) (string, []any) {\n")
	probe.WriteString(prefix.String())
	probe.WriteString("return " + text(query.Args[1]) + ", " + text(query.Args[2]) + "\n}\n")
	probe.WriteString("func probeLoading(states PendingStates, ids []string) (string, []any) {\n")
	probe.WriteString(loadPrefix)
	probe.WriteString("return " + text(loadCall.Args[3]) + ", " + text(loadCall.Args[4]) + "\n}\n")
	probe.WriteString("var probeGeneration any\n")
	if usesGeneration {
		probe.WriteString("func init() { probeGeneration = store.PendingMembershipGeneration }\n")
	}
	// Keep harness imports out of the selected source's file scope, so they
	// cannot accidentally satisfy an otherwise unknown source dependency.
	var driver strings.Builder
	driver.WriteString("package main\nimport (\"encoding/json\"; \"os\"; \"reflect\"; \"time\")\n")
	driver.WriteString(`
func main() {
	type entry struct {
		Pending, Expired, After, CursorExpired bool
		SQL string
		Bindings []string
	}
	var generation *int64
	if probeGeneration != nil {
		value, ok := probeGeneration.(int64)
		if !ok { panic("unsupported source generation type") }
		generation = &value
	}
	entries := make([]entry, 0, 16)
	loading := make([]entry, 0, 4)
	identities, size := []string{"probe-identity-a", "probe-identity-b"}, 7919
	for _, states := range []PendingStates{{}, {Pending: true}, {Expired: true}, {Pending: true, Expired: true}} {
		ids := []string{"probe-candidate-a", "probe-candidate-b"}
		loadSQL, loadArgs := probeLoading(states, ids)
		load := entry{Pending: states.Pending, Expired: states.Expired, SQL: loadSQL}
		for _, arg := range loadArgs {
			if !reflect.DeepEqual(arg, ids) { panic("unsupported source loading binding") }
			load.Bindings = append(load.Bindings, "ids")
		}
		loading = append(loading, load)
		for _, after := range []bool{false, true} {
			for _, expired := range []bool{false, true} {
				key := pendingKey{Expired: expired}
				if after { key.CreatedAt, key.ID = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), "probe-cursor" }
				query, args := probeBindings(identities, states, key, size)
				row := entry{Pending: states.Pending, Expired: states.Expired, After: after, CursorExpired: expired, SQL: query}
				for _, arg := range args {
					roles := []string{}
					for role, value := range map[string]any{"identities": identities, "size": size, "created_at": key.CreatedAt, "id": key.ID} {
						if reflect.DeepEqual(arg, value) { roles = append(roles, role) }
					}
					if generation != nil && reflect.DeepEqual(arg, probeGeneration) { roles = append(roles, "generation") }
					if len(roles) != 1 { panic("unsupported or ambiguous source binding") }
					row.Bindings = append(row.Bindings, roles[0])
				}
				entries = append(entries, row)
			}
		}
	}
	if len(pendingSelections) != len(entries) { panic("incomplete generated selections") }
	if err := json.NewEncoder(os.Stdout).Encode(struct { Entries, Loading []entry; Generation *int64 }{entries, loading, generation}); err != nil { panic(err) }
}
`)
	dir := t.TempDir()
	packageDir := filepath.Join(dir, "src", "baselineprobe")
	if err := os.MkdirAll(packageDir, 0700); err != nil {
		t.Fatal(err)
	}
	if usesGeneration {
		decl, ok := decls["store.PendingMembershipGeneration"]
		if !ok || !strings.HasPrefix(decl.text, "const ") {
			t.Fatal("baseline generation binding has no store constant")
		}
		storeDir := filepath.Join(packageDir, "store")
		if err := os.Mkdir(storeDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(storeDir, "generation.go"), []byte("package store\n"+decl.text+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(packageDir, "selected.go"), []byte(probe.String()), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(packageDir, "probe.go")
	if err := os.WriteFile(path, []byte(driver.String()), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "run", ".")
	cmd.Dir = packageDir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GO111MODULE=off", "GOPATH="+dir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("compile/run selected baseline pendingSelections: %v: %s", err, output)
	}
	var result struct {
		Entries []struct {
			Pending, Expired, After, CursorExpired bool
			SQL                                    string
			Bindings                               []string
		}
		Loading []struct {
			Pending, Expired bool
			SQL              string
			Bindings         []string
		}
		Generation *int64
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode selected baseline pendingSelections: %v: %s", err, output)
	}
	out := map[pendingSelectionShape]baselineSelection{}
	parameters := regexp.MustCompile(`\$([0-9]+)\b`)
	for _, entry := range result.Entries {
		shape := pendingSelectionShape{states: PendingStates{Pending: entry.Pending, Expired: entry.Expired}, after: entry.After, expired: entry.CursorExpired}
		if _, duplicate := out[shape]; duplicate || strings.TrimSpace(entry.SQL) == "" {
			t.Fatalf("baseline generated selection has a duplicate or empty shape %+v", shape)
		}
		roles := map[string]bool{}
		for _, role := range entry.Bindings {
			if roles[role] {
				t.Fatalf("baseline generated shape %+v repeats binding %s", shape, role)
			}
			roles[role] = true
		}
		if !roles["identities"] || !roles["size"] || roles["created_at"] != shape.after || roles["id"] != shape.after || roles["generation"] != (result.Generation != nil) {
			t.Fatalf("baseline generated shape %+v has unsupported bindings %v", shape, entry.Bindings)
		}
		seen := map[int]bool{}
		for _, match := range parameters.FindAllStringSubmatch(entry.SQL, -1) {
			index, err := strconv.Atoi(match[1])
			if err != nil || index < 1 || index > len(entry.Bindings) {
				t.Fatalf("baseline generated shape %+v has unsupported parameter %s for %d bindings", shape, match[0], len(entry.Bindings))
			}
			seen[index] = true
		}
		if len(seen) != len(entry.Bindings) {
			t.Fatalf("baseline generated shape %+v has %d SQL parameters for %d bindings", shape, len(seen), len(entry.Bindings))
		}
		out[shape] = baselineSelection{query: entry.SQL, bindings: entry.Bindings}
	}
	if len(out) != 16 {
		t.Fatalf("baseline generated selections have %d shapes, want all sixteen", len(out))
	}
	loads := map[PendingStates]baselineSelection{}
	for _, entry := range result.Loading {
		states := PendingStates{Pending: entry.Pending, Expired: entry.Expired}
		if _, duplicate := loads[states]; duplicate || strings.TrimSpace(entry.SQL) == "" || !reflect.DeepEqual(entry.Bindings, []string{"ids"}) {
			t.Fatalf("baseline generated loading shape %+v has duplicate/empty SQL or unsupported bindings %v", states, entry.Bindings)
		}
		matches := parameters.FindAllStringSubmatch(entry.SQL, -1)
		if len(matches) == 0 {
			t.Fatalf("baseline generated loading shape %+v has no candidate-id parameter", states)
		}
		for _, match := range matches {
			if match[1] != "1" {
				t.Fatalf("baseline generated loading shape %+v has unsupported parameter %s", states, match[0])
			}
		}
		loads[states] = baselineSelection{query: entry.SQL, bindings: entry.Bindings}
	}
	if len(loads) != 4 {
		t.Fatalf("baseline generated loading has %d shapes, want all four", len(loads))
	}
	return out, loads, result.Generation
}

func recordBaselineQueries(t testing.TB, read func(testing.TB) baselineQueries) (baselineQueries, string) {
	t.Helper()
	recorder := &fatalRecorder{TB: t}
	var queries baselineQueries
	done := make(chan struct{})
	go func() {
		defer close(done)
		queries = read(recorder)
	}()
	<-done
	return queries, recorder.message
}

func TestGeneratedBaselineSelectionsMatchEveryRuntimeShape(t *testing.T) {
	t.Parallel()
	current := evaluateReadQueries(t, currentReadQuerySources(t))
	requireRuntimeSelections(t, current)
	t.Logf("source-derived selections match all %d runtime shapes, including generation bindings", len(current.selections))
}

func TestGeneratedBaselineSelectionsRefuseIncompleteSources(t *testing.T) {
	t.Parallel()
	sources := currentReadQuerySources(t)
	page := string(sources["pending_page.go"])
	for _, row := range []struct{ name, old, replacement string }{
		{"missing dependency", "func pendingAnchorArm(", "func unknownAnchorArm("},
		{"unknown dependency", "family, active := column,", "family, active := unknownDependency(column),"},
		{"compiler failure", "family, active := column,", "family, active := false,"},
		{"missing shape", "out[pendingSelectionShape{states: states, after: after, expired: expired}] =", "if states.Pending && states.Expired && after && expired { continue }; out[pendingSelectionShape{states: states, after: after, expired: expired}] ="},
		{"empty output", "return out\n}()", "clear(out); return out\n}()"},
		{"empty SQL", "return `with pending_generation as materialized (", "return ``; return `with pending_generation as materialized ("},
		{"unknown binding", "args = append(args, identities, size)", "args = append(args, identities, states.Pending)"},
		{"unknown binding type", "args = append(args, identities, size)", "args = append(args, identities, int64(size))"},
		{"unknown prefix dependency", "args = append(args, identities, size)", "args = append(args, unknownBindings(identities), size)"},
		{"unknown input type", "size int)", "size int64)"},
		{"unsupported query arguments", "tx.Query(ctx, query, args...)", "tx.Query(ctx, query, args)"},
		{"missing generation binding", "args = append(args, store.PendingMembershipGeneration)", ""},
		{"missing SQL parameter", "generation := \"$3\"", "generation := \"$2\""},
		{"missing loader declaration", "pendingLoadFrom = func()", "unknownLoadFrom = func()"},
		{"missing stored loader", "pendingLoadQuery       =", "unknownLoadQuery       ="},
		{"missing states loader", "pendingStatesLoadQuery =", "unknownStatesLoadQuery ="},
		{"missing loading dispatch", "load := pendingLoadQuery", "unknownLoad := pendingLoadQuery"},
		{"unknown loading dependency", "load := pendingLoadQuery", "load := unknownLoader(pendingLoadQuery)"},
		{"empty loading SQL", "load := pendingLoadQuery", "load := \"\""},
		{"unknown loading binding", "load, []any{ids}, &pendingScan", "load, []any{len(ids)}, &pendingScan"},
		{"missing loading binding", "load, []any{ids}, &pendingScan", "load, []any{}, &pendingScan"},
		{"unsupported loading parameter", "where cr.id = any($1::text[]) order by cr.created_at desc, cr.id desc", "where cr.id = any($2::text[]) order by cr.created_at desc, cr.id desc"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if strings.Count(page, row.old) != 1 {
				t.Fatalf("mutation %s has %d source matches, want one", row.name, strings.Count(page, row.old))
			}
			mutated := maps.Clone(sources)
			mutated["pending_page.go"] = []byte(strings.Replace(page, row.old, row.replacement, 1))
			got, refusal := recordBaselineQueries(t, func(tb testing.TB) baselineQueries { return evaluateReadQueries(tb, mutated) })
			if !reflect.DeepEqual(got, baselineQueries{}) || refusal == "" {
				t.Fatalf("queries=%v refusal=%q, want explicit refusal and no oracle", got, refusal)
			}
		})
	}
	for _, name := range []string{"machine_read.go", "pending_membership.go"} {
		t.Run("missing "+name, func(t *testing.T) {
			t.Parallel()
			mutated := maps.Clone(sources)
			delete(mutated, name)
			got, refusal := recordBaselineQueries(t, func(tb testing.TB) baselineQueries { return evaluateReadQueries(tb, mutated) })
			if !reflect.DeepEqual(got, baselineQueries{}) || refusal == "" {
				t.Fatalf("queries=%v refusal=%q, want missing-source refusal and no oracle", got, refusal)
			}
		})
	}
}

func TestGeneratedBaselineBindingsFollowSelectedSource(t *testing.T) {
	t.Parallel()
	sources := currentReadQuerySources(t)
	current := evaluateReadQueries(t, sources)
	for _, row := range []struct {
		name, file, old, replacement string
		generation                   int64
	}{
		{"literal allocation", "pending_page.go", "args := make([]any, 0, 5)\n\targs = append(args, identities, size)", "args := []any{identities, size}", store.PendingMembershipGeneration},
		{"selected generation", "pending_membership.go", "const PendingMembershipGeneration int64 = " + strconv.FormatInt(store.PendingMembershipGeneration, 10), "const PendingMembershipGeneration int64 = " + strconv.FormatInt(store.PendingMembershipGeneration+1, 10), store.PendingMembershipGeneration + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			source := string(sources[row.file])
			if strings.Count(source, row.old) != 1 {
				t.Fatalf("mutation %s has %d source matches, want one", row.name, strings.Count(source, row.old))
			}
			mutated := maps.Clone(sources)
			mutated[row.file] = []byte(strings.Replace(source, row.old, row.replacement, 1))
			selected := evaluateReadQueries(t, mutated)
			if !reflect.DeepEqual(selected.selections, current.selections) || selected.generation == nil || *selected.generation != row.generation {
				t.Fatalf("source change altered selections/binding roles or ignored source generation: generation=%v, want %d", selected.generation, row.generation)
			}
		})
	}
}

func TestGeneratedBaselineLoadingFollowsSelectedSource(t *testing.T) {
	t.Parallel()
	sources := currentReadQuerySources(t)
	current := evaluateReadQueries(t, sources)
	for _, row := range []struct {
		name, declaration string
		states            bool
	}{
		{"stored", "pendingLoadQuery       =", false},
		{"states", "pendingStatesLoadQuery =", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			page := string(sources["pending_page.go"])
			if strings.Count(page, row.declaration) != 1 {
				t.Fatalf("loader declaration %s has %d source matches, want one", row.name, strings.Count(page, row.declaration))
			}
			selectedSources := maps.Clone(sources)
			selectedSources["pending_page.go"] = []byte(strings.Replace(page, row.declaration, row.declaration+` "/* selected baseline loader */ " +`, 1))
			selected := evaluateReadQueries(t, selectedSources)
			if !reflect.DeepEqual(selected.selections, current.selections) {
				t.Fatal("changing only the selected loader changed its selectors")
			}
			for _, shape := range accountingLists {
				want := current.loads[shape.states]
				if (shape.states != (PendingStates{})) == row.states {
					want.query = "/* selected baseline loader */ " + want.query
				}
				if got := selected.loads[shape.states]; !reflect.DeepEqual(got, want) {
					t.Fatalf("loading shape %+v ignored selected source: got=%+v want=%+v", shape.states, got, want)
				}
			}
		})
	}
}
