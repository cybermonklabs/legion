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
	"regexp"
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
	// of a text a row may hold, or a function that wraps such a site (grammarWrapperOf).
	originConstructor grammarKind = iota
	// blockAskReference registers a copy of a block ask's text: askCopy with the askRef it passes,
	// chosenLabels for an answer's labels, blockAsk and blockAskFields for its question and options,
	// or a function that wraps such a site.
	blockAskReference
	// renderingReadCall takes a text's rendering read (pmdoc.Text.RenderingRead), which carries no
	// cut, so only a parse or a comparison may take it.
	renderingReadCall
	// rawGrammarChoice chooses a grammar outside pmdoc, or reads or parses markdown in one, with no
	// text's origin to carry the choice: a call of an exported function or method of pmdoc that takes
	// or returns a grammar (grammarSignatures) or reads in the input grammar it picks
	// (grammarInputReads), a pmdoc.RenderingRead literal that names its fields, a zero read or
	// grammar returned beside an error (grammarReturnedBesideError), a function of another package of
	// the module that parses markdown in a grammar it picks (grammarDecidingFunctions), a field of a
	// struct literal of the module that holds a grammar by its name (grammarFieldsOf), or a function
	// that wraps such a site.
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

// rank orders the kinds a wrapper can wrap, for the kind a function wrapping several takes: a copy of
// a block ask's text over a constructor, and a constructor over a raw choice.
func (kind grammarKind) rank() int {
	switch kind {
	case blockAskReference:
		return 2
	case originConstructor:
		return 1
	}
	return 0
}

var grammarOrigins = map[string]bool{"InputText": true, "ServerText": true, "FlatText": true, "RenderedText": true, "StoredText": true}

// grammarInputReads are the functions of pmdoc, by name, and the methods of its exported types, by
// Type.method, that read or parse markdown in a grammar they pick themselves - this build's input
// grammar - with no grammar in their signature, so the census cannot find them by signature as it
// finds every function and method that takes or returns one (grammarSignatures). A call of one
// reads its markdown as request input; a call of a method is read by the method's name, as every
// method of pmdoc is (grammarAmbiguousMethods). The census fails on a name here that is no exported
// function of pmdoc nor method of an exported type of it, or that its signature already finds.
var grammarInputReads = map[string]bool{
	"Parse": true, "ParseWithBlockIDs": true, "ParseRendering": true, "ParseWithSourceStarts": true,
	"ParseForWrite": true, "ParseWritten": true, "ParseWrittenAsReplacement": true, "ParseFragment": true,
	"ParseFragmentHolding": true, "ParseFragmentInto": true, "ParseInline": true, "ParseInlineHolding": true,
	"ParseContinuing": true, "ParseExchange": true, "ReadForDisplay": true, "DisplayJSON": true,
	"DisplayJSONOf": true, "DisplayJSONWithout": true, "DisplayTreeToStore": true, "PutStoredDisplayTree": true,
	"DisplayExact": true, "HeldDisplayExact": true, "FindQuote": true, "QuoteFinder.Find": true,
	"QuoteFinder.FindListItem": true, "QuoteFinder.FindPlain": true, "QuoteFinder.FindSpelling": true,
	"QuoteFinder.FindWritten": true,
}

// grammarParameterNames are the names pmdoc's exported functions and methods give a bool or *int
// parameter that chooses a grammar: a math flag, flat, a version's stamp, or whether the document a
// textblock stands in holds a formula. A bool or a *int is a grammar by its name, never by its type
// alone, as a quote's occurrence is a *int too; a RenderingRead, a DisplayGrammar or a pmdoc.Text is
// one by its type. A bool or *int field of a struct type of the module is one by these names too, but
// holds (grammarFieldsOf).
var grammarParameterNames = map[string]bool{
	"math": true, "readMath": true, "storedMath": true, "renderingMath": true, "previousMath": true,
	"otherMath": true, "stampMath": true, "flat": true, "stamp": true, "rendererVersion": true,
	"holds": true,
}

// grammarOtherParameterNames are the names pmdoc's exported API gives a bool or *int parameter that
// chooses no grammar, with what each chooses. The census fails on an exported parameter of either
// type that neither list names, so a new parameter is weighed before the scope can drift, and on a
// name of either list that no such parameter has.
var grammarOtherParameterNames = map[string]string{
	"after":         "places an insertion or a move after its target rather than before",
	"cell":          "whether a formula's source is spelled for a table cell",
	"checked":       "the state a task item is set to",
	"creatable":     "whether a test hook stages a block as one this build creates",
	"halves":        "whether a block replacement's read-back keeps the two halves of the textblock it lands in",
	"near":          "the offset a quote's occurrence is sought near",
	"occurrence":    "which occurrence of a quote or a heading is meant",
	"opensDocument": "whether a written fragment opens its document, so may open with front matter",
	"value":         "the value a generated block view sets its attribute to",
}

// grammarAmbiguousMethods are the names of methods of pmdoc.DisplayGrammar or pmdoc.RenderingRead,
// or of methods that take a grammar or read in the input grammar (grammarInputReads), that another
// type of pmdoc or of the module declares too, with why the census leaves their calls unkeyed: with
// no types it reads a method call by its name (grammarSiteAt), and a name two types share would key
// the other type's calls. A wrapper method of the module is read so too: where another method of
// its package shares its name its callers go unkeyed (grammarUnkeyedWrappers), and where only a type
// of another package does, its callers in other packages go unkeyed, which no list names - a limit
// of the census (TestEveryTextOriginIsOnTheGrammarCensus). The census fails on such a name of pmdoc's
// that it does not list, and on a listed name no other type shares any longer.
var grammarAmbiguousMethods = map[string]string{
	"Cut": "pmdoc.Text.Cut cuts a text in its own origin; a grammar is cut only after a site that is keyed " +
		"chose it (DisplayRenderingGrammar, FlatTextRead)",
	"Find": "pmdoc.QuoteFinder.Find is FindSpelling without the spelling (find.go), and FindSpelling's calls " +
		"are keyed; specgraph's and spec-check's code readers and citebody.Body have Find methods too, which " +
		"read no markdown",
	"Grammar": "pmdoc.Text.Grammar hands on the grammar of the text's own origin, and a RenderingRead's " +
		"Grammar a read a keyed site chose",
	"LineFeeds": "pmdoc.Text.LineFeeds reads a text's line endings in its own origin",
	"Parse": "goldmark's parsers inside pmdoc and parsers of other packages have Parse methods too; a " +
		"RenderingRead is parsed only after a keyed site chose it (FlatTextRead, Text.RenderingRead)",
}

// grammarUnkeyedWrappers are the methods that wrap a site (grammarWrapperOf) whose name another type
// of their package gives a method too, by package directory and name, with why their callers go
// unkeyed: by name the census would key every call of the other types' methods. The census fails on
// such a method it does not list, and on a listed one that no longer is one.
var grammarUnkeyedWrappers = map[string]string{
	"internal/dispatch/api read": "excerptWhole.read draws an excerpt's task-form comments in the grammar its " +
		"caller passes, and its one caller, drawExcerptComments, is a wrapper keyed at its own callers",
	"internal/dispatch/docs holds": "latestVersionRow.holds compares a rendering with the newest version in the " +
		"grammar its caller passes; its callers pass the math their own read or stamp answered",
	"internal/dispatch/docs readLive": "versionMatch.readLive matches live blocks in the grammar of the live " +
		"read, and its one caller, closedVersionBlocks, is a wrapper keyed at its own callers",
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
// refused call, a call no entry lists, an entry with no reason, an entry no call answers, and a
// problem the census found in its own lists against pmdoc's API and the module's wrappers.
func grammarCensusFindings(sources []moduleSource, census map[string]map[string]map[string]string) []string {
	module := grammarModuleOf(sources)
	findings := slices.Clone(module.problems)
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
// by its directory in packages/envoy; pmdoc's exported functions and methods that take or return a
// grammar (grammarSignatures); every type the census reads that holds a pmdoc.Text, by directory
// and name (grammarHoldsText); every function and method the census reads whose results hold one,
// by name and directory; every function, method and function literal held in a struct field that
// wraps a site (grammarWrapperOf); the receivers of each method name each package declares, by
// directory; the fields of its struct types that hold a grammar by their name, by directory
// (grammarFieldsOf); and the problems the census found in its own lists. A call of such a helper
// chooses or hands on a text's origin as a constructor's does, its arguments - a block flag among
// them - in the constructor's place, and a call of a wrapper passes on what decides its site, so
// each such call is a site as a constructor's is. They are read from the sources themselves, so a
// helper or a wrapper added tomorrow is a site at its first call.
type grammarModule struct {
	names          map[string]string
	signatures     *grammarSignatures
	carriers       map[string]map[string]bool
	functions      map[string]map[string]bool
	methods        map[string]map[string]bool
	wrappers       map[string]map[string]grammarWrapper
	wrapperMethods map[string]map[string]grammarWrapper
	wrapperFields  map[string]map[string]grammarWrapper
	receivers      map[string]map[string][]string
	fields         map[string]map[string]bool
	problems       []string
}

// grammarModuleOf is the module sources make. A type holds a text where a field, an element or a
// result of it does, so the types are read again until a pass finds no new one, and so are the
// wrappers (grammarFindWrappers).
func grammarModuleOf(sources []moduleSource) grammarModule {
	module := grammarModule{
		names: map[string]string{}, signatures: &grammarSignatures{}, carriers: map[string]map[string]bool{},
		functions: map[string]map[string]bool{}, methods: map[string]map[string]bool{},
		wrappers: map[string]map[string]grammarWrapper{}, wrapperMethods: map[string]map[string]grammarWrapper{},
		wrapperFields: map[string]map[string]grammarWrapper{}, receivers: map[string]map[string][]string{},
		fields: map[string]map[string]bool{},
	}
	var pmdocFiles []*ast.File
	for _, source := range sources {
		file, under := strings.CutPrefix(filepath.ToSlash(source.path), grammarSourcePrefix)
		if !under {
			continue
		}
		module.names[path.Dir(file)] = source.file.Name.Name
		if path.Dir(file) == grammarPmdocDir {
			pmdocFiles = append(pmdocFiles, source.file)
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
		dir := scopes[index].dir
		for _, field := range grammarFieldsOf(parsed) {
			addGrammarName(module.fields, dir, field)
		}
		for _, declared := range parsed.Decls {
			held = append(held, grammarHeldLiterals(declared, scopes[index])...)
			function, ok := declared.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if receiver := grammarReceiverName(function); receiver != "" {
				if module.receivers[dir] == nil {
					module.receivers[dir] = map[string][]string{}
				}
				module.receivers[dir][function.Name.Name] = append(module.receivers[dir][function.Name.Name], receiver)
			}
			if !grammarFieldsHoldText(function.Type.Results, scopes[index]) {
				continue
			}
			if function.Recv == nil {
				addGrammarName(module.functions, dir, function.Name.Name)
			} else {
				addGrammarName(module.methods, function.Name.Name, dir)
			}
		}
	}
	*module.signatures = grammarSignaturesOf(pmdocFiles, module.receivers)
	grammarFindWrappers(module, files, scopes, held)
	module.problems = append(slices.Clone(module.signatures.problems), grammarUnkeyedWrapperProblems(module)...)
	return module
}

// grammarFindWrappers records in module every function, method and held function literal of files
// that wraps a site (grammarWrapperOf). A function wraps a site where the site it holds is a call of
// another wrapper, so the functions are read again until a pass records nothing new; a pass after
// the first reads only the packages whose wrappers the last one changed and the packages that
// import them, since only their calls can name a changed wrapper, and every package after a pass
// that changed a method of an exported name, which a call of any package may name (grammarSiteAt).
func grammarFindWrappers(module grammarModule, files []*ast.File, scopes []grammarScope, held []grammarHeldLiteral) {
	var changed map[string]bool
	exported := false
	reads := func(scope grammarScope) bool {
		return changed == nil || exported || changed[scope.dir] || slices.ContainsFunc(slices.Collect(maps.Values(scope.imports)), func(dir string) bool {
			return changed[dir]
		})
	}
	for first := true; first || len(changed) > 0; first = false {
		changing, exporting := map[string]bool{}, false
		for index, parsed := range files {
			scope := scopes[index]
			if !reads(scope) {
				continue
			}
			for _, declared := range parsed.Decls {
				function, ok := declared.(*ast.FuncDecl)
				if !ok || function.Body == nil || function.Type.Params.NumFields() == 0 {
					continue
				}
				name := function.Name.Name
				outer, inner, helpers, wrappers := scope.dir, name, module.functions, module.wrappers
				if function.Recv != nil {
					outer, inner, helpers, wrappers = name, scope.dir, module.methods, module.wrapperMethods
				}
				if helpers[outer][inner] {
					continue
				}
				wrapper, wraps := grammarWrapperOf(function.Type.Params, function.Body, scope, grammarClosures(function, scope))
				if wraps && setGrammarWrapper(wrappers, outer, inner, wrapper) {
					changing[scope.dir] = true
					exporting = exporting || function.Recv != nil && token.IsExported(name)
				}
			}
		}
		for _, holding := range held {
			if !reads(holding.scope) {
				continue
			}
			wrapper, wraps := grammarWrapperOf(holding.literal.Type.Params, holding.literal.Body, holding.scope,
				grammarClosures(holding.declared, holding.scope))
			if wraps && setGrammarWrapper(module.wrapperFields, holding.field, holding.scope.dir, wrapper) {
				changing[holding.scope.dir] = true
			}
		}
		changed, exported = changing, exporting
	}
}

// grammarWrapper is what a function that wraps a site passes on to it: the kind of the site; the
// indexes of the parameters, of any type, whose argument reaches a grammar argument of pmdoc - a math
// flag, a stamp, a read, a grammar or a text - directly or through another wrapper; and the indexes
// of the flags, bool or *bool parameters, that decide the site otherwise: named in a constructor's,
// a copy's or a helper's call, or in the condition of a branch that decides it.
type grammarWrapper struct {
	kind    grammarKind
	grammar []int
	flags   []int
}

// merged is wrapper with what other adds: other's kind where it ranks higher, and its parameters.
func (wrapper grammarWrapper) merged(other grammarWrapper) grammarWrapper {
	if other.kind.rank() > wrapper.kind.rank() {
		wrapper.kind = other.kind
	}
	wrapper.grammar = grammarIndexes(wrapper.grammar, other.grammar)
	wrapper.flags = slices.DeleteFunc(grammarIndexes(wrapper.flags, other.flags), func(index int) bool {
		return slices.Contains(wrapper.grammar, index)
	})
	return wrapper
}

// grammarIndexes is the sorted union of two sets of indexes.
func grammarIndexes(some, more []int) []int {
	union := slices.Concat(some, more)
	slices.Sort(union)
	return slices.Compact(union)
}

// setGrammarWrapper records that inner under outer in wrappers wraps a site as wrapper says, and
// reports whether that is news: a wrapper not yet recorded, or a kind or a parameter it was not
// recorded with.
func setGrammarWrapper(wrappers map[string]map[string]grammarWrapper, outer, inner string, wrapper grammarWrapper) bool {
	if was, known := wrappers[outer][inner]; known {
		wrapper = was.merged(wrapper)
		if wrapper.kind == was.kind && slices.Equal(wrapper.grammar, was.grammar) && slices.Equal(wrapper.flags, was.flags) {
			return false
		}
	}
	if wrappers[outer] == nil {
		wrappers[outer] = map[string]grammarWrapper{}
	}
	wrappers[outer][inner] = wrapper
	return true
}

// grammarUnkeyedWrapperProblems are the problems of grammarUnkeyedWrappers against module: a method
// that wraps a site and shares its name with another method of its package that the list does not
// name, and a listed one that no longer is one.
func grammarUnkeyedWrapperProblems(module grammarModule) []string {
	var problems []string
	for name, dirs := range module.wrapperMethods {
		for dir := range dirs {
			receivers := module.receivers[dir][name]
			if _, listed := grammarUnkeyedWrappers[dir+" "+name]; len(receivers) > 1 && !listed {
				problems = append(problems, fmt.Sprintf("`%s` in `%s` wraps a site, and %s each declare a method of "+
					"that name, so the census cannot key its callers by name. Rename it, or list it in "+
					"grammarUnkeyedWrappers with why its callers may go unkeyed.", name, dir, strings.Join(receivers, ", ")))
			}
		}
	}
	for listed := range grammarUnkeyedWrappers {
		dir, name, _ := strings.Cut(listed, " ")
		if _, wraps := module.wrapperMethods[name][dir]; !wraps || len(module.receivers[dir][name]) < 2 {
			problems = append(problems, fmt.Sprintf("grammarUnkeyedWrappers lists `%s`, which is no method that wraps "+
				"a site and shares its name with another method of its package: delete it, so its callers are keyed.", listed))
		}
	}
	return problems
}

// grammarHeldLiteral is a function literal held in a struct field - set by its name in a composite
// literal, or assigned to it through a selector - with the declaration it stands in and the scope
// of its file. A call through the field calls the literal, so where the literal wraps a site the
// call is a site, as a call of a declared wrapper is.
type grammarHeldLiteral struct {
	field    string
	literal  *ast.FuncLit
	declared ast.Decl
	scope    grammarScope
}

// grammarHeldLiterals are the function literals with a parameter that declared, in a file of scope,
// holds in a struct field (grammarHeldLiteral).
func grammarHeldLiterals(declared ast.Decl, scope grammarScope) []grammarHeldLiteral {
	var held []grammarHeldLiteral
	hold := func(field string, value ast.Expr) {
		if literal, ok := value.(*ast.FuncLit); ok && literal.Type.Params.NumFields() > 0 {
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

// grammarSignatures is what the census reads of pmdoc's own exported declarations, as it cannot
// type-check the module and follow a call into pmdoc: each exported function that takes or returns
// a grammar, by name, with the indexes of its grammar parameters (grammarParameterOf); each exported
// method of an exported type that takes a grammar, whose receiver is a DisplayGrammar or a
// RenderingRead, or that reads in the input grammar it picks (grammarInputReads), the grammar it
// reads in, by name; the names among those methods that another type declares too, with those
// types; and the problems the census found in its lists against them.
type grammarSignatures struct {
	functions map[string][]int
	methods   map[string]grammarMethod
	ambiguous map[string][]string
	problems  []string
}

// grammarMethod is a method of pmdoc the census keys by its name: the indexes of its grammar
// parameters, and whether its receiver is a grammar it reads in.
type grammarMethod struct {
	grammar  []int
	receiver bool
}

// grammarTypes are pmdoc's types that are a grammar whatever a parameter of one is named.
var grammarTypes = map[string]bool{"RenderingRead": true, "DisplayGrammar": true, "Text": true}

// grammarParameterOf says how a value of type typ may be a grammar: by its type, written in pmdoc -
// a RenderingRead, a DisplayGrammar or a Text, or a pointer to or a slice of one - or by its name,
// as a bool or a *int may be, a parameter of pmdoc or a field of the module (grammarFieldsOf).
func grammarParameterOf(typ ast.Expr) (byType, byName bool) {
	switch typ := typ.(type) {
	case *ast.Ident:
		return grammarTypes[typ.Name], typ.Name == "bool"
	case *ast.StarExpr:
		if named, ok := typ.X.(*ast.Ident); ok && (named.Name == "int" || named.Name == "bool") {
			return false, true
		}
		byType, _ = grammarParameterOf(typ.X)
	case *ast.ArrayType:
		byType, _ = grammarParameterOf(typ.Elt)
	case *ast.Ellipsis:
		byType, _ = grammarParameterOf(typ.Elt)
	}
	return byType, false
}

// grammarFieldsOf are the fields, as Type.field, of the struct types parsed declares, at its top
// level or in a function, that hold a grammar by their name: a bool or a *int named on
// grammarParameterNames, as a parameter of pmdoc is. A literal of such a type that names the field
// is a site, keyed by the field and its value (grammarSiteAt).
func grammarFieldsOf(parsed *ast.File) []string {
	var fields []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		spec, ok := node.(*ast.TypeSpec)
		if !ok {
			return true
		}
		structure, ok := spec.Type.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range structure.Fields.List {
			if _, byName := grammarParameterOf(field.Type); !byName {
				continue
			}
			for _, name := range field.Names {
				// holds names a grammar only as pmdoc's WithFormula parameter.
				if grammarParameterNames[name.Name] && name.Name != "holds" {
					fields = append(fields, spec.Name.Name+"."+name.Name)
				}
			}
		}
		return true
	})
	return fields
}

// grammarSignaturesOf reads the grammarSignatures of files, pmdoc's sources, against receivers, the
// methods the census reads by package, and the census's lists of parameter names, input reads and
// ambiguous methods.
func grammarSignaturesOf(files []*ast.File, receivers map[string]map[string][]string) grammarSignatures {
	signatures := grammarSignatures{functions: map[string][]int{}, methods: map[string]grammarMethod{}, ambiguous: map[string][]string{}}
	named := map[string]bool{}
	exported := map[string]bool{}
	bySignature := map[string]bool{}
	others := map[string][]string{}
	for _, parsed := range files {
		for _, declared := range parsed.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name, receiver := function.Name.Name, grammarReceiverName(function)
			public := token.IsExported(name) && (function.Recv == nil || token.IsExported(receiver))
			var grammar []int
			index := 0
			for _, field := range function.Type.Params.List {
				byType, byName := grammarParameterOf(field.Type)
				for at := range max(len(field.Names), 1) {
					parameter := ""
					if len(field.Names) > 0 {
						parameter = field.Names[at].Name
					}
					_, other := grammarOtherParameterNames[parameter]
					switch {
					case byType:
						grammar = append(grammar, index)
					case !byName || !public || parameter == "" || parameter == "_":
					case grammarParameterNames[parameter]:
						named[parameter] = true
						grammar = append(grammar, index)
					case other:
						named[parameter] = true
					default:
						signatures.problems = append(signatures.problems,
							grammarUnlistedParameter(grammarDeclName(function), parameter, grammarCall(field.Type)))
					}
					index++
				}
			}
			declaredName := grammarDeclName(function)
			if public {
				exported[declaredName] = true
			}
			switch {
			case function.Recv == nil && public:
				returns := function.Type.Results != nil && slices.ContainsFunc(function.Type.Results.List, func(field *ast.Field) bool {
					result, ok := field.Type.(*ast.Ident)
					return ok && (result.Name == "RenderingRead" || result.Name == "DisplayGrammar")
				})
				if len(grammar) > 0 || returns {
					signatures.functions[name] = grammar
				}
			case function.Recv != nil:
				reads := receiver == "RenderingRead" || receiver == "DisplayGrammar"
				signed := len(grammar) > 0 || reads
				if public && signed {
					bySignature[declaredName] = true
				}
				if !public || !signed && !grammarInputReads[declaredName] {
					others[name] = append(others[name], receiver)
					continue
				}
				method := signatures.methods[name]
				method.grammar = grammarIndexes(method.grammar, grammar)
				method.receiver = method.receiver || reads
				signatures.methods[name] = method
			}
		}
	}
	for name := range signatures.methods {
		sharing := others[name]
		for dir, names := range receivers {
			for _, receiver := range names[name] {
				sharing = append(sharing, dir+"."+receiver)
			}
		}
		if len(sharing) > 0 {
			slices.Sort(sharing)
			signatures.ambiguous[name] = sharing
			delete(signatures.methods, name)
		}
	}
	for name, sharing := range signatures.ambiguous {
		if _, listed := grammarAmbiguousMethods[name]; !listed {
			signatures.problems = append(signatures.problems, fmt.Sprintf("pmdoc's method `%s` reads in a grammar or takes one, "+
				"and %s declare a method of that name too, so the census cannot tell their calls apart by name. "+
				"Rename one, or list it in grammarAmbiguousMethods with why its calls may go unkeyed.", name,
				strings.Join(sharing, ", ")))
		}
	}
	for name := range grammarAmbiguousMethods {
		if _, ambiguous := signatures.ambiguous[name]; !ambiguous {
			signatures.problems = append(signatures.problems, fmt.Sprintf("grammarAmbiguousMethods lists `%s`, which is no "+
				"grammar method of pmdoc whose name another type shares: delete it, so its calls are keyed.", name))
		}
	}
	for name := range grammarInputReads {
		_, signed := signatures.functions[name]
		switch {
		case !exported[name]:
			signatures.problems = append(signatures.problems, fmt.Sprintf("grammarInputReads lists `%s`, which is no "+
				"exported function of pmdoc nor method of an exported type of it: delete it.", name))
		case signed || bySignature[name]:
			signatures.problems = append(signatures.problems, fmt.Sprintf("grammarInputReads lists `%s`, which takes or "+
				"returns a grammar or reads in one, so the census finds it by its signature: delete it from the list.", name))
		}
	}
	for _, list := range []map[string]bool{grammarParameterNames, grammarOtherParameterNameSet()} {
		for name := range list {
			if !named[name] {
				signatures.problems = append(signatures.problems, fmt.Sprintf("the census's parameter names list `%s`, "+
					"which no exported bool or *int parameter of pmdoc is named: delete it.", name))
			}
		}
	}
	return signatures
}

// grammarUnlistedParameter is what the census says of a parameter of pmdoc's function, of type typ,
// whose name neither list of names holds.
func grammarUnlistedParameter(function, parameter, typ string) string {
	return fmt.Sprintf("pmdoc's `%s` takes `%s %s`, a name neither grammarParameterNames nor "+
		"grammarOtherParameterNames lists. Decide whether it chooses a grammar - a math flag, flat or a stamp - "+
		"and list it where that is said, so the census keys or leaves its calls by what it is.", function, parameter, typ)
}

// grammarOtherParameterNameSet is the set of names grammarOtherParameterNames lists.
func grammarOtherParameterNameSet() map[string]bool {
	set := map[string]bool{}
	for name := range grammarOtherParameterNames {
		set[name] = true
	}
	return set
}

// grammarDeclName is a function's name as pmdoc's code names it: Type.method for a method.
func grammarDeclName(function *ast.FuncDecl) string {
	if receiver := grammarReceiverName(function); receiver != "" {
		return receiver + "." + function.Name.Name
	}
	return function.Name.Name
}

// grammarReceiverName is the name of the type a method is declared on, its pointer and its type
// parameters left out, and empty for a function.
func grammarReceiverName(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return ""
	}
	receiver := function.Recv.List[0].Type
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
		return named.Name
	}
	return ""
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
// imports by the name it gives it, the names it gives every package it imports, and the module.
type grammarScope struct {
	dir      string
	pmdoc    string
	imports  map[string]string
	packages map[string]bool
	module   grammarModule
}

// grammarScopeOf is the scope of parsed, the file at file in packages/envoy. A package outside the
// module is named by its path's last element, or the one before a major version's: the census needs
// the names only to read `time.After` as no method of the module's, so a guess at a package that
// names itself otherwise costs it only such a read.
func grammarScopeOf(file string, parsed *ast.File, module grammarModule) grammarScope {
	scope := grammarScope{dir: path.Dir(file), imports: map[string]string{}, packages: map[string]bool{}, module: module}
	for _, spec := range parsed.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		dir, inModule := strings.CutPrefix(imported, grammarModulePath+"/")
		name := ""
		switch {
		case spec.Name != nil:
			name = spec.Name.Name
		case inModule && module.names[dir] != "":
			name = module.names[dir]
		default:
			elements := strings.Split(imported, "/")
			name = elements[len(elements)-1]
			if len(elements) > 1 && grammarMajorVersion.MatchString(name) {
				name = elements[len(elements)-2]
			}
			name, _, _ = strings.Cut(name, ".")
			name = strings.ReplaceAll(name, "-", "")
		}
		scope.packages[name] = true
		if !inModule {
			continue
		}
		scope.imports[name] = dir
		if dir == grammarPmdocDir {
			scope.pmdoc = name
		}
	}
	return scope
}

// grammarMajorVersion matches the last element of a path that names a major version of a module.
var grammarMajorVersion = regexp.MustCompile(`^v[0-9]+$`)

// grammarSites is every call of parsed, the file at file in packages/envoy, that the census holds
// to an entry or refuses.
func grammarSites(file string, parsed *ast.File, module grammarModule) []grammarSite {
	scope := grammarScopeOf(file, parsed, module)
	var sites []grammarSite
	for _, declared := range parsed.Decls {
		function := grammarCensusFunction(declared)
		grammarWalk(declared, scope, grammarClosures(declared, scope), func(found grammarFound, _ []ast.Node) {
			sites = append(sites, grammarSite{kind: found.kind, file: file, function: function, call: grammarKey(found.keyed)})
		})
	}
	return sites
}

// grammarFound is a site the census finds: its kind, the node its call is keyed by, the call itself
// where the site is the function of one, and what decides it, for a wrapper of it to pass on
// (grammarWrapperOf): the indexes of the arguments a parameter of any type decides it by, those only
// a flag decides it by, whether the receiver of its method is the grammar it reads in, and whether a
// flag named anywhere in its call decides it, as for a constructor, a copy of a block ask's text or
// a helper.
type grammarFound struct {
	kind     grammarKind
	keyed    ast.Node
	call     *ast.CallExpr
	grammar  []int
	flags    []int
	receiver bool
	anywhere bool
}

// arguments are the arguments of found's call at indexes, and, where receiver says so, the receiver
// of its method if found reads in it.
func (found grammarFound) arguments(indexes []int, receiver bool) []ast.Expr {
	if found.call == nil {
		return nil
	}
	var arguments []ast.Expr
	for _, at := range indexes {
		if at < len(found.call.Args) {
			arguments = append(arguments, found.call.Args[at])
		}
	}
	if selector, ok := found.call.Fun.(*ast.SelectorExpr); ok && receiver && found.receiver {
		arguments = append(arguments, selector.X)
	}
	return arguments
}

// grammarWalk calls visit with every site under root, in a file of scope, and the ancestors under
// root of the node it was found at. closures are the function literals root binds to a name that
// wrap a site (grammarClosures).
func grammarWalk(root ast.Node, scope grammarScope, closures map[string]grammarWrapper, visit func(found grammarFound, stack []ast.Node)) {
	var stack []ast.Node
	ast.Inspect(root, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if found, ok := grammarSiteAt(node, stack, scope, closures); ok {
			visit(found, stack)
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

// grammarSiteAt is the site node is, in a file of scope, where stack holds node's ancestors and
// closures the wrappers its declaration binds to a name. With no types the census reads a method
// call by its name alone, whatever type its receiver has: a method of pmdoc whose name no other type
// shares (grammarSignatures); a method that returns a text, of the package or, where its name is
// exported, of another; a method or a field of the package that wraps a site and is called, whose
// name no other method of the package shares (grammarUnkeyedWrappers); and a method of another
// package that wraps a site and is called, where its name is exported and no other type of the
// packages the census reads declares a method of that name (grammarOnlyWrapperMethod). So a call
// through an interface is keyed where its method's name is read so, and the census follows no
// interface to the types that implement it, nor a method value to its calls, nor reflection
// (TestEveryTextOriginIsOnTheGrammarCensus). A field a composite literal names is a site where the
// literal's type is a struct type of the package that holds a grammar in that field
// (grammarFieldsOf); it takes no argument, so it makes a function a wrapper only through a branch
// that decides it (grammarChoiceFlags).
func grammarSiteAt(node ast.Node, stack []ast.Node, scope grammarScope, closures map[string]grammarWrapper) (grammarFound, bool) {
	var parent ast.Node
	if len(stack) > 0 {
		parent = stack[len(stack)-1]
	}
	called, _ := parent.(*ast.CallExpr)
	if called != nil && called.Fun != node {
		called = nil
	}
	found := func(kind grammarKind, wrapper grammarWrapper, anywhere bool) (grammarFound, bool) {
		return grammarFound{
			kind: kind, keyed: grammarCallOf(node, stack), call: called, grammar: wrapper.grammar, flags: wrapper.flags, anywhere: anywhere,
		}, true
	}
	switch node := node.(type) {
	case *ast.SelectorExpr:
		name := node.Sel.Name
		if receiver, ok := node.X.(*ast.Ident); ok {
			if scope.pmdoc != "" && receiver.Name == scope.pmdoc {
				return grammarPmdocSite(node, parent, called, stack, scope)
			}
			// A local name can shadow an imported package's, as a variable text does package text, so a
			// selector of a module package's name that names none of its helpers is read on as a
			// method's; one of another package's name is read as that package's.
			if dir, imported := scope.imports[receiver.Name]; imported {
				if scope.module.functions[dir][name] {
					return found(originConstructor, grammarWrapper{}, true)
				}
				if wrapper, wraps := scope.module.wrappers[dir][name]; wraps {
					return found(wrapper.kind, wrapper, false)
				}
				if grammarDecidingFunctions[dir][name] {
					return found(rawGrammarChoice, grammarWrapper{}, false)
				}
			} else if scope.packages[receiver.Name] {
				return grammarFound{}, false
			}
		}
		if name == "RenderingRead" {
			return found(renderingReadCall, grammarWrapper{}, false)
		}
		if method, signed := scope.module.signatures.methods[name]; signed {
			site, _ := found(rawGrammarChoice, grammarWrapper{grammar: method.grammar}, false)
			site.receiver = method.receiver
			return site, true
		}
		declaring := scope.module.methods[name]
		switch {
		case scope.dir == grammarAPIDir && grammarAskReferences[name]:
			return found(blockAskReference, grammarWrapper{}, true)
		case declaring[scope.dir] || token.IsExported(name) && len(declaring) > 0:
			return found(originConstructor, grammarWrapper{}, true)
		case called == nil:
			return grammarFound{}, false
		}
		if wrapper, wraps := scope.module.wrapperMethods[name][scope.dir]; wraps && len(scope.module.receivers[scope.dir][name]) < 2 {
			return found(wrapper.kind, wrapper, false)
		}
		if wrapper, wraps := scope.module.wrapperFields[name][scope.dir]; wraps {
			return found(wrapper.kind, wrapper, false)
		}
		if wrapper, wraps := grammarOnlyWrapperMethod(scope.module, name); wraps && token.IsExported(name) {
			return found(wrapper.kind, wrapper, false)
		}
	case *ast.KeyValueExpr:
		field, named := node.Key.(*ast.Ident)
		literal, held := parent.(*ast.CompositeLit)
		if !named || !held {
			return grammarFound{}, false
		}
		// A grammar field's name is unexported, so only a literal of its own package, which names the
		// type bare, sets it.
		if typ, ok := literal.Type.(*ast.Ident); ok && scope.module.fields[scope.dir][typ.Name+"."+field.Name] {
			return grammarFound{kind: rawGrammarChoice, keyed: node}, true
		}
	case *ast.Ident:
		var wrapper grammarWrapper
		kind, site, anywhere := originConstructor, scope.module.functions[scope.dir][node.Name], true
		if !site {
			wrapper, site = scope.module.wrappers[scope.dir][node.Name]
			kind, anywhere = wrapper.kind, false
		}
		if !site {
			wrapper, site = closures[node.Name]
			kind, anywhere = wrapper.kind, false
		}
		if !site {
			return grammarFound{}, false
		}
		switch parent := parent.(type) {
		case *ast.FuncDecl, *ast.Field:
			return grammarFound{}, false
		case *ast.SelectorExpr:
			if parent.Sel == node {
				return grammarFound{}, false
			}
		case *ast.KeyValueExpr:
			if parent.Key == node {
				return grammarFound{}, false
			}
		case *ast.AssignStmt:
			if slices.Contains(parent.Lhs, ast.Expr(node)) {
				return grammarFound{}, false
			}
		case *ast.ValueSpec:
			if slices.Contains(parent.Names, node) {
				return grammarFound{}, false
			}
		}
		return found(kind, wrapper, anywhere)
	}
	return grammarFound{}, false
}

// grammarOnlyWrapperMethod is the wrapper the method name is, where exactly one type of the
// packages the census reads declares a method of that name and that method wraps a site.
func grammarOnlyWrapperMethod(module grammarModule, name string) (grammarWrapper, bool) {
	if len(module.wrapperMethods[name]) == 0 {
		return grammarWrapper{}, false
	}
	declarer, declared := "", 0
	for dir, names := range module.receivers {
		if len(names[name]) > 0 {
			declarer, declared = dir, declared+len(names[name])
		}
	}
	wrapper, wraps := module.wrapperMethods[name][declarer]
	return wrapper, wraps && declared == 1
}

// grammarClosures are the function literals declared binds to a name that wrap a site, by name
// (grammarWrapperOf). A call of one is a site of declared, as a call of a declared wrapper is
// anywhere.
func grammarClosures(declared ast.Node, scope grammarScope) map[string]grammarWrapper {
	literals := map[string]*ast.FuncLit{}
	bind := func(names []ast.Expr, values []ast.Expr) {
		if len(names) != len(values) {
			return
		}
		for index, named := range names {
			name, isName := named.(*ast.Ident)
			literal, isLiteral := values[index].(*ast.FuncLit)
			if isName && isLiteral && literal.Type.Params.NumFields() > 0 {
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
	closures := map[string]grammarWrapper{}
	for found := true; found; {
		found = false
		for name, literal := range literals {
			wrapper, wraps := grammarWrapperOf(literal.Type.Params, literal.Body, scope, closures)
			if !wraps {
				continue
			}
			was, known := closures[name]
			if known {
				wrapper = was.merged(wrapper)
			}
			if !known || !wrapper.same(was) {
				closures[name] = wrapper
				found = true
			}
		}
	}
	return closures
}

// grammarWrapperOf is what a function with params and body, in a file of scope, passes on to the
// sites it holds, and whether it wraps one. It wraps a site where a parameter of any type is named in
// an argument the site takes as a grammar - a grammar argument of pmdoc, or of a wrapper - and where a
// flag, a bool or *bool parameter, is named in an argument of a constructor's, a copy's or a helper's
// call, in an argument a wrapper takes as a flag, or in the condition of a branch that decides the
// site (grammarChoiceFlags). A parameter named only in a text whose Grammar or RenderingRead is taken
// hands on that text's own origin and decides nothing (grammarIdents). A function that wraps sites of
// more than one kind is of the kind that ranks highest.
func grammarWrapperOf(params *ast.FieldList, body *ast.BlockStmt, scope grammarScope, closures map[string]grammarWrapper) (grammarWrapper, bool) {
	indexes := map[string]int{}
	flags := map[string]bool{}
	index := 0
	for _, field := range params.List {
		flag := field.Type
		if pointer, ok := flag.(*ast.StarExpr); ok {
			flag = pointer.X
		}
		named, ok := flag.(*ast.Ident)
		for _, name := range field.Names {
			if name.Name != "_" {
				indexes[name.Name] = index
				if ok && named.Name == "bool" {
					flags[name.Name] = true
				}
			}
			index++
		}
		if len(field.Names) == 0 {
			index++
		}
	}
	var wrapper grammarWrapper
	if len(indexes) == 0 || body == nil {
		return wrapper, false
	}
	grammar, flagged := map[int]bool{}, map[int]bool{}
	wraps := false
	grammarWalk(body, scope, closures, func(found grammarFound, stack []ast.Node) {
		if found.kind != originConstructor && found.kind != blockAskReference && found.kind != rawGrammarChoice {
			return
		}
		reached := false
		for _, argument := range found.arguments(found.grammar, true) {
			for name := range grammarIdents(argument) {
				if at, parameter := indexes[name]; parameter {
					grammar[at] = true
					reached = true
				}
			}
		}
		if len(flags) == 0 {
			if reached {
				wraps, wrapper.kind = true, grammarRankedKind(wraps, wrapper.kind, found.kind)
			}
			return
		}
		named := grammarChoiceFlags(found.kind, stack, scope, closures, flags)
		for _, argument := range found.arguments(found.flags, false) {
			maps.Copy(named, grammarIdents(argument))
		}
		if found.anywhere {
			maps.Copy(named, grammarIdents(found.keyed))
		}
		for name := range named {
			if flags[name] {
				flagged[indexes[name]] = true
				reached = true
			}
		}
		if reached {
			wraps, wrapper.kind = true, grammarRankedKind(wraps, wrapper.kind, found.kind)
		}
	})
	wrapper.grammar = slices.Sorted(maps.Keys(grammar))
	wrapper.flags = slices.DeleteFunc(slices.Sorted(maps.Keys(flagged)), func(at int) bool { return grammar[at] })
	return wrapper, wraps
}

// grammarRankedKind is the kind of a wrapper that wraps a site of found, where it was of kind, if it
// wrapped any site yet.
func grammarRankedKind(wrapped bool, kind, found grammarKind) grammarKind {
	if !wrapped || found.rank() > kind.rank() {
		return found
	}
	return kind
}

// same reports whether wrapper and other pass on the same.
func (wrapper grammarWrapper) same(other grammarWrapper) bool {
	return wrapper.kind == other.kind && slices.Equal(wrapper.grammar, other.grammar) && slices.Equal(wrapper.flags, other.flags)
}

// grammarIdents are the names node uses as values: neither the field of a selector, nor the key of a
// composite literal's element, nor a name inside a text whose Grammar or RenderingRead is taken,
// which hands on the grammar of the text's own origin.
func grammarIdents(node ast.Node) map[string]bool {
	idents := map[string]bool{}
	ast.Inspect(node, func(visited ast.Node) bool {
		switch visited := visited.(type) {
		case *ast.CallExpr:
			selector, ok := visited.Fun.(*ast.SelectorExpr)
			if ok && len(visited.Args) == 0 && (selector.Sel.Name == "Grammar" || selector.Sel.Name == "RenderingRead") {
				return false
			}
		case *ast.SelectorExpr:
			maps.Copy(idents, grammarIdents(visited.X))
			return false
		case *ast.KeyValueExpr:
			maps.Copy(idents, grammarIdents(visited.Value))
			return false
		case *ast.Ident:
			idents[visited.Name] = true
		}
		return true
	})
	return idents
}

// grammarChoiceFlags are the flags named in the condition of a branch, among the ancestors stack
// holds, that decides a site of kind. A raw choice is decided by every if statement and switch case
// it stands in: a flag that guards a parse decides whether the markdown is read in that grammar at
// all, as parsePremortem's math does. A constructor or a copy is decided only by a branch that
// chooses between such sites - an if statement whose body and else each hold one, or a case clause
// of a switch another clause of which holds one: a flag that only guards one says whether a text is
// read, not in what.
func grammarChoiceFlags(kind grammarKind, stack []ast.Node, scope grammarScope, closures map[string]grammarWrapper, flags map[string]bool) map[string]bool {
	named := map[string]bool{}
	for index := 0; index+1 < len(stack); index++ {
		inner := stack[index+1]
		var conditions []ast.Node
		switch outer := stack[index].(type) {
		case *ast.IfStmt:
			if inner != outer.Body && (outer.Else == nil || inner != outer.Else) {
				continue
			}
			if kind != rawGrammarChoice && (outer.Else == nil || !grammarHoldsSite(outer.Body, scope, closures) ||
				!grammarHoldsSite(outer.Else, scope, closures)) {
				continue
			}
			conditions = append(conditions, outer.Cond)
			if outer.Init != nil {
				conditions = append(conditions, outer.Init)
			}
		case *ast.CaseClause:
			if index < 2 || !slices.ContainsFunc(outer.Body, func(statement ast.Stmt) bool { return statement == inner }) {
				continue
			}
			chooser, ok := stack[index-2].(*ast.SwitchStmt)
			if !ok {
				continue
			}
			if kind != rawGrammarChoice && !slices.ContainsFunc(chooser.Body.List, func(clause ast.Stmt) bool {
				return clause != outer && slices.ContainsFunc(clause.(*ast.CaseClause).Body, func(statement ast.Stmt) bool {
					return grammarHoldsSite(statement, scope, closures)
				})
			}) {
				continue
			}
			for _, condition := range outer.List {
				conditions = append(conditions, condition)
			}
			if chooser.Tag != nil {
				conditions = append(conditions, chooser.Tag)
			}
		}
		for _, condition := range conditions {
			for name := range grammarIdents(condition) {
				if flags[name] {
					named[name] = true
				}
			}
		}
	}
	return named
}

// grammarHoldsSite reports whether node holds an origin constructor or a block-ask reference.
func grammarHoldsSite(node ast.Node, scope grammarScope, closures map[string]grammarWrapper) bool {
	held := false
	grammarWalk(node, scope, closures, func(found grammarFound, _ []ast.Node) {
		held = held || found.kind == originConstructor || found.kind == blockAskReference
	})
	return held
}

// grammarPmdocSite is the site node is, a selector of package pmdoc whose parent is parent, which
// calls it where called is not nil, in a file of scope, and whose ancestors stack holds.
func grammarPmdocSite(node *ast.SelectorExpr, parent ast.Node, called *ast.CallExpr, stack []ast.Node, scope grammarScope) (grammarFound, bool) {
	name := node.Sel.Name
	grammar, signed := scope.module.signatures.functions[name]
	site := grammarFound{keyed: grammarCallOf(node, stack), call: called, grammar: grammar}
	switch {
	case grammarOrigins[name]:
		site.kind, site.anywhere = originConstructor, true
		return site, true
	case name == "DisplayGrammarNow":
		site.kind = bareInputGrammar
		return site, true
	case signed || grammarInputReads[name]:
		site.kind = rawGrammarChoice
		return site, true
	}
	zero, zeroType := grammarZeroKinds[name]
	switch parent := parent.(type) {
	case *ast.CompositeLit:
		switch {
		case parent.Type != node:
		case name == "RenderingRead" && len(parent.Elts) > 0:
			return grammarFound{kind: rawGrammarChoice, keyed: parent}, true
		case zero == zeroGrammar && grammarReturnedBesideError(parent, stack):
			return grammarFound{kind: rawGrammarChoice, keyed: parent}, true
		case zeroType:
			return grammarFound{kind: zero, keyed: parent}, true
		}
	case *ast.ValueSpec:
		if parent.Type == node && zeroType {
			return grammarFound{kind: zero, keyed: parent}, true
		}
	case *ast.CallExpr:
		if grammarBuiltin(parent, "new") && len(parent.Args) == 1 && parent.Args[0] == node && zeroType {
			return grammarFound{kind: zero, keyed: parent}, true
		}
	case *ast.ArrayType:
		if name != "Text" || parent.Len != nil || len(stack) < 2 {
			break
		}
		if made, ok := stack[len(stack)-2].(*ast.CallExpr); ok && grammarBuiltin(made, "make") && len(made.Args) > 1 &&
			made.Args[0] == parent && !grammarZeroLength(made.Args[1]) {
			return grammarFound{kind: originlessText, keyed: made}, true
		}
	}
	return grammarFound{}, false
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
		if receiver := grammarReceiverName(declared); receiver != "" {
			return receiver + "." + declared.Name.Name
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
// and a grammar chosen, or markdown read or parsed in a grammar, with no text's origin: a call of
// pmdoc that takes or returns a grammar, found by pmdoc's own signatures (grammarSignatures), or that
// reads in the input grammar it picks (grammarInputReads), or a field of a struct literal of the
// module that holds a grammar by its name (grammarFieldsOf). A call of a function whose parameter
// reaches a grammar argument of such a site, or whose flag decides one, is a site of that kind too
// (grammarWrapperOf), keyed at the caller with the argument it passes, and so is a call through a
// struct field that holds such a function literal (grammarHeldLiteral), so a flag or a stamp a
// wrapper's caller flips is caught where it is flipped. Each is keyed by its file, the function it
// stands in and the call as go/printer writes it, with the Cut or Piece called on its result, never
// by a line or a comment, and a call no entry lists fails, as does an entry no call answers. Three
// shapes fail with no entry that can allow them: a bare pmdoc.DisplayGrammarNow, a pmdoc.Text with no
// origin, and a zero pmdoc.RenderingRead or pmdoc.DisplayGrammar anywhere but beside an error. The
// census fails too where its own lists drift from pmdoc's API or the module's wrappers: a bool or
// *int parameter of pmdoc named on neither list of names, an ambiguous method name or a wrapper
// method it does not list, and a listed name that no longer applies.
//
// It reads the module's syntax alone, with no type-checker: a hermetic load of the module's types
// would need its dependencies' export data or sources, which a test run under Bazel does not hold.
// So it reads pmdoc's signatures from pmdoc's declarations and a method call by its name, and lists
// the names it cannot tell apart that way. The census does not follow a method value, a call through
// an interface, or reflection; a site reached only that way is not keyed, and another static gap of
// that kind is a limit of the census rather than a defect it must report.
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
	t.Run("a flipped math flag in a call of a wrapper of a raw choice fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, rawGrammarChoice, "internal/dispatch/docs/decision_convert.go", "issueRestore.keptAcrossRenderers",
			"decisionCuts(version.markdown, storedMath)", "decisionCuts(version.markdown, false)")
	})
	t.Run("a flipped stamp in a call of a wrapper method of another package fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, rawGrammarChoice, "internal/dispatch/api/document_as_of.go", "server.artifactTextAtTheCut",
			"s.deps.Docs.VersionAskedText(ctx, artifactID, markdown, stamp, blocks, kept)",
			"s.deps.Docs.VersionAskedText(ctx, artifactID, markdown, nil, blocks, kept)")
	})
	t.Run("a grammar field of a struct literal set to a constant fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, rawGrammarChoice, "internal/dispatch/refs/blocks.go", "PlanBlocks",
			"math: version.Record.Math", "math: true")
	})
	t.Run("a flipped formula flag in a call of a pmdoc method fails", func(t *testing.T) {
		requireReplacedGrammarCall(t, sources, baseline, rawGrammarChoice, "internal/dispatch/docs/edits.go", "formulaWeighing.weigh",
			"at.WithFormula(*w.final)", "at.WithFormula(!*w.final)")
	})
	t.Run("a pmdoc parameter of type bool named on neither list fails", func(t *testing.T) {
		const file, function = "internal/dispatch/pmdoc/elements.go", "MeasureDocument"
		findings := grammarCensusControl(t, sources, grammarCensus, file, function, func(source string, _ int) string {
			return strings.Replace(source, "math bool", "grammarless bool", 1)
		})
		requireNewGrammarFinding(t, baseline, findings, grammarUnlistedParameter(function, "grammarless", "bool"))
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

// grammarStampMath, grammarSpellsApart, grammarKeysGrammar, grammarReadsMathOf, grammarRendersIn,
// grammarSlotGrammar, grammarPassesGrammar, grammarPassesFlag, grammarPassesEdit, grammarPassesRewrite,
// grammarWeighsNew, grammarNativeText and grammarQuestionBlocks are the reasons most calls of pmdoc
// that take a grammar, and most calls of their wrappers, share.
const (
	grammarStampMath = "Reads from a stored version's renderer stamp the grammar its renderer wrote it in " +
		"(StampReadsMath, OtherRenderer, MaySpellOtherwise): the version's own grammar."
	grammarSpellsApart = "Compares a text's reading in two grammars, each that of the version or render it was " +
		"read from, to tell whether its spelling reads apart (ReadsApart, FragmentReadsAs)."
	grammarKeysGrammar = "Keys a text by whether it reads apart in the math grammar, in the grammar of the " +
		"version or render its math came from (GrammarOf)."
	grammarReadsMathOf = "Reads whether a read its caller holds - one a version's stamp or a render chose - is " +
		"the math grammar's, to pass that grammar on."
	grammarRendersIn = "Renders or measures a tree in the grammar of the document it is stored in, the grammar " +
		"its render writes (RenderWithBlockOffsetsIn, MeasureDocument)."
	grammarSlotGrammar = "A slot keeps the grammar of the text registered in it (displayTreeReader.registered, " +
		"text.Grammar()), so its tree is judged, held and stored in the grammar of that text's origin."
	grammarPassesGrammar = "Passes on the grammar of the markdown it hands over - the stamp of the version it was " +
		"read from, or the math its render or read answered beside it - to a function that reads or parses " +
		"it in that grammar."
	grammarPassesFlag = "The flag it passes says whether a version's blocks or kept text are read, each in the " +
		"grammar its stamp names, not which grammar."
	grammarPassesEdit = "Passes an edit of a block ask's text, whose QuestionRead - the read its question was " +
		"read in - decides the grammar the edit is parsed and compared in."
	grammarWeighsNew = "Weighs a new document against nothing before it (false) and, after, in the grammar its " +
		"render writes (WritesMath)."
	grammarNativeText = "A block ask's text from its document's rendering where it holds a formula there and " +
		"matches the row, renderer-written, in the grammar that render wrote (AskTextRendering.Read); its " +
		"wrapper passes the rendering on (nativeInto, nativeSearchPiece)."
	grammarPassesRewrite = "Passes a rewrite of a block ask's options, which keepOptionLines compares with the " +
		"options of the subject's block in the grammar the subject document's stamp names (LostOptionWords)."
	grammarQuestionBlocks = "Reads a version's question blocks in the grammar its stamp names, or that of the " +
		"render queued for it."
)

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

// grammarEditQuote is why a document edit's find or anchor is read in the input grammar.
const grammarEditQuote = "A document edit's find or anchor is the quote its request sent, which the finder reads as " +
	"markdown, where it does - a markdown match, a miss's nearest blocks - in the input grammar the request wrote it in " +
	"(parseStamped)."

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
		"seedRun.writeDocument": {
			"docs.RecordTaskProgressMarkdown(ctx, tx, document.ID, latest.markdown, nil)": "A seeded version carries no " +
				"stamp, so its tasks are counted in the base grammar.",
			"pmdoc.StampReadsMath(nil)": "The seed writes its versions with no stamp, so they read in the base grammar.",
		},
	},
	"dispatchblocks/dispatchblocks.go": {
		"Read": {
			"pmdoc.DisplayRenderingGrammar(pmdoc.StampReadsMath(stamp)).ReadForDisplay(markdown, pmdoc.DisplayVersion)": "The " +
				"read of that version for its typed blocks, in the grammar its stamp names, as the version route draws it.",
			"pmdoc.DisplayRenderingGrammar(pmdoc.StampReadsMath(stamp))": "A parse, not a registration: a caller " +
				"outside the module reads a stored version's typed blocks as the version route draws that version, in " +
				"the grammar its stamp names; no display reader registers the text.",
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
		"GrammarOf": {
			"pmdoc.GrammarOf(text, pmdoc.StampReadsMath(stamp))": grammarKeysGrammar,
			"pmdoc.StampReadsMath(stamp)":                        grammarStampMath,
		},
		"RequirementIDs": {
			"Read(markdown, stamp)": grammarPassesGrammar,
		},
	},
	"dispatchbody/dispatchbody.go": {
		"Check": {
			`itemblocks.Check("body", body)`: "A caller outside the module checks a body it will send as the server " +
				"checks one, in the input grammar the server reads the stored body in.",
		},
	},
	"going/chips/chips.go": {
		"itemHeadline": {
			"pmdoc.ReadForDisplay(markdown, texttrees.ModeOfKind(kind))": "The command bar titles a link to an ask, a " +
				"comment or a message with that item's text as Dispatch answers it (Items.ItemText): a comment's or a " +
				"message's body or an ask's question, request input, read in the input grammar it was written in. A block " +
				"ask's question there is its block's flat text, read the same way; this build creates no math, so its " +
				"input grammar is the base grammar. Nothing in this module calls the bar's chips yet.",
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
			"pmdoc.ParseStoredRendering(markdown, stamp)":             grammarStampedParse,
			"pmdoc.GrammarOf(units[index].text, layout.WritesMath())": grammarKeysGrammar,
			"math: layout.WritesMath()": "The grammar the render of the version's cut text wrote it in " +
				"(RenderWithLayout), kept beside that text, which the version is compared in.",
		},
		"keyRuns": {
			"math: unit.math": "Keys a run by its text and the grammar it reads in (cutUnit.math, its version's render's " +
				"grammar by GrammarOf), so runs of the same bytes in two grammars are two runs.",
		},
		"compareVersions": {
			"pmdoc.ReadsApart(before, pmdoc.StampReadsMath(beforeStamp), pmdoc.StampReadsMath(afterStamp))": grammarSpellsApart,
			"pmdoc.ReadsApart(earlier.text, earlier.math, later.math)":                                      grammarSpellsApart,
			"pmdoc.StampReadsMath(afterStamp)":                                                              grammarStampMath,
			"pmdoc.StampReadsMath(beforeStamp)":                                                             grammarStampMath,
			"readCutVersion(after, afterStamp, reads)":                                                      grammarPassesGrammar,
			"readCutVersion(before, beforeStamp, reads)":                                                    grammarPassesGrammar,
		},
		"server.writeArtifactChanges": {
			"compareVersions(before, beforeStamp, after, afterStamp, nil)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/api/artifacts.go": {
		"server.writeArtifactText": {
			"pmdoc.RenderedText(answer.Markdown, answer.math)": "The document's text as the document service answers it " +
				"(docs.AskedText) is renderer output, in the grammar of the render that wrote it (AskedText.Math).",
		},
		"server.artifactTextBody": {
			`s.documentText(r.Context(), artifactID, r.URL.Query().Get("blocks") == "true", !readsAsks(r))`: grammarDocumentTextFlags,
		},
		"server.documentText": {
			"s.artifactTextAtTheCut(ctx, artifactID, withBlocks, kept)": grammarDocumentTextFlags,
			"math: text.Math": "The grammar of the render that wrote the document's text (docs.AskedText.Math), kept " +
				"beside it for the RenderedText the text route makes of it (writeArtifactText).",
		},
		"server.serveArtifactVersion": {
			"pmdoc.RenderedText(markdown, math)": "A stored version's markdown, read in the grammar its stamp names; with " +
				"blocks, this build's own render of the version, whose stamp the answer rebuilds from that render " +
				"(docs.VersionBlocks), so the text reads in the new render's grammar.",
			"docs.VersionBlocks(markdown, stamp)": grammarPassesGrammar,
			"pmdoc.StampReadsMath(stamp)":         grammarStampMath,
		},
		"server.getArtifactVersion": {
			"s.serveArtifactVersion(w, r, artifact, number, download, withBlocks)": grammarPassesFlag,
		},
		"server.storeArtifact": {
			"docs.CarryUploadedApproval(documentCtx, tx, s.deps.Events, s.deps.SpecForm.carryBreaksForm, artifact.ID, version.Number, documentMarkdown, documentRenderer, documentReadBack, s.deps.Origins)": grammarPassesGrammar,
			"docs.MoveApprovalAsk(documentCtx, tx, s.deps.Events, artifact.ID, version, documentMarkdown, documentRenderer, actor, false, s.deps.Origins)":                                                   grammarPassesGrammar,
			"documentBlocksFor(documentReadBack, documentMarkdown, pmdoc.StampReadsMath(documentRenderer))":                                                                                                  grammarPassesGrammar,
			"pmdoc.StampReadsMath(documentRenderer)": grammarStampMath,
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
		"server.writeAskEdit": {
			"s.deps.Docs.SetAskBlockText(ctx, blockArtifact, *ask.BlockID, edit, actor)": grammarPassesEdit,
		},
	},
	"internal/dispatch/api/block_asks.go": {
		"displayTreeReader.blockAskFields": {
			"r.blockAsk(r.mode, artifactID, blockID, shown, optionFields(options))": "Registers a block ask's question " +
				"and options shown in fields through blockAsk, in the reader's mode: each draws from its document " +
				"where its text there holds a formula and matches the row, and flat otherwise.",
		},
		"displayTreeReader.readDocumentAsks": {
			"r.sources.versionAtTheCut(ctx, artifactID, false)":  grammarVersionTexts,
			"docs.AskBlockRenderings(markdown, blockIDs, stamp)": grammarPassesGrammar,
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
		"displayTreeReader.resolveNativeAsks": {
			"r.nativeInto(read.mode, option.description, native.Description)": grammarNativeText,
			"r.nativeInto(read.mode, option.label, native.Label)":             grammarNativeText,
			"r.nativeInto(read.mode, read.question, question)":                grammarNativeText,
		},
	},
	"internal/dispatch/api/block_footnotes.go": {
		"calledFootnotes": {
			"footnotesCalledIn(parse, wanted, read.ReadsMath())": grammarFootnoteSources,
			"footnoteParseOf(markdown, artifactID, read, version != 0 || len(ranged[artifactID]) > 0)": "Parses a document's " +
				"footnotes in the read its version or live render gave (documentMarkdownAt).",
			"read.ReadsMath()": grammarReadsMathOf,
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
			"pmdoc.StampReadsMath(row.stamp)": grammarStampMath,
		},
		"footnoteParseOf": {
			"nestedBlocks(markdown, tree, read.ReadsMath())": grammarPassesGrammar,
			"read.ReadsMath()": grammarReadsMathOf,
		},
		"footnotesCalledIn": {
			"pmdoc.KeyFootnoteLabels(parse.Defined, math)": "Keys the footnote labels a document defines in the grammar " +
				"its parse read them in (footnoteParse).",
		},
		"nestedBlocks": {
			"pmdoc.ReadsApart(markdown, layout.WritesMath(), readMath)": grammarSpellsApart,
		},
		"registerBlockTree": {
			"builtDisplayTree(pmdoc.TextSum(markdown), markdown, mode, grammar)": "Builds a block's tree in the grammar of " +
				"its source's own text (source.text.Grammar()).",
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
			"shownText(part, grammar)": "Draws a part's plain text in the grammar definedText chose for it: the row's flat " +
				"text or request input (UnstampedRead), or the render of the page's version (DisplayRenderingGrammar).",
		},
		"server.blockWordingAt": {
			"docs.AskBlockWording(markdown, subject.BlockID, stamp)": grammarPassesGrammar,
		},
		"server.createDefinition": {
			"s.definedText(ctx, where, record, person, caller)": "Passes the Define subject, whose kind and block math choose the " +
				"grammar each part is shown in (definedText).",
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
			"s.versionAtTheCut(ctx, artifactID, blocks)":                                   grammarVersionTexts,
			`blocksAtTheCut(ctx, text.Markdown, text.Math, listed, recorded, "/blocks")`:   grammarPassesGrammar,
			"s.deps.Docs.VersionAskedText(ctx, artifactID, markdown, stamp, blocks, kept)": grammarPassesGrammar,
		},
		"server.artifactBlocksAtTheCut": {
			"s.versionAtTheCut(ctx, artifactID, true)":                  grammarVersionTexts,
			`blocksAtTheCut(ctx, rendered, math, blocks, recorded, "")`: grammarPassesGrammar,
			"docs.VersionRenderingBlocks(markdown, stamp)":              grammarPassesGrammar,
		},
		"server.versionAtTheCut": {
			"pmdoc.StoredText(text, stamp)": "The block index's text of a block of the version at the cut is a slice of " +
				"that version's rendering, read by its stamp.",
		},
		"blocksAtTheCut": {
			"text.RenderingRead()": "A comparison, not a registration: a recorded block's text is matched to the version's " +
				"untyped blocks by its text and the grammar it reads in.",
			"keyOf(markdown[block.From:block.To], math)":                 grammarPassesGrammar,
			"keyOf(markdown[blocks[index].From:blocks[index].To], math)": grammarPassesGrammar,
			"keyOf(text.Markdown(), text.RenderingRead().ReadsMath())": "Keys a recorded text in the grammar of its own " +
				"origin (text.RenderingRead()).",
			"pmdoc.GrammarOf(text, math)":       grammarKeysGrammar,
			"math: pmdoc.GrammarOf(text, math)": grammarKeysGrammar,
			"text.RenderingRead().ReadsMath()":  grammarReadsMathOf,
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
			"drawExcerptComments(edge.Excerpt.Text, source.piece, source.text.Grammar(), list.wholeTextOf(index))": "Draws " +
				"an excerpt's task-form comments in the grammar of its source's own text (source.text.Grammar()).",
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
	"internal/dispatch/api/issue_create.go": {
		"server.createIssueFrom": {
			"docs.RecordWrittenTaskProgress(documentCtx, tx, artifactID, documentReadBack, markdown, specRenderer)": grammarPassesGrammar,
			"documentBlocksFor(documentReadBack, markdown, pmdoc.StampReadsMath(specRenderer))":                     grammarPassesGrammar,
			"pmdoc.StampReadsMath(specRenderer)": grammarStampMath,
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
		"lensReadNode": {
			"pinnedBlockNode(ctx, q, who, document, node, false, id, ref)": grammarPassesGrammar,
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
		"ConvertPremortem": {
			"document.inInputGrammar(source.math)": "Writes a pre-mortem's texts in the input grammar from the grammar of " +
				"the version they were read in (source.math, its stamp's; InputGrammarText).",
			"parsePremortem(source.markdown, source.math)": "Parses a pre-mortem document in the grammar of the version it " +
				"was read from (source.math, its stamp's).",
		},
		"readPremortemSource": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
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
		"pinnedBlockNode": {
			"pmdoc.ReadsApart(pin.Text, node.TextMath, pin.TextMath)": grammarSpellsApart,
		},
		"server.blockReferenceNode": {
			"pinnedBlockNode(ctx, pool, who, document, node, current, query.ID, ref)": grammarPassesGrammar,
		},
		"server.blockWithText": {
			"refs.KeepUnchangedVersion(ctx, pool, &node)": grammarPassesGrammar,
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
			"pmdoc.NewQuoteFinder(doc).FindPlain(*quote, occurrence)": "A reply's quote is what the replying request " +
				"sent, matched as written in the block's plain text; a miss reads it as markdown, to name the " +
				"nearest blocks, in the input grammar the request wrote it in (parseStamped).",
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
		"searchKinds.statementsAround": {
			"math: pmdoc.WritesMath(nil)": "The statements kept for a set of missing indexes read each text with no stamp in " +
				"the grammar this build writes a document with no formula in (WritesMath(nil), searchSnippetSourceSQL), " +
				"so they are kept apart by that grammar.",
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
			"nativeSearchPiece(options[at].Description, flat)": grammarNativeText,
			"nativeSearchPiece(options[at].Label, flat)":       grammarNativeText,
			"nativeSearchPiece(question, flat)":                grammarNativeText,
		},
		"nativeSearchPiece": {
			"pmdoc.RenderedText(native.Markdown, native.Read.Math)": "A piece whose text holds a formula in its document " +
				"draws from the document's Markdown, renderer-written, in the grammar its render wrote.",
		},
		"server.drawBlockAskSnippets": {
			"blockAskSnippetTree(result.ID, snippet, hit, found, renderings, labels)": "Draws a block ask hit's snippet in " +
				"the grammar its headline was cut in (snippet.grammar, scanSearchPage) and, where its block was found, " +
				"from its pieces' renderings.",
		},
	},
	"internal/dispatch/api/spec_form.go": {
		"specFormJudge.read": {
			"specform.ExtractDocument(document.artifact.Name, document.version, markdown, stamp)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/api/spec_terms.go": {
		"SpecForm.approvedSpecTexts": {
			"specform.ExtractDocument(document.name, document.version, each.markdown, each.stamp)": grammarPassesGrammar,
		},
		"definitionJoins": {
			"specform.ExtractDocument(byID[id].name, one.version, *markdown, stamp)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/api/text_trees.go": {
		"displayTreeReader.resolve": {
			"pmdoc.HeldDisplayExact(slot.key.Sum)": "The exact verdict of a textExact slot from the process's cache: it " +
				"is the input grammar's parse (DisplayExact), and only textExact slots, which register priority " +
				"descriptions, request input, ask for it.",
			"builtDisplayTree(slot.key.Sum, slot.text, slot.key.Mode, slot.grammar)": "Builds a slot's tree in the grammar " +
				"the slot keeps, that of the text registered in it.",
			"slot.grammar.HeldDisplayTree(slot.key.Sum, slot.key.Mode)":            grammarSlotGrammar,
			"slot.grammar.PutStoredDisplayTree(slot.key.Sum, slot.key.Mode, tree)": grammarSlotGrammar,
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
		"displayTreeReader.registered": {
			"r.slotOf(text.Markdown(), mode, text.Grammar())": "Hands the slot the grammar of the text's own origin " +
				"(text.Grammar()), which the slot keeps.",
		},
		"displayTreeReader.slotOf": {
			"grammar.CanStore(markdown)": grammarSlotGrammar,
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
		"server.getArtifactVersionV2": {
			`s.serveArtifactVersion(w, r, artifact, number, query.Download, slices.Contains(query.Include, "blocks"))`: grammarPassesFlag,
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
		"documentBlocksFor": {
			"readDocumentBlocks(markdown, math)": grammarPassesGrammar,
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
			"fromRow(next)": grammarPassesGrammar,
			"fromRow(row)":  grammarPassesGrammar,
		},
		"TextSum": {
			"pmdoc.GrammarOf(text, math)": grammarKeysGrammar,
		},
		"WordsSum": {
			"TextSum(rendered.text, rendered.math)": grammarPassesGrammar,
		},
		"renderedWordsOf": {
			`math: pmdoc.WritesMath(&pmdoc.Node{Type: "doc", Children: content})`: "The grammar the words' own render " +
				"wrote them in (WritesMath of the content rendered), which their sum is taken in (TextSum).",
		},
		"heldNode.decision": {
			"TextSum(decision.Text, decision.TextMath)":            grammarPassesGrammar,
			"versions.changed(ctx, node, isDecisionType)":          grammarPassesGrammar,
			"versions.changed(ctx, node, pmdoc.TypeWaitsOnPerson)": grammarPassesGrammar,
		},
		"readLinks": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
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
		"MoveApprovalAsk": {
			"moveApprovalAsk(ctx, tx, broker, artifactID, version, markdown, stamp, nil, mover, nil, bySettlement, origins)": grammarPassesGrammar,
		},
		"moveApprovalAsk": {
			"changesAskAttributesAlone(ctx, tx, artifactID, moved.Version, version.Number, markdown, stamp, tree)": grammarPassesGrammar,
			"restoresApprovedText(ctx, tx, artifactID, moved.Version, markdown, stamp)":                            grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/approval_carry.go": {
		"CarryUploadedApproval": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
			"carryNewestApproval(ctx, logger, tx, broker, gate, artifactID, number, markdown, stamp, tree, *newest, origins, decisionStepCases{}, eventSink(ctx))": grammarPassesGrammar,
		},
		"approvedVersion": {
			"pmdoc.ParseStoredRendering(*stored, stamp)":             grammarStampedParse,
			"pmdoc.MaySpellOtherwise(stamp, pmdoc.WritesMath(tree))": grammarStampMath,
		},
		"Service.carryApproval": {
			"s.carryStandingApproval(ctx, tx, artifactID, version.Number, rendered, stamp, *newest, steps, sink)": grammarPassesGrammar,
		},
		"Service.carryStandingApproval": {
			"carryNewestApproval(ctx, s.logger, tx, s.events, s.gate(), artifactID, number, rendered.markdown, stamp, rendered.tree, newest, s.origins, steps, sink)": grammarPassesGrammar,
		},
		"carryNewestApproval": {
			"restoresApprovedText(ctx, tx, artifactID, newest.Version, markdown, stamp)": grammarPassesGrammar,
		},
		"restoresApprovedText": {
			"holdsRendering(*stored, storedStamp, markdown, math)":           grammarPassesGrammar,
			"pmdoc.StampReadsMath(stamp)":                                    grammarStampMath,
			"readVersionText(ctx, tx, artifactID, earlier, &markdown, math)": grammarPassesGrammar,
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
		"AskBlockQuestionMarkdown": {
			"AskBlockWording(markdown, blockID, stamp)": grammarPassesGrammar,
		},
		"Service.SetAskBlockText": {
			"askBlockBodyChanges(block, edit)":                      grammarPassesEdit,
			"askBlockChildren(block, edit, pmdoc.NewWriteBudget())": grammarPassesEdit,
			"refuseLostOptionWords(block, edit)":                    grammarPassesEdit,
		},
		"askBlockBodyChanges": {
			"withoutUnchanged(current, edit)": grammarPassesEdit,
		},
		"askBlockChildren": {
			`questionMarkdownBlocks(question, edit, &pmdoc.Node{Type: "doc", Children: paragraphs}, budget)`: grammarPassesEdit,
			"withoutUnchanged(current, edit)": grammarPassesEdit,
		},
		"asksQuestion": {
			"edit.QuestionRead.ReadsMath()":                                   grammarReadsMathOf,
			"pmdoc.ReadsApart(markdown, math, edit.QuestionRead.ReadsMath())": grammarSpellsApart,
		},
		"questionMarkdownBlocks": {
			"edit.QuestionRead.ParseFragment(question, budget, held)": "Parses the question an edit writes in the read the " +
				"edit carries (AskBlockEdit.QuestionRead), the grammar its text was read in.",
		},
		"withoutUnchanged": {
			"asksQuestion(current, edit)": grammarPassesEdit,
		},
		"writeDecidedWording": {
			"askBlockChildren(current, AskBlockEdit{Question: &decided.Question, Options: &decided.Options}, pmdoc.NewWriteBudget())": grammarPassesEdit,
		},
	},
	"internal/dispatch/docs/ask_blocks.go": {
		"settlementReconciliation.returnAnswersWithRoom": {
			"renderingOf(before, beforeMath)": grammarPassesGrammar,
			"renderingOf(left, math)":         grammarPassesGrammar,
		},
		"settlementReconciliation.withholdAnswersWithoutRoom": {
			"r.returnAnswersWithRoom(tree, before, beforeMath, returned)": grammarPassesGrammar,
			"weighRendering(before, beforeMath, after, afterMath)":        grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/ask_edit_sources.go": {
		"editedSources.parse": {
			"pmdoc.ParseStoredRendering(markdown, stamp)": grammarStampedParse,
		},
		"editedSources.latestTree": {
			"e.parse(e.before.markdown, e.before.rendererVersion)": grammarPassesGrammar,
		},
		"editedSources.of": {
			"e.tree(version)": grammarPassesGrammar,
			"pmdoc.StampReadsMath(e.before.rendererVersion)": grammarStampMath,
			"pmdoc.StampReadsMath(version.stamp)":            grammarStampMath,
		},
		"editedSources.tree": {
			"e.parse(*version.markdown, version.stamp)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/ask_lifecycle.go": {
		"Service.followVersion": {
			"pmdoc.ParseStoredRendering(latest.markdown, latest.rendererVersion)":                                                                                                                                   grammarStampedParse,
			"MoveApprovalAsk(ctx, tx, s.events, latest.artifactID, latest.version, latest.markdown, latest.rendererVersion, latest.mover, true, s.origins)":                                                         grammarPassesGrammar,
			"s.carryStandingApproval(ctx, tx, latest.artifactID, latest.version.Number, renderedTree{tree: tree, markdown: latest.markdown}, latest.rendererVersion, *newest, decisionStepCases{}, eventSink(ctx))": grammarPassesGrammar,
		},
		"Service.ClosedIssueVersions": {
			"rendererVersion: latest.rendererVersion": "The stamp the latest version's row carries (latestVersion), " +
				"which names the grammar the reopen reads its markdown in (followVersion).",
		},
		"Service.FollowClosedIssueVersions": {
			"s.followVersion(ctx, tx, version)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/ask_option_keep.go": {
		"LostOptionWords": {
			"pmdoc.ParseStoredRendering(markdown, stamp)":                   grammarStampedParse,
			"refuseLostOptionWords(block, AskBlockEdit{Options: &options})": grammarPassesEdit,
		},
	},
	"internal/dispatch/docs/ask_option_merge.go": {
		"refuseLostOptionWords": {
			"withoutUnchanged(current, edit)": grammarPassesEdit,
		},
	},
	"internal/dispatch/docs/ask_roll_window.go": {
		"answerHasRoom": {
			"renderingOf(markdown, math)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/ask_text.go": {
		"Service.storedAskedText": {
			"pmdoc.ParseStoredRendering(stored.Markdown, stamp)": grammarStampedParse,
			"pmdoc.StampReadsMath(stamp)":                        grammarStampMath,
		},
		"Service.VersionAskedText": {
			"pmdoc.RenderingLineFeeds(markdown, pmdoc.StampReadsMath(stamp))": "Reads a stored version's line endings " +
				"in the grammar its stamp names, before the version is parsed by that stamp.",
			"pmdoc.ParseStoredRendering(lineFed, stamp)": grammarStampedParse,
			"pmdoc.StampReadsMath(stamp)":                grammarStampMath,
		},
		"Service.KeptText": {
			"s.askedText(ctx, artifactID, withBlocks, true)": grammarPassesFlag,
		},
		"Service.TextWithAsks": {
			"s.askedText(ctx, artifactID, withBlocks, false)": grammarPassesFlag,
		},
		"Service.askedText": {
			"pmdoc.StampReadsMath(stamp)":                                         grammarStampMath,
			"s.storedAskedText(ctx, artifactID, *stored, storedStamp, err, kept)": grammarPassesGrammar,
			"math: read.math": "The grammar of the render the read cache holds beside its markdown (documentRead.math), " +
				"kept beside that rendering.",
		},
	},
	"internal/dispatch/docs/block_index.go": {
		"Service.storedVersionBlocks": {
			"pmdoc.ParseStoredRendering(stored, stamp)":                    grammarStampedParse,
			"documentMarkdownInGrammar(tree, liveMath)":                    grammarPassesGrammar,
			"documentMarkdownInGrammar(tree, pmdoc.StampReadsMath(stamp))": grammarPassesGrammar,
			"pmdoc.StampReadsMath(stamp)":                                  grammarStampMath,
		},
		"Service.indexOwedDocument": {
			"pmdoc.ReadsApart(markdown, liveMath, pmdoc.StampReadsMath(stamp))":             grammarSpellsApart,
			"pmdoc.StampReadsMath(stamp)":                                                   grammarStampMath,
			"readsListedVersion(stored, stamp, markdown, liveMath)":                         grammarPassesGrammar,
			"s.storedVersionBlocks(document.id, stored, stamp, markdown, liveMath, blocks)": grammarPassesGrammar,
			"versionTree(s.logger, document.id, markdown, liveMath, blocks)":                grammarPassesGrammar,
		},
		"Service.windowDocument": {
			`heldVersionBlocks(ctx, s.logger, tx, artifactID, stored, stamp, markdown, blocks, liveMath, "dispatch: block index cannot read back a document version; its windows cover no block")`: grammarPassesGrammar,
			"pmdoc.ReadsApart(stored, liveMath, pmdoc.StampReadsMath(stamp))": grammarSpellsApart,
			"pmdoc.StampReadsMath(stamp)":                                     grammarStampMath,
		},
	},
	"internal/dispatch/docs/closed_version_blocks.go": {
		"closedVersionBlocks": {
			"pmdoc.ParseStoredRendering(stored, stamp)":                                    grammarStampedParse,
			"newVersionMatch(markdown, offsets, layout.WritesMath(), liveBlocks, indexed)": grammarPassesGrammar,
		},
		"heldVersionBlocks": {
			"closedVersionBlocks(stored, stamp, live, liveBlocks, liveMath, indexRows)": grammarPassesGrammar,
		},
		"indexedBlocks": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
		"newVersionMatch": {
			"pmdoc.ReadsApart(body, math, rowMath)": grammarSpellsApart,
			"math: math": "Keeps the grammar of the version's render its caller read (closedVersionBlocks' layout), " +
				"which the match reads the version's blocks in.",
		},
		"versionMatch.readLive": {
			"pmdoc.ReadsApart(body, math, m.math)": grammarSpellsApart,
		},
	},
	"internal/dispatch/docs/decision_convert.go": {
		"issueRestore.keptAcrossRenderers": {
			"decisionCuts(markdown, math)":                                  grammarPassesGrammar,
			"decisionCuts(version.markdown, storedMath)":                    grammarPassesGrammar,
			"pmdoc.FragmentReadsAs(kept.text, storedMath, keep.text, math)": grammarSpellsApart,
			"pmdoc.MaySpellOtherwise(keep.stamp, math)":                     grammarStampMath,
			"pmdoc.StampReadsMath(version.stamp)":                           grammarStampMath,
		},
		"issueRestore.sectionKeeps": {
			"decisionread.TextSum(text, math)":                    grammarPassesGrammar,
			"r.keptAcrossRenderers(ctx, markdown, math, waiting)": grammarPassesGrammar,
			"stamp: keep.stamp": "The renderer stamp of the version a Keep recorded (decision_keeps' changed_version), " +
				"which names the grammar keptAcrossRenderers reads that version's text in.",
		},
	},
	"internal/dispatch/docs/decision_cuts.go": {
		"decisionCuts": {
			"pmdoc.RenderingOutline(markdown, readMath)": "Cuts a version into its decision sections at the headings " +
				"its own grammar's parser reads, the grammar its stamp names or the one this build writes its " +
				"rendering in (readMath), never by what this build creates.",
			"decisionread.TextSum(text, readMath)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/decision_restore.go": {
		"issueRestore.indexHeldVersion": {
			"pmdoc.ReadsApart(markdown, math, pmdoc.StampReadsMath(stamp))":                      grammarSpellsApart,
			"pmdoc.StampReadsMath(stamp)":                                                        grammarStampMath,
			"r.service.storedVersionBlocks(document.id, *stored, stamp, markdown, math, blocks)": grammarPassesGrammar,
			"readVersionText(ctx, r.tx, document.id, written.Version.Number, &markdown, math)":   grammarPassesGrammar,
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
		"Service.sendEditNotice": {
			"serverStateOnly(before, beforeStamp, after, afterStamp)": grammarPassesGrammar,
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
		"resolveEditQuote": {
			"finder.FindWritten(quote, occurrence)":       grammarEditQuote,
			"finder.FindListItem(quote, occurrence)":      grammarEditQuote,
			"finder.FindSpelling(quote, occurrence, nil)": grammarEditQuote,
		},
		"formulaWeighing.weigh": {
			"at.WithFormula(*w.final)": "Weighs a replace by the writer of the document the batch leaves, which writes " +
				"in the math grammar where that document holds a formula (final, pmdoc.HoldsFormula of the batch's " +
				"tree; writesMath): the grammar the renderer writes the batch's result in.",
		},
	},
	"internal/dispatch/docs/growth.go": {
		"refuseGrowth": {
			"weighRendering(g.before, g.beforeMath, g.after, g.afterMath)": grammarPassesGrammar,
		},
		"renderingOf": {
			"pmdoc.MeasureDocument(markdown, math)": grammarRendersIn,
		},
		"weighRendering": {
			"renderingOf(after, afterMath)":   grammarPassesGrammar,
			"renderingOf(before, beforeMath)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/marks.go": {
		"markQuoteInTxn": {
			"pmdoc.FindQuote(doc, quote, occurrence, near)": "A comment's or a suggestion's anchor quote is what its request " +
				"sent (MarkQuote), read as markdown, where the finder reads it so, in the input grammar the request " +
				"wrote it in (parseStamped).",
		},
		"Service.BlockForQuote": {
			"pmdoc.FindQuote(tree, quote, nil, nil)": "A stored anchor's quote, the text its mark covered as the anchoring " +
				"write stored it (anchorQuote), is matched as every anchor's quote is: read as markdown, where the " +
				"finder reads it so, in the input grammar a request's quote is read in (parseStamped).",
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
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
		"renderAgain": {
			"pmdoc.RenderingOf(stored, readMath)": "Renders a version's markdown again after reading it in the grammar " +
				"readMath names, its stamp's, so two renderings are compared in one grammar.",
		},
		"Service.TextWithToken": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
		"assembleRenderedBlocks": {
			"math: math": "The grammar the layout wrote the document's rendering in (Layout.WritesMath), kept beside that " +
				"markdown.",
		},
		"queueVersionInsert": {
			"rendererVersion: stamp.Renderer": "The renderer stamp the version is stored with (RenderStamp.Renderer), " +
				"which names the grammar its markdown is read in; the ledger holds the version as the insert writes it.",
		},
		"Service.applyLiveOperation": {
			"opts.refuse.judgeStored(weighedFrom != nil, beforeMarkdown, beforeMath, tree.Node(), markdown, afterMath)": grammarPassesGrammar,
			"refuseGrowth(growth{before: beforeMarkdown, beforeMath: beforeMath, after: markdown, afterMath: afterMath, unchanged: unchanged, margin: margin, anchors: anchorWatch{before: weighedFrom, after: tree.Node()}, serverState: func() bool { return weighedFrom != nil && tree.Node().EqualOutsideServerState(weighedFrom) }})": grammarPassesGrammar,
		},
		"Service.snapshotVersion": {
			"pmdoc.MaySpellOtherwise(latest.rendererVersion, math)":   grammarStampMath,
			"readsAs(latest.markdown, math, rendered.markdown, math)": grammarPassesGrammar,
		},
		"Service.writeVersionTx": {
			"moveApprovalAsk(ctx, tx, s.events, artifactID, version, markdown, stamp.Renderer, tree, actor, spec.keptEditor, spec.settlement, s.origins)": grammarPassesGrammar,
			"s.carryApproval(ctx, tx, artifactID, version, rendered, stamp.Renderer, spec.steps, eventSink(ctx))":                                         grammarPassesGrammar,
		},
		"VersionBlocks": {
			"VersionRenderingBlocks(stored, stamp)": grammarPassesGrammar,
		},
		"batchWrite.judgeStored": {
			"pmdoc.RefuseMisreadStored(before, previous, previousMath, after, markdown, math)": "Judges a write by reading the " +
				"text before and after it, each in the grammar its render wrote it in (previousMath, math).",
		},
		"holdsRendering": {
			"pmdoc.MaySpellOtherwise(stamp, renderingMath)":         grammarStampMath,
			"pmdoc.StampReadsMath(stamp)":                           grammarStampMath,
			"readsAs(stored, storedMath, rendering, renderingMath)": grammarPassesGrammar,
		},
		"latestVersionRow.holds": {
			"holdsRendering(v.markdown, v.rendererVersion, rendering, math)": grammarPassesGrammar,
		},
		"readVersionText": {
			"pmdoc.MaySpellOtherwise(&own, renderingMath)": grammarStampMath,
		},
		"readsAs": {
			"renderAgain(markdown, markdownMath)": grammarPassesGrammar,
			"renderAgain(stored, storedMath)":     grammarPassesGrammar,
		},
		"readsListedVersion": {
			"holdsRendering(stored, stamp, read, readMath)": grammarPassesGrammar,
		},
		"seedRendering": {
			`weighRendering("", false, canonical, pmdoc.WritesMath(tree))`: grammarWeighsNew,
		},
	},
	"internal/dispatch/docs/new_document.go": {
		"RecordWrittenTaskProgress": {
			"RecordTaskProgressMarkdown(ctx, tx, artifactID, markdown, stamp)": grammarPassesGrammar,
		},
		"WriteDocumentText": {
			"RecordWrittenTaskProgress(ctx, tx, artifactID, readBack, stored, renderer)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/node_version_source.go": {
		"BuildLegacySourceView": {
			"pmdoc.VersionSource(version.Markdown, version.RendererVersion)": "Reads a stored version's source blocks under its " +
				"own stamp.",
		},
		"ReadLegacySourceView": {
			"BuildLegacySourceView(LegacyVersion{ArtifactID: artifact, Number: number, RefKey: refKey, Markdown: *markdown, RendererVersion: stamp})": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/read_cache.go": {
		"assembleDocumentRead": {
			"math: content.math": "The grammar of the rendering assembleRenderedBlocks answered, kept beside that " +
				"markdown in the read cache.",
		},
	},
	"internal/dispatch/docs/rebuild.go": {
		"Service.RebuildDocument": {
			"pmdoc.ParseStoredRendering(latest.markdown, latest.rendererVersion)": grammarStampedParse,
			`weighRendering("", false, canonical, pmdoc.WritesMath(tree))`:        grammarWeighsNew,
		},
	},
	"internal/dispatch/docs/reference_excerpts.go": {
		"versionTree": {
			"pmdoc.ParseRendered(markdown, math)": "Reads a render the server wrote back in the grammar that render wrote " +
				"(math), for the block pointers and the typed nodes the index writes.",
		},
		"Service.reconcileReferenceExcerpts": {
			"dropExcerptsReadingApart(excerpts, liveMath, record.Math)":          grammarPassesGrammar,
			"s.recordReconciledExcerpts(ctx, document, excerpts, cut, liveMath)": grammarPassesGrammar,
		},
		"Service.recordReconciledExcerpts": {
			"readVersionText(ctx, tx, document.FromID, document.Version, cut, cutMath)": grammarPassesGrammar,
			"readsListedVersion(*stored, stamp, *cut, cutMath)":                         grammarPassesGrammar,
		},
		"dropExcerptsReadingApart": {
			"pmdoc.ReadsApart(excerpt.Text, liveMath, versionMath)": grammarSpellsApart,
		},
		"versionWriterOf": {
			"pmdoc.StampReadsMath(pending.rendererVersion)": grammarStampMath,
		},
	},
	"internal/dispatch/docs/settlement.go": {
		"settlement.planRepairs": {
			"reconciliation.withholdAnswersWithoutRoom(s.logger, st.room, st.reconciled, st.markdown, pmdoc.WritesMath(st.read))": grammarPassesGrammar,
		},
	},
	"internal/dispatch/docs/storedorder.go": {
		"compareStoredVersion": {
			"pmdoc.StampReadsMath(version.rendererVersion)": grammarStampMath,
		},
		"foldStoredOrder": {
			"compareStoredVersion(written, current)":                         grammarPassesGrammar,
			"pmdoc.MaySpellOtherwise(written.rendererVersion, current.math)": grammarStampMath,
			"math: current.math": "The grammar the fold's current render wrote its markdown in (renderStoredFold), kept " +
				"beside the render's sum a respelled version is judged against.",
		},
		"renderStoredFold": {
			"math: math": "The grammar the fold's render wrote its markdown in (renderFragmentMarkdown, " +
				"RenderWritingMath).",
		},
		"judgeRespelledVersions": {
			"pmdoc.StampReadsMath(stamp)":                        grammarStampMath,
			"renderAgain(markdown, pmdoc.StampReadsMath(stamp))": grammarPassesGrammar,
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
			"RecordTaskProgressMarkdown(ctx, tx, artifactID, markdown, nil)": "A seeded version carries no stamp, so its tasks " +
				"are counted in the base grammar.",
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
		"documentMarkdownInGrammar": {
			"pmdoc.RenderWithBlockOffsetsIn(tree, math)": grammarRendersIn,
		},
	},
	"internal/dispatch/graphcensus/sizing_replay.go": {
		"placeVersion": {
			"pmdoc.ParseStoredRendering(*markdown, stamp)":         grammarStampedParse,
			"pmdoc.GrammarOf(rendered, layout.WritesMath())":       grammarKeysGrammar,
			"math: pmdoc.GrammarOf(rendered, layout.WritesMath())": grammarKeysGrammar,
		},
		"replayedBlockText": {
			"pmdoc.ParseStoredRendering(text, stamp)": grammarStampedParse,
			"pmdoc.GrammarOf(text, readMath)":         grammarKeysGrammar,
			"pmdoc.ReadsApart(text, readMath, math)":  grammarSpellsApart,
			"pmdoc.StampReadsMath(stamp)":             grammarStampMath,
			"math: pmdoc.GrammarOf(text, readMath)":   grammarKeysGrammar,
		},
		"blockIdentities": {
			"pmdoc.GrammarOf(text, version.math)":       grammarKeysGrammar,
			"math: pmdoc.GrammarOf(text, version.math)": grammarKeysGrammar,
			"math: key.math": "A block the later version left alone keeps the grammar its text was keyed in " +
				"(blockTextKey), that of its version's render.",
		},
		"movedBlocks": {
			"blockIdentities(earlier, wasNamed)":                                   grammarPassesGrammar,
			"blockIdentities(later, nowNamed)":                                     grammarPassesGrammar,
			"replayedBlockText(change.earlier, change.earlierStamp, earlier.math)": grammarPassesGrammar,
			"replayedBlockText(change.text, change.stamp, later.math)":             grammarPassesGrammar,
		},
		"replayParents": {
			"movedBlocks(earlier, later, changes)":   grammarPassesGrammar,
			"placeVersion(*refKey, markdown, stamp)": grammarPassesGrammar,
			"stamp: textStamp": "The renderer stamp of the version a document_block_texts row records, read beside the " +
				"row's text, which names the grammar that text was cut in.",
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
	"internal/dispatch/refs/block_nodes.go": {
		"ReadIndexedVersion": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
	},
	"internal/dispatch/refs/block_texts.go": {
		"BlockTextAt": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
		"CurrentBlockText": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
	},
	"internal/dispatch/refs/blocks.go": {
		"versionBlockOffsets": {
			"pmdoc.ParseStoredRendering(markdown, stamp)":                       grammarStampedParse,
			"pmdoc.RenderWithBlockOffsetsIn(tree, pmdoc.StampReadsMath(stamp))": grammarRendersIn,
			"pmdoc.StampReadsMath(stamp)":                                       grammarStampMath,
		},
		"BlockIndexing.KeepRespelled": {
			"respelledBlocks(ctx, q, b.artifactID, b.candidates, b.math)": grammarPassesGrammar,
		},
		"BlockIndexing.planBlockTexts": {
			"pmdoc.ReadsApart(body, previous.math, b.math)": grammarSpellsApart,
			"math: previous.math": "A block whose row keeps its text keeps the row's grammar, that of the version its " +
				"text last changed in (storedBlock.math).",
			"math: b.math": "A block whose text this version wrote takes the version's grammar (b.math), which its new " +
				"sum is of.",
		},
		"PlanBlocks": {
			"math: version.Record.Math": "Whether the version's markdown is written in the math grammar " +
				"(IndexedVersion.Math, by its renderer stamp), which the pass compares each block's text in " +
				"(planBlockTexts).",
		},
		"BlockIndexing.planTextSince": {
			"textSince(ctx, q, b.artifactID, b.version, b.versionAt, b.math, before, b.texts[:len(b.ids)])": grammarPassesGrammar,
		},
		"KeepUnchangedVersion": {
			"pmdoc.ReadsApart(node.Text, pmdoc.StampReadsMath(stamp), node.TextMath)": grammarSpellsApart,
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
		"storedBlocks": {
			"pmdoc.OtherRenderer(stamp)":  grammarStampMath,
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
		"textSince": {
			"pmdoc.ReadsApart(body, renderMath, math)": grammarSpellsApart,
			"versionBlockTexts(markdown, stamp)":       grammarPassesGrammar,
		},
		"versionBlockTexts": {
			"versionBlockOffsets(markdown, stamp)": grammarPassesGrammar,
		},
	},
	"internal/dispatch/refs/blocks_respelled.go": {
		"respelledBlocks": {
			"pmdoc.FragmentReadsAs(body, math, candidate.body, math)": grammarSpellsApart,
		},
	},
	"internal/dispatch/refs/excerpts.go": {
		"ExcerptsMoved": {
			"pmdoc.ReadsApart(after.Text, before.TextMath, after.TextMath)": grammarSpellsApart,
			"pmdoc.StampReadsMath(stamp)":                                   grammarStampMath,
		},
		"StoredExcerpts": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
	},
	"internal/dispatch/refs/graph.go": {
		"loadBlockNodes": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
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
	"internal/dispatch/refs/prefix.go": {
		"blockPrefixCandidates": {
			"pmdoc.StampReadsMath(stamp)": grammarStampMath,
		},
	},
	"internal/dispatch/refs/question_blocks_cache.go": {
		"QuestionBlocksCache.versionBlocks": {
			"pmdoc.QuestionBlocks(*markdown, math)": grammarQuestionBlocks,
		},
	},
	"internal/dispatch/refs/question_map.go": {
		"documentQuestions": {
			"cache.versionBlocks(cacheKey, *versionNumber, versionStamp, storedMarkdown, pmdoc.StampReadsMath(versionRenderer), !versionOwn && stored, cachedByNum)": grammarPassesGrammar,
			"pmdoc.QuestionBlocks(markdown, pmdoc.StampReadsMath(queuedRenderer))":                                                                                   grammarQuestionBlocks,
			"pmdoc.StampReadsMath(queuedRenderer)":  grammarStampMath,
			"pmdoc.StampReadsMath(versionRenderer)": grammarStampMath,
		},
	},
	"internal/dispatch/refs/target_texts.go": {
		"messageBlockTexts": {
			"itemblocks.Split(body)": grammarBodySplit,
		},
	},
	"internal/dispatch/refs/version_texts.go": {
		"VersionTexts.BlockText": {
			"c.parse(key, markdown, stamp)": grammarPassesGrammar,
		},
		"VersionTexts.parse": {
			"versionTextsOf(markdown, stamp)": grammarPassesGrammar,
		},
		"versionTextsOf": {
			"versionBlockOffsets(markdown, stamp)": grammarPassesGrammar,
			"math: math": "The grammar the version's stamp reads (versionBlockOffsets), which the version's block texts " +
				"are cut in.",
		},
	},
	"internal/dispatch/reviewer/preserve.go": {
		"Preserve": {
			"keepOptionLines(record, rewrite)": grammarPassesRewrite,
		},
		"keepOptionLines": {
			"docs.LostOptionWords(document.Markdown, document.BlockID, rewrite.Options, document.rendererVersion)": grammarPassesGrammar,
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
			"docs.AskBlockQuestionMarkdown(markdown, blockID, stamp)": grammarPassesGrammar,
		},
		"BuildRecord": {
			"blockQuestion(&record.Text, document.Markdown, subject.BlockID, document.rendererVersion)": grammarPassesGrammar,
		},
		"readIssue": {
			"rendererVersion: stamp": "The renderer stamp read beside the primary document's markdown " +
				"(renderer_version), which names the grammar a reader of its stored block wording reads it in.",
		},
	},
	"internal/dispatch/reviewer/rewrite.go": {
		"Rewrite": {
			"Preserve(record, answer.Text, rewritten.Text)": grammarPassesRewrite,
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
