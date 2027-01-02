//go:build !race && testhooks

package documents_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/docstest"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
)

type editPhase string

const (
	beforeTheLock  editPhase = "before the lock"
	underTheLock   editPhase = "under the lock"
	afterTheCommit editPhase = "after the commit"
)

const (
	workDecode   = string(docs.StoredDecode)
	workRender   = string(docs.StoredRender)
	workBlock    = "block"
	workReadBack = "read-back"
	workLoad     = "load"
	workCopy     = "copy"
)

type editStatement struct {
	sql   string
	own   bool
	phase editPhase
	took  time.Duration
}

type editWork struct {
	kind  string
	bytes int
	phase editPhase
}

type editRequestKey struct{}

type editStatementKey struct{}

type editTrace struct {
	lockKey         string
	before, between func()

	mu         sync.Mutex
	phase      editPhase
	began      bool
	decoded    bool
	ranBetween bool
	aside      bool
	asideFor   time.Duration
	conn       *pgx.Conn
	granted    time.Time
	committed  time.Time
	statements []editStatement
	work       []editWork
}

func (e *editTrace) counts(kind string, bytes int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.aside {
		return
	}
	e.decoded = e.decoded || kind == workDecode
	e.work = append(e.work, editWork{kind: kind, bytes: bytes, phase: e.phase})
}

func (e *editTrace) holdsTheLock() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.phase == underTheLock
}

func (e *editTrace) begins() {
	e.mu.Lock()
	var acts []func()
	if e.phase == beforeTheLock {
		if !e.began && e.before != nil {
			acts = append(acts, e.before)
		}
		if e.decoded && !e.ranBetween && e.between != nil {
			acts = append(acts, e.between)
			e.ranBetween = true
		}
		e.began = true
	}
	e.aside = e.aside || len(acts) > 0
	e.mu.Unlock()
	if len(acts) == 0 {
		return
	}
	start := time.Now()
	for _, act := range acts {
		act()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asideFor += time.Since(start)
	e.aside = false
}

func (e *editTrace) grants(conn *pgx.Conn, args []any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.phase != beforeTheLock || len(args) < 2 {
		return
	}
	if keys, ok := args[1].([]string); ok && slices.Contains(keys, e.lockKey) {
		e.phase, e.conn, e.granted = underTheLock, conn, time.Now()
	}
}

func (e *editTrace) ends(conn *pgx.Conn, statement editStatement, err error) {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.aside {
		return
	}
	statement.phase = e.phase
	e.statements = append(e.statements, statement)
	if statement.own && statement.sql == "commit" && err == nil && e.phase == underTheLock && conn == e.conn {
		e.phase, e.committed = afterTheCommit, now
	}
}

type editTracer struct{ current atomic.Pointer[editTrace] }

type tracedEditStatement struct {
	trace *editTrace
	sql   string
	own   bool
	last  *time.Time
}

func (tr *editTracer) starts(ctx context.Context, sql string) context.Context {
	trace := tr.current.Load()
	if trace == nil {
		return ctx
	}
	own := ctx.Value(editRequestKey{}) == trace
	if own && strings.HasPrefix(sql, "begin") {
		trace.begins()
	}
	start := time.Now()
	return context.WithValue(ctx, editStatementKey{}, tracedEditStatement{trace: trace, sql: sql, own: own, last: &start})
}

func (tr *editTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return tr.starts(ctx, data.SQL)
}

func (tr *editTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if traced, ok := ctx.Value(editStatementKey{}).(tracedEditStatement); ok {
		traced.trace.ends(conn, editStatement{sql: traced.sql, own: traced.own, took: time.Since(*traced.last)}, data.Err)
	}
}

func (tr *editTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return tr.starts(ctx, "")
}

func (tr *editTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	traced, ok := ctx.Value(editStatementKey{}).(tracedEditStatement)
	if !ok {
		return
	}
	now := time.Now()
	traced.trace.ends(conn, editStatement{sql: data.SQL, own: traced.own, took: now.Sub(*traced.last)}, data.Err)
	*traced.last = now
	if traced.own && data.Err == nil && tookOwnerLock(data) {
		traced.trace.grants(conn, data.Args)
	}
}

func tookOwnerLock(data pgx.TraceBatchQueryData) bool {
	return data.SQL == store.OwnerLockStatement || data.SQL == store.OwnerTryStatement && data.CommandTag.RowsAffected() > 0
}

func (tr *editTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func applyState(t *testing.T, doc *crdt.Doc, state []byte) {
	t.Helper()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("decode a stored state: %v", err)
	}
}

func decodedState(t *testing.T, state []byte) *crdt.Doc {
	t.Helper()
	doc := crdt.New(crdt.WithFormatCleanup(false))
	applyState(t, doc, state)
	return doc
}

func treeOf(t *testing.T, doc *crdt.Doc) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ReadForRendering(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read a stored document: %v", err)
	}
	return tree
}

type editedDocument struct{ issue, id string }

type editServer struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	served    *api.ServerForTest
	stop      func()
}

const (
	editProject = "EDIT"
	shortSpec   = "The issue of an edited document."
)

func newEditServer(t *testing.T, database *store.Store, tracer pgx.QueryTracer, customize ...func(*testserver.TestServerOptions)) *editServer {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
	options := testserver.TestServerOptions{
		Store: database, Tracer: tracer, Settle: apitest.PastTheRun, Logger: quiet,
		DocsTestOptions: apitest.DocsTestOptions{
			DocumentSocket: true, LeavesOwedSettlements: true, DocumentLogger: quiet,
		},
		GraphTestOptions: testserver.GraphTestOptions{GraphExcerptLogs: quiet},
	}
	for _, change := range customize {
		change(&options)
	}
	handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
	testcleanup.Add(t, stop)
	return &editServer{handler: handler, database: database, documents: deps.Docs.(*docs.Service), served: served, stop: stop}
}

func (s *editServer) issue(t *testing.T, title, spec string) string {
	t.Helper()
	apitest.SeedExec(t, s.database, "the project of the edited documents",
		`insert into projects (key, name, default_assignee) values ($1, 'Edits', 'alice') on conflict do nothing`, editProject)
	response := apitest.DispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": editProject, "title": title, "spec": spec, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Issue](t, response).Key
}

func (s *editServer) upload(t *testing.T, name, markdown string) editedDocument {
	t.Helper()
	issue := s.issue(t, "The issue of "+name, shortSpec)
	return editedDocument{issue: issue, id: testserver.UploadIssueDocument(t, s.handler, issue, name, markdown).ID}
}

func (s *editServer) named(t *testing.T, name string) editedDocument {
	t.Helper()
	return s.found(t, name, `select issue_key, id from artifacts where name = $1`)
}

func (s *editServer) found(t *testing.T, name, query string) editedDocument {
	t.Helper()
	var document editedDocument
	if err := s.database.Pool.QueryRow(context.Background(), query, name).Scan(&document.issue, &document.id); err != nil {
		t.Fatalf("find the document %s: %v", name, err)
	}
	return document
}

func (s *editServer) index(t *testing.T) {
	t.Helper()
	const ticks = 20
	for range ticks {
		tick, err := s.documents.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("write the block index: %v", err)
		}
		if tick.Documents == 0 {
			return
		}
	}
	t.Fatalf("the block index is still owed after %d ticks of its pass", ticks)
}

func (s *editServer) indexOwed(t *testing.T, document editedDocument) bool {
	t.Helper()
	return apitest.CountRows(t, s.database, `
		select count(*) from document_block_versions
		where artifact_id = $1 and (version is null or store_owed_at is not null)
	`, document.id) > 0
}

func (s *editServer) stored(t *testing.T, document editedDocument) []byte {
	t.Helper()
	loaded, err := docs.NewPgVersioned(s.database).Load(context.Background(), document.id)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	return loaded.Update
}

func (s *editServer) storedBytes(t *testing.T, document editedDocument) int {
	t.Helper()
	return int(apitest.CountRows(t, s.database, `select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1`, document.id))
}

func (s *editServer) replaceStored(t *testing.T, document editedDocument, state []byte) {
	t.Helper()
	apitest.SeedExec(t, s.database, "the document's stored state", `
		with head as (select max(version) as version from doc_updates where artifact_id = $1),
		older as (delete from doc_updates using head where artifact_id = $1 and doc_updates.version < head.version)
		update doc_updates set update = $2 from head where artifact_id = $1 and doc_updates.version = head.version
	`, document.id, state)
	if err := s.documents.Evict(context.Background(), document.id); err != nil {
		t.Fatalf("evict the document whose stored state was replaced: %v", err)
	}
	if stored := s.storedBytes(t, document); stored != len(state) {
		t.Fatalf("the document stores %d bytes after its state was replaced by one of %d", stored, len(state))
	}
}

func emptyKeyColumns(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Dedicated(ctx, "edit-time-empty-columns")
	if err != nil {
		t.Fatalf("connect to empty the key columns: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select tgrelid::regclass::text from pg_trigger where tgname = 'zz_row_security_stamp_unfilled' and tgparentid = 0`)
		if err != nil {
			return err
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, table := range tables {
			columns := store.RowSecurityClasses.KeyColumns(table)
			if store.RowSecurityClasses[table].HasTargets() {
				columns = append(columns, "copied_project_keys", "copied_owner_required", "copied_parties")
			}
			if _, err := tx.Exec(ctx, "update "+table+" set "+strings.Join(columns, " = null, ")+" = null"); err != nil {
				return fmt.Errorf("empty %s: %w", table, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("empty the key columns: %v", err)
	}
	if _, err := conn.Exec(ctx, "vacuum (analyze)"); err != nil {
		t.Fatalf("vacuum after emptying the key columns: %v", err)
	}
	var documents, blocks int
	if err := conn.QueryRow(ctx, `
		select (select count(*) from artifacts where subject_project is not null or owner is not null),
			(select count(*) from document_blocks where project_key is not null or owner is not null)
	`).Scan(&documents, &blocks); err != nil {
		t.Fatalf("count the filled key columns: %v", err)
	}
	if documents+blocks != 0 {
		t.Fatalf("%d documents and %d blocks still have their keys", documents, blocks)
	}
}

func dropStatistics(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		delete from pg_statistic s using pg_class c where c.oid = s.starelid and c.relnamespace = 'public'::regnamespace
	`); err != nil {
		t.Fatalf("drop the statistics of the tables: %v", err)
	}
	var kept int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from pg_stats where schemaname = 'public'`).Scan(&kept); err != nil {
		t.Fatalf("count the statistics that are left: %v", err)
	}
	if kept != 0 {
		t.Fatalf("%d columns still have statistics", kept)
	}
}

func (s *editServer) head(document editedDocument) (int64, error) {
	var head int64
	err := s.database.Pool.QueryRow(context.Background(),
		`select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, document.id).Scan(&head)
	return head, err
}

func (s *editServer) guard(t *testing.T, document editedDocument, place editPlace) []model.EditBlockPrecondition {
	t.Helper()
	token := place.unlistedToken
	for _, block := range apitest.ReadDocumentPreconditionBlocks(t, s.handler, document.id) {
		if block.ID == place.block {
			token = block.Token
		}
	}
	if token == "" {
		t.Fatalf("the document lists no block %s to guard", place.block)
	}
	return []model.EditBlockPrecondition{{ID: place.block, Token: token}}
}

func (s *editServer) blockWith(t *testing.T, document editedDocument, text string) string {
	t.Helper()
	for _, block := range treeOf(t, decodedState(t, s.stored(t, document))).Children {
		if strings.Contains(pmdoc.TextContent(block), text) {
			return block.ID()
		}
	}
	t.Fatalf("the stored document has no block with the text %q", text)
	return ""
}

var quotedDocumentText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

func (s *editServer) send(t *testing.T, ctx context.Context, document editedDocument, ops []model.EditOp, guard []model.EditBlockPrecondition) error {
	t.Helper()
	body := map[string]any{"actor": apitest.SessionActor(), "ops": ops}
	if len(guard) > 0 {
		body["precondition"] = map[string]any{"blocks": guard}
	}
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/artifacts/"+document.id+"/edits", body, "").WithContext(ctx)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	s.handler.ServeHTTP(response, request)
	var answer struct {
		Code            string          `json:"code"`
		Error           string          `json:"error"`
		Mismatches      json.RawMessage `json:"mismatches"`
		UnguardedBlocks json.RawMessage `json:"unguarded_blocks"`
		Changed         bool            `json:"changed"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		return fmt.Errorf("the edit was answered %d with no JSON object: %w", response.Code, err)
	}
	if response.Code != http.StatusOK {
		return fmt.Errorf("the edit was answered %d %s: %s; mismatches=%s unguarded_blocks=%s", response.Code, answer.Code,
			quotedDocumentText.ReplaceAllString(answer.Error, `"…"`), answer.Mismatches, answer.UnguardedBlocks)
	}
	if !answer.Changed {
		return errors.New("the edit changed nothing")
	}
	return nil
}

type editRig struct {
	*editServer
	second *editServer
	tracer *editTracer
	edits  map[*pgx.Conn]int
}

func newServerEditRig(t *testing.T, database *store.Store, customize ...func(*testserver.TestServerOptions)) *editRig {
	t.Helper()
	tracer := &editTracer{}
	return newEditRigOn(newEditServer(t, database, tracer, customize...), newEditServer(t, database, nil, customize...), tracer)
}

func newEditRigOn(server, second *editServer, tracer *editTracer) *editRig {
	return &editRig{editServer: server, second: second, tracer: tracer, edits: make(map[*pgx.Conn]int)}
}

func newEditRig(t *testing.T, database *store.Store, customize ...func(*testserver.TestServerOptions)) *editRig {
	t.Helper()
	rig := newServerEditRig(t, database, customize...)
	rig.tracer.countsWork(t)
	return rig
}

func (tr *editTracer) counts(kind string, bytes int) {
	if trace := tr.current.Load(); trace != nil {
		trace.counts(kind, bytes)
	}
}

func (tr *editTracer) countsWork(t *testing.T) {
	t.Helper()
	testcleanup.Add(t, docs.CountStoredWorkForTest(func(work docs.StoredWork) { tr.counts(string(work.Kind), work.Bytes) }))
	testcleanup.Add(t, pmdoc.CountBlockWorkForTest(func(bytes int) { tr.counts(workBlock, bytes) }))
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { tr.counts(workReadBack, bytes) }))
}

type silentOwner struct {
	roombus.Transport
	asked atomic.Int64
}

func newSilentOwner() *silentOwner { return &silentOwner{Transport: roombus.Unreachable()} }

func (o *silentOwner) joins(options *testserver.TestServerOptions) { options.Rooms = o }

func (o *silentOwner) owns(t *testing.T, database *store.Store, document editedDocument) {
	t.Helper()
	apitest.SeedExec(t, database, "the server that owns the document and answers nothing", `
		insert into doc_room_state (artifact_id, owner, owner_fence) values ($1, $2, 1)
		on conflict (artifact_id) do update set owner = excluded.owner, owner_fence = doc_room_state.owner_fence + 1
	`, document.id, uuid.NewString())
}

func (o *silentOwner) Request(ctx context.Context, subject string, _ []byte, _ envoybus.QueueBound, _ func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
	if strings.HasSuffix(subject, "."+string(roombus.KindOwner)) {
		o.asked.Add(1)
	}
	<-ctx.Done()
	return envoybus.Replies{}, ctx.Err()
}

var errEditLoadedNothingBefore = errors.New("the edit had loaded nothing before the lock, so nothing can act between the load and the lock")

type editRequest struct {
	ops             []model.EditOp
	guard           []model.EditBlockPrecondition
	before, between func()
}

type timedEdit struct {
	granted       time.Time
	hold, request time.Duration
	statements    []editStatement
	work          []editWork

	onItsConnection int
}

func (e timedEdit) bytes(kind string, phases ...editPhase) int {
	total := 0
	for _, work := range e.work {
		if work.kind == kind && slices.Contains(phases, work.phase) {
			total += work.bytes
		}
	}
	return total
}

func (e timedEdit) times(kind string, phase editPhase) int {
	times := 0
	for _, work := range e.work {
		if work.kind == kind && work.phase == phase {
			times++
		}
	}
	return times
}

func (e timedEdit) allBytes(kind string) int {
	return e.bytes(kind, beforeTheLock, underTheLock, afterTheCommit)
}

func (e timedEdit) loadedBeforeTheLock() bool { return e.bytes(workDecode, beforeTheLock) > 0 }

func (e timedEdit) ownStatements(phase editPhase) []string {
	var statements []string
	for _, statement := range e.statements {
		if statement.own && statement.phase == phase {
			statements = append(statements, statement.sql)
		}
	}
	return statements
}

func (r *editRig) try(t *testing.T, document editedDocument, edit editRequest) (timedEdit, error) {
	t.Helper()
	trace := &editTrace{
		lockKey: store.IssueOwner(document.issue).LockKey(), before: edit.before, between: edit.between, phase: beforeTheLock,
	}
	if !r.tracer.current.CompareAndSwap(nil, trace) {
		return timedEdit{}, errors.New("the rig times one edit at a time, and one is running")
	}
	defer r.tracer.current.Store(nil)
	start := time.Now()
	err := r.send(t, context.WithValue(context.Background(), editRequestKey{}, trace), document, edit.ops, edit.guard)
	took := time.Since(start)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	switch {
	case err != nil:
		return timedEdit{}, err
	case trace.phase != afterTheCommit:
		return timedEdit{}, fmt.Errorf("the edit was answered, and the trace ends %s of %s", trace.phase, trace.lockKey)
	case edit.between != nil && !trace.ranBetween:
		return timedEdit{}, errEditLoadedNothingBefore
	}
	r.edits[trace.conn]++
	return timedEdit{
		granted: trace.granted, hold: trace.committed.Sub(trace.granted), request: took - trace.asideFor,
		statements: trace.statements, work: trace.work, onItsConnection: r.edits[trace.conn],
	}, nil
}

func (r *editRig) edit(t *testing.T, document editedDocument, edit editRequest) timedEdit {
	t.Helper()
	timed, err := r.try(t, document, edit)
	if err != nil {
		t.Fatal(err)
	}
	return timed
}

func (r *editRig) editBehindAnother(t *testing.T, document editedDocument, edit editRequest) (timed timedEdit, released time.Time) {
	t.Helper()
	ctx := context.Background()
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
	if err := store.LockOwner(ctx, holder, store.IssueOwner(document.issue)); err != nil {
		t.Fatal(err)
	}
	answered := r.sends(t, document, edit)
	if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, r.database, "the edit", answered); ended {
		t.Fatalf("the edit ended (%v) while another transaction held its issue's lock", early.err)
	}
	released = time.Now()
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the issue's lock: %v", err)
	}
	got := testwait.Receive(t, "the edit's answer once the lock is released", answered)
	if got.err != nil {
		t.Fatal(got.err)
	}
	return got.edit, released
}

type editAnswer struct {
	edit timedEdit
	err  error
}

func (r *editRig) sends(t *testing.T, document editedDocument, edit editRequest) <-chan editAnswer {
	t.Helper()
	answered := make(chan editAnswer, 1)
	go func() {
		timed, err := r.try(t, document, edit)
		answered <- editAnswer{edit: timed, err: err}
	}()
	return answered
}

func (r *editRig) writes(t *testing.T, document editedDocument, ops ...model.EditOp) func() {
	return func() {
		before, err := r.second.head(document)
		if err != nil {
			t.Errorf("read the document's head before the write in between: %v", err)
			return
		}
		if err := r.second.send(t, context.Background(), document, ops, nil); err != nil {
			t.Errorf("the write in between: %v", err)
			return
		}
		if after, err := r.second.head(document); err != nil || after == before {
			t.Errorf("the write in between left the document's head at %d (%v)", after, err)
		}
	}
}

const editPageEnv = "DISPATCH_TEST_EDIT_PAGE"

const editPageOpen = "the page holds the document's socket"

type editPage struct {
	URL      string `json:"url"`
	Document string `json:"document"`
}

func servesEditPage(t *testing.T) bool {
	t.Helper()
	encoded := os.Getenv(editPageEnv)
	if encoded == "" {
		return false
	}
	var page editPage
	if err := json.Unmarshal([]byte(encoded), &page); err != nil {
		t.Fatalf("decode %s: %v", editPageEnv, err)
	}
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := docstest.Dial(t, page.URL+"?schema_version="+version+"&schema_creatable="+strconv.Itoa(pmdoc.SchemaCreatable()), http.Header{"X-Dispatch-User": {"alice"}}, page.Document, crdt.New())
	testcleanup.Add(t, peer.Close)
	if scope, err := peer.Authenticate(version, math.MaxInt64); err != nil || scope != "read-write" {
		t.Fatalf("the page's socket is answered the scope %q (%v), want read-write", scope, err)
	}
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	testwait.Receive(t, "the room's document", peer.Answers)
	if _, err := fmt.Println(editPageOpen); err != nil {
		t.Fatalf("say that the page is open: %v", err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatalf("wait for the page's end: %v", err)
	}
	return true
}

func (r *editRig) openPage(t *testing.T, document editedDocument) (closePage func()) {
	t.Helper()
	if os.Getenv(editPageEnv) != "" {
		t.Fatal("the process of a page opens no page: its test returns first where servesEditPage answers true")
	}
	socket := httptest.NewServer(http.HandlerFunc(r.documents.ServeHTTP))
	testcleanup.Add(t, socket.Close)
	encoded, err := json.Marshal(editPage{URL: "ws" + strings.TrimPrefix(socket.URL, "http") + "/ws/doc/" + document.id, Document: document.id})
	if err != nil {
		t.Fatalf("encode the page: %v", err)
	}
	root, _, _ := strings.Cut(t.Name(), "/")
	page := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^"+root+"$", "-test.v", "-test.timeout=2h")
	page.Env = append(os.Environ(), editPageEnv+"="+string(encoded))
	var failed bytes.Buffer
	page.Stderr = &failed
	end, err := page.StdinPipe()
	if err != nil {
		t.Fatalf("open the page's input: %v", err)
	}
	output, err := page.StdoutPipe()
	if err != nil {
		t.Fatalf("open the page's output: %v", err)
	}
	if err := page.Start(); err != nil {
		t.Fatalf("start the page: %v", err)
	}
	opened, said := make(chan bool, 1), make(chan string, 1)
	go func() {
		var lines strings.Builder
		for scanner := bufio.NewScanner(output); scanner.Scan(); {
			if strings.HasSuffix(scanner.Text(), editPageOpen) {
				opened <- true
			}
			fmt.Fprintln(&lines, scanner.Text())
		}
		close(opened)
		said <- lines.String()
	}()
	ended := sync.OnceValue(func() error {
		_ = end.Close()
		output := <-said
		if err := page.Wait(); err != nil {
			return fmt.Errorf("the page's process: %w\n%s%s", err, output, &failed)
		}
		return nil
	})
	testcleanup.Add(t, func() { _ = ended() })
	if !testwait.Receive(t, "the page to hold the document's socket", opened) {
		t.Fatalf("the page ended before it held the document's socket: %v", ended())
	}
	return func() {
		if err := ended(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestARowIsJudgedByItsMedianAndItsLimits(t *testing.T) {
	t.Parallel()
	const within, overHold, overRequest = 500 * time.Millisecond, 1100 * time.Millisecond, 1900 * time.Millisecond
	for name, test := range map[string]struct {
		situation        string
		hold, request    []time.Duration
		missed, unjudged int
	}{
		"within both limits":            {situationNone, []time.Duration{within, within, within}, []time.Duration{within, within, within}, 0, 0},
		"one slow run of three":         {situationNone, []time.Duration{within, overHold, within}, []time.Duration{within, overRequest, within}, 0, 0},
		"a median hold that is over":    {situationNone, []time.Duration{overHold, within, overHold}, []time.Duration{overHold, within, overHold}, 1, 0},
		"a median request that is over": {situationNone, []time.Duration{within, within, within}, []time.Duration{overRequest, within, overRequest}, 1, 0},
		"a silent owner's limits":       {situationSilent, []time.Duration{overHold, overHold, overHold}, []time.Duration{overRequest, overRequest, overRequest}, 0, 0},
		"over a silent owner's limits":  {situationSilent, []time.Duration{2 * overHold, 2 * overHold, 2 * overHold}, []time.Duration{overRequest, overRequest, overRequest}, 1, 0},
		"a run too few":                 {situationNone, []time.Duration{overHold, overHold}, []time.Duration{overRequest, overRequest}, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cell := editCell{"prose", editChange, test.situation}
			measure := &editTimeMeasure{runs: 3, cells: []editCell{cell}, times: map[editCell][]editTimes{cell: {{hold: test.hold, request: test.request}}}}
			if missed, unjudged := measure.printMedians(); missed != test.missed || unjudged != test.unjudged {
				t.Fatalf("%d rows are over a limit and %d are not judged, want %d and %d", missed, unjudged, test.missed, test.unjudged)
			}
		})
	}
}

func TestStoredRowsAreReadInTheOrderOfTheirNumbers(t *testing.T) {
	t.Parallel()
	rows, err := storedRowsOf([]string{"s/A-1.10.v99.bin", "s/A-1.9.v138.bin", "s/b.2.bin", "s/b.10.bin", "s/b.1.bin"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"A-1": {"s/A-1.9.v138.bin", "s/A-1.10.v99.bin"}, "b": {"s/b.1.bin", "s/b.2.bin", "s/b.10.bin"}}
	if !maps.EqualFunc(rows, want, slices.Equal[[]string]) {
		t.Errorf("the stored rows of each document are %v, want %v", rows, want)
	}
	for _, name := range []string{"b.bin", "b.x.bin", "b.1.138.bin", ".1.bin"} {
		if _, err := storedRowsOf([]string{name}); err == nil {
			t.Errorf("the file %q was taken for a stored row", name)
		}
	}
}

//nolint:paralleltest // it counts the decodes and renders of the whole process, which a test beside it would add to.
func TestTheRigFindsTheSpanOfAnEdit(t *testing.T) {
	t.Run("a small document", func(t *testing.T) {
		rig := newEditRig(t, storetest.Open(t))
		document := rig.upload(t, "small.md", "# Small\n\nThe first place.\n\nThe second place.\n")
		rig.index(t)
		stored := rig.storedBytes(t, document)
		first := editRequest{
			ops:   []model.EditOp{{Op: "replace", Find: "The first place.", With: "The first place again."}},
			guard: rig.guard(t, document, editPlace{block: rig.blockWith(t, document, "The first place.")}),
		}

		got, released := rig.editBehindAnother(t, document, first)

		if got.granted.Before(released) {
			t.Errorf("the span starts %v before the lock was released to the edit", released.Sub(got.granted))
		}
		if got.hold <= 0 || got.hold > got.request {
			t.Errorf("the edit held the lock for %v of a request of %v, want a part of it", got.hold, got.request)
		}
		inside := got.ownStatements(underTheLock)
		if len(inside) == 0 || inside[len(inside)-1] != "commit" {
			t.Errorf("the span ends with %q, want the commit", inside[max(0, len(inside)-1):])
		}
		appends := func(statement string) bool { return strings.Contains(statement, "insert into doc_updates") }
		if !slices.ContainsFunc(inside, appends) || slices.ContainsFunc(got.ownStatements(beforeTheLock), appends) ||
			slices.ContainsFunc(got.ownStatements(afterTheCommit), appends) {
			t.Error("the span does not hold the statement that stores the edit")
		}
		if decoded := got.allBytes(workDecode); decoded < stored {
			t.Errorf("the request decoded %d bytes of stored history, want the %d that the document stores", decoded, stored)
		}
		if rendered, block := got.allBytes(workRender), got.allBytes(workBlock); rendered == 0 || block == 0 {
			t.Errorf("the request rendered %d bytes of whole documents and %d of single blocks, want both", rendered, block)
		}

		second := editRequest{
			ops: []model.EditOp{{Op: "replace", Find: "The second place.", With: "The second place again."}},
			before: rig.writes(t, document, model.EditOp{
				Op: "insert", After: "block:" + rig.blockWith(t, document, "The second place."), Markdown: "A write in between.\n",
			}),
		}
		before := rig.edit(t, document, second).ownStatements(beforeTheLock)
		if len(before) == 0 || before[len(before)-1] != store.OwnerTryStatement {
			t.Errorf("the span starts after %q, want it to start at the lock that the edit took at its first try", before[max(0, len(before)-1):])
		}
		for _, text := range []string{"The first place again.", "The second place again.", "A write in between."} {
			rig.blockWith(t, document, text)
		}
	})

	t.Run("a guard on the place that an edit changes", func(t *testing.T) {
		const table = "| Entry | Notes |\n| --- | --- |\n" +
			"| One | The first row holds its own few words |\n| Two | The second row holds quite other words |\n"
		const list = "The paragraph above stands well apart from the list.\n\n## Items\n\n" +
			"- The listed point holds nine words of its own\n- Another point\n"
		rig := newEditRig(t, storetest.Open(t))
		rig.linkIssues(t)
		for _, test := range []struct{ operation, markdown, wrote string }{
			{operation: editChange, markdown: table, wrote: "quite other again"},
			{operation: editRow, markdown: table, wrote: "Added 00001"},
			{operation: editListBeside, markdown: list, wrote: "Then holds nine words"},
		} {
			t.Run(test.operation, func(t *testing.T) {
				document := rig.upload(t, test.operation+".md", test.markdown)
				selected := func() (editPlaces, editPlace, editRequest) {
					places := placesOf(t, rig.stored(t, document))
					op, place, ok := places.operation(test.operation, 1)
					if !ok {
						t.Fatalf("the document has no place for the operation %s", test.operation)
					}
					return places, place, editRequest{ops: []model.EditOp{op}, guard: rig.guard(t, document, place)}
				}

				_, place, stale := selected()
				stale.before = rig.writes(t, document, model.EditOp{Op: "replace", Find: place.phrase, With: place.phrase + " changed"})
				if _, err := rig.try(t, document, stale); err == nil ||
					!strings.Contains(err.Error(), " PRECONDITION_FAILED: ") || !strings.Contains(err.Error(), place.block) {
					t.Errorf("the edit after a write to its own place ended with %v, want PRECONDITION_FAILED that names the block %s", err, place.block)
				}

				places, _, current := selected()
				current.before = rig.writes(t, document, places.between(1))
				rig.edit(t, document, current)
				for _, text := range []string{test.wrote, "meanwhile"} {
					rig.blockWith(t, document, text)
				}
			})
		}
	})

	t.Run("between the load and the lock", func(t *testing.T) {
		var acts []string
		trace := &editTrace{phase: beforeTheLock}
		trace.before = func() {
			acts = append(acts, "before")
			trace.counts(workDecode, 100)
		}
		trace.between = func() { acts = append(acts, "between") }
		trace.begins()
		trace.begins()
		if want := []string{"before"}; !slices.Equal(acts, want) {
			t.Fatalf("two begins with nothing loaded acted %q, want %q", acts, want)
		}
		trace.counts(workDecode, 7)
		trace.begins()
		trace.begins()
		if want := []string{"before", "between"}; !slices.Equal(acts, want) {
			t.Errorf("the begins after a load acted %q, want %q", acts, want)
		}
		if want := []editWork{{kind: workDecode, bytes: 7, phase: beforeTheLock}}; !slices.Equal(trace.work, want) {
			t.Errorf("the edit's work is %+v, want %+v without what a write in between does", trace.work, want)
		}
	})
}
