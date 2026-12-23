package api

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Under the test hooks each transaction of the comment relay (commentRelayWriters) shows its
// invocation's name in pg_stat_activity on each wait of its hold and on its transaction - the
// writer's prefix, the server's boot id and the invocation's seq, one full name for both - so a
// reader tells its wait from another caller's of the same owner hold on a pooled connection;
// without the hooks neither shows anything but the connection's own name, which is back once the
// write ends. Here a transaction holds, in turn, the list's owner and the attempt row, as a writer
// of this build and an earlier build's sender hold them. The writer's backend is read while it
// queues behind the holder, and again inside its transaction, just before its COMMIT
// (store.WithBeforeCommit).
func TestTheCommentRelaysTransactionsNameTheirWaitsAndTransactionsOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	const ownName = "relay-attempt-connection"
	for _, held := range []struct {
		name string
		take func(ctx context.Context, tx pgx.Tx, rig relayRig) error
	}{
		{"owner", func(ctx context.Context, tx pgx.Tx, rig relayRig) error {
			return store.LockOwner(ctx, tx, store.IssueOwner(rig.issue))
		}},
		{"attempt row", func(ctx context.Context, tx pgx.Tx, rig relayRig) error {
			_, err := tx.Exec(ctx, `select 1 from comment_deliveries where `+rig.attemptWhere()+` for no key update`, rig.post)
			return err
		}},
	} {
		for _, row := range commentRelayWriters {
			for _, hooks := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/hooks=%t", held.name, row.name, hooks), func(t *testing.T) {
					t.Parallel()
					rig := newRelayRig(t, "NAMED", relayMention)
					deps := rig.deps
					deps.TestHooksEnabled, deps.TestBootID = hooks, namedBoot
					call, pid := oneConnectionServer(t, deps)
					write := row.ready(t, call, rig)
					ctx := context.Background()
					if _, err := call.deps.Store.Pool.Exec(ctx, `select set_config('application_name', $1, false)`, ownName); err != nil {
						t.Fatalf("set the connection's own application_name: %v", err)
					}
					named := regexp.MustCompile(`^` + regexp.QuoteMeta(ownName) + `$`)
					if hooks {
						named = invocationName(row.prefix, namedBoot)
					}
					nameOf := func() (name string, queued bool) {
						if err := rig.database.Pool.QueryRow(ctx, `
							select application_name, cardinality(pg_blocking_pids(pid)) > 0 from pg_stat_activity where pid = $1
						`, pid).Scan(&name, &queued); err != nil {
							t.Errorf("read backend %d's application_name: %v", pid, err)
						}
						return name, queued
					}

					holder, err := rig.database.Pool.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the holder: %v", err)
					}
					defer holder.Rollback(ctx)
					if err := held.take(ctx, holder, rig); err != nil {
						t.Fatalf("hold the %s: %v", held.name, err)
					}
					// The commit step reads on the test's own pool: the writer's one connection is
					// the one it reads about.
					var committing []string
					writeCtx := store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error {
						name, _ := nameOf()
						committing = append(committing, name)
						return nil
					})
					answered := make(chan bool, 1)
					go func() { answered <- write(writeCtx) }()
					if wrote, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
						t.Fatalf("the writer answered (wrote %t) before it queued behind the held %s", wrote, held.name)
					}
					waiting := testwait.Until(t, fmt.Sprintf("backend %d's name while it queues behind the held %s", pid, held.name), nameOf)
					if err := holder.Rollback(ctx); err != nil {
						t.Fatalf("let the %s go: %v", held.name, err)
					}
					if !testwait.Receive(t, "the write once the holder ends", answered) {
						t.Fatal("the writer answered that it wrote nothing once the holder ended")
					}
					if !named.MatchString(waiting) {
						t.Errorf("with TestHooksEnabled=%t, backend %d waits for the held %s as %q, want %s", hooks, pid, held.name, waiting, named)
					}
					if len(committing) == 0 {
						t.Fatal("the write committed no transaction under its context's commit step")
					}
					for _, name := range committing {
						if name != waiting {
							t.Errorf("with TestHooksEnabled=%t, backend %d's transaction commits as %q, want the name it waited as, %q", hooks, pid, name, waiting)
						}
					}
					var afterPID uint32
					var after string
					if err := call.deps.Store.Pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('application_name')`).Scan(&afterPID, &after); err != nil {
						t.Fatalf("read the connection after the write: %v", err)
					}
					if afterPID != pid || after != ownName {
						t.Fatalf("after the write, backend %d's connection is named %q, want backend %d named %q", afterPID, after, pid, ownName)
					}
				})
			}
		}
	}
}
