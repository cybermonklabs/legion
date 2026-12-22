package record

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// renameFixture records issue key of project on repo, with pull request number on prRepo and
// branch, a production check on repo and a repository note resolved to repo: one row in each table
// whose columns hold a repository name.
func renameFixture(t *testing.T, ctx context.Context, tx pgx.Tx, key, project, repo, prRepo, branch string, number int) {
	t.Helper()
	records := NewStore()
	issue := issueFixture(key)
	issue.Project, issue.Tree, issue.Parent, issue.Repo, issue.GitHubRepo = project, key, nil, repo, repo
	must(t, writeIssue(ctx, tx, records, issue))
	must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: key, Repo: prRepo, Number: number, Branch: branch, HeadSHA: "head",
		State: PullRequestMerged}))
	opened := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	must(t, records.PutProductionCheck(ctx, tx, ProductionCheck{Issue: key, Project: project, Tree: key, Repo: repo, Number: 7,
		OpenedAt: opened, BoundAt: opened.Add(time.Hour)}))
	must(t, records.PutRepoNote(ctx, tx, RepoNote{Issue: key, ResolvedRepo: repo, Note: "kept", PostedAt: opened}))
}

// storedNames is each column of key's rows that holds a repository name, by table and column.
func storedNames(t *testing.T, ctx context.Context, tx pgx.Tx, key string) map[string]string {
	t.Helper()
	names := map[string]string{}
	for _, read := range []struct{ column, sql string }{
		{"issues.repo", "select repo from issues where key = $1"},
		{"issues.github_repo", "select github_repo from issues where key = $1"},
		{"pull_requests.repo", "select repo from pull_requests where issue = $1"},
		{"pull_request_merges.repo", "select repo from pull_request_merges where issue = $1"},
		{"production_checks.repo", "select repo from production_checks where issue = $1"},
		{"repo_notes.resolved_repo", "select resolved_repo from repo_notes where issue = $1"},
		{"cleared_pull_requests.repo", "select repo from cleared_pull_requests where issue = $1"},
	} {
		var name string
		switch err := tx.QueryRow(ctx, read.sql, key).Scan(&name); err {
		case nil:
			names[read.column] = name
		case pgx.ErrNoRows:
		default:
			t.Fatalf("read %s of %s: %v", read.column, key, err)
		}
	}
	return names
}

// renameLeft is how many rows of each table of project's issues still name from, as the rename
// pass counts them once it has run: the rows of the whole project's candidates
// (RenameCandidates with no keys), summed by table, every table named.
func renameLeft(t *testing.T, ctx context.Context, tx pgx.Tx, project, from string) map[RenameTable]int {
	t.Helper()
	candidates, err := RenameCandidates(ctx, tx, project, from, nil)
	must(t, err)
	left := make(map[RenameTable]int, len(RenameTables))
	for _, table := range RenameTables {
		left[table] = 0
	}
	for _, candidate := range candidates {
		for table, rows := range candidate.Rows {
			left[table] += rows
		}
	}
	return left
}

// The writer writes a pair's new name, as its caller hands it, on every stored column of an
// issue that holds the old name in any spelling — the record's repository and GitHub's spelling,
// the pull request, the production check, the repository note, the pull request a new generation
// cleared, the merge snapshot and the repository of the merge a next change follows, which a
// linked pull request's merge can put on the old name for an issue of another repository
// (LEGION-3) — and on nothing else: an issue on another repository and an issue of another
// project on the old name are left as they are.
// The candidates are the issues of the project whose rows name the old name, the note of an issue
// the project never recorded among them, and a write of rows already on the new name writes
// nothing, so the pass that runs it twice writes once. Control: compared exactly in place of
// without case, the spellings SJAWHAR/Legion and Sjawhar/legion are neither read nor written; and
// with the merge a next change follows left out of the pass, LEGION-3 is no candidate and its
// change follows a merge on a name no configured pair names once the pair is gone.
func TestRenameIssueRepositoryWritesTheNewNameOnEveryColumnThatHoldsTheOld(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	inTx(t, st, func(tx pgx.Tx) {
		renameFixture(t, ctx, tx, "LEGION-1", "LEGION", "SJAWHAR/Legion", "Sjawhar/legion", "legion/LEGION-1", 7)
		renameFixture(t, ctx, tx, "LEGION-2", "LEGION", "acme/widgets", "acme/widgets", "legion/LEGION-2", 7)
		renameFixture(t, ctx, tx, "LEGION-3", "LEGION", "acme/widgets", "acme/widgets", "legion/LEGION-3", 9)
		renameFixture(t, ctx, tx, "OTHER-1", "OTHER", from, from, "legion/OTHER-1", 8)
		must(t, NewStore().PutRepoNote(ctx, tx, RepoNote{Issue: "LEGION-9", ResolvedRepo: from, Note: "not admitted", PostedAt: time.Now()}))
		must(t, NewStore().PutRepoNote(ctx, tx, RepoNote{Issue: "OTHER-9", ResolvedRepo: from, Note: "not admitted", PostedAt: time.Now()}))
		for _, cleared := range []struct{ issue, repo string }{{"LEGION-1", "Sjawhar/legion"}, {"LEGION-2", "acme/widgets"}, {"OTHER-1", from}} {
			_, err := tx.Exec(ctx, `insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at) values ($1, 6, $2, now(), now())`,
				cleared.repo, cleared.issue)
			must(t, err)
		}
		// LEGION-1's merge of #7 is its snapshot and the merge its next change follows; LEGION-3's
		// next change follows the merge of a linked pull request on the old name.
		written, err := NewStore().PutMergeSnapshot(ctx, tx, "LEGION-1", Merge{Number: 7, SHA: "merge-7", Repo: "Sjawhar/legion"})
		if err != nil || !written {
			t.Fatalf("record LEGION-1's merge = %t, %v; want it written", written, err)
		}
		for key, follows := range map[string]string{"LEGION-1": "Sjawhar/legion", "LEGION-3": "SJAWHAR/Legion"} {
			_, err := tx.Exec(ctx, `update issues set next_change_follows = 7, next_change_follows_repo = $2 where key = $1`, key, follows)
			must(t, err)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		candidates, err := RenameCandidates(ctx, tx, "LEGION", from, nil)
		must(t, err)
		want := []RenameCandidate{
			{Issue: "LEGION-1", Rows: map[RenameTable]int{RenameTableIssues: 1, RenameTablePullRequests: 1, RenameTableClearedPullRequests: 1,
				RenameTablePullRequestMerges: 1, RenameTableProductionChecks: 1, RenameTableRepoNotes: 1, RenameTableMergeSnapshot: 1},
				Spellings: []string{"SJAWHAR/Legion", "Sjawhar/legion"}},
			{Issue: "LEGION-3", Rows: map[RenameTable]int{RenameTableMergeSnapshot: 1}},
			{Issue: "LEGION-9", Rows: map[RenameTable]int{RenameTableRepoNotes: 1}, Spellings: []string{from}},
		}
		if !reflect.DeepEqual(candidates, want) {
			t.Fatalf("candidates = %+v, want %+v: the project's issues whose rows name %s, in any spelling", candidates, want, from)
		}
		if only, err := RenameCandidates(ctx, tx, "LEGION", from, []string{"LEGION-9", "LEGION-2"}); err != nil || len(only) != 1 || only[0].Issue != "LEGION-9" {
			t.Fatalf("candidates of LEGION-9 and LEGION-2 = %+v, %v; want LEGION-9 alone", only, err)
		}
		left := renameLeft(t, ctx, tx, "LEGION", from)
		if want := map[RenameTable]int{RenameTableIssues: 1, RenameTablePullRequests: 1, RenameTableClearedPullRequests: 1, RenameTableProductionChecks: 1,
			RenameTablePullRequestMerges: 1, RenameTableRepoNotes: 2, RenameTableMergeSnapshot: 2, RenameTablePullRequestLinks: 0, RenameTableOutbox: 0, RenameTableReviewAssignments: 0,
			RenameTableCloseComments: 0}; !reflect.DeepEqual(left, want) {
			t.Fatalf("rows on %s before the write = %v, want %v", from, left, want)
		}
	})

	for _, key := range []string{"LEGION-1", "LEGION-3", "LEGION-9"} {
		inTx(t, st, func(tx pgx.Tx) {
			written, err := RenameIssueRepository(ctx, tx, key, from, to)
			must(t, err)
			if written.Deleted != nil {
				t.Fatalf("the write of %s deleted %+v, want nothing deleted", key, written.Deleted)
			}
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		if got, want := storedNames(t, ctx, tx, "LEGION-1"), map[string]string{"issues.repo": to, "issues.github_repo": to,
			"pull_requests.repo": to, "pull_request_merges.repo": to, "production_checks.repo": to, "repo_notes.resolved_repo": to, "cleared_pull_requests.repo": to}; !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-1's names = %v, want %s on every one", got, to)
		}
		if got := storedNames(t, ctx, tx, "LEGION-9"); got["repo_notes.resolved_repo"] != to {
			t.Fatalf("LEGION-9's note = %v, want it on %s", got, to)
		}
		for key, repo := range map[string]string{"LEGION-2": "acme/widgets", "LEGION-3": "acme/widgets", "OTHER-1": from} {
			for column, name := range storedNames(t, ctx, tx, key) {
				if name != repo {
					t.Fatalf("%s of %s = %s, want it left on %s", column, key, name, repo)
				}
			}
		}
		if got := storedNames(t, ctx, tx, "OTHER-9"); got["repo_notes.resolved_repo"] != from {
			t.Fatalf("OTHER-9's note = %v, want another project's note left on %s", got, from)
		}
		merges := rowsText(t, tx, `select key || ' ' || coalesce(merge_repo, '-') || ' ' || coalesce(next_change_follows_repo, '-') || ' ' ||
			coalesce(next_change_follows::text, '-') from issues where key in ('LEGION-1', 'LEGION-3') order by key`)
		if want := []string{"LEGION-1 " + to + " " + to + " 7", "LEGION-3 - " + to + " 7"}; !reflect.DeepEqual(merges, want) {
			t.Fatalf("the merge snapshots and the merges the next changes follow = %q, want %q: each on %s, the numbers as they were", merges, want, to)
		}
		none := map[RenameTable]int{RenameTableIssues: 0, RenameTablePullRequests: 0, RenameTableClearedPullRequests: 0, RenameTableProductionChecks: 0,
			RenameTablePullRequestMerges: 0, RenameTableRepoNotes: 0, RenameTableMergeSnapshot: 0, RenameTablePullRequestLinks: 0, RenameTableOutbox: 0, RenameTableReviewAssignments: 0,
			RenameTableCloseComments: 0}
		if left := renameLeft(t, ctx, tx, "LEGION", from); !reflect.DeepEqual(left, none) {
			t.Fatalf("rows on %s after the write = %v, want none", from, left)
		}
		again, err := RenameIssueRepository(ctx, tx, "LEGION-1", from, to)
		must(t, err)
		if !reflect.DeepEqual(again.Rows, none) || again.Deleted != nil {
			t.Fatalf("a second write of LEGION-1 = %+v, want nothing written", again)
		}
	})
}

// The rename cannot drop the old name from configuration before renaming the merges it keeps
// after a generation clear. Two records of the same merge combine their known facts and take.
func TestARenameKeepsTheMergedPullRequestAfterItsLiveRowIsGone(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	const from, to, key, branch = "acme/old", "acme/new", "LEGION-208", "legion/LEGION-208"
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(key)
		issue.Repo, issue.GitHubRepo = to, to
		must(t, writeIssue(ctx, tx, records, issue))
		old := PullRequest{Issue: key, Repo: from, Number: 43, Branch: branch, Base: "legion/LEGION-300",
			HeadSHA: "head-43", MergeSHA: "merge-43", State: PullRequestMerged, MergedIntoIssueBase: true}
		must(t, records.PutPullRequest(ctx, tx, old))
		must(t, records.KeepOwnMerge(ctx, tx, key, from, old.Number, 2))
		newName := PullRequest{Issue: key, Repo: "Acme/New", Number: old.Number, Branch: branch, State: PullRequestMerged}
		must(t, records.PutPullRequest(ctx, tx, newName))
		must(t, records.KeepOwnMerge(ctx, tx, key, newName.Repo, old.Number, 1))
		must(t, records.DeletePullRequest(ctx, tx, from, old.Number))
		must(t, records.DeletePullRequest(ctx, tx, to, old.Number))

		candidates, err := RenameCandidates(ctx, tx, issue.Project, from, nil)
		must(t, err)
		if len(candidates) != 1 || candidates[0].Issue != key || candidates[0].Rows[RenameTablePullRequestMerges] != 1 {
			t.Errorf("rename candidates = %+v, want the kept merge of %s", candidates, key)
		}
		wrote, err := RenameIssueRepository(ctx, tx, key, from, to)
		must(t, err)
		if wrote.Rows[RenameTablePullRequestMerges] != 1 {
			t.Errorf("rename writes = %+v, want one kept merge moved", wrote.Rows)
		}
		remaining, err := records.PullRequestMergesFrom(ctx, tx, []string{from}, branch)
		must(t, err)
		if len(remaining) != 0 {
			t.Errorf("the old name still holds %+v after rename", remaining)
		}
		got, err := records.LatestOwnMerge(ctx, tx, key)
		must(t, err)
		if got == nil || got.Repo != to || got.Number != old.Number || got.Base != old.Base ||
			got.SHA != old.MergeSHA || got.Head != old.HeadSHA || !got.MergedIntoIssueBase {
			t.Fatalf("renamed own merge = %+v, want the full record of #%d under %s", got, old.Number, to)
		}
		var generation int
		must(t, tx.QueryRow(ctx, `select taken_in from pull_request_merges where lower(repo) = lower($1) and number = $2`,
			to, old.Number).Scan(&generation))
		if generation != 2 {
			t.Fatalf("the merged take is from generation %d, want 2", generation)
		}
	})
}

// Moving only the live pull request can hit a merge previously read under the destination
// name. The move preserves the single actual take instead of replacing it with that observation.
func TestMovingAPullRequestMergesItsKeptTakeIntoTheNewName(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	const from, to, key, other, branch = "acme/old", "acme/new", "LEGION-208", "LEGION-209", "legion/LEGION-208"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issueFixture(key)))
		must(t, writeIssue(ctx, tx, records, issueFixture(other)))
		old := PullRequest{Issue: key, Repo: from, Number: 43, Branch: branch, Base: "main",
			HeadSHA: "head-43", MergeSHA: "merge-43", State: PullRequestMerged}
		must(t, records.PutPullRequest(ctx, tx, old))
		must(t, records.KeepOwnMerge(ctx, tx, key, from, old.Number, 2))
		observation := old
		observation.Repo, observation.Issue = to, other
		must(t, records.PutPullRequest(ctx, tx, observation))
		must(t, records.DeletePullRequest(ctx, tx, to, old.Number))

		must(t, records.MovePullRequest(ctx, tx, from, old.Number, to))
		kept, err := records.PullRequestMergesFrom(ctx, tx, []string{from, to}, branch)
		must(t, err)
		if len(kept) != 1 || kept[0].Issue != key || kept[0].Repo != to {
			t.Fatalf("kept merges after moving the live row = %+v, want one with the take's owner %s under %s", kept, key, to)
		}
		own, err := records.LatestOwnMerge(ctx, tx, key)
		must(t, err)
		if own == nil || own.Repo != to || own.Number != old.Number {
			t.Fatalf("own take after the move = %+v, want #%d under %s", own, old.Number, to)
		}
	})
}

// A later link to the newest own merge must not erase the take and expose an older stacked one.
func TestALaterLinkDoesNotEraseAnotherIssuesNewestOwnTake(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	const owner, links, repo = "LEGION-208", "LEGION-209", "acme/widgets"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issueFixture(owner)))
		must(t, writeIssue(ctx, tx, records, issueFixture(links)))
		stacked := PullRequest{Issue: owner, Repo: repo, Number: 43, Branch: "legion/LEGION-208", Base: "legion/LEGION-300",
			HeadSHA: "head-43", MergeSHA: "merge-43", State: PullRequestMerged, MergedIntoIssueBase: true}
		direct := stacked
		direct.Number, direct.HeadSHA, direct.MergeSHA = 50, "head-50", "merge-50"
		direct.Base, direct.MergedIntoIssueBase = "main", false
		must(t, records.PutPullRequest(ctx, tx, stacked))
		must(t, records.KeepOwnMerge(ctx, tx, owner, repo, stacked.Number, 1))
		must(t, records.PutPullRequest(ctx, tx, direct))
		must(t, records.KeepOwnMerge(ctx, tx, owner, repo, direct.Number, 2))
		must(t, records.DeletePullRequest(ctx, tx, repo, stacked.Number))
		must(t, records.DeletePullRequest(ctx, tx, repo, direct.Number))

		direct.Issue = links
		must(t, records.PutPullRequest(ctx, tx, direct))
		got, err := records.PullRequestByNumber(ctx, tx, repo, direct.Number)
		must(t, err)
		if got == nil || got.Issue != links {
			t.Fatalf("the live link's merge = %+v, want it on %s", got, links)
		}
		own, err := records.LatestOwnMerge(ctx, tx, owner)
		must(t, err)
		if own == nil || own.Number != direct.Number || own.MergedIntoIssueBase {
			t.Fatalf("the first issue's newest own take = %+v, want its non-stacked #%d", own, direct.Number)
		}
		other, err := records.LatestOwnMerge(ctx, tx, links)
		must(t, err)
		if other != nil {
			t.Fatalf("observation alone gave the linking issue an own take: %+v", other)
		}
	})
}

func TestARenameMovesTheRepositoryOfEachCheckRowOfAnIssue(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	const from, to = "acme/old", "acme/new"
	issue := closedIssueFixture("ACME-1", 1)
	issue.Repo, issue.GitHubRepo = from, from
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		for i := range 2 {
			must(t, records.PutProductionCheck(ctx, tx, ProductionCheck{Issue: issue.Key, Project: issue.Project,
				Tree: issue.Tree, Repo: from, Number: 11 + i, OpenedAt: at.Add(time.Duration(i) * time.Minute),
				BoundAt: at.Add(time.Hour), Generation: issue.Generation}))
		}
		if count := renameLeft(t, ctx, tx, issue.Project, from)[RenameTableProductionChecks]; count != 2 {
			t.Fatalf("rename finds %d production check rows, want 2", count)
		}
		written, err := RenameIssueRepository(ctx, tx, issue.Key, from, to)
		must(t, err)
		if count := written.Rows[RenameTableProductionChecks]; count != 2 {
			t.Fatalf("rename moves %d production check rows, want 2", count)
		}
		checks, err := records.OpenProductionChecksOfTree(ctx, tx, issue.Tree)
		must(t, err)
		if len(checks) != 2 || checks[0].Repo != to || checks[1].Repo != to {
			t.Fatalf("checks after rename = %+v, want both on %s", checks, to)
		}
	})
}

// Where the new name would give pull_requests_repo_branch one repository and branch twice — another
// issue's pull request already holds the branch under the new name, in any spelling — the issue's
// row under the old name is deleted and the other's stays, and the deletion names both issues; the
// issue's other rows are written as ever. The deletion is a clear's (clearPullRequests), so the
// deleted row's clock stands under the new name, beside the merge it saved
// (TestARenameKeepsTheDeletedIssuesMerge). Control: with the collision read removed, the update of
// the row fails on the unique index and the issue's whole write with it.
func TestRenameIssueRepositoryDeletesAPullRequestTheNewNameWouldHoldTwice(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	inTx(t, st, func(tx pgx.Tx) {
		renameFixture(t, ctx, tx, "LEGION-1", "LEGION", from, from, "release/shared", 7)
		renameFixture(t, ctx, tx, "LEGION-2", "LEGION", to, to, "release/shared", 7)
	})
	var written RenameWrite
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		written, err = RenameIssueRepository(ctx, tx, "LEGION-1", from, to)
		must(t, err)
	})
	want := []RenameCollision{{Issue: "LEGION-1", Holder: "LEGION-2", Repo: from, To: to, Branch: "release/shared", Number: 7}}
	if !reflect.DeepEqual(written.Deleted, want) {
		t.Fatalf("deleted = %+v, want %+v", written.Deleted, want)
	}
	if rows := written.Rows; rows[RenameTableIssues] != 1 || rows[RenameTablePullRequests] != 0 || rows[RenameTableProductionChecks] != 1 ||
		rows[RenameTableRepoNotes] != 1 || rows[RenameTableClearedPullRequests] != 1 || rows[RenameTableMergeSnapshot] != 1 {
		t.Fatalf("rows written = %v, want the record, the check, the note, the kept clock and the saved merge, and no pull request", rows)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if got, want := storedNames(t, ctx, tx, "LEGION-1"), map[string]string{"issues.repo": to, "issues.github_repo": to,
			"production_checks.repo": to, "repo_notes.resolved_repo": to, "cleared_pull_requests.repo": to}; !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-1's names = %v, want %v and no pull request", got, want)
		}
		if got := storedNames(t, ctx, tx, "LEGION-2")["pull_requests.repo"]; got != to {
			t.Fatalf("LEGION-2's pull request = %q, want it kept on %s", got, to)
		}
	})
}

// An issue keeps a row for each branch of its tasks, so where the new name would hold one branch
// twice, only that branch's row is deleted. LEGION-208's plan holds task a, on legion/LEGION-208,
// and task b, on legion/LEGION-208.b (AssignTaskBranch), each with its pull request on the old
// name, and LEGION-2's pull request on the new name is on legion/LEGION-208.b. After the rename
// b's row is gone, and the deletion names it, LEGION-2's row and the new name; a's row stands under
// the new name, still a's, and is counted as written; LEGION-2's row stays as it was. b's row goes
// by a clear of its branch alone (clearPullRequests), so its clock stands under the new name, and
// a's merged row, which stays, saves no snapshot. Control: the delete of every row of the issue on
// the old name, which takes a's row with b's.
func TestARepositoryRenameDropsOnlyTheCollidingBranchsRow(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	inTx(t, st, func(tx pgx.Tx) {
		renameFixture(t, ctx, tx, planIssue, "LEGION", from, from, "legion/LEGION-208", 7)
		generation := issueFixture(planIssue).Generation
		putPlan(t, tx, PlanVersion{Issue: planIssue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
			{Issue: planIssue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning},
			{Issue: planIssue, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskWaiting},
		}, nil)
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, planIssue, generation, task).ID); err != nil {
				t.Fatalf("give task %s its branch: %v", task, err)
			}
		}
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: planIssue, Repo: from, Number: 8, Branch: "legion/LEGION-208.b",
			HeadSHA: "head-b", State: PullRequestOpen}))
		holder := issueFixture("LEGION-2")
		holder.Project, holder.Tree, holder.Parent, holder.Repo, holder.GitHubRepo = "LEGION", "LEGION-2", nil, to, to
		must(t, writeIssue(ctx, tx, records, holder))
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "LEGION-2", Repo: to, Number: 8, Branch: "legion/LEGION-208.b",
			HeadSHA: "head-holder", State: PullRequestOpen}))
		for task, number := range map[string]int{"a": 7, "b": 8} {
			place := StepPlace{Task: task, Kind: PlaceStep, Place: 1}
			start := runStart(place, "legion-legion-legion-208-implementer", planGivenAt)
			start.PullRequestRead = true
			start.Entry.GivenPull = PullRequestSnapshot{Known: true, Repo: from, Number: number}
			_, err := records.StartRun(ctx, tx, taskOf(t, tx, planIssue, generation, task).ID, place.TaskPlace(), start)
			must(t, err)
		}
	})
	var written RenameWrite
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		written, err = RenameIssueRepository(ctx, tx, planIssue, from, to)
		must(t, err)
	})
	want := []RenameCollision{{Issue: planIssue, Holder: "LEGION-2", Repo: from, To: to, Branch: "legion/LEGION-208.b", Number: 8}}
	if !reflect.DeepEqual(written.Deleted, want) {
		t.Fatalf("deleted = %+v, want %+v: b's row alone", written.Deleted, want)
	}
	inTx(t, st, func(tx pgx.Tx) {
		every, err := records.TaskPullRequests(ctx, tx, planIssue)
		must(t, err)
		if len(every) != 1 || every[0].Task != "a" || every[0].Branch != "legion/LEGION-208" || every[0].Repo != to || every[0].Number != 7 {
			t.Fatalf("the pull requests of %s after the rename = %+v, want a's #7 alone, on legion/LEGION-208 under %s", planIssue, every, to)
		}
		var kept string
		must(t, tx.QueryRow(ctx, `select repo || ' ' || number || ' ' || branch from pull_requests where issue = 'LEGION-2'`).Scan(&kept))
		if want := to + " 8 legion/LEGION-208.b"; kept != want {
			t.Fatalf("LEGION-2's pull request after the rename = %q, want %q as it was", kept, want)
		}
		for task, want := range map[string]StepPullRequest{"a": {Repo: to, Number: 7}, "b": {Repo: from, Number: 8}} {
			run, found, err := records.LatestRun(ctx, tx, planIssue, StepPlace{Task: task, Kind: PlaceStep, Place: 1})
			if err != nil || !found {
				t.Fatalf("read the run of task %s: found=%t, err=%v", task, found, err)
			}
			ended := end(t, tx, run.Ref)
			if got := RunPullRequestOf(ended); got == nil || *got != want {
				t.Errorf("the ended run of task %s names %+v, want %+v", task, got, want)
			}
		}
		if got := rowsText(t, tx, `select repo || ' ' || number from cleared_pull_requests where issue = $1`, planIssue); !reflect.DeepEqual(got, []string{to + " 8"}) {
			t.Fatalf("the clocks of %s after the rename = %v, want b's #8 alone, under %s", planIssue, got, to)
		}
		issue, err := records.Issue(ctx, tx, planIssue)
		must(t, err)
		if issue.Merge.Merged() {
			t.Fatalf("the snapshot of %s after the rename = %+v, want none: a's merged row stays", planIssue, issue.Merge)
		}
	})
	if rows := written.Rows; rows[RenameTableIssues] != 1 || rows[RenameTablePullRequests] != 1 || rows[RenameTableProductionChecks] != 1 ||
		rows[RenameTableRepoNotes] != 1 || rows[RenameTableClearedPullRequests] != 1 || rows[RenameTableMergeSnapshot] != 0 {
		t.Fatalf("rows written = %v, want the record, a's pull request, the check, the note and b's kept clock", rows)
	}
}

// The rename's deletion of a row the new name would hold twice keeps what the row shows of the
// merge (clearPullRequests). LEGION-1's merged row collides with LEGION-2's row on the new name and
// the same branch: the rename saves its merge as LEGION-1's snapshot, under the new name, and
// LEGION-1 derives ANSWERED. LEGION-3's closed row collides with LEGION-4's: the rename keeps its
// clock, moved to the new name with LEGION-3's other clocks, and LEGION-3 derives PARTIAL. Neither
// issue holds any other row that bears on the merge. A write of each record, and each clear of a
// generation, keep both. A second rename changes nothing.
func TestARenameKeepsTheDeletedIssuesMerge(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	head, sha := strings.Repeat("a", 40), strings.Repeat("b", 40)
	recorded := func(key, repo string) Issue {
		issue := issueFixture(key)
		issue.Tree, issue.Parent, issue.Repo, issue.GitHubRepo = key, nil, repo, repo
		return issue
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, seed := range []struct {
			key, repo, branch string
			number            int
			state             PullRequestState
		}{
			{"LEGION-1", from, "release/shared", 7, PullRequestMerged},
			{"LEGION-2", to, "release/shared", 7, PullRequestOpen},
			{"LEGION-3", from, "release/other", 9, PullRequestClosed},
			{"LEGION-4", to, "release/other", 9, PullRequestOpen},
		} {
			must(t, writeIssue(ctx, tx, records, recorded(seed.key, seed.repo)))
			pr := PullRequest{Issue: seed.key, Repo: seed.repo, Number: seed.number, Branch: seed.branch, Base: "main", HeadSHA: head,
				HeadUpdatedAt: at, State: seed.state}
			if seed.state == PullRequestMerged {
				pr.MergeSHA = sha
			}
			must(t, records.PutPullRequest(ctx, tx, pr))
		}
	})
	rename := func(t *testing.T) map[string]RenameWrite {
		t.Helper()
		written := map[string]RenameWrite{}
		inTx(t, st, func(tx pgx.Tx) {
			for _, key := range []string{"LEGION-1", "LEGION-3"} {
				write, err := RenameIssueRepository(ctx, tx, key, from, to)
				must(t, err)
				written[key] = write
			}
		})
		return written
	}
	first := rename(t)
	if first["LEGION-1"].Deleted == nil || first["LEGION-3"].Deleted == nil {
		t.Fatalf("the renames = %+v, want each issue's colliding row deleted", first)
	}
	held := func(t *testing.T, after string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			merged, err := records.Issue(ctx, tx, "LEGION-1")
			must(t, err)
			if want := (Merge{Number: 7, Head: head, SHA: sha, Base: "main", Repo: to}); merged.Merge != want {
				t.Fatalf("LEGION-1's snapshot after %s = %+v, want its deleted row's merge under the new name, %+v", after, merged.Merge, want)
			}
			if got := rowsText(t, tx, `select repo || ' ' || number from cleared_pull_requests where issue = 'LEGION-3'`); !reflect.DeepEqual(got, []string{to + " 9"}) {
				t.Fatalf("LEGION-3's clocks after %s = %v, want its deleted row's clock under the new name", after, got)
			}
			for key, want := range map[string]MergeHistoryClass{"LEGION-1": MergeHistoryAnswered, "LEGION-3": MergeHistoryPartial} {
				history, err := records.MergeHistoryOf(ctx, tx, key)
				must(t, err)
				if history.Class != want {
					t.Fatalf("%s after %s derives %s, want %s", key, after, history.Class, want)
				}
			}
		})
	}
	held(t, "the rename")
	for _, write := range []struct {
		name  string
		write func(tx pgx.Tx, key string) error
	}{
		{"PutStanding", func(tx pgx.Tx, key string) error { return writeIssue(ctx, tx, records, recorded(key, to)) }},
		{"ClearGeneration", func(tx pgx.Tx, key string) error {
			_, err := records.ClearGeneration(ctx, tx, issueFixture(key), forgetNothing)
			return err
		}},
		{"ClearTreeGeneration", func(tx pgx.Tx, key string) error {
			_, err := records.ClearTreeGeneration(ctx, tx, key, issueFixture(key).Generation, forgetNothing)
			return err
		}},
		{"ClearChangeGeneration", func(tx pgx.Tx, key string) error {
			return records.ClearChangeGeneration(ctx, tx, key, issueFixture(key).Generation)
		}},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			for _, key := range []string{"LEGION-1", "LEGION-3"} {
				must(t, write.write(tx, key))
			}
		})
		held(t, write.name)
	}
	for key, again := range rename(t) {
		for table, rows := range again.Rows {
			if rows != 0 {
				t.Errorf("a second rename of %s wrote %d rows of %s, want none", key, rows, table)
			}
		}
		if again.Deleted != nil {
			t.Errorf("a second rename of %s deleted %+v, want nothing", key, again.Deleted)
		}
	}
	held(t, "a second rename")
}

// A new generation's clear keeps the issue whose pull request row it deleted beside its clock
// (clearGeneration), so the pass reads and writes a cleared pull request by its issue, as it does
// every other row. cleared_pull_requests is keyed on the repository and the number, so where the
// new name already holds a row of the same number, the issue's row under the old name is merged
// into it: the merged row keeps the later clock and the later clear of the two, and names the
// issue whose row moved. So the clock under the new name is the later of the two
// (ClearedPullRequestClock), none is left under the old name, and a second write writes nothing.
// Control: with the row's repository written in place rather than merged, the write fails on the
// table's key, and the issue's whole write with it.
func TestRenameIssueRepositoryMergesAClearedPullRequestIntoTheRowTheNewNameHolds(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	applied := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	records := NewStore()
	// LEGION-1's #42 is cleared under the old name with the later clock and the earlier clear, and
	// LEGION-2's under the new name with the earlier clock and the later clear.
	for _, seed := range []struct {
		key, repo        string
		clock, clearedAt time.Time
	}{
		{"LEGION-1", from, applied.Add(time.Hour), applied.Add(2 * time.Hour)},
		{"LEGION-2", to, applied, applied.Add(3 * time.Hour)},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			issue := issueFixture(seed.key)
			issue.Tree, issue.Parent, issue.Repo, issue.GitHubRepo = seed.key, nil, seed.repo, seed.repo
			must(t, writeIssue(ctx, tx, records, issue))
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: seed.key, Repo: seed.repo, Number: 42, Branch: "legion/" + seed.key,
				HeadSHA: "head", HeadUpdatedAt: seed.clock, State: PullRequestClosed}))
			_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
			must(t, err)
			// The clear stamps its row with its transaction's moment; the seed places each clear
			// at its own moment, the later of the two being LEGION-2's.
			_, err = tx.Exec(ctx, `update cleared_pull_requests set cleared_at = $3 where repo = $1 and number = $2`, seed.repo, 42, seed.clearedAt)
			must(t, err)
		})
	}
	type clearedRow struct {
		repo, issue      string
		number           int
		clock, clearedAt time.Time
	}
	clearedRows := func(tx pgx.Tx) []clearedRow {
		rows, err := tx.Query(ctx, "select repo, number, issue, head_updated_at, cleared_at from cleared_pull_requests order by repo, number")
		must(t, err)
		defer rows.Close()
		var got []clearedRow
		for rows.Next() {
			var row clearedRow
			must(t, rows.Scan(&row.repo, &row.number, &row.issue, &row.clock, &row.clearedAt))
			got = append(got, row)
		}
		must(t, rows.Err())
		return got
	}
	merged := clearedRow{repo: to, number: 42, issue: "LEGION-1", clock: applied.Add(time.Hour), clearedAt: applied.Add(3 * time.Hour)}
	same := func(got []clearedRow) bool {
		return len(got) == 1 && got[0].repo == merged.repo && got[0].number == merged.number && got[0].issue == merged.issue &&
			got[0].clock.Equal(merged.clock) && got[0].clearedAt.Equal(merged.clearedAt)
	}

	inTx(t, st, func(tx pgx.Tx) {
		candidates, err := RenameCandidates(ctx, tx, "LEGION", from, nil)
		must(t, err)
		want := []RenameCandidate{{Issue: "LEGION-1", Rows: map[RenameTable]int{RenameTableIssues: 1, RenameTableClearedPullRequests: 1}, Spellings: []string{from}}}
		if !reflect.DeepEqual(candidates, want) {
			t.Fatalf("candidates = %+v, want %+v: the clear keeps its issue", candidates, want)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		written, err := RenameIssueRepository(ctx, tx, "LEGION-1", from, to)
		must(t, err)
		if written.Rows[RenameTableIssues] != 1 || written.Rows[RenameTableClearedPullRequests] != 1 || written.Deleted != nil {
			t.Fatalf("the write of LEGION-1 = %+v, want its record and its cleared pull request written", written)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := clearedRows(tx); !same(got) {
			t.Fatalf("cleared pull requests after the write = %+v, want the one row %+v", got, merged)
		}
		for repo, want := range map[string]time.Time{to: merged.clock, from: {}} {
			clock, err := records.ClearedPullRequestClock(ctx, tx, repo, 42)
			must(t, err)
			if !clock.Equal(want) {
				t.Fatalf("the clock of %s#42 = %s, want %s", repo, clock, want)
			}
		}
		again, err := RenameIssueRepository(ctx, tx, "LEGION-1", from, to)
		must(t, err)
		if again.Rows[RenameTableClearedPullRequests] != 0 {
			t.Fatalf("a second write of LEGION-1 = %+v, want no cleared pull request written", again)
		}
		if got := clearedRows(tx); !same(got) {
			t.Fatalf("cleared pull requests after a second write = %+v, want the one row %+v", got, merged)
		}
	})
}

// A rename merges only the colliding pull request, by its repository and number: LEGION-1 holds
// #7 and #8 under the old name, and LEGION-2 holds #7 under the new one in another spelling, so
// #7 of LEGION-1 is deleted with what it remembers, and #8 takes the new name and keeps its
// settled head, which follows its row (on update cascade). LEGION-1's link to acme/gadgets#3 is
// not on the old name and stays; its link under the old name takes the new one; and the outbox rows
// that name the old name in their `repo` take the new one, where a row of the release before,
// which names none, stays as it is.
func TestRenameIssueRepositoryMergesOnlyTheCollidingPullRequestAndFollowsTheLinksAndPayloads(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		renameFixture(t, ctx, tx, "LEGION-1", "LEGION", from, from, "legion/LEGION-1", 7)
		renameFixture(t, ctx, tx, "LEGION-2", "LEGION", to, "CYBERMONKLABS/legion", "legion/LEGION-2", 7)
		other := settledPullRequest("LEGION-1", from, 8, "legion/LEGION-1.b")
		must(t, records.PutPullRequest(ctx, tx, other))
		must(t, records.ReplacePullRequestLinks(ctx, tx, "LEGION-1", []PullRequestLink{{Repo: from, Number: 9}, {Repo: "acme/gadgets", Number: 3}}))
		for _, payload := range []OutboxPayload{MergeQueueRead{Repo: "Sjawhar/Legion", Number: 8, Head: "c0de"},
			MergeQueueRead{Number: 8, Head: "c0de"}, MergeQueueRead{Repo: "acme/gadgets", Number: 3, Head: "c0de"}} {
			row, err := NewOutboxRow("LEGION-1", payload, time.Now())
			must(t, err)
			must(t, records.Enqueue(ctx, tx, row))
		}
	})
	var written RenameWrite
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		written, err = RenameIssueRepository(ctx, tx, "LEGION-1", from, to)
		must(t, err)
	})
	if len(written.Deleted) != 1 || written.Deleted[0].Number != 7 || written.Deleted[0].Holder != "LEGION-2" {
		t.Fatalf("deleted = %+v, want LEGION-1's #7 alone, held by LEGION-2", written.Deleted)
	}
	if rows := written.Rows; rows[RenameTablePullRequests] != 1 || rows[RenameTablePullRequestLinks] != 1 || rows[RenameTableOutbox] != 1 {
		t.Fatalf("rows written = %v, want #8, the link of the old name and the one outbox row that names it", rows)
	}
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.PullRequestByNumber(ctx, tx, to, 8)
		must(t, err)
		if got == nil || got.Issue != "LEGION-1" || got.Repo != to || len(got.SettledHeads) != 1 {
			t.Fatalf("#8 after the rename = %+v, want LEGION-1's, on %s, with its settled head", got, to)
		}
		held, err := records.PullRequestByNumber(ctx, tx, to, 7)
		must(t, err)
		if held == nil || held.Issue != "LEGION-2" {
			t.Fatalf("#7 after the rename = %+v, want LEGION-2's row kept", held)
		}
		links, err := records.PullRequestLinksOf(ctx, tx, "LEGION-1")
		must(t, err)
		if len(links) != 2 || links[0].Repo != "acme/gadgets" || links[1].Repo != to || links[1].Number != 9 {
			t.Fatalf("the links of LEGION-1 = %+v, want acme/gadgets#3 as it was and #9 on %s", links, to)
		}
		var repos []string
		rows, err := tx.Query(ctx, `select coalesce(payload->>'repo', '') from outbox where issue = 'LEGION-1' order by id`)
		must(t, err)
		repos, err = pgx.CollectRows(rows, pgx.RowTo[string])
		must(t, err)
		if !reflect.DeepEqual(repos, []string{to, "", "acme/gadgets"}) {
			t.Fatalf("the repo of each outbox row after the rename = %q, want the old name written over, the row with none left and the other repository's kept", repos)
		}
	})
}

// settledPullRequest is key's open pull request number of repo on branch, remembering one settled
// head.
func settledPullRequest(key, repo string, number int, branch string) PullRequest {
	return PullRequest{Issue: key, Repo: repo, Number: number, Branch: branch, HeadSHA: "h1", Failing: []string{}, State: PullRequestOpen,
		SettledHeads: []Settlement{settledEntry("h1", 1)}}
}
