package contracts

import (
	"encoding/json"
	"fmt"
	"github.com/sjawhar/envoy/internal/contracts/fixturetest"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The inventories of the GitHub mappers' declarations (mappers.go). Each walk reads mapperRegistry,
// the declarations themselves, so a mapper added later is held to every rule here with no edit of
// these tests.

// emptyMapperRegistry is the failure of a walk over an empty mapperRegistry: no mapper file has
// declared its mapper yet, so the walk read nothing.
const emptyMapperRegistry = "the registry holds no mapper declaration: the GitHub mappers are not yet declared one per file (declareMapper), so this walk read nothing"

// recordedGithubPayloads holds one scrubbed payload per event and action, <event>-<action>.json,
// or <event>.json for a body with no action. Its provenance is its entry in the directory's one
// SOURCES.md, with the scrub command (packages/envoy/scripts/scrub-github-fixture).
var recordedGithubPayloads = filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded")

// githubScrub is the command whose run each recorded payload's provenance names.
const githubScrub = "scrub-github-fixture"

// githubGoldenDeliveries and githubGoldens are the two directories TestGithubEnvelopeGoldens reads
// a row of githubEnvelopeGoldenFixtures from: the delivery it maps, <name>.json, and the golden it
// holds the envelope to, <name>.json.
var (
	githubGoldenDeliveries = filepath.Join("..", "..", "scripts", "fixtures", "github")
	githubGoldens          = filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes")
)

// recordedPayloadName is the file name of the recorded payload of event and action, "" standing
// for a body with no action.
func recordedPayloadName(event, action string) string {
	if action == "" {
		return event + ".json"
	}
	return event + "-" + action + ".json"
}

// describePair is how a line names an event and an action.
func describePair(event, action string) string {
	if action == "" {
		return event + " (no action)"
	}
	return event + " " + action
}

// kindOf is what a line calls the kind of m: its own kind, or "Map-less" where a declaration names
// no mapper.
func kindOf(m githubMapper) string {
	if m == nil {
		return "Map-less"
	}
	return m.kind()
}

// schemaActions is the finite action inventory from the pinned upstream schema directory, not
// from whichever fixtures happen to remain. Runtime wildcard dispatch still accepts future actions.
func schemaActions(t *testing.T, event string) []string {
	t.Helper()
	path := filepath.Join("..", "..", "scripts", "fixtures", "github", "actions", event+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read known schema actions for %s: %v", event, err)
	}
	var inventory struct {
		Source  string   `json:"source"`
		Actions []string `json:"actions"`
	}
	if err := json.Unmarshal(raw, &inventory); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(inventory.Source, "aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-schemas/api.github.com/"+event) {
		t.Fatalf("%s has no pinned upstream schema provenance", path)
	}
	if len(inventory.Actions) == 0 {
		t.Fatalf("%s names no known action", path)
	}
	return inventory.Actions
}

// declaredActions is each named action, or every known schema action for a wildcard declaration.
func declaredActions(t *testing.T, d mapperDecl) []string {
	t.Helper()
	if !d.Actions.every {
		if len(d.Actions.names) == 0 {
			t.Errorf("the %s mapper of %s names no action and does not map every action", kindOf(d.Map), d.Event)
		}
		return d.Actions.names
	}
	actions := schemaActions(t, d.Event)
	return actions
}

// recordedPayloadProblem says what is missing of the recorded payload of event and action: the
// payload itself, its provenance, or the provenance's record of the scrub.
func recordedPayloadProblem(event, action string) string {
	return payloadProblemAt(recordedGithubPayloads, event, action)
}

func payloadProblemAt(directory, event, action string) string {
	name := recordedPayloadName(event, action)
	payload := filepath.Join(directory, name)
	if _, err := os.Stat(payload); err != nil {
		return fmt.Sprintf("no payload is recorded at %s (%v)", payload, err)
	}
	if notes, _ := filepath.Glob(filepath.Join(directory, "*.source.md")); len(notes) != 0 {
		return fmt.Sprintf("the sidecar note %s stays beside the recorded payloads: each payload's provenance is its SOURCES.md entry alone", notes[0])
	}
	sources, err := os.ReadFile(filepath.Join(directory, "SOURCES.md"))
	if err != nil {
		return fmt.Sprintf("the recorded payload %s has no SOURCES.md beside it to say where it was recorded and how it was scrubbed (%v)", payload, err)
	}
	if !sourcesEntryNamesProvenance(string(sources), name) {
		return fmt.Sprintf("SOURCES.md has no provenance entry for the recorded payload %s", payload)
	}
	if !strings.Contains(string(sources), githubScrub) {
		return fmt.Sprintf("the provenance of the recorded payload %s names no run of %s, so nothing says it was scrubbed", payload, githubScrub)
	}
	return ""
}

// sourcesEntryNamesProvenance reports whether the aggregate's "### <name>" entry, up to the next
// heading line, holds a source and a committed hash.
func sourcesEntryNamesProvenance(sources, name string) bool {
	_, entry, found := strings.Cut("\n"+sources, "\n### "+name+"\n")
	entry, _, _ = strings.Cut("\n"+entry, "\n#")
	return found && strings.Contains(entry, "\n- Source: ") && strings.Contains(entry, "\n- Committed SHA256: ")
}

func TestPayloadProblemAtRequiresPerPayloadProvenance(t *testing.T) {
	t.Parallel()
	scrub := "# Sources\n\nRun " + githubScrub + ".\n\n"
	target := "### issues-opened.json\n"
	source := "\n- Source: https://example.invalid/issues/opened.payload.json\n"
	hash := "- Committed SHA256: `44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a`\n"
	entry := source + hash
	for _, test := range []struct {
		name, sidecar, sources string
		wantProblem            bool
	}{
		{"aggregate", "", scrub + target + entry, false},
		{"a sidecar note alone", githubScrub, "", true},
		{"a sidecar note beside a complete entry", githubScrub, scrub + target + entry, true},
		{"missing provenance", "", "", true},
		{"global scrub only", "", scrub, true},
		{"unrelated filename", "", scrub + "### issues-closed.json\n" + entry, true},
		{"prefixed filename", "", scrub + "### other-issues-opened.json\n" + entry, true},
		{"suffixed filename", "", scrub + "### issues-opened.json.bak\n" + entry, true},
		{"another entry cannot supply provenance", "", scrub + target + "\n### issues-closed.json\n" + entry, true},
		{"adjacent heading cannot supply provenance", "", scrub + target + "### issues-closed.json\n" + entry, true},
		{"missing source", "", scrub + target + "\n" + hash, true},
		{"missing hash", "", scrub + target + source, true},
		{"missing scrub", "", target + entry, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, "issues-opened.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			for name, contents := range map[string]string{
				"issues-opened.json.source.md": test.sidecar,
				"SOURCES.md":                   test.sources,
			} {
				if contents == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if problem := payloadProblemAt(directory, "issues", "opened"); (problem != "") != test.wantProblem {
				t.Fatalf("payloadProblemAt = %q; want problem: %v", problem, test.wantProblem)
			}
		})
	}
}

// goldenPairs is, for each event and action, the rows of githubEnvelopeGoldenFixtures that hold it
// and whose golden is in githubGoldens: the event a row names and the action of the delivery the
// row maps, "" for a delivery with no action. It fails the test on a row whose delivery it cannot
// read where TestGithubEnvelopeGoldens reads it, so a move of the deliveries fails here by name.
func goldenPairs(t *testing.T) map[[2]string][]string {
	t.Helper()
	pairs := map[[2]string][]string{}
	for _, fixture := range githubEnvelopeGoldenFixtures {
		raw := fixturetest.Github(t, githubGoldenDeliveries, fixture.name)
		var delivery struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(raw, &delivery); err != nil {
			t.Fatalf("decode the delivery of the golden %s: %v", fixture.name, err)
		}
		if _, err := os.Stat(filepath.Join(githubGoldens, fixture.name+".json")); err != nil {
			continue
		}
		pair := [2]string{fixture.event, delivery.Action}
		pairs[pair] = append(pairs[pair], fixture.name)
	}
	return pairs
}

// A wildcard mapper is held to the pinned schema's known actions, independently of fixture and
// golden presence. Deleting both a payload and its golden cannot make an action disappear.
func TestEveryMappedEventAndActionHasAGolden(t *testing.T) {
	t.Parallel()
	if len(mapperRegistry) == 0 {
		t.Fatal(emptyMapperRegistry)
	}
	goldens := goldenPairs(t)
	t.Run("control: deleting a wildcard payload and golden still names its action", func(t *testing.T) {
		var wildcard mapperDecl
		for _, d := range mapperRegistry {
			if d.Actions.every {
				wildcard = d
				break
			}
		}
		if wildcard.Map == nil {
			t.Fatal("no wildcard mapper to test")
		}
		action := declaredActions(t, wildcard)[0]
		pair := [2]string{wildcard.Event, action}
		withoutGolden := maps.Clone(goldens)
		// Remove an actual copy of the payload, not just its fixture-table entry.
		temporary := t.TempDir()
		name := recordedPayloadName(pair[0], pair[1])
		raw, err := os.ReadFile(filepath.Join(recordedGithubPayloads, name))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(temporary, name)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		delete(withoutGolden, pair)
		problems := mappingCoverageProblems(t, wildcard, withoutGolden, func(event, candidate string) string {
			if [2]string{event, candidate} == pair {
				return payloadProblemAt(temporary, event, candidate)
			}
			return ""
		})
		label := "the " + kindOf(wildcard.Map) + " mapper of " + describePair(pair[0], pair[1]) + ": "
		if len(problems) != 2 || !strings.HasPrefix(problems[0], label+"no payload is recorded") || !strings.HasPrefix(problems[1], label+"no row") {
			t.Fatalf("deleting both artifacts did not retain exactly the missing action: %q", problems)
		}
	})
	t.Run("every known action has its required source and golden", func(t *testing.T) {
		for _, d := range mapperRegistry {
			for _, problem := range mappingCoverageProblems(t, d, goldens, recordedPayloadProblem) {
				t.Error(problem)
			}
		}
	})
}

func mappingCoverageProblems(t *testing.T, d mapperDecl, goldens map[[2]string][]string, payloadProblem func(string, string) string) []string {
	t.Helper()
	var problems []string
	for _, action := range declaredActions(t, d) {
		pair := describePair(d.Event, action)
		prefix := fmt.Sprintf("the %s mapper of %s: ", kindOf(d.Map), pair)
		if problem := payloadProblem(d.Event, action); problem != "" {
			problems = append(problems, prefix+problem)
		}
		if len(goldens[[2]string{d.Event, action}]) == 0 {
			problems = append(problems, prefix+fmt.Sprintf("no row of TestGithubEnvelopeGoldens's table maps a delivery of %s to a golden in %s", pair, githubGoldens))
		}
	}
	return problems
}

// duplicateMappings names, sorted, each event and action that two declarations of one kind map: an
// action two declarations name, or one names twice; an action one declaration names and another
// maps as every action; and every action of an event, declared twice. The walk is a test's: the
// file-name rule is what stops the second declaration from being written
// (TestEachMapperIsDeclaredInTheFileItsNameNames), and this is what fails where one was. An
// envelope mapper and a CI observation mapper of one event and action are no duplicate: a finished
// check run is both a CI observation and, as a finished Actions job of the default branch, an
// envelope.
func duplicateMappings(decls []mapperDecl) []string {
	type kindEvent struct{ kind, event string }
	named := map[kindEvent]map[string]int{}
	every := map[kindEvent]int{}
	for _, d := range decls {
		key := kindEvent{kindOf(d.Map), d.Event}
		if d.Actions.every {
			every[key]++
			continue
		}
		if named[key] == nil {
			named[key] = map[string]int{}
		}
		for _, action := range d.Actions.names {
			named[key][action]++
		}
	}
	var duplicates []string
	for key, count := range every {
		if count > 1 {
			duplicates = append(duplicates, fmt.Sprintf("every action of %s is declared %d times by %s mappers", key.event, count, key.kind))
		}
	}
	for key, actions := range named {
		for action, count := range actions {
			if count+every[key] < 2 {
				continue
			}
			line := fmt.Sprintf("%s is declared %d times by %s mappers", describePair(key.event, action), count+every[key], key.kind)
			if every[key] > 0 {
				line += ", every action among them"
			}
			duplicates = append(duplicates, line)
		}
	}
	slices.Sort(duplicates)
	return duplicates
}

// syntheticMappers is a registry of four declarations with no duplicate, which the negative
// controls take while mapperRegistry is empty: a push mapper of every action, a pull request
// mapper of two actions, and a check run's envelope mapper of one action beside its CI
// observation mapper of every action, a pair no walk may name. No Map of theirs is ever called.
func syntheticMappers() []mapperDecl {
	return []mapperDecl{
		{Event: "push", Actions: everyAction(), Map: envelopeMapper(nil)},
		{Event: "pull_request", Actions: theseActions("opened", "closed"), Text: pullRequestText, Map: envelopeMapper(nil)},
		{Event: "check_run", Actions: theseActions("completed"), Map: envelopeMapper(nil)},
		{Event: "check_run", Actions: everyAction(), Map: observationMapper(nil)},
	}
}

// No event and action is declared twice by mappers of one kind: a mapper file copied and left
// unchanged, or two branches that each mapped one event under a file name of their own, would
// leave two declarations of one event and action, which merge with no conflict since they are two
// files, and a delivery would then be mapped twice. The walk is over the registry itself, since
// the receiver maps a delivery with whatever the registry holds. The sub-test is the negative
// control: the same walk over the registry with its first declaration's first action, or its
// every action, planted a second time names that one and nothing else; while the registry is
// empty it takes syntheticMappers, which also holds a check run's mappers of both kinds, which the
// walk must not name.
func TestNoEventAndActionIsDeclaredTwice(t *testing.T) {
	t.Parallel()
	t.Run("control: a declaration planted a second time fails the walk, and nothing else does", func(t *testing.T) {
		base := mapperRegistry
		if len(base) == 0 {
			base = syntheticMappers()
		}
		first := base[0]
		planted := mapperDecl{Event: first.Event, Text: first.Text, Map: first.Map}
		var want string
		switch {
		case first.Actions.every:
			planted.Actions = everyAction()
			want = fmt.Sprintf("every action of %s is declared 2 times by %s mappers", first.Event, kindOf(first.Map))
		case len(first.Actions.names) > 0:
			planted.Actions = theseActions(first.Actions.names[0])
			want = fmt.Sprintf("%s is declared 2 times by %s mappers", describePair(first.Event, first.Actions.names[0]), kindOf(first.Map))
		default:
			t.Fatalf("the first declaration, the %s mapper of %s, maps no action, so nothing can be planted from it", kindOf(first.Map), first.Event)
		}
		if duplicates := duplicateMappings(append(slices.Clone(base), planted)); !slices.Equal(duplicates, []string{want}) {
			t.Fatalf("the walk answered %q, want %q", duplicates, []string{want})
		}
	})
	if len(mapperRegistry) == 0 {
		t.Fatal(emptyMapperRegistry)
	}
	if duplicates := duplicateMappings(mapperRegistry); len(duplicates) > 0 {
		t.Fatalf("events and actions declared more than once:\n%s", strings.Join(duplicates, "\n"))
	}
}

// declareMapperName is the name of the function each mapper file calls, which the file walk finds
// its declarations by.
var declareMapperName = func() string {
	name := runtime.FuncForPC(reflect.ValueOf(declareMapper).Pointer()).Name()
	return name[strings.LastIndexByte(name, '.')+1:]
}()

// mapperKinds is each kind of mapper by the name of its type, the conversion a declaration's Map is
// written as (`Map: envelopeMapper(mapPush)`).
var mapperKinds = func() map[string]githubMapper {
	kinds := map[string]githubMapper{}
	for _, m := range []githubMapper{envelopeMapper(nil), observationMapper(nil)} {
		kinds[reflect.TypeOf(m).Name()] = m
	}
	return kinds
}()

// sourcedMapper is one declareMapper call of a file of the package, as its source writes it: the
// file, the event its literal names, and a nil mapper of the kind its Map converts to.
type sourcedMapper struct {
	file, event string
	mapper      githubMapper
}

// packageSource is Go files of this package, parsed in one file set, by file name.
type packageSource struct {
	positions *token.FileSet
	files     map[string]*ast.File
}

// readPackageSource is the source of each non-test Go file of this package, by file name.
func readPackageSource(t *testing.T) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read the package's directory: %v", err)
	}
	sources := map[string][]byte{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		sources[name] = source
	}
	if len(sources) == 0 {
		t.Fatal("the package's directory holds no Go file, so the walk read nothing")
	}
	return sources
}

// parseSource parses each file of sources under its name.
func parseSource(t *testing.T, sources map[string][]byte) packageSource {
	t.Helper()
	parsed := packageSource{positions: token.NewFileSet(), files: map[string]*ast.File{}}
	for name, source := range sources {
		file, err := parser.ParseFile(parsed.positions, name, source, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsed.files[name] = file
	}
	return parsed
}

// mappersDeclared reads each declareMapper(mapperDecl{...}) call of the source, its files in the
// order of their names, and answers a line, at the call's position, for each call it cannot read
// (readDeclaration).
func (p packageSource) mappersDeclared() ([]sourcedMapper, []string) {
	var declared []sourcedMapper
	var unreadable []string
	for _, name := range slices.Sorted(maps.Keys(p.files)) {
		ast.Inspect(p.files[name], func(node ast.Node) bool {
			call, isCall := node.(*ast.CallExpr)
			if !isCall {
				return true
			}
			if fun, named := call.Fun.(*ast.Ident); !named || fun.Name != declareMapperName {
				return true
			}
			mapper, problem := readDeclaration(call)
			if problem != "" {
				unreadable = append(unreadable, p.positions.Position(call.Pos()).String()+": "+problem)
				return false
			}
			mapper.file = name
			declared = append(declared, mapper)
			return false
		})
	}
	return declared, unreadable
}

// readDeclaration reads one declareMapper call: the Event of its mapperDecl literal, a string
// literal, and the type its Map converts to, one of mapperKinds. It answers what it cannot read
// instead: an argument that is no mapperDecl literal, an Event that is no string literal, a Map
// that is no such conversion, and a literal with no Event or no Map.
func readDeclaration(call *ast.CallExpr) (sourcedMapper, string) {
	const noLiteral = "its argument is no mapperDecl literal"
	if len(call.Args) != 1 {
		return sourcedMapper{}, noLiteral
	}
	literal, isLiteral := call.Args[0].(*ast.CompositeLit)
	if !isLiteral {
		return sourcedMapper{}, noLiteral
	}
	if kind, named := literal.Type.(*ast.Ident); !named || kind.Name != reflect.TypeOf(mapperDecl{}).Name() {
		return sourcedMapper{}, noLiteral
	}
	var declared sourcedMapper
	for _, element := range literal.Elts {
		pair, keyed := element.(*ast.KeyValueExpr)
		if !keyed {
			return sourcedMapper{}, "its mapperDecl literal does not name its fields"
		}
		key, named := pair.Key.(*ast.Ident)
		if !named {
			continue
		}
		switch key.Name {
		case "Event":
			value, isLiteral := pair.Value.(*ast.BasicLit)
			if !isLiteral || value.Kind != token.STRING {
				return sourcedMapper{}, "its Event is no string literal"
			}
			event, err := strconv.Unquote(value.Value)
			if err != nil {
				return sourcedMapper{}, "its Event is no string literal"
			}
			declared.event = event
		case "Map":
			const noConversion = "its Map is no conversion to envelopeMapper or observationMapper"
			conversion, isCall := pair.Value.(*ast.CallExpr)
			if !isCall {
				return sourcedMapper{}, noConversion
			}
			typeName, named := conversion.Fun.(*ast.Ident)
			if !named || mapperKinds[typeName.Name] == nil {
				return sourcedMapper{}, noConversion
			}
			declared.mapper = mapperKinds[typeName.Name]
		}
	}
	switch {
	case declared.event == "":
		return sourcedMapper{}, "it names no Event"
	case declared.mapper == nil:
		return sourcedMapper{}, "it names no Map"
	}
	return declared, ""
}

// mapperFileRefusals names, sorted, each way source and registry break the file-name rule: a
// declaration the walk cannot read, one whose event githubMapperFile refuses, one in a file other
// than the one githubMapperFile names, a file that declares its own mapper more than once, and a
// kind and event of which the registry holds another count of declarations than the source's
// declareMapper(mapperDecl{...}) literals declare, which a declaration written in another form, or
// a file go build leaves out, makes.
func mapperFileRefusals(source packageSource, registry []mapperDecl) []string {
	declared, refusals := source.mappersDeclared()
	type kindEvent struct{ kind, event string }
	inSource := map[kindEvent]int{}
	inOwnFile := map[string][]sourcedMapper{}
	for _, m := range declared {
		key := kindEvent{m.mapper.kind(), m.event}
		inSource[key]++
		want, err := githubMapperFile(m.event, m.mapper)
		switch {
		case err != nil:
			refusals = append(refusals, fmt.Sprintf("%s declares the %s mapper of %s: %v", m.file, key.kind, m.event, err))
		case m.file != want:
			refusals = append(refusals, fmt.Sprintf("%s declares the %s mapper of %s, which belongs in %s", m.file, key.kind, m.event, want))
		default:
			inOwnFile[m.file] = append(inOwnFile[m.file], m)
		}
	}
	for file, own := range inOwnFile {
		if len(own) > 1 {
			refusals = append(refusals, fmt.Sprintf("%s declares the %s mapper of %s %d times, want once", file, own[0].mapper.kind(), own[0].event, len(own)))
		}
	}
	inRegistry := map[kindEvent]int{}
	for _, d := range registry {
		inRegistry[kindEvent{kindOf(d.Map), d.Event}]++
	}
	for key := range inRegistry {
		if _, counted := inSource[key]; !counted {
			inSource[key] = 0
		}
	}
	for key, count := range inSource {
		if count != inRegistry[key] {
			refusals = append(refusals, fmt.Sprintf("the registry holds %d %s mappers of %s, and the package's files declare %d as declareMapper(mapperDecl{...}) literals", inRegistry[key], key.kind, key.event, count))
		}
	}
	slices.Sort(refusals)
	return refusals
}

// declarationSource is a package-level declaration of the mapper m of event, as a mapper file
// writes it. Its Map converts a nil function, since nothing calls it.
func declarationSource(event string, m githubMapper) string {
	return fmt.Sprintf("\nvar _ = %s(%s{Event: %q, Actions: everyAction(), Map: %s(nil)})\n",
		declareMapperName, reflect.TypeOf(mapperDecl{}).Name(), event, reflect.TypeOf(m).Name())
}

// Each mapper is declared in the file githubMapperFile names for its event and kind, and that file
// declares it alone, once. The name is what makes two branches that map one event meet as one
// file added twice, which git refuses to merge, rather than as two files that merge cleanly and
// map the event twice. The walk reads the package's own source, so a file whose name nobody held
// to the rule fails here rather than at a merge, and it counts the source's declarations against
// the registry, so a mapper the registry holds that no file declares in the form fails too. The
// sub-test is the negative control: a declaration of another event planted in the first file that
// declares a mapper is named, and nothing else is; while the registry is empty, the files are
// synthetic, one for each of syntheticMappers, which the walk must pass whole.
func TestEachMapperIsDeclaredInTheFileItsNameNames(t *testing.T) {
	t.Parallel()
	sources := readPackageSource(t)
	t.Run("control: a declaration planted in another mapper's file fails the walk, and nothing else does", func(t *testing.T) {
		base, registry := sources, mapperRegistry
		if len(registry) == 0 {
			base, registry = map[string][]byte{}, syntheticMappers()
			for _, d := range registry {
				name, err := githubMapperFile(d.Event, d.Map)
				if err != nil {
					t.Fatalf("the synthetic %s mapper of %s has no file: %v", d.Map.kind(), d.Event, err)
				}
				base[name] = []byte("package contracts\n" + declarationSource(d.Event, d.Map))
			}
		}
		baseRefusals := mapperFileRefusals(parseSource(t, base), registry)
		if len(mapperRegistry) == 0 && len(baseRefusals) > 0 {
			t.Fatalf("the walk refuses the synthetic files, which keep the rule:\n%s", strings.Join(baseRefusals, "\n"))
		}
		declared, _ := parseSource(t, base).mappersDeclared()
		if len(declared) == 0 {
			t.Fatal("no file declares a mapper, so no declaration can be planted beside one")
		}
		host := declared[0].file
		const plantedEvent = "planted_event"
		planted := maps.Clone(base)
		planted[host] = append(slices.Clone(base[host]), declarationSource(plantedEvent, envelopeMapper(nil))...)
		plantedRegistry := append(slices.Clone(registry), mapperDecl{Event: plantedEvent, Actions: everyAction(), Map: envelopeMapper(nil)})
		want := append(slices.Clone(baseRefusals), fmt.Sprintf("%s declares the envelope mapper of %s, which belongs in github_%s.go", host, plantedEvent, plantedEvent))
		slices.Sort(want)
		if got := mapperFileRefusals(parseSource(t, planted), plantedRegistry); !slices.Equal(got, want) {
			t.Fatalf("the walk answered:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	if len(mapperRegistry) == 0 {
		t.Fatal(emptyMapperRegistry)
	}
	if refusals := mapperFileRefusals(parseSource(t, sources), mapperRegistry); len(refusals) > 0 {
		t.Fatalf("mappers not declared one to a file of its name:\n%s", strings.Join(refusals, "\n"))
	}
}

// textObject is the key, in a delivery's body, of the object whose text text names: its
// user.login is the text's author, and its author_association that author's association with
// the repository. It is false for noText and for a text this test does not know.
func textObject(text githubText) (string, bool) {
	switch text {
	case commentText:
		return "comment", true
	case reviewText:
		return "review", true
	case issueText:
		return "issue", true
	case pullRequestText:
		return "pull_request", true
	}
	return "", false
}

// Every envelope that carries the text of a comment, a review, an issue or a pull request carries
// its author's author_association beside its author, in every copy the mapper makes (a mention
// copy too), so that a reader, the Legion daemon or an agent session, tells the words of a member
// of the repository from a stranger's without a read of GitHub. For each declaration whose Text
// names such a text, the walk maps the recorded payload of each action it maps and requires each
// envelope's payload to carry author and author_association equal to the recorded object's
// user.login and author_association. The walk is over the registry, and fails where no
// declaration names a text, so a registry whose Text fields were left unset reads nothing and
// fails rather than passes.
func TestEveryTextEnvelopeCarriesAuthorAssociation(t *testing.T) {
	t.Parallel()
	if len(mapperRegistry) == 0 {
		t.Fatal(emptyMapperRegistry)
	}
	walked := 0
	for _, d := range mapperRegistry {
		if d.Text == noText {
			continue
		}
		object, known := textObject(d.Text)
		if !known {
			t.Errorf("the %s mapper of %s names a text this test does not know (%d)", kindOf(d.Map), d.Event, d.Text)
			continue
		}
		mapEnvelopes, isEnvelope := d.Map.(envelopeMapper)
		if !isEnvelope || mapEnvelopes == nil {
			t.Errorf("the %s mapper of %s says its envelopes carry a %s's text, and it maps no envelope", kindOf(d.Map), d.Event, object)
			continue
		}
		for _, action := range declaredActions(t, d) {
			walked++
			pair := describePair(d.Event, action)
			path := filepath.Join(recordedGithubPayloads, recordedPayloadName(d.Event, action))
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Errorf("%s: read its recorded payload: %v", pair, err)
				continue
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("%s: decode its recorded payload %s: %v", pair, path, err)
				continue
			}
			author := nestedString(body, object, "user", "login")
			association := nestedString(body, object, "author_association")
			if author == "" || association == "" {
				t.Errorf("%s: its recorded payload %s carries no %s.user.login or no %s.author_association to hold the envelopes to", pair, path, object, object)
				continue
			}
			envelopes, err := mapEnvelopes(githubDelivery{Event: d.Event, ID: "author-association-" + recordedPayloadName(d.Event, action), Body: raw, MentionTrigger: "@legion"})
			if err != nil {
				t.Errorf("%s: the mapper refuses its recorded payload: %v", pair, err)
				continue
			}
			if len(envelopes) == 0 {
				t.Errorf("%s: the mapper maps its recorded payload to no envelope", pair)
			}
			for _, envelope := range envelopes {
				var payload map[string]any
				if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
					t.Errorf("%s: the envelope on %s carries no JSON payload: %v", pair, envelope.Topic, err)
					continue
				}
				if got := stringValue(payload["author"]); got != author {
					t.Errorf("%s: the envelope on %s carries author %q, want %q, the recorded %s's", pair, envelope.Topic, got, author, object)
				}
				if got := stringValue(payload["author_association"]); got != association {
					t.Errorf("%s: the envelope on %s carries author_association %q, want %q, the recorded %s's", pair, envelope.Topic, got, association, object)
				}
			}
		}
	}
	if walked == 0 {
		t.Fatal("no declaration says its envelopes carry the text of a comment, a review, an issue or a pull request, so the walk read nothing")
	}
}
