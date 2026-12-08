//go:build memory

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The real-process harness the memory tests (memory_test.go) drive Dispatch through: a test
// binary that runs main as a Dispatch server on the shared test database (memoryTestServeEnv), the
// server's resident memory read from /proc, and requests over HTTP and the document websocket.
// These tests build only under the `memory` tag, which the dispatch-memory CI job sets. The
// unit run leaves them out: that run once reached go test's default deadline with them included.
//
// Parallel rows that start servers open databases of their own (newMemoryHarness, memorySnapshot).
// Each server reading is that process's resident peak above its own idle (peakAboveIdle) or
// the heap its own collector found live (tryLiveHeapAboveIdle). Other processes do not move
// those readings while the machine has memory to spare. A memoryWindowGroup lets independent
// readings in a row run together, each on a clone of the state it reads.
//
// TestBlockPathsOfTheHeaviestTablesStayWithinTheMemoryBound and
// TestTableRowsOfSpannedTablesShareOneSpanBudget run alone because they measure this test
// process's allocations. TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound runs after them
// and before the parallel tests resume, so its parallel rows build the stored copies first.
// The agent's load checks in agent_load_test.go (TestTheServerHeapUnderEightDeepRuns and
// TestTheAgentLeavesTheServerItsCPU) run alone too: they hold one server's heap and CPU to bounds
// other servers' load would move.
// At most testlimits.MaxProcessesAtOnce servers run at once (dispatchSlots), the count the lane's
// Postgres is sized for. A row opens every template another test can build before reserving its
// most servers at once, and reserves before a start that runs beside another of its own. A
// snapshot built before the reservation runs as the row's first process and gives its slot back
// before the reservation.

const memoryTestToken = "memory-test-token"
const memoryTestSigningKey = "memory-test-signing-key"

// memoryHarness is the database and the issue the memory tests' servers share.
type memoryHarness struct {
	database *store.Store
	issue    string
	// env is added to every server's environment.
	env []string
	// prepareWindow runs after readiness. Its cleanup runs after the window's server ends.
	prepareWindow func(*memoryServer) (func() error, error)
}

// newMemoryHarness clones the seeded database without starting a server.
func newMemoryHarness(t *testing.T) *memoryHarness {
	t.Helper()
	requireMemoryLinux(t)
	return harnessOn(storetest.OpenBuilt(t, seededMemory), true)
}

func harnessOn(database *store.Store, seeded bool) *memoryHarness {
	h := &memoryHarness{database: database}
	if seeded {
		h.issue = seededMemoryIssue
	}
	return h
}

// requireMemoryLinux keeps the process memory tests on hosts with Linux's /proc.
func requireMemoryLinux(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the memory tests read a server's resident memory from /proc")
	}
}

// waitForSettlement waits until the document a stored upload wrote has settled.
func (h *memoryHarness) waitForSettlement(t *testing.T, upload uploadResult) {
	t.Helper()
	if upload.status == http.StatusCreated {
		h.waitForSettled(t, upload.artifactID)
	}
}

// waitForSettled waits, through the shared wait, until a document has settled every write it has
// had: the settlement that has read every update deletes the document's doc_settlements_pending
// row as it commits. Its reading is when that row was marked, while it is there.
func (h *memoryHarness) waitForSettled(t *testing.T, artifactID string) {
	t.Helper()
	if err := h.tryWaitForSettled(testwait.Context(t), t.Name(), artifactID); err != nil {
		t.Fatal(err)
	}
}

func (h *memoryHarness) tryWaitForSettled(ctx context.Context, testName, artifactID string) error {
	return waitForMemory(ctx, testName, fmt.Sprintf("document %s to settle every write it has had (its doc_settlements_pending row gone)", artifactID), func() (string, bool, error) {
		var markedAt *time.Time
		if err := h.database.Pool.QueryRow(ctx,
			`select max(marked_at) from doc_settlements_pending where artifact_id = $1`, artifactID,
		).Scan(&markedAt); err != nil {
			return "", false, fmt.Errorf("read the document's pending settlement: %w", err)
		}
		if markedAt != nil {
			return "its settlement pending since " + markedAt.Format(time.RFC3339Nano), false, nil
		}
		return "no settlement pending", true, nil
	})
}

// memoryTestCollectEnv makes a memory test's server collect its heap each time it is sent SIGUSR1
// and then report that collection on its standard error (collectOnSignal).
const memoryTestCollectEnv = "DISPATCH_MEMORY_TEST_COLLECT_ON_SIGNAL"

// collectedLine is the line a server running with memoryTestCollectEnv writes once the collection
// a SIGUSR1 asked for has run: its number and the heap it found live, in bytes.
var collectedLine = regexp.MustCompile(`memory test: collection (\d+) found (\d+) bytes live\n`)

// memoryServer is a Dispatch server: this test binary running main.
type memoryServer struct {
	command *exec.Cmd
	base    string
	// output and exited are the process's (cmdtest.Process): its combined output, and closed
	// once it has exited and released its connections.
	output        *cmdtest.LockedBuffer
	exited        <-chan struct{}
	waitCtx       context.Context
	idle          int64
	idlePID       int
	idleAt        time.Time
	prepareWindow func() error
	// database is the harness's own handle on the database this server serves, which a measured
	// window takes the block-index lease on (holdBlockIndexLease).
	database *store.Store
	writer   bool

	// The lifecycle lines describe this process from launch to its last signal.
	pid       int
	testName  string
	dbName    string
	gogc      string
	godebug   string
	startedAt time.Time
	startCPU  hostCPUTicks

	endMu   sync.Mutex // Protects readyAt and serializes worker and cleanup shutdown.
	readyAt time.Time
}

func init() {
	if os.Getenv(memoryTestServeEnv) == "1" && os.Getenv(memoryTestCollectEnv) == "1" {
		collectOnSignal()
	}
}

// collectOnSignal collects the heap and gives its free memory back to the system
// (debug.FreeOSMemory) each time the process is sent SIGUSR1, and then writes the number of the
// last collection the runtime completed and the heap it found live (collectedLine), read again
// until no collection completed between two reads of the number, so the heap is that collection's.
// It is installed before main runs, so the server never meets a SIGUSR1 it would die of.
func collectOnSignal() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	go func() {
		samples := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}, {Name: "/gc/heap/live:bytes"}}
		for range signals {
			debug.FreeOSMemory()
			for {
				metrics.Read(samples)
				number, live := samples[0].Value.Uint64(), samples[1].Value.Uint64()
				metrics.Read(samples[:1])
				if samples[0].Value.Uint64() == number {
					fmt.Fprintf(os.Stderr, "memory test: collection %d found %d bytes live\n", number, live)
					break
				}
			}
		}
	}()
}

// start launches a server and waits for its idle reading on the test goroutine.
func (h *memoryHarness) start(t *testing.T) *memoryServer {
	t.Helper()
	server := h.launch(t)
	if err := server.awaitReady(t, nil); err != nil {
		t.Fatal(err)
	}
	return server
}

// startWriter starts a server as start does, but at Go's default GOGC, stated as GOGC=100 so its
// start line logs gogc=100, for a writer that only brings a template to its state and opens no
// measured window. A measured window refuses such a server (refuseWriter).
func (h *memoryHarness) startWriter(t *testing.T) *memoryServer {
	t.Helper()
	server := h.launch(t, "GOGC=100")
	server.writer = true
	if err := server.awaitReady(t, nil); err != nil {
		t.Fatal(err)
	}
	return server
}

// launch takes a slot before draining the database, then passes a held port to the server so
// nothing else can take it before the server serves. It does not wait for readiness.
func (h *memoryHarness) launch(t *testing.T, env ...string) *memoryServer {
	t.Helper()
	releaseSlot := dispatchSlots.take(t)
	held := cmdtest.HoldPort(t)
	port := strconv.Itoa(held.Port)
	h.drainBeforeStart(t, port)
	command := exec.Command(dispatchCopy(t))
	dbConfig := h.database.Pool.Config()
	databaseURL := dbConfig.ConnString()
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		memoryTestServeEnv + "=1",
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_AGENT_TOKEN=" + memoryTestToken,
		"DISPATCH_SIGNING_KEY=" + memoryTestSigningKey,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + port,
		"DISPATCH_WEB_DIST=" + t.TempDir(),
		"DISPATCH_SERVER_URL=http://127.0.0.1:" + port,
		// Every measured server collects at GOGC=25, so a peak above idle reads the memory a
		// request holds plus the collector's margin at that setting, not the resident memory
		// production shows at Go's default GOGC=100, where the collector lets the heap grow to
		// twice the live set before it collects and an edit can raise resident memory by up to
		// about twice what it holds. A test that needs another value sets GOGC in
		// memoryHarness.env, which is appended after this and wins.
		"GOGC=25",
		// Every server collects and gives its free memory back to the system when it is sent
		// SIGUSR1 (collectOnSignal), which start asks for before it reads the server's idle.
		memoryTestCollectEnv + "=1",
	}
	command.Env = append(command.Env, h.env...)
	command.Env = append(command.Env, env...)
	held.Pass(command, "DISPATCH_LISTEN_FD")
	// This server is a Dispatch process like any other a test starts, so the connection guard
	// counts it, and releases it before exited closes, so a test that sees the exit sees the
	// count fall (requireConnectionCeiling, cmdtest.StartThen); its slot goes back with it.
	// StartThen closes the test's copy of the held socket once the server has started, so the
	// server releases the port when it exits.
	releaseConnections, budget := requireConnectionCeiling(t, databaseURL, "")
	requireProductionPools(t, budget, "a memory row measures one Dispatch process's resident memory against a "+
		"bound stated for production's process, whose pools hold production's connections")
	startCPU := readHostCPUTicks()
	startedAt := time.Now()
	process := cmdtest.StartThen(t, "the Dispatch server", command, func() {
		releaseConnections()
		releaseSlot()
	})
	pid := command.Process.Pid
	waitCtx := t.Context()
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithDeadline(waitCtx, deadline)
		t.Cleanup(cancel)
	}
	server := &memoryServer{
		command:   command,
		base:      "http://127.0.0.1:" + port,
		output:    process.Output,
		exited:    process.Exited,
		database:  h.database,
		waitCtx:   waitCtx,
		pid:       pid,
		testName:  t.Name(),
		dbName:    dbConfig.ConnConfig.Database,
		godebug:   "none",
		startedAt: startedAt,
		startCPU:  startCPU,
	}
	// A later environment entry overrides an earlier entry for the same key.
	for _, entry := range command.Env {
		if value, ok := strings.CutPrefix(entry, "GOGC="); ok {
			server.gogc = value
		} else if value, ok := strings.CutPrefix(entry, "GODEBUG="); ok {
			server.godebug = value
		}
	}
	if prepare := h.prepareWindow; prepare != nil {
		var closeSetup func() error
		server.prepareWindow = func() error {
			var err error
			closeSetup, err = prepare(server)
			return err
		}
		t.Cleanup(func() {
			if closeSetup != nil {
				if err := closeSetup(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	// Registered after StartThen's own cleanup, so it runs first and stops any server still
	// running with SIGTERM. StartThen's kill finds it gone.
	t.Cleanup(func() { server.stop(t) })
	return server
}

// awaitReady waits for this server's own health check, collection and resident idle. The
// ordering test can hold the server before it reads idle without holding launch.
func (p *memoryServer) awaitReady(t *testing.T, beforeIdle <-chan struct{}) error {
	// The kernel queues a request on the held socket until the server serves it, so each one
	// carries the shared wait's context, which ends where the wait gives up.
	ctx := p.waitCtx
	var healthzDur time.Duration
	if err := waitForMemory(ctx, p.testName, "the Dispatch server to answer /healthz with 200", func() (string, bool, error) {
		select {
		case <-p.exited:
			return "", false, fmt.Errorf("the Dispatch server exited while starting:\n%s", p.outputTail())
		default:
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/healthz", nil)
		if err != nil {
			return "", false, err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return fmt.Sprintf("GET /healthz: %v; the server's output ends:\n%s", err, p.outputTail()), false, nil
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK {
			healthzDur = time.Since(p.startedAt)
			return "", true, nil
		}
		return fmt.Sprintf("GET /healthz: %d; the server's output ends:\n%s", response.StatusCode, p.outputTail()), false, nil
	}); err != nil {
		return err
	}
	if beforeIdle != nil {
		if err := waitForWindowGate(p, "the idle read gate", beforeIdle); err != nil {
			return err
		}
	}
	// The idle is read after a collection that gives the heap's free memory back to the system.
	// Whether a collection had freed what a boot left dead before /healthz answered was the luck of
	// where the boot's collections fell: read at once, the idle was about 90 MiB on one server and
	// about 330 MiB on the next, and a request then reused the dead pages, so its peak above idle
	// read up to about 240 MiB low, and below zero (INFRA-3904). Most of that dead heap was the
	// migrations' libpg_query parse, which a start no longer runs (pgmigrate.LoadBuilt).
	if _, _, err := p.tryCollect(); err != nil {
		return err
	}
	p.idleAt = time.Now()
	idle, idlePID, err := p.tryResident("VmRSS")
	if err != nil {
		return err
	}
	p.idle, p.idlePID = idle, idlePID
	p.endMu.Lock()
	p.readyAt = time.Now()
	p.endMu.Unlock()
	t.Logf("memory server start: pid=%d test=%s db=%s healthz=%s idle=%dMiB gogc=%s godebug=%s", p.pid, p.testName, p.dbName, healthzDur.Round(time.Millisecond), p.idle>>20, p.gogc, p.godebug)
	if p.prepareWindow != nil {
		return p.prepareWindow()
	}
	return nil
}

// collection is one collection the server reports: its number and the heap it found live.
type collection struct {
	number int
	live   int64
}

// owedBeforeStart is what the test's database owes when a server is about to start: the documents
// owed a block index, the items owed an index with the block grammar, the comments, messages and
// asks owed a block index of their own blocks, the rows of the re-index queue refs_grammar_owed -
// a comment, an ask or an issue message owed an index with this build's whole grammar, a document
// owed that index for the documents batch to write, or one document's whole scope - and the
// documents owed a settlement.
type owedBeforeStart struct {
	documents   int
	items       int
	itemBlocks  int
	texts       int
	settlements int
}

// readOwed reads in one statement everything a starting server would find owed.
func (h *memoryHarness) readOwed(t *testing.T) owedBeforeStart {
	t.Helper()
	var owed owedBeforeStart
	if err := h.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from document_block_versions where version is null),
		       (select count(*) from block_grammar_owed),
		       (select count(*) from comment_block_state where owed_at is not null)
		         + (select count(*) from message_block_state where owed_at is not null)
		         + (select count(*) from ask_block_state where owed_at is not null),
		       (select count(*) from refs_grammar_owed),
		       (select count(*) from doc_settlements_pending)
	`).Scan(&owed.documents, &owed.items, &owed.itemBlocks, &owed.texts, &owed.settlements); err != nil {
		t.Fatalf("read what a starting server would find owed: %v", err)
	}
	return owed
}

// drainBeforeStart leaves the database owing nothing the server about to start would do inside a
// measured window. A fresh server arms the settlement of every row older than a minute at start
// and every minute after (docs.SettlementResumeInterval and settlementResumeAge) and indexes the
// blocks of every document owed one, both of which read whole documents: left owed, either runs
// inside the next window, and the peak measured there is that work's memory, not the request's.
//
// It does that work itself rather than waiting for it. Between one server's stop and the next
// server's start no process in this test is settling anything, so a settlement a write left on a
// server that has since stopped would stand for ever: a guard that waited for such a row to
// settle would wait out its whole timeout and fail, which is how every memory test of this
// package went red on CI (INFRA-985, run 42013424869).
func (h *memoryHarness) drainBeforeStart(t *testing.T, port string) {
	t.Helper()
	documents, items, itemBlocks, texts := h.drainOwed(t, "http://127.0.0.1:"+port)
	t.Logf("block index before start (%s): indexed %d documents, %d items, %d item blocks, %d texts; owed %d",
		t.Name(), documents, items, itemBlocks, texts, 0)
}

// drainAfterSnapshotBuild runs drainOwed for a snapshot build whose writer has stopped, so every
// clone of the snapshot starts with nothing owed, and logs one line, whatever the drain did, with
// what it indexed and its wall time. The line exists for the time report of a memory run, which
// counts these drains and their time from it.
func (h *memoryHarness) drainAfterSnapshotBuild(t *testing.T, origin string) {
	t.Helper()
	began := time.Now()
	documents, items, itemBlocks, texts := h.drainOwed(t, origin)
	t.Logf("block index after a snapshot build (%s): indexed %d documents, %d items, %d item blocks, %d texts in %s",
		t.Name(), documents, items, itemBlocks, texts, time.Since(began))
}

// drainOwed does the work a start would drain: drainBeforeStart calls it before a server starts,
// and drainAfterSnapshotBuild after a snapshot build's writer stops.
func (h *memoryHarness) drainOwed(t *testing.T, origin string) (documents, items, itemBlocks, texts int) {
	t.Helper()
	owed := h.readOwed(t)
	if owed.settlements+owed.documents+owed.items+owed.itemBlocks+owed.texts == 0 {
		return 0, 0, 0, 0
	}
	// One service for both pieces of work, shut down before the drain returns, so neither its
	// compaction queue nor a lease of its own outlives this step. Its one origin is the server's,
	// the origins refs.ReindexOwed hands text.ExtractAt, so the index this writes is the index the
	// server would have written.
	service := docs.New(docs.Deps{Store: h.database, Events: events.NewBroker(), Origins: text.NewOrigins(origin)})
	defer service.Shutdown(context.Background())
	if owed.settlements > 0 {
		h.settleOwed(t, service)
	}
	if owed.documents+owed.items+owed.itemBlocks+owed.texts > 0 {
		documents, items, itemBlocks, texts = h.writeOwedBlockIndex(t, service)
	}
	// What is checked is a reading taken after the work, not an assumption that the work cleared
	// everything: a row still owed here is one nothing in this process can clear, and it would be
	// measured inside the window as this guard exists to prevent.
	left := h.readOwed(t)
	remaining := left.settlements + left.documents + left.items + left.itemBlocks + left.texts
	if remaining != 0 {
		t.Fatalf("after the drain (%s) the database still owes %d documents a block index, %d items, %d item blocks, %d texts and %d settlements, which nothing in this process can clear",
			t.Name(), left.documents, left.items, left.itemBlocks, left.texts, left.settlements)
	}
	return documents, items, itemBlocks, texts
}

// settleOwed settles, on this goroutine, every document owed a settlement, by the issue each
// belongs to: SettleIssueDocuments is the only exported synchronous settle, and it returns when
// the settlements it ran have committed. A row still owed after it is one nothing here can clear,
// and the failure names it.
func (h *memoryHarness) settleOwed(t *testing.T, service *docs.Service) {
	t.Helper()
	ctx := context.Background()
	rows, err := h.database.Pool.Query(ctx, `
		select distinct coalesce(artifacts.issue_key, '')
		from doc_settlements_pending pending join artifacts on artifacts.id = pending.artifact_id
	`)
	if err != nil {
		t.Fatalf("read the issues of the documents owed a settlement: %v", err)
	}
	var issues []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			t.Fatalf("read the issue of a document owed a settlement: %v", err)
		}
		if key != "" {
			issues = append(issues, key)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the issues of the documents owed a settlement: %v", err)
	}
	for _, issue := range issues {
		if err := service.SettleIssueDocuments(ctx, issue); err != nil {
			t.Fatalf("settle the documents of issue %s before a measured server starts: %v", issue, err)
		}
	}
	if pending := h.pendingSettlements(t); len(pending) > 0 {
		t.Fatalf("a settlement was still owed after this harness settled every issue that owed one (%s); a document that belongs to no issue cannot be settled from here",
			strings.Join(pending, "; "))
	}
}

// pendingSettlements names each document owed a settlement, with the marked_at of its row.
func (h *memoryHarness) pendingSettlements(t *testing.T) []string {
	t.Helper()
	rows, err := h.database.Pool.Query(context.Background(),
		`select artifact_id::text, marked_at from doc_settlements_pending order by marked_at`)
	if err != nil {
		t.Fatalf("read the documents owed a settlement: %v", err)
	}
	defer rows.Close()
	var pending []string
	for rows.Next() {
		var artifactID string
		var markedAt time.Time
		if err := rows.Scan(&artifactID, &markedAt); err != nil {
			t.Fatalf("read a document owed a settlement: %v", err)
		}
		pending = append(pending, fmt.Sprintf("%s marked at %s", artifactID, markedAt.Format(time.RFC3339Nano)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents owed a settlement: %v", err)
	}
	return pending
}

// writeOwedBlockIndex writes, through service, the block index the server would have written, and
// reports what it indexed.
func (h *memoryHarness) writeOwedBlockIndex(t *testing.T, service *docs.Service) (documents, items, itemBlocks, texts int) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(120 * time.Second)
	var cursors docs.BlockIndexCursors
	// liveAheadTicks counts the ticks in a row that indexed nothing and found a document live
	// ahead: a document whose stored text is ahead of its latest version is moved on by a
	// settlement, which settleOwed has already run for every issue that owed one, so two such
	// ticks say the drain cannot finish.
	liveAheadTicks := 0
	for {
		tick, err := service.ReconcileBlockIndex(ctx, cursors, nil)
		if err != nil {
			t.Fatalf("write the block index a starting server would write: %v", err)
		}
		cursors = tick.Cursor
		documents += tick.Documents
		items += tick.Items
		itemBlocks += tick.ItemBlocks
		texts += tick.Texts
		indexed := tick.Documents + tick.Items + tick.ItemBlocks + tick.Texts
		if tick.OwedDocuments+tick.OwedItems+tick.OwedItemBlocks+tick.OwedTexts == 0 {
			return documents, items, itemBlocks, texts
		}
		if indexed == 0 && tick.LiveAhead > 0 {
			liveAheadTicks++
			if liveAheadTicks > 1 {
				t.Fatalf("the block index is owed documents whose stored text is ahead of their latest version, which nothing in this test process settles: %s",
					strings.Join(h.owedDocumentNames(t), "; "))
			}
		} else {
			liveAheadTicks = 0
		}
		if time.Now().After(deadline) {
			t.Fatalf("the block index was still owed %d documents, %d items, %d item blocks and %d texts two minutes into the drain: %s",
				tick.OwedDocuments, tick.OwedItems, tick.OwedItemBlocks, tick.OwedTexts, strings.Join(h.owedDocumentNames(t), "; "))
		}
		if indexed == 0 {
			// A document the tick could not index is logged and left owed, so a loop that indexes
			// nothing would otherwise read the whole owed set as fast as the database answers
			// until the deadline. Wait as the settlement poll does, so the drain costs the
			// database no more than ten reads a second while it gets nowhere.
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// owedDocumentNames names each document still owed a block index, with the marked_at of its
// pending settlement where it has one: a document live ahead owes one.
func (h *memoryHarness) owedDocumentNames(t *testing.T) []string {
	t.Helper()
	rows, err := h.database.Pool.Query(context.Background(), `
		select owed.artifact_id::text, pending.marked_at
		from document_block_versions owed
		left join doc_settlements_pending pending on pending.artifact_id = owed.artifact_id
		where owed.version is null
		order by owed.artifact_id
	`)
	if err != nil {
		t.Fatalf("read the documents owed a block index: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var artifactID string
		var markedAt *time.Time
		if err := rows.Scan(&artifactID, &markedAt); err != nil {
			t.Fatalf("read a document owed a block index: %v", err)
		}
		if markedAt == nil {
			names = append(names, artifactID+" owing no settlement")
			continue
		}
		names = append(names, fmt.Sprintf("%s marked at %s", artifactID, markedAt.Format(time.RFC3339Nano)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the documents owed a block index: %v", err)
	}
	return names
}

// stop stops the server with SIGTERM, as a deploy does, and waits through the shared wait for it to
// exit: what its graceful stop writes (a compaction, history_memory_test.go) is read after it, and
// StartThen's cleanup kill stays the last resort.
func (p *memoryServer) stop(t *testing.T) {
	t.Helper()
	if err := p.tryEnd(t, false); err != nil {
		t.Fatal(err)
	}
}

// tryEnd can run on a window's goroutine. The shared wait for exit also works during cleanup,
// when the context for requests has already been cancelled.
func (p *memoryServer) tryEnd(t *testing.T, kill bool) error {
	t.Helper()
	p.endMu.Lock()
	defer p.endMu.Unlock()
	select {
	case <-p.exited:
		return nil
	default:
	}
	how, signalName, signal := "stop", "SIGTERM", syscall.SIGTERM
	if kill {
		how, signalName, signal = "kill", "SIGKILL", syscall.SIGKILL
	}
	served, cpuSec, busyShare := p.endReadings()
	signalAt := time.Now()
	_ = p.command.Process.Signal(signal)
	if _, err := testwait.ReceiveInHelper(p.testName, "the Dispatch server to exit on "+signalName, p.exited); err != nil {
		return err
	}
	endDur := time.Since(signalAt)
	t.Logf("memory server %s: pid=%d test=%s db=%s served=%s end=%s cpu=%.3fs busy=%.3f gogc=%s godebug=%s", how, p.pid, p.testName, p.dbName, served.Round(time.Millisecond), endDur.Round(time.Millisecond), cpuSec, busyShare, p.gogc, p.godebug)
	return nil
}

// endReadings samples CPU time before signaling, while the process's counters can still be read.
func (p *memoryServer) endReadings() (served time.Duration, cpuSec, busyShare float64) {
	if !p.readyAt.IsZero() {
		served = time.Since(p.readyAt)
	}
	return served, readProcCPUSeconds(p.pid), cpuBusyShare(p.startCPU, readHostCPUTicks())
}

// procStatFields returns the fields of /proc/<pid>/stat starting at field 3.
func procStatFields(pid int) ([][]byte, error) {
	path := "/proc/" + strconv.Itoa(pid) + "/stat"
	stat, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// The command name can contain spaces and parentheses, so start after its last ')'.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return nil, fmt.Errorf("%s has no start time (field 22): %s", path, stat)
	}
	return bytes.Fields(stat[end+1:]), nil
}

// readProcCPUSeconds returns -1 when the process's CPU time cannot be read.
func readProcCPUSeconds(pid int) float64 {
	fields, err := procStatFields(pid)
	if err != nil || len(fields) <= 12 {
		return -1
	}
	utime, userErr := strconv.ParseUint(string(fields[11]), 10, 64)
	stime, systemErr := strconv.ParseUint(string(fields[12]), 10, 64)
	if userErr != nil || systemErr != nil {
		return -1
	}
	// Linux exports these counts in USER_HZ, 100 ticks per second on the test runners.
	return float64(utime+stime) / 100.0
}

type hostCPUTicks struct {
	total int64
	idle  int64
	ok    bool
}

// readHostCPUTicks reads just the first line of /proc/stat, which aggregates all CPUs.
func readHostCPUTicks() hostCPUTicks {
	stat, err := os.Open("/proc/stat")
	if err != nil {
		return hostCPUTicks{}
	}
	defer stat.Close()
	scan := bufio.NewScanner(stat)
	if !scan.Scan() {
		return hostCPUTicks{}
	}
	line, ok := bytes.CutPrefix(scan.Bytes(), []byte("cpu "))
	if !ok {
		return hostCPUTicks{}
	}
	var ticks hostCPUTicks
	i := 0
	for field := range bytes.FieldsSeq(line) {
		value, err := strconv.ParseInt(string(field), 10, 64)
		if err != nil {
			return hostCPUTicks{}
		}
		ticks.total += value
		if i == 3 || i == 4 {
			ticks.idle += value // Idle time includes I/O wait, if the kernel reports it.
		}
		i++
	}
	ticks.ok = i >= 4
	return ticks
}

func cpuBusyShare(start, end hostCPUTicks) float64 {
	deltaTotal := end.total - start.total
	if !start.ok || !end.ok || deltaTotal <= 0 {
		return 0
	}
	deltaIdle := end.idle - start.idle
	return float64(deltaTotal-deltaIdle) / float64(deltaTotal)
}

// tryCollect asks the server for a collection (collectOnSignal), waits until the server has
// reported it, and returns it with the length of the server's output up to the end of its report.
func (p *memoryServer) tryCollect() (collection, int, error) {
	offset := p.output.Len()
	if err := p.command.Process.Signal(syscall.SIGUSR1); err != nil {
		return collection{}, 0, fmt.Errorf("ask the server for a collection: %w\n%s", err, p.outputTail())
	}
	var (
		reported collection
		end      int
	)
	err := waitForMemory(p.waitCtx, p.testName, "the server to report the collection it was asked for (is "+memoryTestCollectEnv+"=1 set?)", func() (string, bool, error) {
		logged := p.outputFrom(offset)
		if at := collectedLine.FindStringSubmatchIndex(logged); at != nil {
			number, err := strconv.Atoi(logged[at[2]:at[3]])
			if err != nil {
				return "", false, fmt.Errorf("read the collection's number %q: %w", logged[at[2]:at[3]], err)
			}
			live, err := strconv.ParseInt(logged[at[4]:at[5]], 10, 64)
			if err != nil {
				return "", false, fmt.Errorf("read the collection's live heap %q: %w", logged[at[4]:at[5]], err)
			}
			reported, end = collection{number: number, live: live}, offset+at[1]
			return "", true, nil
		}
		select {
		case <-p.exited:
			return "", false, fmt.Errorf("the server exited before it reported the collection it was asked for:\n%s", p.outputTail())
		default:
		}
		return "what the server wrote since the ask: " + tailOf(logged), false, nil
	})
	return reported, end, err
}

// tryResident reads both the memory and its PID from the same status file.
func (p *memoryServer) tryResident(field string) (int64, int, error) {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.pid))
	if err != nil {
		return 0, 0, fmt.Errorf("read the server's memory (has it died?): %w\n%s", err, p.outputTail())
	}
	var pid int
	var kibibytes int64
	var found bool
	for line := range strings.Lines(string(status)) {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "Pid":
			pid, err = strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return 0, 0, fmt.Errorf("parse Pid %q: %w", value, err)
			}
		case field:
			kibibytes, err = strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(value), " kB"), 10, 64)
			if err != nil {
				return 0, 0, fmt.Errorf("parse %s %q: %w", field, value, err)
			}
			found = true
		}
	}
	if !found {
		return 0, 0, fmt.Errorf("no %s in the server's status", field)
	}
	if pid == 0 {
		return 0, 0, fmt.Errorf("no Pid in the server's status")
	}
	return kibibytes << 10, pid, nil
}

// peakAboveIdle runs during and reports the most the server's resident memory rose above what it
// held idle, freshly started, while it ran.
func (p *memoryServer) peakAboveIdle(t *testing.T, during func()) int64 {
	t.Helper()
	peak, err := p.measureWindow(residentPeakWindow, func() error { during(); return nil }, nil)
	if err != nil {
		reportMemoryWindowError(t, "", err)
		t.FailNow()
	}
	return peak
}

// tryPeakAboveIdle runs inside measureWindow, which holds the block-index lease from before it
// starts to after it returns.
func (p *memoryServer) tryPeakAboveIdle(during func() error, onClose func()) (int64, error) {
	if err := p.refuseWriter(); err != nil {
		return 0, err
	}
	// The window opens once the lease is held, so no block-index pass runs from here to the end.
	opened := time.Now()
	// Writing 5 to clear_refs resets the peak (VmHWM) to the memory resident now.
	if err := os.WriteFile(fmt.Sprintf("/proc/%d/clear_refs", p.pid), []byte("5"), 0); err != nil {
		return 0, fmt.Errorf("reset the server's peak memory: %w", err)
	}
	written := p.output.Len()
	operationErr := during()
	peak, _, err := p.tryResident("VmHWM")
	if err == nil && onClose != nil {
		onClose()
	}
	return peak - p.idle, errors.Join(operationErr, err, noBlockIndexPass(p.outputFrom(written), opened))
}

// refuseWriter answers an error where the server is a writer (startWriter), which a measured
// window refuses: every measured server collects at GOGC=25 (launch), or at GOGC=5 in a live-heap
// window (liveHeapServerEnv), and a writer runs at Go's default, so a reading of it would not be
// one the bounds were set against.
func (p *memoryServer) refuseWriter() error {
	if !p.writer {
		return nil
	}
	return fmt.Errorf("%s opens a measured window on a server started with startWriter, which runs at Go's default GOGC and takes no reading: start a measured server with start", p.testName)
}

// noBlockIndexPass returns an error where window, what the server logged during a measured
// window, holds a line of a block-index pass that ran inside it: one stamped at or after opened,
// the moment the window's lease was held (holdBlockIndexLease, which measureWindow takes). A
// block-index pass reads whole documents of its own, so one inside the window would make what the
// window measured that pass's memory rather than the request's. The lease holds every pass off for
// the window's length, and this guard stays as the proof that it did.
//
// A line in window can still come from a pass that ran before the window opened. A pass logs a
// line whenever what it did or what it leaves owed differs from the last line it logged, and the
// first tick of a fresh server compares with nothing logged, so it logs one even with nothing to
// do where another build serves (another_build=true, registerOtherBuild). That pass holds the
// lease while it logs, so holdBlockIndexLease waits it out, but its line goes through the pipe
// that cmdtest copies into the server's output and can land after the window read its start
// offset. So the window's offset alone does not place a line in the window, and the guard reads
// each line's own time instead (blockIndexPassIn).
//
// The handler is the slog.NewTextHandler main installs with slog.SetDefault in
// cmd/dispatch/startup_preflight.go, which writes the message mid-line as msg="dispatch: block index", so the
// substring is the match and not a line's prefix.
func noBlockIndexPass(window string, opened time.Time) error {
	if line, found := blockIndexPassIn(window, opened); found {
		return fmt.Errorf("the server indexed blocks inside the measured window, so what it measured is that pass's memory: %s", line)
	}
	return nil
}

// blockIndexPassIn answers the first line of window that a block-index pass wrote at or after
// opened, and whether there is one. The line's time is the time= that slog.NewTextHandler writes
// first, truncated to the millisecond (log/slog's appendRFC3339Millis), so it is compared with
// opened truncated the same way: a line of the window's own first millisecond counts as inside it.
// A block-index line with no time it can read counts as inside too, since nothing places it
// before the window.
func blockIndexPassIn(window string, opened time.Time) (string, bool) {
	since := opened.Truncate(time.Millisecond)
	for _, line := range strings.Split(window, "\n") {
		if !strings.Contains(line, "dispatch: block index") {
			continue
		}
		if stamp, ok := logLineTime(line); ok && stamp.Before(since) {
			continue
		}
		return line, true
	}
	return "", false
}

// logLineTime reads the time= attribute that starts a slog.NewTextHandler line.
func logLineTime(line string) (time.Time, bool) {
	value, ok := strings.CutPrefix(line, "time=")
	if !ok {
		return time.Time{}, false
	}
	value, _, _ = strings.Cut(value, " ")
	stamp, err := time.Parse(time.RFC3339Nano, value)
	return stamp, err == nil
}

// blockIndexLeaseWait bounds the wait for the lease. A pass reads one batch of each queue it
// serves and gives the lease back, seconds at most, so this is a hang guard on a wait nothing
// healthy reaches and not a time the wait is meant to spend: a wait that reaches it means the
// pass never gave its lease back, and the window cannot be measured with the pass held off.
const blockIndexLeaseWait = 2 * time.Minute

// holdBlockIndexLease takes the block-index pass's own lease (docs.BlockIndexLease) over the
// harness's pool, through the error-returning form of the helper of block_index_lease_test.go
// (tryHoldBlockIndexLease), since a window takes it on a goroutine of its own and cannot end the
// test, and answers the call that gives it back. So no block-index pass runs while this test
// holds it: a window that owes the index of what it just wrote leaves that work to a tick after
// the lease is given back. It does not replace drainBeforeStart, which clears what was owed
// before the server started, work the lease only postpones; the two together leave the window
// clean. The test's wait bound (p.waitCtx) bounds the take, and blockIndexLeaseWait the wait.
func (p *memoryServer) holdBlockIndexLease() (func() error, error) {
	return tryHoldBlockIndexLease(p.waitCtx, p.testName, p.database.Pool, blockIndexLeaseWait, p.outputTail)
}

// reportMemoryWindowError reports err under the window's name: every error joined in it, and,
// for a lease that timed out, the lease's own failure with the server's output first.
func reportMemoryWindowError(t *testing.T, name string, err error) {
	t.Helper()
	var timeout *blockIndexLeaseTimeout
	if errors.As(err, &timeout) {
		t.Errorf("the block-index pass held the %q lease for more than %s, so this window could not be measured with the pass held off:\n%s",
			docs.BlockIndexLease, blockIndexLeaseWait, timeout.output)
	}
	if name == "" {
		t.Error(err)
	} else {
		t.Errorf("%s: %v", name, err)
	}
}

type response struct {
	status int
	body   []byte
}

func (p *memoryServer) send(t *testing.T, method, path, contentType string, body io.Reader, header http.Header) response {
	t.Helper()
	answer, err := p.trySend(method, path, contentType, body, header)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// trySend is send for a goroutine other than the test's, which may not end the test.
func (p *memoryServer) trySend(method, path, contentType string, body io.Reader, header http.Header) (response, error) {
	request, err := http.NewRequestWithContext(p.waitCtx, method, p.base+path, body)
	if err != nil {
		return response{}, fmt.Errorf("build %s %s: %w", method, path, err)
	}
	request.Header = header
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	answer, err := (&http.Client{Timeout: 20 * time.Minute}).Do(request)
	if err != nil {
		return response{}, fmt.Errorf("%s %s: %w\n%s", method, path, err, p.outputTail())
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		return response{}, fmt.Errorf("read %s %s: %w", method, path, err)
	}
	return response{status: answer.StatusCode, body: read}, nil
}

func (p *memoryServer) get(t *testing.T, path string) {
	t.Helper()
	if err := p.tryGet(path); err != nil {
		t.Fatal(err)
	}
}

func (p *memoryServer) tryGet(path string) error {
	answer, err := p.trySend(http.MethodGet, path, "", nil, http.Header{"X-Dispatch-User": {"alice"}})
	if err != nil {
		return err
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("GET %s: status %d body %.300s", path, answer.status, answer.body)
	}
	return nil
}

type uploadResult struct {
	status     int
	body       []byte
	artifactID string
	elapsed    time.Duration
}

// upload sends markdown as a new document of issue through POST /api/v1/issues/{key}/artifacts,
// as a JSON body or a multipart file, with an agent's bearer token as production's checks do.
func (p *memoryServer) upload(t *testing.T, mode, issue, markdown string) uploadResult {
	t.Helper()
	result, err := p.tryUpload(mode, issue, markdown)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// tryUpload is upload for a goroutine other than the test's.
func (p *memoryServer) tryUpload(mode, issue, markdown string) (uploadResult, error) {
	return p.tryUploadNamed(mode, issue, fmt.Sprintf("memory-%d.md", time.Now().UnixNano()), markdown)
}

// tryUploadNamed is tryUpload of a document named name: a new version of the issue's document of
// that name where it has one. A version after the first replaces a document that already exists,
// so it names the token of the version it replaces, which uploadBase reads.
func (p *memoryServer) tryUploadNamed(mode, issue, name, markdown string) (uploadResult, error) {
	base, err := p.uploadBase(issue, name)
	if err != nil {
		return uploadResult{}, err
	}
	actor := map[string]string{"kind": "session", "id": "memory-test"}
	var body *bytes.Buffer
	var contentType string
	switch mode {
	case "json":
		body = &bytes.Buffer{}
		upload := map[string]any{"name": name, "content": markdown, "actor": actor}
		if base != nil {
			upload["precondition"] = base
		}
		if err := json.NewEncoder(body).Encode(upload); err != nil {
			return uploadResult{}, fmt.Errorf("encode the upload: %w", err)
		}
		contentType = "application/json"
	case "multipart":
		encodedActor, err := json.Marshal(actor)
		if err != nil {
			return uploadResult{}, fmt.Errorf("encode the actor: %w", err)
		}
		fields := map[string]string{"name": name, "actor": string(encodedActor)}
		if base != nil {
			encodedBase, err := json.Marshal(base)
			if err != nil {
				return uploadResult{}, fmt.Errorf("encode the token the upload replaces: %w", err)
			}
			fields["precondition"] = string(encodedBase)
		}
		body, contentType, err = apitest.MultipartUpload(fields, name, "text/markdown", []byte(markdown))
		if err != nil {
			return uploadResult{}, err
		}
	default:
		return uploadResult{}, fmt.Errorf("unknown upload mode %q", mode)
	}
	started := time.Now()
	answer, err := p.trySend(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", contentType, body, http.Header{"Authorization": {"Bearer " + memoryTestToken}})
	if err != nil {
		return uploadResult{}, err
	}
	result := uploadResult{status: answer.status, body: answer.body, elapsed: time.Since(started).Round(time.Millisecond)}
	if answer.status == http.StatusCreated {
		var created struct {
			Artifact struct{ ID string } `json:"artifact"`
		}
		if err := json.Unmarshal(answer.body, &created); err != nil {
			return uploadResult{}, fmt.Errorf("decode the upload's answer: %w", err)
		}
		result.artifactID = created.Artifact.ID
	}
	return result, nil
}

// uploadBase is the token an upload of the document the issue holds under name must name: the one
// that document carries now, read as every reader of it reads it. It answers nothing where the
// issue holds no document under that name, since such an upload is the document's first version
// and replaces nothing. Any other answer is this reader's error: it cannot know what the upload
// should name.
func (p *memoryServer) uploadBase(issue, name string) (map[string]string, error) {
	answer, err := p.trySend(http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/"+name+"/text", "", nil,
		http.Header{"Authorization": {"Bearer " + memoryTestToken}})
	if err != nil {
		return nil, err
	}
	if answer.status == http.StatusNotFound {
		return nil, nil
	}
	if answer.status != http.StatusOK {
		return nil, fmt.Errorf("read the document %q of %s: status %d body %.300s", name, issue, answer.status, answer.body)
	}
	var document struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer.body, &document); err != nil {
		return nil, fmt.Errorf("decode the document %q of %s: %w", name, issue, err)
	}
	return map[string]string{"document": document.Token}, nil
}

// requireAnswered fails the test unless the upload was stored or refused with a 4xx naming its
// code and why.
func requireAnswered(t *testing.T, upload uploadResult) {
	t.Helper()
	if upload.status == http.StatusCreated {
		return
	}
	var refusal struct{ Code, Error string }
	if upload.status < 400 || upload.status >= 500 || json.Unmarshal(upload.body, &refusal) != nil || refusal.Code == "" || refusal.Error == "" {
		t.Fatalf("upload answered %d %.300s, want 201 or a 4xx naming its code and reason", upload.status, upload.body)
	}
}

// loadOverWebsocket opens the document's room as a browser does (openRoom), closes the connection
// once the room has sent the document, and returns once the server has ended the socket, the
// settlement attempt its departure makes included.
func (p *memoryServer) loadOverWebsocket(t *testing.T, artifactID string) {
	t.Helper()
	if err := p.tryLoadOverWebsocket(artifactID); err != nil {
		t.Fatal(err)
	}
}

func (p *memoryServer) tryLoadOverWebsocket(artifactID string) error {
	written := p.output.Len()
	connection, err := p.tryOpenRoom(artifactID)
	if err != nil {
		return err
	}
	if err := connection.Close(); err != nil {
		return fmt.Errorf("close the connection: %w", err)
	}
	// The room's last peer leaving runs the settlement it owes on the socket's own handler: ygo's
	// ServeHTTP runs the departure (handleDisconnect, which calls OnLastPeer, the service's
	// settleLastPeer, and waits for it) before it returns, and the access log writes the request's
	// line once the handler has returned (accesslog.Handler). So the socket's line is the moment
	// the departure, and the settlement attempt it made, have ended, and the peak read after it
	// counts them. A settlement whose timer fired before the departure, or one that attempt arms
	// again, runs on its own and can end after the line; this load sends no update, and the
	// server it meets started owing nothing (drainBeforeStart), so it leaves neither.
	return p.tryWaitForRequestLine(written, "route=/ws/doc/{room}", "path=/ws/doc/"+artifactID)
}

// tryWaitForRequestLine waits under the shared bound for the access log line of a request whose
// line carries every field. It reports if the server exits first or never writes that line.
func (p *memoryServer) tryWaitForRequestLine(offset int, fields ...string) error {
	want := append([]string{`msg="` + accesslog.Message + `"`}, fields...)
	return waitForMemory(p.waitCtx, p.testName, fmt.Sprintf("the server to log the request %q", fields), func() (string, bool, error) {
		logged := p.outputFrom(offset)
		for line := range strings.Lines(logged) {
			if !slices.ContainsFunc(want, func(field string) bool { return !strings.Contains(line, field) }) {
				return "", true, nil
			}
		}
		select {
		case <-p.exited:
			return "", false, fmt.Errorf("the server exited before it logged the request %q:\n%s", fields, p.outputTail())
		default:
		}
		return "what the server wrote since the request began: " + tailOf(logged), false, nil
	})
}

// openRoom opens the document's room as a browser does - it connects and asks for the whole
// document - and returns the connection, with no read deadline left on it, once the room has
// sent the document (tryOpenRoom). It fails the test where the room does not.
func (p *memoryServer) openRoom(t *testing.T, artifactID string) *gws.Conn {
	t.Helper()
	connection, err := p.tryOpenRoom(artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}

// tryOpenRoom is openRoom under the test's wait bound (p.waitCtx): the dial, the request and the
// read of the room's answer each end when that bound does, and it reports why the room was not
// opened.
func (p *memoryServer) tryOpenRoom(artifactID string) (*gws.Conn, error) {
	address := "ws" + strings.TrimPrefix(p.base, "http") + "/ws/doc/" + artifactID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	connection, answer, err := gws.DefaultDialer.DialContext(p.waitCtx, address, http.Header{"X-Dispatch-User": {"alice"}})
	if err != nil {
		return nil, fmt.Errorf("connect to the document's room: %w (%#v)", err, answer)
	}
	opened := false
	defer func() {
		if !opened {
			_ = connection.Close()
		}
	}()
	stop := context.AfterFunc(p.waitCtx, func() { _ = connection.Close() })
	defer stop()
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(0)
	})
	if err := connection.WriteMessage(gws.BinaryMessage, append(frame, ygsync.EncodeSyncStep1(crdt.New())...)); err != nil {
		return nil, fmt.Errorf("ask the room for the document: %w", err)
	}
	// The room's answer is read under the shared wait's give-up, which is every wait's one bound.
	if deadline, bounded := p.waitCtx.Deadline(); bounded {
		if err := connection.SetReadDeadline(deadline); err != nil {
			return nil, fmt.Errorf("set the read deadline: %w", err)
		}
	}
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			return nil, fmt.Errorf("read the room's answer: %w", err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			continue
		}
		if kind, err := decoder.ReadVarUint(); err != nil || kind != 0 {
			continue
		}
		if kind, _, err := ygsync.ReadSyncMessage(decoder.RemainingBytes()); err == nil && kind == ygsync.MsgSyncStep2 {
			break
		}
	}
	if err := connection.SetReadDeadline(time.Time{}); err != nil {
		return nil, fmt.Errorf("clear the read deadline: %w", err)
	}
	opened = true
	return connection, nil
}

// profiler is the address of the server's profiler, for a server started with
// DISPATCH_PPROF_PORT=0, which takes a port the kernel chooses and logs it (pprofListening). The
// server logs it before it serves, but its output reaches this test through a pipe the test
// copies on its own goroutine, so the line is waited for, until the server exits.
func (p *memoryServer) profiler(t *testing.T) string {
	t.Helper()
	var listening []string
	testwait.Eventually(t, "the server's line naming its profiler's address, or its exit", func() bool {
		listening = pprofListening.FindStringSubmatch(p.output.String())
		select {
		case <-p.exited:
			return true
		default:
			return listening != nil
		}
	})
	if listening == nil {
		t.Fatalf("the server logged no line naming its profiler's address:\n%s", p.outputTail())
	}
	return listening[1]
}

// roomFigures reads dispatch_rooms, the document rooms' figures, from /debug/vars on the server's
// profiler, whose address is profiler (memoryServer.profiler).
func roomFigures(t *testing.T, profiler string) docs.RoomFigures {
	t.Helper()
	response, err := http.Get("http://" + profiler + "/debug/vars")
	if err != nil {
		t.Fatalf("GET /debug/vars on the server's profiler: %v", err)
	}
	defer response.Body.Close()
	var vars struct {
		Rooms *docs.RoomFigures `json:"dispatch_rooms"`
	}
	if err := json.NewDecoder(response.Body).Decode(&vars); err != nil || response.StatusCode != http.StatusOK || vars.Rooms == nil {
		t.Fatalf("GET /debug/vars on the server's profiler = %d (%v), want the process's expvar variables with dispatch_rooms", response.StatusCode, err)
	}
	return *vars.Rooms
}

// outputTail is the last 4,000 bytes the server has written, for a failure to show.
func (p *memoryServer) outputTail() string {
	return tailOf(p.output.String())
}

// tailOf is the last 4,000 bytes of output, as outputTail and the waits on the server's output show
// it.
func tailOf(output string) string {
	if len(output) > 4000 {
		return output[len(output)-4000:]
	}
	return output
}

// outputFrom is everything the server wrote past offset, a length of its output read earlier:
// what one measured window logged (peakAboveIdle), which outputTail's last 4,000 bytes do not
// answer for.
func (p *memoryServer) outputFrom(offset int) string {
	output := p.output.String()
	if offset >= len(output) {
		return ""
	}
	return output[offset:]
}

// coldPeaks runs coldReadSchedule on a clone of the writes, with a cold one-word edit as its edit,
// and holds that edit's resident peak to the bound.
func coldPeaks(t *testing.T, name, run string, writes memoryTemplate[createdIssue], rollWindow bool) {
	t.Helper()
	textDB, issue := writes.open(t)
	artifactID := issue.PrimaryArtifactID
	dispatchSlots.reserve(t, 2)
	group := atOnce(t)
	var answer response
	edit := &memoryWindow{
		name: "one-word edit", kill: true,
		during: func(p *memoryServer) error {
			var err error
			answer, err = p.tryEdit(artifactID, sentinelEdit)
			return err
		},
	}
	coldReadSchedule(t, group, name, run, &writes.built, textDB, artifactID, rollWindow, edit)
	peak := edit.peak
	t.Logf("%s: a cold one-word edit answered %d, %d MiB above idle", name, answer.status, peak>>20)
	if answer.status != http.StatusOK {
		t.Errorf("%s: a cold one-word edit answered %d %.300s, want 200", name, answer.status, answer.body)
	}
	if peak > requestMemoryBound {
		t.Errorf("%s: a cold one-word edit held %d MiB above idle, want at most %d MiB", name, peak>>20, requestMemoryBound>>20)
	}
}

// coldReadSchedule reads the document artifactID cold, each time on a server that has not loaded
// it, in two steps of two servers each. In the first, a text read on textDB, a clone of from, runs
// beside a websocket load on another clone of from, and a snapshot whose key ends in key keeps what
// the load left. The load can settle the document, so in the second, four text reads at once and
// edit each start from a clone of that snapshot. The second step waits for the first: it reads the
// snapshot the first built, and its two servers take the slots the first's held, so the schedule
// joins the text read before it starts them. The text read and the websocket load each hold at
// most the bound (recordColdRead), and the four reads are logged.
//
// The caller opens textDB from from, reserves two slots for these servers, and joins any window it
// started on group itself before it calls the schedule. It builds edit with no harness: the
// schedule gives edit its own clone. With rollWindow, an earlier build is registered on the
// websocket load's database and on each window's (registerWindowEarlierBuild). The schedule returns
// once group.wait has joined every window of group, so the caller then reads edit's peak and what
// its operation wrote.
func coldReadSchedule(t *testing.T, group *memoryWindowGroup, name, key string, from *storetest.Built, textDB *memoryHarness, artifactID string, rollWindow bool, edit *memoryWindow) {
	t.Helper()
	if rollWindow {
		textDB.prepareWindow = registerWindowEarlierBuild
	}
	text := &memoryWindow{
		name: "text read", harness: textDB, kill: true,
		during: func(p *memoryServer) error { return p.tryGet("/api/v1/artifacts/" + artifactID + "/text") },
	}
	group.start(text)
	afterWebsocket := memorySnapshot(t, "after websocket "+key, from, func(t *testing.T, h *memoryHarness) struct{} {
		server := h.start(t)
		if rollWindow {
			other := registerOtherBuild(t, context.Background(), h.database.Pool.Config().ConnString(), earlierBuildStamp, "")
			defer other.stop()
		}
		peak := server.peakAboveIdle(t, func() { server.loadOverWebsocket(t, artifactID) })
		recordColdRead(t, name, "websocket load", peak)
		server.stop(t)
		return struct{}{}
	})
	fourDB, _ := afterWebsocket.open(t)
	edit.harness, _ = afterWebsocket.open(t)
	if rollWindow {
		fourDB.prepareWindow = registerWindowEarlierBuild
		edit.harness.prepareWindow = registerWindowEarlierBuild
	}
	four := &memoryWindow{
		name: "four text reads", harness: fourDB, kill: true,
		during: func(p *memoryServer) error { return p.tryColdTextReads(artifactID, 4) },
	}
	group.waitFor(text)
	group.start(four, edit)
	group.wait()

	recordColdRead(t, name, "text read", text.peak)
	t.Logf("%s: four cold text reads at once, %d MiB above idle", name, four.peak>>20)
}

func registerWindowEarlierBuild(p *memoryServer) (func() error, error) {
	return tryRegisterOtherBuild(p.waitCtx, p.database.Pool.Config().ConnString(), earlierBuildStamp, "")
}

func recordColdRead(t *testing.T, name, coldName string, peak int64) {
	t.Helper()
	t.Logf("%s: a cold %s, %d MiB above idle", name, coldName, peak>>20)
	if peak > requestMemoryBound {
		t.Errorf("%s: a cold %s held %d MiB above idle, want at most %d MiB", name, coldName, peak>>20, requestMemoryBound>>20)
	}
}

// tryColdTextReads sends readers text requests at once on the same cold server.
func (p *memoryServer) tryColdTextReads(artifactID string, readers int) error {
	failures := make([]error, readers)
	var group sync.WaitGroup
	for index := range readers {
		group.Go(func() {
			answer, err := p.trySend(http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", "", nil, http.Header{"X-Dispatch-User": {"alice"}})
			if err == nil && answer.status != http.StatusOK {
				err = fmt.Errorf("read %d: status %d body %.300s", index, answer.status, answer.body)
			}
			failures[index] = err
		})
	}
	// Every request uses the shared wait's context, so cancellation also ends its body read.
	group.Wait()
	return errors.Join(failures...)
}

// blockAsks are the ids of the asks settlement indexes from the blocks ask-0 to ask-<count-1> of
// the issue's spec, in that order, once it has indexed every one.
func (p *memoryServer) blockAsks(t *testing.T, issueKey string, count int) []string {
	t.Helper()
	var ids []string
	testwait.Until(t, fmt.Sprintf("settlement to index the %d asks of %s's spec", count, issueKey), func() (string, bool) {
		answer := p.send(t, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks?state=all", "", nil, http.Header{"X-Dispatch-User": {"alice"}})
		var asks []struct {
			ID      string  `json:"id"`
			BlockID *string `json:"block_id"`
		}
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &asks) != nil {
			t.Fatalf("list the issue's asks: status %d body %.300s", answer.status, answer.body)
		}
		byBlock := map[string]string{}
		for _, ask := range asks {
			if ask.BlockID != nil {
				byBlock[*ask.BlockID] = ask.ID
			}
		}
		ids = make([]string, 0, count)
		for index := range count {
			if id, found := byBlock[fmt.Sprintf("ask-%d", index)]; found {
				ids = append(ids, id)
			}
		}
		return fmt.Sprintf("settlement indexed %d of the spec's %d asks", len(ids), count), len(ids) == count
	})
	return ids
}

// createdIssue is an issue a memory test created, and its primary document.
type createdIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

// createIssue creates an issue of the memory harness's project whose spec is spec, past the
// near-duplicate check its title would meet beside the others a test creates.
func (p *memoryServer) createIssue(t *testing.T, title, spec string) createdIssue {
	t.Helper()
	body, err := json.Marshal(map[string]any{"project": "MEM", "title": title, "spec": spec, "force": true})
	if err != nil {
		t.Fatalf("encode the issue: %v", err)
	}
	created := p.send(t, http.MethodPost, "/api/v1/issues", "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}})
	var issue createdIssue
	if created.status != http.StatusCreated || json.Unmarshal(created.body, &issue) != nil || issue.PrimaryArtifactID == "" {
		t.Fatalf("create the issue %q: status %d body %.300s", title, created.status, created.body)
	}
	return issue
}

// edit sends one edit operation to a document as a person does.
func (p *memoryServer) edit(t *testing.T, artifactID string, op map[string]any) response {
	t.Helper()
	answer, err := p.tryEdit(artifactID, op)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func (p *memoryServer) tryEdit(artifactID string, op map[string]any) (response, error) {
	body, err := json.Marshal(map[string]any{"ops": []map[string]any{op}})
	if err != nil {
		return response{}, fmt.Errorf("encode the edit: %w", err)
	}
	return p.trySend(http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}})
}

// text is a document's markdown, as GET .../text answers it.
func (p *memoryServer) text(t *testing.T, artifactID string) string {
	t.Helper()
	text, err := p.tryText(artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func (p *memoryServer) tryText(artifactID string) (string, error) {
	answer, err := p.trySend(http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", "", nil, http.Header{"X-Dispatch-User": {"alice"}})
	if err != nil {
		return "", err
	}
	var text struct{ Markdown string }
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &text) != nil {
		return "", fmt.Errorf("read the document's text: status %d body %.300s", answer.status, answer.body)
	}
	return text.Markdown, nil
}
