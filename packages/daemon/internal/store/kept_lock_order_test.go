package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type write func(context.Context, pgx.Tx) error

// meet runs first and then second, each up to its wait behind the rows that stop locks, and lets both go.
func (r *keptRig) meet(stop string, first, second write) {
	r.t.Helper()
	held, err := r.store.Pool().BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = held.Rollback(r.ctx) }()
	if _, err := held.Exec(r.ctx, stop); err != nil {
		r.t.Fatalf("%s: %v", stop, err)
	}
	done := make(chan error, 2)
	for waiting, run := range []write{first, second} {
		go func() {
			done <- Transact(r.ctx, r.store.Pool(), run)
		}()
		testwait.Eventually(r.t, fmt.Sprintf("transaction %d of 2 to wait", waiting+1), func() bool {
			var blocked int
			err := r.store.Pool().QueryRow(r.ctx, `select count(*) from pg_stat_activity
				where datname = current_database() and `+lockwaittest.Waiting).Scan(&blocked)
			return err == nil && blocked == waiting+1
		})
	}
	if err := held.Commit(r.ctx); err != nil {
		r.t.Fatalf("let the rows go: %v", err)
	}
	for range 2 {
		if err := testwait.Receive(r.t, "both transactions to end", done); err != nil {
			r.t.Error(err)
		}
	}
}

// Each case stops two transactions at the approval of LEGION-300, in an order in which each would then need what the
// other holds if one of them took the approval before a decision.
func TestNoTransactionTakesAKeptApprovalBeforeADecision(t *testing.T) {
	t.Parallel()
	const tree, child, other, third = "LEGION-300", "LEGION-301", "LEGION-302", "LEGION-303"
	const named, held, moved = "dispatch://LEGION-300/ask/named", "dispatch://LEGION-300/ask/held", "dispatch://LEGION-300/ask/moved"
	approval := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-300", Approved: 3, Latest: 4}
	delivery := func(r *keptRig, id string, issue, ref string) supervise.Delivery {
		d := r.task(id, issue, ref)
		var kept record.KeptDecisions
		if err := json.Unmarshal(d.Kept, &kept); err != nil {
			r.t.Fatal(err)
		}
		kept.KeptApproval = approval
		encoded, err := json.Marshal(kept)
		if err != nil {
			r.t.Fatal(err)
		}
		d.Kept = encoded
		return d
	}
	catchUp := func(ctx context.Context, tx pgx.Tx, trees []string) error {
		for _, owed := range trees {
			if _, _, err := record.NewStore().UnclaimedKept(ctx, tx, owed); err != nil {
				return err
			}
		}
		return nil
	}
	catchUpBoth := func(ctx context.Context, tx pgx.Tx, trees []string, err error) error {
		if err == nil && len(trees) != 2 {
			err = fmt.Errorf("the release names %q, want two trees", trees)
		}
		if err != nil {
			return err
		}
		return catchUp(ctx, tx, trees)
	}
	leaves := func(r *keptRig) write {
		r.issue(other, other)
		r.issue(child, tree)
		r.keep(child, held, 0)
		architect, d := r.architect(tree), delivery(r, "outbox:1", child, held)
		if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
			r.t.Fatalf("queue the start's task: %v", err)
		}
		r.issue(child, other)
		return func(ctx context.Context, tx pgx.Tx) error { return tellKeptDecisions(ctx, tx, architect.Token, d.ID) }
	}
	unread := func(r *keptRig, issue, ref string, trees ...string) write {
		return func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if err := records.ReleaseNoticeClaims(ctx, tx, tree, 999, record.KeptDecisions{Decisions: []record.DecisionMark{{Issue: issue, Ref: ref, At: r.at}}}); err != nil {
				return err
			}
			return catchUp(ctx, tx, append([]string{tree}, trees...))
		}
	}
	for name, arrange := range map[string]func(*keptRig) (first, second write){
		"a message that nobody read, then the confirmation of a start": func(r *keptRig) (first, second write) {
			r.keep(tree, named, 0)
			r.keep(tree, held, 0)
			architect, d := r.architect(tree), delivery(r, "outbox:1", tree, held)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
				r.t.Fatalf("queue the start's task: %v", err)
			}
			return unread(r, tree, named), func(ctx context.Context, tx pgx.Tx) error {
				return tellKeptDecisions(ctx, tx, architect.Token, d.ID)
			}
		},
		"the confirmation of a start, then a message that names a decision whose issue left the start's tree": func(r *keptRig) (first, second write) {
			return leaves(r), unread(r, child, held)
		},
		"a start's next delivery, then a message that names a decision of that delivery": func(r *keptRig) (first, second write) {
			r.keep(tree, named, 0)
			r.keep(tree, held, 0)
			architect, d := r.architect(tree), delivery(r, "outbox:1", tree, held)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
				r.t.Fatalf("queue the start's task: %v", err)
			}
			next := delivery(r, "outbox:2", tree, named)
			return func(ctx context.Context, tx pgx.Tx) error {
				return holdKeptDecisions(ctx, tx, architect.Token, next.ID, next.Kept)
			}, unread(r, tree, named)
		},
		"a message handed over that claimed decisions of two trees, then the confirmation of a start": func(r *keptRig) (first, second write) {
			confirm, row := leaves(r), r.startRow(tree)
			r.keep(tree, named, row)
			r.keep(other, moved, row)
			return func(ctx context.Context, tx pgx.Tx) error {
				trees, err := record.NewStore().ReleaseKeptClaims(ctx, tx, row)
				return catchUpBoth(ctx, tx, trees, err)
			}, confirm
		},
		"a task that held decisions of two trees it left, then the confirmation of a start": func(r *keptRig) (first, second write) {
			confirm := leaves(r)
			r.issue(third, third)
			r.keep(tree, named, 0)
			r.keep(other, moved, 0)
			holder := r.architect(third)
			r.exec(`update parked_decisions set held_by_claim = $1, held_by_delivery = 'outbox:3' where ref in ($2, $3)`, string(holder.Token), named, moved)
			return func(ctx context.Context, tx pgx.Tx) error {
				trees, err := record.NewStore().ReleaseHeldDecisions(ctx, tx, holder.Token, "outbox:3",
					[]record.DecisionMark{{Issue: tree, Ref: named, At: r.at}, {Issue: other, Ref: moved, At: r.at}})
				return catchUpBoth(ctx, tx, trees, err)
			}, confirm
		},
		"a message that ended after it was told, over two trees, then the confirmation of a start": func(r *keptRig) (first, second write) {
			confirm := leaves(r)
			return unread(r, child, held, other), confirm
		},
		"an admission that keeps the approval, then the confirmation of a start": func(r *keptRig) (first, second write) {
			r.keep(tree, held, 0)
			architect, d := r.architect(tree), delivery(r, "outbox:1", tree, held)
			if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
				r.t.Fatalf("queue the start's task: %v", err)
			}
			return func(ctx context.Context, tx pgx.Tx) error {
				if err := record.NewStore().KeepReadmittedApproval(ctx, tx, tree, approval); err != nil {
					return err
				}
				return catchUp(ctx, tx, []string{tree})
			}, func(ctx context.Context, tx pgx.Tx) error { return tellKeptDecisions(ctx, tx, architect.Token, d.ID) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newKeptRig(t)
			r.issue(tree, tree)
			r.exec(`insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version) values ($1, 'spec', $2, $3, $4)`,
				tree, approval.Artifact, approval.Approved, approval.Latest)
			first, second := arrange(r)
			r.meet("select 1 from readmitted_approvals where issue = '"+tree+"' for update", first, second)
		})
	}
}

// The copy of a message takes its claims over under no tree lock, so it can meet the end of a message that names the
// same decisions. The rows stand in the table in the order opposite to that of their refs.
func TestAMoveOfClaimsLocksItsDecisionsInOrder(t *testing.T) {
	t.Parallel()
	const tree, first, last = "LEGION-300", "dispatch://LEGION-300/ask/a", "dispatch://LEGION-300/ask/b"
	r := newKeptRig(t)
	r.issue(tree, tree)
	from, to := r.startRow(tree), r.startRow(tree)
	r.keep(tree, last, from)
	r.keep(tree, first, from)
	named := record.KeptDecisions{Decisions: []record.DecisionMark{{Issue: tree, Ref: last, At: r.at}, {Issue: tree, Ref: first, At: r.at}}}
	r.meet("select 1 from parked_decisions where ref = '"+first+"' for update", func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ReleaseNoticeClaims(ctx, tx, tree, 999, named)
	}, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().MoveKeptClaims(ctx, tx, from, to)
	})
	for _, ref := range []string{first, last} {
		if _, claimedBy, _, _ := r.row(ref); claimedBy != to {
			t.Errorf("%s is claimed by outbox row %d, want the copy %d", ref, claimedBy, to)
		}
	}
}
