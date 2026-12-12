//go:build !race

// The guards are static, as lock_level_test.go's is and for the reason given there: they read the
// module's source, so the race detector adds nothing to them.

package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

// approvalInventoryFile is packages/contracts/testdata/approval-readers.json from this package: the
// approval reader inventory, whose members packages/contracts/src/approval-readers.test.ts
// describes. Each path in it is relative to packages/.
var approvalInventoryFile = filepath.Join("..", "..", "..", "..", "contracts", "testdata", "approval-readers.json")

const (
	// envoyModulePath is the envoy module's path (packages/envoy/go.mod).
	envoyModulePath = "github.com/sjawhar/envoy"
	// reviewModelPath is the package that declares model.ArtifactReview.
	reviewModelPath = envoyModulePath + "/internal/dispatch/model"
)

// namesReviewTable matches a string that names artifact_reviews as SQL names it: bare, quoted or
// schema-qualified (reviewTable), after no other character of a name. A column it qualifies
// (artifact_reviews.id) matches; an index named after it (artifact_reviews_by_artifact) does not.
var namesReviewTable = regexp.MustCompile(`(?:^|[^\w.])` + reviewTable)

// TestEveryEnvoyReviewHolderIsInTheApprovalInventory is the inventory's holding arm: each
// declaration of the envoy module that holds model.ArtifactReview is one an entry lists. Two
// things hold the review:
//   - a declared type, named or an alias, whose type reaches it through its storage
//     (reachesReview): a field, embedded or named, of a struct, anonymous ones included; the
//     element of a pointer, slice, array, map or channel; a type argument, of another module's
//     generic type too (atomic.Pointer[model.ArtifactReview]); and the storage of each named type
//     of the module it reaches, as model.MyReviewsResponse reaches the review through its rows of
//     model.MyReviewRow;
//   - a variable's type, or a type written in the source, that is the review or reaches it
//     through storage of its own without entering a named type of the module (holdsReview): a
//     variable, parameter or result of model.ArtifactReview or *model.ArtifactReview, a
//     model.ArtifactReview{} literal, a function type that takes or returns the review
//     (func(model.ArtifactReview, model.Event)), []model.ArtifactReview, an anonymous struct with
//     a field of it. A *docs.Ledger reaches the review only through Ledger's declaration, which the
//     first rule lists.
//
// What holds it is found in the type information listModule records for every package go list
// names in the module's root, and is listed where the text of an entry's anchor stands inside its
// declaration (holdingUnit): the function, or the type, variable or constant spec, at the top level
// of its file. Another anchor of the same file lists only its own declaration. An anchor of an
// envoy file whose text is empty or not in its file lists nothing, and fails this arm and the
// select arm (failInvalidAnchors).
//
// A non-test Go file of the module that go list's default build leaves out - a build constraint
// excludes it, it is under testdata, it is another module's or it declares another package - is
// read without types where it imports the review's package or a package that declares a holder,
// sits in such a package's directory, or names ArtifactReview (holdingReason): each of its
// declarations that names the review or a holder type is listed only by an anchor inside it
// (omittedHolders). The test logs each other such file.
//
// Its control is entry G16: without it the arm fails naming MyReviewRow and MyReviewsResponse in
// envoy/internal/dispatch/model/model.go.
func TestEveryEnvoyReviewHolderIsInTheApprovalInventory(t *testing.T) {
	t.Parallel()
	module := reviewModuleOf(t)
	info := module.modules.info
	type holding struct {
		pos  token.Pos
		what string
	}
	var found []holding
	// holderNames is the name of the review and of each declared type that holds it, which the
	// declarations of a file read without types are held to.
	holderNames := map[string]bool{module.review.Name(): true}
	for ident, object := range info.Defs {
		switch object := object.(type) {
		case *types.TypeName:
			if object != module.review && module.reachesReview(object.Type(), map[*types.Named]bool{}) {
				found = append(found, holding{ident.Pos(), "type " + object.Name()})
				holderNames[object.Name()] = true
			}
		case *types.Var:
			if !object.IsField() && object.Name() != "_" && module.holdsReview(object.Type()) {
				found = append(found, holding{ident.Pos(), "var " + object.Name() + " " + types.TypeString(object.Type(), byPackageName)})
			}
		}
	}
	for expression, value := range info.Types {
		if value.IsType() && module.holdsReview(value.Type) {
			found = append(found, holding{expression.Pos(), types.TypeString(value.Type, byPackageName)})
		}
	}
	slices.SortFunc(found, func(a, b holding) int { return cmp.Compare(a.pos, b.pos) })

	units := map[holdingUnit]string{}
	var order []holdingUnit
	holderDirs := map[string]bool{modulePackageDir(reviewModelPath): true}
	for _, holder := range found {
		unit, ok := module.declarationAt(holder.pos)
		if !ok {
			continue
		}
		holderDirs[path.Dir(unit.file)] = true
		if _, seen := units[unit]; !seen {
			units[unit] = holder.what
			order = append(order, unit)
		}
	}
	if !slices.ContainsFunc(order, func(unit holdingUnit) bool {
		return unit.file == "envoy/internal/dispatch/api/display_trees.go" && unit.name == "artifactReviewRead"
	}) {
		t.Errorf("the holding arm found no artifactReviewRead in envoy/internal/dispatch/api/display_trees.go, G4's wrapper of the review, so it read nothing it should: %v", order)
	}
	var unlisted []string
	for _, unit := range order {
		positions := module.modules.fset
		if !module.anchoredWithin(unit.file, positions.Position(unit.start).Offset, positions.Position(unit.end).Offset) {
			unlisted = append(unlisted, fmt.Sprintf("%s:%d: %s: %s", unit.file, positions.Position(unit.start).Line, unit.name, units[unit]))
		}
	}

	var omitted []omittedFile
	var unread []string
	for _, source := range sourcetest.ModuleSources(t) {
		file, err := inventoryPath(source.Path)
		if err != nil {
			t.Fatal(err)
		}
		if _, checked := module.checked[file]; checked {
			continue
		}
		if reason := holdingReason(source.File, file, holderDirs); reason != "" {
			omitted = append(omitted, omittedFile{source: source, file: file, reason: reason})
		} else {
			unread = append(unread, file)
		}
	}
	omittedUnlisted, declaresNone := module.omittedHolders(omitted, holderNames)
	unlisted = append(unlisted, omittedUnlisted...)
	unread = append(unread, declaresNone...)
	if len(unread) > 0 {
		t.Logf("these non-test files of the module are outside go list's default build and declare nothing that names a holder of the review:\n\t%s", strings.Join(unread, "\n\t"))
	}
	module.failInvalidAnchors(t)
	if len(unlisted) > 0 {
		t.Errorf("these declarations of the envoy module hold model.ArtifactReview, and no anchor of packages/contracts/testdata/approval-readers.json stands in them:\n\t%s",
			strings.Join(unlisted, "\n\t"))
	}
}

// holdingReason is why file, a file go list's default build leaves out, may hold the review: it
// imports the review's package or a package of holderDirs, sits in one of them, or names
// ArtifactReview; "" where it does none of those.
func holdingReason(syntax *ast.File, file string, holderDirs map[string]bool) string {
	if holderDirs[path.Dir(file)] {
		return "sits in " + path.Dir(file) + ", whose package holds the review"
	}
	for _, spec := range syntax.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err == nil && (imported == reviewModelPath || holderDirs[modulePackageDir(imported)]) {
			return "imports " + imported + ", whose package holds the review"
		}
	}
	if namedHolder(syntax, map[string]bool{"ArtifactReview": true}, nil) != "" {
		return "names ArtifactReview"
	}
	return ""
}

// omittedFile is a file go list's default build leaves out that may hold the review, and why
// (holdingReason).
type omittedFile struct {
	source       sourcetest.Source
	file, reason string
}

// omittedHolders is each declaration of omitted that names a holder in holderNames and in which no
// anchor's text stands, and each file of omitted that declares none. A type that one of omitted
// declares and that names a holder joins holderNames first, to a fixpoint, so a type holding another
// type of these files is held to it too. A name is matched without its package, so a declaration
// that names another package's type of a holder's name is held to it as well.
func (m *reviewModule) omittedHolders(omitted []omittedFile, holderNames map[string]bool) (unlisted, declaresNone []string) {
	for grew := true; grew; {
		grew = false
		for _, each := range omitted {
			ast.Inspect(each.source.File, func(node ast.Node) bool {
				spec, ok := node.(*ast.TypeSpec)
				if ok && !holderNames[spec.Name.Name] && namedHolder(spec.Type, holderNames, nil) != "" {
					holderNames[spec.Name.Name] = true
					grew = true
				}
				return true
			})
		}
	}
	for _, each := range omitted {
		declares := false
		for _, declared := range declarations(each.source.File) {
			name := namedHolder(declared.node, holderNames, declared.names)
			if name == "" {
				continue
			}
			declares = true
			start, end := each.source.Positions.Position(declared.start), each.source.Positions.Position(declared.end)
			if !m.anchoredWithin(each.file, start.Offset, end.Offset) {
				unlisted = append(unlisted, fmt.Sprintf("%s:%d: %s: not type-checked in go list's default build (it %s), and it names %s", each.file, start.Line, declared.name, each.reason, name))
			}
		}
		if !declares {
			declaresNone = append(declaresNone, each.file)
		}
	}
	return unlisted, declaresNone
}

// namedHolder is the first identifier under node that names one of names, but for the identifiers
// node declares (own), and "" where there is none.
func namedHolder(node ast.Node, names map[string]bool, own []*ast.Ident) string {
	named := ""
	ast.Inspect(node, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && names[ident.Name] && !slices.Contains(own, ident) {
			named = ident.Name
		}
		return named == ""
	})
	return named
}

// TestEveryEnvoyReviewSelectIsInTheApprovalInventory checks supported string source forms in
// every non-test Go file of the envoy module, those of internal/dispatch/docs, the package that
// owns artifact_reviews, among them. It requires an entry for a file where one of these forms
// names artifact_reviews (namesReviewTable): a statement the module scan assembles from literals
// and package-level values
// (sqlStatementsByFunction) over every non-test file; the value of a constant expression of a
// type-checked file, which resolves a constant declared in a function or imported from another
// package; and the value of a package-level variable bound to such a string (packageValues) where a
// file uses it, through its type information in a type-checked file and through the name the file
// gives the variable's package in one read without types, so an import under another name, such as
// d.InventoryReviewSQL for a variable of docs, is read too. A string that names the table where the
// scan cannot place it after a from or a join (readsReviewTable) counts as a read too, so a
// statement the scan cannot assemble - a table name handed to a function that splices it in, as
// asof's createdByTheCut("artifact_reviews") hands it to "select * from public." + table, or a
// format argument of fmt.Sprintf - is listed rather than passed over. A file is listed where the
// text of an entry's anchor stands in it, and an anchor of an envoy file whose text is empty or not
// in its file fails this arm as it fails the holding arm (failInvalidAnchors).
//
// Literals inside composites in the same file are scanned. The scan does not follow composite
// values or function return values across files, or resolve table names built only at run time.
//
// Its control is entry G16: without it the arm fails naming readMyReviews in
// envoy/internal/dispatch/api/reviews_mine.go.
func TestEveryEnvoyReviewSelectIsInTheApprovalInventory(t *testing.T) {
	t.Parallel()
	module := reviewModuleOf(t)
	info := module.modules.info
	sources := sourcetest.ModuleSources(t)
	constants, err := sourcetest.StringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string]string{}
	var order []string
	read := func(file, in, text string) {
		if !namesReviewTable.MatchString(text) {
			return
		}
		if _, seen := reads[file]; seen {
			return
		}
		how := "names artifact_reviews where the scan cannot place it after a from or a join"
		if readsReviewTable.MatchString(text) {
			how = "selects from artifact_reviews"
		}
		reads[file] = fmt.Sprintf("%s: %s: %s", in, how, text)
		order = append(order, file)
	}
	for _, source := range sources {
		file, err := inventoryPath(source.Path)
		if err != nil {
			t.Fatal(err)
		}
		for _, located := range sourcetest.SQLStatementsByFunction(source.File, constants) {
			read(file, cmp.Or(located.Function, located.Value, "outside a function"), located.Statement)
		}
	}

	values := module.packageValues(constants)
	type typedText struct {
		pos  token.Pos
		text string
	}
	var typed []typedText
	for expression, value := range info.Types {
		if value.Value != nil && value.Value.Kind() == constant.String {
			typed = append(typed, typedText{expression.Pos(), constant.StringVal(value.Value)})
		}
	}
	for ident, object := range info.Uses {
		variable, ok := object.(*types.Var)
		if !ok || variable.IsField() || variable.Pkg() == nil || variable.Parent() != variable.Pkg().Scope() {
			continue
		}
		if text, ok := values[variable.Pkg().Path()+"."+variable.Name()]; ok {
			typed = append(typed, typedText{ident.Pos(), text})
		}
	}
	slices.SortFunc(typed, func(a, b typedText) int { return cmp.Compare(a.pos, b.pos) })
	for _, each := range typed {
		text := sourcetest.SQLWhitespace.ReplaceAllString(strings.ToLower(each.text), " ")
		if !namesReviewTable.MatchString(text) {
			continue
		}
		if unit, ok := module.declarationAt(each.pos); ok {
			read(unit.file, unit.name, text)
		}
	}
	for _, source := range sources {
		file, err := inventoryPath(source.Path)
		if err != nil {
			t.Fatal(err)
		}
		if _, checked := module.checked[file]; checked {
			continue
		}
		imported := module.importNames(source.File)
		ast.Inspect(source.File, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			qualifier, ok := selector.X.(*ast.Ident)
			if !ok || imported[qualifier.Name] == "" {
				return true
			}
			if text, ok := values[imported[qualifier.Name]+"."+selector.Sel.Name]; ok {
				read(file, declarationName(source.File, selector.Pos()), text)
			}
			return true
		})
	}

	if _, ok := reads["envoy/internal/dispatch/api/reviews.go"]; !ok {
		t.Errorf("the select arm found no read in envoy/internal/dispatch/api/reviews.go, G3's review list, so it read nothing it should: %v", order)
	}
	var unlisted []string
	for _, file := range order {
		if len(module.anchors[file]) == 0 {
			unlisted = append(unlisted, file+": "+reads[file])
		}
	}
	module.failInvalidAnchors(t)
	if len(unlisted) > 0 {
		t.Errorf("these non-test files of the envoy module read artifact_reviews, and no anchor of packages/contracts/testdata/approval-readers.json stands in them:\n\t%s",
			strings.Join(unlisted, "\n\t"))
	}
}

// packageValues is the text, lowercased with its whitespace collapsed, of each package-level
// constant and variable of a type-checked file bound to a string the module scan renders
// (literalText, over constants), keyed by its package's import path and its name.
func (m *reviewModule) packageValues(constants map[string]string) map[string]string {
	values := map[string]string{}
	for _, source := range m.modules.sources {
		for _, declared := range source.File.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || (general.Tok != token.CONST && general.Tok != token.VAR) {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					object := m.modules.info.Defs[name]
					if object == nil || object.Pkg() == nil {
						continue
					}
					if text, ok := sourcetest.LiteralText(value.Values[index], source.File.Name.Name, constants); ok {
						values[object.Pkg().Path()+"."+name.Name] = sourcetest.SQLWhitespace.ReplaceAllString(strings.ToLower(text), " ")
					}
				}
			}
		}
	}
	return values
}

// importNames is the import path of each package syntax imports, by the name the file gives it: its
// own name for the import, else the name the package declares where the module's build checked it,
// else the last element of its path. A blank or dot import has no such name.
func (m *reviewModule) importNames(syntax *ast.File) map[string]string {
	names := map[string]string{}
	for _, spec := range syntax.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(imported)
		if pkg := m.modules.checked[imported]; pkg != nil {
			name = pkg.Name()
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		if name != "_" && name != "." {
			names[name] = imported
		}
	}
	return names
}

// reviewModule is the envoy module as both arms read it, loaded once per test binary
// (sharedReviewModule): every package go list names in the module's root, type-checked by
// listModule's importer, which fails on any type error.
type reviewModule struct {
	// root is packages/envoy in the checkout, which go list read.
	root    string
	modules *moduleImporter
	// review is model.ArtifactReview.
	review *types.TypeName
	// checked is each file the importer type-checked, by its path relative to packages/.
	checked map[string]sourcetest.Source
	// anchors is, by the file it names, the byte offset of each place where an anchor's text stands
	// in that file. An anchor whose text is empty or not in its file stands nowhere, and is in
	// invalid, by its entry's id, its file and its text, which fails both arms
	// (failInvalidAnchors).
	anchors map[string][]int
	invalid []string
}

// failInvalidAnchors fails t on each anchor of an envoy file that stands nowhere (invalid): both
// arms read every such anchor, and one whose text is empty or not in its file lists nothing.
func (m *reviewModule) failInvalidAnchors(t *testing.T) {
	t.Helper()
	if len(m.invalid) > 0 {
		t.Errorf("these anchors of packages/contracts/testdata/approval-readers.json are empty or cite text their file does not hold, so they list nothing:\n\t%s",
			strings.Join(m.invalid, "\n\t"))
	}
}

var sharedReviewModule = sync.OnceValues(loadReviewModule)

func reviewModuleOf(t *testing.T) *reviewModule {
	t.Helper()
	module, err := sharedReviewModule()
	if err != nil {
		t.Fatal(err)
	}
	return module
}

func loadReviewModule() (*reviewModule, error) {
	root, modules, err := listModule(&types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}, "./...")
	if err != nil {
		return nil, err
	}
	for _, importPath := range slices.Sorted(maps.Keys(modules.listed)) {
		if modules.listed[importPath].DepOnly {
			continue
		}
		if _, err := modules.Import(importPath); err != nil {
			return nil, fmt.Errorf("type-check %s: %w", importPath, err)
		}
	}
	if len(modules.problems) > 0 {
		return nil, fmt.Errorf("type-check the envoy module: %w", errors.Join(modules.problems...))
	}
	reviewPackage, ok := modules.checked[reviewModelPath]
	if !ok {
		return nil, fmt.Errorf("%s, the package of model.ArtifactReview, is gone: point the inventory's scans at the review's package", reviewModelPath)
	}
	review, ok := reviewPackage.Scope().Lookup("ArtifactReview").(*types.TypeName)
	if !ok {
		return nil, fmt.Errorf("model.ArtifactReview is gone from %s: point the inventory's scans at the review's type", reviewModelPath)
	}
	module := &reviewModule{root: root, modules: modules, review: review, checked: map[string]sourcetest.Source{}, anchors: map[string][]int{}}
	for _, source := range modules.sources {
		if file, ok := module.packagesPath(source.Path); ok {
			module.checked[file] = source
		}
	}
	data, err := os.ReadFile(approvalInventoryFile)
	if err != nil {
		return nil, fmt.Errorf("read the inventory: %w", err)
	}
	var inventory struct {
		Readers []struct {
			ID      string     `json:"id"`
			Anchors [][]string `json:"anchors"`
		} `json:"readers"`
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		return nil, fmt.Errorf("decode the inventory: %w", err)
	}
	for _, reader := range inventory.Readers {
		for _, anchor := range reader.Anchors {
			if len(anchor) != 2 {
				return nil, fmt.Errorf("an anchor of the inventory is not [file, text]: %q", anchor)
			}
			file, text := anchor[0], anchor[1]
			relative, ok := strings.CutPrefix(file, "envoy/")
			if !ok {
				// Another package's scans read the anchors of its files, each failing on one whose
				// text is empty or not in its file: a daemon file's in
				// TestEveryDaemonFileThatDecodesAnApprovalIsInTheInventory
				// (packages/daemon/internal/dispatch), a contracts file's in "every anchor of a
				// contracts file cites text that file holds"
				// (packages/contracts/src/approval-readers.test.ts), and one of a file under a tree
				// of deployed_sources in the approval-readers test of the package that holds the
				// tree, through deployedApprovalReaders (packages/envoy-client/test/approval-readers.ts).
				continue
			}
			content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relative)))
			start := len(module.anchors[file])
			for offset := 0; err == nil && text != ""; {
				index := strings.Index(string(content[offset:]), text)
				if index < 0 {
					break
				}
				module.anchors[file] = append(module.anchors[file], offset+index)
				offset += index + len(text)
			}
			if len(module.anchors[file]) == start {
				module.invalid = append(module.invalid, fmt.Sprintf("%s: %s: %q", reader.ID, file, text))
			}
		}
	}
	return module, nil
}

// packagesPath is file, an absolute path in the checkout, relative to packages/, and false for a
// file outside the module's root, such as another module of the workspace.
func (m *reviewModule) packagesPath(file string) (string, bool) {
	relative, err := filepath.Rel(m.root, file)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	return path.Join("envoy", filepath.ToSlash(relative)), true
}

// declaration is a declaration an entry lists: the function, or the type, variable or constant
// spec, at the top level of a file; the name it is listed by; the identifiers it declares; and its
// span, which for a spec of a declaration without parentheses holds its keyword too, where an
// anchor such as `type MyReviewRow struct {` starts.
type declaration struct {
	name       string
	names      []*ast.Ident
	node       ast.Node
	start, end token.Pos
}

// declarations is each declaration of syntax but its imports.
func declarations(syntax *ast.File) []declaration {
	var declared []declaration
	for _, decl := range syntax.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			declared = append(declared, declaration{name: decl.Name.Name, names: []*ast.Ident{decl.Name}, node: decl, start: decl.Pos(), end: decl.End()})
		case *ast.GenDecl:
			if decl.Tok == token.IMPORT {
				continue
			}
			for _, spec := range decl.Specs {
				each := declaration{node: decl, start: decl.Pos(), end: decl.End()}
				if decl.Lparen.IsValid() {
					each.node, each.start, each.end = spec, spec.Pos(), spec.End()
				}
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					each.name, each.names = spec.Name.Name, []*ast.Ident{spec.Name}
				case *ast.ValueSpec:
					each.names = spec.Names
					names := make([]string, len(spec.Names))
					for index, name := range spec.Names {
						names[index] = name.Name
					}
					each.name = strings.Join(names, ", ")
				}
				declared = append(declared, each)
			}
		}
	}
	return declared
}

// declarationName is the name of the declaration of syntax that holds pos.
func declarationName(syntax *ast.File, pos token.Pos) string {
	for _, declared := range declarations(syntax) {
		if pos >= declared.start && pos < declared.end {
			return declared.name
		}
	}
	return "outside a declaration"
}

// holdingUnit is a declaration of a type-checked file, by its file relative to packages/, its name
// and its span.
type holdingUnit struct {
	file, name string
	start, end token.Pos
}

// declarationAt is the declaration that holds pos, and false for a position in no type-checked file
// of the module.
func (m *reviewModule) declarationAt(pos token.Pos) (holdingUnit, bool) {
	positioned := m.modules.fset.File(pos)
	if positioned == nil {
		return holdingUnit{}, false
	}
	file, ok := m.packagesPath(positioned.Name())
	if !ok {
		return holdingUnit{}, false
	}
	source, ok := m.checked[file]
	if !ok {
		return holdingUnit{}, false
	}
	for _, declared := range declarations(source.File) {
		if pos >= declared.start && pos < declared.end {
			return holdingUnit{file: file, name: declared.name, start: declared.start, end: declared.end}, true
		}
	}
	return holdingUnit{file: file, name: "outside a declaration", start: source.File.Pos(), end: source.File.End()}, true
}

// anchoredWithin reports whether an anchor's text stands in file between the byte offsets start and
// end.
func (m *reviewModule) anchoredWithin(file string, start, end int) bool {
	return slices.ContainsFunc(m.anchors[file], func(offset int) bool { return offset >= start && offset < end })
}

// holdsReview reports whether typ, a variable's or a written type, is the review or holds it
// through storage of its own: it reaches the review without entering a named type of the module.
func (m *reviewModule) holdsReview(typ types.Type) bool {
	return m.reachesReview(typ, nil)
}

// reachesReview reports whether typ is the review or reaches it through the fields of a struct,
// the elements of pointers, slices, arrays, maps and channels, and the type arguments of a generic
// type. With entered nil it enters no named type of the module; otherwise it enters each one's
// underlying storage once, entered recording which, so a recursive type ends.
func (m *reviewModule) reachesReview(typ types.Type, entered map[*types.Named]bool) bool {
	switch typ := types.Unalias(typ).(type) {
	case *types.Named:
		if typ.Obj() == m.review {
			return true
		}
		arguments := typ.TypeArgs()
		for index := range arguments.Len() {
			if m.reachesReview(arguments.At(index), entered) {
				return true
			}
		}
		pkg := typ.Obj().Pkg()
		if entered == nil || entered[typ] || pkg == nil || m.modules.checked[pkg.Path()] == nil {
			return false
		}
		entered[typ] = true
		return m.reachesReview(typ.Underlying(), entered)
	case *types.Struct:
		for index := range typ.NumFields() {
			if m.reachesReview(typ.Field(index).Type(), entered) {
				return true
			}
		}
	case *types.Pointer:
		return m.reachesReview(typ.Elem(), entered)
	case *types.Slice:
		return m.reachesReview(typ.Elem(), entered)
	case *types.Array:
		return m.reachesReview(typ.Elem(), entered)
	case *types.Chan:
		return m.reachesReview(typ.Elem(), entered)
	case *types.Map:
		return m.reachesReview(typ.Key(), entered) || m.reachesReview(typ.Elem(), entered)
	}
	return false
}

// modulePackageDir is the directory, relative to packages/, of importPath, a package of the module,
// and "" for a package of no module of this tree.
func modulePackageDir(importPath string) string {
	if relative, ok := strings.CutPrefix(importPath, envoyModulePath+"/"); ok {
		return "envoy/" + relative
	}
	return ""
}

// byPackageName qualifies a type by its package's name, as the source writes it.
func byPackageName(pkg *types.Package) string {
	return pkg.Name()
}

// inventoryPath is file, a path of the module from this package, as the inventory writes it:
// relative to packages/.
func inventoryPath(file string) (string, error) {
	relative, err := filepath.Rel(sourcetest.ModuleRoot, file)
	if err != nil {
		return "", err
	}
	return path.Join("envoy", filepath.ToSlash(relative)), nil
}
