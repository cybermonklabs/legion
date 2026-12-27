package record

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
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
<<<<<<< HEAD
// Pull request references in step starts and attestation publications follow the pull request
// row, not a colliding pull request of another issue that holds the new name.
||||||| merged common ancestors
=======
// Imported work adds issues.opened_for_repo and plan_tasks.work_repo (20261222043138).
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
	RenameTablePlanTasks        RenameTable = "plan_tasks"
	RenameTableOutbox           RenameTable = "outbox"
	// RenameTableCloseComments is the comment each close of the issue's task pull requests keyed
	// (CloseComment), whose key names the repository.
	RenameTableCloseComments RenameTable = "close_comments"
)

// RenameTables are the tables whose columns hold a repository name, in the order the rename pass
// writes and logs them.
var RenameTables = []RenameTable{RenameTableIssues, RenameTablePullRequests, RenameTableClearedPullRequests, RenameTableProductionChecks,
<<<<<<< HEAD
	RenameTableRepoNotes, RenameTableMergeSnapshot, RenameTablePullRequestLinks, RenameTableOutbox, RenameTableCloseComments}
||||||| merged common ancestors
	RenameTableRepoNotes, RenameTableMergeSnapshot, RenameTablePullRequestLinks, RenameTableOutbox, RenameTableReviewAssignments,
	RenameTableCloseComments}
=======
	RenameTableRepoNotes, RenameTableMergeSnapshot, RenameTablePullRequestLinks, RenameTablePlanTasks,
	RenameTableOutbox, RenameTableReviewAssignments, RenameTableCloseComments}
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

// renamedPayloadKinds is each outbox kind whose payload names the repository of its pull request
// (its key repo, since migration 20261204192929), as the SQL list the rename's reads and writes
// name: a row of a kind of the release before names none, and means its issue's repository.
var renamedPayloadKinds = builtSQL("'" + strings.Join([]string{string(OutboxKindMergeQueueRead), string(OutboxKindMergeQueueRemoval),
	string(OutboxKindConflictConfirm), string(OutboxKindMergeForward),
	string(OutboxKindPullRequestLinkRead), string(OutboxKindPullRequestBranchRead), string(OutboxKindTaskPullRequestRead),
	string(OutboxKindStackedCarryRead)}, "', '") + "'")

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
// project when its record is (issues.project). A note or a plan without an issue row belongs to
// the project that prefixes its key. With keys nil, the pass logs how many rows of each table
// still name from. A pair can leave repository_renames only when those counts are zero.
func RenameCandidates(ctx context.Context, tx pgx.Tx, project, from string, keys []string) ([]RenameCandidate, error) {
	byIssue := map[string]*RenameCandidate{}
	for _, read := range []struct {
		table RenameTable
		sql   string
	}{
		{RenameTableIssues, `select key, repo, github_repo from issues
			where project = $1 and (lower(repo) = lower($2) or lower(github_repo) = lower($2) or lower(opened_for_repo) = lower($2))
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
		{RenameTablePlanTasks, `select t.issue, ''::text, ''::text from plan_tasks t left join issues i on i.key = t.issue
			where lower(t.work_repo) = lower($2) and ($3::text[] is null or t.issue = any($3))
			and (i.project = $1 or (i.key is null and starts_with(t.issue, $1 || '-')))`},
		{RenameTableOutbox, `select o.issue, o.payload->>'repo', ''::text from outbox o join issues i on i.key = o.issue
			where i.project = $1 and lower(o.payload->>'repo') = lower($2) and ($3::text[] is null or o.issue = any($3))
				and (o.kind in (` + string(renamedPayloadKinds) + `) or (o.kind = '` + string(OutboxKindAttestationRecord) + `' and exists (
					select 1 from pull_requests p where p.issue = o.issue and lower(p.repo) = lower($2)
						and p.number = (o.payload->>'pull_request')::integer)))`},
		{RenameTableCloseComments, `select c.issue, c.repo, ''::text from close_comments c join issues i on i.key = c.issue
			where i.project = $1 and lower(c.repo) = lower($2) and ($3::text[] is null or c.issue = any($3))`},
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
// AttestationsQueued counts new writes, not updates to the outbox rows already present.
type RenameWrite struct {
	Rows               map[RenameTable]int
	Deleted            []RenameCollision
	AttestationsQueued int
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
<<<<<<< HEAD
// its pull request links, its outbox rows that name a pull request and the comments its closes of
// task pull requests keyed (renameCloseComments).
||||||| merged common ancestors
// its pull request links, its outbox rows that name a pull request, its review assignment and the
// comments its closes of task pull requests keyed (renameCloseComments).
=======
// its pull request links, imported work, outbox rows that name a pull request, its review
// assignment and the comments its closes of task pull requests keyed (renameCloseComments).
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
		github_repo = case when lower(github_repo) = lower($2) then $3 else github_repo end,
		opened_for_repo = case when lower(opened_for_repo) = lower($2) then $3 else opened_for_repo end
		where key = $1 and (lower(repo) = lower($2) or lower(github_repo) = lower($2) or lower(opened_for_repo) = lower($2))`, issue, from, to)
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
	// A run whose pull request collided with another issue's must not take that issue's new name.
	renamed, republished, err := renamePullReferences(ctx, tx, issue, from, to, 0)
	if err != nil {
		return RenameWrite{}, err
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
		{RenameTablePlanTasks, "update plan_tasks set work_repo = $3 where issue = $1 and lower(work_repo) = lower($2)"},
		{RenameTableOutbox, `update outbox set payload = jsonb_set(payload, '{repo}', to_jsonb($3::text))
			where issue = $1 and kind in (` + string(renamedPayloadKinds) + `) and lower(payload->>'repo') = lower($2)`},
	} {
		tag, err := tx.Exec(ctx, write.sql, issue, from, to)
		if err != nil {
			return RenameWrite{}, fmt.Errorf("write %s over %s on the %s row of %s: %w", to, from, write.table, issue, err)
		}
		written.Rows[write.table] = int(tag.RowsAffected())
	}
	written.Rows[RenameTableOutbox] += renamed
	written.AttestationsQueued = republished
	moved, err := renameCloseComments(ctx, tx, issue, from, to)
	if err != nil {
		return RenameWrite{}, err
	}
	written.Rows[RenameTableCloseComments] = moved
	return written, nil
}

// renamePullReferences changes only pull requests found on the destination under this issue.
// A zero number selects all of them. A leased write must run again because its runner may
// already hold the old name. If no write covers the new name, replay the last publication.
func renamePullReferences(ctx context.Context, tx pgx.Tx, issue, from, to string, number int) (renamed, republished int, err error) {
	const pr = `lower(s.pr_repo) = lower($2) and s.pr_number in (select number from moved)`
	const given = `lower(s.given_pull_repo) = lower($2) and s.given_pull_number in (select number from moved)`
	launch := hasMovedAttestationPullSQL("s.attestation_pulls")
	const moved = `with moved as (
		select number from pull_requests where issue = $1 and lower(repo) = lower($3) and ($4::integer = 0 or number = $4)
	)`
	// Rewrite before checking coverage. If a finish wins the row lock, the next statement sees
	// no pending write. Otherwise the old lease's finish frees the rewritten row for a new claim.
	tag, err := tx.Exec(ctx, moved+`
	update outbox set payload = jsonb_set(payload, '{repo}', to_jsonb(lower($3))),
		lease_token = `+queueAgainLeaseSQL+`
	where issue = $1 and kind = $5 and lower(payload->>'repo') = lower($2)
		and payload->>'repo' <> lower($3)
		and (payload->>'pull_request')::integer in (select number from moved)`,
		issue, from, to, number, string(OutboxKindAttestationRecord))
	if err != nil {
		return 0, 0, fmt.Errorf("write %s over %s on the queued attestations of %s: %w", to, from, issue, err)
	}
	rows, err := tx.Query(ctx, moved+`, runs as (
		update step_starts s set
			pr_repo = case when `+pr+` then $3 else s.pr_repo end,
			given_pull_repo = case when `+given+` then $3 else s.given_pull_repo end,
			attestation_pulls = case when `+launch+` then `+renamedAttestationPullsSQL("s.attestation_pulls")+` else s.attestation_pulls end
		where s.issue = $1 and ((`+pr+`) or (`+given+`) or `+launch+`)
	), affected as materialized (
		select a.issue, a.generation, a.task, a.attester, a.position, a.task_block_id, a.attester_block_id,
			array(select (pull->>'pull_request')::integer from jsonb_array_elements(a.publication_pulls) as refs(pull)
				where `+movedAttestationPull+`) as numbers
		from task_attestations a where a.issue = $1 and lower($2) <> lower($3)
	), publications as (
		update task_attestations a set publication_pulls = `+renamedAttestationPullsSQL("a.publication_pulls")+`
		from affected b where cardinality(b.numbers) > 0
			and (a.issue, a.generation, a.task, a.attester, a.position, a.task_block_id, a.attester_block_id) =
				(b.issue, b.generation, b.task, b.attester, b.position, b.task_block_id, b.attester_block_id)
		returning a.*, b.numbers
	)
	select `+attestationReplayFields+`, republish.pulls
	from publications a `+currentAttestationTasks+`
	cross join lateral (
		select jsonb_agg(pull order by ord) as pulls
		from jsonb_array_elements(a.publication_pulls) with ordinality as refs(pull, ord)
		where pull->>'repo' = lower($3) and (pull->>'pull_request')::integer = any(a.numbers)
			and `+noQueuedAttestationPullSQL+`
	) republish
	where republish.pulls is not null
	order by a.generation, a.task, a.attester, a.position`, issue, from, to, number)
	if err != nil {
		return 0, 0, fmt.Errorf("write %s over %s on the saved pull request references of %s: %w", to, from, issue, err)
	}
	republished, err = NewStore().replayAttestationRows(ctx, tx, rows, false)
	if err != nil {
		return 0, 0, fmt.Errorf("read the attestations renamed from %s to %s on %s: %w", from, to, issue, err)
	}
	return int(tag.RowsAffected()), republished, nil
}

const movedAttestationPull = `lower(pull->>'repo') = lower($2) and (pull->>'pull_request')::integer in (select number from moved)`

func hasMovedAttestationPullSQL(column string) string {
	return `exists (select 1 from jsonb_array_elements(` + column + `) as refs(pull) where ` + movedAttestationPull + `)`
}

// Two saved names can become one after a rename. Keep the current read over a carried one, or
// the earlier entry in the publication list, which lists current heads before older heads.
func renamedAttestationPullsSQL(column string) string {
	return `(select jsonb_agg(pull order by ord) from (
		select distinct on (pull->>'repo', pull->>'pull_request') pull, ord
		from (
			select case when ` + movedAttestationPull + ` then jsonb_set(pull, '{repo}', to_jsonb(lower($3))) else pull end as pull, ord
			from jsonb_array_elements(` + column + `) with ordinality as refs(pull, ord)
		) renamed
		order by pull->>'repo', pull->>'pull_request', coalesce((pull->>'carried')::boolean, false), ord
	) unique_pulls)`
}
