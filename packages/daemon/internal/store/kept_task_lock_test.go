package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// One pass admits LEGION-300 again, moves its status and asks what it and a second tree are owed. It holds the tree lock
// or, as the daemon's admission does, the lock of admission alone. The start of the earlier run writes its task at that
// moment, and one of its decisions has moved to the second tree. A third transaction holds the approval until both wait.
func TestATaskThatHoldsADecisionIsWrittenApartFromAPassOverItsRows(t *testing.T) {
	t.Parallel()
	const tree, child, other = "LEGION-300", "LEGION-301", "LEGION-302"
	const named, moved = "dispatch://LEGION-300/ask/named", "dispatch://LEGION-301/ask/moved"
	approval := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-300", Approved: 3, Latest: 4}
	for name, tc := range map[string]struct {
		approvalAlone, first bool
	}{
		"the write that queues it":         {first: true},
		"its confirmation":                 {},
		"its confirmation, with its claim": {},
		"the confirmation, with its claim, of a task that holds the approval alone": {approvalAlone: true},
		"its confirmation, once it names nothing any more":                          {},
		"the task that takes its place":                                             {},
		"its retirement":                                                            {},
		"the retirement of a task that holds the approval alone":                    {approvalAlone: true},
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
				_, err := json.Marshal(kept)
				if err != nil {
					t.Fatal(err)
				}
				_ = r.architect(tree)
				if !tc.first {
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
	_ = r.architect("LEGION-300")
}

// The start has told what its task named, so its claim holds nothing. A write that takes the task back and whose commit
// was not answered could still give the claim its hold again.
func TestATaskThatToldWhatItNamedIsRetiredApartFromAPass(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	_, task := r.namedTask("LEGION-300")
	task.DeliveredAt, task.ConfirmedAt = r.at, r.at
	retired := make(chan error, 1)
	if err := TransactAdmission(r.ctx, r.store.Pool(), func(context.Context, pgx.Tx) error {
		go func() {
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
		_, cancel := context.WithTimeout(r.ctx, time.Second)
		defer cancel()
		return nil
	}); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	if stands, _, heldBy, _ := r.row(ref); !stands || heldBy != string(architect.Token) {
		t.Fatalf("after the write that ran out of time the decision stands %t, held by %q, want it held by the start", stands, heldBy)
	}
	if stands, _, _, _ := r.row(ref); stands {
		t.Fatal("the decision is still owed after its confirmation")
	}
}

func (r *keptRig) waiting() int {
	var blocked int
	if err := r.store.Pool().QueryRow(r.ctx, lockwaittest.CountWaiting).Scan(&blocked); err != nil {
		return -1
	}
	return blocked + r.store.Pool().FactGateWaiting()
}
