package record

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The writer of this release's one-time rename pass: the daemon writes
// each configured rename's new name (`repository_renames`' `to`) over its old one (`from`) on every
// stored column that holds a repository name, once GitHub shows the repository's transfer, at its
// boot and at the end of an issue's pod (internal/daemon's renamePass).
// PutStanding never moves a
// recorded issue's repository, and the one writer that moves an issue onto another repository,
// CorrectIssueRepository, records a correction: the repository the issue left and its moment,
// which its next task names. A rename is no such move, since a pair's two names are one
// repository (ghrepo.Renames.Same), so the pass writes beside that writer, through
// RenameIssueRepository: it matches the old name it replaces rather than writing a copy read
// earlier, so it writes no stale repository back, and a correction that reads Dispatch's old name
// after it reads the pair as one repository and writes nothing (workflow's sameRepository).
//
// The columns are every one the migrations give the repository an issue or its work is on now:
// issues.repo and issues.github_repo (0047, 0048), pull_requests.repo (0004),
// cleared_pull_requests.repo (20261120144241), production_checks.repo (0049),
// repo_notes.resolved_repo (0047), the merge snapshot's issues.merge_repo (20261201223437) and the
// repository of the merge a next change follows, issues.next_change_follows_repo (20261206031656),
// and close_comments.repo (20261221033520), whose key the pass makes again of the new name.
// The pass also writes pull_request_links.repo and the queued payloads listed in renamedPayloadKinds.
// The claims' and claim capabilities' locators name a tmux pane or a Sandbox, and
// processed_events.event_id only embeds one in a dedupe key. The pass leaves these stored names as
// they are: issues.repo_before, the repository a correction moved the issue off, which is that
// correction's history and decides nothing that compares it with a pair;
// issues.repo_change_pending, Dispatch's own name for a change still to be made, which the issue's
// next event writes again from Dispatch; claims.update_repository and claims.working_repository,
// the repository an update round's pod and a claim's running process were built from, each read
// only for the round or incarnation it was recorded with; and pull_requests.forward_read.
// pull_requests.forward_read and queued forward_merge_read payloads keep their original repository.
// forwardMergeReadAt (workflow) rejects stale reads and answers after a rename without rewriting or
// retrying them. Every comparison is made without case (`lower(col) = lower(from)`), as every read
// of a repository name in the record is, so a row in any spelling of the old name is written; the
// new name is written as the caller hands it, on every column alike, which the pass hands in
// GitHub's spelling of the pair's `to` (Issue.GitHubRepo is the spelling GitHub intake's subjects
// are built from). A pair never renames a repository to itself in another case (ghrepo.NewRenames),
// so a row on the new name never matches the old one, and a second run writes nothing.

// RenameTable is a table whose columns hold a repository name, as a count by table names it
// (RenameCandidate.Rows, RenameWrite.Rows).
type RenameTable string

// The tables whose columns hold a repository name, one constant each.
const (
	RenameTableIssues              RenameTable = "issues"
	RenameTablePullRequests        RenameTable = "pull_requests"
	RenameTableClearedPullRequests RenameTable = "cleared_pull_requests"
	RenameTableProductionChecks    RenameTable = "production_checks"
	RenameTableRepoNotes           RenameTable = "repo_notes"
	// RenameTableMergeSnapshot is the issue's merge snapshot, issues.merge_repo, with the
	// repository of the merge its newest next change follows beside it,
	// issues.next_change_follows_repo, which StartNextChange takes from the snapshot: columns of
	// the issues table, counted apart from the record's repository since a snapshot is written of
	// its own (PutMergeSnapshot), one row for an issue whose either column names the old name.
	RenameTableMergeSnapshot    RenameTable = "merge_snapshot"
	RenameTablePullRequestLinks RenameTable = "pull_request_links"
	RenameTableOutbox           RenameTable = "outbox"
	// RenameTableReviewAssignments is the pull request an architect assigned the issue's reviewer
	// (ReviewAssignment), whose repository is the issue's.
	RenameTableReviewAssignments RenameTable = "review_assignments"
	// RenameTableCloseComments is the comment each close of the issue's task pull requests keyed
	// (CloseComment), whose key names the repository.
	RenameTableCloseComments    RenameTable = "close_comments"
	RenameTableFlowRuns         RenameTable = "flow_runs"
	RenameTableFlowObservations RenameTable = "flow_merge_observations"
	RenameTableFlowLegacyRepos  RenameTable = "flow_legacy_repos"
)

// RenameTables are the tables whose columns hold a repository name, in the order the rename pass
// writes and logs them.
var RenameTables = []RenameTable{RenameTableIssues, RenameTablePullRequests, RenameTableClearedPullRequests, RenameTableProductionChecks,
	RenameTableRepoNotes, RenameTableMergeSnapshot, RenameTablePullRequestLinks, RenameTableOutbox, RenameTableReviewAssignments,
	RenameTableCloseComments, RenameTableFlowRuns, RenameTableFlowObservations, RenameTableFlowLegacyRepos}

// renamedPayloadKinds is each outbox kind whose payload names the repository of its pull request
// (its key repo, since migration 20261204192929), as the SQL list the rename's reads and writes
// name: a row of a kind of the release before names none, and means its issue's repository.
var renamedPayloadKinds = builtSQL("'" + strings.Join([]string{string(OutboxKindMergeQueueRead), string(OutboxKindMergeQueueRemoval),
	string(OutboxKindConflictConfirm), string(OutboxKindMergeForward),
	string(OutboxKindPullRequestLinkRead), string(OutboxKindPullRequestBranchRead), string(OutboxKindStackedCarryRead)}, "', '") + "'")

// RenameCandidate is one issue whose stored rows name a rename's old name: Rows is how many rows
// of each table (RenameTables) do, which is what its write changes, and Spellings each spelling
// of the old name those rows hold, sorted, which is what a workspace directory of the issue may be
// named by (workspace.Location keeps the case of the name it is handed).
type RenameCandidate struct {
	Issue     string
	Rows      map[RenameTable]int
	Spellings []string
}

// RenameCandidates is each issue of project whose stored rows name from, compared without case,
// by key, or of keys alone when keys is not nil (the issues whose pod ended). An issue is of
// project when its record is (issues.project); a repository note is too when its issue's key is
// the project's (`<project>-…`, as ClaimedIssuesSince reads the claims), since the note of an
// issue the daemon refused to record has no record to name its project. With keys nil, its rows
// summed by table are what the rename pass logs as left once it has run, the count each pair
// waits on to be zero before it can leave `repository_renames`.
func RenameCandidates(ctx context.Context, tx pgx.Tx, project, from string, keys []string) ([]RenameCandidate, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	byIssue := map[string]*RenameCandidate{}
	for _, read := range []struct {
		table RenameTable
		sql   string
	}{
		{RenameTableIssues, `select key, repo, github_repo from issues
			where project = $1 and (lower(repo) = lower($2) or lower(github_repo) = lower($2))
			and ($3::text[] is null or key = any($3))`},
		{RenameTablePullRequests, `select p.issue, p.repo, ''::text from pull_requests p join issues i on i.key = p.issue
			where i.project = $1 and lower(p.repo) = lower($2) and ($3::text[] is null or p.issue = any($3))`},
		{RenameTableClearedPullRequests, `select c.issue, c.repo, ''::text from cleared_pull_requests c join issues i on i.key = c.issue
			where i.project = $1 and lower(c.repo) = lower($2) and ($3::text[] is null or c.issue = any($3))`},
		{RenameTableProductionChecks, `select c.issue, c.repo, ''::text from production_checks c join issues i on i.key = c.issue
			where i.project = $1 and lower(c.repo) = lower($2) and ($3::text[] is null or c.issue = any($3))`},
		{RenameTableRepoNotes, `select n.issue, n.resolved_repo, ''::text from repo_notes n
			where lower(n.resolved_repo) = lower($2) and ($3::text[] is null or n.issue = any($3))
			and (starts_with(n.issue, $1 || '-') or n.issue in (select key from issues where project = $1))`},
		// A merge snapshot's repository, and the repository of the merge a next change follows,
		// which is a snapshot's, are the merge fact's spelling, which names no workspace
		// directory, so they add no spelling.
		{RenameTableMergeSnapshot, `select key, ''::text, ''::text from issues
			where project = $1 and (lower(merge_repo) = lower($2) or lower(next_change_follows_repo) = lower($2))
			and ($3::text[] is null or key = any($3))`},
		{RenameTablePullRequestLinks, `select l.issue, l.repo, ''::text from pull_request_links l join issues i on i.key = l.issue
			where i.project = $1 and lower(l.repo) = lower($2) and ($3::text[] is null or l.issue = any($3))`},
		{RenameTableOutbox, `select o.issue, o.payload->>'repo', ''::text from outbox o join issues i on i.key = o.issue
			where i.project = $1 and o.kind in (` + string(renamedPayloadKinds) + `) and lower(o.payload->>'repo') = lower($2)
			and ($3::text[] is null or o.issue = any($3))`},
		{RenameTableReviewAssignments, `select a.issue, a.repo, ''::text from review_assignments a join issues i on i.key = a.issue
			where i.project = $1 and lower(a.repo) = lower($2) and ($3::text[] is null or a.issue = any($3))`},
		{RenameTableCloseComments, `select c.issue, c.repo, ''::text from close_comments c join issues i on i.key = c.issue
			where i.project = $1 and lower(c.repo) = lower($2) and ($3::text[] is null or c.issue = any($3))`},
		{RenameTableFlowRuns, `select issue, ''::text, ''::text from flow_runs where project=$1
			and (lower(delivery_repo)=lower($2) or lower(delivery_pr_repo)=lower($2))
			and ($3::text[] is null or issue=any($3))`},
		{RenameTableFlowObservations, `select '', '', '' from flow_merge_observations
			where project=$1 and repo=lower($2) and $3::text[] is null`},
		{RenameTableFlowLegacyRepos, `select '', '', '' from flow_legacy_repos
			where project=$1 and lower(repo)=lower($2) and $3::text[] is null`},
	} {
		rows, err := tx.Query(ctx, read.sql, project, from, keys)
		if err != nil {
			return nil, fmt.Errorf("read the %s rows of %s that name %s: %w", read.table, project, from, err)
		}
		for rows.Next() {
			var issue string
			var names [2]string
			if err := rows.Scan(&issue, &names[0], &names[1]); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read the %s rows of %s that name %s: %w", read.table, project, from, err)
			}
			candidate := byIssue[issue]
			if candidate == nil {
				candidate = &RenameCandidate{Issue: issue, Rows: map[RenameTable]int{}}
				byIssue[issue] = candidate
			}
			candidate.Rows[read.table]++
			for _, name := range names {
				if strings.EqualFold(name, from) && !slices.Contains(candidate.Spellings, name) {
					candidate.Spellings = append(candidate.Spellings, name)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the %s rows of %s that name %s: %w", read.table, project, from, err)
		}
	}
	candidates := make([]RenameCandidate, 0, len(byIssue))
	for _, candidate := range byIssue {
		slices.Sort(candidate.Spellings)
		candidates = append(candidates, *candidate)
	}
	slices.SortFunc(candidates, func(a, b RenameCandidate) int { return cmp.Compare(a.Issue, b.Issue) })
	return candidates, nil
}

// RenameWrite is what one issue's write came to (RenameIssueRepository): the rows of each table
// (RenameTables) it wrote the new name on, and each of the issue's pull request rows it deleted, by
// branch, none for none.
type RenameWrite struct {
	Rows    map[RenameTable]int
	Deleted []RenameCollision
}

// RenameCollision is an issue's pull request row that RenameIssueRepository deleted rather than
// write the new name on, since another issue's row (Holder's) already holds the new name and the
// same branch: Repo is the old name the deleted row held, Number its pull request, To the name
// Holder's row holds.
type RenameCollision struct {
	Issue  string
	Holder string
	Repo   string
	To     string
	Branch string
	Number int
}

// RenameIssueRepository writes to over from, compared without case, on each column of issue's
// rows that holds a repository name: its record's repository and GitHub's spelling of it, its pull
// requests, the pull requests a new generation of it cleared, its production check, its
// repository note and its merge snapshot, with the repository of the merge its next change follows,
// its pull request links, its outbox rows that name a pull request, its review assignment and the
// comments its closes of task pull requests keyed (renameCloseComments).
// It runs in the caller's transaction, so the rows of one
// issue are written together or not at all, and a write of rows that name to already changes
// nothing.
//
// A pull request row of it is deleted instead where the new name would make it a second row of one
// pull request: pull_requests is keyed by its repository and number, with a unique index on
// (lower(repo), number) (20261204192929_pull_requests_by_repository_and_number), so another
// issue's row of the same number on the new name, in any spelling, already holds that pull
// request. Only the row of each number that collides is deleted, and every other row of the issue
// is written the new name. The row under the new name stays, and each deletion is returned for the
// pass to log, naming both issues.
//
// Each deletion is the one clear writer's, of the issue's row on the old name and that number
// alone, in whatever state the row is (clearPullRequests): a merged row's merge is saved as the
// issue's snapshot, unless it went into another issue's branch, and the row's clock is kept, so the
// evidence of the issue's merge outlives the row (MergeHistoryOf). The writes below then move both
// to the new name.
//
// A cleared pull request's row is merged into the row to already holds for the same number, where
// there is one, since cleared_pull_requests is keyed on (repo, number): the merged row keeps the
// later clock and the later clear of the two and names issue. A row of to in another spelling is
// another key and stays beside it; the clock's read takes the latest of every spelling
// (ClearedPullRequestClock).
func RenameIssueRepository(ctx context.Context, tx pgx.Tx, issue, from, to string) (RenameWrite, error) {
	written := RenameWrite{Rows: map[RenameTable]int{}}
	tag, err := tx.Exec(ctx, `update issues set
		repo = case when lower(repo) = lower($2) then $3 else repo end,
		github_repo = case when lower(github_repo) = lower($2) then $3 else github_repo end
		where key = $1 and (lower(repo) = lower($2) or lower(github_repo) = lower($2))`, issue, from, to)
	if err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the record of %s: %w", to, from, issue, err)
	}
	written.Rows[RenameTableIssues] = int(tag.RowsAffected())

	rows, err := tx.Query(ctx, `select distinct on (mine.number) other.issue, other.repo, mine.repo, mine.branch, mine.number
		from pull_requests mine join pull_requests other
		on other.number = mine.number and lower(other.repo) = lower($3)
		where mine.issue = $1 and lower(mine.repo) = lower($2)
		order by mine.number, other.issue`, issue, from, to)
	if err != nil {
		return RenameWrite{}, fmt.Errorf("read whether a pull request of %s would hold %s twice: %w", issue, to, err)
	}
	collisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RenameCollision, error) {
		collision := RenameCollision{Issue: issue}
		err := row.Scan(&collision.Holder, &collision.To, &collision.Repo, &collision.Branch, &collision.Number)
		return collision, err
	})
	if err != nil {
		return RenameWrite{}, fmt.Errorf("read whether a pull request of %s would hold %s twice: %w", issue, to, err)
	}
	if len(collisions) > 0 {
		records := NewStore()
		for _, collision := range collisions {
			// The clear keeps the deleted row's merge as its issue's snapshot and its clock, at the
			// moment of this transaction, as every clear does (clearPullRequests). It deletes one
			// row of the issue, so it has no merge to choose and names no generation.
			describe := fmt.Sprintf("delete pull request #%d of %s, which %s holds on %s", collision.Number, issue, collision.Holder, to)
			if err := records.clearPullRequests(ctx, tx, "issue = $1 and lower(repo) = lower($2) and number = $3", describe, "", 0,
				issue, from, collision.Number); err != nil {
				return RenameWrite{}, err
			}
		}
		written.Deleted = collisions
	}
	if _, err := tx.Exec(ctx, `delete from pull_request_links mine using pull_request_links other
		where mine.issue = $1 and lower(mine.repo) = lower($2) and lower(other.repo) = lower($3) and other.number = mine.number`,
		issue, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("delete the links of %s that %s holds twice: %w", issue, to, err)
	}
	tag, err = tx.Exec(ctx, "update pull_requests set repo = $3 where issue = $1 and lower(repo) = lower($2)", issue, from, to)
	if err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the pull requests of %s: %w", to, from, issue, err)
	}
	written.Rows[RenameTablePullRequests] = int(tag.RowsAffected())
	// Each run names its pull request by its repository and number (Run.PullRequest), so the name a
	// run keeps follows the row it names onto the new name. A run naming a row the clear above
	// deleted, whose number another issue holds on the new name, keeps the old name: the new one
	// names that other issue's pull request.
	if _, err := tx.Exec(ctx, `update step_starts s set pr_repo = $3 where s.issue = $1 and lower(s.pr_repo) = lower($2)
		and exists (select 1 from pull_requests p where p.issue = $1 and p.repo = $3 and p.number = s.pr_number)`, issue, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the pull requests the runs of %s name: %w", to, from, issue, err)
	}
	// A saved selection follows its pull request only if that row survived the rename.
	if _, err := tx.Exec(ctx, `update step_starts s set given_pull_repo = $3 where s.issue = $1 and s.given_pull_known and lower(s.given_pull_repo) = lower($2)
		and exists (select 1 from pull_requests p where p.issue = $1 and p.repo = $3 and p.number = s.given_pull_number)`, issue, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the saved pull requests of the runs of %s: %w", to, from, issue, err)
	}
	var cleared int
	if err := tx.QueryRow(ctx, `with moved as (
			delete from cleared_pull_requests where issue = $1 and lower(repo) = lower($2)
			returning number, head_updated_at, cleared_at),
		merged as (
			insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at)
			select $3, number, $1, max(head_updated_at), max(cleared_at) from moved group by number
			on conflict (repo, number) do update set issue = excluded.issue,
				head_updated_at = greatest(cleared_pull_requests.head_updated_at, excluded.head_updated_at),
				cleared_at = greatest(cleared_pull_requests.cleared_at, excluded.cleared_at))
		select count(*) from moved`, issue, from, to).Scan(&cleared); err != nil {
		return RenameWrite{}, fmt.Errorf("write %s over %s on the cleared pull requests of %s: %w", to, from, issue, err)
	}
	written.Rows[RenameTableClearedPullRequests] = cleared

	for _, write := range []struct {
		table RenameTable
		sql   string
	}{
		{RenameTableProductionChecks, "update production_checks set repo = $3 where issue = $1 and lower(repo) = lower($2)"},
		{RenameTableRepoNotes, "update repo_notes set resolved_repo = $3 where issue = $1 and lower(resolved_repo) = lower($2)"},
		{RenameTableMergeSnapshot, `update issues set
			merge_repo = case when lower(merge_repo) = lower($2) then $3 else merge_repo end,
			next_change_follows_repo = case when lower(next_change_follows_repo) = lower($2) then $3 else next_change_follows_repo end
			where key = $1 and (lower(merge_repo) = lower($2) or lower(next_change_follows_repo) = lower($2))`},
		{RenameTablePullRequestLinks, "update pull_request_links set repo = $3 where issue = $1 and lower(repo) = lower($2)"},
		{RenameTableOutbox, `update outbox set payload = jsonb_set(payload, '{repo}', to_jsonb($3::text))
			where issue = $1 and kind in (` + string(renamedPayloadKinds) + `) and lower(payload->>'repo') = lower($2)`},
		{RenameTableReviewAssignments, "update review_assignments set repo = $3 where issue = $1 and lower(repo) = lower($2)"},
		{RenameTableFlowRuns, `update flow_runs set
			delivery_repo=case when lower(delivery_repo)=lower($2) then $3 else delivery_repo end,
			delivery_pr_repo=case when lower(delivery_pr_repo)=lower($2) then $3 else delivery_pr_repo end
			where issue=$1 and (lower(delivery_repo)=lower($2) or lower(delivery_pr_repo)=lower($2))`},
	} {
		tag, err := tx.Exec(ctx, write.sql, issue, from, to)
		if err != nil {
			return RenameWrite{}, fmt.Errorf("write %s over %s on the %s row of %s: %w", to, from, write.table, issue, err)
		}
		written.Rows[write.table] = int(tag.RowsAffected())
	}
	moved, err := renameCloseComments(ctx, tx, issue, from, to)
	if err != nil {
		return RenameWrite{}, err
	}
	written.Rows[RenameTableCloseComments] = moved
	var project string
	if err := tx.QueryRow(ctx, `select coalesce((select project from issues where key=$1),
		(select project from flow_runs where issue=$1 limit 1), '')`, issue).Scan(&project); err != nil {
		return RenameWrite{}, err
	}
	if err := renameFlowRepository(ctx, tx, project, from, to, written.Rows); err != nil {
		return RenameWrite{}, err
	}
	return written, nil
}

// RenameFlowRepository moves project history that need not have a current issue.
func RenameFlowRepository(ctx context.Context, tx pgx.Tx, project, from, to string) (RenameWrite, error) {
	written := RenameWrite{Rows: make(map[RenameTable]int)}
	// The transfer has been verified, even if a workspace keeps every candidate on the old name.
	if _, err := tx.Exec(ctx, `insert into flow_repo_renames (project, old_repo, current_repo)
		values ($1, lower($2), $3) on conflict (project, old_repo) do update
		set current_repo = excluded.current_repo where flow_repo_renames.current_repo <> excluded.current_repo`, project, from, to); err != nil {
		return RenameWrite{}, fmt.Errorf("record confirmed flow repository name for %s: %w", project, err)
	}
	err := renameFlowRepository(ctx, tx, project, from, to, written.Rows)
	return written, err
}

func renameFlowRepository(ctx context.Context, tx pgx.Tx, project, from, to string, rows map[RenameTable]int) error {
	tag, err := tx.Exec(ctx, `with moved as (
			delete from flow_merge_observations o where o.project=$1 and o.repo=lower($2)
			  and not exists (select 1 from issues i where i.project=o.project and i.key=o.issue
			    and (lower(i.repo)=lower($2) or lower(i.github_repo)=lower($2)))
			  and not exists (select 1 from pull_requests p where p.issue=o.issue and lower(p.repo)=lower($2))
			returning project, number, issue, first_recorded_at)
		insert into flow_merge_observations (project, repo, number, issue, first_recorded_at)
		select project, lower($3), number, issue, first_recorded_at from moved
		on conflict (project, repo, number) do update set first_recorded_at =
			least(flow_merge_observations.first_recorded_at, excluded.first_recorded_at)`, project, from, to)
	if err != nil {
		return fmt.Errorf("rename flow merge observations of %s: %w", project, err)
	}
	rows[RenameTableFlowObservations] = int(tag.RowsAffected())
	var legacy int
	if err := tx.QueryRow(ctx, `with moved as (
			delete from flow_legacy_repos where project=$1 and lower(repo)=lower($2)
			  and not exists (select 1 from issues i where i.project=$1
			    and (lower(i.repo)=lower($2) or lower(i.github_repo)=lower($2))) returning project),
		kept as (
			insert into flow_legacy_repos (project, repo) select distinct project, $3 from moved on conflict do nothing)
		select count(*) from moved`, project, from, to).Scan(&legacy); err != nil {
		return fmt.Errorf("rename legacy flow repositories of %s: %w", project, err)
	}
	rows[RenameTableFlowLegacyRepos] = legacy
	if _, err := tx.Exec(ctx, `delete from flow_repo_renames a where a.project=$1 and a.old_repo=lower($2)
		  and not exists (select 1 from issues i where i.project=a.project
		    and (lower(i.repo)=a.old_repo or lower(i.github_repo)=a.old_repo))
		  and not exists (select 1 from flow_runs r where r.project=a.project
		    and (lower(r.delivery_repo)=a.old_repo or lower(r.delivery_pr_repo)=a.old_repo))
		  and not exists (select 1 from flow_merge_observations o where o.project=a.project and o.repo=a.old_repo)
		  and not exists (select 1 from flow_legacy_repos l where l.project=a.project and lower(l.repo)=a.old_repo)`, project, from); err != nil {
		return fmt.Errorf("clear unused flow repository name for %s: %w", project, err)
	}
	return nil
}
