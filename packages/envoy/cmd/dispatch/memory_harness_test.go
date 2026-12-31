//go:build memory && testhooks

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
	"regexp"
	"runtime"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const memoryTestToken = "memory-test-token"
const memoryTestSigningKey = "memory-test-signing-key"

func init() { testHooksOff = os.Getenv(memoryTestServeEnv) == "1" }

type memoryHarness struct {
	database *store.Store
	issue    string
	env      []string
}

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

func requireMemoryLinux(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the memory tests read a server's resident memory from /proc")
	}
}

func (h *memoryHarness) waitForSettlement(t *testing.T, upload uploadResult) {
	t.Helper()
	if upload.status == http.StatusCreated {
		h.waitForSettled(t, upload.artifactID)
	}
}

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
			return "read the document's pending settlement: " + err.Error(), false, nil
		}
		if markedAt != nil {
			return "its settlement pending since " + markedAt.Format(time.RFC3339Nano), false, nil
		}
		return "no settlement pending", true, nil
	})
}

var collectedLine = regexp.MustCompile(`memory test: collection (\d+) found (\d+) bytes live at GOGC=(-?\d+)\n`)

type memoryServer struct {
	command    *exec.Cmd
	base       string
	output     *cmdtest.LockedBuffer
	exited     <-chan struct{}
	waitCtx    context.Context
	idle       int64
	readingCtx context.Context
	database   *store.Store
	writer     bool

	pid       int
	testName  string
	dbName    string
	gogc      string
	godebug   string
	startedAt time.Time
	startCPU  hostCPUTicks

	endMu   sync.Mutex
	readyAt time.Time
}

func (h *memoryHarness) start(t *testing.T) *memoryServer {
	t.Helper()
	server := h.launch(t)
	if err := server.awaitReady(t); err != nil {
		t.Fatal(err)
	}
	return server
}

func (h *memoryHarness) startWithBlockIndexLease(t *testing.T) *memoryServer {
	t.Helper()
	started := time.Now()
	release, err := tryHoldBlockIndexLease(testwait.Context(t), t.Name(), h.database.Pool, func() string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	acquired := time.Now()
	var ready, observed time.Time
	defer func() {
		releasing := time.Now()
		if err := release(); err != nil {
			t.Error(err)
		}
		if !observed.IsZero() {
			t.Logf("headings lease phases acquire=%.6fs boot=%.6fs observe=%.6fs release=%.6fs",
				acquired.Sub(started).Seconds(), ready.Sub(acquired).Seconds(), observed.Sub(ready).Seconds(), time.Since(releasing).Seconds())
		}
	}()
	server := h.start(t)
	ready = time.Now()
	if err := server.waitForBlockedIndexAttempt(0, time.Time{}); err != nil {
		t.Fatalf("the periodic block-index worker's first attempt: %v", err)
	}
	observed = time.Now()
	return server
}

func (h *memoryHarness) startWriter(t *testing.T, env ...string) *memoryServer {
	t.Helper()
	server := h.launch(t, append([]string{"GOGC=100"}, env...)...)
	server.writer = true
	if err := server.awaitReady(t); err != nil {
		t.Fatal(err)
	}
	return server
}

// startIndexWokenWriter is startWriter with the block-index worker run on wake
// (DISPATCH_TEST_BLOCK_INDEX_WAKE, as twobuild_excerpts_test.go wakes it), so unindexed can wake
// the worker while the harness holds the block-index lease and see the lease turn that attempt
// away. The worker still runs its boot pass and each due pass; a wake adds an attempt.
func (h *memoryHarness) startIndexWokenWriter(t *testing.T) *memoryServer {
	t.Helper()
	return h.startWriter(t, blockIndexWakeSetting+"=1")
}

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
		"GOGC=25",
		memoryTestCollectEnv + "=1",
	}
	command.Env = append(command.Env, h.env...)
	command.Env = append(command.Env, env...)
	held.Pass(command, "DISPATCH_LISTEN_FD")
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
		command:    command,
		base:       "http://127.0.0.1:" + port,
		output:     process.Output,
		exited:     process.Exited,
		database:   h.database,
		waitCtx:    waitCtx,
		readingCtx: testwait.ReadingContext(t),
		pid:        pid,
		testName:   t.Name(),
		dbName:     dbConfig.ConnConfig.Database,
		godebug:    "none",
		startedAt:  startedAt,
		startCPU:   startCPU,
	}
	for _, entry := range command.Env {
		if value, ok := strings.CutPrefix(entry, "GOGC="); ok {
			server.gogc = value
		} else if value, ok := strings.CutPrefix(entry, "GODEBUG="); ok {
			server.godebug = value
		}
	}
	t.Cleanup(func() { server.stop(t) })
	return server
}

func (p *memoryServer) awaitReady(t *testing.T) error {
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
	collected, _, _, err := p.tryCollect()
	if err != nil {
		return err
	}
	idle, err := p.tryResident("VmRSS")
	if err != nil {
		return err
	}
	p.idle = idle
	p.endMu.Lock()
	p.readyAt = time.Now()
	bootGC := p.gogc
	p.gogc = strconv.Itoa(collected.gcPercent)
	p.endMu.Unlock()
	t.Logf("memory server start: pid=%d test=%s db=%s healthz=%s idle=%dMiB gogc=%d godebug=%s boot_gc_pct=%s", p.pid, p.testName, p.dbName, healthzDur.Round(time.Millisecond), p.idle>>20, collected.gcPercent, p.godebug, bootGC)
	return nil
}

type collection struct {
	number    int
	live      int64
	gcPercent int
}

type owedBeforeStart struct {
	documents   int
	items       int
	itemBlocks  int
	texts       int
	settlements int
}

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

func (h *memoryHarness) drainBeforeStart(t *testing.T, port string) {
	t.Helper()
	documents, items, itemBlocks, texts := h.drainOwed(t, "http://127.0.0.1:"+port, nil)
	t.Logf("block index before start (%s): indexed %d documents, %d items, %d item blocks, %d texts; owed %d",
		t.Name(), documents, items, itemBlocks, texts, 0)
}

func (h *memoryHarness) drainAfterSnapshotBuild(t *testing.T, origin string, documentIndexSlot chan struct{}) {
	t.Helper()
	began := time.Now()
	documents, items, itemBlocks, texts := h.drainOwed(t, origin, documentIndexSlot)
	t.Logf("block index after a snapshot build (%s): indexed %d documents, %d items, %d item blocks, %d texts in %s",
		t.Name(), documents, items, itemBlocks, texts, time.Since(began))
}

func (h *memoryHarness) drainOwed(t *testing.T, origin string, documentIndexSlot chan struct{}) (documents, items, itemBlocks, texts int) {
	t.Helper()
	owed := h.readOwed(t)
	if owed.settlements+owed.documents+owed.items+owed.itemBlocks+owed.texts == 0 {
		return 0, 0, 0, 0
	}
	service := docs.New(docs.Deps{
		Store: h.database, Events: events.NewBroker(), Origins: text.NewOrigins(origin),
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
		IssueSettleBudget:     testwait.UntilGiveUp(t),
	})
	defer service.Shutdown(context.Background())
	if owed.settlements > 0 {
		h.settleOwed(t, service)
	}
	if owed.documents+owed.items+owed.itemBlocks+owed.texts > 0 {
		if owed.documents == 0 {
			documentIndexSlot = nil
		}
		documents, items, itemBlocks, texts = h.writeOwedBlockIndex(t, service, documentIndexSlot)
	}
	left := h.readOwed(t)
	remaining := left.settlements + left.documents + left.items + left.itemBlocks + left.texts
	if remaining != 0 {
		t.Fatalf("after the drain (%s) the database still owes %d documents a block index, %d items, %d item blocks, %d texts and %d settlements, which nothing in this process can clear",
			t.Name(), left.documents, left.items, left.itemBlocks, left.texts, left.settlements)
	}
	return documents, items, itemBlocks, texts
}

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

func (h *memoryHarness) writeOwedBlockIndex(t *testing.T, service *docs.Service, documentIndexSlot chan struct{}) (documents, items, itemBlocks, texts int) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	if documentIndexSlot != nil {
		queued := time.Now()
		testwait.Receive(t, "the owed document block index slot", documentIndexSlot)
		began := time.Now()
		defer func() {
			t.Logf("owed document block index ended after %s", time.Since(began))
			documentIndexSlot <- struct{}{}
		}()
		t.Logf("owed document block index started after %s waiting for the slot", began.Sub(queued))
	}
	var cursors docs.BlockIndexCursors
	liveAheadTicks := 0
	owed := lazyText(func() string {
		names, err := h.owedDocumentNames(reading)
		if err != nil {
			return err.Error()
		}
		return strings.Join(names, "; ")
	})
	testwait.Until(t, "the drain to leave no document, item, item block or text owed a block index", func() (withOutput[string], bool) {
		tick, err := service.ReconcileBlockIndex(reading, cursors, nil)
		if err != nil {
			if reading.Err() == nil {
				t.Fatalf("write the block index a starting server would write: %v; the documents owed one: %s", err, owed)
			}
			return readWith(fmt.Sprintf("write the block index a starting server would write: %v; the documents owed one:", err), owed), false
		}
		cursors = tick.Cursor
		documents += tick.Documents
		items += tick.Items
		itemBlocks += tick.ItemBlocks
		texts += tick.Texts
		indexed := tick.Documents + tick.Items + tick.ItemBlocks + tick.Texts
		if tick.OwedDocuments+tick.OwedItems+tick.OwedItemBlocks+tick.OwedTexts == 0 {
			return withOutput[string]{}, true
		}
		if indexed == 0 && tick.LiveAhead > 0 {
			liveAheadTicks++
			if liveAheadTicks > 1 {
				t.Fatalf("the block index is owed documents whose stored text is ahead of their latest version, which nothing in this test process settles: %s", owed)
			}
		} else {
			liveAheadTicks = 0
		}
		return readWith(fmt.Sprintf("the block index is still owed %d documents, %d items, %d item blocks and %d texts:",
			tick.OwedDocuments, tick.OwedItems, tick.OwedItemBlocks, tick.OwedTexts), owed), false
	})
	return documents, items, itemBlocks, texts
}

func (h *memoryHarness) owedDocumentNames(ctx context.Context) ([]string, error) {
	rows, err := h.database.Pool.Query(ctx, `
		select owed.artifact_id::text, pending.marked_at
		from document_block_versions owed
		left join doc_settlements_pending pending on pending.artifact_id = owed.artifact_id
		where owed.version is null
		order by owed.artifact_id
	`)
	if err != nil {
		return nil, fmt.Errorf("read the documents owed a block index: %w", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var artifactID string
		var markedAt *time.Time
		if err := rows.Scan(&artifactID, &markedAt); err != nil {
			return nil, fmt.Errorf("read a document owed a block index: %w", err)
		}
		if markedAt == nil {
			names = append(names, artifactID+" owing no settlement")
			continue
		}
		names = append(names, fmt.Sprintf("%s marked at %s", artifactID, markedAt.Format(time.RFC3339Nano)))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the documents owed a block index: %w", err)
	}
	return names, nil
}

func (p *memoryServer) stop(t *testing.T) {
	t.Helper()
	if err := p.tryEnd(t, false); err != nil {
		t.Fatal(err)
	}
}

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

func (p *memoryServer) endReadings() (served time.Duration, cpuSec, busyShare float64) {
	if !p.readyAt.IsZero() {
		served = time.Since(p.readyAt)
	}
	return served, readProcCPUSeconds(p.pid), cpuBusyShare(p.startCPU, readHostCPUTicks())
}

func procStatFields(pid int) ([][]byte, error) {
	path := "/proc/" + strconv.Itoa(pid) + "/stat"
	stat, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return nil, fmt.Errorf("%s has no start time (field 22): %s", path, stat)
	}
	return bytes.Fields(stat[end+1:]), nil
}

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
	return float64(utime+stime) / 100.0
}

type hostCPUTicks struct {
	total int64
	idle  int64
	ok    bool
}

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
			ticks.idle += value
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

func (p *memoryServer) tryCollect() (reported collection, asked, end int, err error) {
	asked = p.output.Len()
	if err := p.command.Process.Signal(syscall.SIGUSR1); err != nil {
		return collection{}, 0, 0, fmt.Errorf("ask the server for a collection: %w\n%s", err, p.outputTail())
	}
	err = waitForMemory(p.waitCtx, p.testName, "the server to report the collection it was asked for (is "+memoryTestCollectEnv+"=1 set?)", func() (string, bool, error) {
		logged := p.outputFrom(asked)
		if at := collectedLine.FindStringSubmatchIndex(logged); at != nil {
			number, err := strconv.Atoi(logged[at[2]:at[3]])
			if err != nil {
				return "", false, fmt.Errorf("read the collection's number %q: %w", logged[at[2]:at[3]], err)
			}
			live, err := strconv.ParseInt(logged[at[4]:at[5]], 10, 64)
			if err != nil {
				return "", false, fmt.Errorf("read the collection's live heap %q: %w", logged[at[4]:at[5]], err)
			}
			gcPercent, err := strconv.Atoi(logged[at[6]:at[7]])
			if err != nil {
				return "", false, fmt.Errorf("read the collection's GOGC %q: %w", logged[at[6]:at[7]], err)
			}
			reported, end = collection{number: number, live: live, gcPercent: gcPercent}, asked+at[1]
			return "", true, nil
		}
		select {
		case <-p.exited:
			return "", false, fmt.Errorf("the server exited before it reported the collection it was asked for:\n%s", p.outputTail())
		default:
		}
		return "what the server wrote since the ask: " + tailOf(logged), false, nil
	})
	return reported, asked, end, err
}

func (p *memoryServer) tryResident(field string) (int64, error) {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.pid))
	if err != nil {
		return 0, fmt.Errorf("read the server's memory (has it died?): %w\n%s", err, p.outputTail())
	}
	for line := range strings.Lines(string(status)) {
		key, value, _ := strings.Cut(line, ":")
		if key != field {
			continue
		}
		kibibytes, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(value), " kB"), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse %s %q: %w", field, value, err)
		}
		return kibibytes << 10, nil
	}
	return 0, fmt.Errorf("no %s in the server's status", field)
}

func (p *memoryServer) peakAboveIdle(t *testing.T, during func()) int64 {
	t.Helper()
	peak, err := p.measureWindow(residentPeakWindow, func() error { during(); return nil })
	if err != nil {
		reportMemoryWindowError(t, "", err)
		t.FailNow()
	}
	return peak
}

// unindexed runs during with the block-index lease held, so the server's block-index worker
// cannot index inside it. Before during, it wakes the worker and requires the worker to report
// that attempt skipped for the lease: a worker that took another lease, or none, would index
// inside the window at its next pass, and at the 30-second cadence that pass may never fall in
// the window, so the check after during would pass without the lease holding anything off.
func (p *memoryServer) unindexed(t *testing.T, during func()) {
	t.Helper()
	release, err := p.holdBlockIndexLease()
	if err != nil {
		reportMemoryWindowError(t, "", err)
		t.FailNow()
	}
	defer func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	}()
	if err := p.blockedIndexAttempt(); err != nil {
		t.Fatal(err)
	}
	opened := time.Now()
	written := p.output.Len()
	during()
	if err := noBlockIndexPass(p.outputFrom(written), opened); err != nil {
		t.Fatal(err)
	}
}

// The lines duty.Exclusive (duty/exclusive.go) writes for a leased attempt: skipped when the
// lease is held, ran after a pass under the lease.
const (
	indexLeaseSkipped = "dispatch duty: leased pass skipped"
	indexLeaseRan     = "dispatch duty: leased pass ran"
)

// blockedIndexAttempt wakes the block-index worker in a later log millisecond than the
// harness took the lease. A previous pass can still have output buffered in the pipe.
// The worker must report a timestamped skip. A pass it runs instead fails at once.
func (p *memoryServer) blockedIndexAttempt() error {
	written := p.output.Len()
	since := time.Now().Truncate(time.Millisecond).Add(time.Millisecond)
	timer := time.NewTimer(time.Until(since))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-p.waitCtx.Done():
		return fmt.Errorf("wait for the block-index wake's log timestamp: %w", p.waitCtx.Err())
	}
	if _, err := p.database.Pool.Exec(p.waitCtx, `select pg_notify($1, '')`, blockIndexTestWakeChannel); err != nil {
		return fmt.Errorf("wake the block-index worker: %w", err)
	}
	return p.waitForBlockedIndexAttempt(written, since)
}

func (p *memoryServer) waitForBlockedIndexAttempt(written int, since time.Time) error {
	return waitForMemory(p.waitCtx, p.testName, "the block-index worker to find its lease held", func() (string, bool, error) {
		logged := p.outputFrom(written)
		if line, found := blockIndexPassIn(logged, since); found {
			return "", false, fmt.Errorf("the block-index worker indexed while the harness held the %q lease, so the lease does not hold it off: %s", docs.BlockIndexLease, line)
		}
		if line, found := indexLeaseLineIn(logged, indexLeaseRan, since); found {
			return "", false, fmt.Errorf("the block-index worker ran a pass while the harness held the %q lease, so the lease does not hold it off: %s", docs.BlockIndexLease, line)
		}
		if _, found := indexLeaseLineIn(logged, indexLeaseSkipped, since); found {
			return "", true, nil
		}
		select {
		case <-p.exited:
			return "", false, fmt.Errorf("the server exited before its block-index worker tried a pass:\n%s", p.outputTail())
		default:
		}
		return "what the server wrote since the attempt began: " + tailOf(logged), false, nil
	})
}

// indexLeaseLineIn finds a lease outcome at or after since. A skip proves the worker
// saw the held lease only when its timestamp falls inside that window.
func indexLeaseLineIn(window, message string, since time.Time) (string, bool) {
	for _, line := range dispatchlog.EmbeddedServerLines(window) {
		if line.Message != message {
			continue
		}
		lease, _ := line.Field("lease")
		if lease != docs.BlockIndexLease && (message == indexLeaseSkipped || !strings.HasPrefix(lease, docs.BlockIndexLease)) {
			continue
		}
		stamp, err := parseLineTime(line)
		if err != nil && message == indexLeaseSkipped {
			continue
		}
		if err == nil && stamp.Before(since) {
			continue
		}
		return line.Raw, true
	}
	return "", false
}

func (p *memoryServer) tryPeakAboveIdle(during func() error) (int64, error) {
	if err := p.refuseWriter(); err != nil {
		return 0, err
	}
	opened := time.Now()
	if err := os.WriteFile(fmt.Sprintf("/proc/%d/clear_refs", p.pid), []byte("5"), 0); err != nil {
		return 0, fmt.Errorf("reset the server's peak memory: %w", err)
	}
	written := p.output.Len()
	operationErr := during()
	peak, err := p.tryResident("VmHWM")
	return peak - p.idle, errors.Join(operationErr, err, noBlockIndexPass(p.outputFrom(written), opened))
}

func (p *memoryServer) refuseWriter() error {
	if !p.writer {
		return nil
	}
	return fmt.Errorf("%s opens a measured window on a server started with startWriter, which runs at Go's default GOGC and takes no reading: start a measured server with start", p.testName)
}

func noBlockIndexPass(window string, opened time.Time) error {
	if line, found := blockIndexPassIn(window, opened); found {
		return fmt.Errorf("the server indexed blocks inside the measured window, so what it measured is that pass's memory: %s", line)
	}
	return nil
}

func blockIndexPassIn(window string, opened time.Time) (string, bool) {
	since := opened.Truncate(time.Millisecond)
	for _, line := range dispatchlog.EmbeddedServerLines(window) {
		if !strings.HasPrefix(line.Message, "dispatch: block index") {
			continue
		}
		if stamp, err := parseLineTime(line); err == nil && stamp.Before(since) {
			continue
		}
		return line.Raw, true
	}
	return "", false
}

func (p *memoryServer) holdBlockIndexLease() (func() error, error) {
	return tryHoldBlockIndexLease(p.waitCtx, p.testName, p.database.Pool, p.outputTail)
}

func reportMemoryWindowError(t *testing.T, name string, err error) {
	t.Helper()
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

func (p *memoryServer) trySend(method, path, contentType string, body io.Reader, header http.Header) (response, error) {
	return p.trySendWithin(p.waitCtx, method, path, contentType, body, header)
}

func (p *memoryServer) trySendWithin(ctx context.Context, method, path, contentType string, body io.Reader, header http.Header) (response, error) {
	request, err := http.NewRequestWithContext(ctx, method, p.base+path, body)
	if err != nil {
		return response{}, fmt.Errorf("build %s %s: %w", method, path, err)
	}
	request.Header = header
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	answer, err := http.DefaultClient.Do(request)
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

func (p *memoryServer) upload(t *testing.T, mode, issue, markdown string) uploadResult {
	t.Helper()
	result, err := p.tryUpload(mode, issue, markdown)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (p *memoryServer) tryUpload(mode, issue, markdown string) (uploadResult, error) {
	return p.tryUploadNamed(mode, issue, fmt.Sprintf("memory-%d.md", time.Now().UnixNano()), markdown)
}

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

func (p *memoryServer) loadOverWebsocket(t *testing.T, artifactID string) {
	t.Helper()
	if err := p.tryLoadOverWebsocket(artifactID); err != nil {
		t.Fatal(err)
	}
}

func (p *memoryServer) tryLoadOverWebsocket(artifactID string) error {
	written := p.output.Len()
	address := "ws" + strings.TrimPrefix(p.base, "http") + "/ws/doc/" + artifactID + "?" + schemapage.Query()
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	connection, answer, err := dialer.DialContext(p.waitCtx, address, http.Header{"X-Dispatch-User": {"alice"}})
	if err != nil {
		return fmt.Errorf("connect to the document's room: %w (%#v)", err, answer)
	}
	defer connection.Close()
	stop := context.AfterFunc(p.waitCtx, func() { _ = connection.Close() })
	defer stop()
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(0)
	})
	if err := connection.WriteMessage(gws.BinaryMessage, append(frame, ygsync.EncodeSyncStep1(crdt.New())...)); err != nil {
		return fmt.Errorf("ask the room for the document: %w", err)
	}
	if deadline, bounded := p.waitCtx.Deadline(); bounded {
		if err := connection.SetReadDeadline(deadline); err != nil {
			return fmt.Errorf("set the read deadline: %w", err)
		}
	}
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			return fmt.Errorf("read the room's answer: %w", err)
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
	if err := connection.Close(); err != nil {
		return fmt.Errorf("close the connection: %w", err)
	}
	return p.tryWaitForRequestLine(written, logLine(accesslog.Message, "route", "/ws/doc/{room}", "path", "/ws/doc/"+artifactID))
}

func (p *memoryServer) tryWaitForRequestLine(offset int, want lineWant) error {
	return waitForMemory(p.waitCtx, p.testName, "the server to log the request "+want.String(), func() (string, bool, error) {
		logged := p.outputFrom(offset)
		if want.in(logged) {
			return "", true, nil
		}
		select {
		case <-p.exited:
			return "", false, fmt.Errorf("the server exited before it logged the request %s:\n%s", want, p.outputTail())
		default:
		}
		return "what the server wrote since the request began: " + tailOf(logged), false, nil
	})
}

func (p *memoryServer) outputTail() string {
	return tailOf(p.output.String())
}

func tailOf(output string) string {
	if len(output) > 4000 {
		return output[len(output)-4000:]
	}
	return output
}

func (p *memoryServer) outputFrom(offset int) string {
	output := p.output.String()
	if offset >= len(output) {
		return ""
	}
	return output[offset:]
}

func coldPeaks(t *testing.T, name, run string, writes memoryTemplate[createdIssue]) {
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
	coldReadSchedule(t, group, name, run, &writes.built, textDB, artifactID, edit)
	peak := edit.peak
	t.Logf("%s: a cold one-word edit answered %d, %d MiB above idle", name, answer.status, peak>>20)
	if answer.status != http.StatusOK {
		t.Errorf("%s: a cold one-word edit answered %d %.300s, want 200", name, answer.status, answer.body)
	}
	if peak > requestMemoryBound {
		t.Errorf("%s: a cold one-word edit held %d MiB above idle, want at most %d MiB", name, peak>>20, requestMemoryBound>>20)
	}
}

func coldReadSchedule(t *testing.T, group *memoryWindowGroup, name, key string, from *storetest.Built, textDB *memoryHarness, artifactID string, edit *memoryWindow) {
	t.Helper()
	text := &memoryWindow{
		name: "text read", harness: textDB, kill: true,
		during: func(p *memoryServer) error { return p.tryGet("/api/v1/artifacts/" + artifactID + "/text") },
	}
	group.start(text)
	afterWebsocket := memorySnapshot(t, "after websocket "+key, from, func(t *testing.T, h *memoryHarness) struct{} {
		server := h.start(t)
		peak := server.peakAboveIdle(t, func() { server.loadOverWebsocket(t, artifactID) })
		recordColdRead(t, name, "websocket load", peak)
		server.stop(t)
		return struct{}{}
	})
	fourDB, _ := afterWebsocket.open(t)
	edit.harness, _ = afterWebsocket.open(t)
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

func recordColdRead(t *testing.T, name, coldName string, peak int64) {
	t.Helper()
	t.Logf("%s: a cold %s, %d MiB above idle", name, coldName, peak>>20)
	if peak > requestMemoryBound {
		t.Errorf("%s: a cold %s held %d MiB above idle, want at most %d MiB", name, coldName, peak>>20, requestMemoryBound>>20)
	}
}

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
	group.Wait()
	return errors.Join(failures...)
}

func (p *memoryServer) blockAsks(t *testing.T, issueKey string, count int) []string {
	t.Helper()
	var ids []string
	testwait.Until(t, fmt.Sprintf("settlement to index the %d asks of %s's spec", count, issueKey), func() (string, bool) {
		answer, err := p.trySendWithin(p.readingCtx, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks?state=all", "", nil, http.Header{"X-Dispatch-User": {"alice"}})
		if err != nil {
			return err.Error(), false
		}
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

type createdIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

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
