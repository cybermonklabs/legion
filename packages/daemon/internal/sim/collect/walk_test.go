package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The walk of a base branch starts at the tip the branch has today, and the window's inputs end
// at the run-out after its span. A walk that read every commit from that tip down would send a
// request of its own for each commit the branch took since the window, which on a busy
// repository is thousands of requests of the installation's quota, and that quota is what bounds
// a collection. So the walk reads each commit up to the inputs' end and the margin past it, and
// nothing of the commits after that margin.
func TestTheWalkReadsNoCommitPastTheMarginAfterTheInputsEnd(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureAfterTheRunOut(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("Collect: %v", err)
	}

	read := map[string]bool{}
	for _, sent := range fixture.github.all() {
		if sha, held := commitRead(sent.path); held {
			read[sha] = true
		}
	}
	if read[fixturePastTheBound] {
		t.Errorf("the collector read the pull requests of the commit of %s, which is past the end of the window's "+
			"inputs and the %s after it", fixturePastTheBoundAt, mergesMargin)
	}
	if !read[fixtureAfterTheRunOut] {
		t.Errorf("the collector read nothing of the commit of %s, which is inside the %s past the inputs' end: "+
			"GitHub can record the merge of such a commit inside the window", fixtureAfterTheRunOutAt, mergesMargin)
	}

	var walked []string
	for _, merge := range writtenMerges(t, out, "acme__repo-1") {
		walked = append(walked, merge.SHA)
	}
	if want := []string{fixture.base1, fixture.base2, fixture.base3}; !slices.Equal(walked, want) {
		t.Errorf("the merges of acme/repo-1 are %v, want the branch's commits up to the inputs' end, %v", walked, want)
	}
}

// A pull request that never merged is read against the last commit of its base branch inside the
// window, and its verdicts run along the branch's first-parent chain up to that commit. The
// commits the branch took after the run-out are no part of that: the window's run ends at its
// run-out, and the clones an operator gathers need not hold a commit the branch took since.
func TestAHeadThatNeverMergedIsReadAgainstTheLastCommitInsideTheWindow(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureAfterTheRunOut(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("Collect: %v", err)
	}

	var readings []raw.GitReadingFields
	for _, line := range rawLines(t, out, filepath.Join(raw.RawGitDir, "acme__repo-1.jsonl")) {
		for _, after := range []string{fixtureAfterTheRunOut, fixturePastTheBound} {
			if strings.Contains(line, after) {
				t.Errorf("the git readings of acme/repo-1 name %s, a commit the branch took after the run-out:\n%s",
					after, line)
			}
		}
		var reading raw.GitReadingFields
		if err := json.Unmarshal([]byte(line), &reading); err != nil {
			t.Fatalf("the git line %s: %v", line, err)
		}
		if reading.Kind == raw.GitReadingLine && reading.PR == 20 {
			readings = append(readings, reading)
		}
	}
	if len(readings) != 1 {
		t.Fatalf("the git readings hold %d readings of the head of #20, which never merged, want one", len(readings))
	}
	if readings[0].Tip != fixture.base3 {
		t.Errorf("the head of #20 was read against the tip %s, want the branch's last commit inside the window, %s",
			readings[0].Tip, fixture.base3)
	}
	var bases []string
	for _, verdict := range readings[0].Verdicts {
		bases = append(bases, verdict.Base)
	}
	if want := []string{fixture.base2}; !slices.Equal(bases, want) {
		t.Errorf("the head of #20 has verdicts at %v, want the base commits of the window whose paths it meets, %v",
			bases, want)
	}
}

// A collection that stops in a walk has read the pull requests of each commit it walked and each
// pull request a commit's squash suffix names, and no file of the raw directory holds one of
// those answers. A resume takes each of them from the walk's own file, so it sends no request
// twice, names the inputs that walk lacked where it named them, and leaves the directory an
// uninterrupted collection leaves, the merges file included.
func TestAResumedWalkReadsNoCommitTheCollectionBeforeItRead(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, resumed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "resumed")
	fixture := newFixtureAfterTheRunOut(t, whole)
	collected, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	lacking := window.UnreadableInput{Kind: "commit-pulls", Subject: "acme/repo-1:" + fixture.base1,
		Reason: "http-404", Detail: "GitHub lists no pull request of the commit"}
	if !slices.Contains(collected.Unread, lacking) {
		t.Fatalf("the uninterrupted collection lacks the inputs %+v, want %+v among them: this test means nothing "+
			"unless the walk named one", collected.Unread, lacking)
	}
	// The collection sends its requests in the same order each time, so the first read of a
	// commit's pull requests in the uninterrupted collection is where the next one is stopped.
	stop := slices.IndexFunc(fixture.github.all(), func(sent request) bool { _, held := commitRead(sent.path); return held })
	if stop < 0 {
		t.Fatal("the uninterrupted collection read the pull requests of no commit; this test means nothing without one")
	}

	cfg := fixture.cfg
	cfg.Out = resumed
	mark := fixture.github.count()
	fixture.refuseAfter(stop + 1)
	if _, err := Collect(context.Background(), cfg); err == nil {
		t.Fatal("the collection the fake GitHub refused ended with no error")
	}
	fixture.refuseAfter(0)
	// The reads the fake answered before it refused the rest: a request it refused was answered
	// nowhere, and the collection that resumes sends that one again.
	answered := fixture.github.since(mark)
	if len(answered) < stop+1 {
		t.Fatalf("the collection that stopped sent %d requests, want the %d the fake answered at least", len(answered), stop+1)
	}
	read := walkReads(answered[:stop+1])
	if len(read) < 2 {
		t.Fatalf("the collection that stopped made %d reads of the walk, want the branch's listing and a commit's "+
			"at least", len(read))
	}

	mark = fixture.github.count()
	cfg.Resume = true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resumed collection: %v", err)
	}
	for _, sent := range walkReads(fixture.github.since(mark)) {
		if slices.Contains(read, sent) {
			t.Errorf("the resumed collection read %s?%s again, which the collection before it had read in its walk",
				sent.path, sent.query)
		}
	}
	sameRawDirectories(t, whole, resumed)
}

// A stop can cut the last answer of the walk's file in the middle of its line: a resume reads
// every answer before it and reads that one's subject again. The answers it reads go into the
// file after the whole lines it took, so a resume after it, the one before it having stopped
// in the walk again, takes every answer that one read and reads none of them a third time.
func TestAResumeTakesEveryAnswerTheResumeBeforeItWroteAfterACutLine(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	whole, resumed := filepath.Join(dirs, "whole"), filepath.Join(dirs, "resumed")
	fixture := newFixtureAfterTheRunOut(t, whole)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the uninterrupted collection: %v", err)
	}
	// The collection sends its requests in the same order each time, so the first read of a
	// commit's pull requests in the uninterrupted collection is where the next one is stopped.
	stop := slices.IndexFunc(fixture.github.all(), func(sent request) bool { _, held := commitRead(sent.path); return held })
	if stop < 0 {
		t.Fatal("the uninterrupted collection read the pull requests of no commit; this test means nothing without one")
	}
	cfg := fixture.cfg
	cfg.Out = resumed
	fixture.refuseAfter(stop + 1)
	if _, err := Collect(context.Background(), cfg); err == nil {
		t.Fatal("the collection the fake GitHub refused ended with no error")
	}
	fixture.refuseAfter(0)
	// The stop cut the answer it was writing, the file's last, ten bytes into its line.
	walked := filepath.Join(resumed, collectWalkFile)
	answers := strings.Count(string(readRaw(t, resumed, collectWalkFile)), "\n")
	if answers < 2 {
		t.Fatalf("the walk's file holds %d answers, want the branch's listing and a commit's at least", answers)
	}
	cutFile(t, walked, answers-1, 10)

	// The first resume reads the cut answer's subject again and the walk's next read, and the
	// fake refuses the read after them.
	cfg.Resume = true
	mark := fixture.github.count()
	const answered = 3
	fixture.refuseAfter(answered)
	if _, err := Collect(context.Background(), cfg); err == nil {
		t.Fatal("the resume the fake GitHub refused ended with no error")
	}
	fixture.refuseAfter(0)
	sent := fixture.github.since(mark)
	if len(sent) <= answered {
		t.Fatalf("the first resume sent %d requests, want the %d the fake answered and one more", len(sent), answered)
	}
	read := walkReads(sent[:answered])
	if len(read) < 2 {
		t.Fatalf("the first resume made %d reads of the walk the fake answered, want the cut answer's and the next one",
			len(read))
	}

	mark = fixture.github.count()
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the second resume: %v", err)
	}
	for _, again := range walkReads(fixture.github.since(mark)) {
		if slices.Contains(read, again) {
			t.Errorf("the second resume read %s?%s again, which the first resume had read and written into the walk's file",
				again.path, again.query)
		}
	}
	sameRawDirectories(t, whole, resumed)
}

// The walk keeps what GitHub lists of each commit, so that a commit the walks of two branches
// share is read once, and a busy branch's walk reads thousands of commits. It keeps the fields
// it places a commit by and not the answers themselves: a walk that held every answer's body
// would grow by the whole of what GitHub served it, and the memory of the machine a collection
// runs on is what ends it.
//
// The test reads the process's heap, so it runs on its own: it is not parallel, and the runner
// holds every parallel test of the package until the tests that are not parallel have run. Beside
// the package's parallel tests, the heap grew by 2.1 to 4.5 MB in three runs of eight, which is
// their allocation and not the walk's.
func TestTheWalkHoldsNoBodyOfTheAnswersItReads(t *testing.T) {
	const commits, padding = 24, 256 << 10
	listed := make([]string, 0, commits)
	for i := commits; i >= 1; i-- {
		parents := ""
		if i > 1 {
			parents = fmt.Sprintf(`{"sha":%q}`, commitOfWalk(i-1))
		}
		listed = append(listed, fmt.Sprintf(
			`{"sha":%q,"commit":{"message":"commit %d","committer":{"date":"2001-03-05T12:%02d:00Z"}},"parents":[%s]}`,
			commitOfWalk(i), i, i, parents))
	}
	listing := "[" + strings.Join(listed, ",") + "]"
	// The pull request GitHub lists of each commit merged as no commit of this branch, so the
	// walk places every commit at its committer's time and reads nothing else of it. Its body is
	// the bulk of the answer, as a pull request's body is, and the walk reads none of it.
	answer := fmt.Sprintf(`[{"number":7,"state":"closed","draft":false,"user":{"login":"person-1"},`+
		`"head":{"ref":"other","sha":%q},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},`+
		`"created_at":"2001-03-05T01:00:00Z","closed_at":null,"merged_at":null,"merge_commit_sha":null,"body":%q}]`,
		strings.Repeat("e", 40), strings.Repeat("f", 40), strings.Repeat("b", padding))

	var held struct {
		sync.Mutex
		first, last int64
		reads       int
	}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if _, commit := commitRead(r.URL.Path); commit {
			// The collection waits for this answer and holds nothing of the one before it but
			// what it read out of it, so the heap here is what the walk keeps.
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			held.Lock()
			if held.reads == 0 {
				held.first = int64(stats.HeapAlloc)
			}
			held.last, held.reads = int64(stats.HeapAlloc), held.reads+1
			held.Unlock()
			fmt.Fprint(w, answer)
			return
		}
		if r.URL.Path == "/repos/acme/repo-1/commits" {
			fmt.Fprint(w, listing)
			return
		}
		githubtest.Unexpected(t, w, r)
	}})

	cfg := Config{GitHubAPI: api, GitHubTokens: map[string]string{"": "github-token-of-the-test"}}
	c := &collection{
		cfg:   cfg,
		reach: at(t, "2001-03-05T00:00:00Z"),
		end:   at(t, "2001-03-06T00:00:00Z"),
		files: map[string]string{},
	}
	reader, err := newGitHubReader(cfg, &c.counts.GitHubReads, &c.mu)
	if err != nil {
		t.Fatal(err)
	}
	c.github = reader
	r := &repoReads{
		name: "acme/repo-1", owner: "acme", numbers: []int{1},
		pulls:       map[int]raw.PullRequest{1: {Number: 1, BaseRef: "main"}},
		unread:      map[int]bool{},
		timelines:   map[int][]raw.TimelineEvent{},
		commitPulls: map[string]commitPullsRead{},
	}
	if err := c.readMerges(context.Background(), r); err != nil {
		t.Fatalf("the walk of main: %v", err)
	}

	if len(r.merges) != commits || held.reads != commits {
		t.Fatalf("the walk read the pull requests of %d commits and placed %d, want %d of each", held.reads,
			len(r.merges), commits)
	}
	served := int64(commits) * padding
	if grew := held.last - held.first; grew > served/4 {
		t.Errorf("the walk held %d bytes more memory at the last of its %d commits than at the first, of GitHub's "+
			"%d bytes of answers: it keeps the answers rather than the fields it reads out of them", grew, commits, served)
	}
}

// commitOfWalk is the i-th commit of the branch the walk of TestTheWalkHoldsNoBodyOfTheAnswersItReads
// reads, oldest first.
func commitOfWalk(i int) string { return fmt.Sprintf("%040x", i) }

// commitRead is the commit whose pull requests a request of GitHub lists, and whether the
// request is such a read at all: GET /repos/<owner>/<name>/commits/<sha>/pulls.
func commitRead(path string) (string, bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) != 6 || parts[0] != "repos" || parts[3] != "commits" || parts[5] != "pulls" {
		return "", false
	}
	return parts[4], true
}

// walkReads is each read of a walk among the requests served: a base branch's commits, the pull
// requests of one of its commits, and the pull request a commit's squash suffix names, whose
// answers are the walk's own and no file of the raw directory holds.
func walkReads(sent []request) []request {
	var reads []request
	for _, one := range sent {
		_, commit := commitRead(one.path)
		if commit || strings.HasSuffix(one.path, "/commits") ||
			strings.HasSuffix(one.path, fmt.Sprintf("/pulls/%d", fixtureWalkPull)) {
			reads = append(reads, one)
		}
	}
	return reads
}
