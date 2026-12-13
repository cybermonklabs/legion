package blockers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestBlockerMergeRequiresCompleteDefaultBranchWork(t *testing.T) {
	mergedAt := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	merged := record.BlockerPullRequest{Repo: "acme/widgets", Number: 1, State: record.PullRequestMerged, Base: "main", DefaultBranch: "main", MergedAt: mergedAt}
	open := merged
	open.Number, open.State = 2, record.PullRequestOpen
	closed := open
	closed.State = record.PullRequestClosed
	unread := open
	unread.State = ""
	nondefault := merged
	nondefault.Base = "task/other"
	missingDefault := merged
	missingDefault.DefaultBranch = ""
	missingTime := merged
	missingTime.MergedAt = time.Time{}
	for _, tc := range []struct {
		name string
		on bool
		status string
		known, history bool
		prs []record.BlockerPullRequest
		reopened time.Time
		want bool
	}{
		{name: "off holds", status: "verifying", known: true, history: true, prs: []record.BlockerPullRequest{merged}},
		{name: "on releases before done", on: true, status: "verifying", known: true, history: true, prs: []record.BlockerPullRequest{merged}, want: true},
		{name: "merged beside open holds", on: true, known: true, history: true, prs: []record.BlockerPullRequest{merged, open}},
		{name: "merged beside unread holds", on: true, known: true, history: true, prs: []record.BlockerPullRequest{merged, unread}},
		{name: "closed unmerged does not veto", on: true, known: true, history: true, prs: []record.BlockerPullRequest{merged, closed}, want: true},
		{name: "nondefault merge holds", on: true, known: true, history: true, prs: []record.BlockerPullRequest{nondefault}},
		{name: "no PR holds", on: true, known: true, history: true},
		{name: "old server holds", on: true, history: true, prs: []record.BlockerPullRequest{merged}},
		{name: "unread history holds", on: true, known: true, prs: []record.BlockerPullRequest{merged}},
		{name: "unread default holds", on: true, known: true, history: true, prs: []record.BlockerPullRequest{missingDefault}},
		{name: "unread merge time holds", on: true, known: true, history: true, prs: []record.BlockerPullRequest{missingTime}},
		{name: "pre-reopen merge holds", on: true, known: true, history: true, prs: []record.BlockerPullRequest{merged}, reopened: mergedAt.Add(time.Second)},
		{name: "merge at reopen counts", on: true, known: true, history: true, prs: []record.BlockerPullRequest{merged}, reopened: mergedAt, want: true},
		{name: "done overrides unread", on: true, status: "done", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JudgeMerge(tc.status, record.BlockerMergeFacts{Known: tc.known, HistoryKnown: tc.history, PullRequests: tc.prs, ReopenedAt: tc.reopened}, tc.on)
			if got.Finished != tc.want {
				t.Fatalf("judgement = %+v, want finished %t", got, tc.want)
			}
		})
	}
}

func TestBlockerMergeAcceptanceIsPerDependentAndSurvivesReload(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	Configure(records, true)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	const started, waiting, blocker = "LEGION-1", "LEGION-2", "OTHER-9"
	inTx(t, pool, func(tx pgx.Tx) {
		for _, key := range []string{started, waiting} {
			if err := records.PutIssue(ctx, tx, record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Status: "todo", Phase: phase.Admitted, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil { t.Fatal(err) }
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject, Seq: 1, Status: record.Carry("todo"), Blockers: record.Carry([]string{blocker})}); err != nil { t.Fatal(err) }
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER", Seq: 1, Status: record.Carry("verifying")}); err != nil { t.Fatal(err) }
		facts := record.BlockerMergeFacts{Issue: blocker, Seq: 1, ReadAt: now, Known: true, HistoryKnown: true, PullRequests: []record.BlockerPullRequest{{Repo: "other/repo", Number: 4, State: record.PullRequestMerged, Base: "trunk", DefaultBranch: "trunk", MergedAt: now, UpdatedAt: now}}}
		if _, err := records.PutBlockerMergeFacts(ctx, tx, facts); err != nil { t.Fatal(err) }
		if err := AcceptStarted(ctx, tx, records, record.Issue{Key: started, Generation: 1}); err != nil { t.Fatal(err) }
		facts.ReadAt, facts.Seq, facts.ReopenedAt = now.Add(time.Minute), 3, now.Add(time.Second)
		facts.PullRequests = append(facts.PullRequests, record.BlockerPullRequest{Repo: "other/repo", Number: 5, State: record.PullRequestOpen, Base: "trunk", DefaultBranch: "trunk", UpdatedAt: now.Add(time.Minute)})
		if _, err := records.PutBlockerMergeFacts(ctx, tx, facts); err != nil { t.Fatal(err) }
	})
	reloaded := record.NewStore()
	Configure(reloaded, true)
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := Load(ctx, tx, reloaded, testProject, []string{started, waiting})
		if err != nil { t.Fatal(err) }
		if got := UnfinishedStarted(rows, record.Issue{Key: started, Generation: 1}); len(got) != 0 { t.Errorf("started waits on %v", got) }
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) { t.Errorf("unstarted waits on %v", got) }
		if got := UnfinishedStarted(rows, record.Issue{Key: started, Generation: 2}); !slices.Equal(got, []string{blocker}) { t.Errorf("new generation waits on %v", got) }
	})
}
