package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestDependencyInheritanceWaitsForTheDesignationUnderEitherRepositoryName(t *testing.T) {
	for _, method := range []string{"replace links", "verify link"} {
		t.Run(method, func(t *testing.T) {
			ctx := testwait.Context(t)
			st := migratedStore(t)
			records := NewStore()
			const source, target = "ACME-1", "ACME-2"
			const previous, current = "acme/old-widgets", "acme/widgets"
			const number, githubID = 42, 9042
			incoming := PullRequestLink{Issue: target, Repo: current, Number: number}
			inTx(t, st, func(tx pgx.Tx) {
				for _, key := range []string{source, target} {
					must(t, writeIssue(ctx, tx, records, issueFixture(key)))
				}
				must(t, records.ReplacePullRequestLinks(ctx, tx, source, []PullRequestLink{{Issue: source, Repo: previous, Number: number}}))
				if method == "verify link" {
					must(t, records.ReplacePullRequestLinks(ctx, tx, target, []PullRequestLink{incoming}))
				}
			})

			designation, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			must(t, err)
			defer func() { _ = designation.Rollback(context.Background()) }()
			var holder int32
			must(t, designation.QueryRow(ctx, "select pg_backend_pid()").Scan(&holder))
			marked, err := records.MarkPullRequestMergeDependency(ctx, designation, source, previous, number, githubID)
			if err != nil || !marked {
				t.Fatalf("mark the source prerequisite in the open transaction: %t, %v", marked, err)
			}

			answered := make(chan error, 1)
			go func() {
				answered <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					if method == "verify link" {
						return records.ObserveLinkedPullRequestIdentity(ctx, tx, target, current, number, githubID)
					}
					return records.ReplacePullRequestLinks(ctx, tx, target, []PullRequestLink{incoming})
				})
			}()
			var early bool
			var earlyErr error
			testwait.Eventually(t, "inheritance to wait on the designation transaction", func() bool {
				select {
				case earlyErr = <-answered:
					early = true
					return true
				default:
					var waiting bool
					err := st.Pool().QueryRow(ctx, "select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))", holder).Scan(&waiting)
					return err == nil && waiting
				}
			})
			if early {
				t.Fatalf("alias inheritance finished before designation committed: %v", earlyErr)
			}
			must(t, designation.Commit(ctx))
			must(t, testwait.Receive(t, "inheritance after the designation commits", answered))
			inTx(t, st, func(tx pgx.Tx) {
				if method == "replace links" {
					markers, err := records.PullRequestMergeDependencies(ctx, tx, target)
					must(t, err)
					if len(markers) != 0 {
						t.Fatalf("name-only links inherited %v before GitHub identified the pull request", markers)
					}
					must(t, records.ObserveLinkedPullRequestIdentity(ctx, tx, target, current, number, githubID))
				}
				markers, err := records.PullRequestMergeDependencies(ctx, tx, target)
				must(t, err)
				if len(markers) != 1 || markers[0] != (PullRequestMergeDependency{Repo: current, Number: number}) {
					t.Fatalf("receiving issue markers = %+v, want %s#%d", markers, current, number)
				}
			})
		})
	}
}
