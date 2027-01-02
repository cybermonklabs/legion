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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func TestCodeSurvivalStoreSendsJSONRowsWithTheJobLogin(t *testing.T) {
	t.Parallel()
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
	store := &clickhouseCodeStore{client: eventstoreaccess.NewClient(server.URL, eventstoreaccess.Login{User: "job", Password: "test-password"})}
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
	return replicaClient{address: r.server.URL, client: eventstoreaccess.NewClient(r.server.URL, eventstoreaccess.Login{User: "job"})}
}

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

func TestCodeSurvivalSettlesTheStoreBeforeTheRunStamps(t *testing.T) {
	t.Parallel()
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

	t.Run("a statement that is still listed once it has answered", func(t *testing.T) {
		t.Parallel()
		pinned, other := newFakeReplica(t, "replica-0"), newFakeReplica(t, "replica-1", []string{"left-insert"}, []string{"answered"})
		store := settleStore(pinned, other)
		if err := store.settle(ctx); err != nil || store.quorum != 2 {
			t.Fatalf("settle = %v with quorum %d, want success and quorum 2", err, store.quorum)
		}
	})
	t.Run("a statement that survives its kill", func(t *testing.T) {
		t.Parallel()
		pinned, other := newFakeReplica(t, "replica-0"), newFakeReplica(t, "replica-1", slices.Repeat([][]string{{"left-insert"}}, 1+readsAfterKill)...)
		store := settleStore(pinned, other)
		if err := store.settle(ctx); err == nil || !strings.Contains(err.Error(), "left-insert") || store.quorum != 0 {
			t.Fatalf("settle = %v with quorum %d, want a refusal naming left-insert", err, store.quorum)
		}
		if slices.ContainsFunc(pinned.sent, func(s string) bool { return strings.HasPrefix(s, "SYSTEM SYNC REPLICA") }) {
			t.Errorf("settle synced after a statement survived its kill: %q", pinned.sent)
		}
	})
	t.Run("a sync that fails", func(t *testing.T) {
		t.Parallel()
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

func TestCodeSurvivalRefusesToStampUnlessItReachesEveryReplica(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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

func TestCodeSurvivalStopsBeforeAnyInsertWhenTheStoreDoesNotSettle(t *testing.T) {
	t.Parallel()
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	store.settleErr = errors.New("Code: 159. DB::Exception: SYNC REPLICA events.code_tips: command timed out")
	err := survivalJobAt(t, store, h.remote, github, at(80)).run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "SYNC REPLICA") {
		t.Fatalf("run = %v, want the sync's refusal", err)
	}
	if requests := github.reads().requests; len(store.inserts) > 0 || requests > 0 {
		t.Fatalf("the refused run wrote %+v and sent GitHub %d requests", store.inserts, requests)
	}
}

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
	t.Parallel()
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")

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

	runJob(t, survivalJobAt(t, store, h.remote, github, at(36).Add(-time.Second)))
	if extra := store.inserts[written:]; len(extra) > 0 {
		t.Fatalf("a run a second before #3 came due wrote %+v", extra)
	}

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
	t.Parallel()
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

	requireView(t, "day 80", store.view(), h.historyView())
	if got := github.reads().bodyReads; !slices.Equal(got, []string{"3"}) {
		t.Fatalf("read the bodies of %v from GitHub, want #3's alone", got)
	}
}

func TestCodeSurvivalFollowsTheFirstParentHistory(t *testing.T) {
	t.Parallel()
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

	h.remote.push(h.m4)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(82)))
	requireView(t, "after the old tip came back", store.view(), full)
	requireView(t, "after the old tip came back, against an empty store", store.view(), fresh(at(82)))
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{h.m4, h.m2, h.m4}) {
		t.Fatalf("tips = %v, want [%s %s %s]: the tip differs from the newest kept one", tips, h.m4, h.m2, h.m4)
	}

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
	t.Parallel()
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 5)})
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	r.push(m1)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
	}}
	github := newFakeGitHub(t, "", [][]map[string]any{{}}, 1, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(40)))

	late := r.commit(at(10), "late", map[string]string{"f1.txt": lines("f1", 3, 10)})
	r.push(late)
	runJob(t, survivalJobAt(t, store, r, github, at(41)))
	row := store.view().lines[1]
	if row.LinesAdded != 10 || row.LinesSurvived != 8 || row.Gone != 0 {
		t.Fatalf("#1 after the late commit = %+v, want 10 lines added and 8 standing", row)
	}
}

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

func (h *stoppedRunHistory) fresh(t *testing.T, now time.Time) survivalView {
	t.Helper()
	empty := &fakeCodeStore{t: t, listed: h.store.listed, messages: h.store.messages}
	runJob(t, survivalJobAt(t, empty, h.remote, h.github, now))
	return empty.view()
}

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

func TestCodeSurvivalReadsCommittedRunsOnlyAfterARunStops(t *testing.T) {
	t.Parallel()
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
					t.Parallel()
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

func TestCodeSurvivalStampsARunAboveAnEarlierInsertThatLandsLate(t *testing.T) {
	t.Parallel()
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
				t.Parallel()
				h := newStoppedRunHistory(t)
				h.store.lose = "code_removals"
				if err := survivalJobAt(t, h.store, h.remote, h.github, at(41)).run(context.Background()); err == nil {
					t.Fatal("the stopped run succeeded")
				}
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

func TestCodeSurvivalMeasuresAgainWhenNoTipIsKept(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	r := newSurvivalRemote(t, survivalRepo)
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	m5 := r.commit(at(50), "fifth", map[string]string{"f5.txt": lines("f5", 1, 3)})
	r.push(m5)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
		{repo: survivalRepo, published: at(50), pull: pullMessage{Number: 5, MergeCommit: m5, HeadRef: "feature/five", Author: "octocat", Title: "Five"}},
	}}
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

	r.push(m5)
	runJob(t, survivalJobAt(t, store, r, github, at(92)))
	if row := store.view().lines[5]; row.Gone != 0 || row.LinesAdded != 3 || row.LinesSurvived != 3 {
		t.Fatalf("#5 back on the chain = %+v, want 3 lines added and standing, not gone", row)
	}
	if got := github.reads().listReads; got != 0 {
		t.Fatalf("read GitHub's list %d times for commits the store names", got)
	}
}

func TestCodeSurvivalReadsGitHubOnlyForCommitsTheStoreMayHaveLost(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			h := buildSmallHistory(t)
			store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(row.messages...)}
			github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
			runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
			requireView(t, "day 40", store.view(), h.view())
			var asked []string
			if row.asksDirect {
				asked = []string{h.z}
			}
			if got := github.reads(); got.listReads != row.pages || !slices.Equal(got.commitReads, asked) {
				t.Fatalf("read %d pages of GitHub's list and asked GitHub about commits %v, want %d pages (twice #1's and the one that ends a day before it, where the list is read) and %v",
					got.listReads, got.commitReads, row.pages, asked)
			}
			answers, _ := store.commitPulls(t.Context(), survivalRepo)
			if !slices.ContainsFunc(answers, func(answer commitPullRow) bool { return answer.Commit == h.z && answer.PullRequest == 0 }) {
				t.Fatalf("the store holds GitHub's answers %+v, want the direct commit's merged none", answers)
			}
		})
	}
}

func TestCodeSurvivalMeasuresFromAStartTheListMovesEarlier(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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

func TestCodeSurvivalKeepsTheRemovalsOfPullRequestsBeforeARaisedStart(t *testing.T) {
	t.Parallel()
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

func requireCountedAt(t *testing.T, store *fakeCodeStore, when time.Time, numbers ...uint64) {
	t.Helper()
	newest := newestLines(store.lines, store.tips, survivalRepo)
	for _, number := range numbers {
		if got := newest[number].CountedAt; got != when.Format(millisLayout) {
			t.Errorf("#%d was last counted at %q, want %s", number, got, when.Format(millisLayout))
		}
	}
}

func TestCodeSurvivalKeepsTheRowOfARemoverDatedAtTheStart(t *testing.T) {
	t.Parallel()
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

func TestCodeSurvivalNamesAPullRequestOneReadOfTheListSkipped(t *testing.T) {
	t.Parallel()
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}}
	skipped := h.githubPages()
	skipped[0] = skipped[0][:1]
	github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
	github.mu.Lock()
	github.passPages = map[int][][]map[string]any{1: skipped}
	github.mu.Unlock()
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
	requireView(t, "day 40", store.view(), h.view())
	reads := github.reads()
	if len(reads.commitReads) != 0 || reads.listPasses != 2 {
		t.Fatalf("read GitHub's list %d times and asked GitHub about %v, want two reads and no commit", reads.listPasses, reads.commitReads)
	}

	runJob(t, survivalJobAt(t, store, h.remote, github, at(40).Add(time.Hour)))
	if extra := github.reads().requests - reads.requests; extra != 0 {
		t.Fatalf("the next run sent GitHub %d requests, want none: the store holds every answer", extra)
	}
}

func TestCodeSurvivalMeasuresAPullRequestBothListReadsMissedOnceItsMessageIsStored(t *testing.T) {
	t.Parallel()
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": "base\n"})
	merged := r.commit(at(1), "merge pull request", map[string]string{"f.txt": lines("f", 1, 6)})
	r.push(merged)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}}
	github := newFakeGitHub(t, "", [][]map[string]any{{}}, 1, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	answers, _ := store.commitPulls(t.Context(), survivalRepo)
	if len(answers) != 1 || answers[0].Commit != merged || answers[0].PullRequest != 0 || len(store.view().lines) != 0 {
		t.Fatalf("control: after both list reads missed the merge, answers %+v and lines %+v; want %s stored as merging none and no line row",
			answers, store.view().lines, merged)
	}

	store.messages = append(store.messages, fakeBusMessage{repo: survivalRepo, published: at(41),
		pull: pullMessage{Number: 1, MergeCommit: merged, HeadRef: "feature/one", Author: "octocat", Title: "EXAMPLE-1: one"}})
	asked := github.reads().requests
	runJob(t, survivalJobAt(t, store, r, github, at(42)))
	got, present := store.view().lines[1]
	if !present || got.MergeCommit != merged || got.LinesAdded != 6 || got.LinesSurvived != 6 || got.HeadBranch != "feature/one" ||
		got.Login != "octocat" || !slices.Equal(got.IssueKeys, []string{"EXAMPLE-1"}) {
		t.Fatalf("#1 after its merged message was stored = %+v, %v; want its merge %s by octocat from feature/one for EXAMPLE-1, 6 lines added and standing",
			got, present, merged)
	}
	if extra := github.reads().requests - asked; extra != 0 {
		t.Fatalf("the run after the message sent GitHub %d requests, want none: the stored message names the pull request", extra)
	}

	written := len(store.inserts)
	runJob(t, survivalJobAt(t, store, r, github, at(43)))
	if extra := github.reads().requests - asked; len(store.inserts) != written || extra != 0 {
		t.Fatalf("the run after #1 was measured wrote %+v and sent GitHub %d requests, want neither", store.inserts[written:], extra)
	}
}

func TestCodeSurvivalAttributesAnEarlierPullRequestsRemovalsOnceTheRemoversMessageIsStored(t *testing.T) {
	t.Parallel()
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": "base\n"})
	first := r.commit(at(1), "first", map[string]string{"f.txt": lines("f", 1, 6)})
	second := r.commit(at(2), "second", map[string]string{"f.txt": lines("f", 2, 6), "g.txt": "second\n"})
	r.push(second)
	mergedAt := at(1)
	github := newFakeGitHub(t, "", [][]map[string]any{{
		listedPullJSON(1, "EXAMPLE-1", "", "octocat", "feature/one", first, &mergedAt, at(3)),
	}}, 1, nil)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}}
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	before := store.view()
	if got := before.lines[1]; got.LinesAdded != 6 || got.LinesSurvived != 5 || len(before.removals[1]) != 0 {
		t.Fatalf("control: #1 before #2's message = %+v with removals %+v, want 6 lines added, 5 standing and no remover", got, before.removals[1])
	}

	store.messages = append(store.messages, fakeBusMessage{repo: survivalRepo, published: at(41),
		pull: pullMessage{Number: 2, MergeCommit: second, HeadRef: "feature/two", Author: "octocat", Title: "EXAMPLE-2"}})
	var written, asked int
	for _, day := range []float64{42, 43} {
		runJob(t, survivalJobAt(t, store, r, github, at(day)))
		view := store.view()
		if got := view.lines[2]; got.MergeCommit != second || got.LinesAdded != 1 || got.LinesSurvived != 1 {
			t.Fatalf("day %v: #2 = %+v, want its merge %s with 1 line added and standing", day, got, second)
		}
		if got := view.lines[1]; got.LinesAdded != 6 || got.LinesSurvived != 5 {
			t.Fatalf("day %v: #1 = %+v, want 6 lines added and 5 standing", day, got)
		}
		if got := view.removals[1]; len(got) != 1 || got[0].Remover != 2 || got[0].RemoverMergeCommit != second || got[0].LinesRemoved != 1 {
			t.Fatalf("day %v: the removals of #1's lines = %+v, want one line removed by #2", day, got)
		}
		requests := github.reads().requests
		if day == 43 {
			if extra := store.inserts[written:]; len(extra) != 0 || requests != asked {
				t.Fatalf("the run after the repair wrote %+v and sent GitHub %d requests, want neither", extra, requests-asked)
			}
		}
		written, asked = len(store.inserts), requests
	}
}

func TestCodeSurvivalMeasuresAPullRequestPushedOnTopOfTheKeptTip(t *testing.T) {
	t.Parallel()
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(1, 2)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(200)))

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
	t.Parallel()
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(2)}
	github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
	asked, written := github.reads().requests, len(store.inserts)

	y := h.remote.commit(at(41), "direct again", map[string]string{"c.txt": lines("c", 1, 2)})
	h.remote.push(y)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(42)))
	if extra := github.reads().requests - asked; extra != 0 {
		t.Fatalf("sent GitHub %d requests after a direct push with nothing due, want none", extra)
	}
	if extra := store.inserts[written:]; len(extra) != 1 || extra[0].table != "code_tips" {
		t.Fatalf("the run after a direct push wrote %+v, want the new tip alone", extra)
	}
	requireView(t, "after a direct push", store.view(), h.view())
}

func TestCodeSurvivalRunsEveryListedRepository(t *testing.T) {
	t.Parallel()
	h := buildSurvivalHistory(t)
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

func TestCodeSurvivalStopsTheRunAtAnInsertTheStoreDidNotConfirm(t *testing.T) {
	t.Parallel()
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
				t.Parallel()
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
		t.Parallel()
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

func TestCodeSurvivalLosesNoRowWhenItsLinesInsertFails(t *testing.T) {
	t.Parallel()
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

func TestCodeSurvivalCommitsWhatAStoppedFirstRunWrote(t *testing.T) {
	t.Parallel()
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

func captureLog(t *testing.T) *bytes.Buffer {
	var logged bytes.Buffer
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return &logged
}

func TestCodeSurvivalAsksGitHubOnceAboutACommitWhoseMessageTheStoreLost(t *testing.T) {
	t.Parallel()
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6, 2), refuse: "code_line_versions"}
	github := newFakeGitHub(t, "", nil, 0, nil)
	github.answer(h.m1, h.pullJSON(1))
	if err := survivalJobAt(t, store, h.remote, github, at(40)).run(context.Background()); err == nil {
		t.Fatal("run = nil, want the refused code_line_versions insert's failure")
	}
	reads := github.reads()
	if !slices.Equal(reads.commitReads, []string{h.m1, h.z}) || reads.listReads != 0 {
		t.Fatalf("asked GitHub about %v and read %d pages of its list, want #1's merge commit %s and the direct commit %s, and no page",
			reads.commitReads, reads.listReads, h.m1, h.z)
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
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40).Add(time.Hour)))
	if extra := github.reads().requests - reads.requests; extra != 0 {
		t.Fatalf("the run over the same chain sent GitHub %d requests, want none: the store holds its answers", extra)
	}
	requireView(t, "day 40, from the stored answers", store.view(), h.view())
}

func TestCodeSurvivalReadsAStoredAnswerForACommitNotYetDue(t *testing.T) {
	logged := captureLog(t)
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	github.answer(h.m1, h.pullJSON(1))
	github.answer(h.m2, h.pullJSON(2))

	runJob(t, survivalJobAt(t, store, h.remote, github, at(37.5)))
	reads := github.reads()
	if !slices.Equal(reads.commitReads, []string{h.m1, h.z, h.m2}) {
		t.Fatalf("asked GitHub about %v, want %s, %s and %s: #1, the direct commit and #2", reads.commitReads, h.m1, h.z, h.m2)
	}
	requireView(t, "day 37.5", store.view(), h.view().without(2))

	runJob(t, survivalJobAt(t, store, h.remote, github, at(39.5)))
	if extra := github.reads().requests - reads.requests; extra != 0 {
		t.Fatalf("the run that wrote #2 sent GitHub %d requests, want none: the store holds its answer", extra)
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

func TestCodeSurvivalAsksGitHubNothingAboutACommitTooYoungToUse(t *testing.T) {
	t.Parallel()
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6, 1, 2)}
	github := newFakeGitHub(t, "", nil, 0, nil)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
	if got := github.reads().commitReads; !slices.Equal(got, []string{h.z}) {
		t.Fatalf("asked GitHub about %v, want the direct commit %s alone", got, h.z)
	}

	merged := at(100).Add(-time.Hour)
	h.remote.git(h.remote.work, nil, "reset", "-q", "--hard", h.m1)
	m9 := h.remote.commit(merged, "nine", map[string]string{"c.txt": lines("c", 1, 3)})
	h.remote.push(m9)
	github.answer(m9, listedPullJSON(9, "EXAMPLE-19: nine", "", "octocat", "feature/nine", m9, &merged, merged))
	runJob(t, survivalJobAt(t, store, h.remote, github, at(100)))
	stored, err := store.commitPulls(context.Background(), survivalRepo)
	if got := github.reads().commitReads; err != nil || !slices.Equal(got, []string{h.z}) || slices.ContainsFunc(stored, func(row commitPullRow) bool { return row.Commit == m9 }) {
		t.Fatalf("an hour after #9 merged, asked GitHub about %v and stored %+v, %v; want nothing of %s", got, stored, err, m9)
	}

	runJob(t, survivalJobAt(t, store, h.remote, github, merged.Add(30*24*time.Hour+dueWait)))
	if got := github.reads().commitReads; !slices.Equal(got, []string{h.z, m9}) {
		t.Fatalf("asked GitHub about %v, want %s, then #9's merge commit %s once", got, h.z, m9)
	}
	if row := store.view().lines[9]; row.MergeCommit != m9 || row.HeadBranch != "feature/nine" || row.LinesAdded != 3 || row.LinesSurvived != 3 {
		t.Fatalf("#9 = %+v, want its merge with GitHub's facts and 3 lines added and standing", row)
	}
}

func TestCodeSurvivalKeepsGitHubsAnswersWhenItRefusesALaterCommit(t *testing.T) {
	t.Parallel()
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
	if got := github.reads().commitReads; !slices.Equal(got, []string{h.m1, h.z, h.m2}) || !maps.Equal(stored, map[string]uint64{h.m1: 1, h.z: 0}) || len(store.lines) > 0 {
		t.Fatalf("asked GitHub about %v, stored answers %v and %d code_line_versions rows; want %s, %s and %s asked, #1's and the direct commit's answers stored, no row",
			got, stored, len(store.lines), h.m1, h.z, h.m2)
	}

	github.refuse("")
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40).Add(time.Hour)))
	if asked := github.reads().commitReads[3:]; !slices.Equal(asked, []string{h.m2}) {
		t.Fatalf("the next run asked GitHub about %v, want #2's merge commit %s alone", asked, h.m2)
	}
	requireView(t, "after GitHub answered", store.view(), h.view())
}

func TestCodeSurvivalGitHubClientSendsNothingOffItsBase(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var next string
	var reads, elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.URL.String()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprint(w, "[]")
	}))
	t.Cleanup(other.Close)
	base := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads = append(reads, r.URL.RawQuery+" "+r.Header.Get("Authorization"))
		if !r.URL.Query().Has("page") {
			w.Header().Set("Link", "<"+next+`>; rel="next"`)
		}
		mu.Unlock()
		fmt.Fprint(w, `[{"number":1,"updated_at":"2026-01-02T00:00:00Z"}]`)
	}))
	t.Cleanup(base.Close)
	client := newGitHubClient(base.URL, "test-token", base.Client().Transport)
	for _, page := range []string{other.URL, "http://" + strings.TrimPrefix(base.URL, "https://")} {
		address := page + "/repos/" + survivalRepo + "/pulls?page=2"
		mu.Lock()
		next, reads = address, nil
		mu.Unlock()
		if _, err := client.mergedPulls(context.Background(), survivalRepo, survivalT0); err != nil {
			t.Fatalf("a Link to %s: %v", address, err)
		}
		want := []string{"direction=desc&per_page=100&sort=updated&state=closed Bearer test-token", "direction=desc&page=2&per_page=100&sort=updated&state=closed Bearer test-token"}
		mu.Lock()
		if !slices.Equal(reads, want) {
			t.Errorf("a Link to %s: the client's base read %q, want %q", address, reads, want)
		}
		mu.Unlock()
	}
	if len(elsewhere) > 0 {
		t.Fatalf("a server off the client's base got %v", elsewhere)
	}
}

func TestCodeSurvivalGitHubClientDoesNotFollowAChangedOrigin(t *testing.T) {
	t.Parallel()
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
		if strings.HasPrefix(r.URL.Path, "/repos/"+survivalRepo+"/commits/") {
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
	if _, err := client.commitPull(t.Context(), survivalRepo, strings.Repeat("a", 40)); err != nil {
		t.Fatalf("same-origin redirect: %v; want success", err)
	}
}

func TestCodeSurvivalGitHubClientFollowsTenRedirectsOnItsOrigin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		redirects int
		follows   bool
	}{{10, true}, {11, false}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Count(r.URL.Path, "/x") < row.redirects {
				http.Redirect(w, r, r.URL.Path+"/x", http.StatusFound)
				return
			}
			fmt.Fprint(w, "[]")
		}))
		t.Cleanup(server.Close)
		client := newGitHubClient(server.URL, "", server.Client().Transport)
		_, err := client.mergedPulls(t.Context(), survivalRepo, survivalT0)
		if row.follows && err != nil || !row.follows && (err == nil || !strings.Contains(err.Error(), "redirect limit")) {
			t.Errorf("a chain of %d redirects: %v; want it followed %t", row.redirects, err, row.follows)
		}
	}
}

func TestCodeSurvivalRefusesAStoreThatLacksWhatItUses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		lacks []string
		want  []string
	}{
		{lacks: []string{"code_tips.start_at"}, want: []string{"events.code_tips has no column start_at"}},
		{lacks: []string{"code_removals.remover_login", "code_line_versions.gone"}, want: []string{"events.code_removals has no column remover_login", "events.code_line_versions has no column gone"}},
		{lacks: []string{"github_pull_messages"}, want: []string{"no events.github_pull_messages"}},
	} {
		t.Run(strings.Join(row.lacks, " "), func(t *testing.T) {
			t.Parallel()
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
