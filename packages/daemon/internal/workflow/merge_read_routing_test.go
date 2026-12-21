package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPullRequestReadsUseTheBeforeWriteSnapshot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)
	var reads []PullRequestKey
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Repositories: testRepositories,
		ReadMergeState: func(pr PullRequestKey) { reads = append(reads, pr) }}, nil, testCore)
	apply := applyFacts(t, pool, engine)
	change := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", HeadSHA: "moved-head",
		UpdatedAt: time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC),
		Commits:   &intake.HeadCommits{From: "head-209", To: "moved-head"}}
	mustSpend(t, "first observation", apply("first", change))
	if want := []PullRequestKey{{Repo: change.Repo, Number: change.Number}}; !slices.Equal(reads, want) {
		t.Fatalf("synchronize recorded a new head but asked for %v, want %v", reads, want)
	}
	if got := storedPullRequest(t, pool, change.Repo, change.Number); got == nil || got.HeadSHA != change.HeadSHA {
		t.Fatalf("recorded pull request after synchronize = %+v, want head %q", got, change.HeadSHA)
	}
	reads = nil
	mustSpend(t, "second observation", apply("redelivery", change))
	if len(reads) != 0 {
		t.Fatalf("same-head synchronize asked for %v, want no read", reads)
	}
}

func TestSameHeadSynchronizeReadsWhenAnApprovedPullRequestBecomesReady(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateDraft)
	const issue = "LEGION-208"
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	pr := recordedPR(t, pool, issue)
	mustSpend(t, "marking the pull request draft", apply("draft", intake.PullRequestDraft{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Draft: true, UpdatedAt: engine.Now(),
	}))
	pr = recordedPR(t, pool, issue)
	if pr.Linked || !pr.Draft || pr.MergeState != record.MergeStateDraft {
		t.Fatalf("seeded pull request = %+v, want own draft with a draft merge-state answer", pr)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: issue, Role: claim.RoleReviewer, Claim: reviewClaim,
		Decision: &record.ReviewDecision{State: "approved", Head: pr.HeadSHA}})

	var reads []PullRequestKey
	engine.cfg.ReadMergeState = func(key PullRequestKey) { reads = append(reads, key) }
	ready := intake.PullRequestSynchronized{Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, HeadSHA: pr.HeadSHA,
		Draft: new(false), UpdatedAt: pr.DraftAt.Add(time.Minute)}
	mustSpend(t, "same head becoming ready", apply("ready", ready))
	if got := recordedPR(t, pool, issue); got.Draft || got.MergeState != record.MergeStateUnread || got.HeadSHA != pr.HeadSHA {
		t.Errorf("after becoming ready: draft %t, merge state %q, head %q; want ready, unread, head %q",
			got.Draft, got.MergeState, got.HeadSHA, pr.HeadSHA)
	}
	if got := reviewerRow(t, pool).Decision; got == nil || got.State != "approved" || got.Head != pr.HeadSHA {
		t.Errorf("after becoming ready: decision %+v, want approval of unchanged head %q", got, pr.HeadSHA)
	}
	if want := []PullRequestKey{{Repo: pr.Repo, Number: pr.Number}}; !slices.Equal(reads, want) {
		t.Errorf("same-head synchronize that marked the pull request ready asked for %v, want %v", reads, want)
	}

	reads = nil
	mustSpend(t, "redelivery of ready synchronize", apply("ready-redelivery", ready))
	if len(reads) != 0 {
		t.Errorf("redelivered synchronize asked for %v, want none", reads)
	}

	reads = nil
	// A new event key bypasses event deduplication but still leaves the draft flag unchanged.
	ready.UpdatedAt = ready.UpdatedAt.Add(time.Minute)
	mustSpend(t, "new observation of the same ready head", apply("still-ready", ready))
	if got := recordedPR(t, pool, issue); !got.DraftAt.Equal(ready.UpdatedAt) {
		t.Errorf("the new draft observation clock = %s, want %s", got.DraftAt, ready.UpdatedAt)
	}
	if len(reads) != 0 {
		t.Errorf("unchanged synchronize at a new clock asked for %v, want none", reads)
	}
}

func TestOnlyTheHoldingIssueDecidesALinkedPullRequestRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)
	const holder, alias, repo = "LEGION-209", "LEGION-208", "sjawhar/legion"
	link := intake.PullRequestLink{Repo: repo, Number: 50}
	var reads []PullRequestKey
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Repositories: testRepositories,
		ReadMergeState: func(pr PullRequestKey) { reads = append(reads, pr) }}, nil, testCore)
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "another issue's link", apply("other-link", linksOf(alias, 2, "needs_review", link)))
	// Both Dispatch facts name the pull request, but only one issue can hold its row.
	mustSpend(t, "the holder's link", apply("holder-link", linksOf(holder, 2, "testing", link)))
	mustSpend(t, "the holder's link read", apply("holder-link-read", linkRead(holder, repo, link.Number, record.PullRequestOpen, "fix/extra")))
	if pr := storedPullRequest(t, pool, repo, link.Number); pr == nil || !pr.Linked || pr.Issue != holder {
		t.Fatalf("pull request #50 = %+v, want a linked row held by %s", pr, holder)
	}
	for _, number := range []int{link.Number, 43} {
		reads = nil
		mustSpend(t, "CI at another head", apply(prName(repo, number), intake.PullRequestChecks{Repo: repo, Number: number,
			HeadSHA: "unrecorded-head", Snapshot: "settled", Generation: 1}))
		if want := []PullRequestKey{{Repo: repo, Number: number}}; !slices.Equal(reads, want) {
			t.Errorf("checks of #%d read %v, want only %v", number, reads, want)
		}
	}
	var held, other int
	if err := pool.QueryRow(t.Context(), `select count(*) filter (where subject=$1), count(*) filter (where subject=$2)
		from core_events where key like 'pull_request:checks/%:sjawhar/legion#50:%'`, holder, alias).Scan(&held, &other); err != nil {
		t.Fatal(err)
	}
	if held != 1 || other != 0 {
		t.Errorf("linked read events on holder and other issue = %d and %d, want 1 and 0", held, other)
	}
}

func TestARedeliveredBasePushDoesNotAskForAnotherBatch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)
	var batches [][]BaseRead
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Repositories: testRepositories,
		ReadBaseMergeStates: func(_, _ string, owed []BaseRead) { batches = append(batches, owed) }}, nil, testCore)
	apply := applyFacts(t, pool, engine)
	push := intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "earlier", After: "next"}
	mustSpend(t, "first delivery", apply("first", push))
	if len(batches) != 1 {
		t.Fatalf("first base push asked for %v, want one batch", batches)
	}
	want := map[int]bool{42: true, 43: true}
	for _, read := range batches[0] {
		if read.Repo != push.Repo || !want[read.Number] {
			t.Errorf("unexpected batch read %v", read)
		}
		delete(want, read.Number)
	}
	if len(want) != 0 {
		t.Errorf("batch omitted pull requests %v", want)
	}
	mustSpend(t, "redelivery", apply("redelivery", push))
	if len(batches) != 1 {
		t.Errorf("same push asked for %v, want no second batch", batches)
	}
}

func TestReopenOfAnAlreadyOpenHeadKeepsItsMergeEvidence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)
	const key = "LEGION-209"
	row := recordedPR(t, pool, key)
	row.MergeState, row.Mergeability = record.MergeStateBlocked, record.MergeabilityMergeable
	at := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	row.HeadUpdatedAt, row.StateReadAt = at, at
	seedPR(t, pool, row)
	var reads []PullRequestKey
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Repositories: testRepositories,
		ReadMergeState: func(pr PullRequestKey) { reads = append(reads, pr) }}, nil, testCore)
	mustSpend(t, "a newer observation of the open head", applyFacts(t, pool, engine)("reopen", intake.PullRequestOpened{
		Repo: row.Repo, Number: row.Number, Branch: row.Branch, HeadSHA: row.HeadSHA, Reopened: true, UpdatedAt: at.Add(time.Minute)}))
	got := recordedPR(t, pool, key)
	if len(reads) != 0 || got.MergeState != row.MergeState || got.Mergeability != row.Mergeability || !got.StateReadAt.Equal(at) ||
		!got.HeadUpdatedAt.Equal(at.Add(time.Minute)) {
		t.Errorf("reopen read %v and left state %q at %s, clock %s; want no read, state %q at %s, newer clock",
			reads, got.MergeState, got.StateReadAt, got.HeadUpdatedAt, row.MergeState, at)
	}
}

func TestReviewerCompletionReadsOnlyThePullRequestWhoseRoundWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state record.MergeState
		want  []PullRequestKey
	}{
		{record.MergeStateBehind, []PullRequestKey{{Repo: "sjawhar/legion", Number: 42}}},
		{record.MergeStateClean, nil},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, tc.state)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
				Decision: &record.ReviewDecision{State: "approved", Head: headOne}})
			var reads []PullRequestKey
			engine := testEngine(config.DesignGateRootIssues, nil)
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
			mustTake(t, "the reviewer's completion", complete(t, pool, engine, "complete",
				intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
					Commit: headOne, Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1}))
			if !slices.Equal(reads, tc.want) {
				t.Errorf("completion for a %s head read %v, want %v", tc.state, reads, tc.want)
			}
		})
	}
}
