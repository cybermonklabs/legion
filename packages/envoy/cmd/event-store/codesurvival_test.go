package main

import (
	"context"
	"fmt"
	"io"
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
// merged pr messages.
func historyStore(t *testing.T, h *survivalHistory) *fakeCodeStore {
	return &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.storedMessages(survivalRepo)}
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
		{repo: survivalRepo, pull: busPull{Number: "1", MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One", Body: "", BodyTruncated: "false"}},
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
		{repo: survivalRepo, pull: busPull{Number: "1", MergeCommit: m1, HeadRef: "feature/one", Author: "octocat", Title: "One", BodyTruncated: "false"}},
		{repo: survivalRepo, pull: busPull{Number: "5", MergeCommit: m5, HeadRef: "feature/five", Author: "octocat", Title: "Five", BodyTruncated: "false"}},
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
// GitHub's messages. In each, the direct commit has no message.
func TestCodeSurvivalReadsGitHubOnlyForCommitsTheStoreMayHaveLost(t *testing.T) {
	for _, row := range []struct {
		name     string
		messages []int
		coverage githubCoverage
		listed   bool
	}{
		{name: "the store holds no GitHub message", listed: true},
		{name: "#1 merged before the oldest stored message", messages: []int{2}, coverage: coveredFrom(at(6.5), time.Time{}), listed: true},
		{name: "a gap row found after the oldest message", messages: []int{2}, coverage: coveredFrom(at(0), at(6.5)), listed: true},
		{name: "every commit after the oldest message", messages: []int{1, 2}, coverage: coveredFrom(at(0), time.Time{})},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := buildSmallHistory(t)
			store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(row.messages...), coverage: row.coverage}
			github := newFakeGitHub(t, "", h.githubPages(), 2, nil)
			runJob(t, survivalJobAt(t, store, h.remote, github, at(40)))
			requireView(t, "day 40", store.view(), h.view())
			if row.listed && github.listReads != 2 {
				t.Fatalf("read %d pages of GitHub's list, want 2: #1's and the one that ends a day before it", github.listReads)
			}
			if !row.listed && github.requests != 0 {
				t.Fatalf("sent GitHub %d requests, want none: the store holds every message after the oldest", github.requests)
			}
		})
	}
}

// TestCodeSurvivalMeasuresAPullRequestPushedOnTopOfTheKeptTip pushes, after a run, a pull request
// whose merge commit is dated long before the run: it came due before the newest stored row was
// written, but no run examined it, since it lies after the kept tip.
func TestCodeSurvivalMeasuresAPullRequestPushedOnTopOfTheKeptTip(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(1, 2), coverage: coveredFrom(at(0), time.Time{})}
	github := newFakeGitHub(t, "", nil, 0, nil)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(200)))

	// #3's merge, day 50, is after #2's mark, day 37: the commit the chain gains can count against
	// no stored pull request, so the history did not change.
	m3 := h.remote.commit(at(50), "three", map[string]string{"c.txt": lines("c", 1, 3)})
	h.remote.push(m3)
	store.messages = append(store.messages, fakeBusMessage{repo: survivalRepo,
		pull: busPull{Number: "3", MergeCommit: m3, HeadRef: "feature/three", Author: "octocat", Title: "Three", BodyTruncated: "false"}})
	runJob(t, survivalJobAt(t, store, h.remote, github, at(201)))
	if row := store.view().lines[3]; row.MergeCommit != m3 || row.LinesAdded != 3 || row.LinesSurvived != 3 {
		t.Fatalf("#3 pushed on top of the kept tip = %+v, want its merge with 3 lines added and standing", row)
	}
	requireView(t, "#1 and #2 as stored", store.view().without(3), h.view())
}

func TestCodeSurvivalAsksGitHubNothingWhenNothingCameDue(t *testing.T) {
	h := buildSmallHistory(t)
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}, messages: h.messages(2), coverage: coveredFrom(at(6.5), time.Time{})}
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
	store := &fakeCodeStore{t: t, messages: h.storedMessages("Example-Org/Old-Name"), listed: []listedRepository{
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
