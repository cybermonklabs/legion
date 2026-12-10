package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func (s *Postgres) Issue(ctx context.Context, tx pgx.Tx, key string) (*Issue, error) {
	issue, err := scanIssue(tx.QueryRow(ctx, string(issueByKeySQL), key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read issue %s: %w", key, err)
	}
	return issue, nil
}

func (s *Postgres) Issues(ctx context.Context, tx pgx.Tx) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(issuesSQL))
	if err != nil {
		return nil, fmt.Errorf("list issues: %w", err)
	}
	return issues, nil
}

// LiveIssues is every record of project that is not finished, by key: each not in phase done, each
// set back to todo (a done root a person re-admits, a parked child of a live tree), and each done
// one that still holds a slot, which the next release of slots frees. The first two are the
// issues_live index's predicate (0062), so the read grows with the project's unfinished records,
// which admission's cap bounds, and never with the done records a project keeps for good; the
// last comes through the slots, which the cap bounds too.
func (s *Postgres) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(liveIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the live issues of project %s: %w", project, err)
	}
	return issues, nil
}

// IssuesOf is the record of each of keys that is an issue of project, by key; a key with no record
// is left out. No keys read nothing.
func (s *Postgres) IssuesOf(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]Issue, error) {
	if len(keys) == 0 {
		return []Issue{}, nil
	}
	issues, err := queryIssues(ctx, tx, string(issuesOfSQL), project, keys)
	if err != nil {
		return nil, fmt.Errorf("read issues %v of project %s: %w", keys, project, err)
	}
	return issues, nil
}

// IssuesByKey is the record of each of keys, whatever its project, by key; a key with no record is
// left out. No keys read nothing.
func (s *Postgres) IssuesByKey(ctx context.Context, tx pgx.Tx, keys []string) ([]Issue, error) {
	if len(keys) == 0 {
		return []Issue{}, nil
	}
	issues, err := queryIssues(ctx, tx, string(issuesByKeySQL), keys)
	if err != nil {
		return nil, fmt.Errorf("read issues %v: %w", keys, err)
	}
	return issues, nil
}

// AncestorsOf is the record of each of keys and of every issue above it on the chain of recorded
// parents, by key order, for the issues of project; a key with no record contributes nothing. No
// keys read nothing.
//
// The chain is walked in the database, in one query whatever its depth, because its callers walk
// it under the one fact lock every fact takes (intake.ApplyFact): a read per step would cost a
// round trip per level on every pass (the pass rule on admit's Admission.Apply). The walk carries
// only the key and the parent, and the records are read once at the end; `union` is what ends it,
// since a chain that loops back on itself derives nothing new on its second turn.
func (s *Postgres) AncestorsOf(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]Issue, error) {
	if len(keys) == 0 {
		return []Issue{}, nil
	}
	issues, err := queryIssues(ctx, tx, string(ancestorsOfSQL), project, keys)
	if err != nil {
		return nil, fmt.Errorf("read the issues above %v of project %s: %w", keys, project, err)
	}
	return issues, nil
}

func (s *Postgres) QueuedRootsUnder(ctx context.Context, tx pgx.Tx, key string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(queuedRootsUnderSQL), key)
	if err != nil {
		return nil, fmt.Errorf("list the queued roots whose chain holds %s: %w", key, err)
	}
	return issues, nil
}

// queryIssues is every issue record query selects with args, in its order.
func queryIssues(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]Issue, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []Issue{}
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		issues = append(issues, *issue)
	}
	return issues, rows.Err()
}

// SlottedIssues is the record of each issue of project that holds an admission slot, in slot order
// (index, then issue), in one read: what admission judges when it releases the slots a fact has
// finished with (admit's releaseSlots), on every pass (the pass rule on admit's Admission.Apply)
// and under the one fact lock. The slots table is shared by every project's daemon, so another
// project's slot is left out here rather than by the caller, and no issue of another project, and
// no issue holding no slot, is read at all. It selects issueColumns itself, so it reads every
// column scanIssue scans: the slots join is a derived table whose columns are renamed, so no
// column of issueColumns is ambiguous.
func (s *Postgres) SlottedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	rows, err := tx.Query(ctx, string(slottedIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the slotted issues of project %s: %w", project, err)
	}
	defer rows.Close()
	issues := []Issue{}
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, fmt.Errorf("read a slotted issue of project %s: %w", project, err)
		}
		issues = append(issues, *issue)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the slotted issues of project %s: %w", project, err)
	}
	return issues, nil
}

func (s *Postgres) UnfilledIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(unfilledIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s with no repository: %w", project, err)
	}
	return issues, nil
}

func (s *Postgres) UnnamedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(unnamedIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s with no GitHub spelling of their repository: %w", project, err)
	}
	return issues, nil
}

// handedOffRow is one row of handedOffSQL: the issue handed off, and the branch whose pull requests
// it waits for ("" for every pull request of the issue).
type handedOffRow struct {
	HandedOff
	branch string
}

// HandedOffWithoutOpenOrMergedPullRequest is Store.HandedOffWithoutOpenOrMergedPullRequest
// (handedOffSQL). The implementer's row now is the first of its rows in phaseRowNowOrder.
func (s *Postgres) HandedOffWithoutOpenOrMergedPullRequest(ctx context.Context, tx pgx.Tx, project string) ([]HandedOff, error) {
	const what = "in implementing with a recorded handoff and no open or merged pull request"
	rows, err := tx.Query(ctx, string(handedOffSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
	}
	listed, err := pgx.AppendRows([]handedOffRow(nil), rows, func(row pgx.CollectableRow) (handedOffRow, error) {
		var one handedOffRow
		issue, err := scanIssue(scanThen{row: row, after: []any{&one.Commit, &one.Task, &one.branch}})
		if err != nil {
			return handedOffRow{}, err
		}
		one.Issue = *issue
		return one, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
	}
	keys := make([]string, len(listed))
	for at, one := range listed {
		keys[at] = one.Issue.Key
	}
	pulls, err := s.TaskPullRequestRowsOf(ctx, tx, slices.Compact(keys))
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
	}
	var handedOff []HandedOff
	for _, one := range listed {
		if !slices.ContainsFunc(pulls[one.Issue.Key], func(pr PullRequest) bool {
			return (one.branch == "" || pr.Branch == one.branch) && LetsImplementationMove(&pr)
		}) {
			handedOff = append(handedOff, one.HandedOff)
		}
	}
	return handedOff, nil
}

// scanThen is row with after scanned from the columns that follow the ones a Scan names.
type scanThen struct {
	row   scanner
	after []any
}

func (s scanThen) Scan(dest ...any) error {
	return s.row.Scan(append(dest, s.after...)...)
}

// TreeMembersRun takes the workflow's statuses and the two phases from their one statement
// (OutOfWorkflowStatuses, InWorkflow's phase.Done, phase.Admitted) as parameters rather than
// spelling them into the select.
func (s *Postgres) TreeMembersRun(ctx context.Context, tx pgx.Tx, tree string) (bool, error) {
	var run bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues
		where tree = $1 and key <> $1 and phase <> $2 and phase <> $3 and status <> all($4::text[]))`,
		tree, string(phase.Admitted), string(phase.Done), OutOfWorkflowStatuses).Scan(&run); err != nil {
		return false, fmt.Errorf("read whether a member of %s stands past admitted in the workflow: %w", tree, err)
	}
	return run, nil
}

func (s *Postgres) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]Issue, error) {
	rows, err := tx.Query(ctx, string(treeIssuesSQL), tree)
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s: %w", tree, err)
	}
	defer rows.Close()
	issues := []Issue{}
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, fmt.Errorf("list the issues of %s: %w", tree, err)
		}
		issues = append(issues, *issue)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the issues of %s: %w", tree, err)
	}
	return issues, nil
}

// RepoNote is what the daemon last said on a Dispatch issue about its repository: the resolved
// repository the issue showed then ("" for none) and the note posted, so an event that resolves the
// same way posts nothing again.
type RepoNote struct {
	Issue        string
	ResolvedRepo string
	Note         string
	PostedAt     time.Time
}

func (s *Postgres) RepoNote(ctx context.Context, tx pgx.Tx, issue string) (*RepoNote, error) {
	var note RepoNote
	err := tx.QueryRow(ctx, "select issue, resolved_repo, note, posted_at from repo_notes where issue = $1", issue).
		Scan(&note.Issue, &note.ResolvedRepo, &note.Note, &note.PostedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the repository note of %s: %w", issue, err)
	}
	return &note, nil
}
