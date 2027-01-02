//go:build multiprocess && testhooks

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

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func planTaskSchemaAttribute(t *testing.T, schema pmdoc.BlockSchema, name string) pmdoc.BlockAttributeSchema {
	t.Helper()
	for _, typ := range schema.Types {
		if typ.Name == "plan_task" {
			if attr, ok := typ.Attributes.Lookup(name); ok {
				return attr
			}
			break
		}
	}
	t.Fatalf("the schema does not declare plan_task.%s", name)
	return pmdoc.BlockAttributeSchema{}
}

func rewindBlockSchema(t *testing.T, ctx context.Context, database *store.Store, version int) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		with newer_writers as (
			select distinct who from graph_tuples
			where from_kind in ('supertag', 'attribute') and seq >= (
				select min(seq) from graph_tuples
				where from_kind = 'supertag' and from_id = 'plan_task'
					and kind = 'version' and to_kind = 'value' and asserted and to_id::int > $1
			)
		), removed_tuples as (
			delete from graph_tuples where who in (select who from newer_writers)
			returning from_kind, from_id, kind, to_kind
		), removed_nodes as (
			delete from graph_nodes where made_by in (select who from newer_writers)
		), changed_keys as (
			select distinct from_kind, from_id, kind from removed_tuples
			where from_kind in ('supertag', 'attribute') and to_kind = 'value'
		), restored as (
			select node.kind, node.id,
				coalesce(array_agg(key.kind) filter (where key.kind not in ('state', 'visibility')), '{}') as keys,
				coalesce(jsonb_object_agg(key.kind,
					case when jsonb_typeof(node.attributes -> key.kind) = 'string'
						then to_jsonb(previous.to_id) else previous.to_id::jsonb end
				) filter (where previous.asserted and key.kind not in ('state', 'visibility')), '{}'::jsonb) as values,
				max(previous.to_id) filter (where previous.asserted and key.kind = 'state') as state,
				max(previous.to_id) filter (where previous.asserted and key.kind = 'visibility') as visibility
			from changed_keys key
			join graph_nodes node on node.kind = key.from_kind and node.id = key.from_id
			left join lateral (
				select tuple.to_id, tuple.asserted from graph_tuples tuple
				where tuple.from_kind = key.from_kind and tuple.from_id = key.from_id
					and tuple.kind = key.kind and tuple.to_kind = 'value'
					and tuple.who not in (select who from newer_writers)
				order by tuple.seq desc limit 1
			) previous on true
			where node.made_by not in (select who from newer_writers)
			group by node.kind, node.id
		)
		update graph_nodes node
		set attributes = (node.attributes - restored.keys) || restored.values,
			state = coalesce(restored.state, node.state),
			visibility = coalesce(restored.visibility, node.visibility)
		from restored where node.kind = restored.kind and node.id = restored.id`, version); err != nil {
		t.Fatalf("rewind block schema to version %d: %v", version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// rewindBlockSchemaBelow leaves the block schema one version below version, and keeps the type
// nodes and tuples of version for raiseBlockSchema.
func rewindBlockSchemaBelow(t *testing.T, ctx context.Context, database *store.Store, version int) {
	t.Helper()
	rewindBlockSchema(t, ctx, database, version)
	if _, err := database.Pool.Exec(ctx, `
		create table raised_schema_nodes as
			select * from graph_nodes where kind in ('supertag', 'attribute');
		create table raised_schema_tuples as
			select * from graph_tuples where from_kind in ('supertag', 'attribute')`); err != nil {
		t.Fatalf("keep the rows of block schema %d: %v", version, err)
	}
	rewindBlockSchema(t, ctx, database, version-1)
}

const raiseBlockSchema = `
	insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
	select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event from raised_schema_nodes
	on conflict (kind, id) do update
	set attributes = excluded.attributes, state = excluded.state, visibility = excluded.visibility;
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted
	from raised_schema_tuples raised
	where not exists (select from graph_tuples standing where standing.seq = raised.seq)
	order by seq;`

var treeOwnedPlanFields = []string{"size", "skills", "docs"}

func requireTreeSchemaVersions(t *testing.T, schema pmdoc.BlockSchema) []int {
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
	for _, name := range treeOwnedPlanFields {
		attr, declared := types["plan_task"].Attributes.Lookup(name)
		if !declared {
			t.Fatalf("the schema does not declare plan_task.%s", name)
		}
		for _, versions := range attr.ChoiceVersions {
			add(versions.Since, versions.CreatableSince)
		}
		if name == "size" {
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
	if len(versions) > 0 && schema.Version < versions[len(versions)-1] {
		t.Errorf("schema version %d reads no declaration of version %d", schema.Version, versions[len(versions)-1])
	}
	return versions
}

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
	process := startDispatchProcessWith(t, address.String(), dispatchOptions{
		NATSURL: proxy.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: p.binary,
	})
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

func writeTaskMetadata(t *testing.T, page *docstest.Peer, id string) {
	t.Helper()
	appendMarkdown(t, page, ":::plan_task{#"+id+" skills=\"[]\" docs=\"[]\"}\nMetadata the stale process cannot read.\n:::\n")
}

func legacyTaskEdit(doc *crdt.Doc, id string) func(*crdt.Transaction) {
	fragment := doc.GetXmlFragment("prosemirror")
	return func(txn *crdt.Transaction) {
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
	}
}

func requireLegacyTaskMetadata(t *testing.T, doc *crdt.Doc, id string) {
	t.Helper()
	tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read locally written legacy task %s: %v", id, err)
	}
	for _, node := range tree.Children {
		if node.Type == "plan_task" && node.ID() == id {
			_, skills := node.Attrs.Block["skills"]
			_, docs := node.Attrs.Block["docs"]
			size := node.Attrs.Block["size"]
			if !skills || !docs || size != float64(45) && size != float32(45) {
				t.Fatalf("local legacy task %s has attributes %#v with size of type %T, want numeric 45, skills and docs", id, node.Attrs.Block, size)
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

func TestTwoProcessesNeverAdmitAStaleSchemaWrite(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	pair := newRollingPair(t, stampedDispatchFixture(t))
	file := readBlockSchemaFile(t)
	if !t.Run("the three tree-owned versions agree in the file and store", func(t *testing.T) {
		held, err := schemanodes.Read(ctx, pair.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		stored, declared := requireTreeSchemaVersions(t, held), requireTreeSchemaVersions(t, file)
		if len(declared) == 0 {
			t.Fatal("the file declares no tree-owned schema version, so the store's have none to agree with")
		}
		if !slices.Equal(stored, declared) {
			t.Errorf("the store's tree-owned schema versions are %v, want the file's %v", stored, declared)
		}
		for _, name := range treeOwnedPlanFields {
			fromStore, fromFile := planTaskSchemaAttribute(t, held, name), planTaskSchemaAttribute(t, file, name)
			if fromStore.Since != fromFile.Since || fromStore.CreatableSince != fromFile.CreatableSince {
				t.Errorf("the store reads and creates plan_task.%s at %d/%d, want the file's %d/%d", name, fromStore.Since, fromStore.CreatableSince, fromFile.Since, fromFile.CreatableSince)
			}
		}
	}) {
		return
	}
	metadata := planTaskSchemaAttribute(t, file, "skills")
	older := schemaNumbers{version: metadata.Since - 1, creatable: 12}
	current := schemaNumbers{version: metadata.Since, creatable: metadata.CreatableSince}
	rewindBlockSchemaBelow(t, ctx, pair.database, current.version)
	before, err := schemanodes.Read(ctx, pair.database.Pool)
	if err != nil || before.Version != older.version {
		t.Fatalf("schema before metadata=%d: %v, want %d", before.Version, err, older.version)
	}
	for _, typ := range before.Types {
		if typ.Name == "plan_task" {
			for _, name := range []string{"size", "skills", "docs"} {
				if _, present := typ.Attributes.Lookup(name); present {
					t.Fatalf("schema %d already has %s", older.version, name)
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
		if schema := process.servedSchema(t); schema.Version != older.version {
			t.Fatalf("process %s serves %d, want %d", pair.name(process), schema.Version, older.version)
		}
	}
	awaitSchemaFleet(t, pair.database, older.version, older.creatable)
	hold.awaitListen(t, 0)
	project := uniqueProjectKey(t, "SCH")
	pair.a.createProject(t, project, "Schema versions")
	_, document := pair.a.createIssueIn(t, project, "The schema switch", "# Versions\n\n"+schemaPageWords+"\n")
	want := checkedPageStored(t, pair.database, document)
	editor, scope := pair.a.openSchemaPage(t, document, older, crdt.New())
	if scope != "read-write" {
		t.Fatalf("before the bump old page is %s, want read-write", scope)
	}
	built, scope := pair.a.openSchemaPage(t, document, current, crdt.New())
	if scope != "readonly" {
		t.Fatalf("before the bump new page is %s, want readonly", scope)
	}
	hold.hold()
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, raiseBlockSchema); err != nil {
		t.Fatalf("raise the block schema to version %d: %v", current.version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	pair.a.waitForServedSchema(t, "schema with task metadata", func(schema pmdoc.BlockSchema) bool { return schema.Version == current.version })
	testwait.Until(t, fmt.Sprintf("process A to register %d/%d", current.version, current.creatable), func() ([]processes.Process, bool) {
		live, err := processes.Live(ctx, pair.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return live, slices.ContainsFunc(live, func(p processes.Process) bool {
			return p.SchemaVersion == current.version && p.SchemaCreatable == current.creatable
		})
	})
	for _, page := range []*docstest.Peer{editor, built} {
		testwait.Receive(t, "the schema switch to close the existing page socket", page.Ended)
		if code := page.CloseCode(); code != contracts.DocumentSchemaCloseCode {
			t.Errorf("schema switch close=%d, want %d", code, contracts.DocumentSchemaCloseCode)
		}
	}
	if schema := pair.b.servedSchema(t); schema.Version != older.version {
		t.Fatalf("held process serves schema %d, want stale %d", schema.Version, older.version)
	}
	storedState := crdt.EncodeStateAsUpdateV1(want, nil)
	stages := 0
	refused := func(t *testing.T, stage string, uninstalled bool) {
		t.Helper()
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
		for i := 1; i < stages; i++ {
			id := "refused" + strconv.Itoa(i)
			requireLegacyTaskMetadata(t, editor.Doc, id)
			t.Logf("%s: obsolete editor holds %s for handshake replay", stage, id)
		}
		before := storedHead(t, pair, document)
		peer, scope := pair.b.openSchemaPage(t, document, older, editor.Doc)
		defer peer.Close()
		if scope != "readonly" {
			t.Errorf("%s: obsolete editor admitted %s, want readonly", stage, scope)
		}
		testwait.Receive(t, stage+": the initial document answer on the obsolete editor's socket", peer.Answers)
		id := "refused" + strconv.Itoa(stages)
		writer := checkedPageCopy(t, storedState, crdt.ClientID(73210+stages))
		update := docspeer.Transact(writer, legacyTaskEdit(writer, id))
		if len(update) == 0 {
			t.Fatalf("%s: the legacy task %s made no update", stage, id)
		}
		checkedPageApply(t, peer.Doc, update)
		requireLegacyTaskMetadata(t, peer.Doc, id)
		if err := peer.Write(ygsync.EncodeUpdate(update)); err != nil {
			t.Fatalf("%s: send legacy task %s: %v", stage, id, err)
		}
		probe := checkedPageCopy(t, storedState, checkedPageControlClient)
		outcome, err := crdt.ApplyUpdateV1Outcome(probe, update, nil)
		if err != nil || outcome.Parked || len(outcome.Integrated) == 0 {
			t.Fatalf("%s: the attempted edit did not integrate fully on the original stored document: parked=%t, integrated=%d bytes, error=%v",
				stage, outcome.Parked, len(outcome.Integrated), err)
		}
		got := checkedPageRoomDoc(t, peer)
		head := storedHead(t, pair, document)
		if head != before {
			t.Errorf("%s: accepted incompatible task metadata from obsolete editor", stage)
		}
		if difference := checkedPageDifference(got, want); difference != "" {
			t.Errorf("%s: the obsolete editor changed the live room: %s", stage, difference)
		}
		if pending := got.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
			t.Errorf("%s: the room answered with parked content after the obsolete editor's edit: %+v", stage, pending)
		}
		t.Logf("%s: editor=%s; fresh update=%s; stored head %d before dial and after the room's answer", stage, scope, id, before)
	}
	beforeRefusals := storedHead(t, pair, document)
	t.Run("notify held", func(t *testing.T) {
		refused(t, "notify held", true)
	})
	after := hold.cut()
	hold.awaitListen(t, after)
	t.Run("listener reconnect", func(t *testing.T) {
		refused(t, "listener reconnect", true)
	})
	hold.release()
	pair.b.waitForServedSchema(t, "schema with task metadata after releasing notify", func(schema pmdoc.BlockSchema) bool { return schema.Version == current.version })
	awaitSchemaFleet(t, pair.database, current.version, current.creatable)
	pair.b.Terminate(t)
	pair.b.WaitExit(t, "SIGTERM")
	if head := storedHead(t, pair, document); head != beforeRefusals {
		t.Errorf("the process that refused the obsolete editor stored its task metadata by its exit (stored head %d before the refusals, %d after the exit)", beforeRefusals, head)
	}
	pair.b = pair.startHeldSchemaProcess(t, hold)
	pair.b.waitHealthy(t)
	if schema := pair.b.servedSchema(t); schema.Version != current.version {
		t.Fatalf("restarted process serves schema %d, want %d", schema.Version, current.version)
	}
	awaitSchemaFleet(t, pair.database, current.version, current.creatable)
	t.Run("process restart", func(t *testing.T) {
		refused(t, "process restart", false)
	})
	if stages != 3 {
		t.Fatalf("exercised %d stale editor attempts, want all three", stages)
	}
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
	control, scope := pair.a.openSchemaPage(t, document, current, crdt.New())
	if scope != "read-write" {
		t.Fatalf("legacy update control page is %s, want read-write", scope)
	}
	defer control.Close()
	testwait.Receive(t, "the initial document answer on the writable control's socket", control.Answers)
	beforeControl := storedHead(t, pair, document)
	if _, err := control.Send(legacyTaskEdit(control.Doc, "legacycontrol")); err != nil {
		t.Fatalf("send writable legacy task: %v", err)
	}
	requireLegacyTaskMetadata(t, control.Doc, "legacycontrol")
	requireCheckedPageSame(t, checkedPageRoomDoc(t, control), control.Doc, "the writable room after the legacy update")
	testwait.Until(t, "writable room to store the legacy update", func() (int64, bool) {
		head := storedHead(t, pair, document)
		return head, head > beforeControl
	})
	testwait.Until(t, "stored document to retain the legacy task and size", func() (string, bool) {
		text := pair.a.documentText(t, document)
		return text, strings.Contains(text, "#legacycontrol") && strings.Contains(text, `size="45m"`)
	})
	pair.b.Terminate(t)
	pair.b.WaitExit(t, "SIGTERM")
	if text := storedText(t, pair, document); strings.Contains(text, ":::plan_task{#refused") {
		t.Errorf("after the exit of the restarted process that refused the obsolete editor the stored document holds a refused task:\n%s", text)
	}
}

func TestTwoProcessesKeepPlansWritableWhenOneLearnsTaskPullRequests(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	ctx := testwait.Context(t)
	pair := newPair(t)
	readerVersion := planTaskSchemaAttribute(t, readBlockSchemaFile(t), "pull_request").Since
	earlierVersion := readerVersion - 1
	rewindBlockSchemaBelow(t, ctx, pair.database, readerVersion)
	requireTypeNodeValuesAreTheirTuples(t, ctx, pair.database.Pool)
	hold := startSchemaNotifyHold(t, pair.database)
	pair.b = pair.startHeldSchemaProcess(t, hold)
	pair.b.waitHealthy(t)
	hold.awaitListen(t, 0)
	if schema := pair.b.servedSchema(t); schema.Version != earlierVersion {
		t.Fatalf("earlier process serves schema %d, want %d", schema.Version, earlierVersion)
	}

	project := uniqueProjectKey(t, "SCH")
	pair.b.createProject(t, project, "Task pull request rollout")
	_, document := pair.b.createIssueIn(t, project, "Existing task", ":::plan_task{#task}\nReview the update.\n:::\n")

	hold.hold()
	defer hold.release()
	if _, err := pair.database.Pool.Exec(ctx, raiseBlockSchema); err != nil {
		t.Fatalf("raise the block schema to version %d: %v", readerVersion, err)
	}
	pair.a = pair.startProcess(t, nil)
	pair.a.waitHealthy(t)
	if schema := pair.a.servedSchema(t); schema.Version != readerVersion {
		t.Fatalf("reader process serves schema %d, want %d", schema.Version, readerVersion)
	}
	if schema := pair.b.servedSchema(t); schema.Version != earlierVersion {
		t.Fatalf("earlier process serves schema %d while its notification is held, want %d", schema.Version, earlierVersion)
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
