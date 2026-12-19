package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The reasons apiSystemSites repeats, worded once.
const (
	whySystemHubLoop   = "the delivery hub's own loop: it listens and reads for every open page at once, the server's own work"
	whySystemRelayLoop = "the event stream relay's own loop: one read of the whole event log for every subscriber at once"
	whySystemFanout    = "the test hooks' fan-out, the server's own machinery: its listening connection, its notifies and its locks"
	whySystemBuilt     = "a server built to do the server's own work alone, for a background loop that serves no request: its Store is the system store, so every helper it shares with a request's server sends its statements there"
	whySystemFill      = "a fill's done flag, the deployment's machinery and no content of the caller's"
	whySystemViewer    = "whether the server has a system store to resolve the request's caller and viewer on, before any request statement; it reads no row"
	whySystemRecipient = "the write's whole audience as the outbox records it, never one the caller's viewer narrowed"
	whySystemCatalogue = "the store's types and the lens catalogue, the deployment's own nodes of no project, which a caller with no credential reads as any other does"
	whySystemSweep     = "the delivery sweep (Background.ResumeDeliveries), a background loop that no request runs"
	whySystemMentions  = "the mention sender's claims, which only the sender register starts on the server's lifetime reads and writes"
	whySystemEvictions = "the GitHub snippet eviction loop (Background.RunGitHubSnippetEvictions), which no request runs"
	whySystemWarm      = "the comment-list warm-up (Background.WarmCommentLists), which no request runs"
	whySystemRewrite   = "the Rewrite run, a goroutine the server starts on its own context (postContext), which only that goroutine reaches"
)

// apiSystemSites is the reviewed list of every use of the system store (Deps.System) in the api
// package's non-test files, keyed "<file> <function> <kind>#<ordinal>": the kind is System (a
// `.System` selector, which in this package's non-test files is only Deps.System or
// DepsInput.System) or systemWork (a `.systemWork` selector, called or not); the ordinal counts
// that kind's sites in that function in source order. The walk, not this list, is the authority:
// a site it finds that the list does not hold fails, and so does an entry it does not find.
var apiSystemSites = map[string]string{
	"server.go NewDeps System#1":                     "NewDeps' refusal of an input with a Store and no system store; it reads no row",
	"server.go NewDeps System#2":                     "whether the input names a system store for the GitHub client's limits",
	"server.go NewDeps System#3":                     "the GitHub client's limits (ratelimit.New), which the delivery intakes and the architecture importer's runs share as the server's own work",
	"server.go NewDeps System#4":                     "whether the input names a system store for the GitHub connections",
	"server.go NewDeps System#5":                     "the GitHub connections (store.NewGitHubConnections), a person's link credentials, which the routes package's link flow reads and writes outside the route table, with no viewer",
	"server.go NewDeps System#6":                     "NewDeps hands the input's system store on to Deps.System as it is",
	"server.go NewDeps System#7":                     "the architecture importer, which architecture.Run and the delivery intakes run as the server's own work",
	"server.go Deps.systemWork System#1":             "systemWork's refusal of a Deps with a Store and no system store, as register refuses one; it reads no row",
	"server.go Deps.systemWork System#2":             whySystemBuilt,
	"server.go register System#1":                    "register's refusal of a Deps with a Store and no system store; it reads no row",
	"server.go server.resolvePersonalToken System#1": "whether the server has a system store to read a personal token on (personalTokenActor); it reads no row",

	"agent_tokens.go server.personalTokenActor System#1": "credential resolution: the personal token's row, read before any viewer exists for the caller it names",
	"agent_tokens.go server.personalTokenActor System#2": "credential resolution: the token's last use, written as the token is resolved, before any viewer exists",
	"graph_reader.go server.viewerOf System#1":           "access.Resolve, the caller's viewer, read before any request statement runs under it",
	"going_routes.go server.goingSearch System#1":        "access.Resolve, the answer run's caller resolved again before each search",
	"sight.go server.requestViewerOf System#1":           whySystemViewer,
	"sight.go server.requestViewerOf System#2":           whySystemViewer,
	"sight.go server.browserViewer System#1":             whySystemViewer,

	"delivery_live_hub.go deliveryHub.Subscribe System#1":                  "the oldest change of the whole delivery change log, read for a resume on the hub's lifetime: " + whySystemHubLoop,
	"delivery_live_hub.go newDeliveryHub System#1":                         "the hub's listening connection: " + whySystemHubLoop,
	"delivery_live_hub_freshness.go deliveryHub.readFreshness System#1":    "the delivery freshness row: " + whySystemHubLoop,
	"delivery_live_hub_intake.go deliveryHub.seedEvents System#1":          "the open P0 issues the hub seeds its marks from: " + whySystemHubLoop,
	"delivery_live_hub_intake.go deliveryHub.readChangeCursor System#1":    "the head of the delivery change log: " + whySystemHubLoop,
	"delivery_live_hub_intake.go deliveryHub.catchUpChanges System#1":      "the pages of the delivery change log: " + whySystemHubLoop,
	"delivery_live_hub_worker.go deliveryHub.read System#1":                "a view's recompute: " + whySystemHubLoop,
	"delivery_live_hub_worker.go deliveryHub.readLegionBoardView System#1": "a Legion board view's project: " + whySystemHubLoop,
	"delivery_live_hub_worker.go deliveryHub.readPipelineView System#1":    "a pipeline view's settings, runs, jobs and merges: " + whySystemHubLoop,
	"delivery_live_hub_worker.go deliveryHub.readDeliveryView System#1":    "a timeline or measures view's population: " + whySystemHubLoop,
	"event_stream_relay.go eventStreamRelay.startLocked System#1":          "the relay's listening connection: " + whySystemRelayLoop,
	"event_stream_relay.go eventStreamRelay.page System#1":                 "the relay's page of the event log: " + whySystemRelayLoop,
	"event_stream_relay.go eventStreamRelay.resetCursor System#1":          "the relay's check of the whole log's shape for a reset: " + whySystemRelayLoop,
	"event_stream_relay.go server.firstRelayCursor System#1":               "the relay's first cursor, a position in the whole log: " + whySystemRelayLoop,
	"event_stream_relay.go server.takeBootMark System#1":                   "whether the server has a system store to take the event log's boot mark on; it reads no row",
	"event_stream_relay.go server.takeBootMark System#2":                   "whether the server has a system store to take the event log's boot mark on; it reads no row",
	"event_stream_relay.go server.horizon System#1":                        "the event horizon's fallback reader, the deployment's machinery that every reader of the log shares",
	"event_stream_relay.go server.horizon System#2":                        "the event horizon's own pool, the deployment's machinery that every reader of the log shares",
	"events.go server.eventLogUnbrokenThrough System#1":                    "the ids unbroken from 1 of a log reset beneath the relay, read of the whole log as the relay reads it",
	"live_events.go server.feedEvents System#1":                            "an events subscription's read of the log's newest id and the relay's cursor row, positions in the whole log the relay reads",
	"live_events.go server.resumeAfterOverflow System#1":                   "the same read of the log's shape for an overflow's catch-up",
	"issue_route_status.go server.storeRouteRoster System#1":               "the listener's answer stored for every process, written by the fetch on the server's lifetime (fetchRouteRoster)",
	"related_terms.go server.ensureSearchTermStats System#1":               "a project's term statistics refreshed on the server's lifetime, shared by every check that asks",
	"request_keys.go server.renewRequestKey System#1":                      "the keyed write's lease renewal, on a context of its own beside the request",
	"system_message.go server.systemMessagePosted System#1":                "whether Dispatch's own system message is posted already, read for the outbox's post (Background.PostSystemMessage)",
	"test_hooks_fanout.go testHookFanout.dial System#1":                    whySystemFanout,
	"test_hooks_fanout.go testHookFanout.acknowledge System#1":             whySystemFanout,
	"test_hooks_fanout.go testHookFanout.call System#1":                    whySystemFanout,
	"test_hooks_fanout.go testHookFanout.heldKeys System#1":                whySystemFanout,
	"issue_ask_repair.go RepairIssueAsks systemWork#1":                     "the boot's pass of the ask repair: " + whySystemBuilt,
	"issue_ask_repair.go RunIssueAskRepair systemWork#1":                   "the ask repair's leased loop: " + whySystemBuilt,
	"parent_status_fix.go RunParentStatusFixAtBoot systemWork#1":           "the boot's parent status fix: " + whySystemBuilt,
	"gate_results.go NewGateReader systemWork#1":                           "the merge bot's reader of an issue's results: " + whySystemBuilt,
	"merge_bot_tell.go NewMergeBotTeller systemWork#1":                     "the merge bot's comments: " + whySystemBuilt,
	"issue_resolved_fill.go server.issueResolvedFilled System#1":           "the issue_resolved fill: " + whySystemFill,
	"priority_queries.go server.priorityMembersFilled System#1":            "the priority_members fill: " + whySystemFill,
	"priority_queries.go server.priorityMembersFieldsFilled System#1":      "the priority_members fields fill: " + whySystemFill,
	"priority_queries.go server.priorityMembersOrderFilled System#1":       "the priority_members order fill: " + whySystemFill,
	"search_bm25.go server.searchItemsReady System#1":                      "the search items fill: " + whySystemFill,
	"search_bm25.go server.searchIndexesMissing System#1":                  "which search indexes are missing deployment-wide, from the catalog alone; no item is read",
	"search_bm25.go server.drainSearchItemsBeforeSearch System#1":          "the search items worker's own queue drain, where no worker runs; it answers only how many it drained",
	"search.go server.search System#1":                                     "the keyword table's reach at a search's cut: the fill's row and the open transactions, no content of the caller's",
	"search_coverage.go server.searchCoverage System#1":                    "whether the caller reads every project, the one test before the coverage report: no project may be hidden from the test itself",
	"schema.go server.getBlockSchema System#1":                             whySystemCatalogue,
	"v2_lenses.go server.listLensKindsV2 System#1":                         whySystemCatalogue,
	"write_recipients.go server.addRecordedWriteRecipients System#1":       "a comment's recorded delivery attempts: " + whySystemRecipient,
	"write_recipients.go server.addRecordedWriteRecipients System#2":       "a message's recorded delivery attempts: " + whySystemRecipient,
	"write_recipients.go server.addRecordedWriteRecipients System#3":       "the person an ask asks: " + whySystemRecipient,
	"write_recipients.go server.addHumanWriteRecipients System#1":          "the people whose Inbox holds the thread: " + whySystemRecipient,
	"write_recipients.go server.addHumanWriteRecipients System#2":          "the root author of a session's direct-message thread: " + whySystemRecipient,

	"check_states.go newCheckStatesSettler System#1":                       "whether the server has a system store for the check-state settler (Background.RunCheckStates), a background loop that no request runs",
	"check_states.go newCheckStatesSettler System#2":                       "the check-state settler's pool, every statement of its loop (Background.RunCheckStates)",
	"github_snippet_eviction.go server.runGitHubSnippetEvictions System#1": "whether the server has a system store for " + whySystemEvictions,
	"github_snippet_eviction.go server.runGitHubSnippetEvictions System#2": "whether the server has a system store for " + whySystemEvictions,
	"github_snippet_eviction.go server.runGitHubSnippetEvictions System#3": "the pool of " + whySystemEvictions,
	"comment_mention_claims.go server.refreshMentionClaims System#1":       "the claims' refresh: " + whySystemMentions,
	"comment_mention_claims.go server.rereadMentionClaims System#1":        "the claims' reread: " + whySystemMentions,
	"comment_mention_claims.go server.releaseMentionClaims System#1":       "the claims' release: " + whySystemMentions,
	"comment_list_warm.go server.warmCommentLists System#1":                "whether the server has a system store for " + whySystemWarm,
	"comment_list_warm.go server.warmCommentLists System#2":                "the issues to warm: " + whySystemWarm,
	"delivery_sweep.go server.resumeOwedDelivery System#1":                 "an owed comment's row: " + whySystemSweep,
	"delivery_sweep.go server.resumeOwedDelivery System#2":                 "an owed comment's created event: " + whySystemSweep,
	"delivery_sweep.go server.resumeOwedDelivery System#3":                 "an owed message's row: " + whySystemSweep,
	"delivery_sweep.go server.owedDeliveries System#1":                     "the owed message attempts: " + whySystemSweep,
	"delivery_sweep.go server.owedDeliveries System#2":                     "the keyed sends no attempt holds: " + whySystemSweep,
	"delivery_sweep.go server.owedDeliveries System#3":                     "the owed comment attempts: " + whySystemSweep,
	"delivery_sweep.go server.owedDeliveries System#4":                     "the owed side questions: " + whySystemSweep,
	"delivery_sweep.go server.settleSupersededMentions System#1":           "the superseded mention attempts: " + whySystemSweep,
	"delivery_sweep.go server.settleSupersededMention System#1":            "a superseded attempt's comment: " + whySystemSweep,
	"delivery_sweep.go server.settleLapsedSideQuestions System#1":          "the lapsed side questions' settle: " + whySystemSweep,
	"delivery_sweep.go server.undeliverableDeliveries System#1":            "the mention attempts nothing can send: " + whySystemSweep,
	"delivery_sweep.go server.settleUndeliverableMention System#1":         "an undeliverable attempt's comment: " + whySystemSweep,
	"delivery_sweep.go server.settleUndeliverableMention System#2":         "the settle's transaction: " + whySystemSweep,
	"definitions.go server.resumeSideQuestion System#1":                    "an owed side question, which only the delivery sweep resumes: " + whySystemSweep,
	"ask_rewrite.go server.runAskRewrite System#1":                         "the ask's subject: " + whySystemRewrite,
	"ask_rewrite.go server.runAskRewrite System#2":                         "the ask's record: " + whySystemRewrite,
	"ask_rewrite.go server.recordAskRewriteCalls System#1":                 "the run's model calls: " + whySystemRewrite,
	"ask_rewrite.go server.awaitRewriteSideQuestion System#1":              "the side question's message: " + whySystemRewrite,
	"ask_rewrite.go server.awaitSideAnswer System#1":                       "the side question's answer: " + whySystemRewrite,
	"ask_rewrite.go server.refineTakes System#1":                           "the ask the refine reads: " + whySystemRewrite,
	"ask_rewrite.go server.refineTakes System#2":                           "the run's row the refine reads: " + whySystemRewrite,
	"ask_rewrite.go server.writeRunRewrite System#1":                       "the rewrite's transaction: " + whySystemRewrite,
	"ask_rewrite.go server.writeAskRewriteFailure System#1":                "the failure's transaction: " + whySystemRewrite,
}

// apiSystemSite is one use of the system store the walk found.
type apiSystemSite struct {
	file, function, kind string
	ordinal, line        int
}

func (site apiSystemSite) key() string {
	return fmt.Sprintf("%s %s %s#%d", site.file, site.function, site.kind, site.ordinal)
}

// TestTheAPIsSystemCallsAreTheListedOnes: a go/ast walk of the api package's non-test files finds
// every use of the system store, each `.System` selector and each `.systemWork` selector, and each
// must be in apiSystemSites with its reason. An unlisted site fails, and so does a listed one the
// walk does not find, so a statement of the server's own work moved onto the request store
// (Deps.Store) fails by the entry that names it.
func TestTheAPIsSystemCallsAreTheListedOnes(t *testing.T) {
	t.Parallel()
	sites := apiSystemSitesIn(t, ".")
	found := map[string]bool{}
	for _, site := range sites {
		found[site.key()] = true
		if _, listed := apiSystemSites[site.key()]; !listed {
			t.Errorf("%s (line %d) uses the system store and is in no reviewed list: list it in apiSystemSites with why it is the server's own work, or read on deps.Store", site.key(), site.line)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(apiSystemSites)) {
		if !found[key] {
			t.Errorf("apiSystemSites lists %s (%s), which the walk does not find: that statement no longer reads the system store", key, apiSystemSites[key])
		}
	}
	t.Logf("the walk found %d uses of the system store in the api package's non-test files", len(sites))
}

// apiSystemSitesIn is every use of the system store in the non-test Go files of the package in dir.
// It fails the test where it reads no file, so a walk that saw nothing cannot pass as one that found
// every listed site missing for another reason.
func apiSystemSitesIn(t *testing.T, dir string) []apiSystemSite {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var sites []apiSystemSite
	read := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		read++
		name := filepath.Base(path)
		for _, decl := range file.Decls {
			function := "package scope"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				function = declaredFunctionName(fn)
			}
			counts := map[string]int{}
			add := func(kind string, node ast.Node) {
				counts[kind]++
				sites = append(sites, apiSystemSite{file: name, function: function, kind: kind, ordinal: counts[kind], line: fset.Position(node.Pos()).Line})
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok && (selector.Sel.Name == "System" || selector.Sel.Name == "systemWork") {
					add(selector.Sel.Name, selector)
				}
				return true
			})
		}
	}
	if read == 0 {
		t.Fatalf("found no non-test Go file in %s to walk", dir)
	}
	return sites
}

// declaredFunctionName is a function declaration's name, a method's as "<receiver type>.<name>".
func declaredFunctionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch typed := receiver.(type) {
	case *ast.IndexExpr:
		receiver = typed.X
	case *ast.IndexListExpr:
		receiver = typed.X
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}
