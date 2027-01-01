//go:build twobuild

package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAFailedMigrateStepLeavesTheEarlierBuildServingEveryRequest(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openPreviousBuild(t))
	binary := candidateWithLaneMigration(t, "blocked", `alter table projects add column twobuild_pending int;`)
	var old [2]*dispatchProcess
	dispatchSlots.reserve(t, len(old))
	var pids [len(old)]int
	var instances [len(old)]string
	for i := range old {
		old[i] = b.startPrevious(t, nil)
		pids[i] = old[i].Cmd.Process.Pid
		registered := testwait.Until(t, fmt.Sprintf("PID %d to join the registry", pids[i]), func() ([]string, bool) {
			instances := laneRegistry(t, b.database)
			return instances, len(instances) == i+1
		})
		for _, instance := range registered {
			if !slices.Contains(instances[:i], instance) {
				instances[i] = instance
				break
			}
		}
	}
	ctx := testwait.Context(t)
	if err := b.database.Migrate(ctx); err != nil {
		t.Fatalf("apply the candidate's migrations before the planted one: %v", err)
	}
	holder, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table projects in access share mode`); err != nil {
		t.Fatal(err)
	}

	reads := make([]*laneReadStream, 0, len(old))
	for _, p := range old {
		stream := startLaneReadStream(t, p, laneReadProjects, 20*time.Millisecond)
		stream.waitForAnswer(t)
		reads = append(reads, stream)
	}
	step := startLaneMigrate(t, binary, b.databaseURL(t), lanePage(t), map[string]string{migrateTestRetryBudgetSetting: "6s"})
	testwait.Eventually(t, "the planted migration waiting for ACCESS EXCLUSIVE on projects", func() bool {
		select {
		case <-step.Exited:
			t.Fatalf("migrate did not reach the planted lock:\n%s", step.Output)
		default:
		}
		return migrateRead[bool](t, b.database, `select exists (
			select from pg_locks where relation = 'public.projects'::regclass
			and database = (select oid from pg_database where datname = current_database())
			and mode = 'AccessExclusiveLock' and not granted
		)`)
	})
	finishLaneMigrate(t, step, 1)
	output := step.Output.String()
	if !strings.Contains(output, "twobuild_blocked.up.sql") ||
		(!strings.Contains(output, "lock timeout") && !strings.Contains(output, "lock_timeout")) {
		t.Fatalf("migrate did not fail on the planted migration's lock wait:\n%s", output)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for i, stream := range reads {
		stream.finish(t, 0)
		select {
		case <-old[i].Exited:
			t.Fatalf("earlier process %d exited: %s", pids[i], old[i].Output)
		default:
		}
		if err := syscall.Kill(pids[i], 0); err != nil {
			t.Errorf("original PID %d (registry instance %s) is not running: %v", pids[i], instances[i], err)
		}
		getJSON(t, old[i], laneReadProjects, nil)
	}
	registered := laneRegistry(t, b.database)
	if len(registered) != len(instances) {
		t.Errorf("registry after failed migrate = %v, want exactly %v", registered, instances)
	}
	for i, instance := range instances {
		if !slices.Contains(registered, instance) {
			t.Errorf("registry no longer names instance %s of PID %d: %v", instance, pids[i], registered)
		}
	}
}

func laneRead(ctx context.Context, p *dispatchProcess, path string) (time.Duration, error) {
	begin := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 2*pgmigrate.LockTimeout+5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url(path), nil)
	if err != nil {
		return 0, err
	}
	req.Header = asUser(dispatchTestLogin)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return time.Since(begin), err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
		return time.Since(begin), fmt.Errorf("status %d: %s (read error: %v)", res.StatusCode, body, err)
	}
	_, err = io.Copy(io.Discard, res.Body)
	return time.Since(begin), err
}

type laneReadStats struct {
	failed int
	first  error
}

type laneReadStream struct {
	p              *dispatchProcess
	path           string
	answers        atomic.Int64
	longest        atomic.Int64
	stats          laneReadStats
	stopSubmitting func()
	done           <-chan struct{}
}

func startLaneReadStream(t *testing.T, p *dispatchProcess, path string, pace time.Duration) *laneReadStream {
	t.Helper()
	stream := &laneReadStream{p: p, path: path}
	ctx := testwait.Context(t)
	stop, done := make(chan struct{}), make(chan struct{})
	stream.stopSubmitting = sync.OnceFunc(func() { close(stop) })
	stream.done = done
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			elapsed, err := laneRead(ctx, p, path)
			if ns := elapsed.Nanoseconds(); ns > stream.longest.Load() {
				stream.longest.Store(ns)
			}
			if err != nil {
				stream.stats.failed++
				if stream.stats.first == nil {
					stream.stats.first = err
				}
			}
			stream.answers.Add(1)
			if pace > 0 {
				select {
				case <-stop:
					return
				case <-time.After(pace):
				}
			}
		}
	}()
	t.Cleanup(func() { stream.stopSubmitting(); <-stream.done })
	return stream
}

func (s *laneReadStream) waitForAnswer(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "a response from "+s.p.url(s.path), func() bool { return s.answers.Load() > 0 })
}

func (s *laneReadStream) finish(t *testing.T, bound time.Duration) {
	t.Helper()
	s.stopSubmitting()
	<-s.done
	count := s.answers.Load()
	longest := time.Duration(s.longest.Load())
	t.Logf("%s: %d responses, %d failed, longest %s", s.p.url(s.path), count, s.stats.failed, longest)
	if count == 0 || s.stats.failed != 0 {
		t.Errorf("%s: %d requests, %d failed; first failure: %v", s.p.url(s.path), count, s.stats.failed, s.stats.first)
	}
	if bound > 0 && longest > bound {
		t.Errorf("%s: longest read %s exceeded %s", s.p.url(s.path), longest, bound)
	}
}

// The previous release serves an open document while this tree's migrations run. It reads the block
// schema again at each change of the store and closes every document connection where what it serves
// has changed, so a migration that changes that cuts off whoever types.
//
// The connection is judged once that server has read the store that the migrations left and has
// finished with it. Its installer makes one pass after another, so a second read that has begun shows
// that the pass of the first has ended, and a held lock on graph_nodes shows each read as it begins.
func TestThisTreesMigrationsLeaveThePreviousReleasesDocumentConnectionsOpen(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openPreviousBuild(t))
	dispatchSlots.reserve(t, 1)
	previous := b.startPrevious(t, nil)
	project := uniqueProjectKey(t, "OPEN")
	previous.createProject(t, project, "Typing while a release migrates")
	_, artifactID := createDocument(t, previous, project, "A document open while a release migrates", transitionRender)
	editor := openPageEditor(t, previous, artifactID, b.previousPage(t), transitionRender)
	before := servedSchemaMembers(t, previous)
	requireOpen := func(when string) {
		t.Helper()
		select {
		case <-editor.Ended:
			t.Fatalf("%s, the %s has closed the document connection with code %d, and it serves the block schema that it served before the migrations",
				when, b.previousName(), editor.CloseCode())
		default:
		}
	}

	b.migrateLane(t, b.executable)
	b.awaitSchemaPass(t)
	if changed := changedMembers(before, servedSchemaMembers(t, previous)); len(changed) > 0 {
		testwait.Receive(t, "the "+b.previousName()+" to close the document connection for a block schema that changed: "+strings.Join(changed, "; "), editor.Ended)
		t.Fatalf("this tree's migrations made the %s, still running, close the open document connection (code %d), and whoever types loses the cursor. "+
			"It now serves these members of its block schema otherwise: %s. "+
			"Let the migration raise `version` alone and leave each number that a running release serves: a build creates an element from the later of the store's number and its own in pmdoc/schema/blocks.json (pmdoc.Install), so a creation is put off there.",
			b.previousName(), editor.CloseCode(), strings.Join(changed, "; "))
	}
	requireOpen("after this tree's migrations")
	const typed = "typed while the release migrates"
	replaceText(t, editor, transitionSeed, typed)
	requireEditLands(t, previous, artifactID, typed+"\n", "after this tree's migrations")
	requireOpen("after an edit that followed this tree's migrations")

	const control = "types.callout.attributes.kind.creatable_since"
	migrateSQL(t, b.database, `
		with moved as (
			update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', to_jsonb($1::int))
			where kind = 'attribute' and id = 'callout/kind' returning id
		)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'attribute', id, 'creatable_since', 'value', $1::int::text, now(), '{"kind":"system","id":"twobuild-control"}'::jsonb, 0, true from moved`,
		b.previousManifest(t).Version+1)
	testwait.Receive(t, "the control, a moved number that the "+b.previousName()+" serves, to close the document connection", editor.Ended)
	if code := editor.CloseCode(); code != contracts.DocumentSchemaCloseCode {
		t.Errorf("the control closed the document connection with code %d, want %d", code, contracts.DocumentSchemaCloseCode)
	}
	if changed := changedMembers(before, servedSchemaMembers(t, previous)); len(changed) != 1 || !strings.HasPrefix(changed[0], control+" ") {
		t.Errorf("the control moved %s alone, and the %s serves these members otherwise: %q", control, b.previousName(), changed)
	}
}

func (b *twoBuilds) awaitSchemaPass(t *testing.T) {
	t.Helper()
	b.awaitSchemaRead(t, "a read of the migrated block schema to begin")
	b.awaitSchemaRead(t, "the pass of that read to end and the next read to begin")
}

func (b *twoBuilds) awaitSchemaRead(t *testing.T, what string) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := b.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table graph_nodes in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	migrateSQL(t, b.database, `select pg_notify($1, '')`, schemanodes.Channel)
	testwait.Eventually(t, what+": the "+b.previousName()+"'s select of the highest attributes->>'version' of the block types, waiting for graph_nodes (schemanodes.Read at that release; where it reads them by another statement, this wait looks for the wrong one)", func() bool {
		return migrateRead[bool](t, b.database, `select exists (
			select from pg_locks held join pg_stat_activity reader on reader.pid = held.pid
			where held.relation = 'public.graph_nodes'::regclass and not held.granted
			and reader.datname = current_database()
			and reader.query like '%attributes->>''version''%' and reader.query like '%block_type%'
		)`)
	})
}

func servedSchemaMembers(t *testing.T, p *dispatchProcess) map[string]string {
	t.Helper()
	var schema struct {
		Version any `json:"version"`
		Nodes   any `json:"nodes"`
		Marks   any `json:"marks"`
		Types   any `json:"types"`
	}
	getJSON(t, p, "/api/v2/block-schema", &schema)
	members := map[string]string{}
	var add func(path string, value any)
	add = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, member := range value {
				add(path+"."+name, member)
			}
		case []any:
			for index, member := range value {
				name := strconv.Itoa(index)
				if object, ok := member.(map[string]any); ok && object["name"] != nil {
					name = fmt.Sprint(object["name"])
				}
				add(path+"."+name, member)
			}
		default:
			members[path] = fmt.Sprint(value)
		}
	}
	add("version", schema.Version)
	add("nodes", schema.Nodes)
	add("marks", schema.Marks)
	add("types", schema.Types)
	if len(members) == 0 {
		t.Fatal("the served block schema has no member to compare")
	}
	return members
}

func changedMembers(before, after map[string]string) []string {
	var changed []string
	for _, path := range slices.Sorted(maps.Keys(before)) {
		if now, held := after[path]; !held {
			changed = append(changed, path+" "+before[path]+" -> none")
		} else if now != before[path] {
			changed = append(changed, path+" "+before[path]+" -> "+now)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(after)) {
		if _, held := before[path]; !held {
			changed = append(changed, path+" none -> "+after[path])
		}
	}
	return changed
}

// Two servers of the previous release serve an open document while this tree's migrations run, and
// beside a server of this build after them. Such a server reads the block types again where a
// change of one is announced and closes the document where what it serves has changed, so the
// migrations announce none. Every server closes a page that may drop what a live server creates.
func TestAnOpenPageOfThePreviousReleaseWritesThroughTheMigrationsAndBesideThisBuild(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openPreviousBuild(t))
	b.heartbeat = quickFleetHeartbeat
	dispatchSlots.reserve(t, 3)
	old := [2]*dispatchProcess{b.startPrevious(t, nil), b.startPrevious(t, nil)}
	project := uniqueProjectKey(t, "OPEN")
	old[0].createProject(t, project, "Typing while a release rolls out")
	page := b.documentSides(t)[0].page
	var documents, texts [len(old)]string
	var editors [len(old)]*docstest.Peer
	for i, server := range old {
		_, documents[i] = createDocument(t, server, project, fmt.Sprintf("Document %d, open while a release rolls out", i+1), transitionRender)
		editors[i], texts[i] = openPageEditor(t, server, documents[i], page, transitionRender), transitionSeed
	}
	typed := func(when string) {
		t.Helper()
		for i, server := range old {
			select {
			case <-editors[i].Ended:
				t.Fatalf("%s, server %d of the %s has closed its open document (code %d), and whoever types loses the cursor", when, i+1, b.previousName(), editors[i].CloseCode())
			default:
			}
			next := "typed " + when
			replaceText(t, editors[i], texts[i], next)
			requireEditLands(t, server, documents[i], next+"\n", when)
			texts[i] = next
		}
	}

	announced := listenForChangedTypes(t, b.database)
	b.migrateLane(t, b.executable)
	if changes := announced(); changes > 0 {
		for i := range old {
			testwait.Receive(t, fmt.Sprintf("server %d of the %s to read the changed block types and close its open document", i+1, b.previousName()), editors[i].Ended)
		}
		t.Fatalf("this tree's migrations announced %d changes of the block types, and both servers of the %s closed their open documents (codes %d and %d): whoever types loses the cursor",
			changes, b.previousName(), editors[0].CloseCode(), editors[1].CloseCode())
	}
	typed("after the migrations")

	b.startCurrent(t, nil)
	awaitAdmissionRecheck(t, old[:]...)
	typed("beside a server of this build")
}

// listenForChangedTypes answers how many changes of the block types were announced since it began.
func listenForChangedTypes(t *testing.T, db *store.Store) func() int {
	t.Helper()
	const mark = "twobuild_types_mark"
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, channel := range []string{schemanodes.Channel, mark} {
		if _, err := conn.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return func() int {
		t.Helper()
		migrateSQL(t, db, `select pg_notify($1, '')`, mark)
		for heard := 0; ; heard++ {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("wait for the mark after the migrations: %v", err)
			}
			if notification.Channel == mark {
				return heard
			}
		}
	}
}
