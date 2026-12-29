package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/codesurvival"
)

func TestCodeSurvivalAsksGitHubAboutNoDirectPushBeforeTheTrustedPoint(t *testing.T) {
	t.Parallel()
	r := newSurvivalRemote(t, survivalRepo)
	r.commit(at(-1), "base", map[string]string{"base.txt": lines("base", 1, 3)})
	var direct []string
	for i := range 30 {
		direct = append(direct, r.commit(at(1+0.1*float64(i)), fmt.Sprintf("direct %d", i), map[string]string{"d.txt": lines("d", 1, i+1)}))
	}
	m1 := r.commit(at(5), "one", map[string]string{"a.txt": lines("a", 1, 6)})
	r.push(m1)
	merged := at(5)
	pages := [][]map[string]any{{listedPullJSON(1, "EXAMPLE-11: one", "", "octocat", "feature/one", m1, &merged, at(5.5))}}
	store := &fakeCodeStore{t: t, listed: []listedRepository{listedAt(survivalT0)}}
	github := newFakeGitHub(t, "", pages, 1, nil)
	runJob(t, survivalJobAt(t, store, r, github, at(40)))
	if got := github.reads(); len(got.commitReads) != 0 || got.listPasses != 2 {
		t.Fatalf("read GitHub's list %d times and asked GitHub about %d commits, want two reads and none", got.listPasses, len(got.commitReads))
	}
	answers, _ := store.commitPulls(t.Context(), survivalRepo)
	got := map[string]uint64{}
	for _, answer := range answers {
		got[answer.Commit] = answer.PullRequest
	}
	for _, sha := range direct {
		if pull, ok := got[sha]; !ok || pull != 0 {
			t.Fatalf("the direct push %s: stored %d, %t; want merged none", sha, pull, ok)
		}
	}
	if got[m1] != 1 {
		t.Fatalf("#1's merge commit is stored as #%d, want #1", got[m1])
	}
}

func TestCodeSurvivalRetriesUnansweredCommits(t *testing.T) {
	t.Parallel()
	h := buildSurvivalHistory(t)
	store, github := historyStore(t, h), historyGitHub(t, h, "")
	jobAt := func(day float64) *codeSurvivalJob {
		return survivalJobAt(t, store, h.remote, github, at(day))
	}
	refuse := func(day float64, commit string) {
		t.Helper()
		asked, written := len(github.reads().commitReads), len(store.inserts)
		github.refuse(commit)
		err := jobAt(day).run(t.Context())
		github.refuse("")
		if got := github.reads().commitReads[asked:]; err == nil || !slices.Equal(got, []string{commit}) {
			t.Fatalf("GitHub refused %s: run = %v, new commit reads = %v; want a failed run and just that read", commit, err, got)
		}
		if extra := store.inserts[written:]; len(extra) != 0 {
			t.Fatalf("GitHub refused %s: the job wrote %+v, want no inserts", commit, extra)
		}
	}

	refuse(79, h.m2)
	runJob(t, jobAt(80))
	if got := github.reads(); got.listReads != 0 || !slices.Equal(got.commitReads, []string{h.m2, h.m2, h.d, h.e}) {
		t.Fatalf("GitHub list reads = %d, commit reads = %v; want only #2 twice and both direct commits once", got.listReads, got.commitReads)
	}

	merge := h.remote.merge(at(100), h.m1, h.m4)
	h.remote.push(merge)
	refuse(140, merge)
	asked, written := len(github.reads().commitReads), len(store.answers)
	runJob(t, jobAt(141))
	if got := github.reads(); got.listReads != 0 || !slices.Equal(got.commitReads[asked:], []string{merge}) {
		t.Fatalf("GitHub list reads = %d, new commit reads = %v; want just the retry of %s", got.listReads, got.commitReads[asked:], merge)
	}
	if got := store.answers[written:]; len(got) != 1 || got[0].Commit != merge || got[0].PullRequest != 0 {
		t.Fatalf("new answers = %+v; want one zero answer for %s", got, merge)
	}

	requests, inserts := github.reads().requests, len(store.inserts)
	runJob(t, jobAt(142))
	if extra := github.reads().requests - requests; extra != 0 || len(store.inserts) != inserts {
		t.Fatalf("repeat sent %d GitHub requests and wrote %d inserts, want neither", extra, len(store.inserts)-inserts)
	}
}

type answerRun struct {
	t      *testing.T
	store  *fakeCodeStore
	job    *codeSurvivalJob
	chain  []codesurvival.Commit
	needed []int

	mu     sync.Mutex
	served []string
	stopAt int
	cancel context.CancelFunc
}

func newAnswerRun(t *testing.T, commits int) *answerRun {
	a := &answerRun{t: t, store: &fakeCodeStore{t: t, settled: true, messages: []fakeBusMessage{{repo: survivalRepo, published: at(1),
		pull: pullMessage{Number: 9, MergeCommit: strings.Repeat("9", 40), HeadRef: "feature/elsewhere", Author: "octocat", Title: "Elsewhere"}}}}}
	for i := range commits {
		a.chain = append(a.chain, codesurvival.Commit{SHA: fmt.Sprintf("%040x", i+1), CommittedAt: at(10).Add(time.Duration(i) * time.Minute)})
		a.needed = append(a.needed, i)
	}
	github := newFakeGitHub(t, "", nil, 0, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		if a.stopAt > 0 && len(a.served)+1 == a.stopAt {
			a.cancel()
			a.mu.Unlock()
			return
		}
		a.served = append(a.served, path.Base(path.Dir(r.URL.Path)))
		a.mu.Unlock()
		github.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	a.job = &codeSurvivalJob{store: a.store, github: newGitHubClient(server.URL, "", server.Client().Transport)}
	return a
}

func (a *answerRun) read(ctx context.Context) (int, error) {
	answers, _ := a.store.commitPulls(ctx, survivalRepo)
	repo := codeRepository{name: survivalRepo, names: []string{survivalRepo}, start: survivalT0}
	messages, _ := a.store.mergedPulls(ctx, repo.names)
	_, asked, err := a.job.pullFacts(ctx, repo, a.chain, a.needed, nil, answers, messages, at(20).Format(millisLayout))
	return asked, err
}

func TestCodeSurvivalKeepsGitHubsAnswersInBatchesWhenItsRunIsCutOff(t *testing.T) {
	t.Parallel()
	a := newAnswerRun(t, 600)
	ctx, cancel := context.WithCancel(t.Context())
	a.mu.Lock()
	a.cancel, a.stopAt = cancel, 502
	a.mu.Unlock()
	if _, err := a.read(ctx); err == nil {
		t.Fatal("a run whose context ended read every commit, want an error")
	}
	if n := len(a.store.answers); n != answerBatch {
		t.Fatalf("the cut-off run stored %d answers, want the first batch of %d", n, answerBatch)
	}

	a.mu.Lock()
	a.served, a.stopAt = nil, 0
	a.mu.Unlock()
	asked, err := a.read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, commit := range a.chain[answerBatch:] {
		want = append(want, commit.SHA)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !slices.Equal(a.served, want) || asked != len(want) {
		t.Fatalf("the next run asked GitHub about %d commits (%d served), want the %d with no stored answer", asked, len(a.served), len(want))
	}
	if n := len(a.store.answers); n != len(a.chain) {
		t.Fatalf("the store holds %d answers after both runs, want %d", n, len(a.chain))
	}
}

func TestCodeSurvivalStopsAskingGitHubAtAnAnswerInsertTheStoreRefuses(t *testing.T) {
	t.Parallel()
	a := newAnswerRun(t, 600)
	a.store.refuse = "code_commit_pulls"
	_, err := a.read(t.Context())
	var unconfirmed *unconfirmedInsert
	if !errors.As(err, &unconfirmed) {
		t.Fatalf("read = %v, want an unconfirmed insert", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.served) != answerBatch || !slices.Equal(a.store.sent, []string{"code_commit_pulls"}) {
		t.Fatalf("asked GitHub about %d commits and sent the inserts %v, want %d and the one refused insert", len(a.served), a.store.sent, answerBatch)
	}
}
