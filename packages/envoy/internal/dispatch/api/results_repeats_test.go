package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// repeatsCommits is how many results TestAColdReadWritesEachPullRequestOnce records, each at a
// commit of its own, and repeatsPulls how many merged pull requests GitHub names for them, each
// for repeatsCommits/repeatsPulls of the commits.
const (
	repeatsCommits = 12
	repeatsPulls   = 4
)

// mergedUpsertStatements is how many statements UpsertPullRequestHead sends to write a merged pull
// request's row whose attribution a read completed, over the row stored for it: the transaction's
// begin and commit, the row's lock with the three statements that keep, set and restore the
// transaction's statement timeout around it (store.ExecLockWait), the read of its head commit's
// holds (endCommitPullReads), its stored spelling, the issue it credits before the write, the
// attribution's candidates read again under the lock, the upsert, the batch that unparks the owed
// link read, the lifetime's close, the merge's branch answer and the delivery row's issue.
const mergedUpsertStatements = 15

// The statements of a results read the tests below count, each by a part of its text.
const (
	upsertStatement     = "insert into pull_request_heads as stored"
	sweepStatement      = "from commit_pull_reads where not_before <= $1 for update skip locked"
	recordStatement     = "insert into commit_pull_reads ("
	candidatesStatement = "as first_source"
	plannedHeadsRead    = "head_sha = any($2::text[]) and state in ('open', 'merged')"
	walkHeadsRead       = "head_sha = $2 and state in ('open', 'merged')"
	historyKeysRead     = "left join history_keys k"
	branchCommitRead    = "from branch_commits"
)

// repeatsRig is a Dispatch holding readThroughStandIn's App key, on a database whose statements
// sent counts for a request marked countedRead, and whose results clock stands still.
type repeatsRig struct {
	handler  http.Handler
	served   *server
	database *store.Store
	sent     *sentStatements
	fake     *commitPullsFake
	clock    *clocktest.Fake
}

func newRepeatsRig(t *testing.T) *repeatsRig {
	t.Helper()
	standIn := newReadThroughStandIn(t, parityRepo)
	database := storetest.Open(t)
	sent := &sentStatements{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: standIn.pem},
		githubAPIBase: standIn.upstream,
		store:         database,
		tracer:        sent,
		// The caller is resolved on the untraced pool, so the counts are the read's own.
		identity: headerIdentity(database),
	})
	return &repeatsRig{handler: handler, served: served, database: database, sent: sent, fake: standIn.fake, clock: standingResultsClock(served)}
}

// repeatsPullHead is merged pull request number's head, which no result is recorded at.
func repeatsPullHead(number int) string { return fmt.Sprintf("%040x", 0x900+number) }

// repeatsMergedAt is when each merged pull request of the rig merged, and GitHub's updated_at of it.
var repeatsMergedAt = time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)

// storeMergedPull stores merged pull request number of parityRepo as a complete write credits it
// to issue by its branch, with the facts GitHub's answer of mergedPullAnswer names.
func (r *repeatsRig) storeMergedPull(t *testing.T, issue string, number int) {
	t.Helper()
	merged, checked, commit := repeatsMergedAt, repeatsMergedAt, fmt.Sprintf("%040x", 0xa00+number)
	if err := delivery.UpsertPullRequestHead(t.Context(), r.database.Pool, nil, delivery.PullRequestHead{
		Repo: parityRepo, Number: number, HeadSHA: repeatsPullHead(number), HeadRef: "legion/" + strings.ToLower(issue),
		BaseRef: "main", State: "merged", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
		Title: fmt.Sprintf("Part %d of the work", number), URL: fmt.Sprintf("https://github.com/%s/pull/%d", parityRepo, number),
		EventAt: &merged, CheckedAt: &checked, MergeCommitSHA: commit, MergedAt: &merged,
	}); err != nil {
		t.Fatalf("store merged pull request %d: %v", number, err)
	}
}

// mergedPullAnswer is GitHub's answer for a commit behind merged pull request number of repo,
// whose branch names issue: the pull request storeMergedPull stores, at its head.
func mergedPullAnswer(repo string, number int, issue string) string {
	at := repeatsMergedAt.Format(time.RFC3339)
	return fmt.Sprintf(`[{"number":%d,"title":"Part %d of the work","body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"closed","merged":true,"merged_at":%q,"merge_commit_sha":%q,"updated_at":%q,
		"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"full_name":%q}}}]`,
		number, number, repo, number, at, fmt.Sprintf("%040x", 0xa00+number), at,
		"legion/"+strings.ToLower(issue), repeatsPullHead(number), repo, fmt.Sprintf("%040x", 0xb00+number), repo)
}

// countedResults reads issue's results through handler as alice, on a request sentStatements
// counts (countedRead).
func countedResults(t *testing.T, handler http.Handler, issue string) issueResults {
	t.Helper()
	response := countedGet(t, handler, "/api/v1/issues/"+issue+"/results")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return decodeBody[issueResults](t, response)
}

// countSent is how many of statements hold part.
func countSent(statements []string, part string) int {
	count := 0
	for _, statement := range statements {
		if strings.Contains(statement, part) {
			count++
		}
	}
	return count
}

// TestAColdReadWritesEachPullRequestOnce: twelve before_merge results sit at twelve earlier heads of
// four merged pull requests credited to the issue and stored complete, and GitHub names each
// commit's pull request. A cold read writes each pull request once (one upsert transaction each)
// however many commits name it, sweeps the expired records once, reads each pull request's
// candidates once, reads the stored heads of the twelve commits in one planning statement and
// once more each in the walk, reads each pull request's stored row its history stands in from
// once (delivery.ReadScope), and records each commit, every one with the hour's settle a pull
// request headed elsewhere earns: a row the read skipped counts written. Its answers are the
// read's as they were: each result at another commit, the check compared with the four heads.
// Its fetches run one at a time and land before the walk writes a row, so the count of the reads
// of the stored rows is the memo's: fetches side by side may each read a row none of them holds
// yet, and a fetch after the walk's write of a row reads that row again.
func TestAColdReadWritesEachPullRequestOnce(t *testing.T) {
	t.Parallel()
	rig := newRepeatsRig(t)
	issue := issueInRepository(t, rig.handler, "REPC", parityRepo, "Many commits of few pull requests")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, rig.handler, issue.Key, "k1", repeatsCommits)
	var heads []string
	for index := range repeatsPulls {
		rig.storeMergedPull(t, issue.Key, 21+index)
		heads = append(heads, fmt.Sprintf("pull request %d at %.7s", 21+index, repeatsPullHead(21+index)))
	}
	rig.fake.answers(func(repo, sha string) string {
		return mergedPullAnswer(repo, 21+slices.Index(commits, sha)%repeatsPulls, issue.Key)
	})
	awaitBackgroundWrites(t, rig.served)
	rig.served.resultsCallSlots = 1
	landed := make(chan struct{}, repeatsCommits)
	rig.served.resultsFetched = func(string, string) { landed <- struct{}{} }
	rig.served.resultsPrefetched = func() {
		for range repeatsCommits {
			select {
			case <-landed:
			case <-t.Context().Done():
				return
			}
		}
	}
	rig.sent.take()

	read := countedResults(t, rig.handler, issue.Key)
	statements := rig.sent.take()

	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
	if got := parityBases(checkOf(t, read, "k1")); !slices.Equal(slices.Sorted(slices.Values(got)), heads) {
		t.Errorf("k1 compared with %v, want the four pull requests' heads %v", got, heads)
	}
	upserts := countSent(statements, upsertStatement)
	counts := map[string]struct{ got, want int }{
		"upsert transactions":                 {upserts, repeatsPulls},
		"sweeps":                              {countSent(statements, sweepStatement), 1},
		"read-side candidates statements":     {countSent(statements, candidatesStatement) - upserts, repeatsPulls},
		"planning stored-heads statements":    {countSent(statements, plannedHeadsRead), 1},
		"walk stored-heads reads":             {countSent(statements, walkHeadsRead), repeatsCommits},
		"records of answered reads":           {countSent(statements, recordStatement), repeatsCommits},
		"reads of the stored rows' histories": {countSent(statements, historyKeysRead), repeatsPulls},
	}
	for kind, count := range counts {
		if count.got != count.want {
			t.Errorf("the cold read sent %d %s, want %d", count.got, kind, count.want)
		}
	}
	// readItself is the statements of the read that no read-through sends: the sight gate's read of
	// the caller's project access (holdToSight), the issue, its Verification document, that
	// document's version and checks, the results and their retractions, the records read before any
	// base, and four reads of the issue's repository and heads, which the read makes again after
	// planning and after the read-through clear its memos.
	// githubCalls is the read's calls of GitHub, the repository's own and each commit's pull
	// requests, before each of which the client reads the rate limit GitHub last gave it.
	// eventsRead is the one read of whether GitHub's pull_request deliveries arrive
	// (holdsUntilHeadMoves), which the first answer naming a pull request headed elsewhere makes.
	const readItself, githubCalls, eventsRead = 12, 1 + repeatsCommits, 1
	want := readItself + githubCalls + repeatsPulls*mergedUpsertStatements + 1 + repeatsPulls + 1 +
		repeatsCommits + repeatsCommits + repeatsPulls + eventsRead
	if len(statements) != want {
		t.Errorf("the cold read sent %d statements, want %d: %d of the read itself, %d reads of the rate limit, "+
			"%d upsert transactions of %d statements, 1 sweep, %d candidates statements, 1 planning read, %d walk reads, "+
			"%d records, %d reads of the stored histories and %d read of whether pull_request deliveries arrive:\n\t%s",
			len(statements), want, readItself, githubCalls, repeatsPulls, mergedUpsertStatements, repeatsPulls,
			repeatsCommits, repeatsCommits, repeatsPulls, eventsRead, strings.Join(statementHeads(statements), "\n\t"))
	}
	settled := rig.clock.Now().Add(delivery.CommitPullSettledFor)
	rows, err := rig.database.Pool.Query(t.Context(), `select sha, not_before from commit_pull_reads where repo = $1`, parityRepo)
	if err != nil {
		t.Fatal(err)
	}
	recorded := map[string]time.Time{}
	for rows.Next() {
		var sha string
		var notBefore time.Time
		if err := rows.Scan(&sha, &notBefore); err != nil {
			t.Fatal(err)
		}
		recorded[sha] = notBefore
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, sha := range commits {
		if notBefore, held := recorded[sha]; !held || !notBefore.Equal(settled) {
			t.Errorf("%s is recorded until %v (recorded %t), want the settle of a pull request headed elsewhere, %v", sha, notBefore, held, settled)
		}
	}
}

// statementHeads is each statement's text on one line, cut to its first 120 bytes, for a failure
// message.
func statementHeads(statements []string) []string {
	lines := make([]string, len(statements))
	for index, statement := range statements {
		text := strings.Join(strings.Fields(statement), " ")
		if len(text) > 120 {
			text = text[:120]
		}
		lines[index] = text
	}
	return lines
}

// TestARowUnattributedAfterPlanningStillReadsNotKnown: the planning read finds no row at the
// result's commit, so it fetches the commit's pull requests, and a row unattributed for the issue
// lands at that commit before the walk reads the stored heads there (a webhook, the reconcile,
// another process). The walk reads them itself, finds the row, and the check reads not known for
// read_failed, as the row may be the issue's pull request.
func TestARowUnattributedAfterPlanningStillReadsNotKnown(t *testing.T) {
	t.Parallel()
	rig := newRepeatsRig(t)
	issue := issueInRepository(t, rig.handler, "REPU", parityRepo, "A row lands after planning")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
	commits, ids := latencyResults(t, rig.handler, issue.Key, "k1", 1)
	rig.storeMergedPull(t, issue.Key, 21)
	rig.fake.answers(func(repo, _ string) string { return mergedPullAnswer(repo, 21, issue.Key) })
	awaitBackgroundWrites(t, rig.served)
	var land sync.Once
	rig.served.storedHeadsReadContext = func(ctx context.Context, repo, sha string) context.Context {
		if sha != commits[0] {
			return ctx
		}
		land.Do(func() {
			if _, err := rig.database.Pool.Exec(context.WithoutCancel(ctx), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
					attribution_rule, attribution_complete)
				values ($1, 31, $2, 'someone/else', 'main', 'open', now(), null, $3, false)
			`, repo, sha, delivery.AttributionRuleVersion); err != nil {
				t.Errorf("land an unattributed row at %s: %v", sha, err)
			}
		})
		return ctx
	}

	asked := rig.fake.asks(parityRepo)
	read := readResults(t, rig.handler, issue.Key)
	stands := standsAt(t, read, "k1", ids[0], "a result at a commit an unattributed row landed at after planning", model.CommitUnknown, false)
	if stands.Reason != model.ReasonReadFailed {
		t.Errorf("the result reads unknown for %q, want %q", stands.Reason, model.ReasonReadFailed)
	}
	if asked := rig.fake.asks(parityRepo) - asked; asked != 1 {
		t.Errorf("the read asked GitHub for the commit's pull requests %d times, want once: the planning read found no row there", asked)
	}
}

// TestABranchAnswerIsReadOncePerKey: a default_branch check of an issue with no merge compares
// with one basis, the default branch, whose answers for its results' commits the read fetches
// ahead of its walk. The read reads each commit's branch_commits row once, the fetch's read
// standing for the walk's. A read that writes a row in between reads it again: the read's own
// memo of the rows (delivery.ReadScope, which the read's context carries) drops a row it writes,
// whether a compare's answer or a merge's yes, and a read of it after the write is a statement of
// its own.
func TestABranchAnswerIsReadOncePerKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sent := &sentStatements{}
	options := resultsGitHubOptions(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.store, options.tracer, options.identity = database, sent, headerIdentity(database)
	handler, _, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "REPB", parityRepo, "A trunk check")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityDefaultBranchCheck)
	const commits = 3
	_, ids := latencyResults(t, handler, issue.Key, "d1", commits)
	awaitBackgroundWrites(t, served)
	sent.take()

	read := countedResults(t, handler, issue.Key)
	statements := sent.take()

	assertLatencyResults(t, read, "d1", ids, model.CommitOtherCommit)
	if reads := countSent(statements, branchCommitRead); reads != commits {
		t.Errorf("the read read branch_commits %d times for %d commits of one branch, want once each", reads, commits)
	}

	pool, github, now := served.deps.Store.Pool, served.deps.GitHub, served.resultsNow()
	if branch, readable, err := served.branches.DefaultBranchOf(t.Context(), github, parityRepo, now); readable != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("the default branch of %s = %q, %v, %v, want main, readable", parityRepo, branch, readable, err)
	}
	for index, row := range []struct {
		name string
		// between is what the read does between its prefetch of the commit and the walk's
		// application of that prefetch, and after, what it does once that application is done.
		between, after func(ctx context.Context, commit string)
		want           delivery.BranchAnswer
	}{
		{"the walk writes the compare's answer, and reads the row again after it",
			func(context.Context, string) {},
			func(ctx context.Context, commit string) {
				if answer, err := served.branches.ApplyCommitOnBranch(ctx, pool, github, delivery.HeadAnswers{}, nil, parityRepo, "main", commit, now, nil); answer != delivery.BranchDoesNotCarry {
					t.Errorf("the second branch answer of %.7s = %v, %v, want the no the first wrote", commit, answer, err)
				}
			},
			delivery.BranchDoesNotCarry},
		{"a merge's write seeds the commit's yes between the prefetch and the walk",
			func(ctx context.Context, commit string) {
				if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
					Repo: parityRepo, Number: 81, HeadSHA: fmt.Sprintf("%040x", 0x300), HeadRef: "legion/landed", BaseRef: "main",
					State: "merged", AttributionSource: "none", URL: "https://github.com/" + parityRepo + "/pull/81", MergeCommitSHA: commit,
				}); err != nil {
					t.Fatalf("record the merge that lands %.7s on main: %v", commit, err)
				}
			},
			func(context.Context, string) {},
			delivery.BranchCarries},
	} {
		ctx := delivery.WithReadScope(context.WithValue(t.Context(), countedRead{}, true), &delivery.ReadScope{})
		commit := fmt.Sprintf("%040x", 0x200+index)
		fetched := served.branches.PrefetchDefaultBranchCommit(ctx, pool, github, delivery.HeadAnswers{}, nil, parityRepo, "main", commit, now)
		if fetched == nil {
			t.Fatalf("%s: the prefetch of a commit no row answers compared nothing", row.name)
		}
		row.between(ctx, commit)
		if answer, err := served.branches.ApplyCommitOnBranch(ctx, pool, github, delivery.HeadAnswers{}, nil, parityRepo, "main", commit, now, fetched); answer != row.want {
			t.Errorf("%s: the branch answer of %.7s = %v, %v, want %v", row.name, commit, answer, err, row.want)
		}
		row.after(ctx, commit)
		if reads := countSent(sent.take(), branchCommitRead); reads != 2 {
			t.Errorf("%s: the read read branch_commits %d times, want twice: at the prefetch, and once after the write", row.name, reads)
		}
	}
}
