package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/testexec"
)

// The store reads the kept tip with select_sequential_consistency and inserts a run's tip with a
// quorum of every replica, one insert at a time, as the job's login. The control: before settle
// read the quorum, it refuses the insert and sends nothing.
func TestCodeSurvivalStoreSendsJSONRowsWithTheJobLogin(t *testing.T) {
	const row = `{"repository":"example-org/example-repo","read_at":"2026-01-01 00:00:00.000","tip":"abc","start_at":"2026-01-01 00:00:00.000"}` + "\n"
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Header.Get("X-ClickHouse-User") != "job" || r.Header.Get("X-ClickHouse-Key") != "test-password" ||
			r.URL.Query().Get("wait_end_of_query") != "1" || r.URL.Query().Get("output_format_json_quote_64bit_integers") != "0" {
			t.Errorf("invalid ClickHouse request: %v", err)
		}
		switch requests {
		case 1:
			if !strings.HasPrefix(string(body), "SELECT tip,") || !strings.HasSuffix(string(body), " SETTINGS select_sequential_consistency = 1 FORMAT JSONEachRow") {
				t.Errorf("unexpected SELECT: %q", body)
			}
			fmt.Fprintln(w, `{"tip":"abc","start_ms":1767225600000}`)
		case 2:
			if string(body) != "INSERT INTO events.code_tips SETTINGS deduplicate_insert = 'disable', insert_quorum = 2, insert_quorum_parallel = 0 FORMAT JSONEachRow\n"+row {
				t.Errorf("unexpected INSERT: %q", body)
			}
		default:
			t.Errorf("unexpected request %d: %q", requests, body)
		}
	}))
	t.Cleanup(server.Close)
	store := &clickhouseCodeStore{client: telemetry.NewClient(server.URL, telemetry.Login{User: "job", Password: "test-password"})}
	ctx := t.Context()
	if kept, err := store.keptTip(ctx, survivalRepo); err != nil || kept != (keptTip{Tip: "abc", StartMillis: 1767225600000}) {
		t.Fatalf("keptTip = %+v, %v, want the stored tip", kept, err)
	}
	if err := store.insert(ctx, "code_tips", []byte(row)); err == nil || requests != 1 {
		t.Fatalf("control: an insert before settle = %v after %d requests, want a refusal and no request", err, requests)
	}
	store.quorum = 2
	if err := store.insert(ctx, "code_tips", []byte(row)); err != nil {
		t.Fatal(err)
	}
}

// fakeReplica answers the statements settle sends one replica: which replica it is and which Keeper
// registers, the job's running statements, each read once per answer in running until it is empty,
// the kill, and the syncs. A read of system.replicas answers the replica's name, the registered
// replicas and, for a read of their count, how many they are.
type fakeReplica struct {
	t          *testing.T
	name       string
	registered []string
	running    [][]string
	syncErr    bool
	sent       []string
	server     *httptest.Server
}

func newFakeReplica(t *testing.T, name string, running ...[]string) *fakeReplica {
	r := &fakeReplica{t: t, name: name, running: running}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		statement := string(body)
		r.sent = append(r.sent, statement)
		switch {
		case statement == runningStatements:
			if len(r.running) > 0 {
				for _, id := range r.running[0] {
					fmt.Fprintf(w, `{"query_id":%q}`+"\n", id)
				}
				r.running = r.running[1:]
			}
		case strings.HasPrefix(statement, "KILL QUERY "):
		case strings.HasPrefix(statement, "SYSTEM SYNC REPLICA "):
			if r.syncErr {
				w.Header().Set("X-ClickHouse-Exception-Code", "159")
				http.Error(w, "Code: 159. DB::Exception: SYNC REPLICA: command timed out", http.StatusInternalServerError)
			}
		case strings.HasPrefix(statement, "SELECT ") && strings.Contains(statement, " FROM system.replicas"):
			row, _ := json.Marshal(map[string]any{"replica_name": r.name, "registered": r.registered, "total_replicas": len(r.registered)})
			fmt.Fprintf(w, "%s\n", row)
		default:
			t.Errorf("a replica got %q", statement)
		}
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *fakeReplica) client() replicaClient {
	return replicaClient{address: r.server.URL, client: telemetry.NewClient(r.server.URL, telemetry.Login{User: "job"})}
}

// settleStore is a store whose host resolves to replicas, the first pinned. Each replica with no
// registered replicas of its own has Keeper register those replicas' names.
func settleStore(replicas ...*fakeReplica) *clickhouseCodeStore {
	store := &clickhouseCodeStore{}
	var names []string
	for _, replica := range replicas {
		store.replicas = append(store.replicas, replica.client())
		names = append(names, replica.name)
	}
	for _, replica := range replicas {
		if replica.registered == nil {
			replica.registered = names
		}
	}
	store.client = store.replicas[0].client
	return store
}

// settle reads which replica answers at each address, then the job's running statements on every
// replica, kills those it finds and reads again, then syncs the pinned replica's copy of each table
// a run writes; the quorum is every replica. Each refusal ends it before the next step: a statement
// that survives its kill, before any sync; a sync that fails, before the quorum is set, so the run
// can insert nothing.
func TestCodeSurvivalSettlesTheStoreBeforeTheRunStamps(t *testing.T) {
	ctx := context.Background()
	pinned, other := newFakeReplica(t, "replica-0"), newFakeReplica(t, "replica-1", []string{"left-insert"})
	store := settleStore(pinned, other)
	if err := store.settle(ctx); err != nil || store.quorum != 2 {
		t.Fatalf("settle = %v with quorum %d, want success and quorum 2", err, store.quorum)
	}
	if want := []string{replicaNames, runningStatements, "KILL QUERY WHERE user = currentUser() AND query_id IN ('left-insert') SYNC", runningStatements}; !slices.Equal(other.sent, want) {
		t.Errorf("the other replica got %q, want %q", other.sent, want)
	}
	if want := []string{replicaNames, runningStatements, "SYSTEM SYNC REPLICA events.code_removals", "SYSTEM SYNC REPLICA events.code_line_versions",
		"SYSTEM SYNC REPLICA events.code_tips"}; !slices.Equal(pinned.sent, want) {
		t.Errorf("the pinned replica got %q, want %q", pinned.sent, want)
	}

	t.Run("a statement that survives its kill", func(t *testing.T) {
		pinned, other := newFakeReplica(t, "replica-0"), newFakeReplica(t, "replica-1", []string{"left-insert"}, []string{"left-insert"})
		store := settleStore(pinned, other)
		if err := store.settle(ctx); err == nil || !strings.Contains(err.Error(), "left-insert") || store.quorum != 0 {
			t.Fatalf("settle = %v with quorum %d, want a refusal naming left-insert", err, store.quorum)
		}
		if slices.ContainsFunc(pinned.sent, func(s string) bool { return strings.HasPrefix(s, "SYSTEM SYNC REPLICA") }) {
			t.Errorf("settle synced after a statement survived its kill: %q", pinned.sent)
		}
	})
	t.Run("a sync that fails", func(t *testing.T) {
		pinned := newFakeReplica(t, "replica-0")
		pinned.syncErr = true
		store := settleStore(pinned)
		if err := store.settle(ctx); err == nil || store.quorum != 0 {
			t.Fatalf("settle = %v with quorum %d, want a refusal", err, store.quorum)
		}
		if err := store.insert(ctx, "code_line_versions", []byte("{}\n")); err == nil {
			t.Fatal("an insert after a failed settle succeeded")
		}
	})
}

// settle refuses the run, before it kills, syncs or sets a quorum, unless the addresses the store's
// host resolves to reach every replica Keeper registers for events.code_tips, each at one address,
// naming what does not match. A settle that compares nothing passes the missing address, the two
// addresses of one replica and the unregistered one, and refuses the address that does not answer
// only after it read the pinned replica's statements. The control is
// TestCodeSurvivalSettlesTheStoreBeforeTheRunStamps: an address of each registered replica settles
// with a quorum of two.
func TestCodeSurvivalRefusesToStampUnlessItReachesEveryReplica(t *testing.T) {
	ctx := context.Background()
	both := []string{"replica-0", "replica-1"}
	for _, row := range []struct {
		name  string
		build func(t *testing.T) ([]*fakeReplica, string)
	}{
		{"an address missing", func(t *testing.T) ([]*fakeReplica, string) {
			pinned := newFakeReplica(t, "replica-0")
			pinned.registered = both
			return []*fakeReplica{pinned}, "no address reaches [replica-1]"
		}},
		{"an address that does not answer", func(t *testing.T) ([]*fakeReplica, string) {
			pinned, gone := newFakeReplica(t, "replica-0"), newFakeReplica(t, "replica-1")
			gone.server.Close()
			return []*fakeReplica{pinned, gone}, gone.server.URL
		}},
		{"two addresses of one replica", func(t *testing.T) ([]*fakeReplica, string) {
			pinned, again := newFakeReplica(t, "replica-0"), newFakeReplica(t, "replica-0")
			pinned.registered, again.registered = both, both
			return []*fakeReplica{pinned, again}, "replica replica-0 of events.code_tips answers at both"
		}},
		{"an address of a replica Keeper does not register", func(t *testing.T) ([]*fakeReplica, string) {
			pinned, stray := newFakeReplica(t, "replica-0"), newFakeReplica(t, "replica-9")
			pinned.registered, stray.registered = both, both
			return []*fakeReplica{pinned, stray}, "no address reaches [replica-1]; Keeper registers no [replica-9]"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			replicas, want := row.build(t)
			store := settleStore(replicas...)
			if err := store.settle(ctx); err == nil || !strings.Contains(err.Error(), want) || store.quorum != 0 {
				t.Fatalf("settle = %v with quorum %d, want a refusal naming %q", err, store.quorum, want)
			}
			for _, replica := range replicas {
				if sent := slices.DeleteFunc(slices.Clone(replica.sent), func(s string) bool { return s == replicaNames }); len(sent) > 0 {
					t.Errorf("settle sent %q to %s after it found the replicas do not match", sent, replica.name)
				}
			}
		})
	}
}

// A sync that fails or times out stops the run before it stamps or inserts anything, and before it
// asks GitHub anything.
func TestCodeSurvivalStopsBeforeAnyInsertWhenTheStoreDoesNotSettle(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	store.settleErr = errors.New("Code: 159. DB::Exception: SYNC REPLICA events.code_tips: command timed out")
	err := survivalJobAt(t, store, h.remote, github, at(80)).run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "SYNC REPLICA") {
		t.Fatalf("run = %v, want the sync's refusal", err)
	}
	if len(store.inserts) > 0 || github.requests > 0 {
		t.Fatalf("the refused run wrote %+v and sent GitHub %d requests", store.inserts, github.requests)
	}
}

// historyStore lists the repository from survivalT0 and holds its received pull request messages.
func historyStore(t *testing.T, h *survivalHistory) *fakeCodeStore {
	return &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.storedMessages(survivalRepo)}
}

func historyGitHub(t *testing.T, h *survivalHistory, token string) *fakeGitHub {
	github := newFakeGitHub(t, token, h.githubPages(), 2, map[string]string{"3": body3})
	github.answer(h.m2, h.githubPages()[1][0])
	return github
}

func runJob(t *testing.T, job *codeSurvivalJob) {
	t.Helper()
	if err := job.run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func requireView(t *testing.T, what string, got, want survivalView) {
	t.Helper()
	if !equalViews(got, want) {
		t.Fatalf("%s: rows%s\nwant%s", what, got, want)
	}
}

func TestCodeSurvivalWritesEachPullRequestOnceItIsDue(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")

	// Day 35: #1 (mark day 31) and #2 (mark day 32) are two days past their marks; #3 (mark day
	// 34) waits until day 36 and #4 until day 72.
	runJob(t, survivalJobAt(t, store, h.remote, github, at(35)))
	full := h.historyView()
	requireView(t, "day 35", store.view(), full.without(3, 4))
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{h.m4}) {
		t.Fatalf("tips after the first run = %v, want [%s]", tips, h.m4)
	}

	written := len(store.inserts)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(35).Add(time.Hour)))
	if extra := store.inserts[written:]; len(extra) > 0 {
		t.Fatalf("a run with nothing new wrote %+v", extra)
	}

	// A second before #3 is two days past its mark, it is still not written.
	runJob(t, survivalJobAt(t, store, h.remote, github, at(36).Add(-time.Second)))
	if extra := store.inserts[written:]; len(extra) > 0 {
		t.Fatalf("a run a second before #3 came due wrote %+v", extra)
	}

	// #3's row and then the tip again, under the same tip: the kept tip's read covers the new row.
	runJob(t, survivalJobAt(t, store, h.remote, github, at(36)))
	extra := store.inserts[written:]
	if len(extra) != 2 || extra[0].table != "code_line_versions" || strings.Count(extra[0].body, "\n") != 1 || extra[1].table != "code_tips" {
		t.Fatalf("day 36 wrote %+v, want one code_line_versions row, #3's, and then the tip", extra)
	}
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{h.m4, h.m4}) {
		t.Fatalf("tips after day 36 = %v, want [%s %s]", tips, h.m4, h.m4)
	}
	requireView(t, "day 36", store.view(), full.without(4))
}

func TestCodeSurvivalTakesPullRequestFactsFromTheStoreThenGitHub(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "test-token")

	runJob(t, survivalJobAt(t, store, h.remote, github, at(80)))
	for _, insert := range store.inserts {
		for _, text := range survivalTexts {
			if strings.Contains(insert.body, text) {
				t.Fatalf("events.%s holds %q, a title or body", insert.table, text)
			}
		}
	}

	// #1 and #4 from their messages (GitHub's #1 has a later title), #2 from GitHub's list, read
	// to the page that ends before the start (fakeGitHub fails a later read), and #3 from its
	// message with the body GitHub serves for it, since the message carries only its first part.
	requireView(t, "day 80", store.view(), h.historyView())
	if !slices.Equal(github.bodyReads, []string{"3"}) {
		t.Fatalf("read the bodies of %v from GitHub, want #3's alone", github.bodyReads)
	}
}

// TestCodeSurvivalFollowsTheFirstParentHistory runs the job across three pushes, each compared with
// a run over the same branch from an empty store.
func TestCodeSurvivalFollowsTheFirstParentHistory(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	fresh := func(now time.Time) survivalView {
		empty := historyStore(t, h)
		runJob(t, survivalJobAt(t, empty, h.remote, github, now))
		return empty.view()
	}
	full := h.historyView()
	runJob(t, survivalJobAt(t, store, h.remote, github, at(80)))
	requireView(t, "before any push", store.view(), full)

	// Back to #2's merge: #3 and #4 leave the branch, and with #3 its removals of #1's and #2's
	// lines, as does the direct commit's of #2's.
	h.remote.push(h.m2)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(81)))
	lines := h.historyLines()
	one, two := lines[1], lines[2]
	one.LinesSurvived, two.LinesSurvived = 7, 8
	requireView(t, "after the push back to #2", store.view(), survivalView{
		lines:    map[uint64]linesRecord{1: one, 2: two, 3: gone(lines[3]), 4: gone(lines[4])},
		removals: map[uint64][]removalRecord{1: {h.removedBy2(1, 3)}},
	})
	requireView(t, "after the push back to #2, against an empty store", store.view().without(3, 4), fresh(at(81)))
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{h.m4, h.m2}) {
		t.Fatalf("tips = %v, want [%s %s]", tips, h.m4, h.m2)
	}

	// The old tip again, a fast-forward: the kept tip is still on the chain, and the commits the
	// chain gains fall within stored pull requests' marks.
	h.remote.push(h.m4)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(82)))
	requireView(t, "after the old tip came back", store.view(), full)
	requireView(t, "after the old tip came back, against an empty store", store.view(), fresh(at(82)))
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{h.m4, h.m2, h.m4}) {
		t.Fatalf("tips = %v, want [%s %s %s]: the tip differs from the newest kept one", tips, h.m4, h.m2, h.m4)
	}

	// A commit whose first parent is #2's merge's parent and whose second is the kept tip: every
	// stored merge from #2 on is still an ancestor, but on the first-parent chain only #1 is.
	x := h.remote.merge(at(100), h.m1, h.m4)
	h.remote.push(x)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(101)))
	one = lines[1]
	one.LinesSurvived = 10
	requireView(t, "after the second-parent push", store.view(), survivalView{
		lines:    map[uint64]linesRecord{1: one, 2: gone(lines[2]), 3: gone(lines[3]), 4: gone(lines[4])},
		removals: map[uint64][]removalRecord{},
	})
	requireView(t, "after the second-parent push, against an empty store", store.view().without(2, 3, 4), fresh(at(101)))

	written := len(store.inserts)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(102)))
	if extra := store.inserts[written:]; len(extra) > 0 {
		t.Fatalf("a run after the gone rows wrote %+v", extra)
	}
}

func TestCodeSurvivalMeasuresAgainWhenALateCommitLandsBeforeAMark(t *testing.T) {
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 5)})
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	r.push(m1)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
	}}
	github := newFakeGitHub(t, "", [][]map[string]any{{}}, 1, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(40)))

	// A commit with no pull request lands after the run, its committer time day 10, before #1's
	// mark: it removes two of #1's lines, and the kept tip is still on the chain.
	late := r.commit(at(10), "late", map[string]string{"f1.txt": lines("f1", 3, 10)})
	r.push(late)
	runJob(t, survivalJobAt(t, store, r, github, at(41)))
	row := store.view().lines[1]
	if row.LinesAdded != 10 || row.LinesSurvived != 8 || row.Gone != 0 {
		t.Fatalf("#1 after the late commit = %+v, want 10 lines added and 8 standing", row)
	}
}

// stoppedRunHistory is #1 measured by a run on day 40 that committed (10 lines standing), and then
// #2, merged on day 10, before #1's mark, removing two of #1's lines, pushed on top: the next run
// measures #1 again, 8 lines standing and a removal row by #2.
type stoppedRunHistory struct {
	remote    *survivalRemote
	m1, m2    string
	store     *fakeCodeStore
	github    *fakeGitHub
	committed survivalView
}

func newStoppedRunHistory(t *testing.T) *stoppedRunHistory {
	t.Helper()
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 5)})
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	r.push(m1)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
	}}
	github := newFakeGitHub(t, "", [][]map[string]any{{}}, 1, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	committed := store.view()
	if row := committed.lines[1]; row.LinesAdded != 10 || row.LinesSurvived != 10 {
		t.Fatalf("#1 on day 40 = %+v, want 10 lines added and standing", row)
	}
	m2 := r.commit(at(10), "second", map[string]string{"f1.txt": lines("f1", 3, 10)})
	r.push(m2)
	store.messages = append(store.messages, fakeBusMessage{repo: survivalRepo, published: at(10),
		pull: pullMessage{Number: 2, MergeCommit: m2, HeadRef: "feature/two", Author: "octocat", Title: "Two"}})
	return &stoppedRunHistory{remote: r, m1: m1, m2: m2, store: store, github: github, committed: committed}
}

// fresh is the committed view a run at now writes over the remote's branch into an empty store.
func (h *stoppedRunHistory) fresh(t *testing.T, now time.Time) survivalView {
	t.Helper()
	empty := &fakeCodeStore{t: t, listed: h.store.listed, messages: h.store.messages}
	runJob(t, survivalJobAt(t, empty, h.remote, h.github, now))
	return empty.view()
}

// requireStampsAbove fails the test unless every row of a table a run writes that was inserted
// from index written on is stamped after stamp.
func requireStampsAbove(t *testing.T, store *fakeCodeStore, written int, stamp string) {
	t.Helper()
	for _, insert := range store.inserts[written:] {
		if !slices.Contains(runTables, insert.table) {
			continue
		}
		for line := range strings.Lines(insert.body) {
			var row struct {
				CountedAt string `json:"counted_at"`
				ReadAt    string `json:"read_at"`
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			if got := row.CountedAt + row.ReadAt; got <= stamp {
				t.Errorf("events.%s row stamped %s, not after the stopped run's %s", insert.table, got, stamp)
			}
		}
	}
}

// A run that stops after its removals, after its lines, or whose tip the store took but whose
// answer it lost, and then a run whose clock reads the stopped run's millisecond or a time before
// it, over the same branch or the branch back at the kept tip. Each case checks two things apart.
// The raw rows: the stopped run's rows are there, with no tip where the run did not commit, and the
// next run stamps every row above them, so none shares a stamp with the stopped run's. The committed
// result: right after the stop it is the last committed run's (10 lines standing, or 8 where the
// tip landed), and after the next run it equals a run's over the same branch into an empty store,
// each removal once.
func TestCodeSurvivalReadsCommittedRunsOnlyAfterARunStops(t *testing.T) {
	stopped := at(41).Format(millisLayout)
	for _, stop := range []struct {
		name, refuse, lose string
		committed          bool
		raw                map[string]int
	}{
		{name: "after its removals", refuse: "code_line_versions", raw: map[string]int{"code_removals": 1}},
		{name: "after its lines", refuse: "code_tips", raw: map[string]int{"code_removals": 1, "code_line_versions": 1}},
		{name: "with its tip's answer lost", lose: "code_tips", committed: true,
			raw: map[string]int{"code_removals": 1, "code_line_versions": 1, "code_tips": 1}},
	} {
		for _, clock := range []struct {
			name string
			now  time.Time
		}{
			{"in the same millisecond", at(41).Add(500 * time.Microsecond)},
			{"with its clock gone back", at(40).Add(12 * time.Hour)},
		} {
			for _, back := range []bool{false, true} {
				branch := "over the same branch"
				if back {
					branch = "over the branch back at the kept tip"
				}
				t.Run(stop.name+" "+clock.name+" "+branch, func(t *testing.T) {
					h := newStoppedRunHistory(t)
					h.store.refuse, h.store.lose = stop.refuse, stop.lose
					if err := survivalJobAt(t, h.store, h.remote, h.github, at(41)).run(context.Background()); err == nil {
						t.Fatal("the stopped run succeeded")
					}
					for _, table := range runTables {
						stamps := h.store.stampsOf(table, survivalRepo)
						if got := len(slices.DeleteFunc(stamps, func(at string) bool { return at != stopped })); got != stop.raw[table] {
							t.Errorf("raw: events.%s holds %d rows of the stopped run's stamp, want %d", table, got, stop.raw[table])
						}
					}
					after := h.store.view()
					if stop.committed {
						if row := after.lines[1]; row.LinesSurvived != 8 || len(after.removals[1]) != 1 {
							t.Errorf("committed: after the stop #1 reads %s, want the stopped run's 8 lines and #2's removal", after)
						}
					} else {
						requireView(t, "committed: after the stop", after, h.committed)
					}

					h.store.refuse, h.store.lose = "", ""
					if back {
						h.remote.push(h.m1)
					}
					written := len(h.store.inserts)
					runJob(t, survivalJobAt(t, h.store, h.remote, h.github, clock.now))
					requireStampsAbove(t, h.store, written, stopped)
					requireView(t, "committed: after the next run, against an empty store", h.store.view(), h.fresh(t, clock.now))
				})
			}
		}
	}
}

// An earlier run's first insert, whose client lost the answer while its part waited for its
// quorum, or while the insert still ran, lands after that run stopped. settle takes it in before
// the next run stamps, by its sync and by its kill, so the next run, with its clock at the stopped
// run's millisecond or behind it, stamps above it and its committed result equals a run's into an
// empty store. The control: landing after the stamp, as with no sync and no kill, it is not below
// the next run's stamp, and in the same millisecond the next run's committed result counts its
// removal twice.
func TestCodeSurvivalStampsARunAboveAnEarlierInsertThatLandsLate(t *testing.T) {
	stopped := at(41).Format(millisLayout)
	for _, clock := range []struct {
		name string
		now  time.Time
	}{
		{"in the same millisecond", at(41).Add(500 * time.Microsecond)},
		{"with its clock gone back", at(40).Add(12 * time.Hour)},
	} {
		for _, control := range []bool{false, true} {
			name := clock.name
			if control {
				name = "control: no sync and no kill, " + clock.name
			}
			t.Run(name, func(t *testing.T) {
				h := newStoppedRunHistory(t)
				h.store.lose = "code_removals"
				if err := survivalJobAt(t, h.store, h.remote, h.github, at(41)).run(context.Background()); err == nil {
					t.Fatal("the stopped run succeeded")
				}
				// The removals' part is not there yet: it lands late.
				for _, insert := range h.store.inserts {
					if insert.table == "code_removals" {
						h.store.late = append(h.store.late, insert)
					}
				}
				h.store.removals, h.store.lose, h.store.lateAfterStamp = nil, "", control
				if len(h.store.late) != 1 {
					t.Fatalf("the stopped run's removal inserts are %+v, want one", h.store.late)
				}
				written := len(h.store.inserts)
				runJob(t, survivalJobAt(t, h.store, h.remote, h.github, clock.now))
				var stamps []string
				for _, insert := range h.store.inserts[written:] {
					if insert.table == "code_tips" {
						var tip tipRecord
						if err := json.Unmarshal([]byte(insert.body), &tip); err != nil {
							t.Fatal(err)
						}
						stamps = append(stamps, tip.ReadAt)
					}
				}
				if len(stamps) != 1 {
					t.Fatalf("the next run kept tips %v, want one", stamps)
				}
				if !control {
					if stamps[0] <= stopped {
						t.Errorf("the next run stamped %s, not after the late insert's %s", stamps[0], stopped)
					}
					requireView(t, "committed: after the next run, against an empty store", h.store.view(), h.fresh(t, clock.now))
					return
				}
				if stamps[0] > stopped {
					t.Errorf("control: the next run stamped %s, after the late insert's %s, with no sync and no kill", stamps[0], stopped)
				}
				if clock.now.UnixMilli() == at(41).UnixMilli() {
					if got := len(h.store.view().removals[1]); got != 2 {
						t.Errorf("control: #1's committed result holds %d removal rows, want the late one beside the run's own", got)
					}
				}
			})
		}
	}
}

// TestCodeSurvivalMeasuresAgainWhenNoTipIsKept stores rows with no tip, as a run that stopped
// between its code_lines and code_tips inserts leaves them, and then moves the branch.
func TestCodeSurvivalMeasuresAgainWhenNoTipIsKept(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	runJob(t, survivalJobAt(t, store, h.remote, github, at(80)))
	store.tips = nil
	h.remote.push(h.m2)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(81)))
	if one, two := store.view().lines[1], store.view().lines[2]; one.LinesSurvived != 7 || two.LinesSurvived != 8 {
		t.Fatalf("after the push back to #2 with no kept tip, #1 = %+v and #2 = %+v, want 7 and 8 lines standing", one, two)
	}
}

func TestCodeSurvivalMeasuresAGonePullRequestBackOnTheChain(t *testing.T) {
	r := newSurvivalRemote(t, survivalRepo)
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	m5 := r.commit(at(50), "fifth", map[string]string{"f5.txt": lines("f5", 1, 3)})
	r.push(m5)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
		{repo: survivalRepo, published: at(50), pull: pullMessage{Number: 5, MergeCommit: m5, HeadRef: "feature/five", Author: "octocat", Title: "Five"}},
	}}
	// The store names every commit, the root among them, so GitHub is never read: stopPage 0 fails
	// any list read.
	github := newFakeGitHub(t, "", nil, 0, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(90)))
	if row := store.view().lines[1]; row.LinesAdded != 10 || row.LinesSurvived != 10 {
		t.Fatalf("#1, the root commit, = %+v, want 10 lines added and standing", row)
	}
	r.push(m1)
	runJob(t, survivalJobAt(t, store, r, github, at(91)))
	if row := store.view().lines[5]; row.Gone != 1 {
		t.Fatalf("#5 after the push back to #1 = %+v, want gone", row)
	}

	// #5 comes back. Its merge, day 50, is after #1's mark, the only stored pull request that is
	// not gone, so only #5's own gone row says the history changed.
	r.push(m5)
	runJob(t, survivalJobAt(t, store, r, github, at(92)))
	if row := store.view().lines[5]; row.Gone != 0 || row.LinesAdded != 3 || row.LinesSurvived != 3 {
		t.Fatalf("#5 back on the chain = %+v, want 3 lines added and standing, not gone", row)
	}
	if github.listReads != 0 {
		t.Fatalf("read GitHub's list %d times for commits the store names", github.listReads)
	}
}

// TestCodeSurvivalReadsGitHubOnlyForCommitsTheStoreMayHaveLost measures the small history from an
// empty store at day 40, when both pull requests are due, under three ways the store can hold
// GitHub's messages. In each, the direct commit has no message. For the commits before the trusted
// point the job reads GitHub's list twice and asks GitHub about none of them, storing the direct
// commit's "merged none"; it asks GitHub about each commit after the trusted point that no message
// names, the direct commit where it is one.
func TestCodeSurvivalReadsGitHubOnlyForCommitsTheStoreMayHaveLost(t *testing.T) {
	for _, row := range []struct {
		name       string
		messages   []int
		pages      int
		asksDirect bool
	}{
		{name: "the store holds no GitHub message", pages: 4},
		{name: "#1 merged before the oldest stored message", messages: []int{2}, pages: 4},
		{name: "every commit after the oldest message", messages: []int{1, 2}, asksDirect: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := buildSmallHistory(t)
			store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(row.messages...)}
			github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
			runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
			requireView(t, "day 40", store.view(), h.view())
			var asked []string
			if row.asksDirect {
				asked = []string{h.z}
			}
			if github.listReads != row.pages || !slices.Equal(github.commitReads, asked) {
				t.Fatalf("read %d pages of GitHub's list and asked GitHub about commits %v, want %d pages (twice #1's and the one that ends a day before it, where the list is read) and %v",
					github.listReads, github.commitReads, row.pages, asked)
			}
			answers, _ := store.commitPulls(t.Context(), survivalRepo)
			if !slices.ContainsFunc(answers, func(answer commitPullRow) bool { return answer.Commit == h.z && answer.PullRequest == 0 }) {
				t.Fatalf("the store holds GitHub's answers %+v, want the direct commit's merged none", answers)
			}
		})
	}
}

// TestCodeSurvivalMeasuresFromAStartTheListMovesEarlier runs the job with the repository listed from
// day 3, then again from survivalT0, in two ways a start moves earlier: a later list version lowers
// it, and a second project lists the repository from the earlier start. The second run must write
// #1 and #2, which merged between the two starts, as a run from an empty store does, measure #3
// and #4 again, since a moved start is a history change, and keep the new start beside the tip it
// did not move.
func TestCodeSurvivalMeasuresFromAStartTheListMovesEarlier(t *testing.T) {
	for _, row := range []struct {
		name  string
		later []listedRepository
	}{
		{name: "a later list version lowers the start", later: []listedRepository{listedAt(survivalT0)}},
		{name: "a second project lists the repository from an earlier start", later: []listedRepository{
			{Project: "ALPHA", Repository: survivalRepo, StartMillis: at(3).UnixMilli()},
			{Project: "BETA", Repository: survivalRepo, StartMillis: survivalT0.UnixMilli()},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := buildSurvivalHistory(t)
			store, github := historyStore(t, h), historyGitHub(t, h, "")
			store.listed = []listedRepository{{Project: "ALPHA", Repository: survivalRepo, StartMillis: at(3).UnixMilli()}}
			runJob(t, survivalJobAt(t, store, h.remote, github, at(80)))
			full := h.historyView()
			requireView(t, "from day 3", store.view(), full.without(1, 2))

			store.listed = row.later
			runJob(t, survivalJobAt(t, store, h.remote, github, at(81)))
			empty := historyStore(t, h)
			empty.listed = row.later
			runJob(t, survivalJobAt(t, empty, h.remote, github, at(81)))
			requireView(t, "from survivalT0, against an empty store", store.view(), empty.view())
			requireView(t, "from survivalT0", store.view(), full)
			requireCountedAt(t, store, at(81), 1, 2, 3, 4)
			if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{h.m4, h.m4}) {
				t.Fatalf("tips = %v, want [%s %s]: the start moved under the same tip", tips, h.m4, h.m4)
			}
		})
	}
}

// TestCodeSurvivalKeepsTheRemovalsOfPullRequestsBeforeARaisedStart measures the whole history, then
// raises the start past #1, #2 and #3, as a later list version can, and then lands a direct commit
// dated before #4's mark, which changes the history. Each of the two changes measures the stored
// pull requests again, and #1's lines that #2 and #3 removed must keep their removal rows, since
// the lines stay subtracted from what stands.
func TestCodeSurvivalKeepsTheRemovalsOfPullRequestsBeforeARaisedStart(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	runJob(t, survivalJobAt(t, store, h.remote, github, at(80)))
	full := h.historyView()
	requireView(t, "day 80", store.view(), full)

	store.listed = []listedRepository{listedAt(at(5))}
	runJob(t, survivalJobAt(t, store, h.remote, github, at(81)))
	requireView(t, "after the start rose to day 5", store.view(), full)
	requireCountedAt(t, store, at(81), 1, 2, 3, 4)

	late := h.remote.commit(at(41), "late", map[string]string{"g.txt": lines("g", 1, 2)})
	h.remote.push(late)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(82)))
	requireView(t, "after a commit dated before #4's mark", store.view(), full)
	requireCountedAt(t, store, at(82), 1, 2, 3, 4)
}

// requireCountedAt fails the test unless each of numbers' newest committed code_line_versions row
// was counted at when.
func requireCountedAt(t *testing.T, store *fakeCodeStore, when time.Time, numbers ...uint64) {
	t.Helper()
	newest := newestLines(store.lines, store.tips, survivalRepo)
	for _, number := range numbers {
		if got := newest[number].CountedAt; got != when.Format(millisLayout) {
			t.Errorf("#%d was last counted at %q, want %s", number, got, when.Format(millisLayout))
		}
	}
}

// TestCodeSurvivalKeepsTheRowOfARemoverDatedAtTheStart measures #1, after the start, whose line #2
// removed with a committer time at the start, before #1's own, and then lands a direct commit dated
// before #1's mark, which changes the history. #2 is no pull request the job measures, but its
// removal of #1's line counts, so both runs must write its removal row.
func TestCodeSurvivalKeepsTheRowOfARemoverDatedAtTheStart(t *testing.T) {
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 3)})
	m1 := r.commit(at(5), "one", map[string]string{"a.txt": lines("a", 1, 6)})
	m2 := r.commit(at(4), "two", map[string]string{"a.txt": lines("a", 2, 6)})
	r.push(m2)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(at(4))}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(5), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "EXAMPLE-1: one"}},
		{repo: survivalRepo, published: at(6), pull: pullMessage{Number: 2, MergeCommit: m2, HeadRef: "feature/two", Author: "octocat", Title: "EXAMPLE-2: two"}},
	}}
	github := newFakeGitHub(t, "", nil, 0, nil)
	want := survivalView{
		lines: map[uint64]linesRecord{1: {Repository: survivalRepo, PullRequest: 1, MergedAt: "2026-01-06 00:00:00.000", LinesAdded: 6, LinesSurvived: 5,
			MergeCommit: m1, HeadBranch: "feature/one", Login: "octocat", IssueKeys: []string{"EXAMPLE-1"}, TrailerKeys: []string{}}},
		removals: map[uint64][]removalRecord{1: {{Repository: survivalRepo, PullRequest: 1, Remover: 2, RemoverMergeCommit: m2,
			RemoverMergedAt: "2026-01-05 00:00:00.000", RemoverHeadBranch: "feature/two", RemoverLogin: "octocat",
			RemoverIssueKeys: []string{"EXAMPLE-2"}, RemoverTrailerKeys: []string{}, LinesRemoved: 1}}},
	}
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	requireView(t, "day 40", store.view(), want)

	late := r.commit(at(20), "late", map[string]string{"b.txt": lines("b", 1, 2)})
	r.push(late)
	runJob(t, survivalJobAt(t, store, r, github, at(41)))
	requireView(t, "after a commit dated before #1's mark", store.view(), want)
}

// TestCodeSurvivalNamesAPullRequestOneReadOfTheListSkipped measures the small history from a store
// with no GitHub message, through a first read of the list that skips #1, as a page does when a
// pull request before it is reopened during the read, and a second read that names it. The job
// takes #1 from the second read and asks GitHub about no commit, keeps the answers, and the next
// run asks GitHub nothing.
func TestCodeSurvivalNamesAPullRequestOneReadOfTheListSkipped(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}}
	skipped := h.githubPages()
	skipped[0] = skipped[0][:1]
	github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
	github.passPages = map[int][][]map[string]any{1: skipped}
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
	requireView(t, "day 40", store.view(), h.view())
	if len(github.commitReads) != 0 || github.listPasses != 2 {
		t.Fatalf("read GitHub's list %d times and asked GitHub about %v, want two reads and no commit", github.listPasses, github.commitReads)
	}

	asked := github.requests
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40).Add(time.Hour)))
	if github.requests != asked {
		t.Fatalf("the next run sent GitHub %d requests, want none: the store holds every answer", github.requests-asked)
	}
}

// TestCodeSurvivalMeasuresAPullRequestPushedOnTopOfTheKeptTip pushes, after a run, a pull request
// whose merge commit is dated long before the run: it came due before the newest stored row was
// written, but no run examined it, since it lies after the kept tip.
func TestCodeSurvivalMeasuresAPullRequestPushedOnTopOfTheKeptTip(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(1, 2)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(200)))

	// #3's merge, day 50, is after #2's mark, day 37: the commit the chain gains can count against
	// no stored pull request, so the history did not change.
	m3 := h.remote.commit(at(50), "three", map[string]string{"c.txt": lines("c", 1, 3)})
	h.remote.push(m3)
	store.messages = append(store.messages, fakeBusMessage{repo: survivalRepo, published: at(50),
		pull: pullMessage{Number: 3, MergeCommit: m3, HeadRef: "feature/three", Author: "octocat", Title: "Three"}})
	runJob(t, survivalJobAt(t, store, h.remote, github, at(201)))
	if row := store.view().lines[3]; row.MergeCommit != m3 || row.LinesAdded != 3 || row.LinesSurvived != 3 {
		t.Fatalf("#3 pushed on top of the kept tip = %+v, want its merge with 3 lines added and standing", row)
	}
	requireView(t, "#1 and #2 as stored", store.view().without(3), h.view())
}

func TestCodeSurvivalAsksGitHubNothingWhenNothingCameDue(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(2)}
	github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
	asked, written := github.requests, len(store.inserts)

	// A direct push the next day: nothing came due since the run, and the direct commit of day 6,
	// which predates the oldest message, came due before it.
	y := h.remote.commit(at(41), "direct again", map[string]string{"c.txt": lines("c", 1, 2)})
	h.remote.push(y)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(42)))
	if github.requests != asked {
		t.Fatalf("sent GitHub %d requests after a direct push with nothing due, want none", github.requests-asked)
	}
	if extra := store.inserts[written:]; len(extra) != 1 || extra[0].table != "code_tips" {
		t.Fatalf("the run after a direct push wrote %+v, want the new tip alone", extra)
	}
	requireView(t, "after a direct push", store.view(), h.view())
}

func TestCodeSurvivalRunsEveryListedRepository(t *testing.T) {
	h := buildSurvivalHistory(t)
	// The repository is listed by two projects, the later start first, and was renamed: #1's message
	// names it by its former name, cased as GitHub cases it. A second listed repository has no
	// remote.
	store := &fakeCodeStore{t: t, messages: h.storedMessages("Example-Org/Old-Name"), listed: []listedRepository{
		{Project: "ALPHA", Repository: survivalRepo, StartMillis: at(3).UnixMilli()},
		{Project: "BETA", Repository: survivalRepo, FormerNames: []string{"example-org/old-name"}, StartMillis: survivalT0.UnixMilli()},
		{Project: "BETA", Repository: "example-org/broken", StartMillis: survivalT0.UnixMilli()},
	}}
	job := survivalJobAt(t, store, h.remote, historyGitHub(t, h, ""), at(80))
	err := job.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "example-org/broken") {
		t.Fatalf("run = %v, want a failure naming example-org/broken", err)
	}
	requireView(t, "the repository that clones", store.view(), h.historyView())
	left, readErr := os.ReadDir(job.tempDir)
	if readErr != nil || len(left) > 0 {
		t.Fatalf("clones left behind: %v %v", left, readErr)
	}
}

// TestCodeSurvivalStopsTheRunAtAnInsertTheStoreDidNotConfirm lists two repositories: the history's,
// and after it one whose only commit is before its start, so a run writes it a code_tips row and
// nothing else. An insert of the first's that the store does not confirm, its answer lost or the
// insert refused, into any table the run writes, is the last insert the run sends: none follows of
// the first repository or of the second, and the run fails naming the first. The control: a clone of
// the first that fails is the first's own failure, and the second still runs and writes its tip.
func TestCodeSurvivalStopsTheRunAtAnInsertTheStoreDidNotConfirm(t *testing.T) {
	const later = "example-org/later-repo"
	setup := func(t *testing.T) (*survivalHistory, *fakeCodeStore, *fakeGitHub) {
		h := buildSurvivalHistory(t)
		bare := filepath.Join(strings.TrimPrefix(h.remote.base, "file://"), later+".git")
		if err := os.MkdirAll(bare, 0o755); err != nil {
			t.Fatal(err)
		}
		h.remote.git(bare, nil, "init", "-q", "--bare", "--initial-branch=main", bare)
		h.remote.git(h.remote.work, nil, "push", "-q", bare, h.c0+":refs/heads/main")
		store := historyStore(t, h)
		store.listed = append(store.listed, listedRepository{Project: "EXAMPLE", Repository: later, StartMillis: survivalT0.UnixMilli()})
		return h, store, historyGitHub(t, h, "")
	}
	for _, table := range []string{"code_commit_pulls", "code_removals", "code_line_versions", "code_tips"} {
		for _, outcome := range []string{"lost", "refused"} {
			t.Run(table+" "+outcome, func(t *testing.T) {
				h, store, github := setup(t)
				if outcome == "lost" {
					store.lose = table
				} else {
					store.refuse = table
				}
				err := survivalJobAt(t, store, h.remote, github, at(80)).run(context.Background())
				if n := len(store.sent); n == 0 || store.sent[n-1] != table || slices.Index(store.sent, table) != n-1 {
					t.Fatalf("the run sent the inserts %v, want the %s insert into events.%s last and alone", store.sent, outcome, table)
				}
				if tips := store.tipsOf(later); len(tips) > 0 {
					t.Fatalf("the run wrote %s's tips %v after an insert the store did not confirm", later, tips)
				}
				if err == nil || !strings.Contains(err.Error(), "stopped at "+survivalRepo) || !strings.Contains(err.Error(), "did not confirm") {
					t.Fatalf("run = %v, want a failure that stops at %s's unconfirmed insert", err, survivalRepo)
				}
			})
		}
	}
	t.Run("control: a failed clone", func(t *testing.T) {
		h, store, github := setup(t)
		if err := os.RemoveAll(h.remote.bare); err != nil {
			t.Fatal(err)
		}
		err := survivalJobAt(t, store, h.remote, github, at(80)).run(context.Background())
		if err == nil || !strings.Contains(err.Error(), "failed for "+survivalRepo) {
			t.Fatalf("run = %v, want a failure naming %s", err, survivalRepo)
		}
		if tips := store.tipsOf(later); !slices.Equal(tips, []string{h.c0}) || !slices.Equal(store.sent, []string{"code_tips"}) {
			t.Fatalf("after the first repository's clone failed the run sent %v and wrote %s's tips %v, want its tip %s alone", store.sent, later, tips, h.c0)
		}
	})
}

// TestCodeSurvivalGivesGitOnlyItsOwnEnvironment runs the job, with the store's password and the
// GitHub token in the process's environment, through a wrapper that logs each git's arguments and
// the environment it was started with: each must hold the names the job gives git alone, the
// token only as git's http.extraHeader, and neither secret's value.
func TestCodeSurvivalGivesGitOnlyItsOwnEnvironment(t *testing.T) {
	t.Setenv("EVENT_JOBS_CLICKHOUSE_PASSWORD", "example-password")
	t.Setenv("GITHUB_TOKEN", "test-token")
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "test-token")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	wrapper := filepath.Join(dir, "git")
	script := "#!/bin/sh\nprintf 'call %s\\n' \"$*\" >> '" + log + "'\n" +
		"printf 'config %s %s %s\\n' \"$GIT_CONFIG_COUNT\" \"$GIT_CONFIG_KEY_0\" \"$GIT_CONFIG_VALUE_0\" >> '" + log + "'\n" +
		"printf 'environ ' >> '" + log + "'; tr '\\000' '\\001' < /proc/$$/environ >> '" + log + "'; echo >> '" + log + "'\n" +
		"exec '" + real + "' \"$@\"\n"
	if err := testexec.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	job := survivalJobAt(t, store, h.remote, github, at(80))
	job.git = wrapper
	runJob(t, job)
	requireView(t, "through the wrapper", store.view(), h.historyView())

	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_KEY_0", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_VALUE_0", "GIT_TERMINAL_PROMPT", "HOME", "PATH"}
	var n, environs int
	for line := range strings.Lines(string(calls)) {
		switch {
		case strings.HasPrefix(line, "call "):
			n++
			if strings.Contains(line, "test-token") || strings.Contains(line, "eC1hY2Nlc3MtdG9rZW46dGVzdC10b2tlbg") {
				t.Errorf("git's command line holds the token: %s", line)
			}
		case strings.HasPrefix(line, "environ "):
			environs++
			var names []string
			for entry := range strings.SplitSeq(strings.TrimSpace(strings.TrimPrefix(line, "environ ")), "\x01") {
				if name, _, _ := strings.Cut(entry, "="); name != "" {
					names = append(names, name)
				}
			}
			if slices.Sort(names); !slices.Equal(names, want) {
				t.Errorf("git's environment holds %v, want %v", names, want)
			}
			if strings.Contains(line, "example-password") || strings.Contains(line, "test-token") {
				t.Errorf("git's environment holds the store's password or the GitHub token")
			}
		case line != "config 1 http.extraHeader Authorization: Basic eC1hY2Nlc3MtdG9rZW46dGVzdC10b2tlbg==\n":
			t.Errorf("git's configuration from its environment = %q, want the token as http.extraHeader", line)
		}
	}
	if n < 4 || environs != n {
		t.Fatalf("the job ran git %d times and the wrapper read %d environments, want its clone, rev-parse and two logs, each read:\n%s", n, environs, calls)
	}
}

// TestCodeSurvivalLosesNoRowWhenItsLinesInsertFails runs the job over a store that refuses its
// code_line_versions insert after it took the removals, then over the same store taking it. The
// failed run leaves its removals, raw rows of its stamp with no tip, and no committed row: the
// committed view is still empty. The next run stamps above them, and its committed result is each
// pull request and each removal once.
func TestCodeSurvivalLosesNoRowWhenItsLinesInsertFails(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	store.refuse = "code_line_versions"
	err := survivalJobAt(t, store, h.remote, github, at(80)).run(context.Background())
	if err == nil || !strings.Contains(err.Error(), survivalRepo) {
		t.Fatalf("run = %v, want a failure naming %s", err, survivalRepo)
	}
	full := h.historyView()
	removed := map[uint64][]removalRecord{}
	for _, removal := range store.removals {
		if removal.CountedAt != at(80).Format(millisLayout) {
			t.Fatalf("the failed run stored removal %+v, counted at another time", removal)
		}
		removal.CountedAt = ""
		removed[removal.PullRequest] = append(removed[removal.PullRequest], removal)
	}
	if fmt.Sprintf("%#v", removed) != fmt.Sprintf("%#v", full.removals) {
		t.Fatalf("the failed run's raw removals are %+v, want its measurement's %+v", removed, full.removals)
	}
	if len(store.lines) > 0 || len(store.tipsOf(survivalRepo)) > 0 {
		t.Fatalf("the failed run stored code_line_versions %+v and tips %v, want none", store.lines, store.tipsOf(survivalRepo))
	}
	if view := store.view(); len(view.lines) > 0 || len(view.removals) > 0 {
		t.Fatalf("the committed view after the failed run is %s, want empty", view)
	}

	store.refuse = ""
	written := len(store.inserts)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(80).Add(time.Hour)))
	requireView(t, "after a run whose inserts the store took", store.view(), full)
	rows := map[string]int{}
	for _, insert := range store.inserts[written:] {
		rows[insert.table] += strings.Count(insert.body, "\n")
	}
	if want := map[string]int{"code_line_versions": 4, "code_removals": 3, "code_tips": 1}; !maps.Equal(rows, want) {
		t.Fatalf("the run after the failed one wrote %v rows, want %v: each pull request, removal and the tip once", rows, want)
	}
}

// TestCodeSurvivalCommitsWhatAStoppedFirstRunWrote stops the first run before its tip: every pull
// request's row is in the store, uncommitted. The next run reads none of them as measured, so it
// measures each again and commits it. Read as measured, those rows would leave the run nothing to
// write, and no reader would ever count them.
func TestCodeSurvivalCommitsWhatAStoppedFirstRunWrote(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	store.refuse = "code_tips"
	if err := survivalJobAt(t, store, h.remote, github, at(80)).run(context.Background()); err == nil {
		t.Fatal("the run whose tip the store refused succeeded")
	}
	if len(store.lines) != 4 || len(store.view().lines) != 0 {
		t.Fatalf("raw: the stopped run left %d rows, committed: %s; want 4 rows and nothing committed", len(store.lines), store.view())
	}
	store.refuse = ""
	runJob(t, survivalJobAt(t, store, h.remote, github, at(80).Add(time.Hour)))
	requireView(t, "committed: after the next run", store.view(), h.historyView())
}

// captureLog sends the default slog logger's records to the buffer it answers until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	var logged bytes.Buffer
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	// slog.SetDefault also routes the log package to the new handler, and setting the previous
	// logger back does not undo that.
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return &logged
}

// TestCodeSurvivalAsksGitHubOnceAboutACommitWhoseMessageTheStoreLost measures the small history
// from a store whose messages begin before #1 merged, with #1's lost, and which refuses the run's
// code_lines insert. The run asks GitHub about #1's merge commit and the direct commit, and stores
// both answers before it measures; the next run over the same chain asks GitHub nothing.
func TestCodeSurvivalAsksGitHubOnceAboutACommitWhoseMessageTheStoreLost(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6, 2), refuse: "code_line_versions"}
	github := newFakeGitHub(t, "", nil, 0, nil)
	github.answer(h.m1, h.pullJSON(1))
	if err := survivalJobAt(t, store, h.remote, github, at(40)).run(context.Background()); err == nil {
		t.Fatal("run = nil, want the refused code_line_versions insert's failure")
	}
	if !slices.Equal(github.commitReads, []string{h.m1, h.z}) || github.listReads != 0 {
		t.Fatalf("asked GitHub about %v and read %d pages of its list, want #1's merge commit %s and the direct commit %s, and no page",
			github.commitReads, github.listReads, h.m1, h.z)
	}
	readAt := at(40).Format(millisLayout)
	want := []commitPullRow{
		{Repository: survivalRepo, Commit: h.m1, PullRequest: 1, HeadBranch: "feature/one", Login: "octocat", IssueKeys: []string{"EXAMPLE-11"}, TrailerKeys: []string{}, ReadAt: readAt},
		{Repository: survivalRepo, Commit: h.z, IssueKeys: []string{}, TrailerKeys: []string{}, ReadAt: readAt},
	}
	if fmt.Sprintf("%#v", store.answers) != fmt.Sprintf("%#v", want) {
		t.Fatalf("the failed run stored GitHub's answers %+v, want %+v", store.answers, want)
	}

	store.refuse = ""
	asked := github.requests
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40).Add(time.Hour)))
	if github.requests != asked {
		t.Fatalf("the run over the same chain sent GitHub %d requests, want none: the store holds its answers", github.requests-asked)
	}
	requireView(t, "day 40, from the stored answers", store.view(), h.view())
}

// TestCodeSurvivalReadsAStoredAnswerForACommitNotYetDue measures #1 of the small history while #2,
// whose message the store lost, is not due yet but removed a line of #1's by #1's mark: that run
// asks GitHub about #2's merge commit for the removal. The run that writes #2 takes #2's facts
// from the stored answer and asks GitHub nothing. Each run's log line counts the commits it asked
// GitHub about.
func TestCodeSurvivalReadsAStoredAnswerForACommitNotYetDue(t *testing.T) {
	logged := captureLog(t)
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	github.answer(h.m1, h.pullJSON(1))
	github.answer(h.m2, h.pullJSON(2))

	// Day 37.5: #1 (mark day 35) is due; #2 (mark day 37) waits until day 39.
	runJob(t, survivalJobAt(t, store, h.remote, github, at(37.5)))
	if !slices.Equal(github.commitReads, []string{h.m1, h.z, h.m2}) {
		t.Fatalf("asked GitHub about %v, want %s, %s and %s: #1, the direct commit and #2", github.commitReads, h.m1, h.z, h.m2)
	}
	requireView(t, "day 37.5", store.view(), h.view().without(2))

	asked := github.requests
	runJob(t, survivalJobAt(t, store, h.remote, github, at(39.5)))
	if github.requests != asked {
		t.Fatalf("the run that wrote #2 sent GitHub %d requests, want none: the store holds its answer", github.requests-asked)
	}
	requireView(t, "day 39.5", store.view(), h.view())

	var counts []string
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "repository measured") {
			_, count, _ := strings.Cut(strings.TrimSpace(line), "commits_asked=")
			counts = append(counts, count)
		}
	}
	if !slices.Equal(counts, []string{"3", "0"}) {
		t.Fatalf("the runs logged commits_asked %v, want [3 0]:\n%s", counts, logged)
	}
}

// TestCodeSurvivalAsksGitHubNothingAboutACommitTooYoungToUse force-pushes the small history back to
// #1's merge and lands #9 on it an hour before the run, with no stored message. The history changed,
// so the run measures #1 again, but #9 is dated after #1's mark, no measurement can use it before
// it is due, and its message can still arrive: the run asks GitHub nothing about it, and the run at
// its due time asks once.
func TestCodeSurvivalAsksGitHubNothingAboutACommitTooYoungToUse(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6, 1, 2)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
	if !slices.Equal(github.commitReads, []string{h.z}) {
		t.Fatalf("asked GitHub about %v, want the direct commit %s alone", github.commitReads, h.z)
	}

	merged := at(100).Add(-time.Hour)
	h.remote.git(h.remote.work, nil, "reset", "-q", "--hard", h.m1)
	m9 := h.remote.commit(merged, "nine", map[string]string{"c.txt": lines("c", 1, 3)})
	h.remote.push(m9)
	github.answer(m9, listedPullJSON(9, "EXAMPLE-19: nine", "", "octocat", "feature/nine", m9, &merged, merged))
	runJob(t, survivalJobAt(t, store, h.remote, github, at(100)))
	stored, err := store.commitPulls(context.Background(), survivalRepo)
	if err != nil || !slices.Equal(github.commitReads, []string{h.z}) || slices.ContainsFunc(stored, func(row commitPullRow) bool { return row.Commit == m9 }) {
		t.Fatalf("an hour after #9 merged, asked GitHub about %v and stored %+v, %v; want nothing of %s", github.commitReads, stored, err, m9)
	}

	// #9's mark, 30 days after it merged, and the two-day wait.
	runJob(t, survivalJobAt(t, store, h.remote, github, merged.Add(30*24*time.Hour+dueWait)))
	if !slices.Equal(github.commitReads, []string{h.z, m9}) {
		t.Fatalf("asked GitHub about %v, want %s, then #9's merge commit %s once", github.commitReads, h.z, m9)
	}
	if row := store.view().lines[9]; row.MergeCommit != m9 || row.HeadBranch != "feature/nine" || row.LinesAdded != 3 || row.LinesSurvived != 3 {
		t.Fatalf("#9 = %+v, want its merge with GitHub's facts and 3 lines added and standing", row)
	}
}

// TestCodeSurvivalKeepsGitHubsAnswersWhenItRefusesALaterCommit measures the small history from a
// store that lost #1's and #2's messages, with GitHub refusing the read of #2's merge commit, the
// third the run asks about. The run fails but stores the two answers it had; the next run asks
// about #2's merge commit alone.
func TestCodeSurvivalKeepsGitHubsAnswersWhenItRefusesALaterCommit(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	github.answer(h.m1, h.pullJSON(1))
	github.answer(h.m2, h.pullJSON(2))
	github.refuse(h.m2)
	if err := survivalJobAt(t, store, h.remote, github, at(40)).run(context.Background()); err == nil || !strings.Contains(err.Error(), survivalRepo) {
		t.Fatalf("run = %v, want a failure naming %s", err, survivalRepo)
	}
	stored := map[string]uint64{}
	for _, row := range store.answers {
		stored[row.Commit] = row.PullRequest
	}
	if !slices.Equal(github.commitReads, []string{h.m1, h.z, h.m2}) || !maps.Equal(stored, map[string]uint64{h.m1: 1, h.z: 0}) || len(store.lines) > 0 {
		t.Fatalf("asked GitHub about %v, stored answers %v and %d code_line_versions rows; want %s, %s and %s asked, #1's and the direct commit's answers stored, no row",
			github.commitReads, stored, len(store.lines), h.m1, h.z, h.m2)
	}

	github.refuse("")
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40).Add(time.Hour)))
	if asked := github.commitReads[3:]; !slices.Equal(asked, []string{h.m2}) {
		t.Fatalf("the next run asked GitHub about %v, want #2's merge commit %s alone", asked, h.m2)
	}
	requireView(t, "after GitHub answered", store.view(), h.view())
}

// TestCodeSurvivalGitHubClientSendsNothingOffItsBase serves a list page whose Link names a page on
// another server, then one on the client's own host over plain HTTP: the client refuses both, so
// the token reaches neither.
func TestCodeSurvivalGitHubClientSendsNothingOffItsBase(t *testing.T) {
	var mu sync.Mutex
	var next string
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.URL.String()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprint(w, "[]")
	}))
	t.Cleanup(other.Close)
	base := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		w.Header().Set("Link", "<"+next+`>; rel="next"`)
		mu.Unlock()
		fmt.Fprint(w, `[{"number":1,"updated_at":"2026-01-02T00:00:00Z"}]`)
	}))
	t.Cleanup(base.Close)
	client := newGitHubClient(base.URL, "test-token", base.Client().Transport)
	for _, page := range []string{other.URL, "http://" + strings.TrimPrefix(base.URL, "https://")} {
		address := page + "/repos/" + survivalRepo + "/pulls?page=2"
		mu.Lock()
		next = address
		mu.Unlock()
		if _, err := client.mergedPulls(context.Background(), survivalRepo, survivalT0); err == nil || !strings.Contains(err.Error(), "GitHub GET "+address+": refused") {
			t.Errorf("a Link to %s: %v, want the client to refuse it", address, err)
		}
	}
	if len(elsewhere) > 0 {
		t.Fatalf("a server off the client's base got %v", elsewhere)
	}
}

func TestCodeSurvivalGitHubClientDoesNotFollowAChangedOrigin(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("received a request on the wrong port")
		fmt.Fprint(w, `[]`)
	}))
	defer other.Close()
	base := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same-origin" {
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("same-origin redirect lost the token")
			}
			fmt.Fprint(w, `[]`)
			return
		}
		if r.URL.Path == "/control" {
			http.Redirect(w, r, "/same-origin", http.StatusTemporaryRedirect)
			return
		}
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer base.Close()
	client := newGitHubClient(base.URL, "test-token", base.Client().Transport)
	if _, err := client.mergedPulls(t.Context(), survivalRepo, survivalT0); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("redirect to another port: %v; want a refusal", err)
	}
	var pulls []listedPull
	if _, err := client.get(t.Context(), base.URL+"/control", &pulls); err != nil {
		t.Fatalf("same-origin redirect: %v; want success", err)
	}
}

// TestCodeSurvivalTestSchemaHoldsWhatTheJobReadsAndWrites holds the job's test schema, and the
// lists the job checks a store against, to the job: the tables and views the store's reads name
// are readTables, each is created, and events_code_survival may read only those objects; the
// tables settle syncs are those it may sync; the tables a run inserts into are writtenRows and
// those it may insert into, and fakeCodeStore checks each written row against the columns of its
// table.
func TestCodeSurvivalTestSchemaHoldsWhatTheJobReadsAndWrites(t *testing.T) {
	schema, err := testSchema()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(body))
		mu.Unlock()
		if string(body) == replicaNames {
			fmt.Fprintln(w, `{"replica_name":"replica-0","registered":["replica-0"]}`)
		}
	}))
	t.Cleanup(server.Close)
	client := telemetry.NewClient(server.URL, telemetry.Login{})
	store := &clickhouseCodeStore{client: client, replicas: []replicaClient{{address: server.URL, client: client}}}
	ctx, names := context.Background(), []string{survivalRepo}
	reads := map[string]func() error{
		"columns":            func() error { _, err := store.columns(ctx, readTables); return err },
		"settle":             func() error { return store.settle(ctx) },
		"newestStamp":        func() error { _, err := store.newestStamp(ctx, survivalRepo); return err },
		"listedRepositories": func() error { _, err := store.listedRepositories(ctx); return err },
		"keptTip":            func() error { _, err := store.keptTip(ctx, survivalRepo); return err },
		"storedPulls":        func() error { _, err := store.storedPulls(ctx, survivalRepo); return err },
		"mergedPulls":        func() error { _, err := store.mergedPulls(ctx, names); return err },
		"githubCoverage":     func() error { _, err := store.githubCoverage(ctx, names); return err },
		"commitPulls":        func() error { _, err := store.commitPulls(ctx, survivalRepo); return err },
	}
	storeType := reflect.TypeFor[codeStore]()
	for i := range storeType.NumMethod() {
		name := storeType.Method(i).Name
		if name == "insert" {
			continue
		}
		read, ok := reads[name]
		if !ok {
			t.Fatalf("codeStore.%s is a read this test does not send", name)
		}
		if err := read(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	read, synced := map[string]bool{}, map[string]bool{}
	for _, sql := range sent {
		into := read
		if strings.HasPrefix(sql, "SYSTEM SYNC REPLICA ") {
			into = synced
		}
		for _, table := range eventsTable.FindAllStringSubmatch(sql, -1) {
			into[table[1]] = true
			if _, ok := schema.columns[table[1]]; !ok {
				t.Errorf("the store reads events.%s, which the test schema does not create", table[1])
			}
		}
	}
	if got := slices.Sorted(maps.Keys(read)); !slices.Equal(got, slices.Sorted(slices.Values(readTables))) {
		t.Errorf("the store reads %v; the job checks a store for %v", got, readTables)
	}
	if got := slices.Sorted(maps.Keys(read)); !slices.Equal(got, slices.Sorted(slices.Values(schema.reads))) {
		t.Errorf("the store reads %v; the test schema lets events_code_survival read %v", got, schema.reads)
	}
	if got := slices.Sorted(maps.Keys(synced)); !slices.Equal(got, slices.Sorted(slices.Values(runTables))) ||
		!slices.Equal(got, slices.Sorted(slices.Values(schema.syncs))) {
		t.Errorf("settle syncs %v; a run writes %v, and the test schema lets events_code_survival sync %v", got, runTables, schema.syncs)
	}

	// A run that writes each of the job's tables: #1's message is lost after the trusted point.
	h := buildSmallHistory(t)
	written := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6, 2)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	github.answer(h.m1, h.pullJSON(1))
	runJob(t, survivalJobAt(t, written, h.remote, github, at(40)))
	inserted := map[string]bool{}
	for _, insert := range written.inserts {
		inserted[insert.table] = true
	}
	got := slices.Sorted(maps.Keys(inserted))
	if !slices.Equal(got, slices.Sorted(slices.Values(schema.writes))) || !slices.Equal(got, slices.Sorted(maps.Keys(writtenRows))) {
		t.Errorf("a run inserted into %v; the test schema lets events_code_survival insert into %v, and the job checks a store for %v",
			got, schema.writes, slices.Sorted(maps.Keys(writtenRows)))
	}
}

// TestCodeSurvivalRefusesAStoreThatLacksWhatItUses runs the job over stores that lack, for the
// job's login, a column of a row it writes or a view it reads: each run must fail before it writes
// anything, naming what is missing.
func TestCodeSurvivalRefusesAStoreThatLacksWhatItUses(t *testing.T) {
	for _, row := range []struct {
		lacks []string
		want  []string
	}{
		{lacks: []string{"code_tips.start_at"}, want: []string{"events.code_tips has no column start_at"}},
		{lacks: []string{"code_removals.remover_login", "code_line_versions.gone"}, want: []string{"events.code_removals has no column remover_login", "events.code_line_versions has no column gone"}},
		{lacks: []string{"github_pull_messages"}, want: []string{"no events.github_pull_messages"}},
	} {
		t.Run(strings.Join(row.lacks, " "), func(t *testing.T) {
			h := buildSmallHistory(t)
			store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(1, 2), lacks: row.lacks}
			err := survivalJobAt(t, store, h.remote, newFakeGitHub(t, "", nil, 0, nil), at(40)).run(context.Background())
			for _, want := range row.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("run = %v, want a refusal that says %q", err, want)
				}
			}
			if len(store.inserts) > 0 {
				t.Errorf("the refused run wrote %+v", store.inserts)
			}
		})
	}
}
