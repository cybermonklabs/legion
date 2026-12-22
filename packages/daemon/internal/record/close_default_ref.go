package record

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// CloseDefaultRef is the default-branch ref one ancestry comparison used: its canonical
// repository, the tip GitHub showed, and the daemon's count of processed movements of that ref,
// read before the tip.
type CloseDefaultRef struct {
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	Tip      string `json:"tip"`
	Revision int64  `json:"revision"`
}

// CloseTaskHeadProof is one positive comparison: Head is on the default branch at Ref.
type CloseTaskHeadProof struct {
	Head CloseTaskHead   `json:"head"`
	Ref  CloseDefaultRef `json:"ref"`
}

// CloseRefRepository uses the same repository key for a push and for a task's own pull request.
func CloseRefRepository(name string, renames ghrepo.Renames) string {
	repo, err := ghrepo.Parse("the close ancestry repository", name)
	if err != nil {
		return ""
	}
	if to, moved := renames.MovedTo(repo); moved {
		repo = to
	}
	return strings.ToLower(repo.String())
}

// DefaultRefRevision is the ref's count of processed movements, zero where no read observed it.
func DefaultRefRevision(ctx context.Context, tx pgx.Tx, repo, branch string) (int64, error) {
	var revision int64
	err := tx.QueryRow(ctx, `select coalesce((select revision from close_default_refs
		where repo = $1 and branch = $2), 0)`, repo, branch).Scan(&revision)
	return revision, err
}

// ObserveDefaultRef is DefaultRefRevision for a reader about to read the ref's tip. It starts
// counting the ref's movements, so only refs an ancestry read used get a row.
func ObserveDefaultRef(ctx context.Context, tx pgx.Tx, repo, branch string) (int64, error) {
	var revision int64
	var err error
	// A reader that loses the race to add the row sees nothing in this statement's snapshot,
	// and reads the row the winner committed in the next.
	for range 2 {
		err = tx.QueryRow(ctx, `with added as (insert into close_default_refs (repo, branch, revision) values ($1, $2, 1)
			on conflict (repo, branch) do nothing returning revision)
			select revision from added union all select revision from close_default_refs where repo = $1 and branch = $2
			limit 1`, repo, branch).Scan(&revision)
		if !errors.Is(err, pgx.ErrNoRows) {
			break
		}
	}
	return revision, err
}

// AdvanceDefaultRef counts one processed movement of an observed ref, a move back to an earlier
// tip too. The push's fact transaction serializes it with proof acceptance, which compares the
// count its reader observed before it read the tip.
func AdvanceDefaultRef(ctx context.Context, tx pgx.Tx, repo, branch string) error {
	_, err := tx.Exec(ctx, `update close_default_refs set revision = revision + 1 where repo = $1 and branch = $2`, repo, branch)
	return err
}

// CurrentTaskHeads keeps the head of each proof whose ref has not moved since its comparison.
// Stale says a proof was dropped because the daemon processed a push of its ref after the read
// began. A proof that names another ref than its head's default branch counts for nothing.
func CurrentTaskHeads(ctx context.Context, tx pgx.Tx, proofs []CloseTaskHeadProof) (heads []CloseTaskHead, stale bool, err error) {
	revisions := map[CloseDefaultRef]int64{}
	for _, proof := range proofs {
		head, ref := proof.Head, proof.Ref
		if !head.Complete() || ref.Repo != head.Repo || ref.Branch != head.DefaultBranch || ref.Tip == "" {
			continue
		}
		key := CloseDefaultRef{Repo: ref.Repo, Branch: ref.Branch}
		current, read := revisions[key]
		if !read {
			if current, err = DefaultRefRevision(ctx, tx, ref.Repo, ref.Branch); err != nil {
				return nil, false, err
			}
			revisions[key] = current
		}
		if ref.Revision != current {
			stale = true
			continue
		}
		heads = append(heads, head)
	}
	return heads, stale, nil
}

// TaskHeadWaitKey names one task's own pull request at one head in one run of issue: the key of
// the one notice that tells the architect it holds the close.
func TaskHeadWaitKey(issue Issue, head CloseTaskHead) string {
	return fmt.Sprintf("%q/%d/%q/%q/%d/%q", issue.Key, issue.Generation, head.Task, head.Repo, head.Number, head.Head)
}

// VerifyingTaskHeadsOnBase names the verifying issues with an open-head wait or positive proof
// for this default branch. A push can change either, even when a task targets another branch.
func VerifyingTaskHeadsOnBase(ctx context.Context, tx pgx.Tx, repo, branch string, aliases []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select i.key from issues i left join close_reads c on c.issue = i.key
		where i.phase = 'verifying' and i.default_branch = $1
		and (lower(i.repo) = any($2) or lower(i.github_repo) = any($2))
		and (i.close_wait ? 'unmergedTaskHeads' or c.answer ? 'task_heads_on_default')
		order by i.key`, branch, aliases)
	if err != nil {
		return nil, fmt.Errorf("read verifying task heads on %s's %s: %w", repo, branch, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ForgetTaskHeadProofs drops the task-head proofs of issue's stored read, which a push of the
// default branch can make stale.
func ForgetTaskHeadProofs(ctx context.Context, tx pgx.Tx, issue string) error {
	_, err := tx.Exec(ctx, `update close_reads set answer = answer - 'task_heads_on_default'
		where issue = $1 and answer ? 'task_heads_on_default'`, issue)
	return err
}
