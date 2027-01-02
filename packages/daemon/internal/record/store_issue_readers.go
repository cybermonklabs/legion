package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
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
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(issuesSQL))
	if err != nil {
		return nil, fmt.Errorf("list issues: %w", err)
	}
	return issues, nil
}

func (s *Postgres) ProjectIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(projectIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list issues: %w", err)
	}
	return issues, nil
}
func (s *Postgres) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(liveIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the live issues of project %s: %w", project, err)
	}
	return issues, nil
}

func (s *Postgres) PublicationIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(publicationIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list gate publication issues of project %s: %w", project, err)
	}
	return issues, nil
}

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

func (s *Postgres) AncestorsOf(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return []Issue{}, nil
	}
	issues, err := queryIssues(ctx, tx, string(ancestorsOfSQL), project, keys)
	if err != nil {
		return nil, fmt.Errorf("read the issues above %v of project %s: %w", keys, project, err)
	}
	return issues, nil
}

type dispatchDescendantsKey struct{}

type dispatchDescendants struct {
	source string
	keys   []string
}

// WithDispatchDescendants carries the descendants of source that a walk of Dispatch's children read
// in this fact, closed, parked and unrecorded ones included. RootsBeneath of source then also reaches
// the trees among them, and beneath them, that this daemon's records cannot chain to source, as
// beneath an intermediate it does not record.
func WithDispatchDescendants(ctx context.Context, source string, keys []string) context.Context {
	return context.WithValue(ctx, dispatchDescendantsKey{}, dispatchDescendants{source: source, keys: keys})
}

func dispatchDescendantsOf(ctx context.Context, key string) []string {
	if walked, ok := ctx.Value(dispatchDescendantsKey{}).(dispatchDescendants); ok && walked.source == key && walked.keys != nil {
		return walked.keys
	}
	return []string{}
}

func (s *Postgres) RootsBeneath(ctx context.Context, tx pgx.Tx, project, key string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(rootsBeneathSQL), project, key, dispatchDescendantsOf(ctx, key))
	if err != nil {
		return nil, fmt.Errorf("read the tree roots beneath %s of project %s: %w", key, project, err)
	}
	return issues, nil
}

func (s *Postgres) QueuedRootsUnder(ctx context.Context, tx pgx.Tx, key string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(queuedRootsUnderSQL), key)
	if err != nil {
		return nil, fmt.Errorf("list the queued roots whose chain holds %s: %w", key, err)
	}
	return issues, nil
}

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

func (s *Postgres) SlottedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(unfilledIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s with no repository: %w", project, err)
	}
	return issues, nil
}

func (s *Postgres) UnnamedIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	issues, err := queryIssues(ctx, tx, string(unnamedIssuesSQL), project)
	if err != nil {
		return nil, fmt.Errorf("list the issues of %s with no GitHub spelling of their repository: %w", project, err)
	}
	return issues, nil
}

type handedOffRow struct {
	HandedOff
	prRepo   *string
	prNumber *int
}

func (s *Postgres) HandedOffWithoutOpenOrMergedPullRequest(ctx context.Context, tx pgx.Tx, project string) ([]HandedOff, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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
		issue, err := scanIssue(scanThen{row: rows, after: after})
		if err != nil {
			return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
		}
		task, err := taskScan.task()
		if err != nil {
			return nil, fmt.Errorf("list the issues of %s %s: %w", project, what, err)
		}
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

type scanThen struct {
	row   scanner
	after []any
}

func (s scanThen) Scan(dest ...any) error {
	return s.row.Scan(append(dest, s.after...)...)
}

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
