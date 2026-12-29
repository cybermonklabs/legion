package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	askCountFill = func(t *testing.T, database *store.Store) {
		t.Helper()
		worker := &refs.KeptCounts{Pool: database.Pool}
		for range 500 {
			worked, err := worker.Pass(t.Context())
			if err != nil {
				t.Fatalf("a worker's unit: %v", err)
			}
			if !worked {
				return
			}
		}
		t.Fatal("the worker still had work after 500 units")
	}
}

type keptServers struct {
	t        *testing.T
	database *store.Store
	handlers []http.Handler
	workers  []*refs.KeptCounts
}

func newKeptServers(t *testing.T) *keptServers {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	second, err := store.Open(t.Context(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the second process's store: %v", err)
	}
	testcleanup.Add(t, second.Pool.Close)
	other, _, _ := newTestServer(t, testServerOptions{store: second})
	return &keptServers{
		t: t, database: database,
		handlers: []http.Handler{handler, other},
		workers:  []*refs.KeptCounts{{Pool: database.Pool}, {Pool: second.Pool}},
	}
}

func (k *keptServers) settle() {
	k.t.Helper()
	for range 500 {
		worked := false
		for _, worker := range k.workers {
			did, err := worker.Pass(k.t.Context())
			if err != nil {
				k.t.Fatalf("a worker's unit: %v", err)
			}
			worked = worked || did
		}
		if !worked {
			return
		}
	}
	k.t.Fatal("the workers still had work after 500 units")
}

func (k *keptServers) asWorker(statement string, args ...any) {
	k.t.Helper()
	tx, err := k.database.Pool.Begin(k.t.Context())
	if err != nil {
		k.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(k.t.Context()) }()
	if _, err := tx.Exec(k.t.Context(), `set local dispatch.backlink_counts_worker = 'on'`); err != nil {
		k.t.Fatal(err)
	}
	if _, err := tx.Exec(k.t.Context(), statement, args...); err != nil {
		k.t.Fatalf("%s: %v", statement, err)
	}
	if err := tx.Commit(k.t.Context()); err != nil {
		k.t.Fatal(err)
	}
}

func (k *keptServers) read(handler http.Handler, target, login string) []byte {
	k.t.Helper()
	return k.readEach([]keptRead{{handler, target, login}})[0]
}

type keptRead struct {
	handler       http.Handler
	target, login string
}

func (k *keptServers) readEach(reads []keptRead) [][]byte {
	k.t.Helper()
	responses := make([]*httptest.ResponseRecorder, len(reads))
	var group sync.WaitGroup
	for index, read := range reads {
		group.Go(func() {
			responses[index] = dispatchRequest(k.t, read.handler, http.MethodGet, read.target, nil, read.login)
		})
	}
	var logins []string
	for _, read := range reads {
		if !slices.Contains(logins, read.login) {
			logins = append(logins, read.login)
		}
	}
	testwait.Returns(k.t, "the reads as "+strings.Join(logins, " and "), group.Wait)
	bodies := make([][]byte, len(reads))
	for index, response := range responses {
		if response.Code != http.StatusOK {
			k.t.Fatalf("GET %s as %s: status=%d body=%s", reads[index].target, reads[index].login, response.Code, response.Body.String())
		}
		bodies[index] = response.Body.Bytes()
	}
	return bodies
}

func (k *keptServers) expand() {
	k.t.Helper()
	for range 500 {
		var pending bool
		if err := k.database.Pool.QueryRow(k.t.Context(), `select exists (select 1 from backlink_pending)`).Scan(&pending); err != nil {
			k.t.Fatal(err)
		}
		if !pending {
			return
		}
		if _, err := k.workers[0].Pass(k.t.Context()); err != nil {
			k.t.Fatalf("a worker's unit: %v", err)
		}
	}
	k.t.Fatal("a pending row still stood after 500 units")
}

func (k *keptServers) requireAsLive(asks, lists []string, when string) {
	k.t.Helper()
	third, err := store.Open(k.t.Context(), k.database.Pool.Config().ConnString())
	if err != nil {
		k.t.Fatalf("open the third process's store: %v", err)
	}
	defer third.Pool.Close()
	started, _, _, stop := newStoppableTestServer(k.t, testServerOptions{store: third})
	defer stop()
	targets := make([]string, 0, len(asks)+len(lists))
	for _, ask := range asks {
		targets = append(targets, "/api/v1/asks/"+ask)
	}
	targets = append(targets, lists...)
	servers := append(slices.Clone(k.handlers), started)
	logins := []string{"alice", "bob"}
	var probe int64
	if err := k.database.Pool.QueryRow(k.t.Context(), `insert into backlink_pending (kind, key) values ('everything', '') returning id`).Scan(&probe); err != nil {
		k.t.Fatal(err)
	}
	var live []keptRead
	for _, login := range logins {
		for _, target := range targets {
			live = append(live, keptRead{started, target, login})
		}
	}
	answered := k.readEach(live)
	k.asWorker(`delete from backlink_pending where id = $1`, probe)
	var kept []keptRead
	for _, login := range logins {
		for _, handler := range servers {
			for _, target := range targets {
				kept = append(kept, keptRead{handler, target, login})
			}
		}
	}
	keptBodies := k.readEach(kept)
	for at, login := range logins {
		liveBodies := answered[at*len(targets) : (at+1)*len(targets)]
		var differs []string
		for index, body := range keptBodies[at*len(servers)*len(targets) : (at+1)*len(servers)*len(targets)] {
			server, target := index/len(targets), index%len(targets)
			if !bytes.Equal(body, liveBodies[target]) {
				differs = append(differs, fmt.Sprintf("server %d's GET %s answers\n\t%s\nwhere the live read answers\n\t%s", server+1, targets[target], body, liveBodies[target]))
			}
		}
		if len(differs) > 0 {
			k.t.Fatalf("%s, as %s (server 3 started after the write):\n%s", when, login, strings.Join(differs, "\n"))
		}
		counted, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: login}, "ask", asks, refs.AskBacklinkExclusions)
		if err != nil {
			k.t.Fatal(err)
		}
		for index, ask := range asks {
			if count := askReadCount(k.t, liveBodies[index]); count == nil || *count != counted[ask] {
				k.t.Fatalf("%s, GET /api/v1/asks/%s as %s counts %s, want the live statement's %d", when, ask, login, askCountText(count), counted[ask])
			}
		}
	}
}

func (k *keptServers) requireMixed(stored, marked, unfilled, another string) {
	k.t.Helper()
	var counted, markedAsks []string
	var pending bool
	var definition string
	if err := k.database.Pool.QueryRow(k.t.Context(), `select
			array(select target_id from backlink_counts where target_kind = 'ask' and target_id = any($1)),
			array(select distinct target_id from backlink_marks where target_kind = 'ask' and target_id = any($1)),
			exists (select 1 from backlink_pending),
			coalesce((select definition from backlink_counts where target_kind = 'ask' and target_id = $2), '')`,
		[]string{stored, marked, unfilled, another}, another).Scan(&counted, &markedAsks, &pending, &definition); err != nil {
		k.t.Fatal(err)
	}
	want := []string{stored, marked, another}
	slices.Sort(want)
	slices.Sort(counted)
	if !slices.Equal(counted, want) || !slices.Equal(markedAsks, []string{marked}) || pending || definition != "another build" {
		k.t.Fatalf("the kept counts hold counts of %v, marks of %v, a pending row %t and ask %s's definition %q; want counts of %v, a mark of %s alone, no pending row and the definition 'another build'",
			counted, markedAsks, pending, another, definition, want, marked)
	}
}

func (k *keptServers) requireListStored(stored string, asks, lists []string, when string) {
	k.t.Helper()
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, stored)
	defer k.asWorker(`update backlink_counts set count = count - 100 where target_kind = 'ask' and target_id = $1`, stored)
	logins := []string{"alice", "bob"}
	var reads []keptRead
	for _, login := range logins {
		for _, handler := range k.handlers {
			for _, target := range lists {
				reads = append(reads, keptRead{handler, target, login})
			}
		}
	}
	bodies := k.readEach(reads)
	var differs []string
	for _, login := range logins {
		want, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: login}, "ask", asks, refs.AskBacklinkExclusions)
		if err != nil {
			k.t.Fatal(err)
		}
		want[stored] += 100
		for server := range k.handlers {
			for _, target := range lists {
				listed := listedCounts(k.t, bodies[0], asks)
				bodies = bodies[1:]
				for _, ask := range asks {
					counts := listed[ask]
					if len(counts) == 0 || slices.ContainsFunc(counts, func(count int) bool { return count != want[ask] }) {
						differs = append(differs, fmt.Sprintf("server %d's GET %s as %s counts ask %s %v, want %d", server+1, target, login, ask, counts, want[ask]))
					}
				}
			}
		}
	}
	if len(differs) > 0 {
		k.t.Fatalf("%s, with ask %s's stored count set 100 too high:\n\t%s", when, stored, strings.Join(differs, "\n\t"))
	}
}

func listedCounts(t *testing.T, body []byte, asks []string) map[string][]int {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	counts := map[string][]int{}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			id, _ := value["id"].(string)
			if count, ok := value[model.ReferencedByCountKey].(float64); ok && slices.Contains(asks, id) {
				counts[id] = append(counts[id], int(count))
			}
			for _, member := range value {
				walk(member)
			}
		case []any:
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(decoded)
	return counts
}

func (k *keptServers) requireStored(ask, when string) {
	k.t.Helper()
	was := askReadCount(k.t, k.read(k.handlers[0], "/api/v1/asks/"+ask, "alice"))
	if was == nil {
		k.t.Fatalf("%s, server 1's ask read answers no count before the stored count changes", when)
	}
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, ask)
	defer k.asWorker(`update backlink_counts set count = count - 100 where target_kind = 'ask' and target_id = $1`, ask)
	reads := make([]keptRead, len(k.handlers))
	for server, handler := range k.handlers {
		reads[server] = keptRead{handler, "/api/v1/asks/" + ask, "alice"}
	}
	for server, body := range k.readEach(reads) {
		if count := askReadCount(k.t, body); count == nil || *count != *was+100 {
			k.t.Fatalf("%s, server %d's ask read does not answer the stored count: it counts %s with the count set 100 above %d",
				when, server+1, askCountText(count), *was)
		}
	}
}

func askReadCount(t *testing.T, body []byte) *int {
	t.Helper()
	var read struct {
		Ask askBacklinkCount `json:"ask"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode the ask read %s: %v", body, err)
	}
	return read.Ask.ReferencedByCount
}

func askCountText(count *int) string {
	if count == nil {
		return "no count"
	}
	return fmt.Sprint(*count)
}

type keptCountRow struct {
	count   int64
	keys    []string
	deltas  []int64
	storage string
}

func (k *keptServers) stored(ask string) keptCountRow {
	k.t.Helper()
	var row keptCountRow
	if err := k.database.Pool.QueryRow(k.t.Context(), `select count, keys, deltas, storage from backlink_counts where target_kind = 'ask' and target_id = $1`,
		ask).Scan(&row.count, &row.keys, &row.deltas, &row.storage); err != nil {
		k.t.Fatalf("read ask %s's stored count: %v", ask, err)
	}
	return row
}

func (k *keptServers) liveCount(ask string) int {
	k.t.Helper()
	counted, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: "alice"}, "ask", []string{ask}, refs.AskBacklinkExclusions)
	if err != nil {
		k.t.Fatal(err)
	}
	return counted[ask]
}

func (k *keptServers) dump() string {
	k.t.Helper()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		testdb.SkipOutsideCI(k.t, "pg_dump is not on PATH, and this test dumps the database with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	path := filepath.Join(k.t.TempDir(), "dump")
	if _, err := dbcompare.Client(k.t.Context(), dbcompare.Command{
		Program:     "pg_dump",
		Shown:       "--format=custom",
		DatabaseURL: k.database.Pool.Config().ConnString(),
		Args:        []string{"--format=custom", "--file=" + path},
	}); err != nil {
		k.t.Fatal(err)
	}
	return path
}

func (k *keptServers) restore(path string) time.Time {
	k.t.Helper()
	if _, err := exec.LookPath("pg_restore"); err != nil {
		testdb.SkipOutsideCI(k.t, "pg_restore is not on PATH, and this test restores the database with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	_, err := dbcompare.Client(k.t.Context(), dbcompare.Command{
		Program:     "pg_restore",
		Shown:       "--clean --if-exists",
		DatabaseURL: k.database.Pool.Config().ConnString(),
		Args:        []string{"--clean", "--if-exists", path},
	})
	k.t.Logf("pg_restore --clean --if-exists: %v", err)
	var restored time.Time
	if err := k.database.Pool.QueryRow(k.t.Context(), `select now()`).Scan(&restored); err != nil {
		k.t.Fatal(err)
	}
	return restored
}

func (k *keptServers) requireNewStorage(kept string, since time.Time, when string) {
	k.t.Helper()
	rows, err := k.database.Pool.Query(k.t.Context(), `select target_id, storage from backlink_counts where counted_at > $1`, since)
	if err != nil {
		k.t.Fatal(err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Ask, Storage string }])
	if err != nil {
		k.t.Fatal(err)
	}
	if len(counted) == 0 {
		k.t.Fatalf("%s, no worker counted a row since the restore", when)
	}
	for _, row := range counted {
		if row.Storage == kept {
			k.t.Fatalf("%s, ask %s's row was counted under the storage %q, the one the ask's row was counted under before the restore", when, row.Ask, kept)
		}
	}
}

func TestTwoServersAnswerAnAsksKeptCountAsALiveReadAfterEachWrite(t *testing.T) {
	t.Parallel()
	k := newKeptServers(t)
	handler := k.handlers[0]
	createReferenceAPIProject(t, handler, "KEEP")
	issue := createSpecIssue(t, handler, "KEEP", ":::ask{#stored}\nWhich store?\n:::\n\n:::ask{#marked}\nWhich name?\n:::\n\n"+
		":::ask{#unfilled}\nWhich port?\n:::\n\n:::ask{#another}\nWhich region?\n:::\n")
	waitForOpenQuestions(t, handler, issue.Key, 4)
	awaitSettledDocuments(t, k.database)
	stored, marked := blockAskID(t, handler, issue.Key, "stored"), blockAskID(t, handler, issue.Key, "marked")
	unfilled, another := blockAskID(t, handler, issue.Key, "unfilled"), blockAskID(t, handler, issue.Key, "another")
	opened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which release ships first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[writtenRecord](t, opened).ID
	address := func(id string) string { return "dispatch://" + issue.Key + "/ask/" + id }
	cited := address(ask)
	lists := []string{
		"/api/v1/issues/" + issue.Key + "/asks", "/api/v1/inbox", "/api/v1/issues/" + issue.Key,
		"/api/v1/issues/" + issue.Key + "/decisions", "/api/v2/issues/" + issue.Key + "/asks",
	}
	k.settle()
	k.requireAsLive([]string{ask}, lists, "after the ask opened")
	k.requireStored(ask, "after the ask opened")

	write := func(what string, method, target string, body any) *writtenRecord {
		t.Helper()
		response := dispatchRequest(t, handler, method, target, body, "alice")
		if response.Code != http.StatusOK && response.Code != http.StatusCreated && response.Code != http.StatusNoContent {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		k.requireAsLive([]string{ask}, lists, "before the workers count "+what)
		k.settle()
		k.requireAsLive([]string{ask}, lists, "after the workers count "+what)
		k.requireStored(ask, "after the workers count "+what)
		if response.Code == http.StatusNoContent {
			return nil
		}
		written := decodeBody[writtenRecord](t, response)
		return &written
	}
	comment := write("a comment citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Waiting on " + cited + "."})
	write("the comment citing it twice", http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "Waiting on " + cited + ".\n\nAnd " + cited + "."})
	write("a comment citing the spec's asks", http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Waiting on " + address(stored) + ", " + address(marked) + ", " + address(unfilled) + " and " + address(another) + ".",
	})
	write("a message citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "See " + cited + "."})
	citing := write("another ask citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Does " + cited + " hold?"})
	write("the citing ask reworded away", http.MethodPatch, "/api/v1/asks/"+citing.ID, map[string]any{"question": "Does anything hold?"})
	document := createProjectDocument(t, handler, "KEEP", "Rollout notes", "# Rollout notes\n\nWaiting on "+cited+".\n")
	k.requireAsLive([]string{ask}, lists, "before the workers count a document citing the ask")
	k.settle()
	k.requireAsLive([]string{ask}, lists, "after the workers count a document citing the ask")
	write("the document's citation edited away", http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Waiting on " + cited + ".", "with": "Waiting on nothing."}},
	})
	write("the comment deleted", http.MethodDelete, "/api/v1/comments/"+comment.ID, nil)

	k.asWorker(`delete from backlink_counts where target_kind = 'ask' and target_id = $1`, unfilled)
	k.asWorker(`update backlink_counts set definition = 'another build', count = count + 100 where target_kind = 'ask' and target_id = $1`, another)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "And " + address(marked) + ".",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("a comment citing ask %s: status=%d body=%s", marked, response.Code, response.Body.String())
	}
	k.expand()
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, marked)
	k.requireMixed(stored, marked, unfilled, another)
	spec := []string{stored, marked, unfilled, another}
	const mixed = "with the spec's asks stored, marked, with no count and of another build"
	k.requireAsLive(spec, append(slices.Clone(lists), "/api/v1/issues/"+issue.Key+"/events"), mixed)
	k.requireListStored(stored, spec, lists, mixed)

	cut := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	if count := askReadCount(t, k.read(handler, "/api/v1/asks/"+ask+"?as_of="+cut, "alice")); count != nil {
		t.Fatalf("a read of the ask at a cut counts %d, want no count", *count)
	}
}

func TestTwoServersAnswerAnAsksKeptCountAfterARestore(t *testing.T) {
	t.Parallel()
	k := newKeptServers(t)
	handler := k.handlers[0]
	createReferenceAPIProject(t, handler, "KEEP")
	issue := createSpecIssue(t, handler, "KEEP", ":::ask{#restored}\nWhich store?\n:::\n")
	waitForOpenQuestions(t, handler, issue.Key, 1)
	ask := blockAskID(t, handler, issue.Key, "restored")
	cited := "dispatch://" + issue.Key + "/ask/" + ask
	cite := func(what string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Waiting on " + cited + "."}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
	}
	cite("a comment citing the ask")
	createProjectDocument(t, handler, "KEEP", "Rollout notes", "# Rollout notes\n\nWaiting on "+cited+".\n")
	awaitSettledDocuments(t, k.database)
	lists := []string{
		"/api/v1/issues/" + issue.Key + "/asks", "/api/v1/inbox", "/api/v1/issues/" + issue.Key,
		"/api/v1/issues/" + issue.Key + "/decisions", "/api/v2/issues/" + issue.Key + "/asks",
	}
	asks := []string{ask}
	k.settle()
	k.requireAsLive(asks, lists, "before the dump")
	k.requireStored(ask, "before the dump")
	dumped := k.liveCount(ask)
	dump := k.dump()

	establish := func(when string) keptCountRow {
		t.Helper()
		cite("a comment citing the ask " + when)
		k.settle()
		k.requireAsLive(asks, lists, when)
		k.requireStored(ask, when)
		if count := k.liveCount(ask); count == dumped {
			t.Fatalf("%s, the ask counts %d, as in the dump", when, count)
		}
		return k.stored(ask)
	}

	before := establish("before the first restore")
	restored := k.restore(dump)
	k.requireAsLive(asks, lists, "after the first restore, before any write")
	if count := k.liveCount(ask); count != dumped {
		t.Fatalf("after the first restore the ask counts %d, want the dump's %d", count, dumped)
	}
	k.asWorker(`update backlink_counts set count = $2, keys = $3, deltas = $4, storage = $5 where target_kind = 'ask' and target_id = $1`,
		ask, before.count, before.keys, before.deltas, before.storage)
	if put := k.stored(ask); put.count != before.count || put.storage != before.storage {
		t.Fatalf("the ask's row after the first restore is %+v, want the one it was before, %+v", put, before)
	}
	k.requireAsLive(asks, lists, "after the first restore, with the ask's row as it stood before the restore")

	second := establish("before the second restore")
	k.requireNewStorage(before.storage, restored, "after the first restore")
	restored = k.restore(dump)
	cite("a comment citing the ask after the second restore")
	k.settle()
	k.requireNewStorage(second.storage, restored, "after the second restore")
	k.requireAsLive(asks, lists, "after the second restore and the first write after it counted")
	k.requireStored(ask, "after the second restore and the first write after it counted")
	cite("one more comment citing the ask after the second restore")
	k.requireAsLive(asks, lists, "before the workers count one more write after the second restore")
	k.settle()
	k.requireAsLive(asks, lists, "after the workers count one more write after the second restore")
	k.requireStored(ask, "after the workers count one more write after the second restore")
}
