package architecture

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
)

// Pushed marks each enabled source on repo at branch as owed a read, due at once, in tx, its
// caller's transaction, and answers start, which wakes this process's reads. It starts nothing
// itself. The caller runs start only once tx has committed, so a mark that did not commit reads
// nothing, and a mark that committed leaves the source owed to a claim of any process until a read's
// answer covers it: a process that stops before start runs leaves the source to the next process.
// start returns without waiting for the read, and a start run once the importer has begun to close
// (Close) reads nothing and logs so (Wake).
//
// The caller owns the claim of the push's delivery and the fence of the intake's hold: delivery
// claims the push's hand-off in tx and begins tx with duty.BeginFenced, so a delivery the intake
// receives again marks nothing and reads GitHub nothing, and a process whose hold another process
// has since taken writes nothing.
//
// The mark clears a retry time GitHub's failure set and keeps the count of failed reads: main reads
// a source at each push, so a push in a backoff waits for nothing, and a read that fails again backs
// off from where the backoff was.
//
// An importer with no GitHub App (HasApp false), and a push that reaches no enabled source, mark
// nothing and answer a nil start.
func (i *Importer) Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (start func(), err error) {
	if !i.HasApp() {
		return nil, nil
	}
	marked, err := markDue(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	if marked == 0 {
		return nil, nil
	}
	return i.Wake, nil
}

// markDue marks each enabled source on repo at branch as owed a read in tx and answers how many it
// marked. It locks the rows in one order, so marks of one push in two transactions do not deadlock.
func markDue(ctx context.Context, tx pgx.Tx, repo, branch string) (int64, error) {
	tag, err := tx.Exec(ctx, `
		with locked as materialized (
			select project_key, id from architecture_sources
			where enabled and lower(repo) = lower($1) and branch = $2
			order by project_key, id
			for update
		)
		update architecture_sources s
		set read_owed_at = coalesce(s.read_owed_at, now()), read_marks = s.read_marks + 1, read_retry_at = null
		from locked where s.project_key = locked.project_key and s.id = locked.id
	`, repo, branch)
	if err != nil {
		return 0, fmt.Errorf("mark the architecture sources on %s at branch %s for the next import: %w",
			githubapp.ShownBody(repo), githubapp.ShownBody(branch), err)
	}
	return tag.RowsAffected(), nil
}
