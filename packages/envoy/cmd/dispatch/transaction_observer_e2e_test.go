//go:build e2e

package main

// The real-process proof of Dispatch's transaction log: TestTransactionObserverLive starts the real
// envoy-dispatch as a login that is no superuser, on a database of the test's own that the boot
// migrates, drives a controlled transaction on every way and every source of connections the
// transaction inventory names through the authenticated test hook POST
// /api/v1/transactions/_test/fixture, and judges the process's own stderr log and live exports
// wrapped in genuinely captured Cloud Logging transport entries with the actual reader,
// `envoy-dispatch long-transactions`. The full captured fixture has separate exact-span checks.
// scripts/e2e/dispatch-transaction-observer.sh builds the binary and runs this test;
// scripts/e2e/docs/dispatch-transaction-observer.md maps each case and negative control.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/dispatch/longtx/longtxtest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The variables the driver script hands this test: the envoy-dispatch that serves and reads
// (unset builds this checkout's), and the directory its logs and the reader's answers are kept in
// (unset keeps them in the test's own temporary directory).
const (
	txobsDispatchBinEnv = "TRANSACTION_OBSERVER_E2E_DISPATCH_BIN"
	txobsEvidenceEnv    = "TRANSACTION_OBSERVER_E2E_EVIDENCE"
)

// txobsSource is the source the process's log is read as, and the pod its lines carry in the
// Cloud Logging export.
const txobsSource = "dispatch-transaction-observer-e2e"

const txobsHookPath = "/api/v1/transactions/_test/fixture"

// txobsCapturedExport is the Cloud Logging export captured by the command its README names, and
// txobsCapturedSpans the records and verdicts its spans hold, written apart from the reader.
var (
	txobsCapturedExport = filepath.Join("..", "..", "internal", "dispatch", "longtx", "testdata", "cloud-logging-export.json")
	txobsCapturedSpans  = txobsCapturedExport + ".spans.json"
)

// txobsSettle is how long a case's window runs past its last answer, and how long after that the
// next case starts, so no two windows meet.
const txobsSettle = time.Second

// txobsSettleWhy is the reason each wait for a case's settle gives testwait.Span.
const txobsSettleWhy = "the observer reads by wall-clock window, and the next case starts only once this case's window has closed, which no state of the run reports"

// txobsPastThresholdHold is how long each case of a transaction past 5 s holds it open: a second
// past 5 s for the observer's read that proves it long, which a loaded runner can make late, as
// internal/dispatch/store's tests hold theirs (pastThresholdHold).
const txobsPastThresholdHold = 6 * time.Second

var txobsEndOfTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// txobsWay is one fixture way: the hook's name for it, the function of
// internal/dispatch/store/transaction_fixture.go every record's path names first, the
// application_name of its connection, and how a transaction of it ends where it does not fail.
type txobsWay struct {
	name, function, application, ends string
}

// pathPrefix is how every record's path a fixture of the way writes begins: its function in
// internal/dispatch/store/transaction_fixture.go, then that file's line.
func (w txobsWay) pathPrefix() string {
	return "dispatch/store." + w.function + " transaction_fixture.go:"
}

// txobsWays is every way of the transaction inventory that the transaction log covers.
var txobsWays = []txobsWay{
	{"pool-begin", "fixtureBeginOnPool", "", longtx.Commit},
	{"pool-begin-tx", "fixtureBeginTxOnPool", "", longtx.Commit},
	{"acquired", "fixtureBeginOnAcquired", "", longtx.Commit},
	{"rooms", "fixtureBeginOnRooms", "dispatch-rooms", longtx.Commit},
	{"dedicated", "fixtureBeginOnDedicated", store.FixtureDedicatedApplicationName, longtx.Commit},
	{"room-appends", "fixtureQueueBeginOnRoomAppends", "dispatch-room-appends", longtx.Commit},
	{"exec", "fixtureExecAlone", "", longtx.Commit},
	{"query", "fixtureQueryAlone", "", longtx.Commit},
	{"send-batch", "fixtureSendBatchAlone", "", longtx.Commit},
	{"copy", "fixtureCopyAlone", "", longtx.Commit},
	{"cut", "fixtureExecAtACut", "", longtx.Rollback},
}

// txobsSources is each other source of connections the inventory names: the separate pools and the
// process registry's.
var txobsSources = []txobsWay{
	{"leases", "fixtureBeginOnLeases", "", longtx.Commit},
	{"outbox", "fixtureBeginOnOutbox", "", longtx.Commit},
	{"compaction", "fixtureBeginOnCompaction", "dispatch-compaction", longtx.Commit},
	{"text-trees", "fixtureBeginOnTextTrees", "", longtx.Commit},
	{"horizon", "fixtureBeginOnHorizon", "", longtx.Commit},
	{"health", "fixtureBeginOnHealth", "dispatch-health", longtx.Commit},
	{"registry", "fixtureBeginOnRegistry", "", longtx.Commit},
}

// txobsLeftOut is each way the transaction log leaves out: the migration runner's, and a concurrent
// index build, as the search index build sends its concurrent statements.
var txobsLeftOut = []txobsWay{
	{"migration-runner", "fixtureBeginUnderTheMigrationRunner", "", longtx.Commit},
	{"concurrent-index-build", "fixtureBuildIndexConcurrently", "", longtx.Commit},
}

// leftOut is whether w is a way the transaction log leaves out (txobsLeftOut).
func (w txobsWay) leftOut() bool {
	return slices.Contains(txobsLeftOut, w)
}

// The ways of the observation contract's cases.
var (
	txobsUnread       = txobsWay{"unread-response", "fixtureUnreadResponse", "", ""}
	txobsOneMessage   = txobsWay{"one-message", "fixtureOneMessage", "", longtx.Commit}
	txobsGoesOn       = txobsWay{"commit-and-go-on", "fixtureBatchCommitsAndGoesOn", "", longtx.Commit}
	txobsReleased     = txobsWay{"released-open", "fixtureReleasedOpen", "", longtx.Rollback}
	txobsClosed       = txobsWay{"dedicated-closed-open", "fixtureDedicatedClosedOpen", store.FixtureDedicatedApplicationName, longtx.Rollback}
	txobsOwnRead      = txobsWay{"observer-own-read", "fixtureObserverOwnRead", "dispatch-transaction-observer", ""}
	txobsHeldObserver = txobsWay{"observer-held", "fixtureBeginBesideAHeldObserver", "", ""}
)

// txobsFixture is the hook's body.
type txobsFixture struct {
	Way    string `json:"way"`
	HoldMS int64  `json:"hold_ms"`
	Fail   bool   `json:"fail,omitempty"`
	KeepMS int64  `json:"keep_ms,omitempty"`
}

// txobsAnswer is the hook's answer.
type txobsAnswer struct {
	Transactions []struct {
		PID          int       `json:"pid"`
		BackendStart time.Time `json:"backend_start"`
		VXID         string    `json:"vxid"`
		Tx           string    `json:"tx"`
	} `json:"transactions"`
	ProbeCode string `json:"probe_code"`
	Error     string `json:"error"`
}

// txobsRun is one fixture the test asked for and what the hook answered.
type txobsRun struct {
	way            txobsWay
	fixture        txobsFixture
	sent, answered time.Time
	answer         txobsAnswer
	err            error
	// terminated is whether the test itself ends the fixture's backend while the fixture holds its
	// transaction, so the fixture's commit fails on the server's termination.
	terminated bool
}

func txobsAsk(way txobsWay, hold time.Duration, fail bool, keep time.Duration) txobsRun {
	return txobsRun{way: way, fixture: txobsFixture{Way: way.name, HoldMS: hold.Milliseconds(), Fail: fail, KeepMS: keep.Milliseconds()}}
}

// tx is the identity of the index'th transaction the fixture read from inside it, "" where it
// read none.
func (r txobsRun) tx(index int) string {
	if index >= len(r.answer.Transactions) {
		return ""
	}
	return r.answer.Transactions[index].Tx
}

func (r txobsRun) pid() int {
	if len(r.answer.Transactions) == 0 {
		return 0
	}
	return r.answer.Transactions[0].PID
}

// txobsCase is one window of fixtures run side by side.
type txobsCase struct {
	name     string
	runs     []txobsRun
	from, to time.Time
}

func (c txobsCase) run(way string) txobsRun {
	for _, run := range c.runs {
		if run.way.name == way {
			return run
		}
	}
	return txobsRun{}
}

// txobsRig is the process under proof, its database and login, and where the evidence goes.
type txobsRig struct {
	bin, evidence, home string
	// admin is the server's administrative URL, database the test database's as that login, and
	// name its name; role is the login the process runs as.
	admin, database, name, role string
	db                          *pgx.Conn
	process                     *dispatchProcess
	// processID is the process's random id, which every record it writes names; instance is its
	// registry row's.
	processID, instance string
	readings            int
	records             txobsRecords
	// transport is the captured export's genuinely captured transport entries (txobsTransport),
	// which every live export wraps the process's lines in.
	transport []map[string]any
}

// newTxobsRig makes a login that is no superuser and no member of pg_read_all_stats, an empty
// database that login owns with the two extensions Dispatch's migrations take as given, and starts
// envoy-dispatch on it as that login, which migrates it at boot.
func newTxobsRig(t *testing.T) *txobsRig {
	t.Helper()
	rig := &txobsRig{admin: os.Getenv(storetest.DatabaseURLEnv), bin: os.Getenv(txobsDispatchBinEnv), evidence: os.Getenv(txobsEvidenceEnv), home: t.TempDir()}
	if rig.admin == "" {
		t.Fatalf("%s names no Postgres server: this proof makes its database and login there", storetest.DatabaseURLEnv)
	}
	if rig.bin == "" {
		rig.bin = cmdtest.Build(t, "envoy-dispatch")
	}
	if rig.evidence == "" {
		rig.evidence = t.TempDir()
	}
	rig.transport = txobsTransport(t)
	owned := e2eOwnedDatabase(t, rig.admin, "txobs_", "dispatch_txobs", "create the process's login")
	rig.database, rig.name, rig.role, rig.db = owned.database, owned.name, owned.role, owned.conn
	rig.process = startDispatchProcessWith(t, owned.url, dispatchOptions{Binary: rig.bin})
	if rig.process.budget != 0 {
		t.Fatalf("the Postgres server gives each Dispatch process a connection budget of %d: this proof runs its fixtures side by side at production's pool sizes, so it needs a server that allows them (CI's, with max_connections=1030)", rig.process.budget)
	}
	rig.process.waitHealthy(t)
	for _, line := range rig.lines(t) {
		if line.Kind == longtx.StartedLine {
			rig.processID = line.Process
		}
	}
	registered := regexp.MustCompile(`msg="dispatch: registered this server process" instance=([0-9a-f-]+)`).FindStringSubmatch(rig.process.Output.String())
	if rig.processID == "" || registered == nil {
		t.Fatalf("the process wrote no observer start (%q) or registration (%v):\n%s", rig.processID, registered, rig.process.Output.String())
	}
	rig.instance = registered[1]
	return rig
}

// e2eDatabase is the database and non-superuser login one of the transaction-log proofs owns.
type e2eDatabase struct {
	database, name, role, url string
	conn                      *pgx.Conn
}

func e2eOwnedDatabase(t *testing.T, admin, rolePrefix, dbPrefix, loginLabel string) e2eDatabase {
	t.Helper()
	owned := e2eDatabase{role: rolePrefix + e2eRandom(t)[:12]}
	password := e2eRandom(t)
	txobsExec(t, admin, loginLabel,
		"create role "+owned.role+" login nosuperuser nocreatedb nocreaterole noinherit password '"+password+"'")
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			t.Errorf("drop the login %s: %v", owned.role, err)
			return
		}
		defer conn.Close(context.Background())
		if _, err := conn.Exec(context.Background(), "drop role if exists "+owned.role); err != nil {
			t.Errorf("drop the login %s: %v", owned.role, err)
		}
	})
	owned.database = testdb.DatabaseOn(t, admin, "", dbPrefix)
	parsed, err := url.Parse(owned.database)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	owned.name = strings.TrimPrefix(parsed.Path, "/")
	txobsExec(t, admin, "give the login the database",
		"alter database "+pgx.Identifier{owned.name}.Sanitize()+" owner to "+owned.role)
	txobsExec(t, owned.database, "install the extensions the migrations take as given",
		"create extension if not exists vector", "create extension if not exists btree_gin")
	owned.conn, err = pgx.Connect(context.Background(), owned.database)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { _ = owned.conn.Close(context.Background()) })
	parsed.User = url.UserPassword(owned.role, password)
	owned.url = parsed.String()
	return owned
}

// txobsExec runs statements on a connection of its own to databaseURL, failing the test as what.
func txobsExec(t *testing.T, databaseURL, what string, statements ...string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("%s: connect: %v", what, err)
	}
	defer conn.Close(ctx)
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

// lines is every record of the process's log so far, read in-process for the test's own waits
// alone: every verdict is the actual reader's.
func (rig *txobsRig) lines(t *testing.T) []longtx.Line {
	t.Helper()
	return rig.records.read(t, rig.process, txobsSource)
}

// awaitCovered waits for n covered records written after after, and answers them.
func (rig *txobsRig) awaitCovered(t *testing.T, after time.Time, n int) []longtx.Line {
	t.Helper()
	return rig.records.awaitCovered(t, rig.process, txobsSource, after, n, fmt.Sprintf("%d covered records after %s", n, after.Format(time.RFC3339Nano)), "")
}

// txobsRecords keeps the parsed records and the offset just after the last complete log line.
// The test goroutine owns it; the process's output buffer supplies a safe snapshot while it writes.
type txobsRecords struct {
	offset int
	lines  []longtx.Line
}

func (r *txobsRecords) read(t *testing.T, process *dispatchProcess, source string) []longtx.Line {
	t.Helper()
	text := process.Output.String()[r.offset:]
	end := strings.LastIndexByte(text, '\n') + 1
	if end == 0 {
		return r.lines
	}
	// A chunk starting with "[" in a panic is still text, not a JSON export.
	reader := io.MultiReader(strings.NewReader("text\n"), strings.NewReader(text[:end]))
	lines, err := longtx.Read(reader, source, time.Time{}, txobsEndOfTime)
	if err != nil {
		t.Fatal(err)
	}
	r.offset += end
	r.lines = append(r.lines, lines...)
	return r.lines
}

func (r *txobsRecords) awaitCovered(t *testing.T, process *dispatchProcess, source string, after time.Time, n int, what, none string) []longtx.Line {
	t.Helper()
	var covered []longtx.Line
	testwait.Until(t, what, func() (string, bool) {
		covered = covered[:0]
		for _, line := range r.read(t, process, source) {
			if line.Kind == longtx.CoveredLine && line.Time.After(after) {
				covered = append(covered, line)
			}
		}
		if len(covered) == 0 && none != "" {
			return none, false
		}
		return fmt.Sprintf("%d covered records", len(covered)), len(covered) >= n
	})
	return covered[:n]
}

// call sends run's fixture to the hook as the test's person, never failing the test, so a
// goroutine may call it.
func (rig *txobsRig) call(run txobsRun) txobsRun {
	return txobsSend(rig.process, run)
}

// txobsSend sends a fixture through either proof's process, including from a goroutine.
func txobsSend(process *dispatchProcess, run txobsRun) txobsRun {
	body, err := json.Marshal(run.fixture)
	if err != nil {
		run.err = err
		return run
	}
	run.sent = time.Now()
	answer, err := process.trySend(http.MethodPost, txobsHookPath, string(body), asUser(dispatchTestLogin))
	run.answered = time.Now()
	switch {
	case err != nil:
		run.err = err
	case answer.status != http.StatusOK:
		run.err = fmt.Errorf("the hook answered %s", answer)
	default:
		run.err = json.Unmarshal(answer.body, &run.answer)
	}
	return run
}

// txobsFixtureFaults proves the authenticated request reached its controlled work, rather than
// treating an empty log after an opening error as a short transaction. Deliberate implicit
// failures must carry the expected final error; explicit rollbacks still return no error.
func txobsFixtureFaults(run txobsRun) []string {
	if run.err != nil {
		return []string{fmt.Sprintf("%s: %v", run.way.name, run.err)}
	}
	var faults []string
	wantIdentities := 1
	wantError := ""
	switch run.way.name {
	case "exec", "copy", "cut":
		wantIdentities = 0
	case "one-message", "commit-and-go-on":
		wantIdentities = 2
	}
	if run.fixture.Fail {
		switch run.way.name {
		case "exec", "query", "send-batch", "cut":
			wantError = "22P02"
			wantIdentities = 0
		case "copy":
			wantError = "the copy fixture fails, as it was asked to"
		case "concurrent-index-build":
			// The identity is read in a statement of its own before the build, which then fails.
			wantError = "the concurrent index build fixture fails, as it was asked to"
		}
	}
	if run.terminated {
		// The commit after the hold meets the termination the test sent the backend.
		wantError = "57P01"
	}
	if wantError == "" && run.answer.Error != "" {
		faults = append(faults, fmt.Sprintf("%s: unexpected fixture error: %s", run.way.name, run.answer.Error))
	}
	if wantError != "" && !strings.Contains(run.answer.Error, wantError) {
		faults = append(faults, fmt.Sprintf("%s: error %q, want the deliberate final failure %q", run.way.name, run.answer.Error, wantError))
	}
	if len(run.answer.Transactions) != wantIdentities {
		faults = append(faults, fmt.Sprintf("%s: read %d identities, want %d", run.way.name, len(run.answer.Transactions), wantIdentities))
	}
	seen := map[string]bool{}
	for _, identity := range run.answer.Transactions {
		if identity.PID <= 0 || identity.BackendStart.IsZero() || identity.VXID == "" ||
			identity.Tx != longtx.TxID(identity.PID, identity.BackendStart, identity.VXID) || seen[identity.Tx] {
			faults = append(faults, fmt.Sprintf("%s: invalid or duplicate database identity %+v", run.way.name, identity))
		}
		seen[identity.Tx] = true
	}
	minimum := time.Duration(run.fixture.HoldMS) * time.Millisecond
	keep := time.Duration(run.fixture.KeepMS) * time.Millisecond
	switch run.way.name {
	case "one-message":
		minimum += keep
	case "commit-and-go-on":
		minimum *= 2
	case "unread-response", "observer-held":
		minimum = max(minimum, keep)
	}
	if elapsed := run.answered.Sub(run.sent); run.sent.IsZero() || elapsed < minimum {
		faults = append(faults, fmt.Sprintf("%s: request ran %s, want at least its controlled hold %s", run.way.name, elapsed, minimum))
	}
	return faults
}

// runCase runs every fixture of runs side by side, calls during on the test's goroutine meanwhile
// with the moment they were sent, and answers the case's window: from the first send to a settle
// past the last answer. It returns once that window has passed and a settle more.
func (rig *txobsRig) runCase(t *testing.T, name string, runs []txobsRun, during func(sent time.Time)) txobsCase {
	t.Helper()
	sent := time.Now()
	var ran sync.WaitGroup
	for i := range runs {
		ran.Go(func() { runs[i] = rig.call(runs[i]) })
	}
	if during != nil {
		during(sent)
	}
	ran.Wait()
	c := txobsCase{name: name, runs: runs, from: sent, to: sent}
	for _, run := range runs {
		if faults := txobsFixtureFaults(run); len(faults) != 0 {
			t.Fatalf("%s: fixture did not complete its controlled work:\n%s", name, strings.Join(faults, "\n"))
		}
		if run.answered.After(c.to) {
			c.to = run.answered
		}
	}
	c.to = c.to.Add(txobsSettle)
	testwait.Span(t, time.Until(c.to.Add(txobsSettle)), txobsSettleWhy)
	return c
}

// txobsLog is one log as the reader is given it: the process's own text, and the captured Cloud
// Logging export with each line of that text after its entries.
type txobsLog struct {
	text, local, export string
}

// writeLog writes text, and its export, to the evidence directory under name.
func (rig *txobsRig) writeLog(t *testing.T, name, text string) txobsLog {
	t.Helper()
	log := txobsLog{text: text, local: rig.writeLocal(t, name, text), export: filepath.Join(rig.evidence, name+".export.json")}
	if err := os.WriteFile(log.export, rig.export(t, text), 0o644); err != nil {
		t.Fatal(err)
	}
	return log
}

// writeLocal writes text to the evidence directory under name, as a local log alone, for a reading
// that needs no export, and answers its path.
func (rig *txobsRig) writeLocal(t *testing.T, name, text string) string {
	t.Helper()
	local := filepath.Join(rig.evidence, name+".log")
	if err := os.WriteFile(local, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return local
}

// txobsCapturedEntries is every entry of the captured export, in its order.
func txobsCapturedEntries(t *testing.T) []map[string]any {
	t.Helper()
	captured, err := os.ReadFile(txobsCapturedExport)
	if err != nil {
		t.Fatalf("read the captured export: %v", err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(captured, &entries); err != nil || len(entries) == 0 {
		t.Fatalf("the captured export holds no entries: %v", err)
	}
	return entries
}

// txobsTransport is the captured export's genuinely captured transport entries. Synthetic
// r3-test-* entries stay in the separate exact-span fixture, never in a live export: its
// deliberately unended transaction would contaminate every later live span.
func txobsTransport(t *testing.T) []map[string]any {
	t.Helper()
	var transport []map[string]any
	for _, entry := range txobsCapturedEntries(t) {
		id, ok := entry["insertId"].(string)
		if !ok || id == "" {
			t.Fatal("a captured transport entry has no insertId")
		}
		if !strings.HasPrefix(id, "r3-test-") {
			transport = append(transport, entry)
		}
	}
	if len(transport) != 4 {
		t.Fatalf("the captured transport has %d entries, want the four documented in longtx/testdata/README.md", len(transport))
	}
	return transport
}

// export wraps the live process's lines of text in the captured transport entries: each line, after
// them, is an entry in the form of the first.
func (rig *txobsRig) export(t *testing.T, text string) []byte {
	t.Helper()
	entries := append(slices.Clone(rig.transport), txobsEntries(t, rig.transport, text, txobsSource, "transaction-observer-e2e-")...)
	export, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return export
}

// txobsEntries wraps text in entries shaped like the captured transport's first entry.
func txobsEntries(t *testing.T, transport []map[string]any, text, source, idPrefix string) []map[string]any {
	t.Helper()
	template, err := json.Marshal(transport[0])
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	for i, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "time=") {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(template, &entry); err != nil {
			t.Fatal(err)
		}
		written, _, _ := strings.Cut(strings.TrimPrefix(line, "time="), " ")
		entry["insertId"] = idPrefix + strconv.Itoa(i)
		entry["textPayload"] = line
		entry["timestamp"] = written
		entry["receiveTimestamp"] = written
		entry["resource"].(map[string]any)["labels"].(map[string]any)["pod_name"] = source
		entries = append(entries, entry)
	}
	return entries
}

var txobsLabel = regexp.MustCompile(`[^a-z0-9.]+`)

// read runs the actual reader, `envoy-dispatch long-transactions --format json`, over file for
// [from, to], naming each of expected with --process, and as a local log of txobsSource where
// local is set. It keeps the answer in the evidence directory, and answers the verdict, whose pass
// must agree with the exit status: 0 for a pass, 1 for any other reading.
func (rig *txobsRig) read(t *testing.T, label, file string, from, to time.Time, local bool, expected ...string) longtx.Verdict {
	t.Helper()
	args := []string{"long-transactions", "--from", from.UTC().Format(time.RFC3339Nano), "--to", to.UTC().Format(time.RFC3339Nano), "--format", "json"}
	if local {
		args = append(args, "--source", txobsSource)
	}
	for _, source := range expected {
		args = append(args, "--process", source)
	}
	args = append(args, file)
	out, stderr, code, err := txobsCommand(rig.bin, rig.home, args...)
	if err != nil {
		t.Fatalf("run the reader: %v", err)
	}
	rig.readings++
	kept := filepath.Join(rig.evidence, fmt.Sprintf("reader-%03d-%s.json", rig.readings, strings.Trim(txobsLabel.ReplaceAllString(strings.ToLower(label), "-"), "-")))
	if err := os.WriteFile(kept, out, 0o644); err != nil {
		t.Fatal(err)
	}
	if code != 0 && code != 1 {
		t.Fatalf("%s: the reader exited %d: %s", label, code, stderr)
	}
	var verdict longtx.Verdict
	if err := json.Unmarshal(out, &verdict); err != nil {
		t.Fatalf("%s: the reader's answer is no verdict (%v): %s", label, err, out)
	}
	if verdict.Pass != (code == 0) {
		t.Errorf("%s: the reader exited %d with pass %t", label, code, verdict.Pass)
	}
	return verdict
}

// txobsCommand runs either proof's reader or judge with the same isolated environment.
func txobsCommand(bin, home string, args ...string) (out, errOut []byte, code int, err error) {
	command := exec.Command(bin, args...)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err = command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code, err = exit.ExitCode(), nil
		}
	}
	return stdout.Bytes(), stderr.Bytes(), code, err
}

// judge reads [from, to] of log as a local log and as the Cloud Logging export, holds the two
// readings to the same records and verdict, and answers the local one.
func (rig *txobsRig) judge(t *testing.T, label string, log txobsLog, from, to time.Time) longtx.Verdict {
	t.Helper()
	local := rig.read(t, label+" local", log.local, from, to, true, txobsSource)
	exported := rig.read(t, label+" export", log.export, from, to, false, txobsSource)
	if !reflect.DeepEqual(local.Records, exported.Records) || local.Pass != exported.Pass ||
		len(local.Transactions) != len(exported.Transactions) || len(local.Coverage) != len(exported.Coverage) || len(local.Gaps) != len(exported.Gaps) {
		t.Errorf("%s: the Cloud Logging export's reading differs from the local log's:\nlocal  %+v\nexport %+v", label, local, exported)
	}
	return local
}

// txobsOfLog is whether line is a record of the transaction log, not of the lifecycle.
func txobsOfLog(line longtx.Line) bool {
	return line.Kind == longtx.OpenLine || line.Kind == longtx.EndLine || line.Kind == longtx.CoverageLine
}

// txobsLinesOf is each record of records that run's fixture wrote: its function first in the
// path and, where the fixture read its identity, its connection's pid.
func txobsLinesOf(records []longtx.Line, run txobsRun) []longtx.Line {
	prefix := run.way.pathPrefix()
	var lines []longtx.Line
	for _, line := range records {
		if !txobsOfLog(line) || !strings.HasPrefix(line.Path, prefix) {
			continue
		}
		if pid := run.pid(); pid != 0 && line.PID != pid {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// txobsStray is each record of the transaction log in records that no run of runs wrote.
func txobsStray(records []longtx.Line, runs []txobsRun) []string {
	var faults []string
	for _, line := range records {
		if !txobsOfLog(line) {
			continue
		}
		owned := false
		for _, run := range runs {
			if len(txobsLinesOf([]longtx.Line{line}, run)) == 1 {
				owned = true
				break
			}
		}
		if !owned {
			faults = append(faults, fmt.Sprintf("a record no fixture of the window wrote: %+v", line))
		}
	}
	return faults
}

// txobsOneTransaction holds lines to one transaction's identity: one tx, read as the backend's pid,
// its start and the line's vxid, the one the fixture read from inside it where it read one, on the
// way's connection.
func txobsOneTransaction(run txobsRun, lines []longtx.Line) []string {
	var faults []string
	want := run.tx(0)
	for _, line := range lines {
		if line.Tx == "" || line.Tx != lines[0].Tx || !strings.HasPrefix(line.Tx, strconv.Itoa(line.PID)+"@") || !strings.HasSuffix(line.Tx, "#"+line.VXID) {
			faults = append(faults, fmt.Sprintf("%s: line %+v names no one transaction by its backend and vxid", run.way.name, line))
		}
		if want != "" && line.Tx != want {
			faults = append(faults, fmt.Sprintf("%s: line names %s, the fixture read its transaction as %s", run.way.name, line.Tx, want))
		}
		if line.Application != run.way.application {
			faults = append(faults, fmt.Sprintf("%s: application %q, want %q", run.way.name, line.Application, run.way.application))
		}
	}
	return faults
}

// txobsLong holds lines to one long transaction's open line and its end line, ending as end says,
// its length at least hold and no more than a second past it.
func txobsLong(run txobsRun, lines []longtx.Line, hold time.Duration, end string) []string {
	if len(lines) != 2 || lines[0].Kind != longtx.OpenLine || lines[1].Kind != longtx.EndLine {
		return []string{fmt.Sprintf("%s: want an open line and an end line, got %+v", run.way.name, lines)}
	}
	faults := txobsOneTransaction(run, lines)
	open, ended := lines[0], lines[1]
	if open.AgeMs < 5000 || open.AgeMs > hold.Milliseconds() {
		faults = append(faults, fmt.Sprintf("%s: the open line's age_ms %d, want 5000 to %d", run.way.name, open.AgeMs, hold.Milliseconds()))
	}
	if ended.LengthMs < hold.Milliseconds() || ended.LengthMs > hold.Milliseconds()+1000 || ended.LengthMinMs < 5000 || ended.LengthMinMs > ended.LengthMs {
		faults = append(faults, fmt.Sprintf("%s: the end line's length %d to %d ms, want at least 5000 and %d to %d", run.way.name, ended.LengthMinMs, ended.LengthMs, hold.Milliseconds(), hold.Milliseconds()+1000))
	}
	if ended.End != end || ended.Seen != longtx.SeenReady || ended.Closed {
		faults = append(faults, fmt.Sprintf("%s: the end line says end=%s seen=%s closed=%t, want end=%s seen=ready", run.way.name, ended.End, ended.Seen, ended.Closed, end))
	}
	return faults
}

// txobsPeriodic holds lines to one transaction's open lines at about 5, 10 and 15 s, each within a
// second of its mark, then its end line, at least hold long.
func txobsPeriodic(run txobsRun, lines []longtx.Line, hold time.Duration) []string {
	if len(lines) != 4 {
		return []string{fmt.Sprintf("%s: want three open lines and an end line, got %+v", run.way.name, lines)}
	}
	faults := txobsOneTransaction(run, lines)
	for i, line := range lines[:3] {
		mark := int64(i+1) * 5000
		if line.Kind != longtx.OpenLine || line.AgeMs < mark || line.AgeMs >= mark+1000 {
			faults = append(faults, fmt.Sprintf("%s: line %d is %+v, want an open line at age_ms %d to %d", run.way.name, i, line, mark, mark+1000))
		}
	}
	if ended := lines[3]; ended.Kind != longtx.EndLine || ended.LengthMs < hold.Milliseconds() || ended.End != run.way.ends || ended.Seen != longtx.SeenReady {
		faults = append(faults, fmt.Sprintf("%s: the last line is %+v, want the end, at least %d ms, end=%s seen=ready", run.way.name, ended, hold.Milliseconds(), run.way.ends))
	}
	return faults
}

// txobsOpenBeforeEnd holds lines, a span that ends before the transaction does, to its one open
// line and no end.
func txobsOpenBeforeEnd(run txobsRun, lines []longtx.Line) []string {
	if len(lines) != 1 || lines[0].Kind != longtx.OpenLine || lines[0].AgeMs < 5000 {
		return []string{fmt.Sprintf("%s: before its end the log reads %+v, want its one open line", run.way.name, lines)}
	}
	return txobsOneTransaction(run, lines)
}

// txobsMiddle holds lines, a span after the first line and before the third, to the line at about
// 10 s alone.
func txobsMiddle(run txobsRun, lines []longtx.Line) []string {
	if len(lines) != 1 || lines[0].Kind != longtx.OpenLine || lines[0].AgeMs < 10000 || lines[0].AgeMs >= 11000 {
		return []string{fmt.Sprintf("%s: the middle span reads %+v, want the line at about 10 s alone", run.way.name, lines)}
	}
	return txobsOneTransaction(run, lines)
}

// txobsNone holds lines to none.
func txobsNone(run txobsRun, lines []longtx.Line) []string {
	if len(lines) > 0 {
		return []string{fmt.Sprintf("%s: want no record, got %+v", run.way.name, lines)}
	}
	return nil
}

// txobsClosedEnd holds lines to one long transaction ended by its connection's close: end=rollback
// closed=true, its length from hold to a second past it.
func txobsClosedEnd(run txobsRun, lines []longtx.Line, hold time.Duration) []string {
	if len(lines) != 2 || lines[0].Kind != longtx.OpenLine || lines[1].Kind != longtx.EndLine {
		return []string{fmt.Sprintf("%s: want an open line and an end line, got %+v", run.way.name, lines)}
	}
	faults := txobsOneTransaction(run, lines)
	if ended := lines[1]; !ended.Closed || ended.End != longtx.Rollback || ended.LengthMs < hold.Milliseconds() || ended.LengthMs >= hold.Milliseconds()+1000 {
		faults = append(faults, fmt.Sprintf("%s: the end line is %+v, want closed=true end=rollback after %d to %d ms", run.way.name, ended, hold.Milliseconds(), hold.Milliseconds()+1000))
	}
	return faults
}

// txobsStraddles holds lines to one coverage record of reason unresolved whose length's bounds lie
// on both sides of 5 s, naming tx where tx is not empty, and no long-transaction record.
func txobsStraddles(run txobsRun, lines []longtx.Line, tx string) []string {
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonUnresolved {
		return []string{fmt.Sprintf("%s: want one unresolved coverage record, got %+v", run.way.name, lines)}
	}
	if line := lines[0]; line.LengthMinMs >= 5000 || line.LengthMs <= 5000 || line.Tx != tx {
		return []string{fmt.Sprintf("%s: the record %+v, want bounds that straddle 5000 ms and tx %q", run.way.name, line, tx)}
	}
	return nil
}

// txobsSettledShort holds records to one short record of run's way, of tx, that its backend's
// state_change bounds within 5000 ms of its xact_start.
func txobsSettledShort(run txobsRun, records []longtx.Line, tx string) []string {
	var short []longtx.Line
	for _, line := range records {
		if line.Kind == longtx.ShortLine && strings.HasPrefix(line.Path, run.way.pathPrefix()) {
			short = append(short, line)
		}
	}
	if tx == "" || len(short) != 1 || short[0].Tx != tx || short[0].BoundMs > 5000 || short[0].StateChange == "" || short[0].XactStart == "" {
		return []string{fmt.Sprintf("%s: want one short record of %q bounded within 5000 ms by its backend's state_change, got %+v", run.way.name, tx, short)}
	}
	return nil
}

// txobsOneMessageFaults holds the one-message fixture's lines to its two transactions apart: the
// first, which only the message's xact_start dates, an unresolved coverage record under its own id,
// and the second, open long enough for reads more than 5 s apart to find it, its long records and
// its end under another.
func txobsOneMessageFaults(run txobsRun, lines []longtx.Line) []string {
	first, second := run.tx(0), run.tx(1)
	if first == "" || second == "" || first == second {
		return []string{fmt.Sprintf("%s: the fixture read %+v, want two transactions of their own", run.way.name, run.answer.Transactions)}
	}
	var faults []string
	var coverage, open, ended []longtx.Line
	for _, line := range lines {
		switch line.Kind {
		case longtx.CoverageLine:
			coverage = append(coverage, line)
		case longtx.OpenLine:
			open = append(open, line)
		case longtx.EndLine:
			ended = append(ended, line)
		}
	}
	if len(coverage) != 1 || coverage[0].Reason != longtx.ReasonUnresolved || coverage[0].Tx != first ||
		coverage[0].LengthMinMs >= 5000 || coverage[0].LengthMs <= 5000 {
		faults = append(faults, fmt.Sprintf("%s: want one unresolved record of the first transaction %s straddling 5000 ms, got %+v", run.way.name, first, coverage))
	}
	if len(open) == 0 || len(ended) != 1 || ended[0].Tx != second || ended[0].End != longtx.Commit || ended[0].Seen != longtx.SeenReady {
		faults = append(faults, fmt.Sprintf("%s: want the second transaction %s's long records and its end by its COMMIT, got %+v and %+v", run.way.name, second, open, ended))
	}
	for _, line := range open {
		if line.Tx != second || line.AgeMs < 5000 {
			faults = append(faults, fmt.Sprintf("%s: long record %+v, want the second transaction's at 5000 ms or past", run.way.name, line))
		}
	}
	return faults
}

// txobsGoesOnFaults holds the batch that commits and goes on to two long transactions of about
// hold each under ids of their own: the first ends unknown, seen observed, since its COMMIT's
// answer comes at the batch's end, and the second ends committed at the batch's ReadyForQuery.
func txobsGoesOnFaults(run txobsRun, lines []longtx.Line, hold time.Duration) []string {
	first, second := run.tx(0), run.tx(1)
	if first == "" || second == "" || first == second {
		return []string{fmt.Sprintf("%s: the fixture read %+v, want two transactions of their own", run.way.name, run.answer.Transactions)}
	}
	var faults []string
	for i, want := range []struct{ tx, end, seen string }{{first, longtx.Unknown, longtx.SeenObserved}, {second, longtx.Commit, longtx.SeenReady}} {
		var of []longtx.Line
		for _, line := range lines {
			if line.Tx == want.tx {
				of = append(of, line)
			}
		}
		if len(of) != 2 || of[0].Kind != longtx.OpenLine || of[1].Kind != longtx.EndLine || of[1].End != want.end || of[1].Seen != want.seen ||
			of[1].LengthMs < hold.Milliseconds() || of[1].LengthMs >= hold.Milliseconds()+1000 {
			faults = append(faults, fmt.Sprintf("%s: transaction %d (%s): %+v, want an open line and an end line of about %d ms, end=%s seen=%s", run.way.name, i, want.tx, of, hold.Milliseconds(), want.end, want.seen))
		}
	}
	if len(lines) != 4 {
		faults = append(faults, fmt.Sprintf("%s: %d records, want the two transactions' four", run.way.name, len(lines)))
	}
	return faults
}

// txobsLate holds lines to the transaction a held observer could not read before it ended: one
// unresolved coverage record from 0 to its length, about hold, naming no transaction.
func txobsLate(run txobsRun, lines []longtx.Line, hold time.Duration) []string {
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonUnresolved || lines[0].Tx != "" ||
		lines[0].LengthMinMs != 0 || lines[0].LengthMs < hold.Milliseconds() || lines[0].LengthMs >= hold.Milliseconds()+1000 {
		return []string{fmt.Sprintf("%s: want one unresolved coverage record of 0 to about %d ms, got %+v", run.way.name, hold.Milliseconds(), lines)}
	}
	return nil
}

// txobsFailed holds lines to a failed read with its error, then the transaction unresolved at its
// end, about hold.
func txobsFailed(run txobsRun, lines []longtx.Line, hold time.Duration) []string {
	if len(lines) != 2 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonFailed || lines[0].Error == "" ||
		lines[1].Kind != longtx.CoverageLine || lines[1].Reason != longtx.ReasonUnresolved ||
		lines[1].LengthMs < hold.Milliseconds() || lines[1].LengthMs >= hold.Milliseconds()+1000 {
		return []string{fmt.Sprintf("%s: want a failed read's record with its error, then an unresolved record of about %d ms, got %+v", run.way.name, hold.Milliseconds(), lines)}
	}
	return nil
}

// txobsEndedOwn holds lines to the observer's own transaction whose backend the test ended: its
// own-read record, then, once a replacement connection read that backend gone after the
// fixture's failed commit, an unresolved record from 0 to about hold, both on the observer's
// connection.
func txobsEndedOwn(run txobsRun, lines []longtx.Line, hold time.Duration) []string {
	if len(lines) != 2 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonOwnRead ||
		lines[1].Kind != longtx.CoverageLine || lines[1].Reason != longtx.ReasonUnresolved || lines[1].LengthMinMs != 0 ||
		lines[1].LengthMs < hold.Milliseconds() || lines[1].LengthMs >= hold.Milliseconds()+2000 {
		return []string{fmt.Sprintf("%s: want its own-read record, then an unresolved record of 0 to about %d ms, got %+v", run.way.name, hold.Milliseconds(), lines)}
	}
	var faults []string
	for _, line := range lines {
		if line.Application != run.way.application {
			faults = append(faults, fmt.Sprintf("%s: application %q, want %q", run.way.name, line.Application, run.way.application))
		}
	}
	return faults
}

// txobsRecovered holds the span after the observer's ended backend was read gone to a pass with no
// record of the transaction log, each acknowledgement that covers the span alone counting nothing
// incomplete: the ended backend's candidate counts no more.
func txobsRecovered(verdict longtx.Verdict) []string {
	faults := txobsShortWindow(verdict)
	if verdict.Acknowledgements < 2 {
		faults = append(faults, fmt.Sprintf("%d acknowledgements, want at least 2", verdict.Acknowledgements))
	}
	for _, line := range verdict.Records {
		if line.Kind == longtx.CoveredLine && !line.From.Before(verdict.From) && line.Incomplete != 0 {
			faults = append(faults, fmt.Sprintf("an acknowledgement after the recovery %+v, want nothing incomplete", line))
		}
	}
	return faults
}

// txobsIncompleteAt is text with its acknowledgement written at at made to count one candidate
// incomplete.
func txobsIncompleteAt(t *testing.T, text string, at time.Time) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if !strings.Contains(line, `msg="`+longtx.CoveredMessage+`"`) {
			continue
		}
		written, _, _ := strings.Cut(strings.TrimPrefix(line, "time="), " ")
		if stamped, err := time.Parse(time.RFC3339Nano, written); err == nil && stamped.Equal(at) {
			lines[i] = strings.Replace(line, " "+longtx.IncompleteKey+"=0", " "+longtx.IncompleteKey+"=1", 1)
			return strings.Join(lines, "\n")
		}
	}
	t.Fatalf("no acknowledgement written at %s", at.Format(time.RFC3339Nano))
	return ""
}

// awaitObserverRead waits until the process's observer connection starts a statement after after,
// as pg_stat_activity's query_start reads it on the database's clock.
func (rig *txobsRig) awaitObserverRead(t *testing.T, after time.Time) {
	t.Helper()
	testwait.Until(t, "a read of the observer after "+after.Format(time.RFC3339Nano), func() (string, bool) {
		var read bool
		if err := rig.db.QueryRow(context.Background(),
			`select exists (select from pg_stat_activity where usename = $1 and application_name = $2 and query_start > $3)`,
			rig.role, txobsOwnRead.application, after).Scan(&read); err != nil {
			t.Fatalf("read the observer's backend: %v", err)
		}
		return "none yet", read
	})
}

// awaitOwnRead waits for an own-read record of the observer-own-read fixture written after after,
// and answers the pid of the backend it names.
func (rig *txobsRig) awaitOwnRead(t *testing.T, after time.Time) int {
	t.Helper()
	return testwait.Until(t, "the own-read record of the observer's held transaction", func() (int, bool) {
		for _, line := range rig.lines(t) {
			if line.Kind == longtx.CoverageLine && line.Reason == longtx.ReasonOwnRead && line.Time.After(after) &&
				strings.HasPrefix(line.Path, txobsOwnRead.pathPrefix()) {
				return line.PID, true
			}
		}
		return 0, false
	})
}

// txobsBackend is a backend as pg_stat_activity names it: its pid and its start.
type txobsBackend struct {
	pid   int
	start time.Time
}

// observerBackends is each backend of the process's observer connections.
func (rig *txobsRig) observerBackends(t *testing.T) []txobsBackend {
	t.Helper()
	rows, err := rig.db.Query(context.Background(), `select pid, backend_start from pg_stat_activity where usename = $1 and application_name = $2`,
		rig.role, txobsOwnRead.application)
	if err != nil {
		t.Fatalf("read the observer's backends: %v", err)
	}
	var backends []txobsBackend
	var backend txobsBackend
	if _, err := pgx.ForEachRow(rows, []any{&backend.pid, &backend.start}, func() error { backends = append(backends, backend); return nil }); err != nil {
		t.Fatalf("read the observer's backends: %v", err)
	}
	return backends
}

// txobsShortWindow holds a window of known short transactions to the reader's pass: complete
// coverage, no record of the transaction log at all.
func txobsShortWindow(verdict longtx.Verdict) []string {
	var faults []string
	if !verdict.Pass || len(verdict.Transactions) > 0 || len(verdict.Coverage) > 0 || len(verdict.Gaps) > 0 {
		faults = append(faults, fmt.Sprintf("want a pass with no long transaction, coverage record or gap, got pass %t, %+v, %+v, %+v",
			verdict.Pass, verdict.Transactions, verdict.Coverage, verdict.Gaps))
	}
	for _, line := range verdict.Records {
		if txobsOfLog(line) {
			faults = append(faults, fmt.Sprintf("a record in a window of short work: %+v", line))
		}
	}
	return faults
}

// txobsShortRunsWindow holds a window of runs that end before 5 s, or are held under it, to
// txobsShortWindow where no run has a record of the transaction log. A run with one has the record
// its own check takes from a late look (txobsHeldUnder5s, longtxtest.LateLookFaults), which leaves
// the window short of a pass; the window then holds no gap and no record that no run wrote.
func txobsShortRunsWindow(verdict longtx.Verdict, runs []txobsRun) []string {
	for _, run := range runs {
		if len(txobsLinesOf(verdict.Records, run)) > 0 {
			faults := txobsStray(verdict.Records, runs)
			if len(verdict.Gaps) > 0 {
				faults = append(faults, fmt.Sprintf("gaps %+v in a window of short work", verdict.Gaps))
			}
			return faults
		}
	}
	return txobsShortWindow(verdict)
}

// txobsHeldUnder5s holds lines, the records of run, a fixture held under 5 s, to none where its call
// returned within 5 s of its send, or where the log leaves its way out. The hold is a client sleep
// between round trips or a statement's own, so a call that returned 5 s or more after its send held
// a transaction not known short: a correct watch logs it as one transaction of at least 5 s, with
// its open line and its end line, or, where its reads proved neither side of 5 s, as a late look
// leaves a transaction that ended before 5 s (longtxtest.LateLookFaults).
func txobsHeldUnder5s(run txobsRun, lines []longtx.Line) []string {
	took := run.answered.Sub(run.sent)
	if took < longtx.After || run.way.leftOut() {
		return txobsNone(run, lines)
	}
	if len(longtxtest.LateLookFaults(lines)) == 0 {
		return nil
	}
	if len(lines) != 2 || lines[0].Kind != longtx.OpenLine || lines[1].Kind != longtx.EndLine || lines[0].AgeMs < 5000 ||
		lines[1].LengthMinMs < 5000 || lines[1].End != run.way.ends || lines[1].Seen != longtx.SeenReady || lines[1].Closed {
		return []string{fmt.Sprintf("%s: a fixture held %d ms whose call returned after %s logged %+v, want none, its open line and its end line past 5 s, "+
			"or what a late look leaves of a transaction that ended before 5 s", run.way.name, run.fixture.HoldMS, took, lines)}
	}
	return txobsOneTransaction(run, lines)
}

// txobsIdle holds the idle window to a pass of covered records only, each that covers the window
// alone with no read of Postgres's view, no failure and nothing incomplete: an idle process makes
// no read of its own, so the observer's own reads never ask for more.
func txobsIdle(verdict longtx.Verdict) []string {
	faults := txobsShortWindow(verdict)
	if verdict.Acknowledgements < 2 {
		faults = append(faults, fmt.Sprintf("%d acknowledgements, want at least 2", verdict.Acknowledgements))
	}
	for _, line := range verdict.Records {
		if line.Kind == longtx.CoveredLine && !line.From.Before(verdict.From) && (line.Observations != 0 || line.Failures != 0 || line.Incomplete != 0) {
			faults = append(faults, fmt.Sprintf("an idle acknowledgement %+v, want no read, failure or incomplete candidate", line))
		}
	}
	return faults
}

// txobsReport fails t with each fault of a check that must pass.
func txobsReport(t *testing.T, faults []string) {
	t.Helper()
	for _, fault := range faults {
		t.Error(fault)
	}
}

// txobsControl fails t when a check given input a correct logger or reader never produces still
// passes: the negative control what names.
func txobsControl(t *testing.T, what string, faults []string) {
	t.Helper()
	if len(faults) == 0 {
		t.Errorf("negative control %s: the check passed, want it to fail", what)
		return
	}
	t.Logf("negative control %s fails as it should: %s", what, faults[0])
}

// txobsWithout is text without each line that holds any of drops.
func txobsWithout(text string, drops ...string) string {
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		dropped := false
		for _, drop := range drops {
			if strings.Contains(line, drop) {
				dropped = true
				break
			}
		}
		if !dropped {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// txobsWithoutBetween is text without each record of message written in [from, to].
func txobsWithoutBetween(t *testing.T, text, message string, from, to time.Time) string {
	t.Helper()
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			written, _, _ := strings.Cut(strings.TrimPrefix(line, "time="), " ")
			at, err := time.Parse(time.RFC3339Nano, written)
			if err != nil {
				t.Fatalf("a record's time does not read: %q", line)
			}
			if !at.Before(from) && !at.After(to) {
				continue
			}
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// txobsSpan is one span of the captured export's expectations (expected_spans.py).
type txobsSpan struct {
	From, To time.Time
	Lines    []longtx.Line
	Judged   *struct {
		Pass                         bool
		Transactions, Coverage, Gaps int
		Expected                     []string
	}
}

// txobsCapturedFaults reads each span of the captured export's expectations from file, an export,
// with the actual reader, and answers how its records and verdicts differ from those written for
// it.
func (rig *txobsRig) txobsCapturedFaults(t *testing.T, label, file string) []string {
	t.Helper()
	data, err := os.ReadFile(txobsCapturedSpans)
	if err != nil {
		t.Fatal(err)
	}
	var spans []txobsSpan
	if err := json.Unmarshal(data, &spans); err != nil || len(spans) == 0 {
		t.Fatalf("the captured export's spans: %v", err)
	}
	var faults []string
	for i, span := range spans {
		var expected []string
		if span.Judged != nil {
			expected = span.Judged.Expected
		}
		verdict := rig.read(t, fmt.Sprintf("%s captured span %d", label, i), file, span.From, span.To, false, expected...)
		if !reflect.DeepEqual(verdict.Records, span.Lines) {
			faults = append(faults, fmt.Sprintf("span %s to %s: records %+v, want %+v", span.From, span.To, verdict.Records, span.Lines))
		}
		if judged := span.Judged; judged != nil && (verdict.Pass != judged.Pass || len(verdict.Transactions) != judged.Transactions ||
			len(verdict.Coverage) != judged.Coverage || len(verdict.Gaps) != judged.Gaps) {
			faults = append(faults, fmt.Sprintf("span %s to %s: pass %t, %d long transactions, %d coverage records, %d gaps, want %+v",
				span.From, span.To, verdict.Pass, len(verdict.Transactions), len(verdict.Coverage), len(verdict.Gaps), *judged))
		}
	}
	return faults
}

// txobsFabricatedOpen is a long-transaction record no logger wrote: run's transaction claimed open
// 5.05 s at 5.05 s after it was sent.
func (rig *txobsRig) txobsFabricatedOpen(run txobsRun) string {
	tx, pid, vxid := run.tx(0), run.pid(), ""
	if tx == "" {
		tx, pid, vxid = "1@1#1/1", 1, "1/1"
	} else {
		vxid = run.answer.Transactions[0].VXID
	}
	at := run.sent.Add(5050 * time.Millisecond).UTC()
	return fmt.Sprintf(`time=%s level=WARN msg=%q process=%s tx=%s path=%q pid=%d backend_start= vxid=%s xact_start= earliest_start=%s application="" age_ms=5050`,
		at.Format("2006-01-02T15:04:05.000Z07:00"), longtx.OpenMessage, rig.processID, tx,
		run.way.pathPrefix()+"1", pid, vxid, run.sent.UTC().Format(time.RFC3339Nano))
}

func TestTransactionObserverLive(t *testing.T) {
	rig := newTxobsRig(t)
	ctx := context.Background()

	// ── The process runs, idle, then each window of fixtures in turn ─────────────────────────
	booted := time.Now()
	idleCovered := rig.awaitCovered(t, booted, 3)
	idleFrom, idleTo := idleCovered[0].Time, idleCovered[2].Time

	unauthenticated := rig.process.send(t, http.MethodPost, txobsHookPath, `{"way":"pool-begin","hold_ms":5100}`, nil)
	unknown := rig.process.send(t, http.MethodPost, txobsHookPath, `{"way":"no-such-way","hold_ms":100}`, asUser(dispatchTestLogin))

	// withHold is a run of every way the transaction log covers and of each it leaves out
	// (txobsLeftOut), each held hold and failing where fail is set, and of each of more.
	withHold := func(hold time.Duration, fail bool, more ...txobsWay) []txobsRun {
		var runs []txobsRun
		for _, way := range append(append(append([]txobsWay{}, txobsWays...), txobsLeftOut...), more...) {
			runs = append(runs, txobsAsk(way, hold, fail, 0))
		}
		return runs
	}

	short := rig.runCase(t, "4.9 s commit", withHold(4900*time.Millisecond, false), nil)

	var activity map[string]int
	var heartbeatFrom time.Time
	committed := rig.runCase(t, "6 s commit", withHold(txobsPastThresholdHold, false, txobsSources...), func(sent time.Time) {
		testwait.Span(t, time.Until(sent.Add(3*time.Second)), "the connections are counted 3 s into a 6 s transaction, a moment of the transaction's own time that no state of the run reports")
		activity = map[string]int{}
		rows, err := rig.db.Query(ctx, `select coalesce(application_name, ''), count(*) from pg_stat_activity where datname = current_database() and usename = $1 group by 1`, rig.role)
		if err != nil {
			t.Fatalf("read the process's backends: %v", err)
		}
		var application string
		var count int
		if _, err := pgx.ForEachRow(rows, []any{&application, &count}, func() error { activity[application] = count; return nil }); err != nil {
			t.Fatalf("read the process's backends: %v", err)
		}
	})
	if err := rig.db.QueryRow(ctx, `select clock_timestamp()`).Scan(&heartbeatFrom); err != nil {
		t.Fatal(err)
	}
	var heartbeat string
	testwait.Until(t, "the registry's heartbeat to stamp the row again after the registry fixture", func() (string, bool) {
		var beat time.Time
		var live bool
		err := rig.db.QueryRow(ctx, `select heartbeat_at, heartbeat_at > clock_timestamp() - make_interval(secs => $2) from server_processes where instance::text = $1`,
			rig.instance, processes.LiveWindow.Seconds()).Scan(&beat, &live)
		heartbeat = fmt.Sprintf("heartbeat_at %s live %t (%v), after %s", beat, live, err, heartbeatFrom)
		return heartbeat, err == nil && live && beat.After(heartbeatFrom)
	})
	healthyAfterSources := rig.process.healthy(t)

	rolledBack := rig.runCase(t, "6 s rollback", withHold(txobsPastThresholdHold, true), nil)

	var beforeEnd string
	var beforeEndAt time.Time
	preEnd := rig.runCase(t, "7 s read before its end", withHold(7*time.Second, false), func(sent time.Time) {
		testwait.Span(t, time.Until(sent.Add(6200*time.Millisecond)), "the output is read 6.2 s into a 7 s transaction, before its end, a moment of the transaction's own time that no state of the run reports")
		beforeEnd, beforeEndAt = rig.process.Output.String(), time.Now()
	})

	periodic := rig.runCase(t, "16.2 s periodic", withHold(16200*time.Millisecond, false), nil)
	// The 16.2 s case's middle span, from 9 s after its last send to 14.5 s after its first: after
	// each transaction's first line and before its third. Its check and its control read this one
	// span.
	lastSent := periodic.from
	for _, run := range periodic.runs {
		if run.sent.After(lastSent) {
			lastSent = run.sent
		}
	}
	middleFrom, middleTo := lastSent.Add(9*time.Second), periodic.from.Add(14500*time.Millisecond)

	contract := rig.runCase(t, "observation contract", []txobsRun{
		txobsAsk(txobsUnread, 200*time.Millisecond, false, 5700*time.Millisecond),
		txobsAsk(txobsOneMessage, 5300*time.Millisecond, false, 7500*time.Millisecond),
		txobsAsk(txobsGoesOn, txobsPastThresholdHold, false, 0),
		txobsAsk(txobsReleased, txobsPastThresholdHold, false, 0),
		txobsAsk(txobsClosed, txobsPastThresholdHold, false, 0),
	}, nil)
	// The closed connection of Dedicated may be found at its transaction's next mark.
	closedRun := contract.run(txobsClosed.name)
	testwait.Until(t, "the end line of the Dedicated connection closed with its transaction open", func() (string, bool) {
		for _, line := range rig.lines(t) {
			if line.Kind == longtx.EndLine && line.Tx == closedRun.tx(0) {
				return "", true
			}
		}
		return "no end line of " + closedRun.tx(0), false
	})
	contract.to = time.Now().Add(txobsSettle)
	testwait.Span(t, 2*txobsSettle, txobsSettleWhy)
	shortUnread := rig.runCase(t, "unread response ending at 4.8 s", []txobsRun{txobsAsk(txobsUnread, 4800*time.Millisecond, false, 6500*time.Millisecond)}, nil)
	// The same unread response, with the observer's one connection held by the observer-held
	// fixture from just after the observer's first read of it until past its look before 5 s.
	var heldRun txobsRun
	heldBefore := rig.runCase(t, "unread response ending at 4.8 s, the observer held across its look before 5 s",
		[]txobsRun{txobsAsk(txobsUnread, 4800*time.Millisecond, false, 6500*time.Millisecond)}, func(sent time.Time) {
			rig.awaitObserverRead(t, sent.Add(4*time.Second))
			heldRun = rig.call(txobsAsk(txobsHeldObserver, 100*time.Millisecond, false, 800*time.Millisecond))
		})
	if faults := txobsFixtureFaults(heldRun); len(faults) != 0 {
		t.Fatalf("the observer-held fixture beside the unread response did not complete its controlled work:\n%s", strings.Join(faults, "\n"))
	}
	heldBefore.runs = append(heldBefore.runs, heldRun)
	ownRead := rig.runCase(t, "observer's own read", []txobsRun{txobsAsk(txobsOwnRead, 9*time.Second, false, 0)}, nil)
	late := rig.runCase(t, "late observation", []txobsRun{txobsAsk(txobsHeldObserver, 5300*time.Millisecond, false, 5800*time.Millisecond)}, nil)
	failed := rig.runCase(t, "failed observation", []txobsRun{txobsAsk(txobsHeldObserver, 7*time.Second, false, 7500*time.Millisecond)}, nil)
	// The observer's own backend ended by the server while the observer-own-read fixture holds a
	// transaction open on it: the test waits for that transaction's own-read record and ends the
	// backend the record names, and the fixture's commit then fails on the closed connection. A
	// replacement connection reads the old backend gone, and the acknowledgements after the window
	// are the recovery's span.
	ended := txobsAsk(txobsOwnRead, 7*time.Second, false, 0)
	ended.terminated = true
	var endedPID int
	endedOwn := rig.runCase(t, "the observer's own backend ended", []txobsRun{ended}, func(sent time.Time) {
		endedPID = rig.awaitOwnRead(t, sent)
		var signalled bool
		if err := rig.db.QueryRow(ctx, `select pg_terminate_backend($1)`, endedPID).Scan(&signalled); err != nil || !signalled {
			t.Fatalf("end the observer's backend %d: %t, %v", endedPID, signalled, err)
		}
	})
	recovery := rig.awaitCovered(t, endedOwn.to, 3)
	recoveryFrom, recoveryTo := recovery[0].Time, recovery[2].Time
	observers := rig.observerBackends(t)

	// The last window's records are covered once covered records follow it, as the recovery's are;
	// then the process is killed, as a node lost or an out-of-memory kill ends it, with no stop
	// record.
	if err := rig.process.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the process: %v", err)
	}
	killed := time.Now()
	rig.process.WaitExit(t, "SIGKILL")
	final := rig.writeLog(t, "dispatch", rig.process.Output.String())

	// ── What each window's reading must be ──────────────────────────────────────────────────
	t.Run("the process runs as a login with no statistics grant", func(t *testing.T) {
		var superuser, stats bool
		if err := rig.db.QueryRow(ctx, `select rolsuper, pg_has_role($1, 'pg_read_all_stats', 'member') from pg_roles where rolname = $1`, rig.role).Scan(&superuser, &stats); err != nil {
			t.Fatal(err)
		}
		if superuser || stats {
			t.Errorf("login %s: superuser %t, pg_read_all_stats %t, want neither", rig.role, superuser, stats)
		}
		if activity[""] == 0 {
			t.Errorf("no backend of the process logged in as %s: %v", rig.role, activity)
		}
	})

	t.Run("the hook refuses a caller with no credential and a way it does not know", func(t *testing.T) {
		if unauthenticated.status != http.StatusUnauthorized && unauthenticated.status != http.StatusForbidden {
			t.Errorf("no credential: %s, want 401 or 403", unauthenticated)
		}
		if unknown.status != http.StatusBadRequest {
			t.Errorf("an unknown way: %s, want 400", unknown)
		}
	})

	t.Run("the observer's connection is counted in the process's connection budget", func(t *testing.T) {
		total := 0
		for _, count := range activity {
			total += count
		}
		if activity["dispatch-transaction-observer"] != 1 || activity["dispatch-health"] > 1 || total > store.ConnectionsPerTestProcess {
			t.Errorf("the process's backends with every fixture of the 6 s case open: %v, %d in all; want the observer's one, at most one health probe's, and at most store.ConnectionsPerTestProcess=%d",
				activity, total, store.ConnectionsPerTestProcess)
		}
		t.Logf("the process's backends by application_name at the 6 s case's peak: %v", activity)
	})

	t.Run("an idle process has full coverage, no record and makes no read", func(t *testing.T) {
		txobsReport(t, txobsIdle(rig.judge(t, "idle", final, idleFrom, idleTo)))
	})

	t.Run("4.9 s commit logs nothing on every way, and the window passes", func(t *testing.T) {
		verdict := rig.judge(t, "4.9 s", final, short.from, short.to)
		txobsReport(t, txobsShortRunsWindow(verdict, short.runs))
		for _, run := range short.runs {
			txobsReport(t, txobsHeldUnder5s(run, txobsLinesOf(verdict.Records, run)))
		}
	})

	t.Run("6 s commit logs its line and its end on every way and every source", func(t *testing.T) {
		verdict := rig.judge(t, "6 s commit", final, committed.from, committed.to)
		txobsReport(t, txobsStray(verdict.Records, committed.runs))
		for _, run := range committed.runs {
			lines := txobsLinesOf(verdict.Records, run)
			if run.way.leftOut() {
				txobsReport(t, txobsNone(run, lines))
				continue
			}
			if run.answer.Error != "" {
				t.Errorf("%s: %s", run.way.name, run.answer.Error)
			}
			txobsReport(t, txobsLong(run, lines, txobsPastThresholdHold, run.way.ends))
		}
		if verdict.Pass {
			t.Error("the window of long transactions passed")
		}
	})

	t.Run("the registry's heartbeat and the health probe resume after their fixtures", func(t *testing.T) {
		t.Log(heartbeat)
		if healthyAfterSources != nil {
			t.Errorf("/healthz after the source fixtures: %v", healthyAfterSources)
		}
	})

	t.Run("6 s rollback logs its line and its end=rollback on every way", func(t *testing.T) {
		verdict := rig.judge(t, "6 s rollback", final, rolledBack.from, rolledBack.to)
		txobsReport(t, txobsStray(verdict.Records, rolledBack.runs))
		for _, run := range rolledBack.runs {
			lines := txobsLinesOf(verdict.Records, run)
			if run.way.leftOut() {
				txobsReport(t, txobsNone(run, lines))
				continue
			}
			txobsReport(t, txobsLong(run, lines, txobsPastThresholdHold, longtx.Rollback))
		}
	})

	t.Run("6.2 s into a 7 s transaction its line is in the log before it ends", func(t *testing.T) {
		snapshot := rig.writeLocal(t, "dispatch-at-6.2s", beforeEnd)
		before := rig.read(t, "7 s before its end", snapshot, preEnd.from, beforeEndAt, true, txobsSource)
		verdict := rig.judge(t, "7 s", final, preEnd.from, preEnd.to)
		txobsReport(t, txobsStray(verdict.Records, preEnd.runs))
		for _, run := range preEnd.runs {
			if run.way.leftOut() {
				txobsReport(t, txobsNone(run, txobsLinesOf(verdict.Records, run)))
				continue
			}
			txobsReport(t, txobsOpenBeforeEnd(run, txobsLinesOf(before.Records, run)))
			txobsReport(t, txobsLong(run, txobsLinesOf(verdict.Records, run), 7*time.Second, run.way.ends))
		}
		for _, run := range preEnd.runs {
			if tx := run.tx(0); tx != "" && !run.way.leftOut() && !txobsHoldsTx(before.Transactions, tx, false) {
				t.Errorf("%s: the reading before its end holds no long transaction %s with no end record: %+v", run.way.name, tx, before.Transactions)
			}
		}
	})

	t.Run("16.2 s logs a line each 5 s under one id, and the middle span holds the 10 s line alone", func(t *testing.T) {
		verdict := rig.judge(t, "16.2 s", final, periodic.from, periodic.to)
		txobsReport(t, txobsStray(verdict.Records, periodic.runs))
		middle := rig.judge(t, "16.2 s middle", final, middleFrom, middleTo)
		for _, run := range periodic.runs {
			if run.way.leftOut() {
				txobsReport(t, txobsNone(run, txobsLinesOf(verdict.Records, run)))
				continue
			}
			txobsReport(t, txobsPeriodic(run, txobsLinesOf(verdict.Records, run), 16200*time.Millisecond))
			txobsReport(t, txobsMiddle(run, txobsLinesOf(middle.Records, run)))
		}
	})

	t.Run("unread response, one message, commit and go on, and closed connections", func(t *testing.T) {
		verdict := rig.judge(t, "observation contract", final, contract.from, contract.to)
		txobsReport(t, txobsStray(verdict.Records, contract.runs))
		txobsReport(t, txobsNone(contract.run(txobsUnread.name), txobsLinesOf(verdict.Records, contract.run(txobsUnread.name))))
		message := contract.run(txobsOneMessage.name)
		txobsReport(t, txobsOneMessageFaults(message, txobsLinesOf(verdict.Records, message)))
		goesOn := contract.run(txobsGoesOn.name)
		txobsReport(t, txobsGoesOnFaults(goesOn, txobsLinesOf(verdict.Records, goesOn), txobsPastThresholdHold))
		for _, name := range []string{txobsReleased.name, txobsClosed.name} {
			run := contract.run(name)
			txobsReport(t, txobsClosedEnd(run, txobsLinesOf(verdict.Records, run), txobsPastThresholdHold))
		}
	})

	t.Run("an unread response ending at 4.8 s is found gone by the look before 5 s and logs nothing", func(t *testing.T) {
		verdict := rig.judge(t, "unread 4.8 s", final, shortUnread.from, shortUnread.to)
		run := shortUnread.runs[0]
		txobsReport(t, txobsShortRunsWindow(verdict, shortUnread.runs))
		txobsReport(t, longtxtest.LateLookFaults(txobsLinesOf(verdict.Records, run)))
	})

	t.Run("with the observer held across its look before 5 s, the same end is settled short by its backend's state_change", func(t *testing.T) {
		verdict := rig.judge(t, "held before 5 s", final, heldBefore.from, heldBefore.to)
		run := heldBefore.run(txobsUnread.name)
		txobsReport(t, txobsStray(verdict.Records, heldBefore.runs))
		txobsReport(t, txobsNone(run, txobsLinesOf(verdict.Records, run)))
		txobsReport(t, txobsSettledShort(run, verdict.Records, run.tx(0)))
		txobsReport(t, txobsNone(heldRun, txobsLinesOf(verdict.Records, heldRun)))
		txobsReport(t, txobsShortWindow(verdict))
		dropped := rig.writeLocal(t, "control-no-short", txobsWithout(final.text, `msg="`+longtx.ShortMessage+`"`))
		without := rig.read(t, "control held before 5 s without its short record", dropped, heldBefore.from, heldBefore.to, true, txobsSource)
		txobsControl(t, "the settled check over the window without its short record", txobsSettledShort(run, without.Records, run.tx(0)))
	})

	t.Run("the observer's reads are bounded at the server and it never reads its own backend", func(t *testing.T) {
		run := ownRead.runs[0]
		if run.answer.ProbeCode != "57014" || run.answer.Error != "" {
			t.Errorf("a statement held past the observer's statement_timeout: SQLSTATE %q, error %q; want 57014", run.answer.ProbeCode, run.answer.Error)
		}
		verdict := rig.judge(t, "own read", final, ownRead.from, ownRead.to)
		txobsReport(t, txobsStray(verdict.Records, ownRead.runs))
		lines := txobsLinesOf(verdict.Records, run)
		if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonOwnRead || lines[0].Application != txobsOwnRead.application {
			t.Errorf("an observer transaction held idle 9 s: want one own-read record on its own connection, got %+v", lines)
		}
		// Each acknowledgement written while the hook held the observer's one connection counts the
		// reads made meanwhile: none, since the observer never asks to read its own backend.
		held := 0
		for _, line := range verdict.Records {
			if line.Kind != longtx.CoveredLine || line.From.Before(run.sent) || line.Time.After(run.answered) {
				continue
			}
			held++
			if line.Observations != 0 {
				t.Errorf("acknowledgement %+v counts reads made while the observer's connection was held, want none", line)
			}
		}
		if held == 0 {
			t.Errorf("no acknowledgement fell wholly inside the held transaction from %s to %s", run.sent, run.answered)
		}
	})

	t.Run("a late observation and a failed one are coverage records, never a pass", func(t *testing.T) {
		lateVerdict := rig.judge(t, "late", final, late.from, late.to)
		txobsReport(t, txobsStray(lateVerdict.Records, late.runs))
		txobsReport(t, txobsLate(late.runs[0], txobsLinesOf(lateVerdict.Records, late.runs[0]), 5300*time.Millisecond))
		failedVerdict := rig.judge(t, "failed", final, failed.from, failed.to)
		txobsReport(t, txobsStray(failedVerdict.Records, failed.runs))
		txobsReport(t, txobsFailed(failed.runs[0], txobsLinesOf(failedVerdict.Records, failed.runs[0]), 7*time.Second))
		if lateVerdict.Pass || failedVerdict.Pass || len(lateVerdict.Transactions) > 0 || len(failedVerdict.Transactions) > 0 {
			t.Errorf("late: pass %t, %+v; failed: pass %t, %+v; want neither to pass or to hold a long transaction",
				lateVerdict.Pass, lateVerdict.Transactions, failedVerdict.Pass, failedVerdict.Transactions)
		}
	})

	t.Run("the observer's own backend ended by the server is coverage until a replacement reads it gone, and the span after passes", func(t *testing.T) {
		run := endedOwn.runs[0]
		if run.answer.ProbeCode != "57014" || len(run.answer.Transactions) != 1 || run.pid() != endedPID {
			t.Fatalf("the ended fixture: probe %q, identities %+v; want the probe ended by the server and its one transaction on the backend %d the test ended",
				run.answer.ProbeCode, run.answer.Transactions, endedPID)
		}
		outage := rig.judge(t, "own backend ended", final, endedOwn.from, endedOwn.to)
		txobsReport(t, txobsStray(outage.Records, endedOwn.runs))
		txobsReport(t, txobsEndedOwn(run, txobsLinesOf(outage.Records, run), 7*time.Second))
		if outage.Pass || len(outage.Transactions) > 0 {
			t.Errorf("the window of the ended backend: pass %t, %+v; want no pass and no long transaction", outage.Pass, outage.Transactions)
		}
		txobsReport(t, txobsRecovered(rig.judge(t, "after the own backend ended", final, recoveryFrom, recoveryTo)))
		identity := run.answer.Transactions[0]
		if len(observers) != 1 || observers[0].pid == identity.PID && observers[0].start.Equal(identity.BackendStart) {
			t.Errorf("the observer's backends after the recovery: %+v; want one, another than the ended backend %d started %s", observers, identity.PID, identity.BackendStart)
		}
	})

	t.Run("a killed process is an interrupted gap", func(t *testing.T) {
		verdict := rig.read(t, "killed", final.local, killed.Add(-time.Second), killed.Add(5*time.Second), true, txobsSource)
		interrupted := false
		for _, gap := range verdict.Gaps {
			interrupted = interrupted || gap.Reason == longtx.GapInterrupted && gap.Process == rig.processID
		}
		if verdict.Pass || !interrupted {
			t.Errorf("the span of the kill: pass %t, gaps %+v; want an interrupted gap of process %s", verdict.Pass, verdict.Gaps, rig.processID)
		}
		for _, line := range rig.lines(t) {
			if line.Kind == longtx.StoppedLine {
				t.Errorf("a killed process wrote a stop record: %+v", line)
			}
		}
	})

	t.Run("the reader reads the captured Cloud Logging fixture's exact spans", func(t *testing.T) {
		txobsReport(t, rig.txobsCapturedFaults(t, "captured export", txobsCapturedExport))
	})

	// ── Negative controls: each changes one input and its check must fail ──────────────────
	t.Run("control: logging removed from one opening path fails the long case", func(t *testing.T) {
		run := committed.run("pool-begin")
		positive := rig.judge(t, "control watched positive", final, committed.from, committed.to)
		txobsReport(t, txobsLong(run, txobsLinesOf(positive.Records, run), txobsPastThresholdHold, longtx.Commit))
		withoutPath := rig.writeLog(t, "control-watched-path-removed", txobsWithout(final.text, run.way.pathPrefix()))
		verdict := rig.judge(t, "control watched path removed", withoutPath, committed.from, committed.to)
		txobsControl(t, "watched pool-begin path removed", txobsLong(run, txobsLinesOf(verdict.Records, run), txobsPastThresholdHold, longtx.Commit))
	})

	t.Run("control: suppressing the pre-end and repeated records fails the 6 s and middle cases", func(t *testing.T) {
		suppressed := rig.writeLocal(t, "control-no-pre-end", txobsWithout(beforeEnd, `msg="`+longtx.OpenMessage+`"`))
		before := rig.read(t, "control pre-end", suppressed, preEnd.from, beforeEndAt, true, txobsSource)
		for _, run := range preEnd.runs {
			if !run.way.leftOut() {
				txobsControl(t, "pre-end "+run.way.name, txobsOpenBeforeEnd(run, txobsLinesOf(before.Records, run)))
			}
		}
		repeated := rig.writeLocal(t, "control-no-repeat", txobsWithoutBetween(t, final.text, longtx.OpenMessage, middleFrom, middleTo))
		middle := rig.read(t, "control repeated", repeated, middleFrom, middleTo, true, txobsSource)
		for _, run := range periodic.runs {
			if !run.way.leftOut() {
				txobsControl(t, "repeated "+run.way.name, txobsMiddle(run, txobsLinesOf(middle.Records, run)))
			}
		}
	})

	t.Run("control: a short transaction logged as long fails the 4.9 s case", func(t *testing.T) {
		fabricated := final.text
		for _, run := range short.runs {
			fabricated += "\n" + rig.txobsFabricatedOpen(run)
		}
		log := rig.writeLocal(t, "control-short-as-long", fabricated+"\n")
		verdict := rig.read(t, "control short as long", log, short.from, short.to, true, txobsSource)
		faults := txobsShortRunsWindow(verdict, short.runs)
		for _, run := range short.runs {
			faults = append(faults, txobsHeldUnder5s(run, txobsLinesOf(verdict.Records, run))...)
		}
		txobsControl(t, "short as long", faults)
	})

	t.Run("control: removed coverage records fail the idle window", func(t *testing.T) {
		log := rig.writeLocal(t, "control-no-coverage", txobsWithoutBetween(t, final.text, longtx.CoveredMessage, idleFrom.Add(time.Millisecond), idleTo))
		txobsControl(t, "no coverage", txobsIdle(rig.read(t, "control no coverage", log, idleFrom, idleTo, true, txobsSource)))
	})

	t.Run("control: a dropped failure, late or own-read record still fails the reader", func(t *testing.T) {
		dropped := rig.writeLocal(t, "control-no-failure-record", txobsWithout(final.text, `msg="`+longtx.CoverageMessage+`"`))
		for _, row := range []struct {
			name   string
			window txobsCase
			// check is the window's own check, which its subtest above holds the whole log to.
			check func(run txobsRun, lines []longtx.Line) []string
		}{
			{"failed", failed, func(run txobsRun, lines []longtx.Line) []string { return txobsFailed(run, lines, 7*time.Second) }},
			{"late", late, func(run txobsRun, lines []longtx.Line) []string { return txobsLate(run, lines, 5300*time.Millisecond) }},
			{"own backend ended", endedOwn, func(run txobsRun, lines []longtx.Line) []string { return txobsEndedOwn(run, lines, 7*time.Second) }},
		} {
			verdict := rig.read(t, "control dropped "+row.name, dropped, row.window.from, row.window.to, true, txobsSource)
			missing := false
			for _, gap := range verdict.Gaps {
				missing = missing || gap.Reason == longtx.GapFailureRecord
			}
			if verdict.Pass || !missing {
				t.Errorf("%s with its coverage record dropped: pass %t, gaps %+v; want a missing failure record", row.name, verdict.Pass, verdict.Gaps)
			}
			run := row.window.runs[0]
			txobsControl(t, "dropped "+row.name, row.check(run, txobsLinesOf(verdict.Records, run)))
		}
	})

	t.Run("control: a later acknowledgement counting the ended backend incomplete fails the recovery", func(t *testing.T) {
		log := rig.writeLocal(t, "control-recovery-incomplete", txobsIncompleteAt(t, final.text, recovery[1].Time))
		txobsControl(t, "recovery incomplete", txobsRecovered(rig.read(t, "control recovery incomplete", log, recoveryFrom, recoveryTo, true, txobsSource)))
	})

	t.Run("control: merging the two transactions' identities fails their cases", func(t *testing.T) {
		message, goesOn := contract.run(txobsOneMessage.name), contract.run(txobsGoesOn.name)
		merged := final.text
		for _, run := range []txobsRun{message, goesOn} {
			if run.tx(0) != "" && run.tx(1) != "" {
				merged = strings.ReplaceAll(merged, "tx="+run.tx(1), "tx="+run.tx(0))
			}
		}
		log := rig.writeLocal(t, "control-merged", merged)
		verdict := rig.read(t, "control merged", log, contract.from, contract.to, true, txobsSource)
		txobsControl(t, "merged one message", txobsOneMessageFaults(message, txobsLinesOf(verdict.Records, message)))
		txobsControl(t, "merged commit and go on", txobsGoesOnFaults(goesOn, txobsLinesOf(verdict.Records, goesOn), txobsPastThresholdHold))
	})

	t.Run("control: a long transaction with no end record stays open in every later span", func(t *testing.T) {
		latest := preEnd.from
		for _, run := range preEnd.runs {
			if run.answered.After(latest) {
				latest = run.answered
			}
		}
		from, to := latest.Add(300*time.Millisecond), preEnd.to
		ended := rig.read(t, "after the 7 s ends", final.local, from, to, true, txobsSource)
		log := rig.writeLocal(t, "control-no-end", txobsWithoutBetween(t, final.text, longtx.EndMessage, preEnd.from, preEnd.to))
		open := rig.read(t, "control no end", log, from, to, true, txobsSource)
		for _, run := range preEnd.runs {
			tx := run.tx(0)
			if tx == "" || run.way.leftOut() {
				continue
			}
			if txobsHoldsTx(ended.Transactions, tx, true) || txobsHoldsTx(ended.Transactions, tx, false) {
				t.Errorf("%s: its transaction %s ended before the span and is still read open in it", run.way.name, tx)
			}
			if !txobsHoldsTx(open.Transactions, tx, false) || open.Pass {
				t.Errorf("%s: with its end record gone, the span after it reads pass %t, %+v; want %s still open with no end record", run.way.name, open.Pass, open.Transactions, tx)
			}
		}
	})

	t.Run("control: a long-transaction record dropped from the captured export fails its exact spans", func(t *testing.T) {
		entries := txobsCapturedEntries(t)
		first := slices.IndexFunc(entries, func(entry map[string]any) bool {
			text, _ := entry["textPayload"].(string)
			return strings.Contains(text, `msg="`+longtx.OpenMessage+`"`)
		})
		if first < 0 {
			t.Fatal("the captured export holds no long-transaction record")
		}
		export, err := json.MarshalIndent(slices.Delete(entries, first, first+1), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		dropped := filepath.Join(rig.evidence, "control-captured-no-first-open.export.json")
		if err := os.WriteFile(dropped, export, 0o644); err != nil {
			t.Fatal(err)
		}
		txobsControl(t, "captured export without its first long-transaction record", rig.txobsCapturedFaults(t, "control captured no first open", dropped))
	})

	t.Run("control: fixture checks reject early errors and missing work", func(t *testing.T) {
		for _, run := range short.runs {
			txobsReport(t, txobsFixtureFaults(run))
			run.answer.Error = "the first fixture statement failed"
			txobsControl(t, "early error "+run.way.name, txobsFixtureFaults(run))
		}
		missing := committed.run("pool-begin")
		missing.answer.Transactions = nil
		txobsControl(t, "missing identity", txobsFixtureFaults(missing))
		early := committed.run("pool-begin")
		early.answered = early.sent.Add(time.Millisecond)
		txobsControl(t, "early return", txobsFixtureFaults(early))
		wrongFailure := rolledBack.run("query")
		wrongFailure.answer.Error = "connection refused before the fixture's statement"
		txobsControl(t, "wrong deliberate error", txobsFixtureFaults(wrongFailure))
	})

	lateLookShort := func(_ txobsRun, lines []longtx.Line) []string { return longtxtest.LateLookFaults(lines) }
	rig.writeClassifications(t, []txobsClassificationWindow{
		{short, "short", nil, txobsHeldUnder5s},
		{committed, "long", nil, nil},
		{rolledBack, "long", nil, nil},
		{preEnd, "long", nil, nil},
		{periodic, "long", nil, nil},
		{contract, "long", map[string][]string{
			txobsUnread.name:     {"short"},
			txobsOneMessage.name: {"coverage", "long"},
			txobsGoesOn.name:     {"long", "long"},
		}, nil},
		{shortUnread, "short", nil, lateLookShort},
		{heldBefore, "short", nil, nil},
		{ownRead, "coverage", nil, nil},
		{late, "coverage", nil, nil},
		{failed, "coverage", nil, nil},
		{endedOwn, "coverage", nil, nil},
	}, final)
}

// txobsHoldsTx is whether transactions holds tx, with an end record where ended is set and
// without one where it is not.
func txobsHoldsTx(transactions []longtx.Transaction, tx string, ended bool) bool {
	for _, transaction := range transactions {
		if transaction.Tx == tx && transaction.Ended == ended {
			return true
		}
	}
	return false
}

// txobsClassificationWindow states the classes asserted by a window's checks, in transaction
// order where a way runs more than one. A way the log leaves out is always exempt, never short.
// lateLook, where set, is the window's own check of a run's records that a late look leaves in
// place of none (txobsHeldUnder5s, longtxtest.LateLookFaults): a run it passes may read long or
// coverage where its window's class is short.
type txobsClassificationWindow struct {
	window       txobsCase
	defaultClass string
	byWay        map[string][]string
	lateLook     func(run txobsRun, lines []longtx.Line) []string
}

// writeClassifications records and checks one classification per identity from the actual
// reader's verdict. The fixture's own identity read associates short transactions and coverage
// records without a tx field; it never manufactures a reader transaction. Short implicit ways
// which return no identity get an explicitly unnamed entry, not a fabricated transaction id.
func (rig *txobsRig) writeClassifications(t *testing.T, windows []txobsClassificationWindow, log txobsLog) {
	t.Helper()
	type classified struct {
		Window, Way, Tx, IdentityEvidence string
		Expected, Classification          string
		FixtureHoldMS                     int64
		ReaderTransaction                 *longtx.Transaction
		Records                           []longtx.Line
		LateLook                          bool
	}
	var all []classified
	for _, expectation := range windows {
		window := expectation.window
		verdict := rig.read(t, "classifications "+window.name, log.local, window.from, window.to, true, txobsSource)
		for _, run := range window.runs {
			expected := []string{expectation.defaultClass}
			if override, ok := expectation.byWay[run.way.name]; ok {
				expected = override
			}
			if run.way.leftOut() {
				expected = []string{"exempt"}
			}
			var ids []string
			sources := map[string]string{}
			addID := func(tx, source string) {
				if tx != "" && sources[tx] == "" {
					ids = append(ids, tx)
					sources[tx] = source
				}
			}
			// The concurrent index build's fixture reads its backend's identity in a statement of its
			// own on the build's connection just before the build (fixtureBuildIndexConcurrently),
			// since Postgres opens the build's transactions inside its one statement.
			identitySource := "fixture read inside the transaction"
			if run.way.name == "concurrent-index-build" {
				identitySource = "fixture read on the build's connection just before the build"
			}
			for _, identity := range run.answer.Transactions {
				addID(identity.Tx, identitySource)
			}
			lines := txobsLinesOf(verdict.Records, run)
			seen := map[longtx.Line]bool{}
			for _, line := range lines {
				seen[line] = true
			}
			for _, line := range txobsLinesOf(verdict.Coverage, run) {
				if !seen[line] {
					lines = append(lines, line)
					seen[line] = true
				}
			}
			for _, line := range lines {
				addID(line.Tx, "actual reader record")
			}
			prefix := run.way.pathPrefix()
			for _, transaction := range verdict.Transactions {
				if strings.HasPrefix(transaction.Path, prefix) && (run.pid() == 0 || transaction.PID == run.pid()) {
					addID(transaction.Tx, "actual reader transaction")
				}
			}
			if len(ids) == 0 {
				ids = []string{""}
			}
			if len(ids) != len(expected) {
				t.Errorf("%s/%s: %d transaction identities, want %d classifications %v", window.name, run.way.name, len(ids), len(expected), expected)
			}
			for i, tx := range ids {
				entry := classified{Window: window.name, Way: run.way.name, Tx: tx,
					IdentityEvidence: sources[tx], FixtureHoldMS: run.fixture.HoldMS, Expected: "no extra transaction"}
				if tx == "" {
					entry.IdentityEvidence = "no database identity returned or recorded; completed fixture only"
				}
				if i < len(expected) {
					entry.Expected = expected[i]
				}
				// The second transaction of one message uses KeepMS, not HoldMS.
				if run.way == txobsOneMessage && i == 1 {
					entry.FixtureHoldMS = run.fixture.KeepMS
				}
				for _, transaction := range verdict.Transactions {
					if transaction.Tx == tx && transaction.Source == txobsSource && transaction.Process == rig.processID {
						value := transaction
						entry.ReaderTransaction = &value
						entry.IdentityEvidence = "actual reader transaction"
					}
				}
				coverage := false
				for _, line := range lines {
					if line.Tx == tx || line.Tx == "" && len(ids) == 1 {
						entry.Records = append(entry.Records, line)
						coverage = coverage || line.Kind == longtx.CoverageLine
					}
				}
				switch {
				case entry.ReaderTransaction != nil && coverage:
					entry.Classification = "long+coverage"
				case entry.ReaderTransaction != nil:
					entry.Classification = "long"
				case coverage:
					entry.Classification = "coverage"
				case run.way.leftOut() && len(entry.Records) == 0:
					entry.Classification = "exempt"
				case run.fixture.HoldMS < 5000 && len(entry.Records) == 0 && len(txobsFixtureFaults(run)) == 0:
					entry.Classification = "short"
				default:
					entry.Classification = "unclassified"
				}
				entry.LateLook = entry.Expected == "short" && expectation.lateLook != nil &&
					(entry.Classification == "long" || entry.Classification == "coverage") &&
					len(expectation.lateLook(run, txobsLinesOf(verdict.Records, run))) == 0
				if entry.Classification != entry.Expected && !entry.LateLook {
					t.Errorf("%s/%s tx=%q: classification %s, want %s; reader transaction %+v, records %+v",
						window.name, run.way.name, tx, entry.Classification, entry.Expected, entry.ReaderTransaction, entry.Records)
				}
				all = append(all, entry)
			}
		}
	}
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rig.evidence, "classifications.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}
