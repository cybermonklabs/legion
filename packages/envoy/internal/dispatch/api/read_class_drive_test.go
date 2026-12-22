package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// rowDrive is how a drive sends one GET row of the table on the seeded store (newDriveWorld) and
// what it must see: the request it makes, a statement its handler must run, and how its answer is
// compared.
type rowDrive struct {
	// target is the path and query the drive sends, every wildcard of the row's pattern filled,
	// each $name standing for a value of the seeded store (driveWorld.fill). The table's GET rows
	// must route it to the row's own pattern, filled or not (sendsItsRow), so a drive keyed by one
	// row never sends another.
	target string
	// statement is one statement the row's handler must run: a read of the store for a read, the
	// write its WriteNote names for a GET that writes. Every read-only window of the row must
	// hold it, so a tracer that missed the handler's work cannot pass the row.
	statement *regexp.Regexp
	// alsoStatement holds an additional read whose presence must be proved in the same window.
	alsoStatement *regexp.Regexp
	// fromMemory says why a read's handler runs no statement of its own, where it names none.
	fromMemory string
	// status is the status the row answers both credentials of each pair on the seeded store,
	// and 0 for 200.
	status int
	// readOnlyRefused says that the row uses the live socket's credential boundary.
	readOnlyRefused bool
	// volatile is every member of the row's answer that two answers on one state differ in,
	// each with its reason; they are left out of the comparison.
	volatile []volatileMember
	// credential marks a row whose answer describes the credential that asked.
	credential *credentialAnswer
	// expiredLink, for a read a person reads at a browser under the GitHub account they linked (the
	// snippet rows, snippetReader), has driveRead send the row once more after its pairs: as P at a
	// browser holding a verified principal (drivePrincipal) whose linked account's access token
	// has expired (expireLinkedAccount), in a window of its own. The read refreshes that token, so
	// the window must hold the refresh's claim and the pair GitHub rotated (refreshClaim,
	// refreshedPair) beside the row's statement, and no write a read may not make.
	expiredLink bool
	// stored, for a GET that writes, counts the rows its write stores: none before the drive and
	// one after it. Its $names are filled as the target's are.
	stored string
	// sendAfter, for a GET that writes, names the drives of its registry that must be sent before
	// it: each whose run this drive's read reaches, so that sent first this read would make that
	// drive's write itself (firstToWarn writes each run's warning once) and leave the drive
	// nothing to write. TestEveryGETThatWritesMakesItsWrite sends every drive after each one it
	// names (sendOrder), whatever order the routes are declared in. The order is stated here
	// because where the routes are declared, by pattern, says nothing of what a read reaches.
	sendAfter []string
}

// statementOf is a statement a drive must see: pattern matched case-insensitively across lines.
func statementOf(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?is)` + pattern)
}

// noBroker is why every route that relays the secrets broker reads nothing: the rig configures
// no broker (Deps.AgentSecrets), so each answers its no-broker answer from memory.
const noBroker = "it relays the secrets broker, which this rig does not configure, and answers its no-broker answer from memory"

// testHookRead is why a test hook's read reads nothing: it reads this process's memory.
const testHookRead = "a test hook, it reads this process's memory and no row"

// documentHookRead is why a document test hook's read reads nothing and answers 404: the rig's
// document service is built without its test hooks (newRegisteredTestServer), so the hook
// answers TEST_HOOKS_OFF from memory, to the read-only credential and its writer alike.
const documentHookRead = "a document test hook on a document service built without its hooks, it answers TEST_HOOKS_OFF from memory"

// readTime is why a member that names the moment of the read is volatile: each read stamps its
// own clock.
const readTime = "the moment the read was answered, which each read takes from its own clock"

// searchTook is why a search's took_ms is volatile: it is how long that search ran.
const searchTook = "how long the search ran, which each read times on its own clock"

// searchRecorded is why a search's search_id is volatile: it is the id of that search's own
// record, which each search makes afresh (storeSearchRecord).
const searchRecorded = "the id of the search's own record, which each search makes afresh"

// postHistoryStatement is the one read of a post's kept bodies (postHistory): the lateral page of
// post_body_history, in SQL the statement writes itself, which both history rows run on the
// post the seed corrected once.
const postHistoryStatement = `\bleft\s+join\s+lateral\s*\(\s*select\s+id,\s*body,\s*edited_by,\s*edited_at\s+from\s+post_body_history\b`

var projectControllerReadStatement = statementOf(`\bfrom\s+projects\s+p\s+left\s+join\s+project_controllers\b`)
var issueMapReadStatement = statementOf(`\bwith\s+recursive\s+map_subtree\s+as\b`)

// accessorVersionRead is a read of document versions through the versions accessor: a select of
// artifact_versions v whose second column is the accessor's text (versions.TextOf) and whose list
// ends at the column last, reading the artifact $1::uuid where v.number matches number. The
// accessor's reads by number share that head and that where clause, so last tells them apart:
// versions.Version's list ends at the v.sha256 a read of a version answers, versions.Text's and
// versions.Texts' at v.renderer_version.
func accessorVersionRead(last, number string) *regexp.Regexp {
	return statementOf(`\bselect\s+v\.number,\s*` + regexp.QuoteMeta(versions.TextOf("v")) + `,.*\b` + last +
		`\s+from\s+artifact_versions\s+v\s+where\s+v\.artifact_id\s*=\s*\$1::uuid\s+and\s+v\.number\s*=\s*` + number)
}

// versionRead is versions.Version's statement, the read of a document's version with the metadata
// its answer carries, which each route that answers a version by its number runs on a document
// (serveArtifactVersion).
var versionRead = accessorVersionRead(`v\.sha256`, `\$2\b`)

var inboxCountsStatement = statementOf(`\bselect\s+coalesce\(a\.author->>'kind',\s*''\)`)

// searchEngineReadingStatement is the search's reading of its query (searchEngineReadingSQL).
var searchEngineReadingStatement = statementOf(`\bfrom\s+\(select\s+websearch_to_tsquery\('english',\s*` + regexp.QuoteMeta(searchWebsearchText) + `\)\s+as\s+full\)`)

// readRowDrives is the drive of every read row of the table (readWritesNothing), keyed
// "GET <pattern>", as a route names itself: the request that shows the row writes nothing a read may
// not write and answers a read-only token as it answers that token's writer.
var readRowDrives = map[string]rowDrive{}

// AddReadRowDrives adds entries to readRowDrives, each from the module file of its route (addToMap).
func AddReadRowDrives(entries map[string]rowDrive) struct{} {
	return addToMap("readRowDrives", readRowDrives, entries, servedAsKeyed)
}

// getWriteDrives is the drive of every GET row of the table that writes (readWritesState), keyed
// as readRowDrives is: the request that makes the write the row's WriteNote names, on the seeded
// store. Each delivery read is sent at a window holding a deploy run with no production job of
// its own, the newest run the timeline's and the oldest the pipeline's, and firstToWarn writes
// once per process for each run (delivery.go). The timeline reads only the window around its own
// run; the measures' read reaches the timeline's run too, ten hours after its own, and the
// pipeline reads seven days, which hold all three. So each is sent after the drives whose runs
// it reaches (sendAfter): timeline, then measures, then pipeline. Sent in the order the routes
// are declared, by pattern, the measures went first and its read wrote the timeline's warning
// (envoy-go-race-api job 139500583275).
var getWriteDrives = map[string]rowDrive{}

// AddGetWriteDrives adds entries to getWriteDrives, each from the module file of its route (addToMap).
func AddGetWriteDrives(entries map[string]rowDrive) struct{} {
	return addToMap("getWriteDrives", getWriteDrives, entries, servedAsKeyed)
}

// holdsReadAndNotApprove holds a read-only credential's whoami to its own scopes: read among
// them, approve never.
func holdsReadAndNotApprove(answer map[string]any) string {
	scopes, _ := answer["scopes"].([]any)
	if !slices.Contains(scopes, any(model.ScopeRead)) || slices.Contains(scopes, any(model.ScopeApprove)) {
		return fmt.Sprintf("its scopes are %v, want read among them and never approve", scopes)
	}
	return ""
}

// everyGETRowHasADrive is TestEveryGETRowHasADrive's walk of table, the composed routes with their
// test hooks in. It holds the two registries of drives to the read class: every GET row of the
// table, read off the table, so a GET row added later, in any module, fails here until it is
// driven. It fails for each read row with no drive in readRowDrives, each GET that writes with no
// drive in getWriteDrives, each GET route stating no read class that has a drive in neither, each
// drive that names no GET row of its class or whose target its row's pattern does not match, each
// read's drive that names neither a statement its handler runs nor why it reads from memory, or
// names both, and each drive of a GET that writes that names no write. Every problem is collected
// first and the test fails once, naming each of them, so one run lists all that is missing.
func everyGETRowHasADrive(t *testing.T, table []apiRoute) {
	// Each GET route's pattern and class, as the read-only gate reads it: a route file's declared
	// Read, and a routeRow mount's own row's Read (mountRow).
	patterns := map[string]string{}
	classes := map[string]readWrites{}
	var problems []string
	for _, route := range table {
		if route.Method != http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		patterns[name], classes[name] = route.Pattern, route.Read.Writes
		_, read := readRowDrives[name]
		_, write := getWriteDrives[name]
		switch route.Read.Writes {
		case readWritesNothing:
			if !read {
				problems = append(problems, name+": a read (readWritesNothing) with no drive in readRowDrives")
			}
		case readWritesState:
			if !write {
				problems = append(problems, name+": a GET that writes (readWritesState) with no drive in getWriteDrives")
			}
		default:
			if !read && !write {
				problems = append(problems, name+": a GET route whose declaration states no read class, with no drive in readRowDrives or getWriteDrives")
			}
		}
	}
	if len(patterns) == 0 {
		t.Fatal("the table with its test hooks in holds no GET row, so the walk read nothing")
	}
	rows := getRowsOf(table)
	for _, registry := range []struct {
		name   string
		class  readWrites
		rows   string
		drives map[string]rowDrive
	}{
		{"readRowDrives", readWritesNothing, "read row (readWritesNothing)", readRowDrives},
		{"getWriteDrives", readWritesState, "GET that writes (readWritesState)", getWriteDrives},
	} {
		for name, drive := range registry.drives {
			pattern, mounted := patterns[name]
			switch {
			case !mounted || classes[name] != registry.class:
				problems = append(problems, name+": "+registry.name+" drives it, and it is no "+registry.rows+" of the table")
			case !sendsItsRow(rows, pattern, drive.target):
				problems = append(problems, name+": "+registry.name+" drives it at "+drive.target+", which its pattern does not match")
			case registry.class == readWritesNothing && (drive.statement == nil) == (drive.fromMemory == ""):
				problems = append(problems, name+": its drive must name either a statement its handler runs or why it reads from memory, and not both")
			case registry.class == readWritesState && (drive.statement == nil || drive.stored == ""):
				problems = append(problems, name+": its drive names no write its WriteNote names, or no count of what that write stores")
			}
		}
	}
	sort.Strings(problems)
	t.Logf("walked %d GET rows of the table (test hooks in); readRowDrives holds %d drives and getWriteDrives %d",
		len(patterns), len(readRowDrives), len(getWriteDrives))
	if len(problems) > 0 {
		t.Errorf("the drives (read_class_drive_test.go) have %d problems:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// getRows is the GET rows of the table with its test hooks in (readOnlyTable, getRowsOf), made
// once: what a drive's target is routed by, as the server's own mux routes it.
var getRows = sync.OnceValue(func() *http.ServeMux { return getRowsOf(readOnlyTable()) })

// getRowsOf is a mux holding every GET row of table, each answering nothing.
func getRowsOf(table []apiRoute) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range table {
		if route.Method == http.MethodGet {
			mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	return mux
}

// sendsItsRow reports whether a GET of target reaches the row of pattern: the GET rows of rows
// (getRowsOf) route the request to that row and to no other.
func sendsItsRow(rows *http.ServeMux, pattern, target string) bool {
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	_, matched := rows.Handler(request)
	return matched == http.MethodGet+" "+pattern
}

// driveRowsVariable names the read rows a run of the read drive sends, for a run that needs only
// some of them: the routes' names ("GET <pattern>"), separated by commas.
// Unset or empty, every read row runs.
const driveRowsVariable = "DISPATCH_READ_DRIVE_ROWS"

// drivenRows is every GET row of class in the table's order, with its drive. For the read rows
// (readWritesNothing) it is narrowed to the rows driveRowsVariable names, where the variable names
// any. A row's drive is read from either registry, so a row classed otherwise than its drive's
// registry says is still driven as its class says: that is what a class changed without its drive
// looks like, and the drive is what catches it. It fails for a row of the class with no drive, and
// for a name the variable holds that is no row of the class.
func drivenRows(t *testing.T, class readWrites) ([]string, map[string]rowDrive) {
	t.Helper()
	only := map[string]bool{}
	if class == readWritesNothing {
		for name := range strings.SplitSeq(os.Getenv(driveRowsVariable), ",") {
			if name = strings.TrimSpace(name); name != "" {
				only[name] = true
			}
		}
	}
	var rows []string
	drives := map[string]rowDrive{}
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet || route.Read.Writes != class {
			continue
		}
		if len(only) > 0 && !only[name] {
			continue
		}
		drive, ok := readRowDrives[name]
		if !ok {
			drive, ok = getWriteDrives[name]
		}
		if !ok {
			t.Fatalf("%s: a row of its class with no drive in either registry", name)
		}
		rows = append(rows, name)
		drives[name] = drive
	}
	var unknown []string
	for name := range only {
		if _, driven := drives[name]; !driven {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		t.Fatalf("%s names %v, which are no rows of the class this test drives", driveRowsVariable, unknown)
	}
	if len(rows) == 0 {
		t.Fatal("no row to drive")
	}
	return rows, drives
}

// driveSend is one request of a drive: who sends it and the request.
type driveSend struct {
	who      string
	personal bool
	request  func(t *testing.T, target string) *http.Request
}

// drivenRequest is request on a context the test marks (countedRead), so the tracer tells its
// own statements and the work it detaches from those the server runs on a context of its own;
// and carrying Dispatch-Trees: 1, so every row that shows a text's tree shows it, and stores it
// the first time.
func drivenRequest(request *http.Request) *http.Request {
	request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	request.Header.Set(displayTreesHeader, "1")
	return request
}

// brokerSend is the send of a broker token: presented under DPoP with a fresh proof of the
// caller's key.
func (w *driveWorld) brokerSend(who, token string) driveSend {
	return driveSend{who: who, request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(w.caller.presenting(t, http.MethodGet, target, token, nil))
	}}
}

// personalSend is the send of a personal token: presented as a bearer, as its agent presents it.
func personalSend(who, token string) driveSend {
	return driveSend{who: who, personal: true, request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(brokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, ""))
	}}
}

// pairs is every pair of credentials a read row is sent with: a read-only credential and its
// writer, the same identity holding person and not read, each pair sent on one state.
func (w *driveWorld) pairs() [][2]driveSend {
	return [][2]driveSend{
		{w.brokerSend("the machine login's narrowed token", w.readOnly), w.brokerSend("its writer", w.writer)},
		{personalSend("P's personal token holding read and person", w.personalReadOnly), personalSend("P's personal token holding person", w.personalWriter)},
	}
}

// driveTally counts what one world of the read drive saw, for its log line.
type driveTally struct {
	rows, windows, statements int
	writes                    map[string]int
	treesStored               []string
}

// proofInsert is the insert that spends a broker token's proof.
var proofInsert = statementOf(`^\s*insert\s+into\s+dpop_proofs\b`)

// refreshClaim and refreshedPair are the writes of the refresh of a linked GitHub account's
// expired access token that GitHub answers with a rotated pair (store.GitHubConnections.Refresh):
// the claim of the connection, and the write of that pair under the next token generation.
var (
	refreshClaim  = statementOf(`^\s*update\s+github_connections\s+set\s+refresh_claimant\s*=\s*\$\d+::uuid`)
	refreshedPair = statementOf(`^\s*update\s+github_connections\s+set\s+access_token\s*=\s*\$\d+\s*,\s*refresh_token\s*=`)
)

// History refuses the read-only credential the general drive traces. Trace a person-scoped
// request too, so the successful path that receives the host's page cannot write to Postgres.
// The server's identity cache runs on a clock each version's request moves past the entry the
// request before it kept (identity.IdentityCacheTTL), so each looks its token up, as the drive's
// personal pairs do (startPersonalPair).
func TestAgentStreamHistoryWritesNothingToPostgres(t *testing.T) {
	t.Parallel()
	const page = `{"v":1,"kind":"history","session_id":"` + plannerSessionID + `","frames":[{"kind":"message","seq":1}],"earlier":"older"}`
	source := agentstream.NewMemory()
	source.SetHistory(plannerSessionID, "cursor", agentstream.Frame(page))
	world := &driveWorld{raw: storetest.Open(t), tracer: &poolStatements{}, entries: clocktest.New(time.Now())}
	world.rig = newBrokerTokenRigOn(t, testServerOptions{store: world.raw, tracer: world.tracer, agentStream: source, identityCache: identity.NewCache(world.entries)})
	world.rig.served.readWorkers = &duty.Work{}
	world.tracer.waitWork = world.waitReadWork
	viewer := personalSend("a person-scoped token", personalTokenHolding(t, world.raw, model.ScopePerson))
	world.tracer.settle(t, "before requesting history")

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + agentHistoryPath + "?before=cursor"
			world.entries.Advance(identity.IdentityCacheTTL)
			var answer *httptest.ResponseRecorder
			statements := world.tracer.window(t, target, 0, func() {
				answer = world.rig.serve(viewer.request(t, target))
			})
			requireHistoryPage(t, answer, page)
			if !holdsStatement(statements, agentTokenLookup) {
				t.Fatalf("the window did not trace the request's credential lookup:\n%s", statementList(statements))
			}
			for _, statement := range statements {
				if statement.readable && (len(statement.writes) == 0 ||
					len(statement.writes) == 1 && lastUsedUpdate.MatchString(statement.sql)) {
					continue
				}
				t.Errorf("the history request ran a statement that was not a read or the credential's last-use update: %s", statement.sql)
			}
		})
	}
}

// TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter: every read row of the table
// (readWritesNothing), sent on a seeded store (newDriveWorld) by two pairs of credentials, each
// a read-only credential and its writer: the golden file's answer of a machine login's narrowed
// token (read-person, P, session S) and the same answer with the project scope person and no
// read; and P's personal token holding read and person, and P's holding person. In each pair the
// read-only credential is sent first, so nothing its writer writes is what the read-only request
// read. Before the personal pair, P's read-only token is left with no last use and P's writer with
// one staged past the run (startPersonalPair, runLeft): the read-only request makes its last-use
// write, under both answers, and the writer's request makes none however late in the run it
// comes, so no row of the drive checks agentTokenUse's minute.
//
// A tracer on the whole pool the server and the broker-token verifier share records every
// statement on any context (poolStatements), and each read-only request is sent in a window: it
// opens before the request and closes only after its read stages, statistics refreshes, roster
// fetches, startup marker and detached writes have completed. The window waits for that work with
// no bound of its own, so work that never completes fails the row where every wait of the test
// gives up, at the test binary's deadline less the margin. The window must hold no write a read
// may not make (readMayWrite), wherever it ran; it must hold the request's own credential check,
// the insert that spends the broker token's proof or the lookup of the personal token; and it
// must hold the statement the row's drive names, unless the drive says why the handler reads from
// memory. Each read-only answer must equal its writer's, status and body, but for the members the
// row's drive lists as volatile, each with its reason, and but for a row whose answer describes
// the credential (whoami), whose credential's members are held to the read-only credential's own
// answer.
//
// A row whose drive names expiredLink, each snippet row, is sent once more after its pairs, in a
// window of its own: by P at a browser holding a verified principal (drivePrincipal) whose linked
// GitHub account's access token has expired (expireLinkedAccount), which the read refreshes
// through the stand-in's token endpoint. No read-only token reaches that refresh, so the answer is
// held to its status alone; the window must hold no write a read may not make, the statement the
// row's drive names, and the refresh's claim of the connection and the rotated pair it writes
// (refreshClaim, refreshedPair), so a refresh that wrote nothing fails the row.
//
// The rows are dealt, in the table's order, to two worlds (driveWorlds says why two), each a
// seeded store, a server and a tracer of its own (newDriveWorld). The worlds run at once, beside
// each other inside the test's own -parallel slot, and each sends its rows one after another, so
// a window reads its own world's pool alone and holds no statement of a row another world sends
// beside it.
// Statements between windows are checked too. Each world finishes with a two-second observation
// after its last row, so an unregistered worker cannot escape by writing between requests or
// after the last response. Such a failure may name the following row or the end of the world,
// rather than the row that started the worker.
// The writing-token oracle's own context and its descendants are exempt from gap policy, as in
// the base test: a writing results read may persist metadata. Unmarked work is never exempt,
// including an unregistered worker that writes while the oracle is serving.
//
// In each world, before its first row, a calibration window, GET /api/v1/limits under the
// deployment's shared token, joins known workers and observes two more seconds for an unknown
// background writer. It must hold no write. Then the pre-check must see, in its own windows, the
// insert into session_owners that ties a session to its person (a read-only token's first read of
// a session no request has tied), an insert into text_trees (the first read of a version no other
// test or world has shown), one upsert of route_roster on the server's own context (a read of a
// stale roster), and the term statistics refresh a related read starts on the server's own
// context, so a tracer that sees nothing, or sees the request's own context alone, fails before
// any row, and each window holds its writes to the closed list (readMayWrite).
//
// DISPATCH_READ_DRIVE_ROWS narrows the run to the rows it names, separated by commas (each
// "GET <pattern>"); unset, every read row runs. The calibration and the pre-check run either way.
func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter(t *testing.T) {
	t.Parallel()
	rows, drives := drivenRows(t, readWritesNothing)
	worlds := max(1, min(len(rows), driveWorlds))
	// The worlds run inside one subtest, each world's Run called from a goroutine of its own, and
	// the subtest returns only once every world has ended (testing lets Run be called from several
	// goroutines while the outer function waits for each). So the worlds share the test's own
	// -parallel slot, and the test's time (go test -json's Elapsed, which CI's legs are dealt by)
	// is the worlds' own (driveWorlds).
	t.Run("worlds", func(t *testing.T) {
		var running sync.WaitGroup
		for first := range worlds {
			running.Go(func() {
				t.Run(fmt.Sprintf("world %d of %d", first+1, worlds), func(t *testing.T) {
					world := newDriveWorld(t)
					world.calibrate(t)
					world.precheck(t)
					tally := driveTally{writes: map[string]int{}}
					for at := first; at < len(rows); at += worlds {
						name := rows[at]
						t.Run(name, func(t *testing.T) {
							world.driveRead(t, name, drives[name], &tally)
						})
					}
					tail := world.tracer.window(t, "after the world's last row", driveCalibrationWindow, func() {})
					requireReadsWrites(t, "after the world's last row", nonOracleStatements(tail))
					writes := make([]string, 0, len(tally.writes))
					for _, write := range slices.Sorted(maps.Keys(tally.writes)) {
						writes = append(writes, fmt.Sprintf("%s ×%d", write, tally.writes[write]))
					}
					t.Logf("drove %d read rows in %d read-only windows holding %d statements; their writes: %s; the rows whose read-only request stored a tree: %v",
						tally.rows, tally.windows, tally.statements, strings.Join(writes, ", "), tally.treesStored)
				})
			})
		}
		running.Wait()
	})
}

// driveWorlds is how many worlds the read drive deals its rows to, and never more than there are
// rows. Each world seeds the whole store, calibrates, prechecks and holds its two observations,
// but sends only its share of the rows, so two worlds send the rows in about half the time one
// would, for one more world's setup. Each world runs beside the other inside the test's own
// -parallel slot, so no world waits for a slot of the package's queue inside the test's time: a
// world run as a parallel subtest waits for a slot behind the whole package's queue once the
// subtest above it returns, and in seven merge-group runs of envoy-go-race-api (47772931043 to
// 47784508826) those waits took 92 to 402 s of a test time of 116 to 448 s.
const driveWorlds = 2

// calibrate joins the known workers of GET /api/v1/limits under the shared token, then observes
// the whole pool for driveCalibrationWindow. A write in that interval catches a background
// source the completion barriers do not name, even though this request itself writes nothing.
func (w *driveWorld) calibrate(t *testing.T) {
	t.Helper()
	w.tracer.settle(t, "before the calibration row")
	var response *httptest.ResponseRecorder
	statements := w.tracer.window(t, "the calibration row", driveCalibrationWindow, func() {
		request := drivenRequest(httptest.NewRequest(http.MethodGet, "/api/v1/limits", nil))
		request.Header.Set("Authorization", "Bearer agent-token")
		response = w.rig.serve(request)
	})
	if response.Code != http.StatusOK {
		t.Fatalf("the calibration row: GET /api/v1/limits answered %d %s", response.Code, response.Body.String())
	}
	if writes := writesIn(statements); len(writes) > 0 {
		t.Fatalf("the calibration window of GET /api/v1/limits under the shared token holds writes %v: a duty of the rig writes while a row is driven, and must be stopped for the drive", writes)
	}
	t.Logf("the calibration window held %d statements and no write", len(statements))
}

// precheck shows the tracer sees the four writes a read makes beyond its proof, each in its own
// window, two of them on the server's own context, and leaves the roster stale again for the rows.
func (w *driveWorld) precheck(t *testing.T) {
	t.Helper()
	readOnly := w.brokerSend("the machine login's narrowed token", w.readOnly)
	send := func(sender driveSend, what, target string) []drivenStatement {
		t.Helper()
		w.tracer.settle(t, "before "+what)
		var response *httptest.ResponseRecorder
		statements := w.tracer.window(t, what, 0, func() { response = w.rig.serve(sender.request(t, w.fill(t, target))) })
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s answered %d %s", what, target, response.Code, response.Body.String())
		}
		requireReadsWrites(t, what, statements)
		return statements
	}
	count := func(statements []drivenStatement, pattern *regexp.Regexp) (all, unmarked int) {
		for _, statement := range statements {
			if pattern.MatchString(statement.sql) {
				all++
				if !statement.marked {
					unmarked++
				}
			}
		}
		return all, unmarked
	}

	// The drive's own tokens tied their session when mintTokens verified them, so a session's
	// first request, which ties it to its person (recordSessionToken), is the untied token's.
	untied := w.brokerSend("a read-only token of a session no request has tied", w.untiedReadOnly)
	tie := send(untied, "the pre-check's first read of a session", "/api/v1/whoami")
	if tied, _ := count(tie, statementOf(`\binsert\s+into\s+session_owners\b`)); tied != 1 {
		t.Fatalf("the pre-check's first read of a session made %d inserts into session_owners, want its tie: %v", tied, writesIn(tie))
	}

	trees := send(readOnly, "the pre-check's read of a version no other test has shown", "/api/v1/artifacts/$prose/versions/1")
	if stored, _ := count(trees, statementOf(`^\s*insert\s+into\s+text_trees\b`)); stored != 1 {
		t.Fatalf("the pre-check's read of a version no other test has shown made %d inserts into text_trees, want one: %v", stored, writesIn(trees))
	}

	w.staleRoster(t)
	roster := send(readOnly, "the pre-check's read of a stale roster", "/api/v1/agents")
	upserts, unmarked := count(roster, statementOf(`^\s*insert\s+into\s+route_roster\b.*\bon\s+conflict\b`))
	if upserts != 1 || unmarked != 1 {
		t.Fatalf("the pre-check's read of a stale roster made %d upserts of route_roster, %d of them on the server's own context, want one there: %v",
			upserts, unmarked, writesIn(roster))
	}

	related := send(readOnly, "the pre-check's related read of a project with no term statistics",
		"/api/v1/projects/$precheckProject/related?title=Drive+every+row&text=The+issue+page+lists+every+open+ask")
	totals, unmarked := count(related, statementOf(`\b(insert\s+into|update)\s+search_term_totals\b`))
	if totals == 0 || unmarked != totals {
		t.Fatalf("the pre-check's related read made %d writes of search_term_totals, %d of them on the server's own context, want the refresh's, all there: %v",
			totals, unmarked, writesIn(related))
	}
	t.Logf("the pre-check saw a session's tie on its first read, one insert into text_trees, one upsert of route_roster on the server's own context, and %d writes of search_term_totals there", totals)
	w.staleRoster(t)
}

// driveRead sends one read row with each pair (pairs), the read-only credential first, each in a
// window, and, where its drive names expiredLink, once more as P at a browser (driveExpiredLink);
// it holds each window and each answer to what the test's comment says.
func (w *driveWorld) driveRead(t *testing.T, name string, drive rowDrive, tally *driveTally) {
	t.Helper()
	target := w.fill(t, drive.target)
	pattern := strings.TrimPrefix(name, http.MethodGet+" ")
	if !sendsItsRow(getRows(), pattern, target) {
		t.Fatalf("the filled target %s is no request of %s", target, name)
	}
	status := drive.status
	if status == 0 {
		status = http.StatusOK
	}
	for _, pair := range w.pairs() {
		readOnly, writer := pair[0], pair[1]
		what := readOnly.who + " on " + target
		w.tracer.settle(t, "before "+what)
		if readOnly.personal {
			w.startPersonalPair(t)
		}
		var answer *httptest.ResponseRecorder
		statements := w.tracer.window(t, what, 0, func() { answer = w.rig.serve(readOnly.request(t, target)) })
		tally.windows++
		tally.statements += len(statements)
		for _, write := range requireReadsWrites(t, what, statements) {
			tally.writes[write]++
			if write == "insert text_trees" && !slices.Contains(tally.treesStored, name) {
				tally.treesStored = append(tally.treesStored, name)
			}
		}
		check := proofInsert
		if readOnly.personal {
			check = agentTokenLookup
		}
		if !holdsStatement(statements, check) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the request's own credential check:\n%s",
				what, check, len(statements), statementList(statements))
		}
		if drive.statement != nil && !holdsStatement(statements, drive.statement) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the handler's read:\n%s",
				what, drive.statement, len(statements), statementList(statements))
		}
		if drive.alsoStatement != nil && !holdsStatement(statements, drive.alsoStatement) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the handler's additional read:\n%s",
				what, drive.alsoStatement, len(statements), statementList(statements))
		}
		oracle := writer.request(t, target)
		oracle = oracle.WithContext(context.WithValue(oracle.Context(), writingOracle{}, true))
		answered := w.rig.serve(oracle)
		w.tracer.settle(t, "after "+writer.who+" on "+target)
		if drive.readOnlyRefused {
			if why := notTheGatesRefusal(answer, contracts.DispatchReadOnlyToken, ""); why != "" {
				t.Errorf("%s: %s, want 403 %s", what, why, contracts.DispatchReadOnlyToken)
			}
			if answered.Code != status {
				t.Errorf("%s: writer answered %d %s, want %d", what, answered.Code, cutBody(answered.Body.String()), status)
			}
			continue
		}
		if answer.Code != status {
			t.Errorf("%s: answered %d %s, want %d", what, answer.Code, cutBody(answer.Body.String()), status)
		}
		if refusal := gateRefusalOf(answer).Code; refusal == contracts.DispatchReadOnlyToken || refusal == contracts.DispatchAsOfTokenNotServed {
			t.Errorf("%s: the gate refused a read: %s", what, answer.Body.String())
		}
		if difference := answerDifference(answer, answered, drive.volatile, drive.credential); difference != "" {
			t.Errorf("%s: %s", what, difference)
		}
	}
	if drive.expiredLink {
		w.driveExpiredLink(t, target, drive, status)
	}
	tally.rows++
}

// driveExpiredLink sends target as P at a browser whose linked GitHub account's access token has
// expired (expireLinkedAccount), in a window of its own, and holds the window and the answer to
// what the test's comment says of them. The window is no read-only credential's, so the world's
// tally of read-only windows leaves it out.
func (w *driveWorld) driveExpiredLink(t *testing.T, target string, drive rowDrive, status int) {
	t.Helper()
	what := "P at a browser whose linked GitHub account's token has expired, on " + target
	w.tracer.settle(t, "before "+what)
	w.expireLinkedAccount(t)
	request := drivenRequest(newDispatchRequest(t, http.MethodGet, target, nil, drivePerson))
	var answer *httptest.ResponseRecorder
	statements := w.tracer.window(t, what, 0, func() { answer = w.rig.serve(request) })
	requireReadsWrites(t, what, statements)
	for _, want := range []*regexp.Regexp{drive.statement, refreshClaim, refreshedPair} {
		if want != nil && !holdsStatement(statements, want) {
			t.Errorf("%s: the window holds no statement matching %s among %d:\n%s", what, want, len(statements), statementList(statements))
		}
	}
	if answer.Code != status {
		t.Errorf("%s: answered %d %s, want %d", what, answer.Code, cutBody(answer.Body.String()), status)
	}
}

// statementList is statements, one a line, for a failure to show.
func statementList(statements []drivenStatement) string {
	lines := make([]string, 0, len(statements))
	for _, statement := range statements {
		context := "server"
		if statement.marked {
			context = "request"
		}
		lines = append(lines, "  ["+context+"] "+oneLine(statement.sql))
	}
	return strings.Join(lines, "\n")
}

// TestEveryGETThatWritesMakesItsWrite: every GET row of the table that writes (readWritesState),
// sent with a writing token, the golden machine-login answer with the project scope person and no
// read, makes the write its WriteNote names: the going stream stores the end frame of a run past
// its deadline in going_events, and each delivery read inserts delivery_run_warnings for the
// deploy run with no production job that is its own. It runs on the drive rig (newDriveRig) with
// only the state those writes read (driveWorld.seedWrites), not the whole seeded store. Each is
// sent in a window as the reads are, which must hold that write, and the store must hold none of
// the row's rows before it and one after. Each row runs after the rows its drive's sendAfter
// names, the order getWriteDrives's runs need (sendOrder), and otherwise in the table's order.
func TestEveryGETThatWritesMakesItsWrite(t *testing.T) {
	t.Parallel()
	rows, drives := drivenRows(t, readWritesState)
	rows = sendOrder(t, rows, drives)
	worlds := map[string]*driveWorld{}
	stored := func(t *testing.T, world *driveWorld, drive rowDrive) int {
		t.Helper()
		var count int
		if err := world.raw.Pool.QueryRow(context.Background(), world.fill(t, drive.stored)).Scan(&count); err != nil {
			t.Fatalf("count what %s stores: %v", drive.stored, err)
		}
		return count
	}
	for _, name := range rows {
		// Each version uses separate rows so a read does not consume the other version's write.
		version, _, _ := strings.Cut(strings.TrimPrefix(name, "GET /api/"), "/")
		world := worlds[version]
		if world == nil {
			world = newDriveRig(t)
			world.seedWrites(t)
			worlds[version] = world
		}
		writer := world.brokerSend("the writing token", world.writer)
		t.Run(name, func(t *testing.T) {
			drive := drives[name]
			target := world.fill(t, drive.target)
			if before := stored(t, world, drive); before != 0 {
				t.Fatalf("before the drive the store holds %d of what %s writes, want none", before, name)
			}
			world.tracer.settle(t, "before "+target)
			var answer *httptest.ResponseRecorder
			statements := world.tracer.window(t, target, 0, func() { answer = world.rig.serve(writer.request(t, target)) })
			if answer.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", target, answer.Code, cutBody(answer.Body.String()))
			}
			if !holdsStatement(statements, drive.statement) {
				t.Errorf("GET %s: the window holds no statement matching %s among %d:\n%s",
					target, drive.statement, len(statements), statementList(statements))
			}
			if after := stored(t, world, drive); after != 1 {
				t.Errorf("GET %s: the store holds %d of what it writes (%s), want one", target, after, drive.stored)
			}
			t.Logf("GET %s made its write %s, the window's writes %v", target, drive.statement, writesIn(statements))
		})
	}
}

// sendOrder is rows with each sent after every row its drive's sendAfter names, and otherwise in
// the order rows gives. It fails for a name that is no row of the class, and for names that order
// no row first.
func sendOrder(t *testing.T, rows []string, drives map[string]rowDrive) []string {
	t.Helper()
	sent := map[string]bool{}
	order := make([]string, 0, len(rows))
	for len(order) < len(rows) {
		placed := false
		for _, name := range rows {
			if sent[name] {
				continue
			}
			ready := true
			for _, before := range drives[name].sendAfter {
				if _, row := drives[before]; !row {
					t.Fatalf("%s is to be sent after %s, which is no row of its class", name, before)
				}
				ready = ready && sent[before]
			}
			if ready {
				sent[name], placed = true, true
				order = append(order, name)
			}
		}
		if !placed {
			t.Fatalf("the drives' sendAfter orders none of %v first", rows)
		}
	}
	return order
}
