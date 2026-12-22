//go:build multiprocess

package main

import (
	"bytes"
	"context"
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

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	taskMetadataWriter       = `{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}`
	checkBranchesWriter      = `{"kind": "system", "id": "block-schema-check-branches"}`
	sizeCreatableWriter      = `{"kind": "system", "id": "block-schema-plan-task-size-creatable-19"}`
	schemaVersion19Migration = 20261220103500
	schemaVersion20Migration = 20261222052053
	schemaVersion19Writer    = `{"kind": "system", "id": "block-schema-version-19"}`
)

// taskIssueWriter is the writer of the type migration after taskMetadataWriter's, which adds
// plan_task's issue at schema 17.
const taskIssueWriter = `{"kind": "system", "id": "block-schema-plan-task-issue"}`

// taskWorkspaceWriter is the writer of the type migration that adds plan_task's workspace at
// schema 22, moves every block type to 22, and moves pull_request's creation to 23 and
// attests' and needs' issue-tree creation to 24.
const taskWorkspaceWriter = `{"kind": "system", "id": "block-schema-plan-task-workspace"}`

// taskPullRequestCreatableWriter is the writer of the type migration that moves every block type to
// 23, the version that creates plan_task's pull_request.
const taskPullRequestCreatableWriter = `{"kind": "system", "id": "block-schema-plan-task-pull-request-creatable"}`

const taskQualifiedNeedsCreatableWriter = `{"kind": "system", "id": "block-schema-plan-task-qualified-needs-creatable"}`

const taskPullRequestWriter = `{"kind": "system", "id": "block-schema-plan-task-pull-request"}`
const taskNeedsWriter = `{"kind": "system", "id": "block-schema-plan-task-needs"}`

func removeTaskNeedsSchema(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(ctx, `delete from graph_tuples where who = $1::jsonb`, taskNeedsWriter); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		update graph_nodes set attributes = attributes - 'issue_tree_creatable_since'
		where kind = 'attribute' and id = 'plan_task/needs'`); err != nil {
		t.Fatal(err)
	}
}

// removeTaskPullRequestSchema leaves the store with schema 19's versions, positions and tuples,
// and no pull_request, attests or workspace nodes, so the earlier process can boot at 19.
func removeTaskPullRequestSchema(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	removeTaskNeedsSchema(t, ctx, tx)
	removeSchemaWriters(t, ctx, tx, taskQualifiedNeedsCreatableWriter, taskPullRequestCreatableWriter, taskWorkspaceWriter, taskPullRequestWriter, schemaVersion19Writer)
	restorePlanTaskPositions(t, ctx, tx)
	restoreSchemaMigrations(t, ctx, tx, schemaVersion19Migration)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func removeSchemaWriters(t *testing.T, ctx context.Context, tx pgx.Tx, writers ...string) {
	t.Helper()
	for _, writer := range writers {
		if _, err := tx.Exec(ctx, `delete from graph_tuples where who = $1::jsonb`, writer); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `delete from graph_nodes where made_by = $1::jsonb`, writer); err != nil {
			t.Fatal(err)
		}
	}
}

// The schema-20 migration moves existing attributes to insert attests after needs. Removing its
// tuples restores their previous positions in history; restore their node values to match.
func restorePlanTaskPositions(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(ctx, `
		with positions as (
			select distinct on (from_id) from_id, to_id, asserted
			from graph_tuples
			where from_kind = 'attribute' and from_id like 'plan_task/%'
				and kind = 'position' and to_kind = 'value'
			order by from_id, at desc, seq desc
		)
		update graph_nodes as node
		set attributes = jsonb_set(node.attributes, '{position}', to_jsonb(positions.to_id::int))
		from positions
		where node.kind = 'attribute' and node.id = positions.from_id and positions.asserted`); err != nil {
		t.Fatalf("restore plan task attribute positions: %v", err)
	}
}

func restoreSchemaMigrations(t *testing.T, ctx context.Context, tx pgx.Tx, versions ...int) {
	t.Helper()
	for _, version := range versions {
		text, err := store.MigrationText(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, text); err != nil {
			t.Fatalf("restore schema migration %d: %v", version, err)
		}
	}
}

// requireTreeSchemaVersions checks the versions this tree's own declarations name: the decision
// group (decision, reading, their attributes and choices, and ask's shaped), read from 12 and
// created from 15, plan_task's skills and docs, read and created from 16, and its size, read from
// 16. Elements this tree does not declare, such as plan_role or check's ci_repo, belong to other
// changes, and their versions are not counted, nor is size's creatable_since, 19, the version of
// the raise that creates the five elements the releases before it staged; a fourth distinct
// version among this tree's own declarations fails.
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
	for name, creates := range map[string]int{"size": 19, "skills": 16, "docs": 16} {
		attr, declared := types["plan_task"].Attributes.Lookup(name)
		if !declared {
			t.Fatalf("the schema does not declare plan_task.%s", name)
		}
		if attr.Since != 16 || attr.CreatableSince != creates {
			t.Errorf("plan_task.%s is read/created at %d/%d, want 16/%d", name, attr.Since, attr.CreatableSince, creates)
		}
		for _, versions := range attr.ChoiceVersions {
			add(versions.Since, versions.CreatableSince)
		}
		if name == "size" {
			// Only the version that reads it is this tree's.
			add(attr.Since, attr.Since)
			continue
		}
		add(attr.Since, attr.CreatableSince)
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
	if !slices.Equal(versions, []int{12, 15, 16}) {
		t.Errorf("tree-owned schema versions=%v, want [12 15 16]", versions)
	}
	if len(versions) > 0 && schema.Version < versions[len(versions)-1] {
		t.Errorf("schema version %d reads no declaration of version %d", schema.Version, versions[len(versions)-1])
	}
}

// schemaBeforeTaskMetadata restores the store's schema to 15 before either server starts.
// It removes the needs migration's tuples and property, and the tuples and added nodes of the
// task metadata, issue, check branches, size creatability, schema 19, pull-request, workspace and
// pull-request creation migrations. An element these migrations add has a since above 15, which
// a manifest of version 15 refuses. It restores plan_task's attribute positions and replays
// versionFifteenTypeMigration and askWaitsOnPersonMigration, which write back the version 15
// attributes of the nodes those migrations moved. That models processes that have not installed
// a committed type migration yet. It leaves the migration ledger at this build's version so
// neither server reapplies a recorded migration at boot.
func schemaBeforeTaskMetadata(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	removeTaskNeedsSchema(t, ctx, tx)
	removeSchemaWriters(t, ctx, tx, schemaVersion19Writer, taskMetadataWriter, taskIssueWriter, checkBranchesWriter, sizeCreatableWriter, taskPullRequestWriter, taskWorkspaceWriter, taskPullRequestCreatableWriter, taskQualifiedNeedsCreatableWriter)
	restorePlanTaskPositions(t, ctx, tx)
	restoreSchemaMigrations(t, ctx, tx, versionFifteenTypeMigration, askWaitsOnPersonMigration)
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
	channel := []byte(schemanodes.Channel)
	keep := len(channel) - 1
	buffer := make([]byte, 32<<10)
	// tail holds the last keep bytes the client sent, so a channel name split across reads is found
	// once the read that completes it arrives; edge is tail with the start of that read, in tail's
	// spare capacity, and no read is copied whole.
	tail := make([]byte, 0, 2*keep)
	for {
		n, err := l.client.Read(buffer)
		if n > 0 {
			l.mu.Lock()
			listening := l.listening
			l.mu.Unlock()
			if !listening {
				read := buffer[:n]
				edge := append(tail, read[:min(n, keep)]...)
				if bytes.Contains(read, channel) || bytes.Contains(edge, channel) {
					l.mu.Lock()
					l.listening = true
					l.mu.Unlock()
					l.hold.mu.Lock()
					l.hold.listens++
					close(l.hold.named)
					l.hold.named = make(chan struct{})
					l.hold.mu.Unlock()
				}
				if n >= keep {
					tail = append(tail[:0], read[n-keep:]...)
				} else {
					tail = append(tail[:0], edge[max(0, len(edge)-keep):]...)
				}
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
			l.mu.Lock()
			l.hold.mu.Lock()
			held := l.hold.held
			l.hold.mu.Unlock()
			if l.listening && held {
				// The next read reuses buffer, so a held response keeps a copy of its own.
				l.pending = append(l.pending, append([]byte(nil), buffer[:n]...))
				l.mu.Unlock()
			} else {
				writeErr := l.flushLocked()
				if writeErr == nil {
					_, writeErr = l.client.Write(buffer[:n])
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
	testwait.UntilChanged(t, fmt.Sprintf("a schema LISTEN after connection %d", after), func() (int, bool, <-chan struct{}) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.listens, h.listens > after, h.named
	})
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

const schemaPageWords = "A paragraph both processes read."

func (p *dispatchProcess) openSchemaPage(t *testing.T, artifactID string, page schemaNumbers, doc *crdt.Doc) (*docstest.Peer, string) {
	t.Helper()
	address := fmt.Sprintf("ws://127.0.0.1:%d/ws/doc/%s?schema_version=%d&schema_creatable=%d", p.port, artifactID, page.version, page.creatable)
	peer := docstest.Dial(t, address, http.Header{"X-Dispatch-User": {dispatchTestLogin}}, artifactID, doc)
	scope, err := peer.AwaitAuthentication(t, strconv.Itoa(page.version))
	if err != nil {
		t.Fatalf("authenticate schema page: %v\n%s", err, p.Output.String())
	}
	testwait.Until(t, "the schema page to hold its paragraph", func() (withOutput[string], bool) {
		held := markdown(peer)
		return readWith(held, p.Output), strings.Contains(held, schemaPageWords)
	})
	return peer, scope
}

// writeTaskMetadata appends skills and docs, which version 16 reads and creates
// and version 15 does not read. Neither page writes size, which version 15 does
// not read.
func writeTaskMetadata(t *testing.T, page *docstest.Peer, id string) {
	t.Helper()
	appendMarkdown(t, page, ":::plan_task{#"+id+" skills=\"[]\" docs=\"[]\"}\nMetadata the stale process cannot read.\n:::\n")
}

// writeLegacyTaskMetadata sends the version-16 browser's size-bearing Yjs shape directly: a
// browser can send a raw Yjs update whatever its page's schema creates. Version 15 cannot itself
// read or create size, so this also probes an obsolete page sending an update it could not have
// authored through its own schema.
func writeLegacyTaskMetadata(t *testing.T, page *docstest.Peer, id string) {
	t.Helper()
	fragment := page.Doc.GetXmlFragment("prosemirror")
	if _, err := page.Send(func(txn *crdt.Transaction) {
		task := crdt.NewYXmlElement("plan_task")
		fragment.InsertElement(txn, len(fragment.Children()), task)
		task.SetAttributeValue(txn, pmdoc.BlockIDAttr, id)
		task.SetAttributeValue(txn, "size", float64(45))
		task.SetAttributeValue(txn, "skills", []any{})
		task.SetAttributeValue(txn, "docs", []any{})
		paragraph := crdt.NewYXmlElement("paragraph")
		task.InsertElement(txn, 0, paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, text)
		text.Insert(txn, 0, "Metadata the stale process cannot read.", nil)
	}); err != nil {
		t.Fatalf("send legacy task %s: %v", id, err)
	}
	tree, err := pmdoc.Read(fragment)
	if err != nil {
		t.Fatalf("read locally written legacy task %s: %v", id, err)
	}
	for _, node := range tree.Children {
		if node.Type == "plan_task" && node.ID() == id {
			_, skills := node.Attrs.Block["skills"]
			_, docs := node.Attrs.Block["docs"]
			if node.Attrs.Block["size"] != float64(45) || !skills || !docs {
				t.Fatalf("local legacy task %s has attributes %#v, want size 45, skills and docs", id, node.Attrs.Block)
			}
			return
		}
	}
	t.Fatalf("local update did not create legacy task %s", id)
}

func awaitSchemaFleet(t *testing.T, database *store.Store, version, creatable int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("two live processes at %d/%d", version, creatable), func() ([]processes.Process, bool) {
		live, err := processes.Live(context.Background(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		agreed := len(live) == 2
		for _, process := range live {
			agreed = agreed && process.SchemaVersion == version && process.SchemaCreatable == creatable
		}
		return live, agreed
	})
}

// TestTwoProcessesNeverAdmitAStaleSchemaWrite drives actual server processes, Postgres
// notifications, document sockets and durable Yjs updates. The process whose schema notify is held
// serves the stale 15 and must refuse an obsolete editor's write while the notify is held and
// after its listener reconnects. Once the notify is released and both processes install 16, a
// restarted process boots at 16 from the store, and an obsolete editor stays read-only on it. Only
// an installed fleet admits the newer page.
func TestTwoProcessesNeverAdmitAStaleSchemaWrite(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	pair := newPair(t)
	if !t.Run("the three tree-owned versions agree in the file and store", func(t *testing.T) {
		held, err := schemanodes.Read(ctx, pair.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		requireTreeSchemaVersions(t, held)
		requireTreeSchemaVersions(t, readBlockSchemaFile(t))
	}) {
		return
	}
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
	_, document := pair.a.createIssueIn(t, project, "The schema switch", "# Versions\n\n"+schemaPageWords+"\n")
	older := schemaNumbers{version: 15, creatable: 12}
	current := schemaNumbers{version: 16, creatable: 16}
	editor, scope := pair.a.openSchemaPage(t, document, older, crdt.New())
	if scope != "read-write" {
		t.Fatalf("before the bump old page is %s, want read-write", scope)
	}
	built, scope := pair.a.openSchemaPage(t, document, current, crdt.New())
	if scope != "readonly" {
		t.Fatalf("before the bump new page is %s, want readonly", scope)
	}
	hold.hold()
	// The migration that writes the task's metadata and the one that moves size's creatable_since
	// to 19 commit together, so no process installs a schema that creates size at 16.
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, version := range []int{planTaskMetadataMigration, planTaskSizeCreatableMigration} {
		migration, err := store.MigrationText(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, migration); err != nil {
			t.Fatalf("apply schema migration %d: %v", version, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	pair.a.waitForServedSchema(t, "version 16 task metadata", func(schema pmdoc.BlockSchema) bool { return schema.Version == 16 })
	testwait.Until(t, "process A to register 16/16", func() ([]processes.Process, bool) {
		live, err := processes.Live(ctx, pair.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return live, slices.ContainsFunc(live, func(p processes.Process) bool { return p.SchemaVersion == 16 && p.SchemaCreatable == 16 })
	})
	for _, page := range []*docstest.Peer{editor, built} {
		testwait.Receive(t, "the schema switch to close the existing page socket", page.Ended)
		if code := page.CloseCode(); code != contracts.DocumentSchemaCloseCode {
			t.Errorf("schema switch close=%d, want %d", code, contracts.DocumentSchemaCloseCode)
		}
	}
	if schema := pair.b.servedSchema(t); schema.Version != 15 {
		t.Fatalf("held process serves schema %d, want stale 15", schema.Version)
	}
	stages := 0
	refused := func(stage string, uninstalled bool) {
		stages++
		if uninstalled {
			for _, page := range []schemaNumbers{older, current} {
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
		before := storedHead(t, pair, document)
		writeLegacyTaskMetadata(t, peer, "refused"+strconv.Itoa(stages))
		testwait.Span(t, 3*time.Second, "a read-only room drops an update without answering it, so no state "+
			"or later action on that socket shows the refusal, and the server processes run outside synctest; "+
			"an update the room accepted would be stored within the span")
		head := storedHead(t, pair, document)
		if head != before {
			t.Errorf("%s: accepted incompatible task metadata from obsolete editor", stage)
		}
		t.Logf("%s: editor=%s; stored head %d before the write, %d after", stage, scope, before, head)
		peer.Close()
	}
	refused("notify held", true)
	after := hold.cut()
	hold.awaitListen(t, after)
	refused("listener reconnect", true)
	hold.release()
	pair.b.waitForServedSchema(t, "version 16 after releasing notify", func(schema pmdoc.BlockSchema) bool { return schema.Version == 16 })
	awaitSchemaFleet(t, pair.database, 16, 16)
	// A restarted process installs the schema from the store as it boots (schemanodes'
	// InstallFromStore), so it answers 16 at once, and the obsolete editor stays read-only on it.
	pair.b.Terminate(t)
	pair.b.WaitExit(t, "SIGTERM")
	pair.b = pair.startHeldSchemaProcess(t, hold)
	pair.b.waitHealthy(t)
	if schema := pair.b.servedSchema(t); schema.Version != 16 {
		t.Fatalf("restarted process serves schema %d, want 16", schema.Version)
	}
	awaitSchemaFleet(t, pair.database, 16, 16)
	refused("process restart", false)
	if text := pair.a.documentText(t, document); strings.Contains(text, ":::plan_task{#refused") {
		t.Errorf("after the refused writes the document still holds a refused task:\n%s", text)
	}
	for index, process := range []*dispatchProcess{pair.a, pair.b} {
		peer, scope := process.openSchemaPage(t, document, current, built.Doc)
		if scope != "read-write" {
			t.Errorf("installed fleet re-admitted current page %s on %s, want read-write", scope, pair.name(process))
			peer.Close()
			continue
		}
		before := storedHead(t, pair, document)
		writeTaskMetadata(t, peer, "admitted"+strconv.Itoa(index))
		head := testwait.Until(t, fmt.Sprintf("installed process %s to store the metadata update", pair.name(process)), func() (int64, bool) {
			head := storedHead(t, pair, document)
			return head, head > before
		})
		t.Logf("installed fleet: process=%s editor=%s; stored head %d before the write, %d after", pair.name(process), scope, before, head)
		peer.Close()
	}
	// The same raw update must advance a writable room and retain the legacy size.
	// This control would fail if the refused updates made no usable client-side change.
	control, scope := pair.a.openSchemaPage(t, document, current, crdt.New())
	if scope != "read-write" {
		t.Fatalf("legacy update control page is %s, want read-write", scope)
	}
	defer control.Close()
	beforeControl := storedHead(t, pair, document)
	writeLegacyTaskMetadata(t, control, "legacycontrol")
	testwait.Until(t, "writable room to store the legacy update", func() (int64, bool) {
		head := storedHead(t, pair, document)
		return head, head > beforeControl
	})
	testwait.Until(t, "stored document to retain the legacy task and size", func() (string, bool) {
		text := pair.a.documentText(t, document)
		return text, strings.Contains(text, "#legacycontrol") && strings.Contains(text, `size="45m"`)
	})
}

// TestTwoProcessesKeepPlansWritableWhenOneLearnsTaskPullRequests models the roll from schema 19
// to 20. One process stays at 19 while its Postgres schema notification is held; the other boots
// at 20. Each process sees the other's edits to the same plan, and neither may introduce pull_request.
func TestTwoProcessesKeepPlansWritableWhenOneLearnsTaskPullRequests(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	ctx := testwait.Context(t)
	pair := newPair(t)
	removeTaskPullRequestSchema(t, ctx, pair.database)
	requireTypeNodeValuesAreTheirTuples(t, ctx, pair.database.Pool)
	hold := startSchemaNotifyHold(t, pair.database)
	pair.b = pair.startHeldSchemaProcess(t, hold)
	pair.b.waitHealthy(t)
	hold.awaitListen(t, 0)
	if schema := pair.b.servedSchema(t); schema.Version != 19 {
		t.Fatalf("earlier process serves schema %d, want 19", schema.Version)
	}

	project := uniqueProjectKey(t, "SCH")
	pair.b.createProject(t, project, "Task pull request rollout")
	_, document := pair.b.createIssueIn(t, project, "Existing task", ":::plan_task{#task}\nReview the update.\n:::\n")

	hold.hold()
	defer hold.release()
	migration, err := store.MigrationText(schemaVersion20Migration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pair.database.Pool.Exec(ctx, migration); err != nil {
		t.Fatalf("apply the pull request attribute migration: %v", err)
	}
	pair.a = pair.startProcess(t, nil)
	pair.a.waitHealthy(t)
	if schema := pair.a.servedSchema(t); schema.Version != 20 {
		t.Fatalf("reader process serves schema %d, want 20", schema.Version)
	}
	if schema := pair.b.servedSchema(t); schema.Version != 19 {
		t.Fatalf("earlier process serves schema %d while its notification is held, want 19", schema.Version)
	}

	edits := "/api/v1/artifacts/" + document + "/edits"
	pair.b.call(t, http.MethodPost, edits,
		`{"ops":[{"op":"replace","find":"Review the update.","with":"Review it and run tests."}]}`, http.StatusOK)
	if text := pair.a.documentText(t, document); !strings.Contains(text, "Review it and run tests.") {
		t.Fatalf("reader process did not see the preceding process's edit: %s", text)
	}
	pair.a.call(t, http.MethodPost, edits,
		`{"ops":[{"op":"replace","find":"Review it and run tests.","with":"Run the tests before review."}]}`, http.StatusOK)
	if text := pair.b.documentText(t, document); !strings.Contains(text, "Run the tests before review.") {
		t.Fatalf("earlier process did not see the reader process's edit: %s", text)
	}

	const addPullRequest = `{"ops":[{"op":"insert","after":"end","markdown":":::plan_task{#imported pull_request=\"acme/widgets#41\"}\nReview it.\n:::\n"}]}`
	for _, tc := range []struct {
		process *dispatchProcess
		reason  string
	}{
		{pair.a, "cannot write it yet"},
		{pair.b, "pull_request"},
	} {
		body := tc.process.call(t, http.MethodPost, edits, addPullRequest, http.StatusBadRequest)
		if !bytes.Contains(body, []byte("INVALID_OP")) || !bytes.Contains(body, []byte(tc.reason)) {
			t.Errorf("process %s refused introduction for the wrong reason: %s", pair.name(tc.process), body)
		}
	}
	if text := pair.a.documentText(t, document); strings.Contains(text, "pull_request") {
		t.Fatalf("a refused edit changed the plan: %s", text)
	}
}
