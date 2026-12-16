package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// grammarKind is what a call the grammar census finds does with a text's grammar.
type grammarKind int

const (
	// originConstructor names a text's origin: pmdoc.InputText, ServerText, FlatText, RenderedText
	// or StoredText, or a function or method of the module whose results hold a pmdoc.Text, in any
	// container or type of the module that holds one (grammarModule), called or passed as the origin
	// of a text a row may hold.
	originConstructor grammarKind = iota
	// blockAskReference registers a copy of a block ask's text: askCopy with the askRef it passes,
	// or chosenLabels for an answer's labels.
	blockAskReference
	// renderingReadCall takes a text's rendering read (pmdoc.Text.RenderingRead), which carries no
	// cut, so only a parse or a comparison may take it.
	renderingReadCall
	// rawGrammarChoice chooses a grammar outside pmdoc with no text's origin:
	// pmdoc.DisplayFlatTextGrammar, DisplayRenderingGrammar, FlatTextRead, UnstampedRead or a
	// pmdoc.RenderingRead literal.
	rawGrammarChoice
	// bareInputGrammar reads pmdoc.DisplayGrammarNow, which no entry may allow.
	bareInputGrammar
	// originlessText makes a pmdoc.Text with no origin, a literal or a var of the type, which no
	// entry may allow.
	originlessText
)

var (
	grammarOrigins       = map[string]bool{"InputText": true, "ServerText": true, "FlatText": true, "RenderedText": true, "StoredText": true}
	grammarRawChoices    = map[string]bool{"DisplayFlatTextGrammar": true, "DisplayRenderingGrammar": true, "FlatTextRead": true, "UnstampedRead": true}
	grammarAskReferences = map[string]bool{"askCopy": true, "chosenLabels": true}
)

// grammarModulePath is the envoy module's path (packages/envoy/go.mod), which the import of each of
// its packages starts with.
const grammarModulePath = "github.com/sjawhar/envoy"

// grammarSourcePrefix is what the path of every source of the module starts with among its parsed
// sources (moduleSources); the census keys a file by the rest of its path, its path in
// packages/envoy.
const grammarSourcePrefix = moduleRoot + "/"

// grammarPmdocDir is package pmdoc's directory, and grammarAPIDir package api's, whose askCopy and
// chosenLabels are the block-ask references the census holds.
const (
	grammarPmdocDir = "internal/dispatch/pmdoc"
	grammarAPIDir   = "internal/dispatch/api"
)

// grammarCensusOutOfScope is every package the census does not read, by its directory in
// packages/envoy, with why; it reads every other non-test Go file of the module.
var grammarCensusOutOfScope = map[string]string{
	grammarPmdocDir: "package pmdoc defines the origins and the grammars the census holds every other package to, " +
		"so its own uses of them are their definitions",
}

// grammarSite is one call the census scan finds: what it does with a grammar, the file in
// packages/envoy and the function it stands in, and the call as go/printer writes it.
type grammarSite struct {
	kind     grammarKind
	file     string
	function string
	call     string
}

// finding is what the census tells the author of site where no entry lists it, or, for a refused
// kind, wherever it stands.
func (site grammarSite) finding() string {
	at := fmt.Sprintf("`%s` in `%s` (`%s`)", site.call, site.function, site.file)
	switch site.kind {
	case originConstructor:
		return at + " is not on the grammar census. Decide which origin its text was written in - for a call of " +
			"a function that returns a pmdoc.Text, which origin the arguments it is called with choose: request " +
			"input a request sent with no stamp (InputText), unstamped text the server or a catalogue writes " +
			"itself (ServerText), the flat text of a document's block or a copy of it (FlatText), renderer-written " +
			"text in the grammar its render names (RenderedText), or a stored version's text under its stamp " +
			"(StoredText); then add the call to grammarCensus with why."
	case blockAskReference:
		return at + " copies a block ask's text and is not on the grammar census. Decide which text of which " +
			"ask it copies: the question (askQuestionPart), with block where the caller already read the ask as " +
			"a block ask and head where the copy may be a head of the question, or the answer part " +
			"(askAnswerPart), which draws piece by piece by the answer the ask holds now; for chosenLabels, the " +
			"answer whose labels it draws and whether its ask is a block ask; then add the call to grammarCensus " +
			"with why."
	case renderingReadCall:
		return at + " takes a text's rendering read and is not on the grammar census. A reader that draws a " +
			"display tree reads the text's Grammar, which keeps a cut; only a parse or a comparison may take " +
			"RenderingRead. Decide which this is: read Grammar if the call draws a tree, and else add the call " +
			"to grammarCensus with why it is a parse or a comparison."
	case rawGrammarChoice:
		return at + " chooses a grammar with no text's origin and is not on the grammar census. Make the text " +
			"a pmdoc.Text with the constructor that names its origin (InputText, ServerText, FlatText, " +
			"RenderedText or StoredText) and read its Grammar or RenderingRead; where no text can carry the " +
			"choice - a parse of a version's markdown under its stamp, a read returned beside an error - add " +
			"the call to grammarCensus with why it is a parse and not a registration."
	case bareInputGrammar:
		return at + " reads this build's input grammar bare, which no grammarCensus entry can allow. The input " +
			"grammar is reached only through pmdoc.InputText, so the text says it is request input: make the " +
			"text a pmdoc.Text with the constructor that names its origin and read its Grammar."
	case originlessText:
		return at + " makes a pmdoc.Text with no origin, which no grammarCensus entry can allow. A zero Text " +
			"holds no markdown and draws nothing, so a text made so is only ever an unset one, and making one on " +
			"purpose hides a forgotten text. Make it where its text is known, with the constructor that names " +
			"its origin (InputText, ServerText, FlatText, RenderedText or StoredText)."
	}
	return at + " is of no kind the grammar census knows."
}

// staleGrammarEntry is what the census says of an entry no call of the module answers.
func staleGrammarEntry(file, function, call string) string {
	return fmt.Sprintf("grammarCensus lists `%s` in `%s` (`%s`), and no call answers it, so the entry says "+
		"nothing. Delete it, or key it by the function and the call that make the text now.", call, function, file)
}

// grammarEntryWithoutReason is what the census says of an entry that gives no reason.
func grammarEntryWithoutReason(file, function, call string) string {
	return fmt.Sprintf("grammarCensus lists `%s` in `%s` (`%s`) with no reason. Write why the text's "+
		"source is in that grammar.", call, function, file)
}

// grammarCensusFile is source's path in packages/envoy, and whether the census reads it: every
// non-test Go file of the module outside the packages grammarCensusOutOfScope names.
func grammarCensusFile(source moduleSource) (string, bool) {
	file, under := strings.CutPrefix(filepath.ToSlash(source.path), grammarSourcePrefix)
	_, excluded := grammarCensusOutOfScope[path.Dir(file)]
	return file, under && !excluded
}

// grammarCensusFindings is every finding of the census over sources against census, sorted: a
// refused call, a call no entry lists, an entry with no reason, and an entry no call answers.
func grammarCensusFindings(sources []moduleSource, census map[string]map[string]map[string]string) []string {
	module := grammarModuleOf(sources)
	var findings []string
	answered := map[grammarSite]bool{}
	for _, source := range sources {
		file, read := grammarCensusFile(source)
		if !read {
			continue
		}
		for _, site := range grammarSites(file, source.file, module) {
			if site.kind == bareInputGrammar || site.kind == originlessText {
				findings = append(findings, site.finding())
				continue
			}
			reason, listed := census[site.file][site.function][site.call]
			if !listed {
				findings = append(findings, site.finding())
				continue
			}
			if strings.TrimSpace(reason) == "" {
				findings = append(findings, grammarEntryWithoutReason(site.file, site.function, site.call))
			}
			answered[grammarSite{file: site.file, function: site.function, call: site.call}] = true
		}
	}
	for file, functions := range census {
		for function, calls := range functions {
			for call := range calls {
				if !answered[grammarSite{file: file, function: function, call: call}] {
					findings = append(findings, staleGrammarEntry(file, function, call))
				}
			}
		}
	}
	slices.Sort(findings)
	return slices.Compact(findings)
}

// grammarModule is what the census knows of the module before it reads a call: each package's name
// by its directory in packages/envoy; every type the census reads that holds a pmdoc.Text, by
// directory and name (grammarHoldsText); and every function and method the census reads whose
// results hold one, by name and directory. A call of such a helper chooses or hands on a text's
// origin as a constructor's does, its arguments - a block flag among them - in the constructor's
// place, so the call is a site as a constructor's is. The types and the helpers are read from the
// sources themselves, so a helper added tomorrow is a site at its first call.
type grammarModule struct {
	names     map[string]string
	carriers  map[string]map[string]bool
	functions map[string]map[string]bool
	methods   map[string]map[string]bool
}

// grammarModuleOf is the module sources make. A type holds a text where a field, an element or a
// result of it does, so the types are read again until a pass finds no new one. An unexported
// method is a site only where its package calls a method of its name, as no other package can call
// it.
func grammarModuleOf(sources []moduleSource) grammarModule {
	module := grammarModule{
		names: map[string]string{}, carriers: map[string]map[string]bool{},
		functions: map[string]map[string]bool{}, methods: map[string]map[string]bool{},
	}
	for _, source := range sources {
		if file, under := strings.CutPrefix(filepath.ToSlash(source.path), grammarSourcePrefix); under {
			module.names[path.Dir(file)] = source.file.Name.Name
		}
	}
	var scopes []grammarScope
	var files []*ast.File
	for _, source := range sources {
		if file, read := grammarCensusFile(source); read {
			scopes = append(scopes, grammarScopeOf(file, source.file, module))
			files = append(files, source.file)
		}
	}
	for found := true; found; {
		found = false
		for index, parsed := range files {
			for _, declared := range parsed.Decls {
				general, ok := declared.(*ast.GenDecl)
				if !ok || general.Tok != token.TYPE {
					continue
				}
				for _, spec := range general.Specs {
					named := spec.(*ast.TypeSpec)
					if !module.carriers[scopes[index].dir][named.Name.Name] && grammarHoldsText(named.Type, scopes[index]) {
						addGrammarName(module.carriers, scopes[index].dir, named.Name.Name)
						found = true
					}
				}
			}
		}
	}
	for index, parsed := range files {
		for _, declared := range parsed.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok || !grammarFieldsHoldText(function.Type.Results, scopes[index]) {
				continue
			}
			if function.Recv == nil {
				addGrammarName(module.functions, scopes[index].dir, function.Name.Name)
			} else {
				addGrammarName(module.methods, function.Name.Name, scopes[index].dir)
			}
		}
	}
	return module
}

// grammarHoldsText reports whether a value of typ, a type written in a file of scope, holds a
// pmdoc.Text: typ is pmdoc.Text, a type of the module that holds one, or a pointer, slice, array,
// map, channel, generic instance or struct that holds one, or a function that returns one. A
// function holds what it returns and not what it takes: a visit of a text carries none.
func grammarHoldsText(typ ast.Expr, scope grammarScope) bool {
	switch typ := typ.(type) {
	case *ast.Ident:
		return scope.module.carriers[scope.dir][typ.Name]
	case *ast.SelectorExpr:
		qualifier, ok := typ.X.(*ast.Ident)
		if !ok {
			return false
		}
		if scope.pmdoc != "" && qualifier.Name == scope.pmdoc {
			return typ.Sel.Name == "Text"
		}
		dir, imported := scope.imports[qualifier.Name]
		return imported && scope.module.carriers[dir][typ.Sel.Name]
	case *ast.StarExpr:
		return grammarHoldsText(typ.X, scope)
	case *ast.ParenExpr:
		return grammarHoldsText(typ.X, scope)
	case *ast.ArrayType:
		return grammarHoldsText(typ.Elt, scope)
	case *ast.Ellipsis:
		return grammarHoldsText(typ.Elt, scope)
	case *ast.MapType:
		return grammarHoldsText(typ.Key, scope) || grammarHoldsText(typ.Value, scope)
	case *ast.ChanType:
		return grammarHoldsText(typ.Value, scope)
	case *ast.IndexExpr:
		return grammarHoldsText(typ.X, scope) || grammarHoldsText(typ.Index, scope)
	case *ast.IndexListExpr:
		return grammarHoldsText(typ.X, scope) || slices.ContainsFunc(typ.Indices, func(index ast.Expr) bool {
			return grammarHoldsText(index, scope)
		})
	case *ast.StructType:
		return grammarFieldsHoldText(typ.Fields, scope)
	case *ast.FuncType:
		return grammarFieldsHoldText(typ.Results, scope)
	}
	return false
}

// grammarFieldsHoldText reports whether the type of any of fields holds a pmdoc.Text
// (grammarHoldsText).
func grammarFieldsHoldText(fields *ast.FieldList, scope grammarScope) bool {
	return fields != nil && slices.ContainsFunc(fields.List, func(field *ast.Field) bool {
		return grammarHoldsText(field.Type, scope)
	})
}

// addGrammarName adds inner to the set names holds under outer.
func addGrammarName(names map[string]map[string]bool, outer, inner string) {
	if names[outer] == nil {
		names[outer] = map[string]bool{}
	}
	names[outer][inner] = true
}

// grammarScope is what the census reads the calls of one file against: its package's directory,
// the name it gives package pmdoc (empty where it imports none), each package of the module it
// imports by the name it gives it, and the module's helpers.
type grammarScope struct {
	dir     string
	pmdoc   string
	imports map[string]string
	module  grammarModule
}

// grammarScopeOf is the scope of parsed, the file at file in packages/envoy.
func grammarScopeOf(file string, parsed *ast.File, module grammarModule) grammarScope {
	scope := grammarScope{dir: path.Dir(file), imports: map[string]string{}, module: module}
	for _, spec := range parsed.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		dir, inModule := strings.CutPrefix(imported, grammarModulePath+"/")
		if !inModule {
			continue
		}
		name := module.names[dir]
		switch {
		case spec.Name != nil:
			name = spec.Name.Name
		case name == "":
			name = path.Base(dir)
		}
		scope.imports[name] = dir
		if dir == grammarPmdocDir {
			scope.pmdoc = name
		}
	}
	return scope
}

// grammarSites is every call of parsed, the file at file in packages/envoy, that the census holds
// to an entry or refuses.
func grammarSites(file string, parsed *ast.File, module grammarModule) []grammarSite {
	scope := grammarScopeOf(file, parsed, module)
	var sites []grammarSite
	for _, declared := range parsed.Decls {
		function := grammarCensusFunction(declared)
		var stack []ast.Node
		ast.Inspect(declared, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if kind, call, found := grammarSiteAt(node, stack, scope); found {
				sites = append(sites, grammarSite{kind: kind, file: file, function: function, call: call})
			}
			stack = append(stack, node)
			return true
		})
	}
	return sites
}

// grammarSiteAt is the kind and the call of the site node is, in a file of scope, where stack holds
// node's ancestors.
func grammarSiteAt(node ast.Node, stack []ast.Node, scope grammarScope) (grammarKind, string, bool) {
	var parent ast.Node
	if len(stack) > 0 {
		parent = stack[len(stack)-1]
	}
	switch node := node.(type) {
	case *ast.SelectorExpr:
		name := node.Sel.Name
		if receiver, ok := node.X.(*ast.Ident); ok {
			if scope.pmdoc != "" && receiver.Name == scope.pmdoc {
				return grammarPmdocSite(node, parent, stack)
			}
			// A local name can shadow an imported package's, as a variable text does package text, so a
			// selector of an imported name that names none of that package's helpers is read on as a
			// method's.
			if dir, imported := scope.imports[receiver.Name]; imported && scope.module.functions[dir][name] {
				return originConstructor, grammarCall(grammarCallOf(node, stack)), true
			}
		}
		declaring := scope.module.methods[name]
		switch {
		case name == "RenderingRead":
			return renderingReadCall, grammarCall(grammarCallOf(node, stack)), true
		case scope.dir == grammarAPIDir && grammarAskReferences[name]:
			return blockAskReference, grammarCall(grammarCallOf(node, stack)), true
		case declaring[scope.dir] || token.IsExported(name) && len(declaring) > 0:
			return originConstructor, grammarCall(grammarCallOf(node, stack)), true
		}
	case *ast.Ident:
		if !scope.module.functions[scope.dir][node.Name] {
			return 0, "", false
		}
		switch parent := parent.(type) {
		case *ast.FuncDecl, *ast.Field:
			return 0, "", false
		case *ast.SelectorExpr:
			if parent.Sel == node {
				return 0, "", false
			}
		case *ast.KeyValueExpr:
			if parent.Key == node {
				return 0, "", false
			}
		}
		return originConstructor, grammarCall(grammarCallOf(node, stack)), true
	}
	return 0, "", false
}

// grammarPmdocSite is the kind and the call of the site node is, a selector of package pmdoc whose
// parent is parent and whose ancestors stack holds.
func grammarPmdocSite(node *ast.SelectorExpr, parent ast.Node, stack []ast.Node) (grammarKind, string, bool) {
	name := node.Sel.Name
	switch {
	case grammarOrigins[name]:
		return originConstructor, grammarCall(grammarCallOf(node, stack)), true
	case grammarRawChoices[name]:
		return rawGrammarChoice, grammarCall(grammarCallOf(node, stack)), true
	case name == "DisplayGrammarNow":
		return bareInputGrammar, grammarCall(grammarCallOf(node, stack)), true
	}
	switch parent := parent.(type) {
	case *ast.CompositeLit:
		if parent.Type == node && name == "RenderingRead" {
			return rawGrammarChoice, grammarCall(parent), true
		}
		if parent.Type == node && name == "Text" {
			return originlessText, grammarCall(parent), true
		}
	case *ast.ValueSpec:
		if parent.Type == node && name == "Text" {
			return originlessText, "var " + grammarCall(parent), true
		}
	}
	return 0, "", false
}

// grammarCallOf is the expression the census keys a reference found at node by: the call it is the
// function of, else the call it stands in as an argument within its own statement, as an origin
// handed to textOf is, and else the reference itself, as in `origin := pmdoc.InputText`.
func grammarCallOf(node ast.Node, stack []ast.Node) ast.Node {
	for index := len(stack) - 1; index >= 0; index-- {
		switch ancestor := stack[index].(type) {
		case *ast.CallExpr:
			return ancestor
		case ast.Stmt, ast.Decl, ast.Spec, *ast.FuncLit:
			return node
		}
	}
	return node
}

// grammarCall is node as go/printer writes it, on one line. The printer is given no positions, so
// it lays every list out on one line whatever lines the source took; only a function literal's body
// takes lines of its own, which are joined, so a key never holds a line break.
func grammarCall(node ast.Node) string {
	var printed strings.Builder
	if err := printer.Fprint(&printed, token.NewFileSet(), node); err != nil {
		return fmt.Sprintf("<a %T go/printer refused: %v>", node, err)
	}
	return strings.Join(strings.Fields(printed.String()), " ")
}

// grammarCensusFunction names declared for the census: Type.method for a method, the function's
// name for a function, and the names of a declaration of values, for a call outside every function.
func grammarCensusFunction(declared ast.Decl) string {
	switch declared := declared.(type) {
	case *ast.FuncDecl:
		if declared.Recv == nil || len(declared.Recv.List) == 0 {
			return declared.Name.Name
		}
		receiver := declared.Recv.List[0].Type
		if pointer, ok := receiver.(*ast.StarExpr); ok {
			receiver = pointer.X
		}
		switch generic := receiver.(type) {
		case *ast.IndexExpr:
			receiver = generic.X
		case *ast.IndexListExpr:
			receiver = generic.X
		}
		if named, ok := receiver.(*ast.Ident); ok {
			return named.Name + "." + declared.Name.Name
		}
		return declared.Name.Name
	case *ast.GenDecl:
		var names []string
		for _, spec := range declared.Specs {
			if values, ok := spec.(*ast.ValueSpec); ok {
				for _, name := range values.Names {
					names = append(names, name.Name)
				}
			}
		}
		return strings.Join(names, ", ")
	}
	return ""
}

// TestEveryTextOriginIsOnTheGrammarCensus holds every call that decides which grammar a text is read
// in to a reason (grammarCensus). The types make a text with no origin impossible outside pmdoc
// (pmdoc.Text); they cannot say that a site named the right origin, which is what an entry says and
// what a reviewer of a new entry weighs.
//
// It reads every non-test Go file of the envoy module outside the packages grammarCensusOutOfScope
// names, for four kinds of call (grammarKind): a constructor that names an origin, or a call of a
// function of the module that returns a pmdoc.Text or a value that holds one (grammarModule); a copy
// of a block ask's text (askCopy, chosenLabels); a text's rendering read; and a grammar chosen with
// no text's origin. Each is keyed by its file, the function it stands in and the call as go/printer
// writes it, never by a line or a comment, and a call no entry lists fails, as does an entry no call
// answers. Two shapes fail with no entry that can allow them: a bare pmdoc.DisplayGrammarNow, and a
// pmdoc.Text with no origin.
//
// It reads names, as the item-writer census does: a reason is prose that nothing compares with the
// code, so a green census says that every such call was named with a reason, not that the reason
// still holds.
//
// Its controls are subtests: each rewrites one function of a real source in memory, parses it again
// and requires the census to report the edit, so a control fails on the census and never on a parse.
func TestEveryTextOriginIsOnTheGrammarCensus(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	baseline := grammarCensusFindings(sources, grammarCensus)
	for _, finding := range baseline {
		t.Error(finding)
	}

	t.Run("an input-text origin around a block ask's row text fails", func(t *testing.T) {
		// The census keys a call by its function, so the edit changes every place the call stands in
		// flatInto; one left behind would answer the entry the control needs unanswered.
		findings := grammarCensusControl(t, sources, grammarCensus, grammarControlFile, grammarControlFunction, func(source string, _ int) string {
			return strings.ReplaceAll(source, "pmdoc.FlatText(text.text)", "pmdoc.InputText(text.text)")
		})
		requireNewGrammarFinding(t, baseline, findings, grammarSite{
			kind: originConstructor, file: grammarControlFile, function: grammarControlFunction, call: "pmdoc.InputText(text.text)",
		}.finding())
		requireNewGrammarFinding(t, baseline, findings, staleGrammarEntry(grammarControlFile, grammarControlFunction, "pmdoc.FlatText(text.text)"))
	})
	t.Run("a flipped block flag in a call of a helper that returns a text fails", func(t *testing.T) {
		const file, function = "internal/dispatch/api/ask_answer_parts.go", "answerPartRuns"
		findings := grammarCensusControl(t, sources, grammarCensus, file, function, func(source string, _ int) string {
			return strings.ReplaceAll(source, "labelRead(piece.Text, true, labels, piece.Label)", "labelRead(piece.Text, false, labels, piece.Label)")
		})
		requireNewGrammarFinding(t, baseline, findings, grammarSite{
			kind: originConstructor, file: file, function: function, call: "labelRead(piece.Text, false, labels, piece.Label)",
		}.finding())
		requireNewGrammarFinding(t, baseline, findings, staleGrammarEntry(file, function, "labelRead(piece.Text, true, labels, piece.Label)"))
	})
	t.Run("a flipped flag in a call of a helper that returns a type holding a text fails", func(t *testing.T) {
		const file, function = "internal/dispatch/api/display_trees.go", "graphExcerptSource"
		findings := grammarCensusControl(t, sources, grammarCensus, file, function, func(source string, _ int) string {
			return strings.ReplaceAll(source, "graphTextSource(footnotes, excerpt.Text, document, node.FlatText, excerpt.TextMath)",
				"graphTextSource(footnotes, excerpt.Text, document, false, excerpt.TextMath)")
		})
		requireNewGrammarFinding(t, baseline, findings, grammarSite{
			kind: originConstructor, file: file, function: function, call: "graphTextSource(footnotes, excerpt.Text, document, false, excerpt.TextMath)",
		}.finding())
		requireNewGrammarFinding(t, baseline, findings, staleGrammarEntry(file, function, "graphTextSource(footnotes, excerpt.Text, document, node.FlatText, excerpt.TextMath)"))
	})
	t.Run("a reintroduced bare DisplayGrammarNow fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "_ = pmdoc.DisplayGrammarNow()", bareInputGrammar, "pmdoc.DisplayGrammarNow()")
	})
	t.Run("a pmdoc.Text literal fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "_ = pmdoc.Text{}", originlessText, "pmdoc.Text{}")
	})
	t.Run("a var of type pmdoc.Text fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "var t pmdoc.Text\n\t_ = t", originlessText, "var t pmdoc.Text")
	})
}

// grammarControlFile and grammarControlFunction are the function the origin and refusal controls
// rewrite: the one that registers a block ask's row text as the flat text it is.
const (
	grammarControlFile     = "internal/dispatch/api/block_asks.go"
	grammarControlFunction = "displayTreeReader.flatInto"
)

// grammarCensusControl is the census's findings against census over sources with function, as file
// holds it on disk, rewritten by edit, which takes the function's source and the offset just past
// its body's opening brace. A control whose edit changes nothing, or whose edited file does not
// parse, fails here rather than on the census.
func grammarCensusControl(t *testing.T, sources []moduleSource, census map[string]map[string]map[string]string, file, function string, edit func(source string, body int) string) []string {
	t.Helper()
	edited := slices.Clone(sources)
	for index, source := range edited {
		if filepath.ToSlash(source.path) != grammarSourcePrefix+file {
			continue
		}
		text, err := os.ReadFile(source.path)
		if err != nil {
			t.Fatalf("read %s for the control: %v", file, err)
		}
		for _, declared := range source.file.Decls {
			declaration, ok := declared.(*ast.FuncDecl)
			if !ok || declaration.Body == nil || grammarCensusFunction(declaration) != function {
				continue
			}
			from := source.positions.Position(declaration.Pos()).Offset
			to := source.positions.Position(declaration.End()).Offset
			body := source.positions.Position(declaration.Body.Lbrace).Offset + 1 - from
			was := string(text[from:to])
			now := edit(was, body)
			if now == was {
				t.Fatalf("the control's edit changes nothing in %s (%s): point it at a call the function holds", function, file)
			}
			positions := token.NewFileSet()
			parsed, err := parser.ParseFile(positions, source.path, string(text[:from])+now+string(text[to:]), 0)
			if err != nil {
				t.Fatalf("the control's edit of %s (%s) does not parse, so the census never reads it: %v", function, file, err)
			}
			edited[index] = moduleSource{path: source.path, file: parsed, positions: positions}
			return grammarCensusFindings(edited, census)
		}
		break
	}
	t.Fatalf("%s holds no function %s: point the control at the function that holds its call", file, function)
	return nil
}

// requireRefusedGrammarSite requires that statement, opening grammarControlFunction's body, is
// refused as the site of kind its call is, though the census it is checked against lists that call
// there: no entry can allow a refused call.
func requireRefusedGrammarSite(t *testing.T, sources []moduleSource, baseline []string, statement string, kind grammarKind, call string) {
	t.Helper()
	site := grammarSite{kind: kind, file: grammarControlFile, function: grammarControlFunction, call: call}
	findings := grammarCensusControl(t, sources, grammarCensusListing(grammarCensus, site), grammarControlFile, grammarControlFunction, func(source string, body int) string {
		return source[:body] + "\n\t" + statement + source[body:]
	})
	requireNewGrammarFinding(t, baseline, findings, site.finding())
}

// grammarCensusListing is census with site's call listed in its file and function, as an author who
// tried to allow a refused call would list it.
func grammarCensusListing(census map[string]map[string]map[string]string, site grammarSite) map[string]map[string]map[string]string {
	listed := maps.Clone(census)
	functions := maps.Clone(listed[site.file])
	if functions == nil {
		functions = map[string]map[string]string{}
	}
	calls := maps.Clone(functions[site.function])
	if calls == nil {
		calls = map[string]string{}
	}
	calls[site.call] = "listed by a control, to show that no entry allows a refused call"
	functions[site.function] = calls
	listed[site.file] = functions
	return listed
}

// requireNewGrammarFinding requires findings, the census over a control's edit, to hold want, and
// baseline, the census over the unedited sources, not to: a finding the sources already gave would
// prove nothing about the edit.
func requireNewGrammarFinding(t *testing.T, baseline, findings []string, want string) {
	t.Helper()
	if slices.Contains(baseline, want) {
		t.Fatalf("the census reports this before the control's edit, so the control proves nothing:\n%s", want)
	}
	if !slices.Contains(findings, want) {
		t.Errorf("the control's edit did not make the census report:\n%s\nIt reported:\n\t%s", want, strings.Join(findings, "\n\t"))
	}
}

// grammarRequestRule is the architect's rule for a text the server writes some of and a request can
// write too.
const grammarRequestRule = "InputText is the origin wherever a request can write the text, even where the " +
	"server writes some of it; ServerText is only for text no request can write (the architect's rule)"

// grammarConstraintText is why each text of a constraint a constraint route reads is request input.
const grammarConstraintText = "A constraint's text is what writeConstraint took from the request, its line " +
	"endings read in the input grammar there."

// grammarTypedBlockTexts and grammarVersionTexts are why a call of typedBlockMarkdown or
// versionAtTheCut, each of which returns a map of texts, is in the grammar its texts are.
const (
	grammarTypedBlockTexts = "Its texts are each typed block's slice of the document's rendering, made as " +
		"RenderedText in the grammar of the render the read answers (typedBlockMarkdown); the flag it is called " +
		"with says whether the texts are read at all, not their origin."
	grammarVersionTexts = "Its texts are the block index's text of each block of the version at the cut, made as " +
		"StoredText under that block's stamp (versionAtTheCut); the flag it is called with says whether the texts " +
		"are read at all, not their origin."
)

// grammarFootnoteSources is why a call of a helper that answers the sources of documents' blocks'
// trees by their footnotes - calledFootnotes, footnotesCalledIn and the reads built on them - is in
// the grammar its texts are.
const grammarFootnoteSources = "Its sources carry the footnote labels each text calls that its document defines " +
	"outside it, and no text (footnotesCalledIn): whoever registers a text sets the text and its origin on the " +
	"source first (graphTextSource, decisionEntries, blockTrees)."

// grammarCensus is the grammar census: by file in packages/envoy, function (Type.method, or the
// function a function literal stands in) and call as go/printer writes it (grammarCall), why the text
// that call reads is in the grammar it names. TestEveryTextOriginIsOnTheGrammarCensus fails on a call
// it does not list and on an entry no call answers; whoever adds an entry writes its reason as the
// entries beside it are written: what the text is, and why that is its origin's grammar.
var grammarCensus = map[string]map[string]map[string]string{
	"dispatchblocks/dispatchblocks.go": {
		"Read": {
			"pmdoc.DisplayRenderingGrammar(pmdoc.StampReadsMath(stamp))": "A parse, not a registration: a caller " +
				"outside the module reads a stored version's typed blocks as the version route draws that version, in " +
				"the grammar its stamp names; no display reader registers the text.",
		},
	},
	"internal/dispatch/api/answers.go": {
		"server.readMyAnswers": {
			"pmdoc.InputText(row.Question)": "A non-block ask's question on My answers is what its asking request sent " +
				"(openAsk, rewordAsk); a block ask's question draws from its block (blockAskFields) instead.",
			"reader.textOf(&row.Answer.TextTree, row.Answer.Text, pmdoc.InputText)": "The answer's own text is the " +
				"answerer's words, request input, for a block ask as for any ask; its chosen labels read apart.",
			"pmdoc.InputText(row.Reply.Body)": "The reply is a comment, whose body its route took from the request as sent.",
		},
	},
	"internal/dispatch/api/architecture_tree.go": {
		"server.getArchitectureTree": {
			"pmdoc.ServerText(component.Prose)": "A component's prose is what a project's architecture notes declare, " +
				"imported as written (notes.Parse): no request writes it, it has no stamp and no renderer wrote it.",
			"pmdoc.InputText(row.Reason)": "An issue's not-architectural reason is the text its writer typed for " +
				"components mode none, request input.",
		},
	},
	"internal/dispatch/api/artifacts.go": {
		"server.getArtifactText": {
			"pmdoc.RenderedText(answer.Markdown, answer.math)": "The document's text as the document service answers it " +
				"(docs.AskedText) is renderer output, in the grammar of the render that wrote it (AskedText.Math).",
		},
		"server.serveArtifactVersion": {
			"pmdoc.RenderedText(markdown, math)": "A stored version's markdown, read in the grammar its stamp names; with " +
				"blocks, this build's own render of the version, whose stamp the answer rebuilds from that render " +
				"(docs.VersionBlocks), so the text reads in the new render's grammar (the architect's ruling).",
		},
	},
	"internal/dispatch/api/ask_answer_parts.go": {
		"displayTreeReader.resolveAnswerParts": {
			"answerPartRuns(pieces, sources[chosenKey(read.askID, answer)])": "A copy the ask's current answer splits " +
				"draws piece by piece, each piece's origin chosen in answerPartRuns from the answer the ask holds now " +
				"and the label renderings it stored: the answerer's words as request input, a label from its " +
				"rendering or as flat text.",
			"pmdoc.FlatText(read.text)": "A copy the ask's current answer cannot split - a pin or an excerpt of an earlier " +
				"answer's part, a part of an answer since replaced, any copy a reader with no sources reads, and every " +
				"copy whose answers or label renderings could not be read - reads whole, as a cut, as the flat text its " +
				"labels are copies of, the answerer's words included, since no piece of it can be told apart (the " +
				"architect's ruling).",
		},
		"answerPartRun.parse": {
			`pmdoc.InputText("")`: "A comparison, not a text: a run read in the input grammar - the answerer's words, or a " +
				"whole part on the ordinary build - is parsed as Parse reads a request's text.",
			"run.text.RenderingRead()": "A parse, not a registration: a reply's quote is matched in a run that does not " +
				"read in the input grammar as its own reading reads it back, the reading the run was drawn in.",
		},
		"answerPartRuns": {
			"labelRead(piece.Text, true, labels, piece.Label)": "A whole chosen label in an answer part draws as the " +
				"answer's chosen label draws on the ask card: from the rendering its answer stored, in the grammar " +
				"that snapshot records, else as the flat text of the option it is a copy of; block is true, since only " +
				"a block ask has an answer part to copy (the architect's ruling).",
			"pmdoc.InputText(piece.Text)": "The answerer's own words in an answer part are what the answering request " +
				"sent, request input (the architect's ruling). A run takes its first piece's origin and joins only the " +
				"pieces that read in that one grammar.",
			"pmdoc.FlatText(piece.Text)": "A chosen label the copy's cut stops inside reads as the flat text of the option " +
				"label it is a head of, since no rendering draws a head of a label; a whole label reads as labelRead says. " +
				"A run takes its first piece's origin and joins only the pieces that read in that one grammar.",
		},
		"answerPartDocument": {
			"answerPartRuns(pieces, labels)": "A reply's quote in an answer part the ask's current answer splits is " +
				"matched in its runs, each piece's origin chosen in answerPartRuns as a read draws it.",
			"pmdoc.FlatText(text)": "A reply's quote in an answer part the ask's current answer cannot split, or whose " +
				"answer or label renderings could not be read (logged), is matched in the part parsed whole as its flat " +
				"text, the answerer's words included, as resolveAnswerParts draws it (the architect's ruling).",
			"flat.RenderingRead()": "A parse, not a registration: the quote is matched in the part parsed as its flat text " +
				"reads back.",
		},
	},
	"internal/dispatch/api/ask_edit_reads.go": {
		"askEditReads": {
			"editPreviousText(text, edit.Sources, edit.InBlock)": "An edit's previous question or option draws from the " +
				"source its edit kept, in that render's grammar, else as unstamped text, flat where the edit event " +
				"names a block (model.AskEdit.InBlock): a block ask's previous text is its row's flat text, and any " +
				"other ask's is what the edited request had sent.",
		},
		"editPreviousText": {
			"pmdoc.RenderedText(source.Markdown, source.Math)": "A kept source is the document's Markdown at the edit, " +
				"renderer-written, in the grammar of the render that wrote it (model.AskTextSource.Math).",
			"unstampedText(text.Text, block)": "With no kept source, a block ask's previous text is its row's flat text and " +
				"any other ask's is what the edited request had sent; block-ness is the edit event's own block_id.",
		},
	},
	"internal/dispatch/api/ask_transitions.go": {
		"answerLineFeeds": {
			"pmdoc.InputText(*text)": "An answer's text is the answerer's own words, request input, for every kind of " +
				"ask; its line endings are read in the grammar its readers read it in.",
		},
	},
	"internal/dispatch/api/block_asks.go": {
		"displayTreeReader.readDocumentAsks": {
			"r.sources.versionAtTheCut(ctx, artifactID, false)": grammarVersionTexts,
		},
		"displayTreeReader.nativeInto": {
			"pmdoc.RenderedText(native.Markdown, native.Read.Math)": "Where a block ask's text holds a formula in its " +
				"document and matches the row, it draws from the document's Markdown, renderer-written, in the grammar " +
				"that render wrote (docs.AskTextRendering.Read).",
		},
		"displayTreeReader.flatInto": {
			"pmdoc.FlatText(text.text)": "A block ask's question, option label and option description from its row, and " +
				"every copy of them that draws flat: the row holds the document block's flat text, its escapes gone, which " +
				"reads in the base grammar on every build. With hidden task-form comments it is read as the cut it is.",
		},
		"displayTreeReader.resolveAskQuestions": {
			"unstampedText(read.text, read.block)": "A copy of a question whose ask the query finds no block for: an API " +
				"ask's question, which its asking request sent, or the flat question of an ask its caller already read " +
				"as a block ask.",
		},
		"displayTreeReader.flatHeadInto": {
			"pmdoc.FlatText(text.text)": "A head of a block ask's question, or a copy of it no document draws, is a cut of " +
				"the row's flat question, read in the base grammar as a cut; no rendering of the document draws a head " +
				"of the question.",
		},
	},
	"internal/dispatch/api/block_footnotes.go": {
		"calledFootnotes": {
			"footnotesCalledIn(parse, wanted, read.ReadsMath())": grammarFootnoteSources,
		},
		"server.documentMarkdownAt": {
			"pmdoc.RenderingRead{Rendered: true, Math: math}": "A parse, not a registration: the document's live markdown " +
				"is parsed to find the footnote definitions its blocks call, in the grammar of the render the document " +
				"service answered it in.",
			"pmdoc.RenderingRead{}": "Returned only beside an error - a failed version read, a missing version, a version " +
				"with no Markdown - which every caller acts on before it reads anything; no text is read with it.",
			"pmdoc.RenderingRead{Rendered: true, Math: pmdoc.StampReadsMath(row.stamp)}": "A parse, not a registration: a " +
				"stored version's markdown is parsed to find the footnote definitions its blocks call, in the grammar " +
				"that version's stamp names.",
		},
	},
	"internal/dispatch/api/broadcasts.go": {
		"broadcast.attachTrees": {
			"pmdoc.InputText(b.Body)": "A broadcast's body is request input: sendBroadcast stores it as sent.",
		},
		"server.sendBroadcast": {
			"pmdoc.InputText(body)": "A broadcast's body is request input, which every reader of the stored body reads in " +
				"the input grammar, so its line endings are read in that grammar.",
		},
	},
	"internal/dispatch/api/chosen_label_sources.go": {
		"displayTreeReader.resolveLabelSources": {
			"labelRead(label, read.block, labels, index)": "Each chosen label of an answer draws from the rendering its " +
				"answer stored, else as its own text: a block ask's label as a copy of an option's flat text, any " +
				"other ask's as request input; read.block is whether its ask is a block ask, as the label's reader " +
				"registered it (chosenLabels).",
		},
		"labelRead": {
			"unstampedText(label, block)": "A chosen label whose answer stored no rendering: a block ask's label is a copy " +
				"of an option's flat text, and any other ask's label is an option its asking request sent.",
			"pmdoc.RenderedText(labels[index].Markdown, *labels[index].Math)": "A stored label rendering is " +
				"renderer-written at the answer, read in the grammar its snapshot records; one that does not match its " +
				"answer's slots is replaced by the labels' own text (storedLabels).",
		},
	},
	"internal/dispatch/api/comment_actions.go": {
		"server.editCommentAs": {
			"pmdoc.InputText(input.Body)": "An edited comment's body is request input, which every reader of the stored " +
				"comment reads in the input grammar.",
		},
	},
	"internal/dispatch/api/comment_create.go": {
		"server.writeComment": {
			"pmdoc.InputText(input.Body)": "A new comment's body is request input, read in the grammar its readers read " +
				"it in.",
			"pmdoc.InputText(input.Suggestion.ReplaceWith)": "A suggestion's replacement is request input; it is read again " +
				"in its document's grammar when it is accepted.",
		},
		"server.queueIssueComment": {
			"pmdoc.InputText(body)": "A comment the server posts - the parent status rule's fixed words, the merge bot's " +
				"departure note - is stored and read as a comment: " + grammarRequestRule + ".",
		},
	},
	"internal/dispatch/api/comment_delivery.go": {
		"server.answerCommentDelivery": {
			"pmdoc.InputText(*input.Body)": "A session's reply body is its request input, stored as a comment, which its " +
				"readers read in the input grammar.",
		},
	},
	"internal/dispatch/api/constraint_routes.go": {
		"constraintRead.texts": {
			"visitTreeTextOf(visit, &constraint.StandardTree, constraint.Standard, pmdoc.InputText)":       grammarConstraintText,
			"visitTreeTextOf(visit, &constraint.ReferenceTree, constraint.Reference, pmdoc.InputText)":     grammarConstraintText,
			"visitTreeTextOf(visit, &constraint.MeasurementTree, constraint.Measurement, pmdoc.InputText)": grammarConstraintText,
			"visitTreeTextOf(visit, &constraint.ValueTree, constraint.Value, pmdoc.InputText)":             grammarConstraintText,
			"visitTreeTextOf(visit, &constraint.TakenWhereTree, constraint.TakenWhere, pmdoc.InputText)":   grammarConstraintText,
		},
	},
	"internal/dispatch/api/coverage.go": {
		"server.typedBlocksIn": {
			"s.typedBlockMarkdown(ctx, artifactID, blockType, trees)": grammarTypedBlockTexts,
		},
		"visitTypedBlocks": {
			"whole.RenderingRead()": "A parse, not a registration: the read cuts a typed block's content out of the text " +
				"the block index holds for it (blockTextContent), and the content keeps that text's grammar.",
			"pmdoc.RenderedText(blockTextContent(whole.Markdown(), true, fencePrefix(whole.Markdown()), read), read.Math)": "A " +
				"typed block's content cut from its slice of the document's rendering, in the grammar of the render that " +
				"wrote it.",
			"pmdoc.RenderedText(blockContent(node))": "A typed block with no stored text answers its own content rendered " +
				"alone, renderer-written, in the grammar that render wrote.",
		},
		"server.typedBlockMarkdown": {
			"pmdoc.RenderedText(sliceMarkdown(markdown, block.From, block.To), math)": "Each typed block's slice of the " +
				"document's live markdown from the same read is renderer output, in the grammar of the render that read " +
				"answers (docs.Service.TextWithBlocks).",
		},
	},
	"internal/dispatch/api/decision_entries.go": {
		"server.entryFootnotes": {
			"calledFootnotes(ctx, s, keys, texts, 0, &budget)": grammarFootnoteSources,
		},
		"server.decisionEntries": {
			"s.entryFootnotes(ctx, entries, reader)": grammarFootnoteSources,
			"reader.askCopy(pmdoc.DisplayLatest, askRef{ask: entry.Node.ID, part: askQuestionPart, block: true}, text, fieldText(field, text).assign)": "A " +
				"person decision's text on a block ask, and its old decisions copy, is a copy of the block ask's flat " +
				"question, so it draws as every copy of the question does.",
			"pmdoc.InputText(text)": "A person decision on an API ask: its text is that ask's question, request input.",
			"pmdoc.RenderedText(text, math)": "An agent decision's words are its block rendered alone (decisionread's " +
				"ownWords), in the grammar that render wrote (TextMath).",
			"reader.textOf(&entry.AnswerTree, entry.Answer, pmdoc.InputText)": "A decision entry's answer is the text the " +
				"ask's node records as its answer, the answerer's own words, request input.",
		},
	},
	"internal/dispatch/api/definitions.go": {
		"server.definedText": {
			"pmdoc.UnstampedRead(where.subject.Text.Kind == reviewer.KindDecisionBlock)": "A parse, not a registration: " +
				"Define draws a part's plain text only to match a selection in it. A decision block's options and kept " +
				"wording are its row's flat text, and an API ask's parts are what its request sent.",
			"pmdoc.DisplayRenderingGrammar(where.blockMath)": "A parse, not a registration: a decision block's question at " +
				"the page's version is the block's render, read in that render's grammar only to match a selection in " +
				"its plain text.",
		},
	},
	"internal/dispatch/api/display_trees.go": {
		"graphNodeRead.shapeTexts": {
			"graphTextSource(footnotes.pin, withoutPrefix(pin.Text, prefixes.pin), document, n.FlatText, pin.TextMath)": "A " +
				"graph node's pin: a document's block is cut from a stored version, read in the grammar of the version " +
				"its bytes were cut from (TextMath); any other pin is unstamped, flat where the node is a copy of a " +
				"block ask's flat text (FlatText), and else request input.",
			"graphTextSource(footnotes.node, withoutPrefix(n.GraphNode.Text, prefixes.node), document, n.FlatText, n.GraphNode.TextMath)": "A " +
				"graph node's own text: a document's block by the grammar of the version its bytes were cut from " +
				"(TextMath); any other text is unstamped, flat where the node is a copy of a block ask's flat text " +
				"(FlatText), and else request input.",
		},
		"registerGraphExcerpt": {
			"graphExcerptSource(node, excerpt, footnotes)": "An edge's or a proposed node's excerpt: cut from a stored " +
				"version for a document's block, flat for a copy of a block ask's flat text, and request input " +
				"otherwise (graphExcerptSource).",
		},
		"graphExcerptSource": {
			"graphTextSource(footnotes, excerpt.Text, document, node.FlatText, excerpt.TextMath)": "An excerpt's source: " +
				"a document's block (graphDocumentBlock) read in the grammar of the version the excerpt was cut from " +
				"(TextMath), and else unstamped, flat where the node says its text is a block ask's flat text " +
				"(model.GraphNode.FlatText), request input otherwise.",
		},
		"shapedAsk.shape": {
			"pmdoc.InputText(text.Text)": "A non-block ask's question and options are what openAsk or rewordAsk took, and " +
				"any ask's answer text and resolution reason are what the answerer or resolver sent; a block ask's " +
				"question and options draw from its block (treeField). An approval request's question holds the " +
				"server's prefix of document names, and " + grammarRequestRule + ".",
		},
		"askAnswerReads": {
			"reader.textOf(&reads[index].TextTree, answers[index].Text, pmdoc.InputText)": "Each answer of a thread's ask, " +
				"its own text, is the answerer's words, request input; its chosen labels read apart.",
		},
		"newReplyBlockRead": {
			"reader.askCopy(mode, askRef{ask: block.QuestionOf, part: askQuestionPart, block: true, head: true}, excerpt, fieldText(&read.TextTree, excerpt).assign)": "A " +
				"reply's stored excerpt of a block ask's question part is a head of the row's flat question " +
				"(refs.BlockExcerpt): flat as a cut, or as the question draws where the excerpt is the whole question.",
			"reader.askCopy(mode, askRef{ask: block.AnswerOf, part: askAnswerPart}, excerpt, fieldText(&read.TextTree, excerpt).assign)": "A " +
				"reply's stored excerpt of a block ask's answer part joins chosen labels with the answerer's own words, so " +
				"it draws piece by piece.",
			"unstampedText(excerpt, block.FlatText)": "A reply's excerpt of any other block: an option part of a block ask " +
				"is a copy of its row's flat text, and an API ask's part and a block of a comment's or a message's body " +
				"are request input.",
		},
		"shapedComment.shape": {
			"pmdoc.InputText(c.Comment.Body)": "A comment's body is what the comment routes took from the request; for a " +
				"comment the server posts, " + grammarRequestRule + ".",
		},
		"shapedMessage.shape": {
			"pmdoc.InputText(m.Message.Body)": "A message's body is request input: validateCreateMessage, editMessageAs " +
				"and answerMessageDelivery take it as sent.",
		},
		"artifactReviewReads": {
			"reader.textOf(&reads[index].ReasonTree, reviews[index].Reason, pmdoc.InputText)": "A review's reason is " +
				"request input: the review route stores it as sent (reviewReasonOf).",
		},
		"artifactRead.shape": {
			"reader.textOf(&a.Approval.ReasonTree, approval.Reason, pmdoc.InputText)": "A document's approval reason is " +
				"the latest review's reason, request input.",
		},
		"newArtifactApprovalRead": {
			"reader.textOf(&read.ReasonTree, approval.Reason, pmdoc.InputText)": "The approval reason in the approving " +
				"write's own answer is the reason that request sent.",
		},
		"registerGraphText": {
			"reader.askCopy(mode, askRef{ask: node.QuestionOf, part: askQuestionPart, block: true, head: true}, text, into)": "A " +
				"head of a block ask's question - an edge's excerpt of the ask or of its question part, a references " +
				"row's name - is a head of the row's flat question: flat as a cut, unless it is the whole question, " +
				"which draws as every copy of the question does.",
			"reader.askCopy(mode, askRef{ask: node.QuestionOf, part: askQuestionPart, block: true}, text, into)": "A block " +
				"ask's question part as a graph node's text or pin is a copy of the row's flat question, so it draws as " +
				"every copy of the question does.",
			"reader.askCopy(mode, askRef{ask: node.AnswerOf, part: askAnswerPart}, text, into)": "A block ask's answer " +
				"part as a graph node's text or pin, an edge's excerpt or a references name draws piece by piece: each " +
				"label from its stored rendering or flat, the answerer's words as request input.",
		},
		"graphTextSource": {
			"unstampedText(text, flat)": "Every graph text that is no document's block is unstamped: an option part of a " +
				"block ask is its row's flat text, and a comment's or a message's block, an API ask's part, an item's " +
				"head and a run's words are request input.",
			"pmdoc.RenderedText(text, math)": "A document's block is cut from a stored version, in the grammar its " +
				"version's stamp names, and a decision block's own words are in the grammar of the render that wrote " +
				"them (TextMath).",
		},
		"graphEdgeReads": {
			"graphExcerptSource(edge.Node, *edge.Excerpt, excerpts[index])": "An edge's excerpt that holds task-form " +
				"comments the check found is read with the source every excerpt is (graphExcerptSource), with those " +
				"comments left out.",
			"reader.askCopy(mode, askRef{ask: edge.Node.QuestionOf, part: askQuestionPart, block: true, head: true, hidden: left}, edge.Excerpt.Text, into)": "An " +
				"edge's excerpt of a block ask or of its question part that holds task-form comments is a head of the " +
				"row's flat question; it draws as every head does, the comments left out where it draws flat, the " +
				"grammar the check found them in.",
			"reader.askCopy(mode, askRef{ask: edge.Node.AnswerOf, part: askAnswerPart, hidden: left}, edge.Excerpt.Text, into)": "An " +
				"edge's excerpt of a block ask's answer part that holds task-form comments draws piece by piece, the " +
				"comments left out of the stretch that holds them, read in that stretch's own grammar.",
		},
		"registerReferenceName": {
			"unstampedText(row.Name, row.Node.FlatText)": "refs.Closure names no document block, so every references name " +
				"is unstamped: a copy of a block ask's flat text where the node says so, and else an issue's title, a " +
				"document's name or an item's head, request input; a block ask's own name draws as its question's head.",
		},
		"registerHandoffText": {
			"pmdoc.InputText(text)": "Each string of a handoff's body is the text its sending agent wrote, request input.",
		},
		"newAskAnswerWithTree": {
			"reader.textOf(&read.TextTree, answer.Text, pmdoc.InputText)": "The answer an ask read or a search hit's ask " +
				"carries, its own text, is the answerer's words, request input.",
		},
		"registerChosenLabels": {
			"reader.chosenLabels(reader.mode, askID, block, readsMath, answer.AskAnswer, func(index int, tree json.RawMessage) { answer.SelectedTrees[index] = displaymodel.DisplayTree(tree) })": "An " +
				"answer's chosen labels draw from the rendering the answer stored, or as their own text: a block ask's as " +
				"a copy of an option's flat text, any other ask's as request input (labelRead).",
		},
	},
	"internal/dispatch/api/document_as_of.go": {
		"server.artifactTextAtTheCut": {
			"s.versionAtTheCut(ctx, artifactID, blocks)": grammarVersionTexts,
		},
		"server.artifactBlocksAtTheCut": {
			"s.versionAtTheCut(ctx, artifactID, true)": grammarVersionTexts,
		},
		"server.versionAtTheCut": {
			"pmdoc.StoredText(text, stamp)": "The block index's text of a block of the version at the cut is a slice of " +
				"that version's rendering, read by its stamp.",
		},
		"blocksAtTheCut": {
			"text.RenderingRead()": "A comparison, not a registration: a recorded block's text is matched to the version's " +
				"untyped blocks by its text and the grammar it reads in.",
		},
	},
	"internal/dispatch/api/event_trees.go": {
		"attachEventTrees": {
			"reader.askCopy(pmdoc.DisplayLatest, askRef{ask: askID, part: askQuestionPart}, text, assign(path))": "A " +
				"reply event's ask_question that names its ask is a copy of that ask's question: a block ask's draws as " +
				"every copy of its question does and any other ask's is request input; the payload does not say which.",
			`reader.chosenLabels(pmdoc.DisplayLatest, askID, block, nil, answer, func(index int, tree json.RawMessage) { if paths[index] != "" { assign(paths[index])(tree) } })`: "An " +
				"ask event's chosen labels draw as an ask read's do, from the rendering their answer stored or as their " +
				"own text; the event carries no read of its document's stamp.",
		},
		"eventPayloadTexts": {
			"pmdoc.InputText(body)": "A comment's, a suggestion's or a message's body in its event is the post's body as " +
				"its route took it from the request.",
			"pmdoc.InputText(askQuestion)": "A comment event's ask_question with no ask_id names no ask whose block could " +
				"be read, so it is read as the request input an API ask's question is.",
		},
		"askEventPayloadTexts": {
			"editPreviousText(text, payload.PreviousSources, block)": "An ask.edited event's previous question and " +
				"options draw from the payload's kept sources, else as unstamped text, flat where the payload names a " +
				"block (askEventTexts.InBlock): a block ask's previous text is its row's flat text, and any other " +
				"ask's is what the edited request had sent.",
			"pmdoc.InputText(payload.Body)": "No ask payload carries a body today; one that gains one carries a request's " +
				"body, under the key every other event's body answers.",
			"pmdoc.InputText(text.Text)": "A non-block ask's question and options are what its asking request sent, and " +
				"every ask's answer text and resolution reason are what the answerer or resolver sent; a block ask's " +
				"question and options go to sink.blockAsk.",
			"pmdoc.InputText(*previous.Text)": "The superseded answer's text is an earlier answer's own words, request input.",
		},
	},
	"internal/dispatch/api/going.go": {
		"goingRequest.texts": {
			"pmdoc.InputText(request.Words)": "A command-bar run's words are what the person typed, request input.",
		},
	},
	"internal/dispatch/api/graph_excerpt_comments.go": {
		"server.graphExcerptsHidden": {
			"graphExcerptSource(edge.Node, *edge.Excerpt, blockTreeSource{})": "An edge's excerpt is checked for " +
				"task-form comments in the source its drawing reads it with (graphExcerptSource), so the comments " +
				"found are the ones that drawing leaves out; the empty source carries no labels.",
		},
	},
	"internal/dispatch/api/id_prefix.go": {
		"writeAmbiguousID": {
			"unstampedText(candidate.FirstLine, candidate.FirstLineFlat)": "An ambiguous id's candidate first line: a block " +
				"ask's question is flat text (refs.Candidate.FirstLineFlat), and another ask's question and a comment's " +
				"or a message's body are request input.",
			"pmdoc.RenderedText(candidate.FirstLine, candidate.FirstLineMath)": "A document block's first line is cut from " +
				"its stored version, in the grammar that version's stamp names (FirstLineMath).",
		},
	},
	"internal/dispatch/api/issue_queries.go": {
		"server.readIssue": {
			"reader.textOf(&read.ComponentsReasonTree, read.Issue.Components.Reason, pmdoc.InputText)": "The reason an " +
				"issue touches no component is the text its writer typed for components mode none, request input.",
		},
	},
	"internal/dispatch/api/lens_read.go": {
		"riskTexts.texts": {
			"pmdoc.InputText(risk.Heading)": "A risk's heading is request input from writeRisk; for a converted " +
				"premortem's, written into the input grammar before it is stored, " + grammarRequestRule + ".",
			"pmdoc.InputText(risk.EarlyWarning)": "A risk's early warning is request input from writeRisk; for a converted " +
				"premortem's, written into the input grammar before it is stored, " + grammarRequestRule + ".",
			"pmdoc.InputText(risk.Prevention)": "A risk's prevention is request input from writeRisk; for a converted " +
				"premortem's, written into the input grammar before it is stored, " + grammarRequestRule + ".",
		},
		"lensRead.shape": {
			"reader.textOf(&lens.VerdictTree, lens.Verdict, pmdoc.InputText)": "A lens's verdict is request input from " +
				"invokeLensFrom; for a converted premortem's, " + grammarRequestRule + ".",
			"pmdoc.InputText(lens.Kind.Words)": "A lens kind's words come from the catalogue's migrations and " +
				"lens-kind-add: " + grammarRequestRule + ".",
			"pmdoc.InputText(lens.Findings[index].Text)": "Each finding's text is request input from invokeLensFrom and " +
				"addLensFinding.",
		},
	},
	"internal/dispatch/api/line_feeds.go": {
		"displayLineFeedsIn": {
			"pmdoc.InputText(*text)": "Every text its callers write is request input, which every reader reads in the " +
				"input grammar; reading its line endings in that grammar stores the formulas that read finds.",
		},
	},
	"internal/dispatch/api/message_corrections.go": {
		"server.editMessageAs": {
			"pmdoc.InputText(input.Body)": "An edited message's body is request input, which every reader of the stored " +
				"message reads in the input grammar.",
		},
	},
	"internal/dispatch/api/message_delivery.go": {
		"server.answerMessageDelivery": {
			"pmdoc.InputText(*input.Body)": "A session's reply body is its request input, stored as a message, which its " +
				"readers read in the input grammar.",
		},
	},
	"internal/dispatch/api/messages.go": {
		"validateCreateMessage": {
			"pmdoc.InputText(input.Body)": "A new message's body is request input, which every reader of the stored " +
				"message reads in the input grammar.",
		},
	},
	"internal/dispatch/api/node_state.go": {
		"server.listIssueProposed": {
			"s.proposedFootnotes(ctx, targets, resolved, wantsTrees)": grammarFootnoteSources,
		},
		"server.proposedFootnotes": {
			"calledFootnotes(ctx, s, keys, texts, 0, &documents)": grammarFootnoteSources,
		},
	},
	"internal/dispatch/api/person_nodes.go": {
		"personNodeTitleTrees": {
			"pmdoc.InputText(row.Title)": "Every kind a person page lists - a comment's body, a lens's, a finding's, a " +
				"risk's or a constraint's text, a run's words - is request input, and a title is a cut of it.",
		},
	},
	"internal/dispatch/api/premortem_convert.go": {
		"PremortemReport.texts": {
			"visitTreeTextOf(visit, &report.Lens.VerdictTree, report.Lens.Verdict, pmdoc.InputText)": "A converted " +
				"premortem's verdict, cut from its stamped document and written into the input grammar before it is " +
				"stored (inInputGrammar), is stored as a lens's verdict: " + grammarRequestRule + ".",
		},
	},
	"internal/dispatch/api/priorities.go": {
		"priorityAnswer": {
			"pmdoc.InputText(priority.Description)": "A priority's description is request input from createPriorityFrom " +
				"or patchPriorityFrom; its exact verdict gates an editor that writes it back as request input.",
		},
		"server.readPriorityTrees": {
			"pmdoc.InputText(row.Description)": "Each listed priority's description is what createPriorityFrom or " +
				"patchPriorityFrom took from the request; its exact verdict gates an editor that writes it back.",
		},
		"priorityLineFeeds": {
			"pmdoc.InputText(value)": "A priority's description is request input, which its readers read in the input " +
				"grammar, so its line endings are read in that grammar.",
		},
	},
	"internal/dispatch/api/reasoning_routes.go": {
		"lensFinding.texts": {
			"pmdoc.InputText(finding.Text)": "A finding's text in the finding write's answer is the text the request sent.",
		},
		"lensInvoked.texts": {
			"visitTreeTextOf(visit, &lens.VerdictTree, lens.Verdict, pmdoc.InputText)": "The verdict in the lens write's " +
				"answer is the text the request sent.",
		},
	},
	"internal/dispatch/api/reference_targets.go": {
		"referenceTargetNameTrees": {
			"pmdoc.InputText(answer.Name)": "A reference target's name for a run, a lens, a risk, a constraint or a lens " +
				"kind is the head of that node's text (itemExcerpt), read as a cut: request input, and for a lens kind's " +
				"catalogue words, " + grammarRequestRule + ".",
		},
		"server.blockTrees": {
			"calledFootnotes(ctx, s, blocks, drawn, 0, &budget)": grammarFootnoteSources,
			"pmdoc.InputText(whole)":                             "A lens finding's text is request input.",
			"pmdoc.InputText": "A block of a comment or a message and an API ask's part are request input: the origin a " +
				"target takes unless it is a copy of a block ask's flat text or a document's block.",
			"pmdoc.FlatText": "A question or an option part of a block ask is a copy of its row's flat text " +
				"(refs.TargetName.FlatText, which refs.BlockAskPartMarks sets for those parts alone).",
			"pmdoc.StoredText(markdown, stamp)": "A document block's text is cut from a stored version and read by that " +
				"version's stamp.",
			"origin(whole).RenderingRead()": "A parse, not a registration: the read cuts a target's content out of its " +
				"whole text (blockTextContent), and the content keeps the whole text's origin.",
			"trees.askCopy(blockTextMode(target), askRef{ask: question, part: askQuestionPart, block: true}, content.Markdown(), into)": "A " +
				"reference target that is a block ask's question part is a copy of the row's flat question, so it draws " +
				"as every copy of the question does.",
			"trees.askCopy(blockTextMode(target), askRef{ask: answer, part: askAnswerPart}, content.Markdown(), into)": "A " +
				"reference target that is a block ask's answer part joins copies of options' flat text with the " +
				"answerer's own words, so it draws piece by piece.",
		},
	},
	"internal/dispatch/api/references.go": {
		"server.readReferences": {
			"s.readGraphFootnotes(r.Context(), node, nil, trees, &prefixes)":   grammarFootnoteSources,
			"s.readGraphFootnotes(r.Context(), node, edges, trees, &prefixes)": grammarFootnoteSources,
		},
		"server.readGraphFootnotes": {
			"calledFootnotes(ctx, s, keys, texts, 0, &documents)":                                                               grammarFootnoteSources,
			"calledFootnotes(ctx, s, []int{graphNodeText}, map[int]drawnText{graphNodeText: pinText}, pin.Version, &documents)": grammarFootnoteSources,
		},
	},
	"internal/dispatch/api/replies.go": {
		"server.readMyReplies": {
			"pmdoc.InputText(row.Subject)": "My replies' subject where the thread's root is no block ask's question - a " +
				"non-block ask's question, a comment's or a message's body - is a cut of request input.",
			"reader.askCopy(texttrees.ModeOfKind(kind), askRef{ask: row.ThreadID, part: askQuestionPart, block: true, head: true}, line, fieldText(&row.SubjectTree, line).assign)": "My " +
				"replies' subject where the thread's root is a block ask's question (SubjectFlat) is a head of the row's " +
				"flat question, so it draws as every head of that question does.",
		},
	},
	"internal/dispatch/api/reply_blocks.go": {
		"namedBlock.setQuote": {
			"pmdoc.FlatText(text)": "A question or an option part of a block ask is its row's flat text, which draws in the " +
				"base grammar, so a reply's quote is matched against what the reader sees.",
			"flat.RenderingRead()": "A parse, not a registration: the quote is matched in the part parsed as its flat text " +
				"reads back.",
		},
	},
	"internal/dispatch/api/results.go": {
		"server.checkBlocksIn": {
			`s.typedBlockMarkdown(ctx, artifactID, "check", trees != nil)`: grammarTypedBlockTexts,
		},
		"server.readIssueChecks": {
			"pmdoc.ServerText(row.Observed)": "A result derived from CI: ciObserved writes the run's conclusion, GitHub's " +
				"check-run title and summary cut to cievidence.OutputRunes, and the run's address, which no request " +
				"writes; it is read as a cut.",
			"pmdoc.InputText(row.Observed)": "A recorded result's observed text is what the recording request sent " +
				"(readResultRequest), whole.",
		},
	},
	"internal/dispatch/api/results_as_of.go": {
		"server.checkBlocksAtTheCut": {
			"s.versionAtTheCut(ctx, artifact.ID, true)": grammarVersionTexts,
		},
	},
	"internal/dispatch/api/reviews.go": {
		"server.renewApprovalAsk": {
			"pmdoc.InputText(open.Question)": "The open approval request's stored question, the server's prefix and the " +
				"requester's summary, is read as ApprovalQuestionText stored it, so the same summary is found; " +
				grammarRequestRule + ".",
		},
	},
	"internal/dispatch/api/schema.go": {
		"readLensKinds": {
			"pmdoc.InputText(read.Words)": "A lens kind's words in the catalogue come from its migrations and " +
				"lens-kind-add: " + grammarRequestRule + ".",
			"pmdoc.InputText(held.Standard)": "A catalogue constraint's standard is writeConstraint's request input or " +
				"the catalogue migrations' text: " + grammarRequestRule + ".",
			"pmdoc.InputText(held.Reference)": "A catalogue constraint's reference is writeConstraint's request input or " +
				"the catalogue migrations' text: " + grammarRequestRule + ".",
		},
	},
	"internal/dispatch/api/search.go": {
		"scanSearchPage": {
			"unstampedText(headlineText, blockAsk)": "A non-document hit's one read: a block ask's hit text joins its flat " +
				"question, option labels and descriptions and chosen labels with the answer's own words, and its one read " +
				"is FlatText, the grammar of most of it (the architect's ruling); every other non-document hit is request " +
				"input.",
			"pmdoc.InputText(headlineText)": "A non-document hit's snippet is cut in the input grammar: request input, " +
				"and a block ask's hit, whose answer's words read in that grammar, so a snippet drawn from its pieces " +
				"cuts none of their formulas (the architect's ruling).",
			"pmdoc.StoredText(headlineText, stamp)": "A document hit's text is a stored version's markdown, read and cut by " +
				"that version's stamp.",
		},
	},
	"internal/dispatch/api/search_ask_snippets.go": {
		"readsApart": {
			`pmdoc.FlatText("")`: "A comparison: a block ask hit's one read is flat, so its pieces are drawn apart only " +
				"where a piece's own reading differs from flat on its bytes.",
		},
		"blockAskPieces.reads": {
			`pmdoc.FlatText("")`: "The reading of every piece no other case names - the question, labels and descriptions " +
				"without a formula, a chosen label with no stored rendering - is a copy of the document block's flat text.",
			"pmdoc.InputText(hit.pieces[index])": "The answer's own words in a block ask hit are request input.",
			"pmdoc.RenderedText(chosen[at].Markdown, *chosen[at].Math)": "A chosen label's stored rendering is " +
				"renderer-written, in the grammar its snapshot records.",
		},
		"nativeSearchPiece": {
			"pmdoc.RenderedText(native.Markdown, native.Read.Math)": "A piece whose text holds a formula in its document " +
				"draws from the document's Markdown, renderer-written, in the grammar its render wrote.",
		},
	},
	"internal/dispatch/api/text_trees.go": {
		"unstampedText": {
			"pmdoc.FlatText(markdown)": "The definition of the choice: unstamped flat text, a copy of a document block's, " +
				"reads in the base grammar.",
			"pmdoc.InputText(markdown)": "The definition of the choice: unstamped text that is not flat is request input.",
		},
		"eventDisplayTexts": {
			`pmdoc.InputText("")`: "A comparison: the derivable cache holds input-grammar readings of unstamped text " +
				"alone, so an event's text is stored only where it reads as request input or as flat text, and a " +
				"rendering an edit kept is left out.",
			`pmdoc.FlatText("")`: "A comparison: the derivable cache holds input-grammar readings of unstamped text " +
				"alone, so an event's text is stored only where it reads as request input or as flat text, and a " +
				"rendering an edit kept is left out.",
		},
	},
	"internal/dispatch/api/v2_documents.go": {
		"server.artifactRowsV2": {
			"reader.textOf(&approval.ReasonTree, approval.Reason, pmdoc.InputText)": "A document row's approval reason is " +
				"the latest review's reason, request input.",
			"pmdoc.RenderedText(*rows[index].Markdown, rows[index].math)": "The document's text as the document service " +
				"answers it (documentText) is renderer output, in the grammar of the render that wrote it.",
		},
	},
	"internal/dispatch/api/v2_issues.go": {
		"server.getIssueV2": {
			"reader.textOf(&answer.ComponentsReasonTree, parts.issue.Components.Reason, pmdoc.InputText)": "The reason " +
				"an issue touches no component is the text its writer typed for components mode none, request input.",
		},
	},
	"internal/dispatch/architecture/importer.go": {
		"proseLineFeeds": {
			"pmdoc.ServerText(components[index].Prose)": "A component's prose at import is what a project's architecture " +
				"notes declare: no request writes it, and every reader reads it as unstamped text.",
		},
	},
	"internal/dispatch/docs/approval_ask.go": {
		"ApprovalQuestionText": {
			"pmdoc.InputText(ApprovalQuestion(documents, summary))": "The approval question is read later as an API ask's " +
				"question: its summary is the requester's request input, and for its prefix of document names, " +
				grammarRequestRule + ".",
			"pmdoc.InputText(prefix)": "The server-built prefix of document names and versions, read to find where the " +
				"summary starts in the question it begins: " + grammarRequestRule + ".",
		},
		"ApprovalAskSummary": {
			"pmdoc.InputText(prefix)": "The prefix is tried with its line endings read as ApprovalQuestionText stores it " +
				"and renewApprovalAsk reads it, so a stored summary is found in either form: " + grammarRequestRule + ".",
		},
	},
	"internal/dispatch/docs/ask_block_rendering.go": {
		"questionRendering": {
			"pmdoc.RenderingRead{Rendered: true, Math: math}": "Made beside the rendering it reads, not a registration: a " +
				"block ask's question rendered from its document's block is in the grammar that render wrote " +
				"(AskTextRendering.Read), which api registers as a RenderedText (nativeInto).",
		},
		"optionRangeRendering": {
			"pmdoc.RenderingRead{Rendered: true, Math: math}": "Made beside the rendering it reads, not a registration: a " +
				"block ask's option label or description rendered from its document's block is in the grammar that " +
				"render wrote (AskTextRendering.Read), which api registers as a RenderedText (nativeInto).",
		},
	},
	"internal/dispatch/reviewer/record.go": {
		"blockQuestion": {
			"pmdoc.FlatTextRead()": "A parse, not a registration: until the version's block is read, a decision block's " +
				"question in the record is the ask row's wording, the block's flat text, which a Define shows and a " +
				"rewrite of it is written back in (Text.BodyRead).",
			"pmdoc.RenderingRead{Rendered: true, Math: math}": "A parse, not a registration: where the version's block is " +
				"read, the question becomes that render's Markdown (docs.AskBlockQuestionMarkdown), read back in the " +
				"render's grammar.",
		},
	},
}
