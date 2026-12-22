package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func (s *Postgres) Issue(ctx context.Context, tx pgx.Tx, key string) (*Issue, error) {
	issue, err := scanIssue(ctx, tx.QueryRow(ctx, string(issueByKeySQL), key))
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
// set back to todo (a done root a person re-admits, a parked child of a live tree), each done one
// that still holds a slot, which the next release of slots frees, and each done root whose closed
// tree admission reopened for its members (Issue.TreeReopenedEpoch), which the pass's live roots
// must hold for those members to stand in the line. The first two are the issues_live index's
// predicate (0062), and the last the issues_reopened_roots index's, so the read grows with the
// project's unfinished records, which admission's cap bounds, and never with the done records a
// project keeps for good; the third comes through the slots, which the cap bounds too.
func (s *Postgres) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(liveIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the live issues of project %s: %w", project, err)
	}
	return issues, nil
}

// PublicationIssues is every issue of project that Dispatch does not show as done, with each done
// root that an unfinished issue of its tree still names: the issues the daemon's boot publishes
// a design-gate verdict for, and the roots whose rows that verdict reads.
func (s *Postgres) PublicationIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	issues, err := queryIssues(ctx, tx, string(publicationIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list gate publication issues of project %s: %w", project, err)
	}
	return issues, nil
}

// ParentWait is when an issue began waiting for an open descendant.
type ParentWait struct {
	Issue string
	Since time.Time
}

func (s *Postgres) ParentWaits(ctx context.Context, tx pgx.Tx, project string) ([]ParentWait, error) {
	// Neither phase can have running steps (RunningOf). A repaired parent can still be
	// in phase done with status in_progress, outside the issues_live index.
	// Dispatch can still show a rejected park or close while its set-back waits to run.
	rows, err := tx.Query(ctx, `select key, close_wait->'childWaitSince' from issues
		where project = $1 and status <> all($2::text[])
			and (phase = $3 or (phase = $4 and close_wait->'reopenedParent' = 'true'::jsonb))
			and close_wait->>'childWaitSince' is not null
		order by key`, project, OutOfWorkflowStatuses, string(phase.Verifying), string(phase.Done))
	if err != nil {
		return nil, fmt.Errorf("list the parent waits of project %s: %w", project, err)
	}
	defer rows.Close()

	var waits []ParentWait
	for rows.Next() {
		var wait ParentWait
		if err := rows.Scan(&wait.Issue, &wait.Since); err != nil {
			return nil, fmt.Errorf("read the wait of %s for the controller: %w", wait.Issue, err)
		}
		waits = append(waits, wait)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the parent waits of project %s: %w", project, err)
	}
	return waits, nil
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
		issue, err := scanIssue(ctx, rows)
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
		issue, err := scanIssue(ctx, rows)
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

// handedOffRow is one run handedOffSQL lists at implementing, with the pull request identity the
// run stores. Either identity column missing means no pull request, as in scanRun.
type handedOffRow struct {
	HandedOff
	prRepo   *string
	prNumber *int
}

// HandedOffWithoutOpenOrMergedPullRequest is Store.HandedOffWithoutOpenOrMergedPullRequest.
// Its batched queries retain the stored task, run and pull request identities; standing comes from
// StandingOfTask, never the copy of the issue's phase or hold.
func (s *Postgres) HandedOffWithoutOpenOrMergedPullRequest(ctx context.Context, tx pgx.Tx, project string) ([]HandedOff, error) {
	const what = "in implementing with a recorded handoff and no open or merged pull request"
	rows, err := tx.Query(ctx, string(handedOffSQL), project, time.Time{})
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
	}
	defer rows.Close()
	var listed []handedOffRow
	var handedOff []HandedOff
	for rows.Next() {
		var taskScan planTaskScan
		var roles, keys []string
		var one handedOffRow
		after := append(taskScan.targets(), &one.Run.kind, &one.Run.place, &one.Run.starts,
			&one.prRepo, &one.prNumber, &one.Commit, &roles, &keys)
		issue, err := scanIssue(ctx, scanThen{row: rows, after: after})
		if err != nil {
			return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
		}
		task, err := taskScan.task()
		if err != nil {
			return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
		}
		// Only step places reach this read, so the task's retro/merge policy cannot change its
		// standing here. Use the same task-standing rule as the workflow and completion route.
		steps := make([]plan.Step, len(roles))
		for i, role := range roles {
			steps[i] = plan.Step{Role: role, Key: keys[i]}
		}
		if at, _ := StandingOfTask(*issue, task, plan.Line(steps, false)); at != phase.Implementing {
			continue
		}
		one.Issue, one.Run.task = *issue, task.ID
		listed = append(listed, one)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
	}
	if len(listed) == 0 {
		return nil, nil
	}
	keys := make([]string, len(listed))
	for at := range listed {
		keys[at] = listed[at].Issue.Key
	}
	keys = slices.Compact(keys)
	pulls, err := issueRows(ctx, tx, keys, issuesRead("read the pull request rows of", "read the pull request rows of", keys),
		"HandedOffWithoutOpenOrMergedPullRequest")
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
	}
	for at := range listed {
		one := &listed[at]
		var pr *PullRequest
		if one.prRepo != nil && one.prNumber != nil {
			candidates := pulls[one.Issue.Key]
			for i := range candidates {
				row := &candidates[i]
				if row.Number == *one.prNumber && strings.EqualFold(row.Repo, *one.prRepo) {
					pr = &row.PullRequest
					break
				}
			}
		}
		if !LetsImplementationMove(pr) {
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
		issue, err := scanIssue(ctx, rows)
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

// TreeIssuesOf is TreeIssues for each of trees, by tree key, in one statement whatever the number
// of trees. A tree with no recorded issue has no entry, and no trees reads nothing.
func (s *Postgres) TreeIssuesOf(ctx context.Context, tx pgx.Tx, trees []string) (map[string][]Issue, error) {
	if len(trees) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, string(treesIssuesSQL), trees)
	if err != nil {
		return nil, fmt.Errorf("list the issues of %d trees: %w", len(trees), err)
	}
	defer rows.Close()
	byTree := make(map[string][]Issue)
	for rows.Next() {
		issue, err := scanIssue(ctx, rows)
		if err != nil {
			return nil, fmt.Errorf("list the issues of %d trees: %w", len(trees), err)
		}
		byTree[issue.Tree] = append(byTree[issue.Tree], *issue)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the issues of %d trees: %w", len(trees), err)
	}
	return byTree, nil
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
