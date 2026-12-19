package api

import (
	"bytes"
	"encoding/json"
	"net/http"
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

// requireAsLive holds each route that answers an ask's count, read by alice and bob on both
// servers, to the answer of a read whose count is live: the same server's answer while a pending
// row stands, which every kept read answers live under. It also holds the ask read's count to the
// live statement's.
func (k *keptServers) requireAsLive(ask string, targets []string, when string) {
	k.t.Helper()
	for _, login := range []string{"alice", "bob"} {
		kept := make([][][]byte, len(k.handlers))
		for server, handler := range k.handlers {
			for _, target := range targets {
				kept[server] = append(kept[server], k.read(handler, target, login))
			}
		}
		if _, err := k.database.Pool.Exec(k.t.Context(), `insert into backlink_pending (kind, key) values ('probe', '')`); err != nil {
			k.t.Fatal(err)
		}
		for server, handler := range k.handlers {
			for index, target := range targets {
				if live := k.read(handler, target, login); !bytes.Equal(kept[server][index], live) {
					k.t.Fatalf("%s, server %d's GET %s as %s answers\n\t%s\nwhere a live read answers\n\t%s", when, server+1, target, login, kept[server][index], live)
				}
			}
		}
		k.asWorker(`delete from backlink_pending where kind = 'probe'`)
		counted, err := refs.BacklinkCounts(k.t.Context(), k.database.Pool, model.Actor{Kind: "user", ID: login}, "ask", []string{ask}, refs.AskBacklinkExclusions)
		if err != nil {
			k.t.Fatal(err)
		}
		if count := askReadCount(k.t, kept[0][0]); count == nil || *count != counted[ask] {
			k.t.Fatalf("%s, GET /api/v1/asks/%s as %s counts %v, want the live statement's %d", when, ask, login, count, counted[ask])
		}
	}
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
// ask read, the issue's asks and the Inbox answering, on two servers of one database and before
// and after their workers count the write, what a read whose count is live answers. A read at a cut
// answers no count, as before.
func TestTwoServersAnswerAnAsksKeptCountAsALiveReadAfterEachWrite(t *testing.T) {
	t.Parallel()
	k := newKeptServers(t)
	handler := k.handlers[0]
	createReferenceAPIProject(t, handler, "KEEP")
	issue := createReferenceAPIIssue(t, handler, "KEEP")
	opened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which release ships first?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[writtenRecord](t, opened).ID
	cited := "dispatch://" + issue.Key + "/ask/" + ask
	targets := []string{"/api/v1/asks/" + ask, "/api/v1/issues/" + issue.Key + "/asks", "/api/v1/inbox"}
	k.settle()
	k.requireAsLive(ask, targets, "after the ask opened")
	k.requireStored(ask, "after the ask opened")

	write := func(what string, method, target string, body any) *writtenRecord {
		t.Helper()
		response := dispatchRequest(t, handler, method, target, body, "alice")
		if response.Code != http.StatusOK && response.Code != http.StatusCreated && response.Code != http.StatusNoContent {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		k.requireAsLive(ask, targets, "before the workers count "+what)
		k.settle()
		k.requireAsLive(ask, targets, "after the workers count "+what)
		k.requireStored(ask, "after the workers count "+what)
		if response.Code == http.StatusNoContent {
			return nil
		}
		written := decodeBody[writtenRecord](t, response)
		return &written
	}
	comment := write("a comment citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Waiting on " + cited + "."})
	write("the comment citing it twice", http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "Waiting on " + cited + ".\n\nAnd " + cited + "."})
	write("a message citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "See " + cited + "."})
	citing := write("another ask citing the ask", http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Does " + cited + " hold?"})
	write("the citing ask reworded away", http.MethodPatch, "/api/v1/asks/"+citing.ID, map[string]any{"question": "Does anything hold?"})
	document := createProjectDocument(t, handler, "KEEP", "Rollout notes", "# Rollout notes\n\nWaiting on "+cited+".\n")
	k.requireAsLive(ask, targets, "before the workers count a document citing the ask")
	k.settle()
	k.requireAsLive(ask, targets, "after the workers count a document citing the ask")
	write("the document's citation edited away", http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Waiting on " + cited + ".", "with": "Waiting on nothing."}},
	})
	write("the comment deleted", http.MethodDelete, "/api/v1/comments/"+comment.ID, nil)

	cut := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	if count := askReadCount(t, k.read(handler, "/api/v1/asks/"+ask+"?as_of="+cut, "alice")); count != nil {
		t.Fatalf("a read of the ask at a cut counts %d, want no count", *count)
	}
}
