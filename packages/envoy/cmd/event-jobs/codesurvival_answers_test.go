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

	"github.com/sjawhar/envoy/internal/codesurvival"
)

// TestCodeSurvivalAsksGitHubAboutNoDirectPushBeforeTheTrustedPoint measures a history of thirty
// direct pushes and one pull request from a store with no GitHub message, so every commit is before
// the trusted point. The job reads GitHub's list twice and asks GitHub about no commit: each direct
// push is stored as merged none and the pull request's merge commit as its pull request. Before,
// the job asked GitHub about each commit the list did not name, each direct push.
func TestCodeSurvivalAsksGitHubAboutNoDirectPushBeforeTheTrustedPoint(t *testing.T) {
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
	if len(github.commitReads) != 0 || github.listPasses != 2 {
		t.Fatalf("read GitHub's list %d times and asked GitHub about %d commits, want two reads and none", github.listPasses, len(github.commitReads))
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

// answerRun is a store that trusts GitHub's messages from day 1 and a GitHub that answers merged
// none for each commit, served through a server that ends the read's context at the read numbered
// stopAt, before it answers it, as a run's deadline does.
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

// read runs the job's read of the commits' pull requests over what the store holds, and answers
// how many commits it asked GitHub about and its error.
func (a *answerRun) read(ctx context.Context) (int, error) {
	answers, _ := a.store.commitPulls(ctx, survivalRepo)
	repo := codeRepository{name: survivalRepo, names: []string{survivalRepo}, start: survivalT0}
	_, asked, err := a.job.pullFacts(ctx, repo, a.chain, a.needed, nil, answers, at(20).Format(millisLayout))
	return asked, err
}

// TestCodeSurvivalKeepsGitHubsAnswersInBatchesWhenItsRunIsCutOff asks GitHub about 600 commits
// after the trusted point and ends the run's context at the 502nd read, as a deadline does. The
// first batch of 500 answers is stored while the context lives; the 501st, in the batch the store
// never got, is lost. The next run asks GitHub only about the 100 commits with no stored answer.
// Before, the job stored every answer after its last read, with the ended context, and kept none.
func TestCodeSurvivalKeepsGitHubsAnswersInBatchesWhenItsRunIsCutOff(t *testing.T) {
	a := newAnswerRun(t, 600)
	ctx, cancel := context.WithCancel(t.Context())
	a.cancel, a.stopAt = cancel, 502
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
	if !slices.Equal(a.served, want) || asked != len(want) {
		t.Fatalf("the next run asked GitHub about %d commits (%d served), want the %d with no stored answer", asked, len(a.served), len(want))
	}
	if n := len(a.store.answers); n != len(a.chain) {
		t.Fatalf("the store holds %d answers after both runs, want %d", n, len(a.chain))
	}
}

// TestCodeSurvivalStopsAskingGitHubAtAnAnswerInsertTheStoreRefuses asks GitHub about 600 commits
// over a store that refuses code_commit_pulls. The first batch's insert fails, and the job stops
// there as an unconfirmed insert, sending no other insert and asking GitHub about no more commits.
func TestCodeSurvivalStopsAskingGitHubAtAnAnswerInsertTheStoreRefuses(t *testing.T) {
	a := newAnswerRun(t, 600)
	a.store.refuse = "code_commit_pulls"
	_, err := a.read(t.Context())
	var unconfirmed *unconfirmedInsert
	if !errors.As(err, &unconfirmed) {
		t.Fatalf("read = %v, want an unconfirmed insert", err)
	}
	if len(a.served) != answerBatch || !slices.Equal(a.store.sent, []string{"code_commit_pulls"}) {
		t.Fatalf("asked GitHub about %d commits and sent the inserts %v, want %d and the one refused insert", len(a.served), a.store.sent, answerBatch)
	}
}
