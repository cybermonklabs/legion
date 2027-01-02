//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var twoReleasesColumns = []string{"id", "surface", "change", "client", "version", "operation", "status", "parts", "expect", "consumer"}

var twoReleasesRunStatuses = []string{"existing", "refusal", "accepted-break", "earlier-refusal"}

var twoReleasesCaseScripts = []string{"scripts/e2e/owner-steps.sh", "scripts/e2e/step-records.sh", "scripts/e2e/plan-roles.sh"}

const (
	twoReleasesCaseClient      = "scripts/e2e/owner-steps-client.ts"
	twoReleasesCaseTests       = "packages/daemon/internal/daemon"
	twoReleasesEarlierRefusals = "scripts/e2e/two-releases-earlier-refusals.sh"
)

var (
	twoReleasesProofLine   = regexp.MustCompile(`(?m)^\s*live_daemon_proof\s+'[^']*'\s+\S+\s+(Test\w+)`)
	twoReleasesClientCase  = regexp.MustCompile(`^(\s*)case "([^"]+)":`)
	twoReleasesPlaceholder = regexp.MustCompile(`\{[^{}/]*\}|%[sdvq]`)
	twoReleasesFixtureLine = regexp.MustCompile(`(?m)^fixtures=\(([^)]*)\)`)
)

type twoReleasesCall struct {
	kind   string
	method string
	key    string
	place  string
}

func (c twoReleasesCall) String() string {
	switch c.kind {
	case "route":
		if c.method == "" {
			return "a request to " + c.key
		}
		return "the request " + c.method + " " + c.key
	case "cli":
		return "the Dispatch CLI command " + c.key
	default:
		return "the client call " + c.key
	}
}

func (c twoReleasesCall) listedBy(row twoReleasesRow) bool {
	switch c.kind {
	case "route":
		for entry := range strings.SplitSeq(row.Surface, "; ") {
			method, path, ok := strings.Cut(entry, " ")
			if ok && strings.HasPrefix(path, "/") && twoReleasesRouteKey(path) == c.key && (c.method == "" || c.method == method) {
				return true
			}
		}
		return false
	case "cli":
		command, _, _ := strings.Cut(row.Operation, " ")
		return strings.Contains(row.Client, "Dispatch CLI") && command == c.key
	default:
		return row.Operation == c.key || c.key == "tool" && strings.HasSuffix(row.Client, " tool")
	}
}

func readTwoReleasesInventory(path string) ([]twoReleasesRow, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the inventory: %w", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	header := strings.Split(lines[0], "\t")
	column := map[string]int{}
	for i, name := range header {
		if !slices.Contains(twoReleasesColumns, name) {
			return nil, fmt.Errorf("%s:1 names the column %q; the columns are %v", twoReleasesInventory, name, twoReleasesColumns)
		}
		if _, repeated := column[name]; repeated {
			return nil, fmt.Errorf("%s:1 names the column %q twice", twoReleasesInventory, name)
		}
		column[name] = i
	}
	for _, name := range twoReleasesColumns {
		if _, ok := column[name]; !ok {
			return nil, fmt.Errorf("%s:1 lacks the column %q; the columns are %v", twoReleasesInventory, name, twoReleasesColumns)
		}
	}
	var rows []twoReleasesRow
	seen := map[string]bool{}
	for n, text := range lines[1:] {
		where := twoReleasesInventory + ":" + strconv.Itoa(n+2)
		if strings.TrimSpace(text) == "" {
			continue
		}
		fields := strings.Split(text, "\t")
		if len(fields) != len(header) {
			return nil, fmt.Errorf("%s has %d fields, and the header names %d: %q", where, len(fields), len(header), text)
		}
		field := func(name string) string { return fields[column[name]] }
		row := twoReleasesRow{ID: field("id"), Surface: field("surface"), Change: field("change"), Client: field("client"),
			Version: field("version"), Operation: field("operation"), Status: field("status"), Expect: field("expect"), Consumer: field("consumer")}
		if parts := field("parts"); parts != "-" {
			row.Parts = strings.Split(parts, ",")
		}
		if seen[row.ID] {
			return nil, fmt.Errorf("%s repeats the row %s", where, row.ID)
		}
		seen[row.ID] = true
		if err := row.check(); err != nil {
			return nil, fmt.Errorf("%s: row %s: %w", where, row.ID, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (row twoReleasesRow) check() error {
	for _, field := range []struct{ name, value string }{
		{"id", row.ID}, {"surface", row.Surface}, {"change", row.Change}, {"client", row.Client}, {"version", row.Version},
		{"operation", row.Operation}, {"expect", row.Expect}, {"consumer", row.Consumer},
	} {
		if strings.TrimSpace(field.value) == "" || field.value == "-" {
			return fmt.Errorf("the column %s is empty", field.name)
		}
	}
	if !slices.Contains(twoReleasesStatuses, row.Status) {
		return fmt.Errorf("the status %q is not one of %v", row.Status, twoReleasesStatuses)
	}
	runs := slices.Contains(twoReleasesRunStatuses, row.Status)
	if runs != (len(row.Parts) > 0) {
		return fmt.Errorf("the status %s comes with the parts %v; an operation of the status %v runs in a part, and a new-only or out-of-scope row runs in none",
			row.Status, row.Parts, twoReleasesRunStatuses)
	}
	for i, part := range row.Parts {
		if !slices.Contains(twoReleasesPartNames, part) || slices.Contains(row.Parts[:i], part) {
			return fmt.Errorf("the part %q is not a part, or it is named twice; the parts are %v", part, twoReleasesPartNames)
		}
	}
	switch row.Status {
	case "existing":
		if row.Expect != "ok" {
			return fmt.Errorf("an existing operation expects ok, not %q", row.Expect)
		}
	case "refusal", "accepted-break", "earlier-refusal":
		if row.Expect == "ok" {
			return fmt.Errorf("a %s row names the exact refusal its run gets, not ok", row.Status)
		}
	}
	if name, version := twoReleasesPackage(row.Version); name == "" || version == "" {
		return fmt.Errorf("the version %q is not <package>@<version>", row.Version)
	}
	if !strings.HasPrefix(row.Consumer, "tag:") {
		return fmt.Errorf("the consumer %q does not start with tag:, the earlier tree's file and line", row.Consumer)
	}
	return nil
}

func twoReleasesPackage(version string) (string, string) {
	at := strings.LastIndex(version, "@")
	if at <= 0 {
		return "", ""
	}
	return version[:at], version[at+1:]
}

func twoReleasesPackageVersions(tree string) (map[string]string, error) {
	versions := map[string]string{}
	for _, top := range []string{"packages", "plugins"} {
		root := filepath.Join(tree, top)
		if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != root && (entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".") || strings.Count(rel, string(filepath.Separator)) >= 2) {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Name() != "package.json" {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var manifest struct{ Name, Version string }
			if err := json.Unmarshal(data, &manifest); err != nil {
				return fmt.Errorf("decode %s: %w", path, err)
			}
			if manifest.Name == "" || manifest.Version == "" {
				return nil
			}
			if known, ok := versions[manifest.Name]; ok && known != manifest.Version {
				return fmt.Errorf("the earlier tree names the package %s at %s and at %s", manifest.Name, known, manifest.Version)
			}
			versions[manifest.Name] = manifest.Version
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read the package versions of the earlier tree %s: %w", tree, err)
		}
	}
	return versions, nil
}

func checkTwoReleasesInventory(checkout, tree string, rows []twoReleasesRow, versions map[string]string) error {
	var problems []string
	for _, row := range rows {
		name, pinned := twoReleasesPackage(row.Version)
		if shipped, ok := versions[name]; !ok {
			problems = append(problems, fmt.Sprintf("the row %s pins %s, and the earlier tree has no package %s", row.ID, row.Version, name))
		} else if shipped != pinned {
			problems = append(problems, fmt.Sprintf("the row %s pins %s, and the earlier tree ships %s@%s", row.ID, row.Version, name, shipped))
		}
	}
	calls, err := twoReleasesCaseCalls(tree)
	if err != nil {
		return err
	}
	for _, call := range calls {
		if !slices.ContainsFunc(rows, call.listedBy) {
			problems = append(problems, fmt.Sprintf("%s makes %s, and no row of the inventory lists it", call.place, call))
		}
	}
	data, err := os.ReadFile(filepath.Join(checkout, twoReleasesEarlierRefusals))
	if err != nil {
		return fmt.Errorf("read the earlier refusals: %w", err)
	}
	match := twoReleasesFixtureLine.FindSubmatch(data)
	if match == nil {
		return fmt.Errorf("%s has no fixtures=(...) line", twoReleasesEarlierRefusals)
	}
	fixtures := strings.Fields(string(match[1]))
	for _, row := range rows {
		if row.Status == "new-only" && !slices.Contains(fixtures, row.ID) {
			problems = append(problems, fmt.Sprintf("the new-only row %s is not a fixture of %s, which runs the earlier release's refusal on its own server", row.ID, twoReleasesEarlierRefusals))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("the inventory %s does not cover the earlier cases:\n%s", twoReleasesInventory, strings.Join(problems, "\n"))
}

func twoReleasesCaseCalls(tree string) ([]twoReleasesCall, error) {
	var calls []twoReleasesCall
	for _, script := range twoReleasesCaseScripts {
		data, err := os.ReadFile(filepath.Join(tree, script))
		if err != nil {
			return nil, fmt.Errorf("read the earlier case %s: %w", script, err)
		}
		match := twoReleasesProofLine.FindSubmatch(data)
		if match == nil {
			return nil, fmt.Errorf("the earlier case %s names no test on a live_daemon_proof line", script)
		}
		file, err := twoReleasesTestFile(tree, string(match[1]))
		if err != nil {
			return nil, err
		}
		found, err := twoReleasesGoCalls(tree, file)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("the earlier test file %s of %s makes no request or CLI call the check reads", file, script)
		}
		calls = append(calls, found...)
	}
	found, err := twoReleasesClientCalls(tree)
	if err != nil {
		return nil, err
	}
	return append(calls, found...), nil
}

func twoReleasesTestFile(tree, test string) (string, error) {
	files, err := filepath.Glob(filepath.Join(tree, twoReleasesCaseTests, "*_test.go"))
	if err != nil {
		return "", err
	}
	var found []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		if strings.Contains(string(data), "\nfunc "+test+"(t *testing.T) {") {
			found = append(found, twoReleasesCaseTests+"/"+filepath.Base(file))
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("the earlier tree declares %s in %v, want one file of %s", test, found, twoReleasesCaseTests)
	}
	return found[0], nil
}

func twoReleasesGoCalls(tree, rel string) ([]twoReleasesCall, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(tree, rel), nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse the earlier case %s: %w", rel, err)
	}
	place := func(pos token.Pos) string { return "tag:" + rel + ":" + strconv.Itoa(fset.Position(pos).Line) }
	var calls []twoReleasesCall
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if route := twoReleasesRouteIn(n); route != "" {
			calls = append(calls, twoReleasesCall{kind: "route", method: twoReleasesMethodOf(stack), key: route, place: place(n.Pos())})
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if command := twoReleasesCommandOf(call); command != "" {
				calls = append(calls, twoReleasesCall{kind: "cli", key: command, place: place(call.Pos())})
			}
		}
		stack = append(stack, n)
		return true
	})
	return calls, nil
}

func twoReleasesRouteIn(n ast.Node) string {
	var operands []ast.Expr
	switch e := n.(type) {
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return ""
		}
		operands = twoReleasesOperands(e)
	case *ast.BasicLit:
		operands = []ast.Expr{e}
	default:
		return ""
	}
	route := ""
	for _, operand := range operands {
		text, literal := twoReleasesString(operand)
		switch {
		case route == "" && literal && (strings.HasPrefix(text, "/legion/") || strings.HasPrefix(text, "/api/")):
			route = text
		case route == "":
		case literal:
			route += text
		default:
			route += "{}"
		}
	}
	if route == "" || strings.ContainsAny(route, " \t\n") {
		return ""
	}
	return twoReleasesRouteKey(route)
}

func twoReleasesOperands(e ast.Expr) []ast.Expr {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return twoReleasesOperands(e.X)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return append(twoReleasesOperands(e.X), twoReleasesOperands(e.Y)...)
		}
	}
	return []ast.Expr{e}
}

func twoReleasesRouteKey(route string) string {
	route, _, _ = strings.Cut(route, "?")
	return twoReleasesPlaceholder.ReplaceAllString(route, "{}")
}

func twoReleasesString(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(lit.Value)
	return text, err == nil
}

func twoReleasesMethodOf(stack []ast.Node) string {
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		case ast.Stmt, *ast.FuncLit:
			return ""
		case *ast.CallExpr:
			for _, arg := range n.Args {
				sel, ok := arg.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "http" && strings.HasPrefix(sel.Sel.Name, "Method") {
					return strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method"))
				}
			}
			if strings.Contains(strings.ToLower(twoReleasesCallee(n)), "read") {
				return "GET"
			}
		}
	}
	return ""
}

func twoReleasesCallee(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

func twoReleasesCommandOf(call *ast.CallExpr) string {
	if _, method := call.Fun.(*ast.SelectorExpr); method && twoReleasesCallee(call) == "cli" && len(call.Args) > 0 {
		command, _ := twoReleasesString(call.Args[0])
		return command
	}
	for i, arg := range call.Args {
		if inner, ok := arg.(*ast.CallExpr); ok && twoReleasesCallee(inner) == "dispatchCLI" && i+1 < len(call.Args) {
			command, _ := twoReleasesString(call.Args[i+1])
			return command
		}
	}
	return ""
}

func twoReleasesClientCalls(tree string) ([]twoReleasesCall, error) {
	data, err := os.ReadFile(filepath.Join(tree, twoReleasesCaseClient))
	if err != nil {
		return nil, fmt.Errorf("read the earlier client %s: %w", twoReleasesCaseClient, err)
	}
	var calls []twoReleasesCall
	inside, indent := false, ""
	for n, line := range strings.Split(string(data), "\n") {
		if !inside {
			inside = strings.Contains(line, "switch (request.call) {")
			continue
		}
		if match := twoReleasesClientCase.FindStringSubmatch(line); match != nil && (len(calls) == 0 || match[1] == indent) {
			indent = match[1]
			calls = append(calls, twoReleasesCall{kind: "client", key: match[2], place: "tag:" + twoReleasesCaseClient + ":" + strconv.Itoa(n+1)})
			continue
		}
		if len(calls) > 0 && line == indent+"default:" {
			return calls, nil
		}
	}
	return nil, errors.New("the earlier client " + twoReleasesCaseClient + " has no switch over request.call with cases and a default")
}
