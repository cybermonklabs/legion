package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// Each stand-in waits for all three distinct commits before answering any. A serial fetch
// cannot finish this row; duplicates would also change the exact counts. Both credentials run
// against fresh equivalent stacks, with parityPair checking whole bodies and all read-only state.
func TestParallelResultsFetchesKeepReadOnlyParity(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%t", branch), func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, fixtureAppPEM(t))
			verification, check := siblingChecks, "k1"
			if branch {
				verification, check = parityDefaultBranchCheck, "d1"
			}
			issue := pair.issue(t, "PFP", verification)
			for _, sha := range []string{behindHeadCommit, strayCommit, integrationCommit} {
				pair.record(t, issue, check, sha)
				// The same commit on a sibling check still gets just one discovery fetch.
				if !branch {
					pair.record(t, issue, "k3", sha)
				}
			}
			pair.each(func(stack *parityStack) {
				var mu sync.Mutex
				seen := map[string]int{}
				together := make(chan struct{})
				arrive := func(sha string) {
					mu.Lock()
					seen[sha]++
					if len(seen) == 3 && seen[sha] == 1 {
						close(together)
					}
					mu.Unlock()
					select {
					case <-together:
					case <-t.Context().Done():
					}
				}
				if branch {
					stack.github.answersCompare(func(_, sha string) (int, string) { arrive(sha); return http.StatusOK, "diverged" })
				} else {
					stack.github.answersPulls(func(sha string) string { arrive(sha); return parityOpenPull(61, headCommit, issue) })
				}
			})
			read := pair.read(t, issue, "three independent historical fetches")
			if branch {
				read.calls(t, parityCompare, 3)
			} else {
				read.calls(t, parityPulls, 3)
			}
			for _, result := range checkOf(t, read.writer, check).Results {
				standsAt(t, read.writer, check, result.ID, "the historical result", model.CommitOtherCommit, false)
			}
		})
	}
}

// Fetches complete in the reverse of the document's order. Only the document's first answer
// may claim and store the newly discovered head; the other fetch is discarded, not applied.
func TestSpeculativeCommitAnswersAreAppliedInDocumentOrder(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, fixtureAppPEM(t))
	issue := pair.issue(t, "ORD", siblingChecks)
	pair.record(t, issue, "k1", behindHeadCommit)
	pair.record(t, issue, "k3", headCommit)
	pair.each(func(stack *parityStack) {
		later := make(chan struct{})
		doneLater := sync.OnceFunc(func() { close(later) })
		stack.github.answersPulls(func(sha string) string {
			if sha == behindHeadCommit {
				select {
				case <-later:
				case <-t.Context().Done():
				}
				return parityOpenPull(61, headCommit, issue)
			}
			doneLater()
			return parityOpenPull(62, newHeadCommit, issue)
		})
	})
	read := pair.read(t, issue, "reverse-completing fetches")
	read.calls(t, parityPulls, 2)
	standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], fmt.Sprintf("pull request 61 at %.7s", headCommit))
	rows := parityRows(t, pair.writer.rig.database)
	if len(rows) != 1 || !rows[fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, headCommit, issue)] {
		t.Errorf("ordered applications left %v, want only pull request 61", rows)
	}
}

// pipelineHoldBound is how long a stand-in in the tests below holds an answer for an event of the
// read that should come first. On a correct read the event ends each hold; a read in the wrong
// order meets the bound, and the row fails naming the order, well inside the GitHub client's own
// timeout.
const pipelineHoldBound = 5 * time.Second

// commitPullRecorded is whether a commit_pull_reads row records sha of parityRepo as answered for
// every process.
func commitPullRecorded(t *testing.T, database *store.Store, sha string) bool {
	t.Helper()
	var recorded bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from commit_pull_reads where lower(repo) = lower($1) and sha = $2)`, parityRepo, sha).Scan(&recorded); err != nil {
		t.Errorf("read whether %s is recorded as answered: %v", sha, err)
	}
	return recorded
}

// TestTheWalkAppliesAnAnswerBeforeTheLastFetchLands: GitHub holds its answer about the last commit
// the read planned until the walk reaches that commit (server.resultsReadingThrough). By then the
// walk has applied the first commit's answer and recorded it for every process: the read applies
// each answer as its fetch lands, not once the last has landed. The last commit is asked once, by
// its fetch, and the read answers as an undelayed read of the same results answers.
func TestTheWalkAppliesAnAnswerBeforeTheLastFetchLands(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, parityRepo)
	standingResultsClock(served)
	issue := issueInRepository(t, handler, "PIPE", parityRepo, "Each answer applied as it lands").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, handler, issue, "k1", 3)
	awaitBackgroundWrites(t, served)
	answer := func(repo, _ string) string { return openPullAt(97, issue)(repo, newHeadCommit) }
	fake.answers(answer)
	undelayed := readResults(t, handler, issue)
	forgetCommitPullReads(t, served)

	// Results are planned and walked newest first.
	first, last := commits[len(commits)-1], commits[0]
	reached := make(chan struct{})
	var reaching sync.Once
	var firstRecorded atomic.Bool
	served.resultsReadingThrough = func(_ context.Context, _, sha string) {
		if sha == last {
			reaching.Do(func() {
				firstRecorded.Store(commitPullRecorded(t, database, first))
				close(reached)
			})
		}
	}
	calls := &latencyCalls{counts: map[string]int{}}
	var heldToTheBound atomic.Bool
	fake.answers(func(repo, sha string) string {
		calls.begin(sha)()
		if sha == last {
			if _, came := testwait.Within(reached, pipelineHoldBound); !came {
				heldToTheBound.Store(true)
			}
		}
		return answer(repo, sha)
	})
	read := readResults(t, handler, issue)

	if heldToTheBound.Load() {
		t.Errorf("GitHub held its answer about %s, the last commit the read planned, for %s and the walk did not reach that commit: "+
			"the walk applied nothing before the last fetch landed", last, pipelineHoldBound)
	}
	if !firstRecorded.Load() {
		t.Errorf("the walk reached %s, the last commit planned, before it recorded %s, the first, as answered: it did not apply the first answer as it landed",
			last, first)
	}
	calls.exact(t, commits)
	if !reflect.DeepEqual(read, undelayed) {
		t.Errorf("the read whose last fetch landed after the walk began answered\n%+v\nwant the undelayed read's answer\n%+v", read, undelayed)
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
}

// TestAPipelinedReadAsksEachCommitOnceAndKeepsItsSlots: the read plans forty commits, more than its
// call slots, and walks two more that it asks GitHub about alone: one that another read's claim
// held at planning and gave up before the walk, and one a stored head named at planning and moved
// off before the walk. GitHub holds its answers to the first fetches until the walk, at its first
// commit, holds a connection on the request's mark (poolguard.Hold); the walk keeps it until a
// fetch that started after it has asked GitHub for its commit, or the hold's bound passes. The
// fetches run on a mark of their own, so that fetch is not refused. Each commit is asked once, the
// walk asks only the two alone (each fetch that lands calls server.resultsFetched), and no more of
// the read's calls are in flight at once than its slots.
func TestAPipelinedReadAsksEachCommitOnceAndKeepsItsSlots(t *testing.T) {
	// Not parallel: its read's fetches, 32 at once, each take a connection of the server's shared
	// pool (store's shared pool) for their statements and the rate-limit ledger's read before each
	// call, which held 36 connections in the pod, more than one slot of the test connection budget
	// (testdb.SlotConnections). A serial test holds every test slot its binary took.
	handler, database, served, fake := readThroughGitHub(t, parityRepo)
	clock := standingResultsClock(served)
	issue := issueInRepository(t, handler, "PIPS", parityRepo, "More commits than slots").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	const planned = 40
	commits, ids := latencyResults(t, handler, issue, "k1", planned+2)
	// Results are walked newest first, so the two the walk asks alone are its last.
	refusedAtPlanning, moved := commits[0], commits[1]
	writeHead(t, database, parityRepo, 77, moved, "open", "")
	awaitBackgroundWrites(t, served)
	claimed := clock.Now()
	if !served.commitPulls.Claim(parityRepo, refusedAtPlanning, claimed) {
		t.Fatalf("the test's own claim on %s was refused", refusedAtPlanning)
	}
	served.resultsPrefetched = func() {
		served.commitPulls.Release(parityRepo, refusedAtPlanning, claimed)
		if _, err := database.Pool.Exec(context.Background(),
			`update pull_request_heads set head_sha = $2 where repo = $1 and number = 77`, parityRepo, newHeadCommit); err != nil {
			t.Errorf("move pull request 77's head off %s: %v", moved, err)
		}
	}

	holdTaken, insideStarted, insideAsked := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var inside atomic.Pointer[string]
	var starting, asking, holding sync.Once
	served.resultsFetchRefused = func(_, sha string) bool {
		select {
		case <-holdTaken:
			starting.Do(func() { inside.Store(&sha); close(insideStarted) })
		default:
		}
		return false
	}
	var fetched atomic.Int32
	served.resultsFetched = func(string, string) { fetched.Add(1) }
	served.resultsReadingThrough = func(ctx context.Context, _, _ string) {
		holding.Do(func() {
			if !poolguard.Tracked(ctx) {
				t.Error("the walk's context carries no connection mark, so a connection held on it refuses nothing")
			}
			release := poolguard.Hold(ctx)
			close(holdTaken)
			testwait.Within(insideAsked, pipelineHoldBound)
			release()
		})
	}
	calls := &latencyCalls{counts: map[string]int{}}
	fake.answers(func(_, sha string) string {
		defer calls.begin(sha)()
		testwait.Within(holdTaken, pipelineHoldBound)
		if started := inside.Load(); started != nil && *started == sha {
			asking.Do(func() { close(insideAsked) })
		}
		return `[]`
	})
	read := readResults(t, handler, issue)

	select {
	case <-insideStarted:
	default:
		t.Error("no fetch started while the walk held a connection on the request's mark")
	}
	calls.exact(t, commits)
	asked := 0
	calls.mu.Lock()
	for _, count := range calls.counts {
		asked += count
	}
	calls.mu.Unlock()
	if alone := asked - int(fetched.Load()); alone != 2 {
		t.Errorf("the walk asked GitHub about %d commits alone, want 2, the one claimed at planning and the one whose head moved: "+
			"it asked a commit whose fetch was refused", alone)
	}
	if peak, slots := calls.maximum(), served.callSlots(); peak > slots {
		t.Errorf("%d of the read's calls were in flight at once, want at most its %d slots", peak, slots)
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
}

// TestASkippedFetchIsAskedOnceByTheWalk: a fetch refused at its start (server.resultsFetchRefused,
// as the pool guard refuses a caller that already holds a connection) leaves its commit to the
// walk, which asks GitHub about it once and does not wait on that fetch: GitHub holds its answers
// to the other fetches until the walk's own ask of the refused commit, the first commit it
// reaches, has come, or the hold's bound passes.
func TestASkippedFetchIsAskedOnceByTheWalk(t *testing.T) {
	t.Parallel()
	handler, _, served, fake := readThroughGitHub(t, parityRepo)
	standingResultsClock(served)
	issue := issueInRepository(t, handler, "PIPR", parityRepo, "A fetch refused at its start").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, handler, issue, "k1", 3)
	awaitBackgroundWrites(t, served)
	answer := func(repo, _ string) string { return openPullAt(97, issue)(repo, newHeadCommit) }
	fake.answers(answer)
	undelayed := readResults(t, handler, issue)
	forgetCommitPullReads(t, served)

	// Results are planned and walked newest first: the walk reaches the refused commit first.
	refused := commits[len(commits)-1]
	served.resultsFetchRefused = func(_, sha string) bool { return sha == refused }
	var mu sync.Mutex
	fetched := map[string]int{}
	served.resultsFetched = func(_, sha string) {
		mu.Lock()
		fetched[sha]++
		mu.Unlock()
	}
	walkAsked := make(chan struct{})
	var asking sync.Once
	var heldToTheBound atomic.Bool
	calls := &latencyCalls{counts: map[string]int{}}
	fake.answers(func(repo, sha string) string {
		calls.begin(sha)()
		if sha == refused {
			asking.Do(func() { close(walkAsked) })
		} else if _, came := testwait.Within(walkAsked, pipelineHoldBound); !came {
			heldToTheBound.Store(true)
		}
		return answer(repo, sha)
	})
	read := readResults(t, handler, issue)

	if heldToTheBound.Load() {
		t.Errorf("GitHub held its answers to the other fetches for %s and the walk did not ask about %s: it waited on the fetch refused at its start",
			pipelineHoldBound, refused)
	}
	calls.exact(t, commits)
	mu.Lock()
	for _, sha := range commits {
		want := 1
		if sha == refused {
			want = 0
		}
		if fetched[sha] != want {
			t.Errorf("%d fetches of %s landed, want %d", fetched[sha], sha, want)
		}
	}
	mu.Unlock()
	if !reflect.DeepEqual(read, undelayed) {
		t.Errorf("the read with a refused fetch answered\n%+v\nwant the undelayed read's answer\n%+v", read, undelayed)
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
}

func TestReadOnlyBranchApplicationStoresNoAnswer(t *testing.T) {
	t.Parallel()
	_, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	now := served.resultsNow()
	if branch, read, _ := served.branches.DefaultBranchOf(t.Context(), served.deps.GitHub, parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	var carry delivery.BranchCarry
	fetched := served.branches.PrefetchDefaultBranchCommit(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", headCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	answer, _ := served.branches.ApplyCommitOnBranch(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, &carry, parityRepo, "main", headCommit, now, fetched)
	if answer != delivery.BranchDoesNotCarry {
		t.Fatalf("read-only branch answer = %v, want no", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("a read-only branch application stored %v", got)
	}
}

func TestCancelledBranchApplicationDiscardsACompletedFetch(t *testing.T) {
	t.Parallel()
	_, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	now := served.resultsNow()
	if branch, read, _ := served.branches.DefaultBranchOf(t.Context(), served.deps.GitHub, parityRepo, now); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("resolved branch = %q, read = %v", branch, read)
	}
	fetched := served.branches.PrefetchDefaultBranchCommit(t.Context(), database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", headCommit, now)
	if fetched == nil {
		t.Fatal("the cold default-branch comparison was not fetched")
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Fatalf("the pure fetch stored %v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answer, _ := served.branches.ApplyCommitOnBranch(ctx, database.Pool, served.deps.GitHub,
		delivery.HeadAnswers{}, nil, parityRepo, "main", headCommit, now, fetched)
	if answer != delivery.BranchUnknown {
		t.Errorf("cancelled branch application = %v, want unknown", answer)
	}
	if got := parityRows(t, database); len(got) != 0 {
		t.Errorf("the cancelled application stored %v", got)
	}
}

func TestResultsBranchReadDoesNotFallThroughToGitHub(t *testing.T) {
	t.Parallel()
	var compares atomic.Int32
	_, _, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) {
			compares.Add(1)
			return http.StatusOK, "behind"
		}, nil)
	log := slog.New(slog.DiscardHandler)

	ctx := githubrate.WithCaller(t.Context(), "results")
	reader := newComparisonReader(ctx, served, noCommitNamed, log)
	if got := reader.onBranch(ctx, parityRepo, "main", headCommit); got != delivery.BranchUnknown || compares.Load() != 0 {
		t.Fatalf("results read with no stored branch proof = %v, compares = %d; want unknown and zero", got, compares.Load())
	}

	// Exercise the real shared fallback after the results read. This comparison
	// must reach the same fake, so a zero on the results path cannot be caused
	// by a fake that does not answer the route in question.
	other := newComparisonReader(t.Context(), served, noCommitNamed, log)
	if got := other.onBranch(t.Context(), parityRepo, "main", headCommit); got != delivery.BranchCarries || compares.Load() != 1 {
		t.Fatalf("live comparison control = %v, compares = %d; want carries and one", got, compares.Load())
	}
}
