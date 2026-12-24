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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type rowDrive struct {
	target          string
	statement       *regexp.Regexp
	alsoStatement   *regexp.Regexp
	fromMemory      string
	status          int
	readOnlyRefused bool
	volatile        []volatileMember
	credential      *credentialAnswer
	expiredLink     bool
	stored          string
	sendAfter       []string
}

func statementOf(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?is)` + pattern)
}

const noBroker = "it relays the secrets broker, which this rig does not configure, and answers its no-broker answer from memory"

const testHookRead = "a test hook, it reads this process's memory and no row"

const documentHookRead = "a document test hook on a document service built without its hooks, it answers TEST_HOOKS_OFF from memory"

const readTime = "the moment the read was answered, which each read takes from its own clock"

const searchTook = "how long the search ran, which each read times on its own clock"

const searchRecorded = "the id of the search's own record, which each search makes afresh"

const postHistoryStatement = `\bleft\s+join\s+lateral\s*\(\s*select\s+id,\s*body,\s*edited_by,\s*edited_at\s+from\s+post_body_history\b`

var projectControllerReadStatement = statementOf(`\bfrom\s+projects\s+p\s+left\s+join\s+project_controllers\b`)

var projectRowRead = statementOf(`\bselect\s+key,\s*name,\s*gated_steps,\s*default_repo,\s*proven_sessions,\s*created_at\s+from\s+projects\s+where\s+key\s*=\s*\$1\b`)

var issueMapReadStatement = statementOf(`\bwith\s+recursive\s+map_subtree\s+as\b`)

func accessorVersionRead(last, number string) *regexp.Regexp {
	return statementOf(`\bselect\s+v\.number,\s*` + regexp.QuoteMeta(versions.TextOf("v")) + `,.*\b` + last +
		`\s+from\s+artifact_versions\s+v\s+where\s+v\.artifact_id\s*=\s*\$1::uuid\s+and\s+v\.number\s*=\s*` + number)
}

var versionRead = accessorVersionRead(`v\.sha256`, `\$2\b`)

var inboxCountsStatement = statementOf(`\bselect\s+coalesce\(a\.author->>'kind',\s*''\)`)

var askRewriteDraftRead = statementOf(`\bfrom\s+ask_rewrites\s+r,\s*lateral\b`)

var searchEngineReadingStatement = statementOf(`\bfrom\s+\(select\s+websearch_to_tsquery\('english',\s*r\.text\)\s+as\s+full,\s*r\.text\s+` +
	`from\s+\(select\s+` + regexp.QuoteMeta(searchWebsearchText) + `\s+as\s+text\)\s+r\)`)

var readRowDrives = map[string]rowDrive{}

// AddReadRowDrives adds entries to readRowDrives, each from the module file of its route (addToMap).
func AddReadRowDrives(entries map[string]rowDrive) struct{} {
	return addToMap("readRowDrives", readRowDrives, entries, servedAsKeyed)
}

var getWriteDrives = map[string]rowDrive{}

// AddGetWriteDrives adds entries to getWriteDrives, each from the module file of its route (addToMap).
func AddGetWriteDrives(entries map[string]rowDrive) struct{} {
	return addToMap("getWriteDrives", getWriteDrives, entries, servedAsKeyed)
}

func holdsReadAndNotApprove(answer map[string]any) string {
	scopes, _ := answer["scopes"].([]any)
	if !slices.Contains(scopes, any(model.ScopeRead)) || slices.Contains(scopes, any(model.ScopeApprove)) {
		return fmt.Sprintf("its scopes are %v, want read among them and never approve", scopes)
	}
	return ""
}

var getRows = sync.OnceValue(func() *http.ServeMux { return getRowsOf(readOnlyTable()) })

func getRowsOf(table []apiRoute) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range table {
		if route.Method == http.MethodGet {
			mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	return mux
}

func sendsItsRow(rows *http.ServeMux, pattern, target string) bool {
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	_, matched := rows.Handler(request)
	return matched == http.MethodGet+" "+pattern
}

const driveRowsVariable = "DISPATCH_READ_DRIVE_ROWS"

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
	var rows, missing []string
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
			missing = append(missing, name)
			continue
		}
		rows = append(rows, name)
		drives[name] = drive
	}
	if len(missing) != 0 {
		sort.Strings(missing)
		t.Fatalf("read rows of this class with no drive in either registry: %v", missing)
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

type driveSend struct {
	who      string
	personal bool
	request  func(t *testing.T, target string) *http.Request
}

func drivenRequest(request *http.Request) *http.Request {
	request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	request.Header.Set(displayTreesHeader, "1")
	return request
}

func (w *driveWorld) brokerSend(who, token string) driveSend {
	return driveSend{who: who, request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(w.caller.presenting(t, http.MethodGet, target, token, nil))
	}}
}

func personalSend(who, token string) driveSend {
	return driveSend{who: who, personal: true, request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(brokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, ""))
	}}
}

func (w *driveWorld) pairs() [][2]driveSend {
	return [][2]driveSend{
		{w.brokerSend("the machine login's narrowed token", w.readOnly), w.brokerSend("its writer", w.writer)},
		{personalSend("P's personal token holding read and person", w.personalReadOnly), personalSend("P's personal token holding person", w.personalWriter)},
	}
}

type driveTally struct {
	rows, windows, statements int
	writes                    map[string]int
	treesStored               []string
}

var proofInsert = statementOf(`^\s*insert\s+into\s+dpop_proofs\b`)

var (
	refreshClaim  = statementOf(`^\s*update\s+github_connections\s+set\s+refresh_claimant\s*=\s*\$\d+::uuid`)
	refreshedPair = statementOf(`^\s*update\s+github_connections\s+set\s+access_token\s*=\s*\$\d+\s*,\s*refresh_token\s*=`)
)

// History refuses the read-only credential the general drive traces. Trace a person-scoped
// request too, so the successful path that receives the host's page cannot write to Postgres.
// The server's identity cache runs on a clock each version's request moves past the entry the
// request before it kept (identity.IdentityCacheTTL), so each looks its token up, as the drive's
// personal pairs do (startPersonalPair).
// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter(t *testing.T) {
	t.Parallel()
	rows, drives := drivenRows(t, readWritesNothing)
	worlds := max(1, min(len(rows), driveWorlds))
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

const driveWorlds = 2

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
		version, _, _ := strings.Cut(strings.TrimPrefix(name, "GET /api/"), "/")
		world := worlds[version]
		if world == nil {
			world = newDriveRig(t)
			world.seedWrites(t)
			world.rig.served.deps.PodView = agentPodDemandReader(t, world)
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
			world.tracer.window(t, target, 0, func() { answer = world.rig.serve(writer.request(t, target)) })
			if answer.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", target, answer.Code, cutBody(answer.Body.String()))
			}
			if after := stored(t, world, drive); after != 1 {
				t.Errorf("GET %s: the store holds %d of what it writes (%s), want one", target, after, drive.stored)
			}
		})
	}
}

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
