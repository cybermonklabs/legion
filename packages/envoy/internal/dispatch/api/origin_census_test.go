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
	// or StoredText, a function or method of the module whose results hold a pmdoc.Text, in any
	// container or type of the module that holds one (grammarModule), called or passed as the origin
	// of a text a row may hold, or a function that wraps such a site (grammarWrapperKind).
	originConstructor grammarKind = iota
	// blockAskReference registers a copy of a block ask's text: askCopy with the askRef it passes,
	// chosenLabels for an answer's labels, blockAsk and blockAskFields for its question and options,
	// or a function that wraps such a site.
	blockAskReference
	// renderingReadCall takes a text's rendering read (pmdoc.Text.RenderingRead), which carries no
	// cut, so only a parse or a comparison may take it.
	renderingReadCall
	// rawGrammarChoice chooses a grammar outside pmdoc, or reads or parses markdown in one, with no
	// text's origin to carry the choice: a function of pmdoc that picks a grammar or takes one as a
	// flag (grammarRawChoices), a pmdoc.RenderingRead literal that names its fields, a zero read or
	// grammar returned beside an error (grammarReturnedBesideError), a read of markdown in the
	// grammar it is called on (grammarDisplayReads), and a function of another package of the module
	// that parses markdown in a grammar it picks (grammarDecidingFunctions).
	rawGrammarChoice
	// bareInputGrammar reads pmdoc.DisplayGrammarNow, which no entry may allow.
	bareInputGrammar
	// originlessText makes a pmdoc.Text with no origin - a literal, a var of the type, new, or a
	// slice made with a length - which no entry may allow.
	originlessText
	// zeroGrammar makes a zero pmdoc.RenderingRead or pmdoc.DisplayGrammar - an empty literal, a var
	// of the type, or new - anywhere but beside an error, which no entry may allow.
	zeroGrammar
)

// refused reports whether a site of kind fails whatever the census lists.
func (kind grammarKind) refused() bool {
	return kind == bareInputGrammar || kind == originlessText || kind == zeroGrammar
}

var grammarOrigins = map[string]bool{"InputText": true, "ServerText": true, "FlatText": true, "RenderedText": true, "StoredText": true}

// grammarRawChoices are the functions of pmdoc that choose a grammar, or read or parse markdown in one
// they pick themselves - this build's input grammar - or take as a math flag, a stamp or a grammar.
// ParseTypedDirectiveOpen, ParseListItemQuote and ParseBlockPointerValue are left out: each reads one
// line or one value, whose reading no grammar changes.
var grammarRawChoices = map[string]bool{
	"DisplayFlatTextGrammar": true, "DisplayRenderingGrammar": true, "FlatTextRead": true, "UnstampedRead": true,
	"ReadForDisplay": true, "DisplayJSON": true, "DisplayJSONOf": true, "DisplayJSONWithout": true,
	"DisplayTreeToStore": true, "PutStoredDisplayTree": true, "DisplayExact": true, "HeldDisplayExact": true,
	"Parse": true, "ParseWithBlockIDs": true, "ParseRendering": true, "ParseRenderingWithBlockIDs": true,
	"ParseWithSourceStarts": true, "ParseForWrite": true, "ParseWritten": true, "ParseWrittenAsReplacement": true,
	"ParseFragment": true, "ParseFragmentHolding": true, "ParseRenderedFragment": true, "ParseFragmentInto": true,
	"ParseInline": true, "ParseInlineHolding": true, "ParseRendered": true, "ParseStoredRendering": true,
	"ParseContinuing": true, "ParseExchange": true, "RenderingOutline": true, "RenderingOf": true,
	"RenderingLineFeeds": true, "CountTasksMarkdown": true, "WithStandInDefinitions": true, "InputGrammarText": true,
	"SearchSnippet": true, "DisplaySnippetJSON": true, "DisplaySearchSnippetJSON": true, "DisplaySearchPiecesJSON": true,
}

// grammarDisplayReads are the methods of pmdoc.DisplayGrammar that read markdown in the grammar they
// are called on, matched by name, as no other type has a method of one of these names. LineFeeds is
// left out: pmdoc.Text has a method of that name, which reads in the text's own origin.
var grammarDisplayReads = map[string]bool{
	"ReadForDisplay": true, "DisplayJSON": true, "DisplayJSONOf": true, "DisplayJSONWithout": true,
	"ContinuedDisplayJSON": true, "DisplayTreeToStore": true, "ReadTaskFormComments": true, "LoneCRLineFeeds": true,
}

// grammarDecidingFunctions are the functions of other packages of the module that parse markdown in a
// grammar they pick themselves, the input grammar, by their package's directory.
var grammarDecidingFunctions = map[string]map[string]bool{
	"internal/dispatch/itemblocks": {"Split": true, "Check": true},
}

var grammarAskReferences = map[string]bool{"askCopy": true, "chosenLabels": true, "blockAsk": true, "blockAskFields": true}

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
			"a function that returns a pmdoc.Text or wraps a constructor, which origin the arguments it is " +
			"called with choose: request input a request sent with no stamp (InputText), unstamped text the " +
			"server or a catalogue writes itself (ServerText), the flat text of a document's block or a copy of " +
			"it (FlatText), renderer-written text in the grammar its render names (RenderedText), or a stored " +
			"version's text under its stamp (StoredText); then add the call to grammarCensus with why."
	case blockAskReference:
		return at + " copies a block ask's text and is not on the grammar census. Decide which text of which " +
			"ask it copies: the question (askQuestionPart), with block where the caller already read the ask as " +
			"a block ask and head where the copy may be a head of the question, or the answer part " +
			"(askAnswerPart), which draws piece by piece by the answer the ask holds now; for chosenLabels, the " +
			"answer whose labels it draws and whether its ask is a block ask; for blockAsk and blockAskFields, " +
			"the block ask whose question and options it draws and the document they draw from; for a function " +
			"that wraps one of these, what the flags it is called with decide there; then add the call to " +
			"grammarCensus with why."
	case renderingReadCall:
		return at + " takes a text's rendering read and is not on the grammar census. A reader that draws a " +
			"display tree reads the text's Grammar, which keeps a cut; only a parse or a comparison may take " +
			"RenderingRead. Decide which this is: read Grammar if the call draws a tree, and else add the call " +
			"to grammarCensus with why it is a parse or a comparison."
	case rawGrammarChoice:
		return at + " chooses a grammar, or reads or parses markdown in one, and is not on the grammar census. " +
			"Where the markdown is a text a reader is shown, make it a pmdoc.Text with the constructor that names " +
			"its origin (InputText, ServerText, FlatText, RenderedText or StoredText) and read it through the " +
			"display reader or its Grammar; where it is a parse of a version's markdown under its stamp, a " +
			"write's parse of the Markdown its request sent, or a read in a grammar a text already carries, add " +
			"the call to grammarCensus with why that is the markdown's grammar."
	case bareInputGrammar:
		return at + " reads this build's input grammar bare, which no grammarCensus entry can allow. The input " +
			"grammar is reached only through pmdoc.InputText, so the text says it is request input: make the " +
			"text a pmdoc.Text with the constructor that names its origin and read its Grammar."
	case originlessText:
		return at + " makes a pmdoc.Text with no origin, which no grammarCensus entry can allow. A zero Text " +
			"holds no markdown and draws nothing, so a text made so - by a literal, a var, new or a slice made " +
			"with a length - is only ever an unset one, and making one on purpose hides a forgotten text. Make " +
			"it where its text is known, with the constructor that names its origin (InputText, ServerText, " +
			"FlatText, RenderedText or StoredText)."
	case zeroGrammar:
		return at + " makes a zero pmdoc.RenderingRead or pmdoc.DisplayGrammar, which no grammarCensus entry can " +
			"allow. The zero read is this build's input grammar, chosen as bare as pmdoc.DisplayGrammarNow is, " +
			"and the zero grammar is the base grammar, chosen by nothing. Take the read or the grammar from a " +
			"text with its origin (pmdoc.Text.RenderingRead, pmdoc.Text.Grammar), or name the read's fields; " +
			"only a zero returned beside an error that is not nil stands for none and may be listed."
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
			if site.kind.refused() {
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
// directory and name (grammarHoldsText); every function and method the census reads whose results
// hold one, by name and directory; and every function, method and function literal held in a struct
// field that wraps a site, with the kind of the site it wraps (grammarWrapperKind). A call of such a
// helper chooses or hands on a text's origin as a constructor's does, its arguments - a block flag
// among them - in the constructor's place, and a call of a wrapper, or through a field that holds
// one, passes the flag that decides its site, so each such call is a site as a constructor's is.
// They are read from the sources themselves, so a helper or a wrapper added tomorrow is a site at its
// first call.
type grammarModule struct {
	names          map[string]string
	carriers       map[string]map[string]bool
	functions      map[string]map[string]bool
	methods        map[string]map[string]bool
	wrappers       map[string]map[string]grammarKind
	wrapperMethods map[string]map[string]grammarKind
	wrapperFields  map[string]map[string]grammarKind
}

// grammarModuleOf is the module sources make. A type holds a text where a field, an element or a
// result of it does, and a function wraps a site where the site it holds is a call of another
// wrapper, so the types and the wrappers are each read again until a pass finds no new one. An
// unexported method or field is a site only where its package calls a method or a field of its
// name, as no other package can call it.
func grammarModuleOf(sources []moduleSource) grammarModule {
	module := grammarModule{
		names: map[string]string{}, carriers: map[string]map[string]bool{},
		functions: map[string]map[string]bool{}, methods: map[string]map[string]bool{},
		wrappers: map[string]map[string]grammarKind{}, wrapperMethods: map[string]map[string]grammarKind{},
		wrapperFields: map[string]map[string]grammarKind{},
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
	var held []grammarHeldLiteral
	for index, parsed := range files {
		for _, declared := range parsed.Decls {
			held = append(held, grammarHeldLiterals(declared, scopes[index])...)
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
	for found := true; found; {
		found = false
		for index, parsed := range files {
			scope := scopes[index]
			for _, declared := range parsed.Decls {
				function, ok := declared.(*ast.FuncDecl)
				if !ok || function.Body == nil {
					continue
				}
				name := function.Name.Name
				outer, inner, helpers, wrappers := scope.dir, name, module.functions, module.wrappers
				if function.Recv != nil {
					outer, inner, helpers, wrappers = name, scope.dir, module.methods, module.wrapperMethods
				}
				flags := grammarFlags(function.Type)
				if helpers[outer][inner] || len(flags) == 0 {
					continue
				}
				kind, wraps := grammarWrapperKind(flags, function.Body, scope, grammarClosures(function, scope))
				if wraps && setGrammarWrapper(wrappers, outer, inner, kind) {
					found = true
				}
			}
		}
		for _, holding := range held {
			kind, wraps := grammarWrapperKind(grammarFlags(holding.literal.Type), holding.literal.Body, holding.scope,
				grammarClosures(holding.declared, holding.scope))
			if wraps && setGrammarWrapper(module.wrapperFields, holding.field, holding.scope.dir, kind) {
				found = true
			}
		}
	}
	return module
}

// setGrammarWrapper records that inner under outer in wrappers wraps a site of kind, and reports
// whether that is news: a wrapper not yet recorded, or one now found to wrap a block-ask reference
// where it was recorded as wrapping only a constructor.
func setGrammarWrapper(wrappers map[string]map[string]grammarKind, outer, inner string, kind grammarKind) bool {
	if was, known := wrappers[outer][inner]; known && kind <= was {
		return false
	}
	if wrappers[outer] == nil {
		wrappers[outer] = map[string]grammarKind{}
	}
	wrappers[outer][inner] = kind
	return true
}

// grammarHeldLiteral is a function literal held in a struct field - set by its name in a composite
// literal, or assigned to it through a selector - whose parameters hold a flag (grammarFlags), with
// the declaration it stands in and the scope of its file. A call through the field calls the literal,
// so where the literal wraps a site the call is a site, as a call of a declared wrapper is.
type grammarHeldLiteral struct {
	field    string
	literal  *ast.FuncLit
	declared ast.Decl
	scope    grammarScope
}

// grammarHeldLiterals are the function literals declared, in a file of scope, holds in a struct field
// (grammarHeldLiteral).
func grammarHeldLiterals(declared ast.Decl, scope grammarScope) []grammarHeldLiteral {
	var held []grammarHeldLiteral
	hold := func(field string, value ast.Expr) {
		if literal, ok := value.(*ast.FuncLit); ok && len(grammarFlags(literal.Type)) > 0 {
			held = append(held, grammarHeldLiteral{field: field, literal: literal, declared: declared, scope: scope})
		}
	}
	ast.Inspect(declared, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.KeyValueExpr:
			if field, ok := node.Key.(*ast.Ident); ok {
				hold(field.Name, node.Value)
			}
		case *ast.AssignStmt:
			if len(node.Lhs) != len(node.Rhs) {
				break
			}
			for index, assigned := range node.Lhs {
				if field, ok := assigned.(*ast.SelectorExpr); ok {
					hold(field.Sel.Name, node.Rhs[index])
				}
			}
		}
		return true
	})
	return held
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
		grammarWalk(declared, scope, grammarClosures(declared, scope), func(kind grammarKind, keyed ast.Node, _ []ast.Node) {
			sites = append(sites, grammarSite{kind: kind, file: file, function: function, call: grammarKey(keyed)})
		})
	}
	return sites
}

// grammarWalk calls visit with every site under root, in a file of scope, with the node its call is
// keyed by and the ancestors under root of the node it was found at. closures are the function
// literals root binds to a name that wrap a site (grammarClosures).
func grammarWalk(root ast.Node, scope grammarScope, closures map[string]grammarKind, visit func(kind grammarKind, keyed ast.Node, stack []ast.Node)) {
	var stack []ast.Node
	ast.Inspect(root, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if kind, keyed, found := grammarSiteAt(node, stack, scope, closures); found {
			visit(kind, keyed, stack)
		}
		stack = append(stack, node)
		return true
	})
}

// grammarKey is the call the census keys keyed by, as go/printer writes it; a var declaration is
// written with its keyword.
func grammarKey(keyed ast.Node) string {
	if declared, ok := keyed.(*ast.ValueSpec); ok {
		return "var " + grammarCall(declared)
	}
	return grammarCall(keyed)
}

// grammarSiteAt is the kind of the site node is, in a file of scope, and the node its call is keyed
// by, where stack holds node's ancestors and closures the wrappers its declaration binds to a name.
func grammarSiteAt(node ast.Node, stack []ast.Node, scope grammarScope, closures map[string]grammarKind) (grammarKind, ast.Node, bool) {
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
			if dir, imported := scope.imports[receiver.Name]; imported {
				if scope.module.functions[dir][name] {
					return originConstructor, grammarCallOf(node, stack), true
				}
				if kind, wraps := scope.module.wrappers[dir][name]; wraps {
					return kind, grammarCallOf(node, stack), true
				}
				if grammarDecidingFunctions[dir][name] {
					return rawGrammarChoice, grammarCallOf(node, stack), true
				}
			}
		}
		declaring := scope.module.methods[name]
		switch {
		case name == "RenderingRead":
			return renderingReadCall, grammarCallOf(node, stack), true
		case grammarDisplayReads[name]:
			return rawGrammarChoice, grammarCallOf(node, stack), true
		case scope.dir == grammarAPIDir && grammarAskReferences[name]:
			return blockAskReference, grammarCallOf(node, stack), true
		case declaring[scope.dir] || token.IsExported(name) && len(declaring) > 0:
			return originConstructor, grammarCallOf(node, stack), true
		}
		wrapping := scope.module.wrapperMethods[name]
		if kind, wraps := wrapping[scope.dir]; wraps {
			return kind, grammarCallOf(node, stack), true
		}
		if token.IsExported(name) && len(wrapping) > 0 {
			return slices.Max(slices.Collect(maps.Values(wrapping))), grammarCallOf(node, stack), true
		}
		// A field is matched only where it is called: a field of the same name that holds no function,
		// as displayTreeReader.chosen holds the labels it registered, is no call.
		if called, ok := parent.(*ast.CallExpr); ok && called.Fun == node {
			holding := scope.module.wrapperFields[name]
			if kind, wraps := holding[scope.dir]; wraps {
				return kind, grammarCallOf(node, stack), true
			}
			if token.IsExported(name) && len(holding) > 0 {
				return slices.Max(slices.Collect(maps.Values(holding))), grammarCallOf(node, stack), true
			}
		}
	case *ast.Ident:
		kind, site := originConstructor, scope.module.functions[scope.dir][node.Name]
		if !site {
			kind, site = scope.module.wrappers[scope.dir][node.Name]
		}
		if !site {
			kind, site = closures[node.Name]
		}
		if !site {
			return 0, nil, false
		}
		switch parent := parent.(type) {
		case *ast.FuncDecl, *ast.Field:
			return 0, nil, false
		case *ast.SelectorExpr:
			if parent.Sel == node {
				return 0, nil, false
			}
		case *ast.KeyValueExpr:
			if parent.Key == node {
				return 0, nil, false
			}
		case *ast.AssignStmt:
			if slices.Contains(parent.Lhs, ast.Expr(node)) {
				return 0, nil, false
			}
		case *ast.ValueSpec:
			if slices.Contains(parent.Names, node) {
				return 0, nil, false
			}
		}
		return kind, grammarCallOf(node, stack), true
	}
	return 0, nil, false
}

// grammarClosures are the function literals declared binds to a name that wrap a site, by name, with
// the kind of the site each wraps (grammarWrapperKind). A call of one is a site of declared, as a
// call of a declared wrapper is anywhere.
func grammarClosures(declared ast.Node, scope grammarScope) map[string]grammarKind {
	literals := map[string]*ast.FuncLit{}
	bind := func(names []ast.Expr, values []ast.Expr) {
		if len(names) != len(values) {
			return
		}
		for index, named := range names {
			name, isName := named.(*ast.Ident)
			literal, isLiteral := values[index].(*ast.FuncLit)
			if isName && isLiteral && len(grammarFlags(literal.Type)) > 0 {
				literals[name.Name] = literal
			}
		}
	}
	ast.Inspect(declared, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			bind(node.Lhs, node.Rhs)
		case *ast.ValueSpec:
			names := make([]ast.Expr, len(node.Names))
			for index, name := range node.Names {
				names[index] = name
			}
			bind(names, node.Values)
		}
		return true
	})
	closures := map[string]grammarKind{}
	for found := true; found; {
		found = false
		for name, literal := range literals {
			kind, wraps := grammarWrapperKind(grammarFlags(literal.Type), literal.Body, scope, closures)
			if was, known := closures[name]; wraps && (!known || kind > was) {
				closures[name] = kind
				found = true
			}
		}
	}
	return closures
}

// grammarFlags are the named parameters of a function of type typ that are of type bool or *bool, by
// name: the flags - block, head, flat, math and their like - that may decide which origin a text is
// made in or which copy of a block ask's text is registered.
func grammarFlags(typ *ast.FuncType) map[string]bool {
	flags := map[string]bool{}
	for _, field := range typ.Params.List {
		flag := field.Type
		if pointer, ok := flag.(*ast.StarExpr); ok {
			flag = pointer.X
		}
		if named, ok := flag.(*ast.Ident); ok && named.Name == "bool" {
			for _, name := range field.Names {
				if name.Name != "_" {
					flags[name.Name] = true
				}
			}
		}
	}
	return flags
}

// grammarWrapperKind is the kind of the site a function whose flags are flags and whose body is body
// wraps, in a file of scope, and whether it wraps one. A function wraps an origin constructor or a
// block-ask reference where one of its flags is named in that site's call or in the condition of a
// branch that chooses between such sites (grammarChoiceNames): its caller's argument then decides the
// site, so the census keys the caller's call too. A flag that only says whether a text is read at
// all, in an if with no else, decides nothing and makes no wrapper. A function that wraps both kinds
// is a block-ask reference.
func grammarWrapperKind(flags map[string]bool, body *ast.BlockStmt, scope grammarScope, closures map[string]grammarKind) (grammarKind, bool) {
	kind, wraps := originConstructor, false
	if len(flags) == 0 || body == nil {
		return kind, wraps
	}
	grammarWalk(body, scope, closures, func(found grammarKind, keyed ast.Node, stack []ast.Node) {
		if found != originConstructor && found != blockAskReference {
			return
		}
		if !grammarNames(keyed, flags) && !grammarChoiceNames(stack, scope, closures, flags) {
			return
		}
		wraps = true
		kind = max(kind, found)
	})
	return kind, wraps
}

// grammarNames reports whether node names one of flags as a value: neither the field of a selector
// nor the key of a composite literal's element.
func grammarNames(node ast.Node, flags map[string]bool) bool {
	named := false
	ast.Inspect(node, func(visited ast.Node) bool {
		switch visited := visited.(type) {
		case *ast.SelectorExpr:
			named = named || grammarNames(visited.X, flags)
			return false
		case *ast.KeyValueExpr:
			named = named || grammarNames(visited.Value, flags)
			return false
		case *ast.Ident:
			named = named || flags[visited.Name]
		}
		return !named
	})
	return named
}

// grammarChoiceNames reports whether a site whose ancestors stack holds stands in a branch that
// chooses between sites - the body or the else of an if statement each of which holds an origin
// constructor or a block-ask reference, or a case clause of a switch another clause of which holds
// one - and the branch's condition names one of flags.
func grammarChoiceNames(stack []ast.Node, scope grammarScope, closures map[string]grammarKind, flags map[string]bool) bool {
	for index := 0; index+1 < len(stack); index++ {
		inner := stack[index+1]
		switch outer := stack[index].(type) {
		case *ast.IfStmt:
			if outer.Else == nil || inner != outer.Body && inner != outer.Else {
				continue
			}
			named := grammarNames(outer.Cond, flags) || outer.Init != nil && grammarNames(outer.Init, flags)
			if named && grammarHoldsSite(outer.Body, scope, closures) && grammarHoldsSite(outer.Else, scope, closures) {
				return true
			}
		case *ast.CaseClause:
			if index < 2 || !slices.ContainsFunc(outer.Body, func(statement ast.Stmt) bool { return statement == inner }) {
				continue
			}
			chooser, ok := stack[index-2].(*ast.SwitchStmt)
			if !ok {
				continue
			}
			named := slices.ContainsFunc(outer.List, func(condition ast.Expr) bool { return grammarNames(condition, flags) }) ||
				chooser.Tag != nil && grammarNames(chooser.Tag, flags)
			other := slices.ContainsFunc(chooser.Body.List, func(clause ast.Stmt) bool {
				return clause != outer && slices.ContainsFunc(clause.(*ast.CaseClause).Body, func(statement ast.Stmt) bool {
					return grammarHoldsSite(statement, scope, closures)
				})
			})
			if named && other {
				return true
			}
		}
	}
	return false
}

// grammarHoldsSite reports whether node holds an origin constructor or a block-ask reference.
func grammarHoldsSite(node ast.Node, scope grammarScope, closures map[string]grammarKind) bool {
	held := false
	grammarWalk(node, scope, closures, func(kind grammarKind, _ ast.Node, _ []ast.Node) {
		held = held || kind == originConstructor || kind == blockAskReference
	})
	return held
}

// grammarPmdocSite is the kind of the site node is, a selector of package pmdoc whose parent is
// parent and whose ancestors stack holds, and the node its call is keyed by.
func grammarPmdocSite(node *ast.SelectorExpr, parent ast.Node, stack []ast.Node) (grammarKind, ast.Node, bool) {
	name := node.Sel.Name
	switch {
	case grammarOrigins[name]:
		return originConstructor, grammarCallOf(node, stack), true
	case grammarRawChoices[name]:
		return rawGrammarChoice, grammarCallOf(node, stack), true
	case name == "DisplayGrammarNow":
		return bareInputGrammar, grammarCallOf(node, stack), true
	}
	zero, zeroType := grammarZeroKinds[name]
	switch parent := parent.(type) {
	case *ast.CompositeLit:
		switch {
		case parent.Type != node:
		case name == "RenderingRead" && len(parent.Elts) > 0:
			return rawGrammarChoice, parent, true
		case zero == zeroGrammar && grammarReturnedBesideError(parent, stack):
			return rawGrammarChoice, parent, true
		case zeroType:
			return zero, parent, true
		}
	case *ast.ValueSpec:
		if parent.Type == node && zeroType {
			return zero, parent, true
		}
	case *ast.CallExpr:
		if grammarBuiltin(parent, "new") && len(parent.Args) == 1 && parent.Args[0] == node && zeroType {
			return zero, parent, true
		}
	case *ast.ArrayType:
		if name != "Text" || parent.Len != nil || len(stack) < 2 {
			break
		}
		if made, ok := stack[len(stack)-2].(*ast.CallExpr); ok && grammarBuiltin(made, "make") && len(made.Args) > 1 &&
			made.Args[0] == parent && !grammarZeroLength(made.Args[1]) {
			return originlessText, made, true
		}
	}
	return 0, nil, false
}

// grammarReturnedBesideError reports whether literal, last among the ancestors stack holds, is a
// result of a return statement whose last result - the error, by Go's convention - is not nil. Such a
// zero read or grammar stands for none, since every caller acts on the error before it reads
// anything, so the census lists it with that reason rather than refusing it.
func grammarReturnedBesideError(literal *ast.CompositeLit, stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	returned, ok := stack[len(stack)-2].(*ast.ReturnStmt)
	if !ok || len(returned.Results) < 2 {
		return false
	}
	last := returned.Results[len(returned.Results)-1]
	none, isName := last.(*ast.Ident)
	return last != ast.Expr(literal) && !(isName && none.Name == "nil")
}

// grammarZeroKinds are the types of pmdoc whose zero value the census refuses, by the kind it refuses
// it as: a zero Text holds no text, and a zero read or grammar is a grammar no text chose.
var grammarZeroKinds = map[string]grammarKind{"Text": originlessText, "RenderingRead": zeroGrammar, "DisplayGrammar": zeroGrammar}

// grammarBuiltin reports whether call calls the builtin function name.
func grammarBuiltin(call *ast.CallExpr, name string) bool {
	called, ok := call.Fun.(*ast.Ident)
	return ok && called.Name == name
}

// grammarZeroLength reports whether length is the literal 0: a slice made with it holds no element.
func grammarZeroLength(length ast.Expr) bool {
	literal, ok := length.(*ast.BasicLit)
	return ok && literal.Value == "0"
}

// grammarCallOf is the expression the census keys a reference found at node by: the call it is the
// function of, else the call it stands in as an argument within its own statement, as an origin
// handed to textOf is, and else the reference itself, as in `origin := pmdoc.InputText`. A call is
// keyed with the Cut or Piece called on its result, which decides the grammar the text is read in as
// much as its origin does.
func grammarCallOf(node ast.Node, stack []ast.Node) ast.Node {
	for index := len(stack) - 1; index >= 0; index-- {
		switch ancestor := stack[index].(type) {
		case *ast.CallExpr:
			call := ast.Node(ancestor)
			for ; index >= 2; index -= 2 {
				selector, selected := stack[index-1].(*ast.SelectorExpr)
				outer, called := stack[index-2].(*ast.CallExpr)
				if !selected || !called || selector.X != call || outer.Fun != selector ||
					selector.Sel.Name != "Cut" && selector.Sel.Name != "Piece" {
					break
				}
				call = outer
			}
			return call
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
// of a block ask's text (askCopy, chosenLabels, blockAsk, blockAskFields); a text's rendering read;
// and a grammar chosen, or markdown read or parsed in a grammar, with no text's origin. A call of a
// function that passes its flag on to a constructor or a copy, or chooses between them by it, is a
// site of that kind too (grammarWrapperKind), and so is a call through a struct field that holds such
// a function literal (grammarHeldLiteral), so a flag a wrapper's caller flips is caught where it is
// flipped. Each is keyed by its file, the function it stands in and the call as go/printer writes
// it, with the Cut or Piece called on its result, never by a line or a comment, and a call no entry
// lists fails, as does an entry no call answers. Three shapes fail with no entry that can allow them:
// a bare pmdoc.DisplayGrammarNow, a pmdoc.Text with no origin, and a zero pmdoc.RenderingRead or
// pmdoc.DisplayGrammar anywhere but beside an error.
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
		requireReplacedGrammarCall(t, sources, baseline, originConstructor, grammarControlFile, grammarControlFunction,
			"pmdoc.FlatText(text.text)", "pmdoc.InputText(text.text)")
	})
	t.Run("a flipped block flag in a call of a helper that returns a text fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, originConstructor, "internal/dispatch/api/ask_answer_parts.go", "answerPartRuns",
			"labelRead(piece.Text, true, labels, piece.Label)", "labelRead(piece.Text, false, labels, piece.Label)")
	})
	t.Run("a flipped flag in a call of a helper that returns a type holding a text fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, originConstructor, "internal/dispatch/api/display_trees.go", "graphExcerptSource",
			"graphTextSource(footnotes, excerpt.Text, document, node.FlatText, excerpt.TextMath)",
			"graphTextSource(footnotes, excerpt.Text, document, false, excerpt.TextMath)")
	})
	t.Run("a flipped block flag in a call of a wrapper of a block-ask reference fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, blockAskReference, "internal/dispatch/api/answers.go", "server.readMyAnswers",
			"registerChosenLabels(reader, row.AskID, block.InBlock(), nil, row.Answer)",
			"registerChosenLabels(reader, row.AskID, false, nil, row.Answer)")
	})
	t.Run("a flipped head flag in a call of a wrapper that chooses a copy by it fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, blockAskReference, "internal/dispatch/api/display_trees.go", "registerReferenceName",
			"registerGraphText(reader, row.Node, graphTextMode(row.Node), field, true, source)",
			"registerGraphText(reader, row.Node, graphTextMode(row.Node), field, false, source)")
	})
	t.Run("a flipped math flag in a call of a closure that wraps a constructor fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, originConstructor, "internal/dispatch/api/decision_entries.go", "server.decisionEntries",
			"registerText(entry, &entry.TextTree, entry.Text, entry.textMath)",
			"registerText(entry, &entry.TextTree, entry.Text, false)")
	})
	t.Run("a flipped block flag in a call through a struct field that holds a wrapper fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, blockAskReference, "internal/dispatch/api/event_trees.go", "askEventPayloadTexts",
			"sink.chosen(payload.ID, block, *payload.Answer, paths)",
			"sink.chosen(payload.ID, false, *payload.Answer, paths)")
	})
	t.Run("a dropped Cut on a constructor's text fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, originConstructor, "internal/dispatch/api/results.go", "server.readIssueChecks",
			"pmdoc.ServerText(row.Observed).Cut()", "pmdoc.ServerText(row.Observed)")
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
	t.Run("a new pmdoc.Text fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "_ = new(pmdoc.Text)", originlessText, "new(pmdoc.Text)")
	})
	t.Run("a slice of pmdoc.Text made with a length fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "_ = make([]pmdoc.Text, 1)", originlessText, "make([]pmdoc.Text, 1)")
	})
	t.Run("a zero pmdoc.RenderingRead literal fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "_ = pmdoc.RenderingRead{}", zeroGrammar, "pmdoc.RenderingRead{}")
	})
	t.Run("a var of type pmdoc.RenderingRead fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "var read pmdoc.RenderingRead\n\t_ = read", zeroGrammar, "var read pmdoc.RenderingRead")
	})
	t.Run("a pmdoc.DisplayGrammar literal fails", func(t *testing.T) {
		requireRefusedGrammarSite(t, sources, baseline, "_ = pmdoc.DisplayGrammar{}", zeroGrammar, "pmdoc.DisplayGrammar{}")
	})
	t.Run("a new read of markdown in a grammar it picks fails", func(t *testing.T) {
		findings := grammarCensusControl(t, sources, grammarCensus, grammarControlFile, grammarControlFunction,
			grammarOpeningStatement("_ = pmdoc.ReadForDisplay(row.Question, mode)"))
		requireNewGrammarFinding(t, baseline, findings, grammarSite{
			kind: rawGrammarChoice, file: grammarControlFile, function: grammarControlFunction, call: "pmdoc.ReadForDisplay(row.Question, mode)",
		}.finding())
	})
	t.Run("a zero pmdoc.RenderingRead returned beside no error fails", func(t *testing.T) {
		const file, function = "internal/dispatch/api/block_footnotes.go", "server.documentMarkdownAt"
		findings := grammarCensusControl(t, sources, grammarCensus, file, function, func(source string, _ int) string {
			return strings.ReplaceAll(source, `pmdoc.RenderingRead{}, fmt.Errorf("the document holds no version %d", version)`,
				"pmdoc.RenderingRead{}, nil")
		})
		requireNewGrammarFinding(t, baseline, findings, grammarSite{
			kind: zeroGrammar, file: file, function: function, call: "pmdoc.RenderingRead{}",
		}.finding())
	})
}

// requireReplacedGrammarCall requires that was, a call function makes in file, replaced there by now,
// makes the census report now as an unlisted site of kind and was as an entry no call answers. The
// census keys a call by its function, so every place was stands in function is replaced; one left
// behind would answer the entry the control needs unanswered.
func requireReplacedGrammarCall(t *testing.T, sources []moduleSource, baseline []string, kind grammarKind, file, function, was, now string) {
	t.Helper()
	findings := grammarCensusControl(t, sources, grammarCensus, file, function, func(source string, _ int) string {
		return strings.ReplaceAll(source, was, now)
	})
	requireNewGrammarFinding(t, baseline, findings, grammarSite{kind: kind, file: file, function: function, call: now}.finding())
	requireNewGrammarFinding(t, baseline, findings, staleGrammarEntry(file, function, was))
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
	findings := grammarCensusControl(t, sources, grammarCensusListing(grammarCensus, site), grammarControlFile, grammarControlFunction,
		grammarOpeningStatement(statement))
	requireNewGrammarFinding(t, baseline, findings, site.finding())
}

// grammarOpeningStatement is the edit of a control that opens a function's body with statement.
func grammarOpeningStatement(statement string) func(source string, body int) string {
	return func(source string, body int) string {
		return source[:body] + "\n\t" + statement + source[body:]
	}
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

// grammarRequestRule is the rule for a text the server writes some of and a request can write too.
const grammarRequestRule = "InputText is the origin wherever a request can write the text, even where the " +
	"server writes some of it; ServerText is only for text no request can write"

// grammarConstraintText is why each text of a constraint a constraint route reads is request input.
const grammarConstraintText = "A constraint's text is what writeConstraint took from the request, its line " +
	"endings read in the input grammar there."

// grammarTypedBlockTexts, grammarVersionTexts and grammarDocumentTextFlags are why a call of
// typedBlockMarkdown or versionAtTheCut, each of which returns a map of texts, or of a function that
// passes its flag on to one of them (typedBlocksIn, artifactTextAtTheCut, documentText), is in the
// grammar its texts are.
const (
	grammarTypedBlockTexts = "Its texts are each typed block's slice of the document's rendering, made as " +
		"RenderedText in the grammar of the render the read answers (typedBlockMarkdown); the flag it is called " +
		"with says whether the texts are read at all, not their origin."
	grammarVersionTexts = "Its texts are the block index's text of each block of the version at the cut, made as " +
		"StoredText under that block's stamp (versionAtTheCut); the flag it is called with says whether the texts " +
		"are read at all, not their origin."
	grammarDocumentTextFlags = "At a cut its blocks' texts are the block index's text of each block of the version, " +
		"made as StoredText under that block's stamp (versionAtTheCut, through artifactTextAtTheCut); the flags it " +
		"is called with say whether the blocks are read and which form of the markdown is answered, not an origin."
)

// grammarAnswerReads is why a call of askAnswerReads, with the flag it passes on to the chosen labels'
// registration, reads each answer in the grammar it does.
const grammarAnswerReads = "Each answer's own text is the answerer's words, request input, and its chosen labels " +
	"read apart by whether the ask row is a block ask (InBlock): a block ask's as copies of its options' flat " +
	"text, any other ask's as request input."

// grammarFootnoteSources is why a call of a helper that answers the sources of documents' blocks'
// trees by their footnotes - calledFootnotes, footnotesCalledIn and the reads built on them - is in
// the grammar its texts are.
const grammarFootnoteSources = "Its sources carry the footnote labels each text calls that its document defines " +
	"outside it, and no text (footnotesCalledIn): whoever registers a text sets the text and its origin on the " +
	"source first (graphTextSource, decisionEntries, blockTrees)."

// grammarStampedParse, grammarRenderParse, grammarWriteParse, grammarBodyCheck, grammarBodySplit,
// grammarTaskCount and grammarLoneCRReaders are the reasons most parses of markdown outside pmdoc
// share.
const (
	grammarStampedParse = "Parses a stored version's markdown, or a slice of it, in the grammar its stamp names " +
		"(StampReadsMath), the grammar its renderer wrote it in."
	grammarRenderParse = "Parses a document's markdown in the grammar of the render that wrote it, the math its " +
		"read or its render answered beside it."
	grammarWriteParse = "Parses Markdown a request is writing, in the input grammar it was written in; the version " +
		"the write stores then carries the renderer's stamp."
	grammarBodyCheck = "Checks a body being written, request input, as the input grammar reads it, the grammar " +
		"every reader of the stored body reads it in (itemblocks.Check)."
	grammarBodySplit = "Splits a comment's or a message's stored body, request input, as its readers parse it, in " +
		"the input grammar (itemblocks.Split)."
	grammarTaskCount = "Counts a version's task items reading its markdown in the grammar its stamp names, as a " +
		"version write counts them."
	grammarLoneCRReaders = "A test helper reads a stored version with each of pmdoc's readers to check that it holds " +
		"no lone carriage return; it serves no reader."
)

// grammarCensus is the grammar census: by file in packages/envoy, function (Type.method, or the
// function a function literal stands in) and call as go/printer writes it (grammarCall), why the text
// that call reads is in the grammar it names. TestEveryTextOriginIsOnTheGrammarCensus fails on a call
// it does not list and on an entry no call answers; whoever adds an entry writes its reason as the
// entries beside it are written: what the text is, and why that is its origin's grammar.
var grammarCensus = map[string]map[string]map[string]string{
	"cmd/dispatch-seed/write_docs.go": {
		"recordTaskProgressBeforeRules": {
			"pmdoc.CountTasksMarkdown(markdown, nil)": "The seed stores its versions with no stamp (renderVersion), so " +
				"their task items are counted in the grammar no stamp names, as the seeded schema's own count reads them.",
		},
		"renderVersion": {
			`pmdoc.ParseWithBlockIDs(markdown, func() string { block++ return fmt.Sprintf("b%d", block) })`: "The " +
				"seed's generated Markdown, parsed in the input grammar and stored with no stamp, which reads in the " +
				"base grammar; the generator writes no dollar, so the two grammars parse it alike.",
		},
	},
	"dispatchblocks/dispatchblocks.go": {
		"Read": {
			"pmdoc.DisplayRenderingGrammar(pmdoc.StampReadsMath(stamp)).ReadForDisplay(markdown, pmdoc.DisplayVersion)": "The " +
				"read of that version for its typed blocks, in the grammar its stamp names, as the version route draws it.",
			"pmdoc.DisplayRenderingGrammar(pmdoc.StampReadsMath(stamp))": "A parse, not a registration: a caller " +
				"outside the module reads a stored version's typed blocks as the version route draws that version, in " +
				"the grammar its stamp names; no display reader registers the text.",
		},
	},
	"dispatchbody/dispatchbody.go": {
		"Check": {
			`itemblocks.Check("body", body)`: "A caller outside the module checks a body it will send as the server " +
				"checks one, in the input grammar the server reads the stored body in.",
		},
	},
	"internal/dispatch/api/answers.go": {
		"server.readMyAnswers": {
			"reader.blockAskFields(block.BlockArtifactID, *block.BlockID, &row.QuestionTree, row.Question, nil)": "A " +
				"block ask's question on My answers is the row's copy of its block's flat text: it draws from the " +
				"document where the question there holds a formula and matches the row, and flat otherwise.",
			"pmdoc.InputText(row.Question)": "A non-block ask's question on My answers is what its asking request sent " +
				"(openAsk, rewordAsk); a block ask's question draws from its block (blockAskFields) instead.",
			"reader.textOf(&row.Answer.TextTree, row.Answer.Text, pmdoc.InputText)": "The answer's own text is the " +
				"answerer's words, request input, for a block ask as for any ask; its chosen labels read apart.",
			"pmdoc.InputText(row.Reply.Body)": "The reply is a comment, whose body its route took from the request as sent.",
			"registerChosenLabels(reader, row.AskID, block.InBlock(), nil, row.Answer)": "The answer's chosen labels, " +
				"by whether the ask row is a block ask (InBlock): a block ask's as copies of its options' flat text, any " +
				"other ask's as request input; no read of the ask's document here gives the math it reads (nil).",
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
	"internal/dispatch/api/artifact_changes.go": {
		"readCutVersion": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/api/artifacts.go": {
		"server.getArtifactText": {
			"pmdoc.RenderedText(answer.Markdown, answer.math)": "The document's text as the document service answers it " +
				"(docs.AskedText) is renderer output, in the grammar of the render that wrote it (AskedText.Math).",
		},
		"server.artifactTextBody": {
			`s.documentText(r.Context(), artifactID, r.URL.Query().Get("blocks") == "true", !readsAsks(r))`: grammarDocumentTextFlags,
		},
		"server.documentText": {
			"s.artifactTextAtTheCut(ctx, artifactID, withBlocks, kept)": grammarDocumentTextFlags,
		},
		"server.serveArtifactVersion": {
			"pmdoc.RenderedText(markdown, math)": "A stored version's markdown, read in the grammar its stamp names; with " +
				"blocks, this build's own render of the version, whose stamp the answer rebuilds from that render " +
				"(docs.VersionBlocks), so the text reads in the new render's grammar.",
		},
	},
	"internal/dispatch/api/ask_answer_parts.go": {
		"displayTreeReader.answerText": {
			"text.Grammar().ContinuedDisplayJSON(text.Markdown(), read.mode, hidden)": "A run after the first, read in " +
				"its own text's grammar (pmdoc.Text.Grammar) as the continuation of the line before it.",
			"text.Grammar().DisplayJSONWithout(text.Markdown(), read.mode, hidden)": "A run holding hidden task-form " +
				"comments, read in its own text's grammar (pmdoc.Text.Grammar) with them left out.",
		},
		"displayTreeReader.resolveAnswerParts": {
			"answerPartRuns(pieces, sources[chosenKey(read.askID, answer)])": "A copy the ask's current answer splits " +
				"draws piece by piece, each piece's origin chosen in answerPartRuns from the answer the ask holds now " +
				"and the label renderings it stored: the answerer's words as request input, a label from its " +
				"rendering or as flat text.",
			"pmdoc.FlatText(read.text)": "A copy the ask's current answer cannot split - a pin or an excerpt of an earlier " +
				"answer's part, a part of an answer since replaced, any copy a reader with no sources reads, and every " +
				"copy whose answers or label renderings could not be read - reads whole, as a cut, as the flat text its " +
				"labels are copies of, the answerer's words included, since no piece of it can be told apart.",
		},
		"answerPartRun.parse": {
			"pmdoc.Parse": "A run read in the input grammar - the answerer's words, or a whole part on the ordinary " +
				"build - is parsed as Parse reads a request's text.",
			"pmdoc.ParseContinuing(parse, run.text.Markdown())": "A run after the first is parsed as the line it " +
				"continues, with the parse chosen above for the run's own grammar.",
			`pmdoc.InputText("")`: "A comparison, not a text: a run read in the input grammar - the answerer's words, or a " +
				"whole part on the ordinary build - is parsed as Parse reads a request's text.",
			"run.text.RenderingRead()": "A parse, not a registration: a reply's quote is matched in a run that does not " +
				"read in the input grammar as its own reading reads it back, the reading the run was drawn in.",
		},
		"answerPartRuns": {
			"labelRead(piece.Text, true, labels, piece.Label)": "A whole chosen label in an answer part draws as the " +
				"answer's chosen label draws on the ask card: from the rendering its answer stored, in the grammar " +
				"that snapshot records, else as the flat text of the option it is a copy of; block is true, since only " +
				"a block ask has an answer part to copy.",
			"pmdoc.InputText(piece.Text)": "The answerer's own words in an answer part are what the answering request " +
				"sent, request input. A run takes its first piece's origin and joins only the " +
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
				"text, the answerer's words included, as resolveAnswerParts draws it.",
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
	"internal/dispatch/api/asks.go": {
		"server.attachIssueAskThreads": {
			"askAnswerReads(rows[index].ID, rows[index].InBlock(), answers[rows[index].ID], reader)": grammarAnswerReads,
		},
		"server.getAsk": {
			"askAnswerReads(ask.ID, ask.InBlock(), answers, reader)": grammarAnswerReads,
		},
	},
	"internal/dispatch/api/block_asks.go": {
		"displayTreeReader.blockAskFields": {
			"r.blockAsk(r.mode, artifactID, blockID, shown, optionFields(options))": "Registers a block ask's question " +
				"and options shown in fields through blockAsk, in the reader's mode: each draws from its document " +
				"where its text there holds a formula and matches the row, and flat otherwise.",
		},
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
			"pmdoc.FlatText(text.text).Cut()": "A head of a block ask's question, or a copy of it no document draws, is a " +
				"cut of the row's flat question, read in the base grammar as a cut; no rendering of the document draws a " +
				"head of the question.",
		},
	},
	"internal/dispatch/api/block_footnotes.go": {
		"calledFootnotes": {
			"footnotesCalledIn(parse, wanted, read.ReadsMath())": grammarFootnoteSources,
		},
		"server.documentMarkdownAt": {
			"pmdoc.RenderingRead{}": "Returned only beside an error - a failed version read, a missing version, a " +
				"version with no Markdown - which every caller acts on before it reads anything; no text is read with it.",
			"pmdoc.RenderingRead{Rendered: true, Math: math}": "A parse, not a registration: the document's live markdown " +
				"is parsed to find the footnote definitions its blocks call, in the grammar of the render the document " +
				"service answered it in.",
			"pmdoc.RenderingRead{Rendered: true, Math: pmdoc.StampReadsMath(row.stamp)}": "A parse, not a registration: a " +
				"stored version's markdown is parsed to find the footnote definitions its blocks call, in the grammar " +
				"that version's stamp names.",
		},
	},
	"internal/dispatch/api/broadcasts.go": {
		"validateBroadcastInput": {
			`itemblocks.Check("body", body)`: grammarBodyCheck,
		},
		"broadcast.attachTrees": {
			"pmdoc.InputText(b.Body)": "A broadcast's body is request input: sendBroadcast stores it as sent.",
		},
		"server.sendBroadcast": {
			"pmdoc.InputText(body)": "A broadcast's body is request input, which every reader of the stored body reads in " +
				"the input grammar, so its line endings are read in that grammar.",
		},
	},
	"internal/dispatch/api/check_states.go": {
		"checkStatesSettler.beforeMergeChecks": {
			"pmdoc.ParseRendered(markdown, math)": grammarRenderParse,
		},
	},
	"internal/dispatch/api/chosen_label_sources.go": {
		"server.queueChosenLabelSources": {
			"pmdoc.ReadForDisplay(label, pmdoc.DisplayLatest)": "A plain ask's chosen label that holds a dollar or the " +
				"word math is an option its asking request sent, read in the input grammar to keep its snapshot; the " +
				"snapshot is written in the grammar its render wrote (RenderWritingMath), so later reads take that grammar.",
		},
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
			`itemblocks.Check("body", input.Body)`: grammarBodyCheck,
			"pmdoc.InputText(input.Body)": "An edited comment's body is request input, which every reader of the stored " +
				"comment reads in the input grammar.",
		},
	},
	"internal/dispatch/api/comment_create.go": {
		"server.writeComment": {
			`itemblocks.Check("body", input.Body)`: grammarBodyCheck,
			"pmdoc.InputText(input.Body)": "A new comment's body is request input, read in the grammar its readers read " +
				"it in.",
			"pmdoc.InputText(input.Suggestion.ReplaceWith)": "A suggestion's replacement is request input; it is read again " +
				"in its document's grammar when it is accepted.",
		},
		"server.queueIssueComment": {
			`itemblocks.Check("body", body)`: "A comment the server posts is checked as every comment is, in the input " +
				"grammar its readers read it in: " + grammarRequestRule + ".",
			"pmdoc.InputText(body)": "A comment the server posts - the parent status rule's fixed words, the merge bot's " +
				"departure note - is stored and read as a comment: " + grammarRequestRule + ".",
		},
	},
	"internal/dispatch/api/comment_delivery.go": {
		"server.answerCommentDelivery": {
			`itemblocks.Check("body", *input.Body)`: grammarBodyCheck,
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
		"server.requirementBlocksIn": {
			`s.typedBlocksIn(ctx, artifactID, "requirement", trees != nil, func(node *pmdoc.Node, id string, source blockTreeSource) { requirements = append(requirements, displaymodel.RequirementCoverage{BlockID: id, Text: blockWords(node)}) if trees != nil { sources = append(sources, source) } })`: grammarTypedBlockTexts,
		},
		"server.typedBlocksIn": {
			"pmdoc.ParseRendered(markdown, math)":                     grammarRenderParse,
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
			"registerText(entry, &entry.TextTree, entry.Text, entry.textMath)": "An entry's text: a block ask's is a copy of " +
				"its flat question (flatText), an agent decision's is its block rendered alone in the grammar of the " +
				"render that wrote it (textMath), and any other ask's question is request input.",
			"registerText(&entries[compatEntries[index]], &decisions[index].TextTree, decisions[index].Text, decisions[index].TextMath)": "A " +
				"decision's text in the old decisions list, kept for one release, read as its entry is: its block " +
				"rendered alone in the grammar of the render that wrote it (Decision.TextMath).",
		},
	},
	"internal/dispatch/api/definitions.go": {
		"shownText": {
			"grammar.ReadForDisplay(markdown, pmdoc.DisplayLatest)": "Draws a part's plain text, only to match a " +
				"selection in it, in the grammar its caller passes: the row's or the question's (definedText).",
		},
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
		"builtDisplayTree": {
			"grammar.DisplayJSONOf(sum, markdown, mode)": "Builds a slot's tree in the grammar the slot was registered " +
				"in, the grammar of the text it holds (displayTreeReader.registered).",
		},
		"judgedDisplayExact": {
			"pmdoc.DisplayExact(sum, markdown)": "The exact verdict of a textExact slot, which registers a priority's " +
				"description, request input: it tells an editor whether the Markdown may fill it, and the editor " +
				"writes it back as request input, which the input grammar reads.",
		},
		"graphNodeRead.shape": {
			"n.shapeTexts(reader, document, footnotes, prefixes)": "A graph node's texts, with whether the node is a " +
				"document's block as its parent says (graphDocumentBlock): such a block's text and pin are cut from a " +
				"stored version, in the grammar of that version; any other node's are unstamped (graphTextSource).",
		},
		"graphNodeRead.shapeTexts": {
			"registerGraphText(reader, n.GraphNode, mode, &n.Pin.TextTree, false, graphTextSource(footnotes.pin, withoutPrefix(pin.Text, prefixes.pin), document, n.FlatText, pin.TextMath))": "A " +
				"graph node's pin is the whole text it pins, never a head: a copy of a block ask's question draws as " +
				"every copy of it does, an answer part piece by piece, and any other pin with its source.",
			"registerGraphText(reader, n.GraphNode, mode, &n.TextTree, false, graphTextSource(footnotes.node, withoutPrefix(n.GraphNode.Text, prefixes.node), document, n.FlatText, n.GraphNode.TextMath))": "A " +
				"graph node's own text is its whole text, never a head: a copy of a block ask's question draws as every " +
				"copy of it does, an answer part piece by piece, and any other text with its source.",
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
			"registerGraphText(reader, node, graphTextMode(node), field, true, graphExcerptSource(node, excerpt, footnotes))": "An " +
				"excerpt may be a head of the node's text, so a block ask's question part excerpted draws as a head of " +
				"the row's flat question (askRef.head).",
		},
		"shapeDecisionLinks": {
			"links[index].To.shapeTexts(reader, true, graphFootnotes{}, graphPrefixes{})": "Every spec node a decision " +
				"link reaches is a document's block whose text decisionread reads from the block index beside the stamp " +
				"of the version it was cut from (TextMath), and the link names no parent to read that off, so it is " +
				"stated here; the link names no document the read parses, so no footnote or prefix is read for it.",
		},
		"graphExcerptSource": {
			"graphTextSource(footnotes, excerpt.Text, document, node.FlatText, excerpt.TextMath)": "An excerpt's source: " +
				"a document's block (graphDocumentBlock) read in the grammar of the version the excerpt was cut from " +
				"(TextMath), and else unstamped, flat where the node says its text is a block ask's flat text " +
				"(model.GraphNode.FlatText), request input otherwise.",
		},
		"shapedAsk.shape": {
			"reader.blockAskFields(document, *a.BlockID, &a.QuestionTree, a.Question, a.Options)": "A block ask's " +
				"question and options in an ask read are the row's copies of its block's flat text: each draws from " +
				"the document where its text there holds a formula and matches the row, and flat otherwise; a " +
				"document the ask's transition read as reading no math is passed as none.",
			"pmdoc.InputText(text.Text)": "A non-block ask's question and options are what openAsk or rewordAsk took, and " +
				"any ask's answer text and resolution reason are what the answerer or resolver sent; a block ask's " +
				"question and options draw from its block (treeField). An approval request's question holds the " +
				"server's prefix of document names, and " + grammarRequestRule + ".",
			"registerChosenLabels(reader, a.ID, a.InBlock(), a.BlockReadsMath, a.Answer)": "An ask read's answer's chosen " +
				"labels, by whether the ask row is a block ask (InBlock) and the math its document reads by the stamp " +
				"read with the ask (BlockReadsMath): a block ask's as copies of its options' flat text or from their " +
				"stored renderings, any other ask's as request input.",
		},
		"askAnswerReads": {
			"reader.textOf(&reads[index].TextTree, answers[index].Text, pmdoc.InputText)": "Each answer of a thread's ask, " +
				"its own text, is the answerer's words, request input; its chosen labels read apart.",
			"registerChosenLabels(reader, askID, block, nil, &reads[index])": "Each answer's chosen labels, by whether " +
				"the ask is a block ask as askAnswerReads' caller read it off the ask row; no read of the ask's document " +
				"here gives the math it reads (nil).",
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
			"registerGraphText(reader, row.Node, graphTextMode(row.Node), field, true, source)": "A references name is a " +
				"head of the node's text (itemExcerpt), so a block ask's own name draws as its question's head " +
				"(askRef.head).",
		},
		"registerHandoffText": {
			"pmdoc.InputText(text)": "Each string of a handoff's body is the text its sending agent wrote, request input.",
		},
		"newAskAnswerWithTree": {
			"reader.textOf(&read.TextTree, answer.Text, pmdoc.InputText)": "The answer an ask read or a search hit's ask " +
				"carries, its own text, is the answerer's words, request input.",
			"registerChosenLabels(reader, ask.ID, ask.InBlock(), ask.BlockReadsMath, read)": "The chosen labels of the " +
				"answer an ask read or a search hit's ask carries, by whether the ask row is a block ask (InBlock) and " +
				"the math its document reads by the stamp read with it (BlockReadsMath).",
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
	"internal/dispatch/api/duplicates.go": {
		"storedMarkdown": {
			"pmdoc.ParseWritten(text, nil)": "A spec text sent to the near-copy gate is request input being written: " +
				"the gate parses and renders it as the write's own parse would, in the input grammar.",
		},
	},
	"internal/dispatch/api/event_trees.go": {
		"attachEventTrees": {
			"reader.blockAsk(pmdoc.DisplayLatest, artifactID, blockID, question, options)": "An ask event's question " +
				"and options for a block ask carry the row's flat text; they draw as the ask read draws them, from " +
				"the document where the text there holds a formula and matches, and flat otherwise.",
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
			"sink.blockAsk(artifactID, *payload.BlockID, question, options)": "Hands a block ask's question and " +
				"options to the sink, which a reader draws through displayTreeReader.blockAsk and the cache store " +
				"keeps as the flat text they are (eventDisplayTexts).",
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
			"sink.chosen(payload.ID, block, *payload.Answer, paths)": "Hands the answer's chosen labels to the sink, whose " +
				"chosen a reader registers through chosenLabels (attachEventTrees), by whether the payload's ask is a " +
				"block ask (askEventTexts.InBlock): a block ask's labels draw as copies of its options' flat text, any " +
				"other ask's as request input.",
			"sink.chosen(payload.ID, block, *previous, paths)": "Hands the superseded answer's chosen labels to the sink, " +
				"read as the current answer's are, by whether the payload's ask is a block ask (askEventTexts.InBlock).",
		},
	},
	"internal/dispatch/api/going.go": {
		"goingRequest.texts": {
			"pmdoc.InputText(request.Words)": "A command-bar run's words are what the person typed, request input.",
		},
	},
	"internal/dispatch/api/graph_excerpt_comments.go": {
		"excerptWhole.read": {
			"grammar.ReadTaskFormComments(text)": "Reads the whole text an excerpt was cut from for its task-form " +
				"comments, in the grammar of the excerpt's own text (graphExcerptsHidden passes source.text.Grammar()).",
		},
		"drawExcerptComments": {
			"grammar.Cut().ReadTaskFormComments(drawn)": "Reads the cut for its task-form comments in the grammar of " +
				"its own text, as a cut.",
		},
		"excerptTreeWithout": {
			"grammar.DisplayJSONWithout(text.WithStandInDefinitions(source.labels).Markdown(), mode, hidden)": "Draws " +
				"an excerpt in its own text's grammar as a cut (pmdoc.Text.Grammar), with stand-in definitions of the " +
				"labels it calls and its hidden comments left out.",
			"grammar.DisplayJSONWithout(text.Markdown(), mode, hidden)": "Draws an excerpt in its own text's grammar " +
				"as a cut (pmdoc.Text.Grammar), with its hidden comments left out.",
		},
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
	"internal/dispatch/api/issue_as_of.go": {
		"server.tasksAtTheCut": {
			"pmdoc.CountTasksMarkdown(markdown, stamp)": grammarTaskCount,
		},
	},
	"internal/dispatch/api/issue_queries.go": {
		"server.readIssue": {
			"reader.textOf(&read.ComponentsReasonTree, read.Issue.Components.Reason, pmdoc.InputText)": "The reason an " +
				"issue touches no component is the text its writer typed for components mode none, request input.",
		},
	},
	"internal/dispatch/api/item_blocks.go": {
		"indexedBlocks": {
			"itemblocks.Split(stored.body)": "A comment's or a message's stored body, request input, split again as " +
				"its readers parse it to place its block rows; where a build of another grammar wrote the rows, the " +
				"counts or the hashes disagree and the item reads as not indexed until it is indexed again.",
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
			`itemblocks.Check("body", input.Body)`: grammarBodyCheck,
			"pmdoc.InputText(input.Body)": "An edited message's body is request input, which every reader of the stored " +
				"message reads in the input grammar.",
		},
	},
	"internal/dispatch/api/message_delivery.go": {
		"server.answerMessageDelivery": {
			`itemblocks.Check("body", *input.Body)`: grammarBodyCheck,
			"pmdoc.InputText(*input.Body)": "A session's reply body is its request input, stored as a message, which its " +
				"readers read in the input grammar.",
		},
	},
	"internal/dispatch/api/messages.go": {
		"validateCreateMessage": {
			`itemblocks.Check("body", input.Body)`: grammarBodyCheck,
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
		"parsePremortem": {
			"pmdoc.RenderingOutline(normalized, true)": "A math-stamped premortem version is cut into its sections at " +
				"the headings the math grammar's parser reads, the grammar its stamp names, so a heading line inside " +
				"a formula, a code block or an HTML block cuts none.",
		},
		"premortem.inInputGrammar": {
			"pmdoc.InputGrammarText(*at.text, stampMath)": "Each cut is read by its version's stamp and written into " +
				"the input grammar, the grammar every reader of the stored lens and risk texts reads them in; a cut " +
				"that grammar cannot hold is refused.",
		},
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
			"pmdoc.InputText(answer.Name).Cut()": "A reference target's name for a run, a lens, a risk, a constraint or a " +
				"lens kind is the head of that node's text (itemExcerpt), read as a cut: request input, and for a lens " +
				"kind's catalogue words, " + grammarRequestRule + ".",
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
			"pmdoc.Parse(text)": "Any other item block - a block of a comment's or a message's body, an API ask's part - " +
				"is request input, parsed as Parse reads a request's text so the quote is matched against what it draws.",
			"pmdoc.FlatText(text)": "A question or an option part of a block ask is its row's flat text, which draws in the " +
				"base grammar, so a reply's quote is matched against what the reader sees.",
			"flat.RenderingRead()": "A parse, not a registration: the quote is matched in the part parsed as its flat text " +
				"reads back.",
		},
	},
	"internal/dispatch/api/results.go": {
		"server.checkBlocksIn": {
			"pmdoc.ParseRendered(markdown, math)":                          grammarRenderParse,
			`s.typedBlockMarkdown(ctx, artifactID, "check", trees != nil)`: grammarTypedBlockTexts,
		},
		"server.checkBlockAttributes": {
			`s.typedBlocksIn(ctx, artifactID, "check", false, func(node *pmdoc.Node, id string, _ blockTreeSource) { if id == blockID { attributes = docs.CheckAttributesOf(node) } })`: grammarTypedBlockTexts,
		},
		"server.readIssueChecks": {
			"pmdoc.ServerText(row.Observed).Cut()": "A result derived from CI: ciObserved writes the run's conclusion, " +
				"GitHub's check-run title and summary cut to cievidence.OutputRunes, and the run's address, which no " +
				"request writes; it is read as a cut.",
			"pmdoc.InputText(row.Observed)": "A recorded result's observed text is what the recording request sent " +
				"(readResultRequest), whole.",
		},
	},
	"internal/dispatch/api/results_as_of.go": {
		"server.checkBlocksAtTheCut": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
			"s.versionAtTheCut(ctx, artifact.ID, true)":   grammarVersionTexts,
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
		"searchSnippetRead.tree": {
			"pmdoc.DisplaySearchSnippetJSON(read.cut, read.source, read.start, read.stop, read.mode, read.grammar, pmdoc.SearchSource{Text: deref(read.origin), WindowStart: read.windowStart, Pieces: read.pieces})": "Draws " +
				"a hit's snippet in the grammar its one read was given (scanSearchPage): a document hit's version's " +
				"stamp, a block ask's flat text, or the input grammar.",
			"pmdoc.DisplaySnippetJSON(read.cut.Markdown, read.start, read.stop, read.mode, read.grammar)": "Draws the " +
				"snippet alone, in the same grammar, where its origin could not be read.",
		},
		"scanSearchPage": {
			"pmdoc.SearchSnippet(headlineText, setBackInto, start, stop, mode, cutGrammar)": "Cuts each hit's snippet " +
				"in cutGrammar: a document hit's in its version's stamp, every other hit's in the input grammar, so the " +
				"cut keeps whole every formula the drawn snippet shows.",
			"unstampedText(headlineText, blockAsk)": "A non-document hit's one read: a block ask's hit text joins its flat " +
				"question, option labels and descriptions and chosen labels with the answer's own words, and its one read " +
				"is FlatText, the grammar of most of it; every other non-document hit is request " +
				"input.",
			"pmdoc.InputText(headlineText)": "A non-document hit's snippet is cut in the input grammar: request input, " +
				"and a block ask's hit, whose answer's words read in that grammar, so a snippet drawn from its pieces " +
				"cuts none of their formulas.",
			"pmdoc.StoredText(headlineText, stamp)": "A document hit's text is a stored version's markdown, read and cut by " +
				"that version's stamp.",
		},
	},
	"internal/dispatch/api/search_ask_snippets.go": {
		"blockAskSnippetTree": {
			`pmdoc.DisplaySearchPiecesJSON(snippet.cut, snippet.source, snippet.start, snippet.stop, snippet.mode, snippet.grammar, pmdoc.SearchSource{Text: strings.Join(hit.pieces, ""), WindowStart: snippet.windowStart, Pieces: hit.pieces}, reads)`: "Draws " +
				"a block ask hit's snippet from its pieces, each in its own reading (blockAskPieces.reads), the snippet " +
				"cut in its one read's grammar.",
		},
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
		"displayTreeReader.resolve": {
			"pmdoc.HeldDisplayExact(slot.key.Sum)": "The exact verdict of a textExact slot from the process's cache: it " +
				"is the input grammar's parse (DisplayExact), and only textExact slots, which register priority " +
				"descriptions, request input, ask for it.",
		},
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
	"internal/dispatch/api/v2_asks.go": {
		"server.completeAsksV2": {
			"askAnswerReads(rows[index].ID, rows[index].InBlock(), answers[rows[index].ID], reader)": grammarAnswerReads,
		},
	},
	"internal/dispatch/api/v2_documents.go": {
		"server.artifactRowsV2": {
			"reader.textOf(&approval.ReasonTree, approval.Reason, pmdoc.InputText)": "A document row's approval reason is " +
				"the latest review's reason, request input.",
			"pmdoc.RenderedText(*rows[index].Markdown, rows[index].math)": "The document's text as the document service " +
				"answers it (documentText) is renderer output, in the grammar of the render that wrote it.",
			"s.documentText(ctx, row.ID, include.blocks, !readsAsks(r))": grammarDocumentTextFlags,
		},
	},
	"internal/dispatch/api/v2_issues.go": {
		"server.getIssueV2": {
			"reader.textOf(&answer.ComponentsReasonTree, parts.issue.Components.Reason, pmdoc.InputText)": "The reason " +
				"an issue touches no component is the text its writer typed for components mode none, request input.",
		},
	},
	"internal/dispatch/api/write_advice.go": {
		"readDocumentBlocks": {
			"pmdoc.ParseRendered(markdown, math)": "Parses the document a write just stored in the grammar of the " +
				"render that wrote it (documentBlocksFor's math), where the write left no tree read back.",
		},
	},
	"internal/dispatch/architecture/importer.go": {
		"proseLineFeeds": {
			"text.Grammar().LoneCRLineFeeds(text.Markdown())": "Reads the line endings of a component's prose in its own " +
				"text's grammar (ServerText), the grammar every reader of the stored prose reads it in.",
			"pmdoc.ServerText(components[index].Prose)": "A component's prose at import is what a project's architecture " +
				"notes declare: no request writes it, and every reader reads it as unstamped text.",
		},
	},
	"internal/dispatch/decisionread/decisions.go": {
		"walker.version": {
			"pmdoc.ParseStoredRendering(*markdown, stamp)": grammarStampedParse,
		},
		"walker.changed": {
			"pmdoc.ParseStoredRendering(pmdoc.PieceMarkdown(*text), node.texts[row].Stamp)": grammarStampedParse,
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
	"internal/dispatch/docs/approval_carry.go": {
		"CarryUploadedApproval": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
		"approvedVersion": {
			"pmdoc.ParseStoredRendering(*stored, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/approval_carry_cases.go": {
		"changesAskAttributesAlone": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/ask_block_rendering.go": {
		"AskBlockRenderings": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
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
	"internal/dispatch/docs/ask_block_text.go": {
		"AskBlockWording": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
		"parsedBlockBody": {
			"pmdoc.ParseRenderedFragment(markdown, math, budget, held)": "Parses the render of a block's new text in " +
				"the grammar that render wrote (renderTreeWritingMath), so a formula the block already holds stays one.",
		},
		"verifyAskBlockRoundTrip": {
			"pmdoc.ParseRendered(markdown, math)": "Reads a rewritten block's render back in the grammar that render " +
				"wrote, as a version that records it is read.",
		},
	},
	"internal/dispatch/docs/ask_edit_sources.go": {
		"editedSources.parse": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/ask_lifecycle.go": {
		"Service.followVersion": {
			"pmdoc.ParseStoredRendering(latest.markdown, latest.rendererVersion)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/ask_option_keep.go": {
		"LostOptionWords": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/ask_text.go": {
		"Service.storedAskedText": {
			"pmdoc.ParseStoredRendering(stored.Markdown, stamp)": grammarStampedParse,
		},
		"Service.VersionAskedText": {
			"pmdoc.RenderingLineFeeds(markdown, pmdoc.StampReadsMath(stamp))": "Reads a stored version's line endings " +
				"in the grammar its stamp names, before the version is parsed by that stamp.",
			"pmdoc.ParseStoredRendering(lineFed, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/block_index.go": {
		"Service.storedVersionBlocks": {
			"pmdoc.ParseStoredRendering(stored, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/closed_version_blocks.go": {
		"closedVersionBlocks": {
			"pmdoc.ParseStoredRendering(stored, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/decision_cuts.go": {
		"decisionCuts": {
			"pmdoc.RenderingOutline(markdown, readMath)": "Cuts a version into its decision sections at the headings " +
				"its own grammar's parser reads, the grammar its stamp names or the one this build writes its " +
				"rendering in (readMath), never by what this build creates.",
		},
	},
	"internal/dispatch/docs/decision_sections.go": {
		"ReadDecisionsCensus": {
			"pmdoc.ParseStoredRendering(stored.Markdown, stored.Stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/docstest/newerversion/fixture.go": {
		"StoreNewerVersion": {
			"pmdoc.ParseRendering(markdown)": "A test fixture that stages a later build's version for tests; it serves " +
				"no reader.",
		},
	},
	"internal/dispatch/docs/edit_notices.go": {
		"serverStateOnly": {
			"pmdoc.ParseStoredRendering(before, beforeStamp)": grammarStampedParse,
			"pmdoc.ParseStoredRendering(after, afterStamp)":   grammarStampedParse,
		},
	},
	"internal/dispatch/docs/edits.go": {
		"applyOperation": {
			"pmdoc.ParseFragmentInto(op.Markdown, boundary.Holder.Type, budget, tree.node)": grammarWriteParse,
		},
		"insertInto": {
			"pmdoc.ParseFragmentInto(op.Markdown, parent, budget, tree.node)": grammarWriteParse,
		},
		"renderedInlineText": {
			"pmdoc.ParseInline(markdown, pmdoc.NewWriteBudget())": "A part of a quote, request input, read as a table " +
				"cell would show it, in the input grammar, to compare with the document's cell text.",
		},
		"readReplacementWith": {
			"pmdoc.ParseFragmentHolding(replacement, opensDocument(tree.node, r.From), pmdoc.NewWriteBudget(), tree.node)": "A " +
				"replace's with is the request's own Markdown, parsed in the input grammar it was written in, only to " +
				"decide which way the replacement goes.",
		},
		"inlineReplacement": {
			"pmdoc.ParseInlineHolding(markdown, budget, held)": grammarWriteParse,
		},
	},
	"internal/dispatch/docs/mutation.go": {
		"ReplacementRendering": {
			"pmdoc.ParseWrittenAsReplacement(markdown)": grammarWriteParse,
		},
		"VersionRenderingBlocks": {
			"pmdoc.RenderingLineFeeds(stored, pmdoc.StampReadsMath(stamp))": "Reads a stored version's line endings in " +
				"the grammar its stamp names, before the version is parsed by that stamp.",
			"pmdoc.ParseRenderingWithBlockIDs(lineFed, stamp, mint)": "Parses a stored version by its stamp, with the " +
				"ids the block route names its blocks by.",
		},
		"renderAgain": {
			"pmdoc.RenderingOf(stored, readMath)": "Renders a version's markdown again after reading it in the grammar " +
				"readMath names, its stamp's, so two renderings are compared in one grammar.",
		},
	},
	"internal/dispatch/docs/rebuild.go": {
		"Service.RebuildDocument": {
			"pmdoc.ParseStoredRendering(latest.markdown, latest.rendererVersion)": grammarStampedParse,
		},
	},
	"internal/dispatch/docs/reference_excerpts.go": {
		"versionTree": {
			"pmdoc.ParseRendered(markdown, math)": "Reads a render the server wrote back in the grammar that render wrote " +
				"(math), for the block pointers and the typed nodes the index writes.",
		},
	},
	"internal/dispatch/docs/task_progress.go": {
		"RecordTaskProgressMarkdown": {
			"pmdoc.CountTasksMarkdown(markdown, stamp)": grammarTaskCount,
		},
		"Service.countTaskProgress": {
			"pmdoc.CountTasksMarkdown(issue.markdown, issue.stamp)": grammarTaskCount,
		},
	},
	"internal/dispatch/docs/testhooks.go": {
		"Service.SeedStoredVersionForTest": {
			"pmdoc.CountTasksMarkdown(markdown, nil)": "A test hook that seeds a stored version checks that the seed's " +
				"task items count as an unstamped version's do; it serves no reader.",
		},
		"DocumentReadWeightForTest": {
			"pmdoc.Parse(markdown)": "A test hook that weighs a parse of a test's Markdown; it reads no stored text and " +
				"serves no reader.",
		},
	},
	"internal/dispatch/docs/tree.go": {
		"parseFragmentInput": {
			"pmdoc.ParseFragmentHolding(markdown, opensDocument, budget, live)": grammarWriteParse,
		},
		"parseWrittenReplacing": {
			"pmdoc.ParseWritten(markdown, live)": grammarWriteParse,
		},
		"askRefusalInstead": {
			"pmdoc.Parse(markdown)": "Markdown a write was refused for, the request's own, read again in the input " +
				"grammar it was written in to name an ask's refusal.",
		},
	},
	"internal/dispatch/graphcensus/sizing_replay.go": {
		"placeVersion": {
			"pmdoc.ParseStoredRendering(*markdown, stamp)": grammarStampedParse,
		},
		"replayedBlockText": {
			"pmdoc.ParseStoredRendering(text, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/itemblocks/bounds.go": {
		"Check": {
			"pmdoc.Parse(asTheReaderReadsIt)": "A body being written, request input, read again as the browser's own " +
				"reader reads it, in the input grammar, to find the card it draws (readerCopy).",
		},
	},
	"internal/dispatch/itemblocks/split.go": {
		"split": {
			"pmdoc.ParseWithSourceStarts(body)": "A comment's or a message's body, request input: its blocks are where " +
				"its readers' parse puts them, so it is split in the input grammar they read it in.",
		},
	},
	"internal/dispatch/pmdoc/pmdoctest/lone_cr.go": {
		"StoredTextReaders": {
			"pmdoc.Parse":                           grammarLoneCRReaders,
			"pmdoc.ParseRendering":                  grammarLoneCRReaders,
			"pmdoc.ParseWithSourceStarts(markdown)": grammarLoneCRReaders,
			`pmdoc.ParseRenderingWithBlockIDs(markdown, nil, func() string { minted++ return "minted-" + strconv.Itoa(minted) })`: grammarLoneCRReaders,
		},
		"RequireStoredWithoutLoneCR": {
			"pmdoc.Parse(want)": "A test helper's expected tree, Markdown the test wrote; it serves no reader.",
		},
	},
	"internal/dispatch/refs/blocks.go": {
		"versionBlockOffsets": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/refs/item_block_nodes.go": {
		"CurrentItemBlockText": {
			"itemblocks.Split(body)": grammarBodySplit,
		},
	},
	"internal/dispatch/refs/item_blocks.go": {
		"itemBodySource": {
			"itemblocks.Split(body)": grammarBodySplit,
		},
		"itemWindowText": {
			"itemblocks.Split(body)": grammarBodySplit,
		},
	},
	"internal/dispatch/refs/target_texts.go": {
		"messageBlockTexts": {
			"itemblocks.Split(body)": grammarBodySplit,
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
	"internal/dispatch/specform/extract.go": {
		"ExtractDocument": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
	},
	"internal/dispatch/texttrees/texttrees.go": {
		"appendStoredTree": {
			"pmdoc.DisplayTreeToStore(text, mode)": "The table's key holds no grammar, so a row may hold one reading of " +
				"a text only: the input grammar's, the grammar of text with no stamp, and only where CanStore admits " +
				"it; a reader asks for a row only in a grammar CanStore admits for that text.",
		},
	},
}
