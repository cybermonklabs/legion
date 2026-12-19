//go:build !race

// The census is static, as the copy-lock guard whose graph it reads: it reads the module's
// source, so the race detector adds nothing to it.

package api

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The packages and functions the census reads a refusal by, named as the graph names them. The
// planted module of TestTheCapabilityRuleCensusSeesAPlantedRule declares its stand-ins under the
// same paths and names, so the control reads them exactly as the census over the server does.
const (
	censusAPIPath    = "github.com/sjawhar/envoy/internal/dispatch/api"
	censusCodePath   = censusAPIPath + "/apicode"
	censusModelPath  = "github.com/sjawhar/envoy/internal/dispatch/model"
	censusAccessPath = "github.com/sjawhar/envoy/internal/dispatch/access"
	censusStorePath  = "github.com/sjawhar/envoy/internal/dispatch/store"

	censusRouteLayers      = "api.server.routeLayers"
	censusJudgeStep        = "api.server.judgeStep"
	censusRuleAtCallOf     = "api.ruleAtCallOf"
	censusJudgeDeclaration = "api.declareCapabilityJudge"

	censusFromHandler = "its handler"
	censusFromLayers  = "routeLayers"
)

// censusCodeWriters are refusalPair and the writers that write the code they are given: the index
// of the argument that holds the code, and of the one that holds a status that overrides the code's
// own (-1 for none, and a 0 there leaves the code's own).
var censusCodeWriters = map[string][2]int{
	"api.writeError":          {2, -1},
	"api.writeErrorAt":        {2, 3},
	"api.writeVersionedError": {2, 3},
	"api.refusalPair":         {1, -1},
}

// censusFixedWriters write one refusal of their own on every call, so the function that calls one
// makes that refusal. handlerErrorWriters' writers that take no error join them (readErrorWriters).
var censusFixedWriters = []string{"api.refuseMissingScope"}

// censusAccessPredicates decide whether a caller reads a project; a write answers their false as
// not found.
var censusAccessPredicates = []string{"access.CredentialCovers", "api.viewerReads"}

// censusRowTypes are the types of package model a read of the stored rows returns: a function that
// takes one decides on what a read loaded.
var censusRowTypes = []string{
	"Artifact", "ArtifactReview", "Ask", "Comment", "Handoff", "Issue", "IssueClaim", "Message",
	"Project", "SpecCheckResult", "Version",
}

// censusStoreParameters are the parameter types a function reads the stored rows through.
var censusStoreParameters = []string{
	censusAPIPath + ".queryer", censusStorePath + ".Queryer", "github.com/jackc/pgx/v5.Tx",
}

// censusReadReceivers are the types whose Query, QueryRow and SendBatch read the stored rows.
var censusReadReceivers = []string{
	censusAPIPath + ".queryer", censusStorePath + ".Queryer", censusStorePath + ".Pool",
	"github.com/jackc/pgx/v5.Tx", "github.com/jackc/pgx/v5.Conn",
	"github.com/jackc/pgx/v5/pgxpool.Pool", "github.com/jackc/pgx/v5/pgxpool.Conn", "github.com/jackc/pgx/v5/pgxpool.Tx",
}

// censusJudgeStepReach is the key under which judgeReach keeps what judgeStep alone reaches, which
// every route's layer rules are compared with, a route that no judge names yet included.
const censusJudgeStepReach = "judgeStep"

// TestEveryRuleAMappedWriteRunsIsJudgedByTheCapabilityRoute holds the capability route
// (POST /api/v2/me/capability-checks) to every rule a write it answers for runs. It covers each
// route a step can be planned for: each binding of goingToolRoutesV2, and each mounted /api/v2
// route other than a GET with a CLI binding (a GET binding plans a NO_DECLARATION gap). For each,
// every rule the walk reaches from the row's handler (ruleInventory says what a rule and the walk
// are) must be reached from the judge declareCapabilityJudge names for that route, and every rule
// it reaches from routeLayers must be reached from judgeStep; a covered route that no judge names,
// and a judge's route that is not covered, fail too.
//
// The comparison is per route and static. A predicate that a shared helper runs for some calls of
// a route counts for every call of it, and a rule the handler makes inline is reached from the
// handler alone, so it fails until it moves into a predicate that the handler and the judge both
// call. It counts no not-found: a read that finds no row (pgx.ErrNoRows, answered 404) is a
// target's answer, which judgeStep reads itself, so the census leaves that error out of the
// refusals of other packages too; an access predicate's not-found counts as a rule except where it
// is the read of a target readStepTargets judges (readIssueCreate's access.CredentialCovers check
// of the body-named project), and a function's own 404 for a body-named row readStepTargets judges
// is left out too (FindNodeUnderIssue's 404 NOT_FOUND, for a lens's on and triggered_by), each a
// site stop of capabilityCensusStops with that reason. TestTheCapabilityRuleCensusSeesAPlantedRule
// holds the census to each form of a refusal and each condition of a rule, so it cannot pass by
// seeing nothing.
func TestEveryRuleAMappedWriteRunsIsJudgedByTheCapabilityRoute(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	stops, problems := capabilityCensusStops(graph)
	inventory := ruleInventory(graph, capabilityCensusRows(t, graph), stops)
	reach, faults := judgeReach(graph, stops)
	faults = append(faults, problems...)
	faults = append(faults, stops.unknown(graph, inventory)...)
	faults = append(faults, censusAnalysisOf(graph).problems...)
	if lines := ruleCensus(inventory, reach, faults); len(lines) > 0 {
		t.Fatalf("a write the capability route answers for runs a rule the route does not reach:\n\t%s\n"+
			"Call the predicate that decides each rule from the route's judge (declareCapabilityJudge) as the write "+
			"calls it, or name it at-call (ruleAtCallOf) where only the write itself or an outside read decides it; "+
			"a rule of routeLayers is judgeStep's. A stop the walk shows goes into capabilityCensusStops with its reason.",
			strings.Join(lines, "\n\t"))
	}
}

// TestEveryCensusRuleHasAMatrixState holds the verdict matrix (capability_matrix_test.go) to the
// census: each rule the walk reaches from a covered route's handler, outside every stop, that the
// route's judge does not name at-call has a state in a family's capabilityMatrixStates literal,
// read from the source of the capability_matrix_<family>_test.go files: a case of a tool bound to
// that route whose state makes the rule refuse, or why no fixture can produce its refusal, or the
// binding whose fixed body no planned step's inputs reach its branch from. A state keyed
// "<METHOD> <pattern> <rule>" holds for that route alone, in place of the rule's own, so a reason
// that holds on one route exempts no other. The rules of routeLayers are the credential classes'
// own, which each case meets for every class. Each case a state names is one a family declares.
func TestEveryCensusRuleHasAMatrixState(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	stops, _ := capabilityCensusStops(graph)
	inventory := ruleInventory(graph, capabilityCensusRows(t, graph), stops)
	reach, _ := judgeReach(graph, stops)
	states, cases, lines := capabilityMatrixSource(t)
	bound := map[string][]string{}
	for tool, bindings := range goingToolRoutesV2 {
		for _, binding := range bindings {
			bound[tool] = append(bound[tool], binding.Method+" "+binding.Pattern)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(inventory)) {
		for _, rule := range inventory[route] {
			if _, named := reach[route].atCall[rule.function]; rule.origin != censusFromHandler || named {
				continue
			}
			state, held := states[route+" "+rule.function]
			if !held {
				state, held = states[rule.function]
			}
			asks := slices.ContainsFunc(state.cases, func(named string) bool {
				tool, _, _ := strings.Cut(named, "/")
				return slices.Contains(bound[tool], route)
			})
			switch {
			case !held:
				lines = append(lines, fmt.Sprintf("%s: %s has no state in a capabilityMatrixStates literal", route, rule.function))
			case state.noFixture == "" && state.noInput == "" && !asks:
				lines = append(lines, fmt.Sprintf("%s: the states of %s (%s) ask no tool bound to this route", route, rule.function, strings.Join(state.cases, ", ")))
			}
		}
	}
	for _, rule := range slices.Sorted(maps.Keys(states)) {
		for _, named := range states[rule].cases {
			if !cases[named] {
				lines = append(lines, fmt.Sprintf("the state of %s names %s, which no capabilityMatrixCase literal declares", rule, named))
			}
		}
	}
	slices.Sort(lines)
	if lines = slices.Compact(lines); len(lines) > 0 {
		t.Fatalf("a census rule of a mapped route has no state in the verdict matrix:\n\t%s\n"+
			"Give it a case whose state makes it refuse, in its family's capability_matrix_<family>_test.go, and name that case "+
			"in the family's capabilityMatrixStates, or name there why no fixture can produce its refusal (noFixture) or the "+
			"binding whose fixed body no planned step's inputs reach it from (noInput).", strings.Join(lines, "\n\t"))
	}
}

// capabilityMatrixSource reads every capabilityMatrixStates literal of the capability_matrix_*
// test files, merged by rule (a rule two families' literals name takes the cases of both), every
// "<tool>/<state>" of their capabilityMatrixCase literals, and each part of either it cannot read.
func capabilityMatrixSource(t *testing.T) (map[string]capabilityMatrixState, map[string]bool, []string) {
	t.Helper()
	paths, err := filepath.Glob("capability_matrix_*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]capabilityMatrixState{}
	cases := map[string]bool{}
	var faults []string
	files := token.NewFileSet()
	for _, path := range paths {
		file, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		unread := func(node ast.Node, what string) {
			faults = append(faults, fmt.Sprintf("%s: %s, which the matrix's census reads only as string literals", files.Position(node.Pos()), what))
		}
		readCase := func(literal *ast.CompositeLit) {
			fields := literalFields(literal)
			tool, toolRead := stringOf(fields["tool"])
			state, stateRead := stringOf(fields["state"])
			if !toolRead || !stateRead {
				unread(literal, "a capabilityMatrixCase whose tool or state is not written")
				return
			}
			cases[tool+"/"+state] = true
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if array, ok := literal.Type.(*ast.ArrayType); ok && identName(array.Elt) == "capabilityMatrixCase" {
				for _, element := range literal.Elts {
					if each, ok := element.(*ast.CompositeLit); ok {
						readCase(each)
					}
				}
				return false
			}
			switch identName(literal.Type) {
			case "capabilityMatrixCase":
				readCase(literal)
				return false
			case "capabilityMatrixStates":
				for _, element := range literal.Elts {
					pair, paired := element.(*ast.KeyValueExpr)
					value, valued := ast.Node(nil), false
					if paired {
						value, valued = pair.Value.(*ast.CompositeLit)
					}
					rule, named := "", false
					if paired {
						rule, named = stringOf(pair.Key)
					}
					if !named || !valued {
						unread(element, "a capabilityMatrixStates entry whose rule or state is not written")
						continue
					}
					fields := literalFields(value.(*ast.CompositeLit))
					state := states[rule]
					if listed, ok := fields["cases"].(*ast.CompositeLit); ok {
						for _, each := range listed.Elts {
							named, read := stringOf(each)
							if !read {
								unread(each, "a case of "+rule+" that is not written")
								continue
							}
							state.cases = append(state.cases, named)
						}
					}
					for name, reason := range map[string]*string{"noFixture": &state.noFixture, "noInput": &state.noInput} {
						if fields[name] == nil {
							continue
						}
						if *reason, named = stringOf(fields[name]); !named {
							unread(fields[name], "a "+name+" of "+rule+" that is not written")
						}
					}
					states[rule] = state
				}
				return false
			}
			return true
		})
	}
	return states, cases, faults
}

// literalFields is each keyed field of literal by its name.
func literalFields(literal *ast.CompositeLit) map[string]ast.Expr {
	fields := map[string]ast.Expr{}
	for _, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			fields[identName(pair.Key)] = pair.Value
		}
	}
	return fields
}

// identName is the name expression is written as, "" for any other expression.
func identName(expression ast.Expr) string {
	if ident, ok := expression.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

// stringOf is the value of a string literal, or of string literals joined with +, and false for any
// other expression.
func stringOf(expression ast.Expr) (string, bool) {
	if joined, ok := expression.(*ast.BinaryExpr); ok && joined.Op == token.ADD {
		left, leftRead := stringOf(joined.X)
		right, rightRead := stringOf(joined.Y)
		return left + right, leftRead && rightRead
	}
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

// capabilityCensusRows is the table's row of each route the census covers, named by those routes
// alone.
func capabilityCensusRows(t *testing.T, graph *lockGraph) []sourceRow {
	t.Helper()
	covered := map[string]bool{}
	for _, bindings := range goingToolRoutesV2 {
		for _, binding := range bindings {
			covered[binding.Method+" "+binding.Pattern] = true
		}
	}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.Method != http.MethodGet && strings.HasPrefix(route.Pattern, "/api/v2/") && len(route.CLI) > 0 {
			covered[route.Method+" "+route.Pattern] = true
		}
	}
	var rows []sourceRow
	read := map[string]bool{}
	for _, row := range tableRowsInSource(t, graph) {
		names := slices.DeleteFunc(slices.Clone(row.names), func(name string) bool { return !covered[name] })
		if len(names) == 0 {
			continue
		}
		rows = append(rows, sourceRow{names: names, handler: row.handler})
		for _, name := range names {
			read[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(covered)) {
		if !read[name] {
			t.Errorf("the census reads no row off the source for %s, which a step can be planned for", name)
		}
	}
	return rows
}

// capabilityCensusStops are the census's stops over the server, each with its reason, and each
// name of a form or a stop that the graph no longer holds.
func capabilityCensusStops(graph *lockGraph) (censusStops, []string) {
	var problems []string
	for _, name := range append(append(slices.Sorted(maps.Keys(censusCodeWriters)), censusFixedWriters...), censusAccessPredicates...) {
		if graph.named[name] == nil {
			problems = append(problems, name+", a function the census reads a refusal by, is gone: point the census at its replacement")
		}
	}
	walk := censusWriterStops(graph)
	for _, fn := range graph.functions {
		file := filepath.Base(fn.source.path)
		reason, stopped := capabilityCensusFileStops[file]
		switch {
		case stopped && graph.named[fn.name] == fn && strings.HasSuffix(filepath.ToSlash(fn.source.path), "/internal/dispatch/api/"+file):
			walk[fn.name] = reason
		case strings.HasPrefix(fn.name, "api.drainingWriter.") || strings.HasPrefix(fn.name, "api.displayTreeReader."):
			walk[fn.name] = capabilityCensusTypeStops[strings.Split(fn.name, ".")[1]]
		}
	}
	for name, reason := range capabilityCensusWalkStops {
		walk[name] = reason
	}
	site := map[string]map[string]string{}
	for name, codes := range capabilityCensusSiteStops {
		site[name] = maps.Clone(codes)
	}
	analysis := censusAnalysisOf(graph)
	for _, stop := range capabilityCensusLiteralStops {
		var named []string
		for _, fn := range graph.functions {
			if !strings.HasPrefix(fn.name, "the function literal at ") || !strings.HasSuffix(fn.name, " in "+stop.in) {
				continue
			}
			if slices.ContainsFunc(analysis.functions[fn].refusals, func(made madeRefusal) bool {
				return slices.ContainsFunc(made.codes, func(code censusCode) bool { return code.key() == stop.code })
			}) {
				named = append(named, fn.name)
			}
		}
		if len(named) != 1 {
			problems = append(problems, fmt.Sprintf("the site stop of %s's function literal that makes %s names %d literals, want 1: point it at the literal that makes it", stop.in, stop.code, len(named)))
			continue
		}
		site[named[0]] = map[string]string{stop.code: stop.reason}
	}
	return censusStops{walk: walk, site: site, route: capabilityCensusRouteStops}, problems
}

// capabilityCensusFileStops are the files of package api whose functions the walk does not enter.
var capabilityCensusFileStops = map[string]string{
	"decode_v2.go":     "the decoder judges the request's shape, and judgeStep decodes the step's body through it",
	"display_trees.go": "the display trees of an answer's body, which shape what a reader reads and refuse nothing",
	"text_trees.go":    "the display trees of an answer's body, which shape what a reader reads and refuse nothing",
	"event_trees.go":   "the display trees of an answer's body, which shape what a reader reads and refuse nothing",
}

// capabilityCensusTypeStops are the types of package api whose methods the walk does not enter.
var capabilityCensusTypeStops = map[string]string{
	"drainingWriter":    "the body drain, which an interface call of a http.ResponseWriter method reaches, refuses nothing",
	"displayTreeReader": "the display trees of an answer's body, which shape what a reader reads and refuse nothing",
}

// capabilityCensusWalkStops are the functions of the server the walk does not enter, but the
// writers and those capabilityCensusFileStops and capabilityCensusTypeStops name.
var capabilityCensusWalkStops = map[string]string{
	"api.checkGoingArguments":            "the tool schema judges the call's shape, which the capability route refuses 400 INVALID_BODY before any step",
	"api.server.keyedWrites":             "the keyed layer judges the request's Idempotency-Key, which no step sends",
	"api.server.refuseChangedLogin":      "it judges the request's Dispatch-Login header, which no step sends",
	"api.server.withinGoingRun":          "a step is judged as the call made for no going run",
	"api.server.asOfGate":                "it answers an as_of query, which the going call never sends",
	"api.server.optionalActor":           "the caller's own resolution, which runs for the capability request itself",
	"api.server.queueIssueComment":       "the system actor's comment of a status-change option, at a visibility the code fixes: the graph writes beneath it are over a node and words the server builds, and policy.actor reaches the words only as a code span cut to 64 runes",
	"api.server.checkBlockAttributes":    "it makes no refusal of its own, only the results route reaches it, and every refusal beneath it comes from stored state no write of this server produces; the attributes it reads are what refuseCheckProvedByCI's at-call judges",
	"api.server.missingDocumentAnswer":   "the not-found answer of a path target, which judgeStep answers at-call TARGET_NOT_READABLE where the target is missing or unreadable",
	"api.seenBy":                         "a viewer filter: it leaves out of an answer's body what the caller may not read, and refuses nothing",
	"docs.LoggedError":                   "it renders an error for the operator's log line, and refuses nothing",
	"api.server.readThroughPullRequests": "it stores what GitHub says about a commit's pull requests after the result's own transaction committed; a failure is only logged",
	"api.scanSearchRows":                 "it reads search hits into an answer's body, as the related-item check of a write's advice does after its commit, and refuses nothing",
	"api.storedMarkdown":                 "the near-copy gate's reading of a spec as the store would hold it: markdown the parse or the render refuses is handed back as it came, so it refuses nothing",
	"api.readDocumentBlocks":             "the advice's count of a document's blocks: markdown the parse refuses leaves the count out of the advice, so it refuses nothing",
	"api.server.anchorBlock":             "the anchor's block position in a write's read-back: a document it cannot read leaves the answer without the position, and it returns only the request's own context error, so it refuses nothing",
}

// capabilityCensusSiteStops are the refusals of the server the census does not count, by the
// function that makes each and its code (an access predicate's not-found by the predicate's name).
var capabilityCensusSiteStops = map[string]map[string]string{
	"api.lockPatchOwnersAndParent": {"PARENT_CONTENDED": "a bounded retry whose target another writer moved at every attempt, which no read can judge"},
	"api.server.planStatusChange":  {"PARENT_CONTENDED": "a bounded retry whose target another writer moved at every attempt, which no read can judge"},
	"api.server.answerContendedClaim": {
		"CLAIM_CONTENDED": "a bounded retry whose claim holder another writer moved at every attempt, which no read can judge",
	},
	"api.server.recordResultWithFreshWords": {"CHECK_CONTENDED": "a bounded retry whose check another writer reworded at every attempt, which no read can judge"},
	"api.server.writeComment":               {"ROUTE_CHANGED": "a bounded retry whose delivery route another writer moved at every attempt (resolveThenLock), which no read can judge"},
	"api.server.deliverMessageResuming":     {"MESSAGE_TARGET_CHANGED": "a bounded retry whose target another writer moved at every attempt (resolveThenLock), which no read can judge"},
	"api.server.writeIssue":                 {"RANK_CONTENDED": "a bounded retry whose board placement another writer moved at every attempt, which no read can judge"},
	"api.writeReasoningNodes": {
		"NODE_GONE": "the store's write finds the document a lens stands on removed while the write waited for the issue's owner lock (graphstore.NoDocumentRowError), another writer's change, which no read can judge",
	},
	"api.server.syncProjectSources": {
		"SOURCE_NOT_FOUND": "the import's own listing of the project's sources, which the sync reaches only after projectSourcesRefusal read them: only another writer's removal of every source in between makes it refuse, which no read can judge",
	},
	"api.writeExternalLinks": {
		"EXTERNAL_LINK_TAKEN": "the unique index's own branch, the answer to a race after refuseTakenExternalLinks read the links' owners in the write's read phase",
	},
	"api.server.createProjectFrom": {
		"PROJECT_EXISTS": "each unique index's own branch, the answer to a race after heldProjectKeyRefusal read both rows the indexes guard in the write's transaction",
	},
	"api.markStatusChangeFinished":   {"KEY_IN_FLIGHT": censusKeyedReason},
	"api.server.resumedStatusChange": {"KEY_IN_FLIGHT": censusKeyedReason},
	"api.server.readIssueCreate": {
		"access.CredentialCovers": "the read of the body-named project, a target readStepTargets judges, which answers at-call TARGET_NOT_READABLE where it is missing or unreadable",
	},
	"api.FindNodeUnderIssue": {
		"NOT_FOUND": "the read of a lens's on or triggered_by, a body-named row readStepTargets judges as a target, which answers a missing node and one the caller may not see alike",
	},
	// The resolution of a path's targets, which judgeStep answers through the same cores: their
	// not-found answer and the caller's read rule alone. Each other refusal they make or reach
	// counts as a rule of each route whose handler reaches them.
	"api.server.resolvePathValue":       {"": censusTargetReason},
	"api.server.requireIssueV2":         {"ISSUE_NOT_FOUND": censusTargetReason},
	"api.server.requireAskV2":           {"ASK_NOT_FOUND": censusTargetReason},
	"api.server.askV2ByID":              {"ASK_NOT_FOUND": censusTargetReason},
	"api.server.requireCommentV2":       {"COMMENT_NOT_FOUND": censusTargetReason},
	"api.server.requireMessageV2":       {"MESSAGE_NOT_FOUND": censusTargetReason},
	"api.server.requireResultV2":        {"RESULT_NOT_FOUND": censusTargetReason},
	"api.readRetractedResult":           {"RESULT_NOT_FOUND": censusTargetReason},
	"api.loadArtifactRowByIDWith":       {"ARTIFACT_NOT_FOUND": censusTargetReason},
	"api.server.loadProject":            {"PROJECT_NOT_FOUND": censusTargetReason},
	"api.server.callerReads":            {"api.viewerReads": censusTargetReason},
	"api.server.documentsHiddenFrom":    {"api.viewerReads": censusTargetReason},
	"api.server.readsDocumentProjectOf": {"api.viewerReads": censusTargetReason},
}

// censusTargetReason is why the census does not count the not-found answer of a path target, and
// the caller's read rule of one.
const censusTargetReason = "the resolution of a path target, which judgeStep reads through the same core and answers at-call TARGET_NOT_READABLE where the target is missing or unreadable"

// censusKeyedReason is why the census does not count the keyed layer's refusals.
const censusKeyedReason = "the keyed layer's refusal of a request whose Idempotency-Key another request holds, which no step sends"

// capabilityCensusLiteralStops are site stops at one refusal of a function literal, named by the
// function that declares it and the code it makes, since a literal's name holds its line.
var capabilityCensusLiteralStops = []struct{ in, code, reason string }{
	{"api.queueDeletedPostSettlement", "DELETE_CONTENDED", "the settle's Query callback refuses a send another writer moved while the delete was written, which no read can judge"},
	{"api.server.commentActionAs", "ALREADY_ACTIONED", "the update's Exec callback answers a race over its affected-row count; the inline check of a decided suggestion before it is the stored-row rule"},
	{"api.queueRequestKeyRecovery", "KEY_IN_FLIGHT", censusKeyedReason},
	{"api.queueStatusChangeStep", "KEY_IN_FLIGHT", censusKeyedReason},
	{"api.server.refuseUploadToAClosedIssue", "ISSUE_NOT_FOUND", "the upload gate's not-found of its issue is the target's answer, which judgeStep answers TARGET_NOT_READABLE where closedOwnerRefusal finds the issue unreadable"},
}

// capabilityCensusRouteStops are the (route, entry) and (route, rule) pairs the census does not
// count on that route, each with its reason; a general route stop names the at-call its step ends
// at, which the route's judge must name.
var capabilityCensusRouteStops = map[string]map[string]routeStop{
	"PATCH /api/v2/issues/{key}":           censusIssuePatchStops,
	"PATCH /api/v2/asks/{id}":              withStops(censusRunOnlyWrites, censusAskRewordStops),
	"PATCH /api/v2/comments/{id}":          withStops(censusRunOnlyWrites, censusCommentEditStops),
	"DELETE /api/v2/comments/{id}":         withStops(censusRunOnlyWrites, censusCommentDeleteStops),
	"PATCH /api/v2/messages/{id}":          withStops(censusRunOnlyWrites, censusMessageCorrectionStops),
	"DELETE /api/v2/messages/{id}":         withStops(censusRunOnlyWrites, censusMessageCorrectionStops, censusMessageDeleteStops),
	"POST /api/v2/issues/{key}/comments":   withStops(censusCommentNodeWrites, censusAnchorWrites, censusCommentCreateStops),
	"POST /api/v2/issues":                  censusIssueCreateStops,
	"POST /api/v2/artifacts/{id}/comments": withStops(censusCommentNodeWrites, censusAnchorWrites, censusCommentCreateStops),
	"POST /api/v2/issues/{key}/asks":       withStops(censusAnchorWrites, censusAskCreateStops),
	"POST /api/v2/artifacts/{id}/asks":     withStops(censusAnchorWrites, censusAskCreateStops),
	"PUT /api/v2/asks/{id}/state": {
		"graphstore.QueueCaused":          {reason: censusAskTransitionReason},
		"asks.Settled.Queue":              {reason: censusAskTransitionReason},
		"docs.WriteAskResolution":         {reason: censusAskTransitionReason},
		"docs.WriteAskResolutionAt":       {reason: censusAskTransitionReason},
		"docs.Service.KeepAskBlockInStep": {reason: censusStoredDocumentReason},
		"docs.Service.SettleCopiesOf":     {reason: censusStoredDocumentReason},
		"docs.Ledger.Commit":              {reason: censusAskTransitionCommitReason},
		"docs.Ledger.CommitReading":       {reason: censusAskTransitionCommitReason},
		"specform.ExtractDocument": {reason: "the form of The Spec an approval request's answer judges each document it names by (approvalDocuments, which the judge calls): " +
			"its refusals are over stored version text the parser refuses, stored state no write of this server produces"},
	},
	"PUT /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {reason: censusAskFollowReason},
		"graphstore.QueueCaused": {reason: censusAskFollowReason},
	},
	"DELETE /api/v2/asks/{id}/followers/{session_id}": {
		"asks.Follow":            {reason: "only a follow reaches it (writeAskFollower's follow branch); an unfollow never does"},
		"graphstore.QueueCaused": {reason: "the retraction an unfollow states on the ask's node, over nodes the server builds from the path's ask and session"},
	},
	"POST /api/v2/issues/{key}/results": {
		"api.server.refuseUnknownCommit":         censusAfterProvedByCI,
		"api.issuesOpenForResult":                censusAfterProvedByCI,
		"api.indexedCheckBlock":                  censusAfterProvedByCI,
		"api.server.recordResultUnderOwnerLocks": censusAfterProvedByCI,
		"api.server.refuseResultScreenshots":     censusAfterProvedByCI,
	},
	"POST /api/v2/projects/{key}/architecture-syncs": {
		"architecture.Importer.Sync":        {reason: censusArchitectureImportReason},
		"architecture.Importer.SyncProject": {reason: censusArchitectureImportReason},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		"docs.Service.NamedVersion":    {reason: "the edit's named version, which the write reaches only after ApplyOps, named at-call on every edit", atCall: "docs.Service.ApplyOps"},
		"docs.Service.SnapshotVersion": {reason: "the edit's snapshot, which the write reaches only after ApplyOps, named at-call on every edit", atCall: "docs.Service.ApplyOps"},
		"docs.Ledger.Commit":           {reason: "the commit of the edit's document writes, which the write reaches only after ApplyOps, named at-call on every edit", atCall: "docs.Service.ApplyOps"},
		"graphstore.QueueCaused":       {reason: "the version's block index under its event, which the write reaches only after ApplyOps, named at-call on every edit", atCall: "docs.Service.ApplyOps"},
		"docs.Service.AcquireConditionalEdit": {reason: "the bound of the conditional edits that wait on one document, which only the edits waiting at the call decide, " +
			"as a lock not taken in time: no read can judge it"},
	},
	"POST /api/v2/artifacts/{id}/approval-requests": censusApprovalRequestStops,
	"POST /api/v2/artifacts/{id}/plan-reviews": {
		"docs.Ledger.Commit": {reason: "the ledger refuses only the document writes it applies, and a plan review queues none: its review row and its event"},
	},
	"DELETE /api/v2/artifacts/{id}": {
		"graphstore.Write":       {reason: censusRemovalNodesReason},
		"graphstore.QueueNodes":  {reason: censusRemovalNodesReason},
		"graphstore.QueueCaused": {reason: censusRemovalNodesReason},
		"graphstore.WriteState":  {reason: censusRemovalNodesReason},
	},
	"PUT /api/v2/comments/{id}/state": {
		"docs.Service.NamedVersion":   {reason: "the accepted suggestion's named version, which the write reaches only after AcceptSuggestion, named at-call", atCall: "docs.Service.AcceptSuggestion"},
		"docs.Service.SuggestionKind": {reason: "stored state: both branches ignore its ErrAnchorMissing, and its other refusals are DOC_SCHEMA and the document read's own, which no write of this server produces"},
		"graphstore.QueueCaused": {reason: "the accepted version's block index (commitArtifactVersionEvent), which the write reaches only after AcceptSuggestion, named at-call",
			atCall: "docs.Service.AcceptSuggestion"},
		"docs.Ledger.Commit": {reason: "the ledger's commit refuses only the document writes it applies: on this route an accept's, a reject's and the margin record's, " +
			"which the judge names at-call (AcceptSuggestion, RejectSuggestion, ProjectMark); a state of a thread anchored nowhere commits no document write"},
	},
	"POST /api/v2/issues/{key}/messages":         censusMessageCreateStops,
	"POST /api/v2/agents/{session_id}/messages":  censusMessageCreateStops,
	"POST /api/v2/messages/{id}/replies":         censusMessageReplyStops,
	"POST /api/v2/issues/{key}/artifacts":        censusUploadStops,
	"POST /api/v2/projects/{key}/artifacts":      censusUploadStops,
	"POST /api/v2/agents/{session_id}/artifacts": censusUploadStops,
}

// censusApprovalRequestStops are the entries POST /api/v2/artifacts/{id}/approval-requests
// reaches that no input of a step and no row a write of this server stores can make refuse, or
// whose refusal is no answer of the call.
var censusApprovalRequestStops = map[string]routeStop{
	"docs.Service.Text":           {reason: censusApprovalCoverageReason},
	"docs.Service.TextWithBlocks": {reason: censusApprovalCoverageReason},
	"pmdoc.ParseRendering":        {reason: censusApprovalCoverageReason},
	"pmdoc.Render":                {reason: censusApprovalCoverageReason},
	"specform.ExtractDocument": {reason: "the form of The Spec's parse of the stored version text the request names, which the judge reaches through refuseSpecForm: " +
		"it refuses only stored text the parser refuses, which no write of this server produces"},
	"graphstore.QueueNodes":     {reason: censusApprovalNodesReason},
	"graphstore.QueueCaused":    {reason: censusApprovalNodesReason},
	"asks.PlannedFollow.Queue":  {reason: censusApprovalNodesReason},
	"docs.Ledger.Commit":        {reason: censusApprovalLedgerReason},
	"docs.Ledger.CommitReading": {reason: censusApprovalLedgerReason},
}

const (
	censusApprovalCoverageReason = "the coverage the answer carries (approvalCoverage), read before the request's transaction: a read of it that fails is logged, " +
		"and the request is recorded all the same, so no refusal of it is the call's answer"
	censusApprovalNodesReason  = "the request's node, its facts and its requester's follow (openApprovalAsk, renewApprovalAsk), over nodes and words the server builds"
	censusApprovalLedgerReason = "the ledger refuses only the document writes it applies, and an approval request queues none: " +
		"the request is on no block and has no anchor"
	censusRemovalNodesReason = "the removal's writes of the document's node, gone, of the first node the store did not hold, and of the stale lenses on it, " +
		"gone, over nodes the server builds from the row it removes and the person who removes it"
)

// withStops is the union of each route stop map of stops, a later map's stop in place of an
// earlier one's of the same function.
func withStops(stops ...map[string]routeStop) map[string]routeStop {
	union := map[string]routeStop{}
	for _, each := range stops {
		maps.Copy(union, each)
	}
	return union
}

// censusCommentCreateStops are the entries of a comment's create that no input of a step and no row
// a write of this server stores can make refuse: the follow a session's reply in an ask's thread
// writes, the ledger's commit of the document writes the judge names at-call, and the suggestion
// kind of a stored mark.
var censusCommentCreateStops = map[string]routeStop{
	"asks.PlannedFollow.Queue": {reason: "the follow of the ask a session's reply joins (asks.PlanFollowAuthor): the writer's own follow, over nodes the server builds"},
	"docs.Ledger.Commit": {reason: "the ledger's commit refuses only the document writes it applies: on this route an anchor's mark and the margin records, which the judge " +
		"names at-call (MarkQuote, VerifyMark, ProjectMark); a comment no anchor ties to a document, replying to no anchored root, commits no document write"},
	"docs.Service.SuggestionKind": {reason: censusSuggestionKindReason},
}

// censusCommentEditStops are the entries and rules of PATCH /api/v2/comments/{id} that no input of
// a step and no row a write of this server stores can make refuse: the If-Match an edit of the body
// alone is held to, the ledger's commit of the margin record the judge names at-call, and the
// suggestion kind of a stored mark.
var censusCommentEditStops = map[string]routeStop{
	"api.commentBodyPrecondition": {reason: censusIfMatchReason},
	"api.readCommentBody":         {reason: censusIfMatchReason},
	"docs.Ledger.CommitReading":   {reason: censusIfMatchReason},
	"docs.Ledger.Commit": {reason: "the ledger's commit refuses only the document writes it applies: on this route the margin record, which the judge names at-call " +
		"(ProjectMark) for an anchored thread; an edit of a thread anchored nowhere commits no document write"},
	"docs.Service.SuggestionKind": {reason: censusSuggestionKindReason},
}

// censusCommentDeleteStops are the entries of DELETE /api/v2/comments/{id} that no input of a step
// and no row a write of this server stores can make refuse, or that the delete reaches only past
// the reject of a pending suggestion, which its judge names at-call.
var censusCommentDeleteStops = map[string]routeStop{
	"docs.Service.SettleVersion": {reason: "the version a delete writes once its reject took a pending insert's words out, which it reaches only after " +
		"RejectDeletedCommentSuggestion, named at-call", atCall: "docs.Service.RejectDeletedCommentSuggestion"},
	"refs.PlanItemIndex": {reason: "the delete's clear indexes the empty body it leaves (clearDeletedPostBody), which it cannot refuse"},
	"docs.Ledger.Commit": {reason: "the ledger's commit refuses only the document writes it applies: on this route the reject of a pending suggestion and the margin " +
		"record, which the judge names at-call (RejectDeletedCommentSuggestion, ProjectMark); a delete of a thread anchored nowhere commits no document write"},
	"docs.Service.SuggestionKind": {reason: censusSuggestionKindReason},
}

const (
	censusIfMatchReason        = "PATCH passes editCommentAs no If-Match, so only PUT /api/v2/comments/{id}/body holds the edit to the body read under one"
	censusSuggestionKindReason = "stored state: each caller ignores its ErrAnchorMissing, and its other refusals are DOC_SCHEMA and the document read's own, " +
		"which no write of this server produces"
)

// censusArchitectureImportReason is why the census does not count an architecture source's import
// on the sync route: its refusals never reach the call's answer.
const censusArchitectureImportReason = "the import records its own failure on the source's row (last_error), which the route answers 200 " +
	"with the row; only a failure it could not record reaches the answer, a failed write and no refusal"

// censusAnchorWrites are the live-document entries an anchored comment or ask reaches past the one
// the judge names at-call for its anchor (resolveAnchor): a quote's mark (docs.Service.MarkQuote)
// or a mark it names (docs.Service.VerifyMark), and the join and the snapshot that follow either.
var censusAnchorWrites = map[string]routeStop{
	"docs.Service.JoinWrite": {reason: "the join of a mark's write to the document, which the write reaches only after docs.Service.VerifyMark, named at-call on an anchor that names a mark",
		atCall: "docs.Service.VerifyMark"},
	"docs.Service.SnapshotVersion": {reason: "the anchor's snapshot, which the write reaches only after docs.Service.MarkQuote or docs.Service.VerifyMark, each named at-call on the anchor that reaches it",
		atCall: "docs.Service.MarkQuote"},
}

// censusRunOnlyWrites are the run-only graph writes graphstore.PlanChangedForRun plans, directly
// or through planCommentChangedForRun and planMessageChangedForRun: the zero write for a call made
// for no going run, as the withinGoingRun stop assumes.
var censusRunOnlyWrites = map[string]routeStop{
	"graphstore.PlanChangedForRun": {reason: censusRunOnlyReason},
	"graphstore.QueueNodes":        {reason: censusRunOnlyReason},
	"graphstore.QueueCaused":       {reason: censusRunOnlyReason},
}

const censusRunOnlyReason = "a run-only graph write graphstore.PlanChangedForRun plans, which writes nothing for a call made for no going run"

// censusIssuePatchStops are the run-only graph writes of PATCH /api/v2/issues/{key}
// (censusRunOnlyWrites), and the entries and rules of its close, its reopen and the marked status
// write it shares a core with that no input of a step and no row a write of this server stores can
// make refuse, or whose refusal is no answer of the call.
var censusIssuePatchStops = func() map[string]routeStop {
	stops := maps.Clone(censusRunOnlyWrites)
	maps.Copy(stops, map[string]routeStop{
		"docs.Service.SettleIssueDocuments": {reason: "the settlement a close runs before its transaction (settleIssueBeforeClose): one still short is logged and the close goes on, so no refusal of it is the call's answer"},
		"docs.WriteAskResolution":           {reason: censusAskTransitionReason},
		"docs.WriteRestoredAsks":            {reason: censusAskTransitionReason},
		"asks.Settled.Queue":                {reason: censusAskTransitionReason},
		"docs.Service.FollowClosedIssueVersions": {reason: "a reopen's follow of the versions a settlement wrote while the issue was closed (recordRestoredAsksTx), " +
			"which moves each open approval request and carries an approval as a version's own write does: graph writes over nodes and words the server builds from stored versions"},
		"docs.Ledger.Commit": {reason: "the ledger's commit refuses only the document writes it applies: on this route the close's and the reopen's ask-state writes, " +
			"which the judge names at-call (docs.Service.WriteIssueAskStates), and the reopen's follow of stored versions; a write that queues none commits no document"},
		"api.SpecForm.approvedSpecTexts": {reason: censusReopenSpecFormReason},
		"api.specFormMarkdown":           {reason: censusReopenSpecFormReason},
		"api.specFormResult.refusal":     {reason: censusReopenSpecFormReason},
		"specform.ExtractDocument":       {reason: censusReopenSpecFormReason},
		"api.writeIDTaken": {reason: "the unique index of event_write_ids, which only a marked status write (POST /api/v2/issues/{key}/status-writes) gives a write id: " +
			"a PATCH carries none, so the index never refuses it"},
	})
	return stops
}()

// censusReopenSpecFormReason is why the census does not count the form of The Spec on the PATCH:
// its reopen judges each withdrawn approval request it restores by that form (openRestoredRequests).
const censusReopenSpecFormReason = "a reopen's judgment of each withdrawn approval request it restores by the form of The Spec: a breach leaves the request resolved, " +
	"with the findings as its reason, and the reopen still answers 200, and the reads beneath it refuse only a version a request names that no row holds and " +
	"stored text the parser refuses, stored state no write of this server produces"

// censusIssueCreateStops are the entries and rules of POST /api/v2/issues that no input of a step
// and no row a write of this server stores can make refuse: the nodes the server builds for the
// issue and its spec, the spec's document work, which a create with no spec runs over an empty
// document and a create with one reaches only past SeedText, which the judge names at-call, and the
// existence read of the issue its advances name, which the create inserted before.
var censusIssueCreateStops = map[string]routeStop{
	"graphstore.QueueNodes": {reason: censusIssueCreateNodesReason},
	"graphstore.QueueCaused": {reason: censusIssueCreateNodesReason + "; and the spec's block index, which holds no block for a create with no spec, " +
		"and which a create with one reaches only past docs.Service.SeedText, which the judge names at-call"},
	"docs.Ledger.Commit":                   {reason: "it commits the spec's version, an empty document for a create with no spec, which it cannot refuse; a create with a spec reaches it only past docs.Service.SeedText, which the judge names at-call"},
	"docs.Service.IndexDocumentReferences": {reason: "it indexes the spec's references, none for a create with no spec; a create with a spec reaches it only past docs.Service.SeedText, which the judge names at-call"},
	"api.requireIssueForAdvances":          {reason: "the create inserts the issue before it writes the priorities the issue advances, so the issue this reads always exists"},
}

const censusIssueCreateNodesReason = "the issue's node and its spec's node, which the server builds from the key it numbers, the project the body names and the writer it resolves"

// censusCommentNodeWrites are the graph writes of a comment: its author node, and its own node,
// whose visibility the going tool sets no input for (dispatch_comment and dispatch_suggest declare
// no visibility, though the comment body takes one).
var censusCommentNodeWrites = map[string]routeStop{
	"graphstore.QueueAuthored":           {reason: "the author node of a comment, over a node the server builds"},
	"graphstore.QueueNodes":              {reason: "the comment's own node, whose visibility the going tool sets no input for"},
	"graphstore.QueueCaused":             {reason: "the comment's own node, whose visibility the going tool sets no input for"},
	"graphstore.CheckVisibilityAdmitted": {reason: "commentStored's check of the comment's own node, whose visibility the going tool sets no input for"},
}

// censusMessageCreateStops are the entries and rules of a message's create that no input of a
// step and no row a write of this server stores can make refuse: the message's own node, and the
// send of a targeted message's first attempt once the message's transaction has committed.
var censusMessageCreateStops = map[string]routeStop{
	"graphstore.QueueNodes":  {reason: censusMessageNodeReason},
	"graphstore.QueueCaused": {reason: censusMessageNodeReason},
	"graphstore.QueueReached": {reason: "the node of the session the send of a targeted message's first attempt reached, " +
		"which the send's settle writes once the message's transaction has committed"},
	"api.server.recordPendingMessageDelivery": {reason: "the claim of the send of a targeted message's first attempt once the " +
		"message's transaction has committed, bound to attempt 1 (deliverMessageResuming): only an unbound Retry meets its 409 POST_DELETED"},
}

// censusMessageReplyStops are the entries and rules of a delivery reply that no input of a step
// and no row a write of this server stores can make refuse: the reply's own node, the node of the
// session the answered attempt reached, and the answer to a definition's side question.
var censusMessageReplyStops = map[string]routeStop{
	"graphstore.QueueNodes":           {reason: censusMessageNodeReason},
	"graphstore.QueueCaused":          {reason: censusMessageNodeReason},
	"graphstore.QueueSessionRecorded": {reason: censusAnsweredDeliveryReason},
	"graphstore.QueueWrite":           {reason: censusAnsweredDeliveryReason},
	"api.server.answerDefinitionFrame": {reason: "the answer to a definition's side question, which names the definition's id: " +
		"this route's path names a message (requireMessageV2), and no definition's id names one"},
}

// censusMessageCorrectionStops are the rules of an edit and a delete of a message that only stored
// state no write of this server produces can make refuse: the read of the thread its event names.
var censusMessageCorrectionStops = map[string]routeStop{
	"api.loadMessageReplyParent": {reason: "the thread of a stored issue message, read for its correction's event: its in_reply_to " +
		"names a message of its own issue, which its create held it to, and no write of this server moves or removes a message"},
}

// censusMessageDeleteStops are the entries of a message's delete that no input of a step can make
// refuse: the index of the body the delete clears.
var censusMessageDeleteStops = map[string]routeStop{
	"refs.PlanItemIndex": {reason: "the delete indexes the body it clears, an empty text, which no plan of an index refuses"},
}

const (
	censusMessageNodeReason = "the message's own node, which the server builds from the id it takes, the issue or the " +
		"thread's parties it reads and the writer it resolves: no message body declares a visibility"
	censusAnsweredDeliveryReason = "the node of the session an answered attempt reached and its delivered_to tuple, which the " +
		"server builds from the attempt's own row (queueAnsweredDelivery)"
)

const (
	censusAskTransitionReason  = "a graph write of the ask transition (QueueCaused over the held facts, the asks' node writes), over a node and words the server builds"
	censusStoredDocumentReason = "an ask transition's write to the live document, whose 4xx answers a step can meet are only 409 DOCUMENT_UNLOADABLE and 409 DOC_NEWER_CONTENT over a stored document, which no write of this server produces"
)

// censusAskCreateStops are the entries of an ask create that no input of a step and no row a write
// of this server stores can make refuse: the ask's node and the asker's follow, which the server
// builds, and the ledger's commit, which writes a document only for an anchored ask.
var censusAskCreateStops = map[string]routeStop{
	"graphstore.QueueNodes":     {reason: censusAskCreateNodesReason},
	"graphstore.QueueCaused":    {reason: censusAskCreateNodesReason},
	"asks.PlannedFollow.Queue":  {reason: "the asker's follow of the ask it opened, over the writer the server resolves and the ask's node it builds"},
	"docs.Ledger.Commit":        {reason: censusAskCreateCommitReason},
	"docs.Ledger.CommitReading": {reason: censusAskCreateCommitReason},
}

// censusAskRewordStops are the ledger's commits of PATCH /api/v2/asks/{id}, which write a document
// only for a block ask's reword.
var censusAskRewordStops = map[string]routeStop{
	"docs.Ledger.Commit":        {reason: censusAskRewordCommitReason},
	"docs.Ledger.CommitReading": {reason: censusAskRewordCommitReason},
}

const (
	censusAskCreateNodesReason      = "the ask's node and the asker's follow, which the server builds from the ask it draws, the owner the path names and the writer it resolves; the ask's body sets no value of either"
	censusAskCreateCommitReason     = "the ledger commits a document only for an anchored ask, its snapshot, which the write reaches only past docs.Service.MarkQuote or docs.Service.VerifyMark, each named at-call on the anchor that reaches it; an unanchored ask commits none"
	censusAskRewordCommitReason     = "the ledger commits a document only for a block ask's reword, its block's text, which the write reaches only past docs.Service.SetAskBlockText, named at-call on a block ask; any other reword and a hand-on commit none"
	censusAskTransitionCommitReason = "the ledger commits the documents a transition writes: a block ask's block and its copies (docs.Service.KeepAskBlockInStep, docs.Service.SettleCopiesOf, stops of this route over a stored document) " +
		"and an approval's reviews, whose refusals are those over a stored document no write of this server produces"
	censusAskFollowReason = "the follower's node and the followed_by the follow states on the ask's node, which the server builds from the path's ask and session; the route's body sets no value of either"
)

// censusAfterProvedByCI is a rule of the results route its handler runs only after
// refuseCheckProvedByCI, which the judge names at-call on every result.
var censusAfterProvedByCI = routeStop{
	reason: "the handler runs it only after refuseCheckProvedByCI, which the judge names at-call on every result",
	atCall: "api.refuseCheckProvedByCI",
}

// censusUploadStops are the entries and rules of an upload (storeArtifact) that no input of a step
// can make refuse, on each of its three routes: the new artifact's node, which the server builds;
// the answer's read of the row, which reads no text and no blocks; and a document's work past
// docs.WriteDocumentText, which the judge names at-call on every upload that sends text or
// replaces a document, the move and the carry of its approval among it.
var censusUploadStops = map[string]routeStop{
	"docs.QueueNewArtifact": {reason: "the new artifact's node, which the server builds from the owner the path names, the slug it mints and the writer it resolves: " +
		"dispatch_artifact sets no visibility"},
	"graphstore.QueueCaused": {reason: "the new artifact's node the server builds (docs.QueueNewArtifact), and the block index of the text the upload writes: " +
		"none for a file or an empty document, and a document with text reaches it only past docs.WriteDocumentText, which the judge names at-call"},
	"docs.Ledger.CommitReading": {reason: "it commits the document writes the upload queued: none for a file, an empty document's seed, which it cannot refuse, " +
		"and a document with text reaches it only past docs.WriteDocumentText, which the judge names at-call"},
	"docs.Service.Blocks":            {reason: censusUploadAnswerReason},
	"docs.Service.KeptText":          {reason: censusUploadAnswerReason},
	"docs.Service.KeptTexts":         {reason: censusUploadAnswerReason},
	"docs.Service.TextWithAsks":      {reason: censusUploadAnswerReason},
	"docs.Service.TextsWithAsks":     {reason: censusUploadAnswerReason},
	"docs.Service.VersionAskedText":  {reason: censusUploadAnswerReason},
	"docs.MoveApprovalAsk":           censusAfterUploadText,
	"docs.CarryUploadedApproval":     censusAfterUploadText,
	"api.SpecForm.approvedSpecTexts": censusAfterUploadText,
	"api.specFormMarkdown":           censusAfterUploadText,
	"api.specFormResult.refusal":     censusAfterUploadText,
	"specform.ExtractDocument":       censusAfterUploadText,
}

const censusUploadAnswerReason = "the upload's answer reads its row with no include (answerUploadV2), so it reads no document text and no blocks"

// censusAfterUploadText is an entry or a rule of a replaced document's upload that the write
// reaches only after docs.WriteDocumentText, which the judge names at-call on every upload that
// replaces a document, or before it, where the check sends no content, the rule of an upload with
// none (blankUploadRefusal).
var censusAfterUploadText = routeStop{
	reason: "a replaced document's work, which the write reaches only after docs.WriteDocumentText, named at-call on every replacement whose content the check sends " +
		"(and on one whose content it does not send, blankUploadRefusal before it)",
	atCall: "docs.WriteDocumentText",
}

// censusCode is one code a refusal answers, read from apicode/codes.go, which declares each code
// with its /api/v2 and /api/v1 names and its status. code is the declared code of those names (zero
// for a planted code that names none).
type censusCode struct {
	v2, v1 string
	status int
	code   apicode.Code
	// access is the access predicate whose false the write answers not found (404).
	access string
}

// unreadableCode is a code held in a local or a field, whose status the census cannot read.
var unreadableCode = censusCode{}

func (c censusCode) key() string {
	switch {
	case c.access != "":
		return c.access
	case c.v2 != "":
		return c.v2
	}
	return c.v1
}

func (c censusCode) String() string {
	switch {
	case c.access != "":
		return "404 (" + c.access + ")"
	case c.key() == "":
		return "a code it cannot read"
	case c.status == 0:
		return c.key() + " (status from its call)"
	}
	return strconv.Itoa(c.status) + " " + c.key()
}

// refuses reports whether a code is a refusal: a 4xx, or one whose status the census cannot read.
func (c censusCode) refuses() bool {
	return c.status == 0 || (c.status >= 400 && c.status < 500)
}

// censusRule is one rule a route runs: the function that decides it, where it is declared, the
// codes it makes and where the walk met it. For an entry of another package, beneath names each
// refusal under it.
type censusRule struct {
	function string
	at       string
	codes    []censusCode
	origin   string
	// inline marks a rule the route's handler makes in its own body.
	inline  bool
	beneath []string
}

func (r censusRule) String() string {
	var text strings.Builder
	text.WriteString(r.function)
	if r.at != "" && !strings.HasPrefix(r.function, "the function literal at ") {
		text.WriteString(" (" + r.at + ")")
	}
	codes := make([]string, 0, len(r.codes))
	for _, code := range r.codes {
		codes = append(codes, code.String())
	}
	if len(codes) > 0 {
		text.WriteString(" " + strings.Join(codes, ", "))
	}
	if len(r.beneath) > 0 {
		text.WriteString("; beneath it " + strings.Join(r.beneath, "; "))
	}
	return text.String()
}

// routeStop is a stop of the census at a (route, entry) or (route, rule) pair. atCall names the
// rule the route's judge names at-call that the step ends at, for a general route stop; it is empty
// for an entry no input of the step and no stored row can make refuse.
type routeStop struct {
	reason string
	atCall string
}

// censusStops are the census's stops, each with its reason: walk stops at a function, which the
// walk does not enter; site stops at one refusal of one function or function literal, keyed by its
// name and the refusal's code (an access predicate's not-found by the predicate's name), past
// which the walk goes on; and route stops at a (route, function) pair.
type censusStops struct {
	walk  map[string]string
	site  map[string]map[string]string
	route map[string]map[string]routeStop
}

// routeReach is what one route's capability check reaches: judge from the judge
// declareCapabilityJudge names for it, layers from judgeStep, each with every rule named at-call
// (atCall, each with every code the judge gives it), which counts as reached.
type routeReach struct {
	judge, layers map[string]bool
	atCall        map[string][]apicode.Code
}

// madeRefusal is one refusal a function's own body makes: its codes, or the index of the
// function's parameter that holds the code, read at each call site.
type madeRefusal struct {
	at    token.Pos
	codes []censusCode
	param int
}

// censusCall is one call a function's own body makes and the bodies it may run. A ruleAtCallOf
// call runs ruleAtCallOf alone: the rule it names counts as reached and is not entered.
type censusCall struct {
	call    *ast.CallExpr
	callees []*lockFunction
	atCall  bool
}

// censusFunction is what the census reads of one function body of the graph.
type censusFunction struct {
	*lockFunction
	object     *types.Func
	path       string
	params     []*types.Var
	paramTypes []types.Type
	calls      []censusCall
	literals   []*lockFunction
	refusals   []madeRefusal
	// inherits marks a constructor (a refusal returned on every path) or a fixed writer: the
	// function that calls one makes its refusal, and it decides nothing itself.
	inherits bool
	// reads marks a function that reaches a read of the stored rows; readAt is where its own body
	// calls one that does, and readLocals the locals such a call assigns, by where.
	reads                                          bool
	readAt                                         []token.Pos
	readLocals                                     map[*types.Var]token.Pos
	takesStore, takesRow, takesWriter, callsAccess bool
}

func (f *censusFunction) api() bool { return f.path == censusAPIPath }

func (f *censusFunction) readBefore(at token.Pos) bool {
	return slices.ContainsFunc(f.readAt, func(read token.Pos) bool { return read < at })
}

// censusAnalysis is the census's reading of one graph, the same for every set of stops.
type censusAnalysis struct {
	graph     *lockGraph
	functions map[*lockFunction]*censusFunction
	files     map[*ast.File]string
	codes     map[*types.Var]censusCode
	// mappedTypes and mappedVars are the error types and package-level errors that
	// writeHandlerError or a forwarding writer maps to a 4xx code; refusalVars adds the
	// package-level errors of package api whose initializer makes a refusal.
	mappedTypes  map[*types.TypeName][]censusCode
	mappedVars   map[*types.Var][]censusCode
	refusalVars  map[*types.Var][]censusCode
	errorWriters []string
	problems     []string
}

var (
	censusAnalysesMu sync.Mutex
	censusAnalyses   = map[*lockGraph]*censusAnalysis{}
)

func censusAnalysisOf(graph *lockGraph) *censusAnalysis {
	censusAnalysesMu.Lock()
	defer censusAnalysesMu.Unlock()
	if analysis, ok := censusAnalyses[graph]; ok {
		return analysis
	}
	analysis := newCensusAnalysis(graph)
	censusAnalyses[graph] = analysis
	return analysis
}

func newCensusAnalysis(graph *lockGraph) *censusAnalysis {
	a := &censusAnalysis{
		graph: graph, functions: map[*lockFunction]*censusFunction{}, files: map[*ast.File]string{},
		codes: map[*types.Var]censusCode{}, mappedTypes: map[*types.TypeName][]censusCode{},
		mappedVars: map[*types.Var][]censusCode{}, refusalVars: map[*types.Var][]censusCode{},
	}
	objects := map[*lockFunction]*types.Func{}
	for object, fn := range graph.declared {
		objects[fn] = object
		a.files[fn.source.file] = object.Pkg().Path()
	}
	literals := map[*lockFunction]*ast.FuncLit{}
	for literal, fn := range graph.literals {
		literals[fn] = literal
	}
	for _, fn := range graph.functions {
		f := &censusFunction{lockFunction: fn, object: objects[fn], path: a.filePath(fn.source.file)}
		f.params, f.paramTypes = a.parameters(f, literals[fn])
		a.functions[fn] = f
	}
	a.readCodes()
	a.readErrorWriters()
	for _, f := range a.functions {
		f.calls = a.ownCalls(f)
		f.literals = a.ownLiterals(f)
	}
	a.readMappings()
	a.readReads()
	for _, f := range a.functions {
		a.readShape(f)
	}
	a.readRefusals()
	return a
}

// filePath is the import path of the package file declares.
func (a *censusAnalysis) filePath(file *ast.File) string {
	if path, ok := a.files[file]; ok {
		return path
	}
	path := ""
	ast.Inspect(file, func(node ast.Node) bool {
		ident, ok := node.(*ast.Ident)
		if !ok || path != "" {
			return path == ""
		}
		if object := a.graph.info.Defs[ident]; object != nil && object.Pkg() != nil {
			path = object.Pkg().Path()
		}
		return path == ""
	})
	a.files[file] = path
	return path
}

func (a *censusAnalysis) parameters(f *censusFunction, literal *ast.FuncLit) ([]*types.Var, []types.Type) {
	var params []*types.Var
	var kinds []types.Type
	if f.object != nil {
		signature := f.object.Signature()
		for index := range signature.Params().Len() {
			params = append(params, signature.Params().At(index))
			kinds = append(kinds, signature.Params().At(index).Type())
		}
		return params, kinds
	}
	if literal == nil || literal.Type.Params == nil {
		return nil, nil
	}
	for _, field := range literal.Type.Params.List {
		if len(field.Names) == 0 {
			params, kinds = append(params, nil), append(kinds, a.typeOf(field.Type))
		}
		for _, name := range field.Names {
			variable, _ := a.graph.info.Defs[name].(*types.Var)
			params = append(params, variable)
			if variable != nil {
				kinds = append(kinds, variable.Type())
			} else {
				kinds = append(kinds, a.typeOf(field.Type))
			}
		}
	}
	return params, kinds
}

// typeOf is the type a type expression names, for the shapes a parameter or a literal is written
// in; the graph records no type of an expression.
func (a *censusAnalysis) typeOf(expression ast.Expr) types.Type {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if name, ok := a.graph.info.Uses[e].(*types.TypeName); ok {
			return name.Type()
		}
	case *ast.SelectorExpr:
		if name, ok := a.graph.info.Uses[e.Sel].(*types.TypeName); ok {
			return name.Type()
		}
	case *ast.StarExpr:
		if inner := a.typeOf(e.X); inner != nil {
			return types.NewPointer(inner)
		}
	case *ast.ArrayType:
		if inner := a.typeOf(e.Elt); inner != nil && e.Len == nil {
			return types.NewSlice(inner)
		}
	case *ast.Ellipsis:
		if inner := a.typeOf(e.Elt); inner != nil {
			return types.NewSlice(inner)
		}
	}
	return nil
}

// namedOf is the named type t is or points to.
func namedOf(t types.Type) *types.Named {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	if named, ok := t.(*types.Named); ok {
		return named.Origin()
	}
	return nil
}

// namedKey names the named type t is or points to by its package path and name.
func namedKey(t types.Type) string {
	named := namedOf(t)
	if named == nil || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

func isRowType(t types.Type) bool {
	for {
		switch inner := t.(type) {
		case *types.Pointer:
			t = inner.Elem()
			continue
		case *types.Slice:
			t = inner.Elem()
			continue
		}
		break
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == censusModelPath &&
		slices.Contains(censusRowTypes, named.Obj().Name())
}

var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

func isErrorType(t types.Type) bool {
	return t != nil && types.Implements(t, errorInterface)
}

// calledFunc is the function or method call names, nil for a call through a value or a conversion.
func (a *censusAnalysis) calledFunc(call *ast.CallExpr) *types.Func {
	var object types.Object
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		object = a.graph.info.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := a.graph.info.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = a.graph.info.Uses[fun.Sel]
		}
	case *ast.IndexExpr:
		if ident, ok := ast.Unparen(fun.X).(*ast.Ident); ok {
			object = a.graph.info.Uses[ident]
		}
	case *ast.IndexListExpr:
		if ident, ok := ast.Unparen(fun.X).(*ast.Ident); ok {
			object = a.graph.info.Uses[ident]
		}
	}
	fn, _ := object.(*types.Func)
	if fn == nil || fn.Pkg() == nil {
		return nil
	}
	return fn
}

func (a *censusAnalysis) calledName(call *ast.CallExpr) string {
	if fn := a.calledFunc(call); fn != nil {
		return functionName(fn)
	}
	return ""
}

// objectVar is the variable an identifier or a qualified or selected name denotes.
func (a *censusAnalysis) objectVar(expression ast.Expr) *types.Var {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ := a.graph.info.Uses[e].(*types.Var)
		return variable
	case *ast.SelectorExpr:
		variable, _ := a.graph.info.Uses[e.Sel].(*types.Var)
		return variable
	}
	return nil
}

func packageLevel(variable *types.Var) bool {
	return variable != nil && variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope()
}

// readCodes reads each code apicode/codes.go declares, with its names and its status.
func (a *censusAnalysis) readCodes() {
	declared := apicode.All()
	for _, source := range a.graph.sources {
		if a.filePath(source.file) != censusCodePath {
			continue
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			spec, ok := node.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for index, name := range spec.Names {
				if index >= len(spec.Values) {
					continue
				}
				call, ok := spec.Values[index].(*ast.CallExpr)
				if !ok {
					continue
				}
				form, ok := call.Fun.(*ast.Ident)
				if !ok {
					continue
				}
				code, ok := a.declaredCode(form.Name, call.Args)
				variable, isVar := a.graph.info.Defs[name].(*types.Var)
				if !ok || !isVar {
					continue
				}
				for _, known := range declared {
					if known.Name() == code.v2 && known.V1Name() == code.v1 {
						code.code = known
					}
				}
				a.codes[variable] = code
			}
			return false
		})
	}
	if len(a.codes) == 0 {
		a.problems = append(a.problems, "the census reads no code off apicode/codes.go: point it at the functions that declare a code (both, renamed, v2Only, v1Only, statusFromCall)")
	}
}

func (a *censusAnalysis) declaredCode(form string, args []ast.Expr) (censusCode, bool) {
	name := func(index int) string {
		if index >= len(args) {
			return ""
		}
		text, _ := literalText(args[index], "apicode", a.graph.constants)
		return text
	}
	status := func(index int) int {
		if index >= len(args) {
			return 0
		}
		return a.intConstant(args[index])
	}
	switch form {
	case "both":
		return censusCode{v2: name(0), v1: name(0), status: status(1)}, true
	case "renamed":
		return censusCode{v2: name(2), v1: name(0), status: status(1)}, true
	case "v2Only":
		return censusCode{v2: name(0), status: status(1)}, true
	case "v1Only":
		return censusCode{v1: name(0), status: status(1)}, true
	case "statusFromCall":
		return censusCode{v2: name(0), v1: name(0)}, true
	}
	return censusCode{}, false
}

func (a *censusAnalysis) intConstant(expression ast.Expr) int {
	switch e := ast.Unparen(expression).(type) {
	case *ast.BasicLit:
		if e.Kind == token.INT {
			value, _ := strconv.Atoi(e.Value)
			return value
		}
	case *ast.Ident, *ast.SelectorExpr:
		var ident *ast.Ident
		if selector, ok := e.(*ast.SelectorExpr); ok {
			ident = selector.Sel
		} else {
			ident = e.(*ast.Ident)
		}
		if value, ok := a.graph.info.Uses[ident].(*types.Const); ok {
			if number, exact := constant.Int64Val(constant.ToInt(value.Val())); exact {
				return int(number)
			}
		}
	}
	return 0
}

// readErrorWriters reads writeHandlerError and its forwarding writers off the list that registers
// them (handlerErrorWriters, handler_errors.go), so a writer added there is a writer here.
func (a *censusAnalysis) readErrorWriters() {
	for _, source := range a.graph.sources {
		if a.filePath(source.file) != censusAPIPath {
			continue
		}
		for _, declared := range source.file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !censusMentions(fn.Body, "handlerErrorWriters") {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				literal, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if _, list := literal.Type.(*ast.ArrayType); !list {
					return true
				}
				for _, element := range literal.Elts {
					for _, writer := range a.graph.functionValue(element) {
						a.errorWriters = append(a.errorWriters, writer.name)
					}
				}
				return false
			})
		}
	}
	if !slices.Contains(a.errorWriters, "api.server.writeHandlerError") {
		a.problems = append(a.problems, "the census reads no api.server.writeHandlerError off handlerErrorWriters' list (handler_errors.go): point it at the list that names writeHandlerError and its forwarding writers")
	}
}

func censusMentions(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok && ident.Name == name {
			found = true
		}
		return !found
	})
	return found
}

// async reports whether call hands its function arguments to another goroutine, as the copy-lock
// graph reads one (lockGraph.callees): work a refusal of the request's never comes from.
func (a *censusAnalysis) async(call *ast.CallExpr) bool {
	_, object := a.graph.resolve(call.Fun)
	named, _ := object.(*types.Func)
	return named != nil && (named.Name() == "Go" ||
		(named.Name() == "AfterFunc" && named.Pkg() != nil && slices.Contains(afterFuncPackages, named.Pkg().Path())))
}

// ownCalls is every call f's own body makes on its own goroutine, with the bodies each may run.
func (a *censusAnalysis) ownCalls(f *censusFunction) []censusCall {
	var calls []censusCall
	ast.Inspect(f.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit, *ast.GoStmt:
			return false
		case *ast.CallExpr:
			calls = append(calls, a.callOf(n))
		}
		return true
	})
	return calls
}

// callOf is call with the bodies it may run, but a method that renders or unwraps a value: a call of
// one, or of a variable or field that stores one, answers for no refusal.
func (a *censusAnalysis) callOf(call *ast.CallExpr) censusCall {
	fn := a.calledFunc(call)
	if renders(fn) {
		return censusCall{call: call}
	}
	if fn != nil && functionName(fn) == censusRuleAtCallOf {
		direct, _ := a.graph.resolve(call.Fun)
		return censusCall{call: call, callees: slices.Clone(direct), atCall: true}
	}
	callees := slices.DeleteFunc(a.graph.callees(call), func(callee *lockFunction) bool {
		return renders(a.functions[callee].object)
	})
	return censusCall{call: call, callees: callees}
}

// renders reports whether fn is a method that renders or unwraps a value: an error's Error, Unwrap,
// Is or As, or a String. An interface call of one reaches every implementation in the module, and
// none of them makes a refusal its caller answers; a type whose Unwrap returns a refusal counts as
// that refusal where a value of it is built (readRefusals).
func renders(fn *types.Func) bool {
	if fn == nil || fn.Signature().Recv() == nil {
		return false
	}
	params, results := fn.Signature().Params(), fn.Signature().Results()
	switch fn.Name() {
	case "Error", "String":
		return params.Len() == 0 && results.Len() == 1 && types.Identical(results.At(0).Type(), types.Typ[types.String])
	case "Unwrap":
		return params.Len() == 0 && results.Len() == 1
	case "Is", "As":
		return params.Len() == 1 && results.Len() == 1 && types.Identical(results.At(0).Type(), types.Typ[types.Bool])
	}
	return false
}

// ownLiterals is every function literal f's own body declares, which a gate returns or a write
// queues, but one it hands to another goroutine.
func (a *censusAnalysis) ownLiterals(f *censusFunction) []*lockFunction {
	var literals []*lockFunction
	var visit func(node ast.Node) bool
	visit = func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.GoStmt:
			return false
		case *ast.FuncLit:
			literals = append(literals, a.graph.literal(n)...)
			return false
		case *ast.CallExpr:
			if a.async(n) {
				ast.Inspect(n.Fun, visit)
				for _, argument := range n.Args {
					if _, literal := ast.Unparen(argument).(*ast.FuncLit); !literal {
						ast.Inspect(argument, visit)
					}
				}
				return false
			}
		}
		return true
	}
	ast.Inspect(f.body, visit)
	return literals
}

// readMappings reads which error types and package-level errors writeHandlerError and the
// forwarding writers map to a 4xx code: each branch of theirs, and of the helpers they call, that
// tests an error with errors.As or errors.Is, directly or through a helper (refusalWords[T],
// widerThanParentWords, docs.IsTooLarge), maps what it tests to the codes it writes, read in the
// branch and in the helpers it calls (editPreconditionBody, preconditionBody).
func (a *censusAnalysis) readMappings() {
	mappers := map[*censusFunction]bool{}
	for _, name := range a.errorWriters {
		writer := a.functions[a.graph.named[name]]
		if writer == nil {
			continue
		}
		mappers[writer] = true
		for _, call := range writer.calls {
			for _, helper := range a.helperBodies(call.call) {
				mappers[a.functions[helper]] = true
			}
		}
	}
	for mapper := range mappers {
		ast.Inspect(mapper.body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.IfStmt:
				tests := a.errorTests(n.Init, 0)
				a.mapBranch(append(tests, a.errorTests(n.Cond, 0)...), n.Body)
			case *ast.SwitchStmt:
				for _, clause := range n.Body.List {
					var tests []types.Object
					for _, expression := range clause.(*ast.CaseClause).List {
						tests = append(tests, a.errorTests(expression, 0)...)
					}
					a.mapBranch(tests, &ast.BlockStmt{List: clause.(*ast.CaseClause).Body})
				}
			case *ast.TypeSwitchStmt:
				for _, clause := range n.Body.List {
					var tests []types.Object
					for _, expression := range clause.(*ast.CaseClause).List {
						if named := namedOf(a.typeOf(expression)); named != nil {
							tests = append(tests, named.Obj())
						}
					}
					a.mapBranch(tests, &ast.BlockStmt{List: clause.(*ast.CaseClause).Body})
				}
			}
			return true
		})
	}
}

func (a *censusAnalysis) mapBranch(tests []types.Object, body ast.Node) {
	if len(tests) == 0 {
		return
	}
	var codes []censusCode
	for _, code := range a.branchCodes(body, 0, map[*lockFunction]bool{}) {
		if code.refuses() && !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 {
		return
	}
	for _, test := range tests {
		switch tested := test.(type) {
		case *types.TypeName:
			a.mappedTypes[tested] = unionCodes(a.mappedTypes[tested], codes)
		case *types.Var:
			a.mappedVars[tested] = unionCodes(a.mappedVars[tested], codes)
		}
	}
}

func unionCodes(codes, more []censusCode) []censusCode {
	for _, code := range more {
		if !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	return codes
}

// errorTests is what node tests an error for: the type errors.As reads into, the package-level
// error errors.Is compares with, and, for any other call, its type arguments, its package-level
// error arguments and the tests of its own body.
func (a *censusAnalysis) errorTests(node ast.Node, depth int) []types.Object {
	if node == nil {
		return nil
	}
	var tests []types.Object
	ast.Inspect(node, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		fn := a.calledFunc(call)
		switch {
		case fn != nil && fn.Pkg().Path() == "errors" && fn.Name() == "As" && len(call.Args) == 2:
			if target, ok := ast.Unparen(call.Args[1]).(*ast.UnaryExpr); ok {
				if variable := a.objectVar(target.X); variable != nil {
					if named := namedOf(variable.Type()); named != nil && namedKey(named) != censusAPIPath+".apiError" {
						tests = append(tests, named.Obj())
					}
				}
			}
		case fn != nil && fn.Pkg().Path() == "errors" && fn.Name() == "Is" && len(call.Args) == 2:
			if variable := a.objectVar(call.Args[1]); packageLevel(variable) && !censusNotFound(variable) {
				tests = append(tests, variable)
			}
		default:
			switch generic := ast.Unparen(call.Fun).(type) {
			case *ast.IndexExpr:
				if named := namedOf(a.typeOf(generic.Index)); named != nil {
					tests = append(tests, named.Obj())
				}
			case *ast.IndexListExpr:
				for _, index := range generic.Indices {
					if named := namedOf(a.typeOf(index)); named != nil {
						tests = append(tests, named.Obj())
					}
				}
			}
			for _, argument := range call.Args {
				if variable := a.objectVar(argument); packageLevel(variable) && isErrorType(variable.Type()) && !censusNotFound(variable) {
					tests = append(tests, variable)
				}
			}
			if depth < 2 {
				for _, helper := range a.helperBodies(call) {
					tests = append(tests, a.errorTests(helper.body, depth+1)...)
				}
			}
		}
		return true
	})
	return tests
}

// helperBodies is the body a writer's helper call runs: that of the function or concrete method it
// names, and none for an interface method or a method that renders a value, whose implementations
// map nothing of the writer's.
func (a *censusAnalysis) helperBodies(call *ast.CallExpr) []*lockFunction {
	fn := a.calledFunc(call)
	if fn == nil || renders(fn) {
		return nil
	}
	if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return nil
	}
	direct, _ := a.graph.resolve(call.Fun)
	return direct
}

// censusNotFound is the error a read that finds no row returns: a target's answer, which judgeStep
// reads itself, so the census counts it nowhere.
func censusNotFound(variable *types.Var) bool {
	return variable.Pkg().Path() == "github.com/jackc/pgx/v5" && variable.Name() == "ErrNoRows"
}

// branchCodes is every code body names, and the helpers it calls name, but the writers that write
// the code they are given, whose code is their argument, and the error writers, which write every
// code.
func (a *censusAnalysis) branchCodes(body ast.Node, depth int, seen map[*lockFunction]bool) []censusCode {
	var codes []censusCode
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.Ident:
			if variable, ok := a.graph.info.Uses[n].(*types.Var); ok {
				if code, ok := a.codes[variable]; ok {
					codes = append(codes, code)
				}
			}
		case *ast.CallExpr:
			name := a.calledName(n)
			if spec, writes := censusCodeWriters[name]; writes {
				if spec[0] < len(n.Args) {
					if _, known := a.codes[a.objectVar(n.Args[spec[0]])]; !known {
						codes = append(codes, unreadableCode)
					}
				}
				return true
			}
			if depth >= 2 || slices.Contains(a.errorWriters, name) {
				return true
			}
			for _, helper := range a.helperBodies(n) {
				if !seen[helper] {
					seen[helper] = true
					codes = append(codes, a.branchCodes(helper.body, depth+1, seen)...)
				}
			}
		}
		return true
	})
	return codes
}

// readReads marks each function that reaches a read of the stored rows, through the graph, and
// where each body calls one.
func (a *censusAnalysis) readReads() {
	callers := map[*lockFunction][]*censusFunction{}
	var queue []*censusFunction
	for _, f := range a.functions {
		for _, call := range f.calls {
			for _, callee := range call.callees {
				callers[callee] = append(callers[callee], f)
			}
			if a.readCall(call.call) && !f.reads {
				f.reads = true
				queue = append(queue, f)
			}
		}
	}
	for len(queue) > 0 {
		reached := queue[0]
		queue = queue[1:]
		for _, caller := range callers[reached.lockFunction] {
			if !caller.reads {
				caller.reads = true
				queue = append(queue, caller)
			}
		}
	}
	for _, f := range a.functions {
		f.readLocals = map[*types.Var]token.Pos{}
		for _, call := range f.calls {
			if a.reaches(call) {
				f.readAt = append(f.readAt, call.call.Pos())
			}
		}
		ast.Inspect(f.body, func(node ast.Node) bool {
			var targets, values []ast.Expr
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				targets, values = n.Lhs, n.Rhs
			case *ast.ValueSpec:
				for _, name := range n.Names {
					targets = append(targets, name)
				}
				values = n.Values
			default:
				return true
			}
			if !slices.ContainsFunc(values, a.readsIn) {
				return true
			}
			for _, target := range targets {
				ident, ok := target.(*ast.Ident)
				if !ok {
					continue
				}
				variable, _ := a.graph.info.Defs[ident].(*types.Var)
				if variable == nil {
					variable, _ = a.graph.info.Uses[ident].(*types.Var)
				}
				if variable == nil || packageLevel(variable) || isErrorType(variable.Type()) {
					continue
				}
				if at, seen := f.readLocals[variable]; !seen || ident.Pos() < at {
					f.readLocals[variable] = ident.Pos()
				}
			}
			return true
		})
	}
}

// readCall reports whether call reads the stored rows itself.
func (a *censusAnalysis) readCall(call *ast.CallExpr) bool {
	fn := a.calledFunc(call)
	if fn == nil || fn.Signature().Recv() == nil {
		return false
	}
	switch fn.Name() {
	case "Query", "QueryRow", "SendBatch":
		return slices.Contains(censusReadReceivers, namedKey(fn.Signature().Recv().Type()))
	}
	return false
}

func (a *censusAnalysis) reaches(call censusCall) bool {
	if a.readCall(call.call) {
		return true
	}
	return slices.ContainsFunc(call.callees, func(callee *lockFunction) bool { return a.functions[callee].reads })
}

// readsIn reports whether expression holds a call that reaches a read of the stored rows.
func (a *censusAnalysis) readsIn(expression ast.Expr) bool {
	found := false
	ast.Inspect(expression, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if a.reaches(a.callOf(n)) {
				found = true
			}
		}
		return !found
	})
	return found
}

func (a *censusAnalysis) readShape(f *censusFunction) {
	for _, kind := range f.paramTypes {
		if kind == nil {
			continue
		}
		key := namedKey(kind)
		f.takesStore = f.takesStore || slices.Contains(censusStoreParameters, key)
		f.takesWriter = f.takesWriter || key == "net/http.ResponseWriter"
		f.takesRow = f.takesRow || isRowType(kind)
	}
	for _, call := range f.calls {
		f.callsAccess = f.callsAccess || a.accessPredicate(call.call) != ""
	}
}

func (a *censusAnalysis) accessPredicate(call *ast.CallExpr) string {
	fn := a.calledFunc(call)
	if fn == nil || (fn.Pkg().Path() != censusAccessPath && fn.Pkg().Path() != censusAPIPath) {
		return ""
	}
	if name := functionName(fn); slices.Contains(censusAccessPredicates, name) {
		return name
	}
	return ""
}

// readRefusals reads the refusals each body makes. A constructor is found only once the
// constructors it returns are, and a type whose Unwrap returns a refusal is mapped as that refusal
// only once the refusal is read, so the bodies are read again until neither changes.
func (a *censusAnalysis) readRefusals() {
	for _, name := range a.fixedWriters() {
		if fn := a.graph.named[name]; fn != nil {
			a.functions[fn].inherits = true
		}
	}
	for {
		a.refusalVars = maps.Clone(a.mappedVars)
		a.readRefusalVars()
		for _, f := range a.functions {
			f.refusals = a.madeBy(f)
		}
		changed := false
		for _, f := range a.functions {
			if !f.inherits && f.api() && a.constructs(f) {
				f.inherits, changed = true, true
			}
			if f.object == nil || f.object.Name() != "Unwrap" || !renders(f.object) {
				continue
			}
			wrapper := namedOf(f.object.Signature().Recv().Type())
			for _, made := range f.refusals {
				for _, code := range made.codes {
					if wrapper != nil && !slices.Contains(a.mappedTypes[wrapper.Obj()], code) {
						a.mappedTypes[wrapper.Obj()] = append(a.mappedTypes[wrapper.Obj()], code)
						changed = true
					}
				}
			}
		}
		if !changed {
			return
		}
	}
}

// fixedWriters is censusFixedWriters and each writer of handlerErrorWriters that takes no error.
func (a *censusAnalysis) fixedWriters() []string {
	writers := slices.Clone(censusFixedWriters)
	for _, name := range a.errorWriters {
		writer := a.functions[a.graph.named[name]]
		if writer != nil && !slices.ContainsFunc(writer.paramTypes, isErrorType) {
			writers = append(writers, name)
		}
	}
	return writers
}

// readRefusalVars adds each package-level error of package api whose initializer makes a refusal.
func (a *censusAnalysis) readRefusalVars() {
	for _, source := range a.graph.sources {
		if a.filePath(source.file) != censusAPIPath {
			continue
		}
		for _, declared := range source.file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					variable, ok := a.graph.info.Defs[name].(*types.Var)
					if !ok {
						continue
					}
					var codes []censusCode
					for _, made := range a.madeIn(nil, value.Values[index]) {
						codes = unionCodes(codes, made.codes)
					}
					if len(codes) > 0 {
						a.refusalVars[variable] = unionCodes(a.refusalVars[variable], codes)
					}
				}
			}
		}
	}
}

func (a *censusAnalysis) madeBy(f *censusFunction) []madeRefusal {
	return a.madeIn(f, f.body)
}

// madeIn is every refusal node makes, in f's own body (nil for a package-level initializer), as
// "What the census counts as a rule" reads one.
func (a *censusAnalysis) madeIn(f *censusFunction, node ast.Node) []madeRefusal {
	inAPI := f == nil || f.api()
	excluded := map[*ast.Ident]bool{}
	exclude := func(expression ast.Expr) {
		switch e := ast.Unparen(expression).(type) {
		case *ast.Ident:
			excluded[e] = true
		case *ast.SelectorExpr:
			excluded[e.Sel] = true
		}
	}
	ast.Inspect(node, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				exclude(n.X)
				exclude(n.Y)
			}
		case *ast.CaseClause:
			for _, expression := range n.List {
				exclude(expression)
			}
		case *ast.CallExpr:
			if fn := a.calledFunc(n); fn != nil && fn.Pkg().Path() == "errors" && (fn.Name() == "Is" || fn.Name() == "As") {
				for _, argument := range n.Args {
					exclude(argument)
				}
			}
		}
		return true
	})
	var made []madeRefusal
	record := func(at token.Pos, ref codeRef) {
		if ref.skip {
			return
		}
		var codes []censusCode
		for _, code := range ref.codes {
			if code.refuses() && !slices.Contains(codes, code) {
				codes = append(codes, code)
			}
		}
		if len(codes) > 0 || ref.param >= 0 {
			made = append(made, madeRefusal{at: at, codes: codes, param: ref.param})
		}
	}
	ast.Inspect(node, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CompositeLit:
			if ref, ok := a.literalRefusal(f, n); ok {
				record(n.Pos(), ref)
			}
		case *ast.Ident:
			if variable, ok := a.graph.info.Uses[n].(*types.Var); ok && !excluded[n] {
				if codes, refusal := a.refusalVars[variable]; refusal {
					record(n.Pos(), codeRef{codes: codes, param: -1})
				}
			}
		case *ast.CallExpr:
			fn := a.calledFunc(n)
			if fn == nil {
				if codes, ok := a.mappedTypes[a.typeName(n.Fun)]; ok {
					record(n.Pos(), codeRef{codes: codes, param: -1})
				}
				return true
			}
			if !inAPI {
				return true
			}
			name := functionName(fn)
			if spec, writes := censusCodeWriters[name]; writes && fn.Pkg().Path() == censusAPIPath {
				if spec[0] < len(n.Args) {
					ref := a.classify(f, n.Args[spec[0]])
					if spec[1] >= 0 && spec[1] < len(n.Args) {
						if status := a.intConstant(n.Args[spec[1]]); status != 0 {
							ref = ref.withStatus(status)
						}
					}
					record(n.Pos(), ref)
				}
				return true
			}
			if predicate := a.accessPredicate(n); predicate != "" {
				record(n.Pos(), codeRef{codes: []censusCode{{access: predicate, status: http.StatusNotFound}}, param: -1})
				return true
			}
			if callee := a.functions[a.graph.declared[fn.Origin()]]; callee != nil && callee.inherits {
				for _, inherited := range callee.refusals {
					if inherited.param < 0 {
						record(n.Pos(), codeRef{codes: inherited.codes, param: -1})
					} else if inherited.param < len(n.Args) {
						record(n.Pos(), a.classify(f, n.Args[inherited.param]))
					}
				}
			}
		}
		return true
	})
	return made
}

// typeName is the type a type expression names.
func (a *censusAnalysis) typeName(expression ast.Expr) *types.TypeName {
	if named := namedOf(a.typeOf(expression)); named != nil {
		return named.Obj()
	}
	return nil
}

// literalRefusal reads a composite literal: an apiError with a code, or a value of a type a writer
// maps.
func (a *censusAnalysis) literalRefusal(f *censusFunction, literal *ast.CompositeLit) (codeRef, bool) {
	if literal.Type == nil {
		return codeRef{}, false
	}
	name := a.typeName(literal.Type)
	if name == nil {
		return codeRef{}, false
	}
	if name.Pkg() != nil && name.Pkg().Path() == censusAPIPath && name.Name() == "apiError" {
		for _, element := range literal.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, isIdent := pair.Key.(*ast.Ident); isIdent && key.Name == "code" {
				return a.classify(f, pair.Value), true
			}
		}
		return codeRef{}, false
	}
	if codes, ok := a.mappedTypes[name]; ok {
		return codeRef{codes: codes, param: -1}, true
	}
	return codeRef{}, false
}

// codeRef is what the census reads off a code expression: its codes, the index of the parameter
// that holds it, or skip for a code read off the value a constructor returned in the same
// function, which that constructor's refusal already holds.
type codeRef struct {
	codes []censusCode
	param int
	skip  bool
}

func (r codeRef) withStatus(status int) codeRef {
	codes := make([]censusCode, len(r.codes))
	for index, code := range r.codes {
		if code.key() != "" {
			code.status = status
		}
		codes[index] = code
	}
	r.codes = codes
	return r
}

func (a *censusAnalysis) classify(f *censusFunction, expression ast.Expr) codeRef {
	if variable := a.objectVar(expression); variable != nil {
		if code, ok := a.codes[variable]; ok {
			return codeRef{codes: []censusCode{code}, param: -1}
		}
		if f != nil {
			if index := slices.Index(f.params, variable); index >= 0 {
				return codeRef{param: index}
			}
		}
	}
	if selector, ok := ast.Unparen(expression).(*ast.SelectorExpr); ok && f != nil {
		if base := a.objectVar(selector.X); base != nil && a.constructed(f, base) {
			return codeRef{skip: true, param: -1}
		}
	}
	return codeRef{codes: []censusCode{unreadableCode}, param: -1}
}

// constructed reports whether f's own body assigns local from a call of a constructor.
func (a *censusAnalysis) constructed(f *censusFunction, local *types.Var) bool {
	found := false
	ast.Inspect(f.body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return !found
		}
		for index, target := range assign.Lhs {
			ident, ok := target.(*ast.Ident)
			if !ok || (a.graph.info.Defs[ident] != local && a.graph.info.Uses[ident] != local) {
				continue
			}
			if call, ok := ast.Unparen(assign.Rhs[index]).(*ast.CallExpr); ok {
				if fn := a.calledFunc(call); fn != nil {
					if callee := a.functions[a.graph.declared[fn.Origin()]]; callee != nil && callee.inherits {
						found = true
					}
				}
			}
		}
		return !found
	})
	return found
}

// constructs reports whether f makes a refusal and returns one on every path: its error result is
// a refusal at each of its returns.
func (a *censusAnalysis) constructs(f *censusFunction) bool {
	if f.object == nil || len(f.refusals) == 0 {
		return false
	}
	results := f.object.Signature().Results()
	errorAt := -1
	for index := range results.Len() {
		if isErrorType(results.At(index).Type()) {
			errorAt = index
		}
	}
	if errorAt < 0 {
		return false
	}
	returns, every := 0, true
	ast.Inspect(f.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			if len(n.Results) != results.Len() || !a.refusalExpression(f, n.Results[errorAt]) {
				every = false
			}
		}
		return every
	})
	return every && returns > 0
}

func (a *censusAnalysis) refusalExpression(f *censusFunction, expression ast.Expr) bool {
	switch e := ast.Unparen(expression).(type) {
	case *ast.UnaryExpr:
		return e.Op == token.AND && a.refusalExpression(f, e.X)
	case *ast.CompositeLit:
		ref, ok := a.literalRefusal(f, e)
		return ok && !ref.skip && (ref.param >= 0 || slices.ContainsFunc(ref.codes, censusCode.refuses))
	case *ast.CallExpr:
		fn := a.calledFunc(e)
		if fn == nil {
			_, mapped := a.mappedTypes[a.typeName(e.Fun)]
			return mapped
		}
		callee := a.functions[a.graph.declared[fn.Origin()]]
		return callee != nil && callee.inherits
	case *ast.Ident, *ast.SelectorExpr:
		_, refusal := a.refusalVars[a.objectVar(e)]
		return refusal
	}
	return false
}

// censusRun is one reading of the graph under one set of stops.
type censusRun struct {
	a       *censusAnalysis
	stops   censusStops
	beneath map[*lockFunction][]censusMaker
}

// censusMaker is a function of another package that makes a refusal under an entry.
type censusMaker struct {
	function *censusFunction
	codes    []censusCode
}

func newCensusRun(graph *lockGraph, stops censusStops) *censusRun {
	return &censusRun{a: censusAnalysisOf(graph), stops: stops, beneath: map[*lockFunction][]censusMaker{}}
}

// censusWalk is the walk from one origin, under one route's stops.
type censusWalk struct {
	run     *censusRun
	route   string
	visited map[*lockFunction]bool
	edges   []censusEdge
	atCalls []censusAtCall
}

type censusEdge struct {
	caller *censusFunction
	call   *ast.CallExpr
	callee *lockFunction
}

// censusAtCall is one ruleAtCallOf call a walk met: the rules it names and the code it gives them.
type censusAtCall struct {
	in       *censusFunction
	call     *ast.CallExpr
	rules    []*lockFunction
	code     censusCode
	readable bool
}

func (run *censusRun) walkFrom(route string, origins ...*lockFunction) *censusWalk {
	w := &censusWalk{run: run, route: route, visited: map[*lockFunction]bool{}}
	for _, origin := range origins {
		w.walk(origin)
	}
	return w
}

func (run *censusRun) stopped(route string, fn *lockFunction) bool {
	if _, stop := run.stops.walk[fn.name]; stop {
		return true
	}
	_, stop := run.stops.route[route][fn.name]
	return route != "" && stop
}

func (w *censusWalk) walk(fn *lockFunction) {
	if fn == nil || w.visited[fn] || w.run.stopped(w.route, fn) {
		return
	}
	w.visited[fn] = true
	f := w.run.a.functions[fn]
	for _, call := range f.calls {
		if call.atCall {
			w.atCalls = append(w.atCalls, w.run.atCallOf(f, call.call))
		}
		for _, callee := range call.callees {
			w.edges = append(w.edges, censusEdge{caller: f, call: call.call, callee: callee})
			w.walk(callee)
		}
	}
	for _, literal := range f.literals {
		w.walk(literal)
	}
}

func (run *censusRun) atCallOf(in *censusFunction, call *ast.CallExpr) censusAtCall {
	at := censusAtCall{in: in, call: call}
	if len(call.Args) != 3 {
		return at
	}
	at.rules = run.a.graph.functionValue(call.Args[2])
	if code, ok := run.a.codes[run.a.objectVar(call.Args[0])]; ok {
		at.code, at.readable = code, true
	}
	return at
}

// reached is every function the walk ran and every rule it named at-call.
func (w *censusWalk) reached() map[string]bool {
	reached := map[string]bool{}
	for fn := range w.visited {
		reached[fn.name] = true
	}
	for _, at := range w.atCalls {
		for _, rule := range at.rules {
			reached[rule.name] = true
		}
	}
	return reached
}

func (w *censusWalk) atCallCodes() map[string][]apicode.Code {
	codes := map[string][]apicode.Code{}
	for _, at := range w.atCalls {
		for _, rule := range at.rules {
			if !slices.Contains(codes[rule.name], at.code.code) {
				codes[rule.name] = append(codes[rule.name], at.code.code)
			}
		}
	}
	return codes
}

// rules is every rule the walk reached: each function of package api it ran that makes a refusal
// that is a rule, and each entry of another package it called from package api with a refusal
// beneath it.
func (w *censusWalk) rules(origin string, handlers []*lockFunction) []censusRule {
	a := w.run.a
	tainted := map[*lockFunction]bool{}
	for _, edge := range w.edges {
		if edge.caller.api() && a.functions[edge.callee].api() && a.rowDerived(edge.caller, edge.call) {
			tainted[edge.callee] = true
		}
	}
	var rules []censusRule
	for _, fn := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *lockFunction) int { return strings.Compare(x.name, y.name) }) {
		f := a.functions[fn]
		if !f.api() || f.inherits {
			continue
		}
		if _, writes := censusCodeWriters[fn.name]; writes {
			continue
		}
		var codes []censusCode
		for _, made := range w.made(f) {
			for _, code := range made.codes {
				if !slices.Contains(codes, code) && w.run.qualifies(f, code, made.at, tainted[fn]) {
					codes = append(codes, code)
				}
			}
		}
		if len(codes) > 0 {
			rules = append(rules, censusRule{
				function: fn.name, at: a.graph.line(fn.source, fn.body), codes: sortedCodes(codes),
				origin: origin, inline: slices.Contains(handlers, fn),
			})
		}
	}
	entered := map[*lockFunction]bool{}
	for _, edge := range w.edges {
		if !edge.caller.api() || a.functions[edge.callee].api() || !w.visited[edge.callee] || entered[edge.callee] {
			continue
		}
		entered[edge.callee] = true
		if rule, ok := w.run.entryRule(edge.callee, origin); ok {
			rules = append(rules, rule)
		}
	}
	return rules
}

func sortedCodes(codes []censusCode) []censusCode {
	return slices.SortedFunc(slices.Values(codes), func(x, y censusCode) int {
		if x.status != y.status {
			return x.status - y.status
		}
		return strings.Compare(x.key(), y.key())
	})
}

// entryRule is the rule an entry of another package counts as: the refusals beneath it.
func (run *censusRun) entryRule(entry *lockFunction, origin string) (censusRule, bool) {
	makers := run.makersBeneath(entry)
	if len(makers) == 0 {
		return censusRule{}, false
	}
	rule := censusRule{function: entry.name, at: run.a.graph.line(entry.source, entry.body), origin: origin}
	for _, maker := range makers {
		rule.codes = unionCodes(rule.codes, maker.codes)
		codes := make([]string, 0, len(maker.codes))
		for _, code := range sortedCodes(maker.codes) {
			codes = append(codes, code.String())
		}
		rule.beneath = append(rule.beneath, fmt.Sprintf("%s (%s) %s",
			maker.function.name, run.a.graph.line(maker.function.source, maker.function.body), strings.Join(codes, ", ")))
	}
	rule.codes = sortedCodes(rule.codes)
	return rule, true
}

// makersBeneath is every function outside package api that the walk reaches from entry without
// coming back into package api, and that makes a refusal no site stop names.
func (run *censusRun) makersBeneath(entry *lockFunction) []censusMaker {
	if makers, ok := run.beneath[entry]; ok {
		return makers
	}
	var makers []censusMaker
	seen := map[*lockFunction]bool{}
	var visit func(fn *lockFunction)
	visit = func(fn *lockFunction) {
		f := run.a.functions[fn]
		if seen[fn] || f.api() {
			return
		}
		if _, stop := run.stops.walk[fn.name]; stop {
			return
		}
		seen[fn] = true
		var codes []censusCode
		for _, made := range f.refusals {
			for _, code := range made.codes {
				if _, stop := run.stops.site[fn.name][code.key()]; !stop {
					codes = unionCodes(codes, []censusCode{code})
				}
			}
		}
		if len(codes) > 0 {
			makers = append(makers, censusMaker{function: f, codes: codes})
		}
		for _, call := range f.calls {
			for _, callee := range call.callees {
				visit(callee)
			}
		}
		for _, literal := range f.literals {
			visit(literal)
		}
	}
	visit(entry)
	slices.SortFunc(makers, func(x, y censusMaker) int { return strings.Compare(x.function.name, y.function.name) })
	run.beneath[entry] = makers
	return makers
}

// made is f's refusals with each code a parameter holds read at the call sites the walk reached,
// less those a site stop names.
func (w *censusWalk) made(f *censusFunction) []madeRefusal {
	var made []madeRefusal
	for _, refusal := range f.refusals {
		codes := refusal.codes
		if refusal.param >= 0 {
			codes = w.parameterCodes(f, refusal.param, map[*censusFunction]bool{})
		}
		var kept []censusCode
		for _, code := range codes {
			if _, stop := w.run.stops.site[f.name][code.key()]; !stop && code.refuses() {
				kept = append(kept, code)
			}
		}
		if len(kept) > 0 {
			made = append(made, madeRefusal{at: refusal.at, codes: kept, param: -1})
		}
	}
	return made
}

// parameterCodes is the codes f's parameter index holds at each call of f the walk reached.
func (w *censusWalk) parameterCodes(f *censusFunction, index int, seen map[*censusFunction]bool) []censusCode {
	if seen[f] {
		return nil
	}
	seen[f] = true
	var codes []censusCode
	called := false
	for _, edge := range w.edges {
		if edge.callee != f.lockFunction || index >= len(edge.call.Args) {
			continue
		}
		called = true
		ref := w.run.a.classify(edge.caller, edge.call.Args[index])
		switch {
		case ref.skip:
		case ref.param >= 0:
			codes = unionCodes(codes, w.parameterCodes(edge.caller, ref.param, seen))
		default:
			codes = unionCodes(codes, ref.codes)
		}
	}
	if !called {
		return []censusCode{unreadableCode}
	}
	return codes
}

// qualifies reports whether a refusal f makes at at with code makes f a rule.
func (run *censusRun) qualifies(f *censusFunction, code censusCode, at token.Pos, tainted bool) bool {
	switch {
	case code.key() == "" || code.status == 0:
		return true
	case code.status == http.StatusForbidden || code.status == http.StatusConflict || code.status == http.StatusGone:
		return true
	}
	return f.takesStore || f.callsAccess || f.takesRow || tainted || f.readBefore(at)
}

// rowDerived reports whether call passes an argument built from a field of a row of package model,
// or from a local that a call reaching a read assigned earlier in caller's body.
func (a *censusAnalysis) rowDerived(caller *censusFunction, call *ast.CallExpr) bool {
	derived := false
	for _, argument := range call.Args {
		ast.Inspect(argument, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.SelectorExpr:
				if selection, ok := a.graph.info.Selections[n]; ok && selection.Kind() == types.FieldVal && isRowType(selection.Recv()) {
					derived = true
				}
			case *ast.Ident:
				if variable, ok := a.graph.info.Uses[n].(*types.Var); ok {
					if at, read := caller.readLocals[variable]; read && at < call.Pos() {
						derived = true
					}
				}
			}
			return !derived
		})
	}
	return derived
}

// codesBeneath is every code a refusal makes in what the walk reaches from fn.
func (run *censusRun) codesBeneath(fn *lockFunction) []censusCode {
	w := run.walkFrom("", fn)
	var codes []censusCode
	for visited := range w.visited {
		f := run.a.functions[visited]
		if f.api() {
			for _, made := range w.made(f) {
				codes = unionCodes(codes, made.codes)
			}
			continue
		}
		for _, maker := range run.makersBeneath(visited) {
			codes = unionCodes(codes, maker.codes)
		}
	}
	return codes
}

// atCallFaults is each ruleAtCallOf the walk met that names no rule a judge may name.
func (run *censusRun) atCallFaults(w *censusWalk) []string {
	a := run.a
	var faults []string
	for _, at := range w.atCalls {
		where := a.graph.line(at.in.source, at.call) + ": " + at.in.name
		if len(at.rules) == 0 {
			faults = append(faults, where+" names at-call no function the census can read: name the rule's function or method by itself")
			continue
		}
		if !at.readable {
			faults = append(faults, where+" names at-call a code the census cannot read: give the apicode code the rule answers")
		}
		for _, rule := range at.rules {
			f := a.functions[rule]
			switch {
			case f.takesWriter:
				faults = append(faults, fmt.Sprintf("%s names at-call %s, which takes an http.ResponseWriter: name the predicate that decides the rule, which the write and the judge both call", where, rule.name))
				continue
			case f.api() && (f.inherits || len(w.made(f)) == 0):
				faults = append(faults, fmt.Sprintf("%s names at-call %s, a function of package api that makes no refusal: name the function whose own body makes it", where, rule.name))
				continue
			case !f.api() && !censusExported(f):
				faults = append(faults, fmt.Sprintf("%s names at-call %s, an unexported function of another package: name the exported entry through which the write reaches it", where, rule.name))
				continue
			case !f.api() && len(run.makersBeneath(rule)) == 0:
				faults = append(faults, fmt.Sprintf("%s names at-call %s, an entry of another package whose walk reaches no rule", where, rule.name))
				continue
			}
			if at.readable && !slices.Contains(run.codesBeneath(rule), at.code) {
				faults = append(faults, fmt.Sprintf("%s names at-call %s with %s, which the census finds nowhere beneath it", where, rule.name, at.code))
			}
		}
	}
	return faults
}

// censusExported reports whether another package names f: an exported function, or an exported
// method of an exported type.
func censusExported(f *censusFunction) bool {
	if f.object == nil || !f.object.Exported() {
		return false
	}
	receiver := f.object.Signature().Recv()
	if receiver == nil {
		return true
	}
	named := namedOf(receiver.Type())
	return named != nil && named.Obj().Exported()
}

// ruleInventory is, for each route rows names, every rule its write runs: each one the walk reaches
// from the row's handler, and each one it reaches from routeLayers, with the function that decides
// it, where it is declared, the codes it makes and where the walk met it.
//
// A function makes a refusal where its own body builds an *apiError with an apicode code (errorf
// and the functions over it), calls refusalPair or a writer with a 4xx code (one that writes the
// code it is given, censusCodeWriters, or one that writes a fixed one, censusFixedWriters and the
// writers of handlerErrorWriters that take no error), builds a value of a type writeHandlerError
// or a forwarding writer maps with errors.As, calls an access predicate (censusAccessPredicates,
// answered 404), calls a constructor (a function that makes a refusal and returns one on every
// path, which decides nothing itself), or returns, assigns or passes a package-level error whose
// initializer makes a refusal, or that a writer maps with errors.Is. A code read off a parameter
// is read at each call site the walk reached; one read off the value a constructor returned in the
// same function is that constructor's refusal; one held in any other local or field has no status
// the census can read.
//
// A rule is a function of package api, other than a constructor or a writer, that makes a refusal
// of 403, 409 or 410, or whose code it cannot read; or a refusal of another 4xx where it takes a
// queryer, a store.Queryer or a pgx.Tx, calls an access predicate, takes a row type of package
// model (censusRowTypes), makes it after a call that reaches a read of the rows (censusReadReceivers'
// Query, QueryRow and SendBatch, reached through the graph), or is called, at a call site the walk
// reached, with an argument built from a field of such a row or from a local that a call reaching a
// read assigned earlier in the caller's body. A refusal another package of the module makes counts
// whatever its status, at the entry through which the walk left package api: a value of a type a
// writer maps, or a package-level error a writer maps that it returns, assigns or wraps.
//
// The walk follows calls, the functions passed as arguments and the function literals each
// function it reaches declares, across the module, as the copy-lock graph resolves a call: an
// interface call reaches every implementation of the module. It enters no function the stops name
// as a walk stop, and from a route's handler no function a route stop names for that route, since a
// route stop is a rule or an entry of the write that the step never meets, which routeLayers' rules
// all come before; a site stop drops one refusal and the walk goes on. It runs no work handed to
// another goroutine. routeLayers is read once, since its walk is the same for every route.
func ruleInventory(graph *lockGraph, rows []sourceRow, stops censusStops) map[string][]censusRule {
	run := newCensusRun(graph, stops)
	var layers []censusRule
	if routeLayers := graph.named[censusRouteLayers]; routeLayers != nil {
		layers = run.walkFrom("", routeLayers).rules(censusFromLayers, nil)
	} else {
		layers = []censusRule{{function: censusRouteLayers + ", which the census cannot find", origin: censusFromLayers}}
	}
	inventory := map[string][]censusRule{}
	for _, row := range rows {
		handlers := graph.functionValue(row.handler)
		for _, name := range row.names {
			rules := []censusRule{}
			if len(handlers) == 0 {
				rules = append(rules, censusRule{function: "the handler of " + name + ", which the census cannot read", origin: censusFromHandler})
			}
			rules = append(rules, run.walkFrom(name, handlers...).rules(censusFromHandler, handlers)...)
			inventory[name] = append(rules, layers...)
		}
	}
	return inventory
}

// judgeReach is, for each route a declareCapabilityJudge call of package api names, what its judge
// reaches, and, under censusJudgeStepReach, what judgeStep reaches, with every rule each names
// at-call; and the faults of those at-call names and of the general route stops, whose at-call
// the route's judge must name.
func judgeReach(graph *lockGraph, stops censusStops) (map[string]routeReach, []string) {
	run := newCensusRun(graph, stops)
	judges, faults := run.judges()
	reach := map[string]routeReach{}
	step := run.walkFrom("", graph.named[censusJudgeStep])
	layers := step.reached()
	reach[censusJudgeStepReach] = routeReach{layers: layers, atCall: step.atCallCodes()}
	faults = append(faults, run.atCallFaults(step)...)
	for _, route := range slices.Sorted(maps.Keys(judges)) {
		judge := run.walkFrom("", judges[route]...)
		reach[route] = routeReach{judge: judge.reached(), layers: layers, atCall: judge.atCallCodes()}
		faults = append(faults, run.atCallFaults(judge)...)
	}
	for _, route := range slices.Sorted(maps.Keys(stops.route)) {
		for _, function := range slices.Sorted(maps.Keys(stops.route[route])) {
			stop := stops.route[route][function]
			if _, named := reach[route].atCall[stop.atCall]; stop.atCall != "" && !named {
				faults = append(faults, fmt.Sprintf("%s: the route stop of %s ends the step at %s, which the route's judge does not name at-call",
					route, function, stop.atCall))
			}
		}
	}
	return reach, faults
}

// judges reads each declareCapabilityJudge("<METHOD> /api/v2<pattern>", (*server).<judge>) call of
// package api's source.
func (run *censusRun) judges() (map[string][]*lockFunction, []string) {
	a := run.a
	judges := map[string][]*lockFunction{}
	var faults []string
	for _, source := range a.graph.sources {
		if a.filePath(source.file) != censusAPIPath {
			continue
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || a.calledName(call) != censusJudgeDeclaration {
				return true
			}
			at := a.graph.line(source, call)
			if len(call.Args) != 2 {
				faults = append(faults, at+": declareCapabilityJudge takes a route and a judge")
				return true
			}
			route, readable := literalText(call.Args[0], "api", a.graph.constants)
			judge := a.graph.functionValue(call.Args[1])
			switch {
			case !readable:
				faults = append(faults, at+": declareCapabilityJudge names a route the census cannot read: write it as a string")
			case len(judge) == 0:
				faults = append(faults, at+": declareCapabilityJudge names for "+route+" a judge the census cannot read: name it as (*server).<judge>")
			case judges[route] != nil:
				faults = append(faults, at+": declareCapabilityJudge names a second judge for "+route)
			default:
				judges[route] = judge
			}
			return true
		})
	}
	return judges, faults
}

// ruleCensus compares, per route and by origin, the rules its write runs with what its capability
// check reaches: each rule from its handler must be reached from its judge, and each rule from
// routeLayers from judgeStep. A layer rule unreached on every route is named once. It adds a route
// no judge names, a judge's route the inventory does not hold, and faults.
func ruleCensus(inventory map[string][]censusRule, reach map[string]routeReach, faults []string) []string {
	var lines []string
	unreachedLayers := map[string][]string{}
	for _, route := range slices.Sorted(maps.Keys(inventory)) {
		judged, declared := reach[route]
		if !declared {
			lines = append(lines, route+": no declareCapabilityJudge names this route")
		}
		layers := reach[censusJudgeStepReach].layers
		if declared && judged.layers != nil {
			layers = judged.layers
		}
		for _, rule := range inventory[route] {
			switch {
			case rule.origin == censusFromHandler && !judged.judge[rule.function]:
				line := fmt.Sprintf("%s: %s, from its handler, is not reached from its judge", route, rule)
				if rule.inline {
					line += "; the handler makes it inline, so it fails until it moves into a predicate that the handler and the judge both call"
				}
				lines = append(lines, line)
			case rule.origin == censusFromLayers && !layers[rule.function]:
				unreachedLayers[rule.String()] = append(unreachedLayers[rule.String()], route)
			}
		}
	}
	for rule, routes := range unreachedLayers {
		if len(routes) == len(inventory) {
			lines = append(lines, fmt.Sprintf("each covered route: %s, from routeLayers, is not reached from judgeStep", rule))
			continue
		}
		for _, route := range routes {
			lines = append(lines, fmt.Sprintf("%s: %s, from routeLayers, is not reached from judgeStep", route, rule))
		}
	}
	for route := range reach {
		if _, covered := inventory[route]; !covered && route != censusJudgeStepReach {
			lines = append(lines, route+": declareCapabilityJudge names this route, which the going catalogue does not map and no mounted non-GET /api/v2 row binds with CLI")
		}
	}
	lines = append(lines, faults...)
	slices.Sort(lines)
	return slices.Compact(lines)
}

// unknown is each stop that names a function the graph does not hold, or a route the inventory
// does not cover, so a rename cannot leave a stop behind that names nothing.
func (stops censusStops) unknown(graph *lockGraph, inventory map[string][]censusRule) []string {
	names := map[string]bool{}
	for _, fn := range graph.functions {
		names[fn.name] = true
	}
	var unknown []string
	for _, name := range slices.Sorted(maps.Keys(stops.walk)) {
		if !names[name] {
			unknown = append(unknown, "the walk stop of "+name+" names no function: point it at the function it stops at")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(stops.site)) {
		if !names[name] {
			unknown = append(unknown, "the site stop of "+name+" names no function: point it at the function that makes the refusal")
		}
	}
	for _, route := range slices.Sorted(maps.Keys(stops.route)) {
		if _, covered := inventory[route]; !covered {
			unknown = append(unknown, "a route stop names "+route+", a route the census does not cover")
		}
		for _, name := range slices.Sorted(maps.Keys(stops.route[route])) {
			if !names[name] {
				unknown = append(unknown, route+": the route stop of "+name+" names no function")
			}
		}
	}
	return unknown
}

// censusWriterStops are the walk stops at the writers: writeHandlerError and each forwarding writer
// of handlerErrorWriters, which answer an error made elsewhere, whose maker the census counts; and
// the writers that write the code they are given or a fixed one, whose callers make the refusal.
func censusWriterStops(graph *lockGraph) map[string]string {
	a := censusAnalysisOf(graph)
	stops := map[string]string{}
	for _, name := range a.errorWriters {
		stops[name] = "it answers an error made elsewhere, whose maker the census counts"
	}
	for _, name := range slices.Sorted(maps.Keys(censusCodeWriters)) {
		if graph.named[name] != nil && name != "api.refusalPair" {
			stops[name] = "it writes the code it is given, so its caller makes the refusal"
		}
	}
	for _, name := range censusFixedWriters {
		if graph.named[name] != nil {
			stops[name] = "it writes one refusal of its own on every call, so its caller makes the refusal"
		}
	}
	return stops
}

// plantedGraph type-checks a planted module, its packages listed so that each comes after the
// packages it imports, and builds the graph the census reads over it.
func plantedGraph(t *testing.T, packages []plantedPackage) *lockGraph {
	t.Helper()
	fset := token.NewFileSet()
	info := &types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	checked := map[string]*types.Package{}
	var sources []moduleSource
	for _, planted := range packages {
		var files []*ast.File
		for _, name := range slices.Sorted(maps.Keys(planted.files)) {
			path := "/planted/" + planted.path + "/" + name
			file, err := parser.ParseFile(fset, path, planted.files[name], 0)
			if err != nil {
				t.Fatalf("parse the planted %s: %v", path, err)
			}
			files = append(files, file)
			sources = append(sources, moduleSource{path: path, file: file, positions: fset})
		}
		var problems []error
		config := types.Config{
			Importer: plantedImporter(checked),
			Error:    func(err error) { problems = append(problems, err) },
		}
		pkg, _ := config.Check(planted.path, fset, files, info)
		if len(problems) > 0 {
			t.Fatalf("type-check the planted %s: %v", planted.path, problems)
		}
		checked[planted.path] = pkg
	}
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	return newLockGraph("/planted", &moduleImporter{fset: fset, checked: checked, info: info, sources: sources}, constants)
}

type plantedPackage struct {
	path  string
	files map[string]string
}

type plantedImporter map[string]*types.Package

func (p plantedImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := p[path]; ok {
		return pkg, nil
	}
	return nil, fmt.Errorf("the planted module holds no package %s", path)
}

// TestTheCapabilityRuleCensusSeesAPlantedRule holds the census to each form of "makes a refusal"
// and each condition of "rule" (ruleInventory), to each shape of stop, and to each fault of an
// at-call name, over a planted module type-checked from the sources below: its api package holds
// stand-ins of the forms the census reads (apicode, errorf, refusalPair, WriteJSON, writeError, a
// fixed-code writer, writeHandlerError and one forwarding writer listed as handlerErrorWriters
// lists them), three routes and their judges, and two more packages beneath an entry. Each planted
// rule fails the census, naming it, while no judge reaches it, and passes once the judge reaches it,
// but for what must fail whatever a judge does; what the census must never name, it never names; and
// a stop that names a function or a route the module does not hold fails, so a rename cannot leave
// one behind.
func TestTheCapabilityRuleCensusSeesAPlantedRule(t *testing.T) {
	t.Parallel()
	const (
		routeA = "POST /api/v2/plant/a"
		routeB = "POST /api/v2/plant/b"
		routeC = "PATCH /api/v2/plant/c"
	)
	handler := func(route, function string, with ...string) plantedLine {
		return plantedLine{prefix: route + ": " + function + " (", has: append(with, ", from its handler, is not reached from its judge")}
	}
	inline := handler(routeA, "api.server.handleA", "409 ISSUE_CLAIMED", "the handler makes it inline")
	inline.not = []string{"PARENT_CONTENDED"}
	persisting := []plantedLine{
		inline,
		handler(routeA, "api.refuseBeneath", "403 PROJECT_SCOPE"),
		handler(routeB, "api.refuseSharedRule", "409 ALREADY_ACTIONED"),
		handler(routeB, "api.refuseAfterAtCall", "409 ISSUE_CLAIMED"),
		{prefix: routeC + ": the route stop of api.refuseLateRule ends the step at api.refuseNeverNamed"},
	}
	blind := append(slices.Clone(persisting),
		handler(routeA, "api.refuseWithoutProject", "403 PROJECT_SCOPE"),
		handler(routeA, "api.refuseSpecForm", "409 SPEC_FORM"),
		handler(routeA, "api.refuseHeldClaim", "409 ISSUE_CLAIMED"),
		handler(routeA, "api.requirePerson", "403 BROWSER_SIGN_IN_REQUIRED"),
		handler(routeA, "api.requireP0Scope", "403 OAUTH_SCOPE_REQUIRED"),
		handler(routeA, "api.refuseUncoveredProject", "404 (access.CredentialCovers)"),
		handler(routeA, "api.refuseClosedIssue", "409 ISSUE_CLOSED"),
		handler(routeA, "api.requireOwnSession", "403 ACTOR_SESSION_MISMATCH"),
		handler(routeA, "api.refuseP0WithoutScope", "403 OAUTH_SCOPE_REQUIRED"),
		handler(routeA, "api.refuseStateChange", "a code it cannot read"),
		handler(routeA, "api.server.refuseUnknownParent", "400 PARENT_INPUT"),
		handler(routeA, "api.server.parseAssignee", "400 ASSIGNEE_NOT_ALLOWED"),
		plantedLine{prefix: routeA + ": api.refuseHiddenMention (", has: []string{"400 INVALID_ISSUE"}, not: []string{"api.viewerReads"}},
		handler(routeA, "api.refuseClosedRow", "409 ISSUE_CLOSED"),
		handler(routeA, "api.refuseLinkedDocument", "400 ARTIFACT_LINKED"),
		handler(routeA, "api.mergeLabels", "400 LABELS_INPUT"),
		handler(routeA, "api.limitLabels", "400 LABELS_INPUT"),
		handler(routeA, "api.refuseSharedRule", "409 ALREADY_ACTIONED"),
		handler(routeA, "plantstore.Store.Apply", "plantstore.sealed", "plantstore.locked", "plantstore.wrapSealed",
			"plantstore.worded", "plantstore.pointerCheck.decide", "plantstore.wrapped", "plantdeep.Check"),
		plantedLine{prefix: routeA + ": api.server.requireDocument (", has: []string{"410 ARTIFACT_DELETED"}, not: []string{"NOT_FOUND"}},
		handler(routeA, "api.refuseStoredState", "409 PRECONDITION_FAILED"),
		handler(routeA, "api.server.decideBeneath", "409 ISSUE_CLOSED"),
		handler(routeA, "api.checkProvedByCI", "409 CHECK_PROVED_BY_CI"),
		handler(routeC, "plantstore.Store.Stamp", "409 PRECONDITION_FAILED"),
		handler(routeC, "plantstore.Store.Visibility", "409 PRECONDITION_FAILED"),
		plantedLine{prefix: "each covered route: the function literal at ", has: []string{
			" in api.server.refuseForeignSession 403 ACTOR_SESSION_MISMATCH, from routeLayers, is not reached from judgeStep",
		}},
		plantedLine{prefix: routeA + ": the route stop of api.refuseAfterAtCall ends the step at api.checkProvedByCI"},
	)
	full := append(slices.Clone(persisting),
		plantedLine{has: []string{"names at-call api.writeRefusalDirectly, which takes an http.ResponseWriter"}},
		plantedLine{has: []string{"names at-call api.noRefusal, a function of package api that makes no refusal"}},
		plantedLine{has: []string{"names at-call plantstore.Store.Quiet, an entry of another package whose walk reaches no rule"}},
		plantedLine{has: []string{"names at-call plantstore.checker.Check, an unexported function of another package"}},
		plantedLine{has: []string{"names at-call api.refuseClosedIssue with 410 ARTIFACT_DELETED, which the census finds nowhere beneath it"}},
	)
	// Never named: a check of the body alone, the refusals inside the two writers, a writer call
	// whose code is read off a constructor's value, the constructors, a viewer filter, a walk stop
	// with a rule beneath it, the reads that refuse nothing, a contention refusal in a retry's
	// literal, and an entry no input sets.
	never := []string{
		"api.checkTitle", "api.capTitle", "api.missingScopeError", "api.errorf", "api.server.writeHandlerError",
		"api.server.writeClaimError", "api.refuseMissingScope", "api.visibleProjects", "api.server.notifyLater",
		"api.refuseNotified", "api.server.retryWrite", "in api.server.retryWrite", "api.attempt",
		"api.server.loadIssue", "api.server.loadPeople", "api.server.readOwnLabel", "plantstore.Store.Mark",
		"plantstore.WordsError.Error", "api.describe",
		"PARENT_CONTENDED",
	}
	for _, variant := range []struct {
		name, judges string
		want         []plantedLine
	}{
		{"while no judge reaches a rule", plantedBlindJudges, blind},
		{"once each judge reaches what a judge may", plantedFullJudges, full},
	} {
		t.Run(variant.name, func(t *testing.T) {
			graph := plantedGraph(t, plantedModule(variant.judges))
			stops := plantedStops(t, graph)
			inventory := ruleInventory(graph, plantedRows(t, graph), stops)
			reach, faults := judgeReach(graph, stops)
			faults = append(faults, stops.unknown(graph, inventory)...)
			faults = append(faults, censusAnalysisOf(graph).problems...)
			lines := ruleCensus(inventory, reach, faults)
			for _, want := range variant.want {
				if matched := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return !want.matches(line) }); len(matched) != 1 {
					t.Errorf("the census names %d lines as %s, want 1:\n\t%s", len(matched), want, strings.Join(matched, "\n\t"))
				}
			}
			for _, line := range lines {
				if !slices.ContainsFunc(variant.want, func(want plantedLine) bool { return want.matches(line) }) {
					t.Errorf("the census names what the planted module does not plant: %s", line)
				}
				for _, name := range never {
					if strings.Contains(line, name) {
						t.Errorf("the census names %s, which it must never name: %s", name, line)
					}
				}
			}
			if variant.judges == plantedFullJudges {
				if codes := reach[routeC].atCall["plantstore.Store.Stamp"]; !slices.Equal(codes, []apicode.Code{apicode.PreconditionFailed}) {
					t.Errorf("the census reads the at-call of plantstore.Store.Stamp as %v, want [%v]", codes, apicode.PreconditionFailed)
				}
				return
			}
			stale := censusStops{
				walk:  map[string]string{"api.renamedAway": "gone"},
				site:  map[string]map[string]string{"api.server.renamedAway": {"ISSUE_CLOSED": "gone"}},
				route: map[string]map[string]routeStop{"POST /api/v2/plant/gone": {}, routeA: {"api.renamedAway": {reason: "gone"}}},
			}
			if unknown := stale.unknown(graph, inventory); len(unknown) != 4 {
				t.Errorf("the census names %d stops that name nothing, want the 4 planted:\n\t%s", len(unknown), strings.Join(unknown, "\n\t"))
			}
		})
	}
}

// plantedLine is a line the census must name once: its start, what it holds and what it must not.
type plantedLine struct {
	prefix   string
	has, not []string
}

func (want plantedLine) matches(line string) bool {
	return strings.HasPrefix(line, want.prefix) &&
		!slices.ContainsFunc(want.has, func(part string) bool { return !strings.Contains(line, part) }) &&
		!slices.ContainsFunc(want.not, func(part string) bool { return strings.Contains(line, part) })
}

func (want plantedLine) String() string {
	return fmt.Sprintf("%q holding %q and not %q", want.prefix, want.has, want.not)
}

// plantedStops are the planted module's stops: one of each shape the census reads.
func plantedStops(t *testing.T, graph *lockGraph) censusStops {
	t.Helper()
	walk := censusWriterStops(graph)
	walk["api.visibleProjects"] = "a viewer filter: it leaves out what the viewer may not read and refuses nothing"
	walk["api.server.notifyLater"] = "work after the commit, which no step meets"
	var retry string
	for _, fn := range graph.functions {
		if strings.HasPrefix(fn.name, "the function literal at ") && strings.HasSuffix(fn.name, " in api.server.retryWrite") {
			retry = fn.name
		}
	}
	if retry == "" {
		t.Fatal("the planted module holds no function literal in api.server.retryWrite")
	}
	return censusStops{
		walk: walk,
		site: map[string]map[string]string{
			"api.server.handleA":         {"PARENT_CONTENDED": "only another writer's concurrent change decides it"},
			retry:                        {"PARENT_CONTENDED": "a bounded retry whose target moved at every attempt"},
			"api.refuseHiddenMention":    {"api.viewerReads": "the read of a target readStepTargets judges"},
			"api.server.requireDocument": {"NOT_FOUND": "the resolution of a path's target, which judgeStep answers through the same core"},
		},
		route: map[string]map[string]routeStop{
			"POST /api/v2/plant/a": {
				"api.refuseAfterAtCall": {reason: "the handler reaches it only after checkProvedByCI", atCall: "api.checkProvedByCI"},
			},
			"PATCH /api/v2/plant/c": {
				"plantstore.Store.Mark": {reason: "no input of the step and no stored row can make it refuse"},
				"api.refuseLateRule":    {reason: "the handler reaches it only after refuseNeverNamed", atCall: "api.refuseNeverNamed"},
			},
		},
	}
}

// plantedRows reads the planted routes and their handlers off plantedRoutes.
func plantedRows(t *testing.T, graph *lockGraph) []sourceRow {
	t.Helper()
	var rows []sourceRow
	for _, source := range graph.sources {
		ast.Inspect(source.file, func(node ast.Node) bool {
			spec, ok := node.(*ast.ValueSpec)
			if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "plantedRoutes" {
				return true
			}
			for _, element := range spec.Values[0].(*ast.CompositeLit).Elts {
				pair := element.(*ast.KeyValueExpr)
				name, _ := literalText(pair.Key, "api", graph.constants)
				rows = append(rows, sourceRow{names: []string{name}, handler: pair.Value})
			}
			return false
		})
	}
	if len(rows) != 3 {
		t.Fatalf("the census reads %d planted routes, want 3", len(rows))
	}
	return rows
}

// plantedModule is the planted module, its api package holding judges.
func plantedModule(judges string) []plantedPackage {
	return []plantedPackage{
		{path: "net/http", files: map[string]string{"http.go": plantedHTTP}},
		{path: "errors", files: map[string]string{"errors.go": plantedErrors}},
		{path: "fmt", files: map[string]string{"fmt.go": plantedFmt}},
		{path: "context", files: map[string]string{"context.go": plantedContext}},
		{path: censusCodePath, files: map[string]string{"codes.go": plantedCodes}},
		{path: censusModelPath, files: map[string]string{"model.go": plantedModel}},
		{path: censusAccessPath, files: map[string]string{"access.go": plantedAccess}},
		{path: "github.com/sjawhar/envoy/internal/dispatch/plantdeep", files: map[string]string{"deep.go": plantedDeep}},
		{path: "github.com/sjawhar/envoy/internal/dispatch/plantstore", files: map[string]string{"store.go": plantedStore}},
		{path: censusAPIPath, files: map[string]string{"census.go": plantedAPI, "judges.go": judges}},
	}
}

const plantedHTTP = `package http

const (
	StatusBadRequest          = 400
	StatusForbidden           = 403
	StatusNotFound            = 404
	StatusConflict            = 409
	StatusGone                = 410
	StatusInternalServerError = 500
)

type ResponseWriter interface{ Write(body []byte) (int, error) }

type Request struct{ Method string }

type HandlerFunc func(ResponseWriter, *Request)
`

const plantedErrors = `package errors

type text struct{ words string }

func (e *text) Error() string { return e.words }

func New(words string) error { return &text{words: words} }

func Is(err, target error) bool { return err == target }

func As(err error, target any) bool { return err != nil && target != nil }
`

const plantedFmt = `package fmt

type wrapped struct{ format string }

func (e *wrapped) Error() string { return e.format }

func Errorf(format string, args ...any) error { return &wrapped{format: format} }

func Sprintf(format string, args ...any) string { return format }
`

const plantedContext = `package context

type Context interface{ Err() error }

func Background() Context { return nil }
`

const plantedCodes = `package apicode

import "net/http"

type Code struct {
	name   string
	status int
}

func both(name string, status int) Code { return Code{name: name, status: status} }

var (
	ActorSessionMismatch  = both("ACTOR_SESSION_MISMATCH", http.StatusForbidden)
	AlreadyActioned       = both("ALREADY_ACTIONED", http.StatusConflict)
	ArtifactDeleted       = both("ARTIFACT_DELETED", http.StatusGone)
	ArtifactInput         = both("ARTIFACT_INPUT", http.StatusBadRequest)
	ArtifactLinked        = both("ARTIFACT_LINKED", http.StatusBadRequest)
	AssigneeNotAllowed    = both("ASSIGNEE_NOT_ALLOWED", http.StatusBadRequest)
	BrowserSignInRequired = both("BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden)
	CapExceeded           = both("CAP_EXCEEDED", http.StatusBadRequest)
	CheckProvedByCI       = both("CHECK_PROVED_BY_CI", http.StatusConflict)
	InternalError         = both("INTERNAL", http.StatusInternalServerError)
	InvalidIssue          = both("INVALID_ISSUE", http.StatusBadRequest)
	IssueClaimed          = both("ISSUE_CLAIMED", http.StatusConflict)
	IssueClosed           = both("ISSUE_CLOSED", http.StatusConflict)
	LabelsInput           = both("LABELS_INPUT", http.StatusBadRequest)
	NotFound              = both("NOT_FOUND", http.StatusNotFound)
	OAuthScopeRequired    = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	ParentContended       = both("PARENT_CONTENDED", http.StatusConflict)
	ParentInput           = both("PARENT_INPUT", http.StatusBadRequest)
	PreconditionFailed    = both("PRECONDITION_FAILED", http.StatusConflict)
	ProjectScope          = both("PROJECT_SCOPE", http.StatusForbidden)
	SpecForm              = both("SPEC_FORM", http.StatusConflict)
)
`

const plantedModel = `package model

type Issue struct {
	Key    string
	Closed bool
	Labels []string
}

type Artifact struct {
	ID       string
	IssueKey *string
}

type Viewer struct {
	All  bool
	Sees []string
}
`

const plantedAccess = `package access

type Credential struct{ Project string }

func CredentialCovers(credential Credential, project string, private bool) bool {
	return credential.Project == project || !private
}
`

const plantedDeep = `package plantdeep

import "errors"

var ErrDeep = errors.New("refused two packages deep")

func Check(name string) error {
	if name == "deep" {
		return ErrDeep
	}
	return nil
}
`

const plantedStore = `package plantstore

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/plantdeep"
)

var (
	ErrSealed = errors.New("sealed")
	ErrWords  = errors.New("words")
)

type LockedError struct{ Holder string }

func (e *LockedError) Error() string { return e.Holder }

type WordsError struct{ Words string }

func (e *WordsError) Error() string { return wordsOf(e) }

func wordsOf(e *WordsError) string {
	if e.Words == "" {
		_ = sealed(true)
	}
	return e.Words
}

type SealedWrap struct{ Name string }

func (e SealedWrap) Error() string { return e.Name }

func (e SealedWrap) Unwrap() error { return ErrSealed }

type WiderError struct{ Child string }

func (e *WiderError) Error() string { return e.Child }

type Store struct{ sealed, locked bool }

func (s *Store) Apply(name string) error {
	if err := sealed(s.sealed); err != nil {
		return err
	}
	if err := locked(s.locked, name); err != nil {
		return err
	}
	if err := wrapSealed(name); err != nil {
		return err
	}
	if err := worded(name); err != nil {
		return err
	}
	if err := (pointerCheck{parentAuthorOnly: s.locked, childPublic: s.sealed}).decide(); err != nil {
		return err
	}
	if err := wrapped(name); err != nil {
		return err
	}
	return plantdeep.Check(name)
}

func sealed(is bool) error {
	if is {
		return ErrSealed
	}
	return nil
}

func locked(is bool, name string) error {
	if is {
		return &LockedError{Holder: name}
	}
	return nil
}

func wrapSealed(name string) error {
	if name == "" {
		return fmt.Errorf("apply %s: %w", name, ErrSealed)
	}
	return nil
}

func wrapped(name string) error {
	if name == "wrapped" {
		return SealedWrap{Name: name}
	}
	return nil
}

func worded(name string) error {
	if name == "worded" {
		return &WordsError{Words: name}
	}
	return nil
}

type pointerCheck struct{ parentAuthorOnly, childPublic bool }

func (c pointerCheck) decide() error {
	if c.parentAuthorOnly && c.childPublic {
		return &WiderError{Child: "child"}
	}
	return nil
}

func (s *Store) Stamp(name string) error {
	if name == "" {
		return &LockedError{Holder: "stamp"}
	}
	return nil
}

func (s *Store) Mark() error {
	if s.sealed {
		return ErrSealed
	}
	return nil
}

func (s *Store) Visibility(value string) error {
	if value == "author" {
		return &LockedError{Holder: value}
	}
	return nil
}

func (s *Store) Quiet() error { return nil }

type checker struct{}

func (checker) Check() error { return ErrSealed }

func NewChecker() checker { return checker{} }
`

const plantedAPI = `package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/plantdeep"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) row
}

type row interface{ Scan(dest ...any) error }

type server struct {
	q     queryer
	store *plantstore.Store
}

type apiRoute struct{ Handler http.HandlerFunc }

type apiError struct {
	code    apicode.Code
	message string
}

func (e *apiError) Error() string { return e.message }

func errorf(code apicode.Code, format string, args ...any) *apiError {
	return &apiError{code: code, message: fmt.Sprintf(format, args...)}
}

func refusalPair(r *http.Request, code apicode.Code) (string, int) { return r.Method, 0 }

func WriteJSON(w http.ResponseWriter, status int, body any) {}

func writeError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	name, status := refusalPair(r, code)
	WriteJSON(w, status, name+message)
}

func refuseMissingScope(w http.ResponseWriter, r *http.Request, scope string) {
	writeError(w, r, apicode.OAuthScopeRequired, "this request needs the "+scope+" scope")
}

func missingScopeError(scope string) *apiError {
	return &apiError{code: apicode.OAuthScopeRequired, message: "this request needs the " + scope + " scope"}
}

func refusalWords[T error](err, sentinel error) (string, bool) {
	if !errors.Is(err, sentinel) {
		return "", false
	}
	var refusal T
	if errors.As(err, &refusal) {
		return refusal.Error(), true
	}
	return sentinel.Error(), true
}

func widerWords(err error) (string, bool) {
	var wider *plantstore.WiderError
	if errors.As(err, &wider) {
		return wider.Error(), true
	}
	return "", false
}

type specRefusal struct{ finding string }

func (e *specRefusal) Error() string { return e.finding }

type claimConflict struct{ holder string }

func (e *claimConflict) Error() string { return e.holder }

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	var spec *specRefusal
	if errors.As(err, &spec) {
		code, status := refusalPair(r, apicode.SpecForm)
		WriteJSON(w, status, code)
		return
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
		return
	}
	if errors.Is(err, plantstore.ErrSealed) {
		writeError(w, r, apicode.IssueClosed, err.Error())
		return
	}
	var locked *plantstore.LockedError
	if errors.As(err, &locked) {
		writeError(w, r, apicode.PreconditionFailed, err.Error())
		return
	}
	if message, refused := refusalWords[*plantstore.WordsError](err, plantstore.ErrWords); refused {
		writeError(w, r, apicode.LabelsInput, message)
		return
	}
	if message, refused := widerWords(err); refused {
		writeError(w, r, apicode.ArtifactLinked, message)
		return
	}
	if errors.Is(err, plantdeep.ErrDeep) {
		writeError(w, r, apicode.ParentInput, err.Error())
		return
	}
	writeError(w, r, apicode.AlreadyActioned, "a refusal of the writer's own")
}

func (s *server) writeClaimError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *claimConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.IssueClaimed)
		WriteJSON(w, status, code)
		return
	}
	if r.Method == "" {
		writeError(w, r, apicode.ProjectScope, "a refusal of the forwarding writer's own")
		return
	}
	s.writeHandlerError(w, r, err)
}

var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{
		(*server).writeHandlerError,
		(*server).writeClaimError,
	} {
		handlerErrorWriters[fmt.Sprintf("%p", writer)] = true
	}
}

func viewerReads(viewer model.Viewer, project string) bool {
	return viewer.All || len(viewer.Sees) > 0 && viewer.Sees[0] == project
}

type ruleStep struct{ input string }

type ruleAtCall struct {
	code   apicode.Code
	detail string
	rule   any
}

func ruleAtCallOf(code apicode.Code, detail string, rule any) *ruleAtCall {
	return &ruleAtCall{code: code, detail: detail, rule: rule}
}

func declareCapabilityJudge(route string, judge any) {}

func init() {
	declareCapabilityJudge("POST /api/v2/plant/a", (*server).judgeA)
	declareCapabilityJudge("POST /api/v2/plant/b", (*server).judgeB)
	declareCapabilityJudge("PATCH /api/v2/plant/c", (*server).judgeC)
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	return s.refuseForeignSession(route.Handler)
}

func (s *server) refuseForeignSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "foreign" {
			writeError(w, r, apicode.ActorSessionMismatch, "this write belongs to another session")
			return
		}
		next(w, r)
	}
}

var plantedRoutes = map[string]any{
	"POST /api/v2/plant/a":  (*server).handleA,
	"POST /api/v2/plant/b":  (*server).handleB,
	"PATCH /api/v2/plant/c": (*server).handleC,
}

func (s *server) handleA(w http.ResponseWriter, r *http.Request) {
	ctx := context.Background()
	if r.Method == "claimed" {
		code, status := refusalPair(r, apicode.IssueClaimed)
		WriteJSON(w, status, code)
		return
	}
	if r.Method == "contended" {
		s.writeHandlerError(w, r, errorf(apicode.ParentContended, "the parent moved at every attempt"))
		return
	}
	if err := checkTitle(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	capTitle(w, r, len(r.Method))
	if !requirePerson(w, r) || !requireP0Scope(w, r) || !requireOwnSession(w, r, r.Method == "own", apicode.ActorSessionMismatch) {
		return
	}
	for _, err := range []error{
		refuseWithoutProject(r.Method),
		refuseSpecForm(r.Method),
		refuseUncoveredProject(access.Credential{}, r.Method),
		refuseClosedIssue(r.Method == "closed"),
		refuseP0WithoutScope(r.Method),
		refuseStateChange(r.Method),
		s.refuseUnknownParent(ctx, s.q, r.Method),
		s.parseAssignee(ctx, r.Method),
		refuseHiddenMention(model.Viewer{}, r.Method),
		refuseSharedRule(r.Method),
		s.store.Apply(r.Method),
		s.retryWrite(r.Method),
		s.decideBeneath(r.Method),
		checkProvedByCI(r.Method),
		refuseAfterAtCall(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := refuseHeldClaim(r.Method); err != nil {
		s.writeClaimError(w, r, err)
		return
	}
	issue, err := s.loadIssue(ctx, s.q, r.Method)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	own := s.readOwnLabel(ctx)
	if _, err := s.requireDocument(ctx, s.q, r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for _, err := range []error{
		refuseClosedRow(issue),
		refuseLinkedDocument(model.Artifact{}),
		mergeLabels(issue.Labels),
		limitLabels(own),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.notifyLater(r.Method)
	_ = visibleProjects(model.Viewer{}, []string{r.Method})
	_ = describe(errClosed)
}

func (s *server) handleB(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{refuseSharedRule(r.Method), refuseAfterAtCall(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) handleC(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{
		s.store.Stamp(r.Method),
		s.store.Mark(),
		s.store.Visibility(r.Method),
		refuseLateRule(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func checkTitle(title string) error {
	if len(title) > 80 {
		return errorf(apicode.ArtifactInput, "the title is over 80 characters")
	}
	return nil
}

func capTitleError(length int) *apiError {
	return errorf(apicode.CapExceeded, "the title is %d characters long", length)
}

func capTitle(w http.ResponseWriter, r *http.Request, length int) {
	if length > 80 {
		err := capTitleError(length)
		writeError(w, r, err.code, err.message)
	}
}

func refuseWithoutProject(project string) error {
	if project == "" {
		return errorf(apicode.ProjectScope, "the write names no project")
	}
	return nil
}

func refuseSpecForm(body string) error {
	if body == "" {
		return &specRefusal{finding: "the spec is empty"}
	}
	return nil
}

func refuseHeldClaim(holder string) error {
	if holder != "" {
		return &claimConflict{holder: holder}
	}
	return nil
}

func requirePerson(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == "machine" {
		writeError(w, r, apicode.BrowserSignInRequired, "sign a person in")
		return false
	}
	return true
}

func requireP0Scope(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == "p0" {
		refuseMissingScope(w, r, "p0")
		return false
	}
	return true
}

func refuseUncoveredProject(credential access.Credential, project string) error {
	if !access.CredentialCovers(credential, project, true) {
		return errorf(apicode.NotFound, "no project %s", project)
	}
	return nil
}

var errClosed = errorf(apicode.IssueClosed, "the issue is closed")

func refuseClosedIssue(closed bool) error {
	if closed {
		return errClosed
	}
	return nil
}

func requireOwnSession(w http.ResponseWriter, r *http.Request, own bool, code apicode.Code) bool {
	if !own {
		writeError(w, r, code, "this write belongs to another session")
		return false
	}
	return true
}

func refuseP0WithoutScope(priority string) error {
	if priority == "0" {
		return missingScopeError("p0")
	}
	return nil
}

func refuseStateChange(state string) error {
	code := apicode.InvalidIssue
	if state == "closed" {
		code = apicode.IssueClosed
	}
	if state != "" {
		return errorf(code, "the state %s", state)
	}
	return nil
}

func (s *server) refuseUnknownParent(ctx context.Context, q queryer, parent string) error {
	if parent == "" {
		return errorf(apicode.ParentInput, "the parent names no issue")
	}
	return nil
}

func (s *server) loadPeople(ctx context.Context) []string {
	var login string
	_ = s.q.QueryRow(ctx, "select login from people").Scan(&login)
	return []string{login}
}

func (s *server) parseAssignee(ctx context.Context, assignee string) error {
	for _, login := range s.loadPeople(ctx) {
		if login == assignee {
			return nil
		}
	}
	return errorf(apicode.AssigneeNotAllowed, "%s may not be assigned", assignee)
}

func refuseHiddenMention(viewer model.Viewer, project string) error {
	if project == "" {
		return errorf(apicode.InvalidIssue, "the mention names no project")
	}
	if !viewerReads(viewer, project) {
		return nil
	}
	return nil
}

func (s *server) loadIssue(ctx context.Context, q queryer, key string) (model.Issue, error) {
	var closed bool
	err := q.QueryRow(ctx, "select closed from issues where key = $1", key).Scan(&closed)
	return model.Issue{Key: key, Closed: closed}, err
}

func (s *server) readOwnLabel(ctx context.Context) string {
	var label string
	_ = s.q.QueryRow(ctx, "select label from own_labels").Scan(&label)
	return label
}

func refuseClosedRow(issue model.Issue) error {
	if issue.Closed {
		return errorf(apicode.IssueClosed, "issue %s is closed", issue.Key)
	}
	return nil
}

func refuseLinkedDocument(artifact model.Artifact) error {
	if artifact.IssueKey != nil {
		return errorf(apicode.ArtifactLinked, "document %s belongs to an issue", artifact.ID)
	}
	return nil
}

func mergeLabels(existing []string) error {
	if len(existing) > 3 {
		return errorf(apicode.LabelsInput, "an issue holds at most 3 labels")
	}
	return nil
}

func limitLabels(own string) error {
	if len(own) > 64 {
		return errorf(apicode.LabelsInput, "the label %s is over 64 characters", own)
	}
	return nil
}

func refuseSharedRule(name string) error {
	if name == "actioned" {
		return errorf(apicode.AlreadyActioned, "%s is already actioned", name)
	}
	return nil
}

func (s *server) notifyLater(name string) {
	_ = refuseNotified(name)
}

func refuseNotified(name string) error {
	if name == "" {
		return errorf(apicode.IssueClosed, "nothing to notify")
	}
	return nil
}

func visibleProjects(viewer model.Viewer, projects []string) []string {
	var seen []string
	for _, project := range projects {
		if viewerReads(viewer, project) {
			seen = append(seen, project)
		}
	}
	return seen
}

func (s *server) requireDocument(ctx context.Context, q queryer, id string) (model.Artifact, error) {
	var deleted bool
	if err := q.QueryRow(ctx, "select deleted from artifacts where id = $1", id).Scan(&deleted); err != nil {
		return model.Artifact{}, errorf(apicode.NotFound, "no document %s", id)
	}
	if deleted {
		return model.Artifact{}, errorf(apicode.ArtifactDeleted, "document %s is deleted", id)
	}
	return model.Artifact{ID: id}, nil
}

func (s *server) retryWrite(name string) error {
	if err := refuseStoredState(name); err != nil {
		return err
	}
	return attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved at every attempt")
		}
		return nil
	})
}

func attempt(try func() error) error { return try() }

func refuseStoredState(name string) error {
	if name == "stored" {
		return errorf(apicode.PreconditionFailed, "the stored row refuses %s", name)
	}
	return nil
}

func (s *server) decideBeneath(name string) error {
	if name == "" {
		return errorf(apicode.IssueClosed, "decided")
	}
	return refuseBeneath(name)
}

func refuseBeneath(name string) error {
	if name == "beneath" {
		return errorf(apicode.ProjectScope, "refused beneath")
	}
	return nil
}

func checkProvedByCI(name string) error {
	if name == "ci" {
		return errorf(apicode.CheckProvedByCI, "CI proves this check")
	}
	return nil
}

func refuseAfterAtCall(name string) error {
	if name == "after" {
		return errorf(apicode.IssueClaimed, "refused after the at-call")
	}
	return nil
}

func refuseLateRule(name string) error {
	if name == "late" {
		return errorf(apicode.IssueClosed, "refused late")
	}
	return nil
}

func refuseNeverNamed(name string) error {
	if name == "never" {
		return errorf(apicode.IssueClosed, "never named")
	}
	return nil
}

func writeRefusalDirectly(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.IssueClosed, "the issue is closed")
}

func noRefusal(name string) error { return nil }

func describe(err error) string { return err.Error() }
`

// plantedBlindJudges declares each judge and judgeStep, reaching nothing.
const plantedBlindJudges = `package api

import "context"

func (s *server) judgeStep(ctx context.Context, q queryer, step ruleStep) error { return nil }

func (s *server) judgeA(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

func (s *server) judgeB(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

func (s *server) judgeC(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}
`

// plantedFullJudges reaches every planted rule a judge may reach, and names the five wrong at-calls.
const plantedFullJudges = `package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

func (s *server) judgeStep(ctx context.Context, q queryer, step ruleStep) error {
	_ = s.refuseForeignSession(nil)
	return nil
}

func (s *server) judgeA(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if step.input == "beneath" {
		return ruleAtCallOf(apicode.IssueClosed, "decided beneath", (*server).decideBeneath), nil
	}
	if step.input == "ci" {
		return ruleAtCallOf(apicode.CheckProvedByCI, "proved by CI", checkProvedByCI), nil
	}
	requirePerson(nil, nil)
	requireP0Scope(nil, nil)
	requireOwnSession(nil, nil, false, apicode.ActorSessionMismatch)
	for _, err := range []error{
		refuseWithoutProject(step.input),
		refuseSpecForm(step.input),
		refuseHeldClaim(step.input),
		refuseUncoveredProject(access.Credential{}, step.input),
		refuseClosedIssue(false),
		refuseP0WithoutScope(step.input),
		refuseStateChange(step.input),
		s.refuseUnknownParent(ctx, q, step.input),
		s.parseAssignee(ctx, step.input),
		refuseHiddenMention(model.Viewer{}, step.input),
		refuseSharedRule(step.input),
		s.store.Apply(step.input),
		refuseStoredState(step.input),
		refuseClosedRow(model.Issue{}),
		refuseLinkedDocument(model.Artifact{}),
		mergeLabels(nil),
		limitLabels(""),
	} {
		if err != nil {
			return nil, err
		}
	}
	if _, err := s.requireDocument(ctx, q, step.input); err != nil {
		return nil, err
	}
	ruleAtCallOf(apicode.IssueClosed, "takes a writer", writeRefusalDirectly)
	ruleAtCallOf(apicode.IssueClosed, "makes no refusal", noRefusal)
	ruleAtCallOf(apicode.IssueClosed, "reaches no rule", s.store.Quiet)
	ruleAtCallOf(apicode.IssueClosed, "unexported", plantstore.NewChecker().Check)
	ruleAtCallOf(apicode.ArtifactDeleted, "a code it does not make", refuseClosedIssue)
	return nil, nil
}

func (s *server) judgeB(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

func (s *server) judgeC(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if step.input == "stamped" {
		return ruleAtCallOf(apicode.PreconditionFailed, "stamped on every call", (*plantstore.Store).Stamp), nil
	}
	return nil, s.store.Visibility(step.input)
}
`
