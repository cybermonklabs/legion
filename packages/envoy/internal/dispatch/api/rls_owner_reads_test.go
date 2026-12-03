package api

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestOwnerReadsAreTheListedRules (plan D5 of INFRA-6168, R3; R1 of dispatch://INFRA-7328/spec):
// every call of store.AsOwner, store.AsOwnerIn or store.QueueAsOwner in the module's non-test Go
// files names its rule, and the rules are the ones the declarations name. A call names a
// store.OwnerRule constant of internal/dispatch/store/owner_rules.go, whose comment is the rule's
// reason, or a parameter of type store.OwnerRule of the function that makes it, which that
// function's callers bind with such a constant. The rules a request may run are read from the
// declarations alone - each route's OwnerRules, each socket's (socketMounts) and each layer's
// (layerOwnerRules) - so no second list holds them.
//
// It fails for a call that names no rule, since a read or write as the owner whose rule nobody
// wrote is one nobody judged; for a rule a declaration names that no constant holds; and for a
// constant of a call's rule that no call passes, since the rule would judge nothing. A rule of a
// call that no route, socket or layer names is made only by the server's own work, which carries
// no owner rules and checks none (store.WithOwnerRules); the test prints each such rule with its
// calls. Which route reaches which call is TestEveryRouteDeclaresWhoMayCallIt's to hold (its owner
// operations subtest), which fails for a route that reaches a call whose rule it does not name.
func TestOwnerReadsAreTheListedRules(t *testing.T) {
	t.Parallel()
	uses, err := sharedOwnerRuleUses()
	if err != nil {
		t.Fatalf("read the module's owner rules: %v", err)
	}
	lookups := map[store.OwnerRule]bool{store.OwnerAsOfShadows: true}
	for _, lookup := range store.OwnerLookups {
		lookups[lookup.Rule] = true
	}
	named := ownerRulesNamed()
	for _, call := range uses.calls {
		if call.constant == "" && call.param == "" {
			t.Errorf("%s calls store.%s (%s) and names no rule: pass a store.OwnerRule constant of store/owner_rules.go, "+
				"or a parameter of type store.OwnerRule its callers bind", call.function, call.helper, call.site)
		}
	}
	held := map[store.OwnerRule]string{}
	helperRules := 0
	for _, name := range slices.Sorted(maps.Keys(uses.constants)) {
		value := uses.constants[name]
		held[value] = name
		if lookups[value] {
			continue
		}
		helperRules++
		sites := uses.passed[name]
		if len(sites) == 0 {
			t.Errorf("store.%s (%q) is passed at no call of the module: no owner operation makes the rule", name, string(value))
			continue
		}
		if len(named[value]) == 0 {
			t.Logf("store.%s (%q), passed at %s, is named by no route, socket or layer: only the server's own work makes it",
				name, string(value), strings.Join(sites, ", "))
		}
	}
	for _, rule := range slices.Sorted(maps.Keys(named)) {
		if held[rule] == "" {
			t.Errorf("%s names the owner rule %q, which no store.OwnerRule constant of store/owner_rules.go holds",
				strings.Join(named[rule], ", "), string(rule))
		}
	}
	t.Logf("the module makes %d calls of store.AsOwner, store.AsOwnerIn and store.QueueAsOwner; store declares %d owner rules, "+
		"%d of them the helpers' and %d the lookups'; the declarations and the layers name %d of them",
		len(uses.calls), len(uses.constants), helperRules, len(uses.constants)-helperRules, len(named))
}

// ownerRulesNamed is each owner rule a declaration names, with what names it: each row of the
// route table with the test hooks on, by "<method> <pattern>" at each version it mounts at, each
// socket of socketMounts, and each layer of layerOwnerRules.
func ownerRulesNamed() map[store.OwnerRule][]string {
	named := map[store.OwnerRule][]string{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		for _, rule := range route.OwnerRules {
			named[rule] = append(named[rule], route.Method+" "+route.Pattern)
		}
	}
	for _, socket := range socketMounts {
		for _, rule := range socket.OwnerRules {
			named[rule] = append(named[rule], socket.Method+" "+socket.Pattern)
		}
	}
	for _, layer := range slices.Sorted(maps.Keys(layerOwnerRules)) {
		for _, rule := range layerOwnerRules[layer] {
			named[rule] = append(named[rule], "the layer "+layer)
		}
	}
	return named
}

// ownerReadAt reports whether the reader at ("<package>/<file> <function>", a method as
// "<receiver type>.<name>", under internal/dispatch) reads as the owner: its function calls
// store.AsOwner, store.AsOwnerIn or store.QueueAsOwner, or a function the module hands one of them
// calls it inside the owner section it runs (ownerRuleUseSet.owners).
func ownerReadAt(t *testing.T, at string) bool {
	t.Helper()
	uses, err := sharedOwnerRuleUses()
	if err != nil {
		t.Fatalf("read the module's owner rules: %v", err)
	}
	fields := strings.Fields(at)
	if len(fields) < 2 {
		return false
	}
	directory := "internal/dispatch/" + path.Dir(fields[0])
	function := fields[1]
	if uses.owners[directory+" "+function] {
		return true
	}
	if dot := strings.LastIndexByte(function, '.'); dot >= 0 {
		return uses.owners[directory+" ."+function[dot+1:]]
	}
	return false
}

// ownerHelperCall is one call of store.AsOwner, store.AsOwnerIn or store.QueueAsOwner: the
// function that makes it ("<package directory under the module> <function>", a method as
// "<receiver type>.<name>"), where it is, and the rule it names: a constant of store/owner_rules.go
// by its name, or a parameter of type store.OwnerRule of that function by its name, or neither.
type ownerHelperCall struct {
	helper, function, site string
	constant, param        string
}

// ownerRuleUseSet is what the module's non-test files make of the owner rules: each constant of
// store/owner_rules.go by its name, with its value; each call of the three helpers; for each
// constant, the sites where a call is passed it as an argument, a helper's or a function's that
// takes the rule as a parameter; and owners, each function that reads or writes as the owner: one
// that calls a helper, by its key, and one a function the module hands a helper calls by name, by
// its package directory and its name, a method by its package directory and ".<name>".
type ownerRuleUseSet struct {
	constants map[string]store.OwnerRule
	calls     []ownerHelperCall
	passed    map[string][]string
	owners    map[string]bool
}

// sharedOwnerRuleUses is the module's owner rules, read once per test binary
// (readOwnerRuleUses).
var sharedOwnerRuleUses = sync.OnceValues(func() (ownerRuleUseSet, error) { return readOwnerRuleUses(moduleRoot) })

// envoyModulePath is the import path of the module under moduleRoot.
const envoyModulePath = "github.com/sjawhar/envoy/"

// readOwnerRuleUses reads the owner rules' constants from internal/dispatch/store/owner_rules.go
// under root, and their uses in the non-test files of each package of the module that names one: a
// package whose files call store.AsOwner, store.AsOwnerIn or store.QueueAsOwner (or one of the
// bare names, inside package store), or name a store.OwnerRule. It reads the files go/build's
// default context selects. AsOwnerIn's arms run the rule it is handed through store's own asOwner,
// which is no call of the three.
func readOwnerRuleUses(root string) (ownerRuleUseSet, error) {
	constants, err := readOwnerRuleConstants(root)
	if err != nil {
		return ownerRuleUseSet{}, err
	}
	dirs := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(content, []byte("AsOwner(")) || bytes.Contains(content, []byte("AsOwnerIn(")) || bytes.Contains(content, []byte("OwnerRule")) ||
			bytes.Contains(content, []byte("store.Owner")) {
			dirs[filepath.Dir(path)] = true
		}
		return nil
	})
	if err != nil {
		return ownerRuleUseSet{}, fmt.Errorf("walk the module: %w", err)
	}
	uses := ownerRuleUseSet{constants: constants, passed: map[string][]string{}, owners: map[string]bool{}}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		pkg, err := build.Default.ImportDir(dir, 0)
		if err != nil {
			return ownerRuleUseSet{}, fmt.Errorf("read the package in %s: %w", dir, err)
		}
		relative, err := filepath.Rel(root, dir)
		if err != nil {
			return ownerRuleUseSet{}, fmt.Errorf("name %s under the module: %w", dir, err)
		}
		relative = filepath.ToSlash(relative)
		fset := token.NewFileSet()
		for _, name := range pkg.GoFiles {
			file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return ownerRuleUseSet{}, fmt.Errorf("parse %s: %w", path.Join(relative, name), err)
			}
			uses.read(file, fset, pkg.Name, relative, name)
		}
	}
	return uses, nil
}

// read adds the uses of the owner rules in file, of package pkg in the module's directory
// relative, named name, to uses.
func (uses *ownerRuleUseSet) read(file *ast.File, fset *token.FileSet, pkg, relative, name string) {
	imported := map[string]string{}
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !strings.HasPrefix(importPath, envoyModulePath) {
			continue
		}
		local := path.Base(importPath)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		imported[local] = strings.TrimPrefix(importPath, envoyModulePath)
	}
	site := func(node ast.Node) string {
		return path.Join(relative, name) + ":" + strconv.Itoa(fset.Position(node.Pos()).Line)
	}
	constant := func(expression ast.Expr) string {
		switch named := ast.Unparen(expression).(type) {
		case *ast.SelectorExpr:
			if ident, ok := named.X.(*ast.Ident); ok && ident.Name == "store" && uses.constants[named.Sel.Name] != "" {
				return named.Sel.Name
			}
		case *ast.Ident:
			if pkg == "store" && uses.constants[named.Name] != "" {
				return named.Name
			}
		}
		return ""
	}
	// callee is the key of the function a call inside an owner section names: a function of
	// this package or of a package of the module it imports, and a method by ".<name>".
	callee := func(fun ast.Expr) string {
		switch fun := ast.Unparen(fun).(type) {
		case *ast.Ident:
			return relative + " " + fun.Name
		case *ast.SelectorExpr:
			if ident, ok := fun.X.(*ast.Ident); ok {
				if directory, ok := imported[ident.Name]; ok {
					return directory + " " + fun.Sel.Name
				}
			}
			return relative + " ." + fun.Sel.Name
		}
		return ""
	}
	for _, decl := range file.Decls {
		function, ok := decl.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		params := ownerRuleParams(function, pkg)
		key := relative + " " + declaredFunctionName(function)
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, argument := range call.Args {
				if passed := constant(argument); passed != "" {
					uses.passed[passed] = append(uses.passed[passed], site(argument))
				}
			}
			helper, at := ownerHelperRuleArgument(call.Fun, pkg)
			if helper == "" {
				return true
			}
			uses.owners[key] = true
			use := ownerHelperCall{helper: helper, function: key, site: site(call)}
			if at < len(call.Args) {
				use.constant = constant(call.Args[at])
				if ident, ok := ast.Unparen(call.Args[at]).(*ast.Ident); ok && use.constant == "" && params[ident.Name] {
					use.param = ident.Name
				}
			}
			uses.calls = append(uses.calls, use)
			for _, argument := range call.Args {
				section, ok := argument.(*ast.FuncLit)
				if !ok {
					continue
				}
				ast.Inspect(section.Body, func(node ast.Node) bool {
					if inner, ok := node.(*ast.CallExpr); ok {
						if named := callee(inner.Fun); named != "" {
							uses.owners[named] = true
						}
					}
					return true
				})
			}
			return true
		})
	}
}

// readOwnerRuleConstants is each store.OwnerRule constant internal/dispatch/store/owner_rules.go
// declares, by name, with its value, read from the file under root.
func readOwnerRuleConstants(root string) (map[string]store.OwnerRule, error) {
	path := filepath.Join(root, "internal", "dispatch", "store", "owner_rules.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	constants := map[string]store.OwnerRule{}
	for _, decl := range file.Decls {
		declaration, ok := decl.(*ast.GenDecl)
		if !ok || declaration.Tok != token.CONST {
			continue
		}
		for _, spec := range declaration.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			if typ, ok := value.Type.(*ast.Ident); !ok || typ.Name != "OwnerRule" {
				continue
			}
			for index, name := range value.Names {
				literal, ok := value.Values[index].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return nil, fmt.Errorf("%s: the owner rule %s is no string literal", path, name.Name)
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					return nil, fmt.Errorf("%s: read the owner rule %s: %w", path, name.Name, err)
				}
				constants[name.Name] = store.OwnerRule(text)
			}
		}
	}
	if len(constants) == 0 {
		return nil, fmt.Errorf("%s declares no store.OwnerRule constant", path)
	}
	return constants, nil
}

// ownerRuleParams is the names of function's parameters of type store.OwnerRule (OwnerRule inside
// package store).
func ownerRuleParams(function *ast.FuncDecl, pkg string) map[string]bool {
	params := map[string]bool{}
	for _, field := range function.Type.Params.List {
		isRule := false
		switch typ := field.Type.(type) {
		case *ast.SelectorExpr:
			ident, ok := typ.X.(*ast.Ident)
			isRule = ok && ident.Name == "store" && typ.Sel.Name == "OwnerRule"
		case *ast.Ident:
			isRule = pkg == "store" && typ.Name == "OwnerRule"
		}
		if isRule {
			for _, name := range field.Names {
				params[name.Name] = true
			}
		}
	}
	return params
}

// ownerHelperRuleArgument is the helper fun names, store.AsOwner, store.AsOwnerIn or
// store.QueueAsOwner (the selector, or the bare name inside package store), and the index of the
// argument that names its rule; "" for any other function.
func ownerHelperRuleArgument(fun ast.Expr, pkg string) (string, int) {
	name := ""
	switch fun := fun.(type) {
	case *ast.SelectorExpr:
		if ident, ok := fun.X.(*ast.Ident); ok && ident.Name == "store" {
			name = fun.Sel.Name
		}
	case *ast.Ident:
		if pkg == "store" {
			name = fun.Name
		}
	}
	switch name {
	case "AsOwner", "AsOwnerIn":
		return name, 2
	case "QueueAsOwner":
		return name, 1
	}
	return "", 0
}
