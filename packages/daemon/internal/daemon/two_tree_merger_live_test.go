//go:build e2e

package daemon

import (
	"context"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/jackc/pgx/v5"
)

func (r *lateCompletionLive) mergerCompletionOwed() bool {
	var owed bool
	if err := r.st.Pool().QueryRow(context.Background(), `select merger_completion_owed from issues where key = $1`, r.key).Scan(&owed); err != nil {
		r.t.Fatal(err)
	}
	return owed
}

func (r *lateCompletionLive) mergerReceipt(commit string) (uint64, int64) {
	var generation uint64
	var entry int64
	err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		generation, entry, err = record.ReadMergerCompletion(ctx, tx, r.key, r.token(claim.RoleMerger), commit)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return generation, entry
}

func (r *lateCompletionLive) unrelatedTasks() string {
	ctx := context.Background()
	query := `select to_jsonb(i)::text from issues i where i.key = $1`
	var tasks bool
	if err := r.st.Pool().QueryRow(ctx, `select to_regclass('plan_tasks') is not null`).Scan(&tasks); err != nil {
		r.t.Fatal(err)
	}
	if tasks {
		query += ` union all select * from (select to_jsonb(t)::text from plan_tasks t where t.issue = $1 order by t.generation, t.task) tasks`
	}
	rows, err := r.st.Pool().Query(ctx, query, r.unrelatedKey)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			r.t.Fatal(err)
		}
		kept = append(kept, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	if len(kept) == 0 {
		r.t.Fatalf("unrelated-task-not-moved: the store holds no record of unrelated issue %s", r.unrelatedKey)
	}
	return strings.Join(kept, "\n")
}
