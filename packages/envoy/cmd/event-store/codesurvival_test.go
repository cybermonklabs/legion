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
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestCodeSurvivalStoreTriesTheNextReplica sends a read and an insert to two replicas, the first
// down: the run has no later loop that would send them again.
func TestCodeSurvivalStoreTriesTheNextReplica(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Code: 999. DB::Exception: down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	var mu sync.Mutex
	var inserted []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(r.URL.Query().Get("query"), "INSERT INTO events.code_tips") {
			mu.Lock()
			inserted = append(inserted, string(body))
			mu.Unlock()
			return
		}
		fmt.Fprintln(w, `{"tip":"`+strings.Repeat("a", 40)+`","read_ms":1767225600000}`)
	}))
	t.Cleanup(up.Close)
	store := &clickhouseCodeStore{clickhouse{urls: []string{down.URL, up.URL}, client: &http.Client{Timeout: 5 * time.Second}}}
	if kept, err := store.keptTip(context.Background(), survivalRepo); err != nil || kept != (keptTip{Tip: strings.Repeat("a", 40), ReadMillis: 1767225600000}) {
		t.Fatalf("keptTip = %+v, %v, want the second replica's tip", kept, err)
	}
	store.current = 0
	row := `{"repository":"example-org/example-repo","read_at":"2026-01-01 00:00:00.000","tip":"abc"}` + "\n"
	if err := store.insert(context.Background(), "code_tips", []byte(row)); err != nil || !slices.Equal(inserted, []string{row}) {
		t.Fatalf("insert = %v, the second replica took %q, want the row", err, inserted)
	}
}

// historyStore is a store that lists the history's repository from survivalT0 and holds its
// merged pr messages, with a gap row found on day 50 as TestCodeSurvivalLive's store has: every
// commit of the history is before the trusted point, so the job takes from GitHub's list the pull
// request of each the store holds no message for.
func historyStore(t *testing.T, h *survivalHistory) *fakeCodeStore {
	return &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.storedMessages(survivalRepo), gap: at(50)}
}

func historyGitHub(t *testing.T, h *survivalHistory, token string) *fakeGitHub {
	return newFakeGitHub(t, token, h.githubPages(), 2, map[string]string{"3": body3})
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

	runJob(t, survivalJobAt(t, store, h.remote, github, at(36)))
	extra := store.inserts[written:]
	if len(extra) != 1 || extra[0].table != "code_lines" || strings.Count(extra[0].body, "\n") != 1 {
		t.Fatalf("day 36 wrote %+v, want one code_lines row, #3's", extra)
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
		{repo: survivalRepo, published: at(1), pull: busPull{Number: "1", MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One", Body: "", BodyTruncated: "false"}},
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
		{repo: survivalRepo, published: at(1), pull: busPull{Number: "1", MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One", BodyTruncated: "false"}},
		{repo: survivalRepo, published: at(50), pull: busPull{Number: "5", MergeCommit: m5, HeadRef: "feature/five", Author: "octocat", Title: "Five", BodyTruncated: "false"}},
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
// empty store at day 40, when both pull requests are due, under four ways the store can hold
// GitHub's messages. In each, the direct commit has no message. Before the trusted point the job
// reads GitHub's list; after it, it asks GitHub about each commit no message names.
func TestCodeSurvivalReadsGitHubOnlyForCommitsTheStoreMayHaveLost(t *testing.T) {
	for _, row := range []struct {
		name     string
		messages []int
		gap      time.Time
		listed   bool
	}{
		{name: "the store holds no GitHub message", listed: true},
		{name: "#1 merged before the oldest stored message", messages: []int{2}, listed: true},
		{name: "a gap row found after the oldest message", messages: []int{6, 2}, gap: at(6.5), listed: true},
		{name: "every commit after the oldest message", messages: []int{1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := buildSmallHistory(t)
			store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(row.messages...), gap: row.gap}
			github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
			runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
			requireView(t, "day 40", store.view(), h.view())
			if row.listed && (github.listReads != 2 || len(github.commitReads) > 0) {
				t.Fatalf("read %d pages of GitHub's list and asked GitHub about commits %v, want 2 pages, #1's and the one that ends a day before it, and no commit",
					github.listReads, github.commitReads)
			}
			if !row.listed && (github.listReads != 0 || !slices.Equal(github.commitReads, []string{h.z})) {
				t.Fatalf("read %d pages of GitHub's list and asked GitHub about commits %v, want no page and the direct commit %s alone",
					github.listReads, github.commitReads, h.z)
			}
		})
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
		pull: busPull{Number: "3", MergeCommit: m3, HeadRef: "feature/three", Author: "octocat", Title: "Three", BodyTruncated: "false"}})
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
	// names it by its former name. A second listed repository has no remote.
	store := &fakeCodeStore{t: t, messages: h.storedMessages("Example-Org/Old-Name"), gap: at(50), listed: []listedRepository{
		{Project: "ALPHA", Repository: survivalRepo, StartMillis: at(3).UnixMilli()},
		{Project: "BETA", Repository: "Example-Org/Example-Repo", FormerNames: []string{"example-org/old-name"}, StartMillis: survivalT0.UnixMilli()},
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

func TestCodeSurvivalGivesGitTheTokenOnlyInItsEnvironment(t *testing.T) {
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
	var n int
	for line := range strings.Lines(string(calls)) {
		switch {
		case strings.HasPrefix(line, "call "):
			n++
			if strings.Contains(line, "test-token") || strings.Contains(line, "eC1hY2Nlc3MtdG9rZW46dGVzdC10b2tlbg") {
				t.Errorf("git's command line holds the token: %s", line)
			}
		case line != "config 1 http.extraHeader Authorization: Basic eC1hY2Nlc3MtdG9rZW46dGVzdC10b2tlbg==\n":
			t.Errorf("git's environment = %q, want the token as http.extraHeader", line)
		}
	}
	if n < 4 {
		t.Fatalf("the job ran git %d times, want its clone, rev-parse and two logs:\n%s", n, calls)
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
// so the run reads every commit after the start, but no measurement can use #9 before it is due,
// and its message can still arrive: the run asks GitHub nothing about it, and the run at its due
// time asks once.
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
	client := githubClient{base: base.URL, token: "test-token", client: base.Client()}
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

// TestCodeSurvivalTestSchemaHoldsWhatTheJobReadsAndWrites holds the job's test schema to the job:
// each table a read of the store names is created, and is one events_code_survival may read; each
// table a run inserts into is one it may insert into, and fakeCodeStore.insert holds every row the
// run writes to that table's columns.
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
	store := &clickhouseCodeStore{clickhouse{urls: []string{server.URL}, client: server.Client()}}
	ctx, names := context.Background(), []string{survivalRepo}
	reads := map[string]func() error{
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
		for _, table := range regexp.MustCompile(`\bevents\.(\w+)`).FindAllStringSubmatch(sql, -1) {
			read[table[1]] = true
			if _, ok := schema.columns[table[1]]; !ok {
				t.Errorf("the store reads events.%s, which the test schema does not create", table[1])
			}
		}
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
	if got := slices.Sorted(maps.Keys(inserted)); !slices.Equal(got, slices.Sorted(slices.Values(schema.writes))) {
		t.Errorf("a run inserted into %v; the test schema lets events_code_survival insert into %v", got, schema.writes)
	}
}
