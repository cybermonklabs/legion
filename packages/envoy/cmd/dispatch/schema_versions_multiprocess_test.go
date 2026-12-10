//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
)

const (
	staleSchemaWait       = 30 * time.Second
	taskMetadataMigration = 20261210181500
	taskMetadataWriter    = `{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}`
)

// requireTreeSchemaVersions checks the three versions this tree owns: the
// decision group's first reader, its writer, and the task metadata writer.
// Unrelated staged plan_role and ci_repo elements are not this tree's versions.
func requireTreeSchemaVersions(t *testing.T, schema pmdoc.BlockSchema) {
	t.Helper()
	types := map[string]pmdoc.BlockTypeSchema{}
	for _, typ := range schema.Types {
		types[typ.Name] = typ
	}
	decision, reading := types["decision"], types["reading"]
	if decision.Since == 0 || reading.Since != decision.Since || reading.CreatableSince != decision.CreatableSince {
		t.Errorf("reading and decision must share their reader and writer bumps: decision=%d/%d reading=%d/%d", decision.Since, decision.CreatableSince, reading.Since, reading.CreatableSince)
	}
	owned := map[int]bool{}
	add := func(since, creates int) {
		if since > 1 {
			owned[since] = true
		}
		if creates > 1 {
			owned[creates] = true
		}
	}
	for _, typ := range []pmdoc.BlockTypeSchema{decision, reading} {
		add(typ.Since, typ.CreatableSince)
		for _, attr := range typ.Attributes {
			add(attr.Since, attr.CreatableSince)
			for _, versions := range attr.ChoiceVersions {
				add(versions.Since, versions.CreatableSince)
			}
		}
	}
	shaped, declared := types["ask"].Attributes.Lookup("shaped")
	if !declared {
		t.Fatal("the schema does not declare ask.shaped")
	}
	add(shaped.Since, shaped.CreatableSince)
	for _, name := range []string{"size", "skills", "docs"} {
		attr, declared := types["plan_task"].Attributes.Lookup(name)
		if !declared {
			t.Fatalf("the schema does not declare plan_task.%s", name)
		}
		add(attr.Since, attr.CreatableSince)
		for _, versions := range attr.ChoiceVersions {
			add(versions.Since, versions.CreatableSince)
		}
		if attr.Since != 16 || attr.CreatableSince != 16 {
			t.Errorf("plan_task.%s is read/created at %d/%d, want 16/16", name, attr.Since, attr.CreatableSince)
		}
	}
	if schema.Version > 16 {
		owned[schema.Version] = true
	}
	// Any additional future declaration belongs to a fourth bump. The only
	// already-staged writer versions excluded are plan_role and check.ci_repo.
	for _, element := range append(slices.Clone(schema.Nodes), schema.Marks...) {
		if element.Since > 16 || element.CreatableSince > 16 {
			add(element.Since, element.CreatableSince)
		}
	}
	for _, typ := range schema.Types {
		if typ.Since > 16 {
			add(typ.Since, typ.CreatableSince)
		}
		if typ.Name != "plan_role" && typ.CreatableSince > 16 {
			owned[typ.CreatableSince] = true
		}
		for _, attr := range typ.Attributes {
			if attr.Since > 16 {
				add(attr.Since, attr.CreatableSince)
			}
			if !(typ.Name == "check" && attr.Name == "ci_repo") && attr.CreatableSince > 16 {
				owned[attr.CreatableSince] = true
			}
			for _, versions := range attr.ChoiceVersions {
				if versions.Since > 16 || versions.CreatableSince > 16 {
					add(versions.Since, versions.CreatableSince)
				}
			}
		}
	}
	versions := make([]int, 0, len(owned))
	for version := range owned {
		versions = append(versions, version)
	}
	sort.Ints(versions)
	t.Logf("tree-owned schema versions: %v; installed version: %d", versions, schema.Version)
	if len(versions) > 3 {
		t.Fatalf("fourth tree-owned schema version: %v; at most three are allowed", versions)
	}
	if !slices.Equal(versions, []int{12, 15, 16}) || schema.Version != 16 {
		t.Errorf("tree-owned schema versions=%v and schema=%d, want [12 15 16] and 16", versions, schema.Version)
	}
}

// schemaBeforeTaskMetadata keeps the migration ledger at this build's version,
// but restores just the schema nodes to 15 before either server starts. That
// models processes that have not installed a committed type migration yet;
// neither process's boot reruns a migration already recorded in the ledger.
func schemaBeforeTaskMetadata(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `delete from graph_tuples where who = $1::jsonb`, taskMetadataWriter); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `delete from graph_nodes where made_by = $1::jsonb`, taskMetadataWriter); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{20261201193844, 20261203111020} {
		text, err := store.MigrationText(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, text); err != nil {
			t.Fatalf("restore schema migration %d: %v", version, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// schemaNotifyHold passes Postgres traffic unchanged except the responses of
// connections that LISTEN on the schema channel. A held response stays queued
// until release, including a LISTEN acknowledgement after a reconnect.
// This is the real transport hold used by the two-process schema proof.
type schemaNotifyHold struct {
	listener net.Listener
	upstream string
	mu       sync.Mutex
	held     bool
	links    map[*schemaNotifyLink]struct{}
	listens  int
	named    chan struct{}
}

type schemaNotifyLink struct {
	hold           *schemaNotifyHold
	client, server net.Conn
	mu             sync.Mutex
	listening      bool
	pending        [][]byte
}

func startSchemaNotifyHold(t *testing.T, database *store.Store) *schemaNotifyHold {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	config := database.Pool.Config().ConnConfig
	hold := &schemaNotifyHold{
		listener: listener, upstream: net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port))),
		links: map[*schemaNotifyLink]struct{}{}, named: make(chan struct{}),
	}
	t.Cleanup(func() {
		_ = listener.Close()
		hold.mu.Lock()
		links := make([]*schemaNotifyLink, 0, len(hold.links))
		for link := range hold.links {
			links = append(links, link)
		}
		hold.mu.Unlock()
		for _, link := range links {
			link.close()
		}
	})
	go hold.accept()
	return hold
}

func (h *schemaNotifyHold) accept() {
	for {
		client, err := h.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", h.upstream)
		if err != nil {
			_ = client.Close()
			continue
		}
		link := &schemaNotifyLink{hold: h, client: client, server: server}
		h.mu.Lock()
		h.links[link] = struct{}{}
		h.mu.Unlock()
		go link.up()
		go link.down()
	}
}

func (l *schemaNotifyLink) up() {
	defer l.close()
	buffer := make([]byte, 32<<10)
	var tail []byte
	for {
		n, err := l.client.Read(buffer)
		if n > 0 {
			l.mu.Lock()
			listening := l.listening
			l.mu.Unlock()
			if !listening {
				scanned := append(tail, buffer[:n]...)
				if bytes.Contains(scanned, []byte(schemanodes.Channel)) {
					l.mu.Lock()
					l.listening = true
					l.mu.Unlock()
					l.hold.mu.Lock()
					l.hold.listens++
					close(l.hold.named)
					l.hold.named = make(chan struct{})
					l.hold.mu.Unlock()
				}
				tail = append([]byte(nil), scanned[max(0, len(scanned)-len(schemanodes.Channel)+1):]...)
			}
			if _, err := l.server.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (l *schemaNotifyLink) down() {
	defer l.close()
	buffer := make([]byte, 32<<10)
	for {
		n, err := l.server.Read(buffer)
		if n > 0 {
			chunk := append([]byte(nil), buffer[:n]...)
			l.mu.Lock()
			l.hold.mu.Lock()
			held := l.hold.held
			l.hold.mu.Unlock()
			if l.listening && held {
				l.pending = append(l.pending, chunk)
				l.mu.Unlock()
			} else {
				writeErr := l.flushLocked()
				if writeErr == nil {
					_, writeErr = l.client.Write(chunk)
				}
				l.mu.Unlock()
				if writeErr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (l *schemaNotifyLink) flushLocked() error {
	for _, chunk := range l.pending {
		if _, err := l.client.Write(chunk); err != nil {
			return err
		}
	}
	l.pending = nil
	return nil
}

func (l *schemaNotifyLink) close() {
	_ = l.client.Close()
	_ = l.server.Close()
	l.hold.mu.Lock()
	delete(l.hold.links, l)
	l.hold.mu.Unlock()
}

func (h *schemaNotifyHold) hold() {
	h.mu.Lock()
	h.held = true
	h.mu.Unlock()
}

func (h *schemaNotifyHold) release() {
	h.mu.Lock()
	h.held = false
	links := make([]*schemaNotifyLink, 0, len(h.links))
	for link := range h.links {
		links = append(links, link)
	}
	h.mu.Unlock()
	for _, link := range links {
		link.mu.Lock()
		_ = link.flushLocked()
		link.mu.Unlock()
	}
}

func (h *schemaNotifyHold) cut() int {
	h.mu.Lock()
	listens := h.listens
	links := make([]*schemaNotifyLink, 0, len(h.links))
	for link := range h.links {
		links = append(links, link)
	}
	h.mu.Unlock()
	// Never take a link lock under h.mu: down holds the link while it reads held.
	for _, link := range links {
		link.mu.Lock()
		listening := link.listening
		link.mu.Unlock()
		if listening {
			link.close()
		}
	}
	return listens
}

func (h *schemaNotifyHold) awaitListen(t *testing.T, after int) {
	t.Helper()
	deadline := time.After(staleSchemaWait)
	for {
		h.mu.Lock()
		listens, named := h.listens, h.named
		h.mu.Unlock()
		if listens > after {
			return
		}
		select {
		case <-named:
		case <-deadline:
			t.Fatalf("no schema LISTEN after connection %d within %s", after, staleSchemaWait)
		}
	}
}

func (p *dispatchPair) startHeldSchemaProcess(t *testing.T, hold *schemaNotifyHold) *dispatchProcess {
	t.Helper()
	address, err := url.Parse(p.databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	address.Host = hold.listener.Addr().String()
	proxy := testnats.StartProxy(t, p.nats)
	process := startDispatchProcessWith(t, address.String(), dispatchOptions{NATSURL: proxy.URL(), SigningKey: multiprocessSigningKey})
	p.proxies[process] = proxy
	return process
}

type schemaPage struct{ version, creatable int }

const schemaPageWords = "A paragraph both processes read."

func (p *dispatchProcess) openSchemaPage(t *testing.T, artifactID string, page schemaPage, doc *crdt.Doc) (*docstest.Peer, string) {
	t.Helper()
	address := fmt.Sprintf("ws://127.0.0.1:%d/ws/doc/%s?schema_version=%d&schema_creatable=%d", p.port, artifactID, page.version, page.creatable)
	peer := docstest.Dial(t, address, http.Header{"X-Dispatch-User": {dispatchTestLogin}}, artifactID, doc)
	scope, err := peer.AwaitAuthentication(t, strconv.Itoa(page.version))
	if err != nil {
		t.Fatalf("authenticate schema page: %v\n%s", err, p.Output.String())
	}
	deadline := time.Now().Add(staleSchemaWait)
	for !strings.Contains(markdown(peer), schemaPageWords) {
		if time.Now().After(deadline) {
			t.Fatalf("schema page holds %q, want its paragraph", markdown(peer))
		}
		time.Sleep(20 * time.Millisecond)
	}
	return peer, scope
}

func writeTaskMetadata(t *testing.T, page *docstest.Peer, id string) {
	t.Helper()
	parsed, err := pmdoc.Parse(":::plan_task{#" + id + " size=\"45m\" skills=\"[]\" docs=\"[]\"}\nMetadata the stale process cannot read.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	fragment := page.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := page.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, parsed.Children...)
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("send task metadata update: %v %v", err, changeErr)
	}
}

func storedSchemaUpdates(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func storedSchemaUpdateWithin(t *testing.T, database *store.Store, artifactID string, before int, within time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if storedSchemaUpdates(t, database, artifactID) > before {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func awaitSchemaFleet(t *testing.T, database *store.Store, version, creatable int) {
	t.Helper()
	deadline := time.Now().Add(staleSchemaWait)
	for {
		live, err := processes.Live(context.Background(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		agreed := len(live) == 2
		for _, process := range live {
			agreed = agreed && process.SchemaVersion == version && process.SchemaCreatable == creatable
		}
		if agreed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("fleet=%+v, want two live processes at %d/%d", live, version, creatable)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestTwoProcessesNeverAdmitAStaleSchemaWrite drives actual server processes,
// Postgres notifications, document sockets and durable Yjs updates. The stale
// process must refuse writes while its notify is held, after listener reconnect,
// and after process restart. Only an installed fleet admits the newer page.
func TestTwoProcessesNeverAdmitAStaleSchemaWrite(t *testing.T) {
	ctx := context.Background()
	if !t.Run("the three tree-owned versions agree in the file and store", func(t *testing.T) {
		held, err := schemanodes.Read(ctx, storetest.Open(t).Pool)
		if err != nil {
			t.Fatal(err)
		}
		requireTreeSchemaVersions(t, held)
		requireTreeSchemaVersions(t, readBlockSchemaFile(t))
	}) {
		return
	}
	pair := newPair(t)
	schemaBeforeTaskMetadata(t, pair.database)
	before, err := schemanodes.Read(ctx, pair.database.Pool)
	if err != nil || before.Version != 15 {
		t.Fatalf("schema before metadata=%d: %v, want 15", before.Version, err)
	}
	for _, typ := range before.Types {
		if typ.Name == "plan_task" {
			for _, name := range []string{"size", "skills", "docs"} {
				if _, present := typ.Attributes.Lookup(name); present {
					t.Fatalf("schema 15 already has %s", name)
				}
			}
		}
	}
	hold := startSchemaNotifyHold(t, pair.database)
	pair.a = pair.startProcess(t, nil)
	pair.b = pair.startHeldSchemaProcess(t, hold)
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if schema := process.servedSchema(t); schema.Version != 15 {
			t.Fatalf("process %s serves %d, want 15", pair.name(process), schema.Version)
		}
	}
	awaitSchemaFleet(t, pair.database, 15, 12)
	hold.awaitListen(t, 0)
	project := uniqueProjectKey(t, "SCH")
	pair.a.createProject(t, project, "Schema versions")
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	created := pair.a.call(t, http.MethodPost, "/api/v1/issues", encodedBody(t, map[string]any{
		"project": project, "title": "The schema switch", "spec": "# Versions\n\n" + schemaPageWords + "\n", "force": true,
	}), http.StatusCreated)
	if err := json.Unmarshal(created, &issue); err != nil || issue.PrimaryArtifactID == "" {
		t.Fatalf("create schema document: %v: %s", err, created)
	}
	document := issue.PrimaryArtifactID
	older := schemaPage{version: 15, creatable: 12}
	current := schemaPage{version: 16, creatable: 16}
	editor, scope := pair.a.openSchemaPage(t, document, older, crdt.New())
	if scope != "read-write" {
		t.Fatalf("before the bump old page is %s, want read-write", scope)
	}
	built, scope := pair.a.openSchemaPage(t, document, current, crdt.New())
	if scope != "readonly" {
		t.Fatalf("before the bump new page is %s, want readonly", scope)
	}
	hold.hold()
	migration, err := store.MigrationText(taskMetadataMigration)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, migration); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	pair.a.waitForServedSchema(t, "version 16 task metadata", func(schema pmdoc.BlockSchema) bool { return schema.Version == 16 })
	deadline := time.Now().Add(staleSchemaWait)
	for {
		live, err := processes.Live(ctx, pair.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(live, func(p processes.Process) bool { return p.SchemaVersion == 16 && p.SchemaCreatable == 16 }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("process A never registered 16/16: %+v", live)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, page := range []*docstest.Peer{editor, built} {
		select {
		case <-page.Ended:
			if code := page.CloseCode(); code != contracts.DocumentSchemaCloseCode {
				t.Errorf("schema switch close=%d, want %d", code, contracts.DocumentSchemaCloseCode)
			}
		case <-time.After(staleSchemaWait):
			t.Fatal("schema switch left the existing page socket open")
		}
	}
	if schema := pair.b.servedSchema(t); schema.Version != 15 {
		t.Fatalf("held process serves schema %d, want stale 15", schema.Version)
	}
	stages := 0
	refused := func(stage string, uninstalled bool) {
		stages++
		if uninstalled {
			for _, page := range []schemaPage{older, current} {
				peer, scope := pair.b.openSchemaPage(t, document, page, crdt.New())
				if scope != "readonly" {
					t.Errorf("%s: page %d/%d admitted %s before fleet installation", stage, page.version, page.creatable, scope)
				}
				peer.Close()
			}
		}
		peer, scope := pair.b.openSchemaPage(t, document, older, editor.Doc)
		if scope != "readonly" {
			t.Errorf("%s: obsolete editor admitted %s, want readonly", stage, scope)
		}
		before := storedSchemaUpdates(t, pair.database, document)
		writeTaskMetadata(t, peer, "refused"+strconv.Itoa(stages))
		if storedSchemaUpdateWithin(t, pair.database, document, before, 3*time.Second) {
			t.Errorf("%s: accepted incompatible task metadata from obsolete editor", stage)
		}
		t.Logf("%s: editor=%s; incompatible writes stored=%d", stage, scope, storedSchemaUpdates(t, pair.database, document)-before)
		peer.Close()
	}
	refused("notify held", true)
	after := hold.cut()
	hold.awaitListen(t, after)
	refused("listener reconnect", true)
	pair.b.Terminate(t)
	pair.b.WaitExit(t, "SIGTERM")
	pair.b = pair.startHeldSchemaProcess(t, hold)
	pair.b.waitHealthy(t)
	refused("process restart", false)
	var textBody struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(pair.a.call(t, http.MethodGet, "/api/v1/artifacts/"+document+"/text", "", http.StatusOK), &textBody); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(textBody.Markdown, ":::plan_task{#refused") {
		t.Errorf("after the refused writes the document still holds a refused task:\n%s", textBody.Markdown)
	}
	hold.release()
	pair.b.waitForServedSchema(t, "version 16 after releasing notify", func(schema pmdoc.BlockSchema) bool { return schema.Version == 16 })
	awaitSchemaFleet(t, pair.database, 16, 16)
	for index, process := range []*dispatchProcess{pair.a, pair.b} {
		peer, scope := process.openSchemaPage(t, document, current, built.Doc)
		if scope != "read-write" {
			t.Errorf("installed fleet re-admitted current page %s on %s, want read-write", scope, pair.name(process))
			peer.Close()
			continue
		}
		before := storedSchemaUpdates(t, pair.database, document)
		writeTaskMetadata(t, peer, "admitted"+strconv.Itoa(index))
		if !storedSchemaUpdateWithin(t, pair.database, document, before, 10*time.Second) {
			t.Errorf("installed process %s stored no metadata update", pair.name(process))
		}
		t.Logf("installed fleet: process=%s editor=%s; metadata writes stored=%d", pair.name(process), scope, storedSchemaUpdates(t, pair.database, document)-before)
		peer.Close()
	}
}
