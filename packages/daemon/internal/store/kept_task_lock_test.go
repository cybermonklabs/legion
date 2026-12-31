package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

// One pass admits LEGION-300 again, moves its status and asks what it and a second tree are owed. It holds the tree lock
// or, as the daemon's admission does, the lock of admission alone. The start of the earlier run writes its task at that
// moment, and one of its decisions has moved to the second tree. A third transaction holds the approval until both wait.
func TestATaskThatHoldsADecisionIsWrittenApartFromAPassOverItsRows(t *testing.T) {
	t.Parallel()
	const tree, child, other = "LEGION-300", "LEGION-301", "LEGION-302"
	const named, moved = "dispatch://LEGION-300/ask/named", "dispatch://LEGION-301/ask/moved"
	approval := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-300", Approved: 3, Latest: 4}
	confirmed := func(r *keptRig, d supervise.Delivery) supervise.Delivery {
		d.DeliveredAt, d.ConfirmedAt = r.at, r.at
		return d
	}
	for name, tc := range map[string]struct {
		approvalAlone, first bool
		write                func(r *keptRig, c supervise.Claim, d supervise.Delivery) error
	}{
		"the write that queues it": {first: true, write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			_, err := r.store.PutClaimAndDelivery(r.ctx, c, d)
			return err
		}},
		"its confirmation": {write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			return r.store.PutDelivery(r.ctx, c.Token, confirmed(r, d))
		}},
		"its confirmation, with its claim": {write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			_, err := r.store.PutClaimAndDelivery(r.ctx, c, confirmed(r, d))
			return err
		}},
		"the confirmation, with its claim, of a task that holds the approval alone": {approvalAlone: true, write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			_, err := r.store.PutClaimAndDelivery(r.ctx, c, confirmed(r, d))
			return err
		}},
		"its confirmation, once it names nothing any more": {write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			d.Kept = nil
			return r.store.PutDelivery(r.ctx, c.Token, confirmed(r, d))
		}},
		"the task that takes its place": {write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			d.ID = "outbox:2"
			return r.store.PutDelivery(r.ctx, c.Token, d)
		}},
		"its retirement": {write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			_, err := r.store.RetireDelivery(r.ctx, c, d.ID)
			return err
		}},
		"the retirement of a task that holds the approval alone": {approvalAlone: true, write: func(r *keptRig, c supervise.Claim, d supervise.Delivery) error {
			_, err := r.store.RetireDelivery(r.ctx, c, d.ID)
			return err
		}},
	} {
		for held, pass := range map[string]func(context.Context, TxPool, func(context.Context, pgx.Tx) error) error{
			"under the tree lock": func(ctx context.Context, pool TxPool, write func(context.Context, pgx.Tx) error) error {
				return TransactScoped(ctx, pool, "admit one tree again and read two", treelock.Exclusive(), write)
			},
			"of admission": TransactAdmission,
		} {
			t.Run(name+", against a pass "+held, func(t *testing.T) {
				t.Parallel()
				r := newKeptRig(t)
				r.issue(tree, tree)
				r.issue(other, other)
				r.issue(child, tree)
				r.exec(`insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version) values ($1, 'spec', $2, $3, $4)`,
					tree, approval.Artifact, approval.Approved, approval.Latest)
				kept := record.KeptDecisions{KeptApproval: approval}
				if !tc.approvalAlone {
					r.keep(tree, named, 0)
					r.keep(child, moved, 0)
					kept.Decisions = []record.DecisionMark{{Issue: tree, Ref: named, At: r.at}, {Issue: child, Ref: moved, At: r.at}}
				}
				encoded, err := json.Marshal(kept)
				if err != nil {
					t.Fatal(err)
				}
				architect := r.architect(tree)
				task := supervise.Delivery{ID: "outbox:1", Task: "a person decided", Generation: 1, QueuedAt: r.at, Kept: encoded}
				if !tc.first {
					if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, task); err != nil {
						t.Fatalf("queue the start's task: %v", err)
					}
				}
				r.issue(child, other)

				stop, err := r.store.Pool().BeginTx(r.ctx, pgx.TxOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = stop.Rollback(r.ctx) }()
				if _, err := stop.Exec(r.ctx, "select 1 from readmitted_approvals where issue = $1 for update", tree); err != nil {
					t.Fatalf("hold the approval: %v", err)
				}
				done := make(chan error, 2)
				for i, run := range []func() error{
					func() error {
						return pass(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
							records := record.NewStore()
							if err := records.KeepReadmittedApproval(ctx, tx, tree, approval); err != nil {
								return err
							}
							if _, err := tx.Exec(ctx, "update issues set status = 'todo' where key = $1", tree); err != nil {
								return err
							}
							for _, owed := range []string{tree, other} {
								if _, _, err := records.UnclaimedKept(ctx, tx, owed); err != nil {
									return err
								}
							}
							return nil
						})
					},
					func() error { return tc.write(r, architect, task) },
				} {
					go func() { done <- run() }()
					testwait.Eventually(t, []string{"the pass to wait", "the task write to wait"}[i], func() bool { return r.waiting() == i+1 })
				}
				if err := stop.Commit(r.ctx); err != nil {
					t.Fatalf("let the approval go: %v", err)
				}
				for range 2 {
					if err := testwait.Receive(t, "the pass and the task write to end", done); err != nil {
						t.Error(err)
					}
				}
			})
		}
	}
}

func TestATaskThatHoldsNothingDoesNotWaitForAPass(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	r.issue("LEGION-300", "LEGION-300")
	architect := r.architect("LEGION-300")
	task := supervise.Delivery{ID: "outbox:1", Task: "go on", Generation: 1, QueuedAt: r.at}
	if err := TransactKept(r.ctx, r.store.Pool(), "a long pass", func(context.Context, pgx.Tx) error {
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		defer cancel()
		if err := r.store.PutDelivery(ctx, architect.Token, task); err != nil {
			return err
		}
		task.DeliveredAt, task.ConfirmedAt = r.at, r.at
		if _, err := r.store.PutClaimAndDelivery(ctx, architect, task); err != nil {
			return err
		}
		_, err := r.store.RetireDelivery(ctx, architect, task.ID)
		return err
	}); err != nil {
		t.Fatalf("write a task that holds nothing during a pass: %v", err)
	}
}

// The start has told what its task named, so its claim holds nothing. A write that takes the task back and whose commit
// was not answered could still give the claim its hold again.
func TestATaskThatToldWhatItNamedIsRetiredApartFromAPass(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	architect, task := r.namedTask("LEGION-300")
	task.DeliveredAt, task.ConfirmedAt = r.at, r.at
	if err := r.store.PutDelivery(r.ctx, architect.Token, task); err != nil {
		t.Fatalf("confirm the start's task: %v", err)
	}
	retired := make(chan error, 1)
	if err := TransactAdmission(r.ctx, r.store.Pool(), func(context.Context, pgx.Tx) error {
		go func() {
			_, err := r.store.RetireDelivery(r.ctx, architect, task.ID)
			retired <- err
		}()
		testwait.Eventually(t, "the retirement to wait for the pass, or to end", func() bool { return len(retired) == 1 || r.waiting() == 1 })
		if len(retired) == 1 {
			t.Error("the retirement ended during the pass")
		}
		return nil
	}); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if err := testwait.Receive(t, "the retirement to end", retired); err != nil {
		t.Fatalf("retire the task: %v", err)
	}
}

func TestATaskWriteThatAPassOutlastsLandsAfterIt(t *testing.T) {
	t.Parallel()
	const ref = "dispatch://LEGION-300/ask/1"
	r := newKeptRig(t)
	architect, task := r.namedTask("LEGION-300")
	task.DeliveredAt, task.ConfirmedAt = r.at, r.at
	if err := TransactAdmission(r.ctx, r.store.Pool(), func(context.Context, pgx.Tx) error {
		bounded, cancel := context.WithTimeout(r.ctx, time.Second)
		defer cancel()
		if err := r.store.PutDelivery(bounded, architect.Token, task); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the confirmation during a longer pass ended with %v, want its own time limit", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if stands, _, heldBy, _ := r.row(ref); !stands || heldBy != string(architect.Token) {
		t.Fatalf("after the write that ran out of time the decision stands %t, held by %q, want it held by the start", stands, heldBy)
	}
	if err := r.store.PutDelivery(r.ctx, architect.Token, task); err != nil {
		t.Fatalf("write the confirmation again after the pass: %v", err)
	}
	if stands, _, _, _ := r.row(ref); stands {
		t.Fatal("the decision is still owed after its confirmation")
	}
}

func (r *keptRig) namedTask(tree string) (supervise.Claim, supervise.Delivery) {
	r.t.Helper()
	ref := "dispatch://" + tree + "/ask/1"
	r.issue(tree, tree)
	r.keep(tree, ref, 0)
	architect, task := r.architect(tree), r.task("outbox:1", tree, ref)
	if _, err := r.store.PutClaimAndDelivery(r.ctx, architect, task); err != nil {
		r.t.Fatalf("queue the start's task: %v", err)
	}
	return architect, task
}

func (r *keptRig) waiting() int {
	var blocked int
	if err := r.store.Pool().QueryRow(r.ctx, lockwaittest.CountWaiting).Scan(&blocked); err != nil {
		return -1
	}
	return blocked + r.store.Pool().FactGateWaiting()
}
