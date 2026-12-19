package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// keptServers is two processes of one database, each a server and its kept count worker.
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
	t.Cleanup(second.Pool.Close)
	other, _, _ := newTestServer(t, testServerOptions{store: second})
	return &keptServers{
		t: t, database: database,
		handlers: []http.Handler{handler, other},
		workers:  []*refs.KeptCounts{{Pool: database.Pool}, {Pool: second.Pool}},
	}
}

// settle runs both workers' units, one by one, until neither has work.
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

// asWorker runs one statement as the kept count's worker does.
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

// read is one route's answer on handler as login.
func (k *keptServers) read(handler http.Handler, target, login string) []byte {
	k.t.Helper()
	response := dispatchRequest(k.t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		k.t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

// expand runs the first worker's units while a pending row stands. Each such unit turns pending
// rows into marks and counts no ask (KeptCounts.Pass), so every mark a write left stays.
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

// requireAsLive holds the read of each of asks and each of lists, read by alice and bob on both
// servers and on a third server started now, after the last write, to the third server's answer
// while a pending row of everything stands, under which every kept read counts live as a build
// without kept counts does: what a process started after the last write answers with its count
// live. It also holds each ask read's count to the live statement's. The live answer is read
// first: the event feed keeps a process's answer under the issue's sequence, so a live read after
// the third server's own read would answer that read's bytes.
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
	for _, login := range []string{"alice", "bob"} {
		var probe int64
		if err := k.database.Pool.QueryRow(k.t.Context(), `insert into backlink_pending (kind, key) values ('everything', '') returning id`).Scan(&probe); err != nil {
			k.t.Fatal(err)
		}
		live := make([][]byte, len(targets))
		for index, target := range targets {
			live[index] = k.read(started, target, login)
		}
		k.asWorker(`delete from backlink_pending where id = $1`, probe)
		var differs []string
		for server, handler := range servers {
			for index, target := range targets {
				if kept := k.read(handler, target, login); !bytes.Equal(kept, live[index]) {
					differs = append(differs, fmt.Sprintf("server %d's GET %s answers\n\t%s\nwhere the live read answers\n\t%s", server+1, target, kept, live[index]))
				}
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
			if count := askReadCount(k.t, live[index]); count == nil || *count != counted[ask] {
				k.t.Fatalf("%s, GET /api/v1/asks/%s as %s counts %v, want the live statement's %d", when, ask, login, count, counted[ask])
			}
		}
	}
}

// requireMixed holds the kept count's tables to the four states the spec's asks are read in: a
// stored count of stored, of marked with a mark of it, of another under another build's definition,
// none of unfilled, and no pending row, so that a read answers stored from its stored count and
// counts the other three live.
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

// requireListStored holds each of lists to stored's stored count beside asks that count live: with
// that count set 100 too high, each list on both servers answers it for stored, as alice and bob
// read it, and each other ask's live count (the live statement's), so the list read the stored
// count of one ask and counted the others live in the same answer.
func (k *keptServers) requireListStored(stored string, asks, lists []string, when string) {
	k.t.Helper()
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, stored)
	defer k.asWorker(`update backlink_counts set count = count - 100 where target_kind = 'ask' and target_id = $1`, stored)
	var differs []string
	for _, login := range []string{"alice", "bob"} {
		want, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: login}, "ask", asks, refs.AskBacklinkExclusions)
		if err != nil {
			k.t.Fatal(err)
		}
		want[stored] += 100
		for server, handler := range k.handlers {
			for _, target := range lists {
				listed := listedCounts(k.t, k.read(handler, target, login), asks)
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

// listedCounts is every count body answers for one of asks, by ask: each object that carries the
// ask's id beside referenced_by_count, as an ask row, a Decisions question and an ask event's
// payload do.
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

// requireStored holds ask's stored count to the one the read answers: one set 100 too high is what
// GET /api/v1/asks/{id} answers on both servers.
func (k *keptServers) requireStored(ask, when string) {
	k.t.Helper()
	was := askReadCount(k.t, k.read(k.handlers[0], "/api/v1/asks/"+ask, "alice"))
	k.asWorker(`update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, ask)
	defer k.asWorker(`update backlink_counts set count = count - 100 where target_kind = 'ask' and target_id = $1`, ask)
	for server, handler := range k.handlers {
		if count := askReadCount(k.t, k.read(handler, "/api/v1/asks/"+ask, "alice")); count == nil || *count != *was+100 {
			k.t.Fatalf("%s, server %d's ask read does not answer the stored count: it counts %v with the count set 100 above %d",
				when, server+1, count, *was)
		}
	}
}

// askReadCount is the count an ask read's answer carries, nil where it carries none.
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

// Each route write that changes what an ask's count reads - a comment citing it, edited and
// deleted, a message, another ask citing it, edited, and a document citing it, edited - leaves the
// ask read and each list of asks that answers its count (the issue's asks, the Inbox, the issue
// read, the Decisions page and the issue's /api/v2 asks), on two servers of one database and
// before and after their workers count the write, answering what a process started after the
// write answers with its count live. Then one list holds the spec's four asks at once - one
// stored, one marked by a write the workers have not counted, one with no count and one counted
// under another build's definition - and every list, the issue's event feed among them, still
// answers as that process does. The marked ask's and the other build's stored counts stand 100
// too high, which a read that skipped the mark or the definition check would answer; and with the
// stored ask's set 100 too high each list answers that, so it read that ask's stored count beside
// the three it counted live. A read at a cut answers no count, as before.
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
