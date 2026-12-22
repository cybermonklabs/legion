package main

import (
	"bytes"
	"context"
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
)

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
			if !strings.HasPrefix(string(body), "SELECT tip,") || !strings.HasSuffix(string(body), " FORMAT JSONEachRow") {
				t.Errorf("unexpected SELECT: %q", body)
			}
			fmt.Fprintln(w, `{"tip":"abc","start_ms":1767225600000,"read_ms":1767225600000}`)
		case 2:
			if string(body) != "INSERT INTO events.code_tips SETTINGS deduplicate_insert = 'disable' FORMAT JSONEachRow\n"+row {
				t.Errorf("unexpected INSERT: %q", body)
			}
		default:
			t.Errorf("unexpected request %d: %q", requests, body)
		}
	}))
	t.Cleanup(server.Close)
	store := &clickhouseCodeStore{telemetry.NewClient(server.URL, telemetry.Login{User: "job", Password: "test-password"})}
	ctx := t.Context()
	if kept, err := store.keptTip(ctx, survivalRepo); err != nil || kept != (keptTip{Tip: "abc", StartMillis: 1767225600000, ReadMillis: 1767225600000}) {
		t.Fatalf("keptTip = %+v, %v, want the stored tip", kept, err)
	}
	if err := store.insert(ctx, "code_tips", []byte(row)); err != nil {
		t.Fatal(err)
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
	if len(extra) != 2 || extra[0].table != "code_lines" || strings.Count(extra[0].body, "\n") != 1 || extra[1].table != "code_tips" {
		t.Fatalf("day 36 wrote %+v, want one code_lines row, #3's, and then the tip", extra)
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

// TestCodeSurvivalMeasuresAgainAfterARunThatKeptNoTip measures #1, lands a commit dated before its
// mark that removes two of its lines, and runs the job over a store that takes the new code_lines
// row and refuses the tip. The branch then goes back to the kept tip: the stored row was counted
// after that tip was read, so the next run measures #1 again over the chain it reads, and keeps the
// tip again though it is the same one. The control: the refused run's row is there, measured over
// the chain that held the late commit.
func TestCodeSurvivalMeasuresAgainAfterARunThatKeptNoTip(t *testing.T) {
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 5)})
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	r.push(m1)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
	}}
	github := newFakeGitHub(t, "", [][]map[string]any{{}}, 1, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	measured := store.view()
	if row := measured.lines[1]; row.LinesAdded != 10 || row.LinesSurvived != 10 {
		t.Fatalf("#1 = %+v, want 10 lines added and standing", row)
	}

	late := r.commit(at(10), "late", map[string]string{"f1.txt": lines("f1", 3, 10)})
	r.push(late)
	store.refuse = "code_tips"
	if err := survivalJobAt(t, store, r, github, at(41)).run(context.Background()); err == nil {
		t.Fatal("the run whose tip the store refused succeeded")
	}
	if row := store.view().lines[1]; row.LinesSurvived != 8 {
		t.Fatalf("control: #1 after the refused run = %+v, want its row with 8 lines standing", row)
	}
	requireCountedAt(t, store, at(41), 1)
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{m1}) {
		t.Fatalf("control: tips after the refused run = %v, want [%s]", tips, m1)
	}

	store.refuse = ""
	r.push(m1)
	runJob(t, survivalJobAt(t, store, r, github, at(42)))
	requireView(t, "after the branch went back to the kept tip", store.view(), measured)
	requireCountedAt(t, store, at(42), 1)
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{m1, m1}) {
		t.Fatalf("tips = %v, want [%s %s]: the run kept the same tip again", tips, m1, m1)
	}
	written := len(store.inserts)
	runJob(t, survivalJobAt(t, store, r, github, at(43)))
	if extra := store.inserts[written:]; len(extra) > 0 {
		t.Fatalf("a run after the kept tip covered every row wrote %+v", extra)
	}
}

// TestCodeSurvivalMeasuresAgainAfterAStoppedRunInTheSameMillisecond runs the stopped run of
// TestCodeSurvivalMeasuresAgainAfterARunThatKeptNoTip half a millisecond after the run that kept
// the tip, so the job's clock reads the same millisecond for both. The stopped run's row is stamped
// a millisecond after the kept tip, and the next run, after the branch went back to the kept tip,
// measures #1 again.
func TestCodeSurvivalMeasuresAgainAfterAStoppedRunInTheSameMillisecond(t *testing.T) {
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 5)})
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	r.push(m1)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
	}}
	github := newFakeGitHub(t, "", [][]map[string]any{{}}, 1, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	measured := store.view()

	late := r.commit(at(10), "late", map[string]string{"f1.txt": lines("f1", 3, 10)})
	r.push(late)
	store.refuse = "code_tips"
	if err := survivalJobAt(t, store, r, github, at(40).Add(500*time.Microsecond)).run(context.Background()); err == nil {
		t.Fatal("the run whose tip the store refused succeeded")
	}
	if row := store.view().lines[1]; row.LinesSurvived != 8 {
		t.Fatalf("control: #1 after the refused run = %+v, want its row with 8 lines standing", row)
	}
	requireCountedAt(t, store, at(40).Add(time.Millisecond), 1)

	store.refuse = ""
	r.push(m1)
	runJob(t, survivalJobAt(t, store, r, github, at(41)))
	requireView(t, "after the branch went back to the kept tip", store.view(), measured)
}

// TestCodeSurvivalMeasuresAgainAfterAStoppedRunWhoseClockWentBack keeps a tip on day 60, after
// #1's row of day 40, and then a run whose clock reads day 50, behind that tip but after #1's row,
// measures #1 again after a late commit and stops before it keeps its tip. Its rows are stamped a
// millisecond after the kept tip, and the next run, after the branch went back to the kept tip,
// measures #1 again.
func TestCodeSurvivalMeasuresAgainAfterAStoppedRunWhoseClockWentBack(t *testing.T) {
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 5)})
	m1 := r.commit(at(1), "first", map[string]string{"f1.txt": lines("f1", 1, 10)})
	m2 := r.commit(at(20), "second", map[string]string{"f2.txt": lines("f2", 1, 4)})
	r.push(m2)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: []fakeBusMessage{
		{repo: survivalRepo, published: at(1), pull: pullMessage{Number: 1, MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One"}},
		{repo: survivalRepo, published: at(20), pull: pullMessage{Number: 2, MergeCommit: m2, HeadRef: "feature/two", Author: "octocat", Title: "Two"}},
	}}
	github := newFakeGitHub(t, "", [][]map[string]any{{}}, 1, nil)
	// Day 40: #1 alone is due. Day 60: #2 is, and the run keeps the same tip again.
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	runJob(t, survivalJobAt(t, store, r, github, at(60)))
	requireCountedAt(t, store, at(40), 1)
	requireCountedAt(t, store, at(60), 2)
	if tips := store.tipsOf(survivalRepo); !slices.Equal(tips, []string{m2, m2}) {
		t.Fatalf("control: tips = %v, want [%s %s]", tips, m2, m2)
	}
	measured := store.view()

	late := r.commit(at(10), "late", map[string]string{"f1.txt": lines("f1", 3, 10)})
	r.push(late)
	store.refuse = "code_tips"
	if err := survivalJobAt(t, store, r, github, at(50)).run(context.Background()); err == nil {
		t.Fatal("the run whose tip the store refused succeeded")
	}
	if row := store.view().lines[1]; row.LinesSurvived != 8 {
		t.Fatalf("control: #1 after the refused run = %+v, want its row with 8 lines standing", row)
	}
	requireCountedAt(t, store, at(60).Add(time.Millisecond), 1, 2)

	store.refuse = ""
	r.push(m2)
	runJob(t, survivalJobAt(t, store, r, github, at(61)))
	requireView(t, "after the branch went back to the kept tip", store.view(), measured)
	requireCountedAt(t, store, at(61), 1, 2)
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
// GitHub's messages. In each, the direct commit has no message. Before the trusted point the job
// reads GitHub's list; it asks GitHub about each commit after it that no message names, and about
// each the list did not name, the direct commit in every case.
func TestCodeSurvivalReadsGitHubOnlyForCommitsTheStoreMayHaveLost(t *testing.T) {
	for _, row := range []struct {
		name     string
		messages []int
		pages    int
	}{
		{name: "the store holds no GitHub message", pages: 2},
		{name: "#1 merged before the oldest stored message", messages: []int{2}, pages: 2},
		{name: "every commit after the oldest message", messages: []int{1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := buildSmallHistory(t)
			store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(row.messages...)}
			github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
			runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
			requireView(t, "day 40", store.view(), h.view())
			if github.listReads != row.pages || !slices.Equal(github.commitReads, []string{h.z}) {
				t.Fatalf("read %d pages of GitHub's list and asked GitHub about commits %v, want %d pages (#1's and the one that ends a day before it, where the list is read) and the direct commit %s alone",
					github.listReads, github.commitReads, row.pages, h.z)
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

// requireCountedAt fails the test unless each of numbers' newest code_lines row was counted at when.
func requireCountedAt(t *testing.T, store *fakeCodeStore, when time.Time, numbers ...uint64) {
	t.Helper()
	newest := newestLines(store.lines, survivalRepo)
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

// TestCodeSurvivalAsksGitHubAboutACommitItsListSkipped measures the small history from a store with
// no GitHub message, through a list that skips #1, as a page does when a pull request before it is
// reopened during the read. The job asks GitHub about each commit the list did not name, #1's merge
// commit and the direct commit, keeps both answers, and the next run asks GitHub nothing.
func TestCodeSurvivalAsksGitHubAboutACommitItsListSkipped(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}}
	pages := h.githubPages()
	pages[0] = pages[0][:1]
	github := newFakeGitHub(t, "", pages, 2, nil)
	github.answer(h.m1, h.pullJSON(1))
	runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
	requireView(t, "day 40", store.view(), h.view())
	if !slices.Equal(github.commitReads, []string{h.m1, h.z}) {
		t.Fatalf("asked GitHub about %v, want #1's merge commit %s and the direct commit %s", github.commitReads, h.m1, h.z)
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
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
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
// code_lines insert, then over the same store taking it. The failed run must leave no tip, which
// would tell the next run it had read the chain, and the next run must write each pull request
// and each removal once.
func TestCodeSurvivalLosesNoRowWhenItsLinesInsertFails(t *testing.T) {
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	store.refuse = "code_lines"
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
		t.Fatalf("the failed run stored removals %+v, want its measurement's %+v", removed, full.removals)
	}
	if len(store.lines) > 0 || len(store.tipsOf(survivalRepo)) > 0 {
		t.Fatalf("the failed run stored code_lines %+v and tips %v, want none", store.lines, store.tipsOf(survivalRepo))
	}

	store.refuse = ""
	written := len(store.inserts)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(80).Add(time.Hour)))
	requireView(t, "after a run whose inserts the store took", store.view(), full)
	rows := map[string]int{}
	for _, insert := range store.inserts[written:] {
		rows[insert.table] += strings.Count(insert.body, "\n")
	}
	if want := map[string]int{"code_lines": 4, "code_removals": 3, "code_tips": 1}; !maps.Equal(rows, want) {
		t.Fatalf("the run after the failed one wrote %v rows, want %v: each pull request, removal and the tip once", rows, want)
	}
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
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(6, 2), refuse: "code_lines"}
	github := newFakeGitHub(t, "", nil, 0, nil)
	github.answer(h.m1, h.pullJSON(1))
	if err := survivalJobAt(t, store, h.remote, github, at(40)).run(context.Background()); err == nil {
		t.Fatal("run = nil, want the refused code_lines insert's failure")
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
		t.Fatalf("asked GitHub about %v, stored answers %v and %d code_lines rows; want %s, %s and %s asked, #1's and the direct commit's answers stored, no row",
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
// tables a run inserts into are writtenRows and those it may insert into, and fakeCodeStore
// checks each written row against the columns of its table.
func TestCodeSurvivalTestSchemaHoldsWhatTheJobReadsAndWrites(t *testing.T) {
	schema, err := testSchema()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(body))
		mu.Unlock()
	}))
	t.Cleanup(server.Close)
	store := &clickhouseCodeStore{telemetry.NewClient(server.URL, telemetry.Login{})}
	ctx, names := context.Background(), []string{survivalRepo}
	reads := map[string]func() error{
		"columns":            func() error { _, err := store.columns(ctx, readTables); return err },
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
	read := map[string]bool{}
	for _, sql := range sent {
		for _, table := range eventsTable.FindAllStringSubmatch(sql, -1) {
			read[table[1]] = true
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
		{lacks: []string{"code_removals.remover_login", "code_lines.gone"}, want: []string{"events.code_removals has no column remover_login", "events.code_lines has no column gone"}},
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
