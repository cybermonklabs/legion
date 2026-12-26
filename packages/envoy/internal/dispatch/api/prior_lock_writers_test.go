package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each writer runs against real Postgres on a known backend. A second transaction
// holds its first row lock. The same assertion must reject each test-only fault.
func TestEveryPriorLockWriterOpensBeforeItsRowLock(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"retarget", "retarget-has-kind"} {
		t.Run(kind, func(t *testing.T) {
			for _, late := range []bool{false, true} {
				t.Run(fmt.Sprintf("late-open=%t", late), func(t *testing.T) {
					database := storetest.Open(t)
					pointer := priorPointer(t, database, kind == "retarget-has-kind")
					call := storetest.SingleConnection(t, database)
					declared := []store.GraphNode{
						{Kind: pointer.FromKind, ID: pointer.FromID},
						{Kind: pointer.ToKind, ID: pointer.ToID}, {Kind: pointer.ToKind, ID: "new-kind"},
					}
					priorLockWrite(t, database, call, declared, graphstore.NodeRowLockSQL,
						[]any{pointer.FromKind, pointer.FromID}, func() error {
							return pgx.BeginFunc(context.Background(), call.Pool, func(tx pgx.Tx) error {
								if late {
									// Fault: acquire the real near row before Retarget can open.
									if _, err := tx.Exec(context.Background(), graphstore.NodeRowLockSQL, pointer.FromKind, pointer.FromID); err != nil {
										return err
									}
								}
								return graphstore.Retarget(context.Background(), tx, pointer, pointer.ToKind, "new-kind")
							})
						}, late)
				})
			}
		})
	}
	for _, name := range []string{"frame", "frame-held-plan", "frame-without-node", "ending", "ending-held-plan", "sweep", "sweep-with-descendants", "backfill-owed-run", "backfill-run-frames", "backfill-gone-run", "backfill-gone-run-with-descendants", "write-run"} {
		t.Run(name, func(t *testing.T) {
			rig := newGoingRig(t)
			ctx := context.Background()
			database := rig.database
			missing := name == "frame-without-node" || name == "backfill-owed-run" || name == "write-run"
			var id string
			if missing {
				id = priorOlderRun(t, database, "prior-lock-author")
			} else {
				id = rig.record(t, "Which identity precedes this writer's row lock?").ID
			}
			var descendants []graphstore.Node
			if strings.HasSuffix(name, "with-descendants") {
				descendants = priorRunDescendants(t, database, id)
			}
			if name == "backfill-run-frames" {
				if _, err := database.Pool.Exec(ctx, `insert into going_events (request_id, sequence, name, data)
					values ($1::uuid, 1, 'text', '{"text":"an older process''s frame"}')`, id); err != nil {
					t.Fatal(err)
				}
			}
			if name == "backfill-gone-run" || name == "backfill-gone-run-with-descendants" {
				if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1::uuid`, id); err != nil {
					t.Fatal(err)
				}
			}
			call := storetest.SingleConnection(t, database)
			declared := []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}}
			for _, node := range descendants {
				declared = append(declared, store.GraphNode{Kind: node.Kind, ID: node.ID})
			}
			lock, arguments := graphstore.NodeRowLockSQL, []any{graphstore.KindInteraction, id}
			if missing {
				declared = append(declared, store.GraphNode{Kind: graphstore.KindPerson, ID: "prior-lock-author"})
				lock, arguments = `select 1 from going_requests where id = $1::uuid for update`, []any{id}
			}
			priorLockWrite(t, database, call, declared, lock, arguments, func() error {
				switch name {
				case "frame-held-plan":
					plan := graphstore.HeldRunPlan(id)
					_, err := appendGoingEvent(ctx, call.Pool, id, going.Text("The recording producer's frame."), goingFrameOptions{plan: &plan})
					return err
				case "ending-held-plan":
					_, err := endGoingRun(ctx, call.Pool, id, going.End(0, 0), graphstore.HeldRunPlan(id))
					return err
				case "ending":
					_, err := endGoingRun(ctx, call.Pool, id, going.End(0, 0))
					return err
				case "sweep", "sweep-with-descendants":
					_, err := goRunGone(ctx, call.Pool, id)
					return err
				case "backfill-owed-run", "backfill-run-frames", "backfill-gone-run", "backfill-gone-run-with-descendants":
					_, err := graphcensus.Backfill(ctx, call, io.Discard)
					return err
				case "write-run":
					plan, err := graphstore.ReadRunPlan(ctx, call.Pool, id)
					if err != nil {
						return err
					}
					return pgx.BeginFunc(ctx, call.Pool, func(tx pgx.Tx) error {
						if err := store.EnableGraphTransaction(tx, goingFrameWriter); err != nil {
							return err
						}
						_, err := graphstore.WriteRun(ctx, tx, plan)
						return err
					})
				default:
					_, err := appendGoingEvent(ctx, call.Pool, id, going.Text("A real frame."))
					return err
				}
			}, false)
			for _, node := range descendants {
				if state := priorNodeState(t, database, node.Kind, node.ID); state != graphstore.StateGone {
					t.Fatalf("gone-run writer left descendant %s/%s %s", node.Kind, node.ID, state)
				}
			}
		})
	}
	t.Run("frame-late-open-control", func(t *testing.T) {
		rig := newGoingRig(t)
		id := rig.record(t, "Which frame opens too late?").ID
		call := storetest.SingleConnection(t, rig.database)
		priorLockWrite(t, rig.database, call, []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}},
			graphstore.NodeRowLockSQL, []any{graphstore.KindInteraction, id}, func() error {
				ctx := context.Background()
				plan, err := graphstore.ReadRunPlan(ctx, call.Pool, id)
				if err != nil {
					return err
				}
				return pgx.BeginFunc(ctx, call.Pool, func(tx pgx.Tx) error {
					// Fault: lockGoingRun's actual first row precedes the open.
					if _, err := tx.Exec(ctx, graphstore.NodeRowLockSQL, graphstore.KindInteraction, id); err != nil {
						return err
					}
					if err := store.EnableGraphTransaction(tx, goingFrameWriter); err != nil {
						return err
					}
					if err := lockGoingRun(ctx, tx, id, plan); err != nil {
						return err
					}
					return priorStoreFrame(ctx, tx, id)
				})
			}, true)
	})
	t.Run("frame-retry", func(t *testing.T) {
		for _, omit := range []bool{false, true} {
			t.Run(fmt.Sprintf("second-open-omitted=%t", omit), func(t *testing.T) { priorFrameRetry(t, omit) })
		}
	})
	t.Run("write-run-author-changed", func(t *testing.T) {
		for _, stale := range []bool{false, true} {
			t.Run(fmt.Sprintf("locked-reread-omitted=%t", stale), func(t *testing.T) { priorChangedAuthor(t, stale) })
		}
	})
	t.Run("frame-replans-changed-author", func(t *testing.T) {
		for _, omit := range []bool{false, true} {
			t.Run(fmt.Sprintf("changed-plan-retry-omitted=%t", omit), func(t *testing.T) { priorFrameReplan(t, omit) })
		}
	})
}

func priorPointer(t *testing.T, database *store.Store, hasKind bool) graphstore.Tuple {
	t.Helper()
	kind, relation, target := graphstore.KindConstraint, "prior-pointer", graphstore.KindConstraint
	if hasKind {
		kind, relation, target = graphstore.KindLens, graphstore.TupleHasKind, graphstore.KindLensKind
	}
	at := time.Now().UTC()
	pointer := graphstore.Tuple{FromKind: kind, FromID: "prior-near", Kind: relation, ToKind: target, ToID: "old-kind",
		At: at, Who: goingAsker, SourceEvent: graphstore.NoEvent, Asserted: true}
	var nodes []graphstore.Node
	for _, each := range []struct{ kind, id string }{{kind, pointer.FromID}, {target, "old-kind"}, {target, "new-kind"}} {
		nodes = append(nodes, graphstore.Node{Kind: each.kind, ID: each.id, Supertag: each.kind,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, MadeAt: at, MadeBy: goingAsker})
	}
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(context.Background(), tx, nodes, []graphstore.Tuple{pointer})
	}); err != nil {
		t.Fatal(err)
	}
	return pointer
}

func priorOlderRun(t *testing.T, database *store.Store, author string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `insert into going_requests (author, project, words, ends_at)
		values (jsonb_build_object('kind','user','id',$1::text), '', 'Recorded by an older process', now() + interval '1 hour')
		returning id::text`, author).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func priorRunRow(t *testing.T, database *store.Store, id string) graphstore.Interaction {
	t.Helper()
	request, err := scanGoingRequest(database.Pool.QueryRow(context.Background(),
		`select `+goingRequestColumns+` from going_requests where id = $1::uuid`, id))
	if err != nil {
		t.Fatal(err)
	}
	return graphstore.Interaction{ID: request.ID, Author: request.Author, Project: request.Project, Words: request.Words,
		At: request.CreatedAt, EndsAt: request.EndsAt}
}

func priorLockWrite(t *testing.T, database, call *store.Store, declared []store.GraphNode,
	lock string, args []any, write func() error, fault bool,
) {
	t.Helper()
	storetest.SeedGraphHeads(t, database, declared)
	storetest.InstallGraphTransactionProbe(t, database)
	holder := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the writer's first row"}, lock, args...)
	pid := singleConnectionBackend(t, context.Background(), call)
	done := make(chan error, 1)
	go func() { done <- write() }()
	if early, answered := storetest.WaitForQueuedBehind(t, holder.Tx, pid, done); answered {
		t.Fatalf("writer answered before its first held row lock: %v", early)
	}
	seen, err := storetest.ReadGraphRowWait(context.Background(), holder.Tx, pid)
	if err != nil {
		t.Fatal(err)
	}
	proof := storetest.CheckGraphRowWait(seen, declared)
	if fault {
		if proof == nil || !strings.Contains(proof.Error(), "no identity row exists") {
			t.Errorf("late-open writer passed, or failed for an unrelated reason: %v", proof)
		}
	} else if proof != nil {
		t.Error(proof)
	}
	holder.Release()
	if err := testwait.Receive(t, "the prior-lock writer to finish", done); err != nil {
		t.Fatal(err)
	}
	if !fault && proof == nil {
		storetest.RequireGraphIdentity(t, database, seen)
	}
}

// priorStoreFrame completes each test-only fault with the real frame tuple and row.
func priorStoreFrame(ctx context.Context, tx pgx.Tx, id string) error {
	var sequence int
	var value string
	var ended bool
	var at time.Time
	data := []byte(`{"text":"The fault writer's real frame."}`)
	if err := tx.QueryRow(ctx, goingNextFrame, id, "text", data).Scan(&sequence, &value, &ended, &at); err != nil {
		return err
	}
	if ended {
		return errors.New("the fault's run was already ended")
	}
	b := store.NewWriteBatch(ctx)
	if err := graphstore.QueueFrameTuple(&b, graphstore.FrameTuple(id, value, at)); err != nil {
		return err
	}
	b.Queue("", goingFrameRow, id, sequence, "text", data).QueryRow(func(row pgx.Row) error { return row.Scan(&sequence) })
	return b.Send(ctx, tx)
}

func priorFrameRetry(t *testing.T, omitSecondOpen bool) {
	rig := newGoingRig(t)
	database := rig.database
	ctx := context.Background()
	id := priorOlderRun(t, database, "retry-author")
	declared := []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}, {Kind: graphstore.KindPerson, ID: "retry-author"}}
	storetest.SeedGraphHeads(t, database, declared)
	storetest.InstallGraphTransactionProbe(t, database)
	call := storetest.SingleConnection(t, database)
	pid := singleConnectionBackend(t, ctx, call)
	request := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the run's going_requests row"},
		`select 1 from going_requests where id = $1::uuid for share`, id)
	done := make(chan error, 1)
	go func() {
		if !omitSecondOpen {
			_, err := appendGoingEvent(ctx, call.Pool, id, going.Text("The retried frame."))
			done <- err
			return
		}
		first, err := beginGoingFrame(ctx, call.Pool, id, nil)
		if first != nil {
			_ = first.Rollback(ctx)
		}
		if !errors.Is(err, errGoingRunNodeHeld) {
			done <- fmt.Errorf("fault never reached the real skip-locked retry: %w", err)
			return
		}
		plan, err := graphstore.ReadRunPlan(ctx, call.Pool, id)
		if err != nil {
			done <- err
			return
		}
		// Fault: the second tracked transaction is not enabled and opens no identity.
		done <- pgx.BeginFunc(ctx, call.Pool, func(tx pgx.Tx) error {
			if err := lockGoingRun(ctx, tx, id, plan); err != nil {
				return err
			}
			return priorStoreFrame(ctx, tx, id)
		})
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, request.Tx, pid, done); answered {
		t.Fatalf("first frame attempt did not wait under the missing node: %v", early)
	}
	first, err := storetest.ReadGraphRowWait(ctx, request.Tx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.CheckGraphRowWait(first, declared); err != nil {
		t.Fatal(err)
	}
	// An actual unenabled old writer commits the node while WriteRun waits on the run row.
	run := priorRunRow(t, database, id)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		nodes, tuples := graphstore.InteractionFacts(run)
		return graphstore.Write(ctx, tx, nodes, tuples)
	}); err != nil {
		t.Fatal(err)
	}
	node := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the run's interaction node"},
		graphstore.NodeRowLockSQL, graphstore.KindInteraction, id)
	request.Release()
	if early, answered := storetest.WaitForQueuedBehind(t, node.Tx, pid, done); answered {
		t.Fatalf("frame never began its second transaction behind the node: %v", early)
	}
	second, err := storetest.ReadGraphRowWait(ctx, node.Tx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if first.XID == second.XID {
		t.Error("the skip-locked retry kept its old transaction")
	}
	proof := storetest.CheckGraphRowWait(second, declared[:1])
	if omitSecondOpen {
		if proof == nil || !strings.Contains(proof.Error(), "no identity row exists") {
			t.Errorf("second transaction without an open escaped the retry assertion: %v", proof)
		}
	} else if proof != nil {
		t.Error(proof)
	}
	node.Release()
	if err := testwait.Receive(t, "the retried frame to commit", done); err != nil {
		t.Fatal(err)
	}
	var rolledBack int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_transactions where
		(xid::text::numeric % 4294967296)::text = $1`, first.XID).Scan(&rolledBack); err != nil || rolledBack != 0 {
		t.Errorf("rolled-back first identity remains: %d, %v", rolledBack, err)
	}
	if !omitSecondOpen && proof == nil {
		storetest.RequireGraphIdentity(t, database, second)
	}
}

func priorRunPlanRefusal(answer error) error {
	if !errors.Is(answer, graphstore.ErrRunPlanChanged) {
		return fmt.Errorf("changed-author write = %v; want ErrRunPlanChanged", answer)
	}
	return nil
}

func priorChangedAuthor(t *testing.T, omitLockedReread bool) {
	database := storetest.Open(t)
	ctx := context.Background()
	id := priorOlderRun(t, database, "old-author")
	plan, err := graphstore.ReadRunPlan(ctx, database.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	stale := priorRunRow(t, database, id)
	declared := []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}, {Kind: graphstore.KindPerson, ID: "old-author"}}
	storetest.SeedGraphHeads(t, database, declared)
	storetest.InstallGraphTransactionProbe(t, database)
	call := storetest.SingleConnection(t, database)
	pid := singleConnectionBackend(t, ctx, call)
	// Test hook: a real update commits between the unlocked plan and the row lock.
	holder := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the run's changed author"},
		`update going_requests set author = '{"kind":"user","id":"new-author"}' where id = $1::uuid`, id)
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, call.Pool, func(tx pgx.Tx) error {
			if err := store.EnableGraphTransaction(tx, goingFrameWriter); err != nil {
				return err
			}
			if !omitLockedReread {
				_, err := graphstore.WriteRun(ctx, tx, plan)
				return err
			}
			// Fault: take the real lock but write facts from the unlocked author.
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				plan.Register(b)
				b.Queue("", `select 1 from going_requests where id = $1::uuid for no key update`, id)
				return nil
			}); err != nil {
				return err
			}
			nodes, tuples := graphstore.InteractionFacts(stale)
			return graphstore.Write(ctx, tx, nodes, tuples)
		})
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder.Tx, pid, done); answered {
		t.Fatalf("the author-change writer never took its row lock: %v", early)
	}
	seen, err := storetest.ReadGraphRowWait(ctx, holder.Tx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.CheckGraphRowWait(seen, declared); err != nil {
		t.Fatal(err)
	}
	if err := holder.Tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	holder.Release()
	answer := testwait.Receive(t, "the author-change writer to answer", done)
	proof := priorRunPlanRefusal(answer)
	if omitLockedReread {
		if answer != nil {
			t.Fatalf("fault failed for an unrelated reason: %v", answer)
		}
		node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, id)
		if err != nil || !held || node.MadeBy.ID != "old-author" {
			t.Fatalf("fault did not perform the stale real write: held=%t node=%+v err=%v", held, node, err)
		}
		if proof == nil {
			t.Fatal("stale-author fault passed the locked-reread refusal assertion")
		}
		return
	}
	if proof != nil {
		t.Fatal(proof)
	}
	var identities, nodes, tuples, heads, frames, requests int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from graph_transactions where (xid::text::numeric % 4294967296)::text = $1),
		(select count(*) from graph_nodes where (kind = 'interaction' and id = $2) or (kind = 'person' and id = 'old-author')),
		(select count(*) from graph_tuples where from_kind = 'interaction' and from_id = $2),
		(select count(*) from graph_node_heads where (locked_xid::text::numeric % 4294967296)::text = $1),
		(select count(*) from going_events where request_id = $2::uuid),
		(select count(*) from going_requests where id = $2::uuid and author->>'id' = 'new-author')
		`, seen.XID, id).Scan(&identities, &nodes, &tuples, &heads, &frames, &requests); err != nil {
		t.Fatal(err)
	}
	if identities != 0 || nodes != 0 || tuples != 0 || heads != 0 || frames != 0 || requests != 1 {
		t.Fatalf("aborted changed-author transaction: identities=%d nodes=%d tuples=%d held heads=%d frames=%d surviving requests=%d",
			identities, nodes, tuples, heads, frames, requests)
	}
	// A fresh transaction with a newly read plan writes the changed author; nothing retries inside the failed one.
	if _, err := appendGoingEvent(ctx, call.Pool, id, going.Text("The next caller reads the changed author again.")); err != nil {
		t.Fatal(err)
	}
	authors, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindInteraction, id, []string{graphstore.TupleAuthoredBy})
	if err != nil || !slices.ContainsFunc(authors, func(tuple graphstore.Tuple) bool { return tuple.ToID == "new-author" }) {
		t.Fatalf("fresh caller plan did not write the new author: %+v, %v", authors, err)
	}
}

// priorFrameReplanned is the replanning frame's success assertion: a sequence and no error.
func priorFrameReplanned(sequence int, answer error) error {
	if answer != nil {
		return fmt.Errorf("changed-author frame failed: %w", answer)
	}
	if sequence < 1 {
		return fmt.Errorf("changed-author frame answered sequence %d; want the sequence it stored", sequence)
	}
	return nil
}

// priorFrameReplan runs priorChangedAuthor's schedule through the real frame path, given no plan.
// Its first attempt plans from the committed old author and waits on the run row a real author
// update holds; once the update commits, that attempt's locked reread refuses the stale plan, and
// the frame must begin again with a newly read one. The fault arm begins as the frame path did
// before it replanned: again only on errGoingRunNodeHeld.
func priorFrameReplan(t *testing.T, omitReplan bool) {
	database := storetest.Open(t)
	ctx := context.Background()
	id := priorOlderRun(t, database, "old-author")
	declared := []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}, {Kind: graphstore.KindPerson, ID: "old-author"}}
	storetest.SeedGraphHeads(t, database, declared)
	storetest.InstallGraphTransactionProbe(t, database)
	call := storetest.SingleConnection(t, database)
	pid := singleConnectionBackend(t, ctx, call)
	// Test hook: a real update commits between the first attempt's unlocked plan and its row lock.
	holder := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the run's changed author"},
		`update going_requests set author = '{"kind":"user","id":"new-author"}' where id = $1::uuid`, id)
	var sequence int
	done := make(chan error, 1)
	go func() {
		if !omitReplan {
			var err error
			sequence, err = appendGoingEvent(ctx, call.Pool, id, going.Text("The replanned frame."))
			done <- err
			return
		}
		// Fault: the frame's begin without the changed-plan retry.
		tx, err := beginGoingFrame(ctx, call.Pool, id, nil)
		if errors.Is(err, errGoingRunNodeHeld) {
			tx, err = beginGoingFrame(ctx, call.Pool, id, nil)
		}
		if err != nil {
			done <- err
			return
		}
		done <- func() error {
			defer tx.Rollback(ctx)
			if err := priorStoreFrame(ctx, tx, id); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder.Tx, pid, done); answered {
		t.Fatalf("the frame's first attempt never waited on the run row: %v", early)
	}
	first, err := storetest.ReadGraphRowWait(ctx, holder.Tx, pid)
	if err != nil {
		t.Fatal(err)
	}
	// The first attempt opened with the committed old author's plan.
	if err := storetest.CheckGraphRowWait(first, declared); err != nil {
		t.Fatal(err)
	}
	if err := holder.Tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	holder.Release()
	answer := testwait.Receive(t, "the changed-author frame to answer", done)
	proof := priorFrameReplanned(sequence, answer)
	if omitReplan {
		if !errors.Is(proof, graphstore.ErrRunPlanChanged) {
			t.Fatalf("frame without the changed-plan retry passed the success assertion, or failed for an unrelated reason: %v", proof)
		}
		return
	}
	if proof != nil {
		t.Fatal(proof)
	}
	authors, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindInteraction, id, []string{graphstore.TupleAuthoredBy})
	if err != nil || len(authors) != 1 || authors[0].ToID != "new-author" {
		t.Fatalf("replanned frame's interaction authored_by = %+v, %v; want new-author alone", authors, err)
	}
	var identities, unidentified, firstIdentities, firstHeads, frames int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(distinct t.id) from graph_transactions t
			join graph_write_probe p on p.identity_id = t.id::text where p.kind = 'interaction' and p.id = $2),
		(select count(*) from graph_write_probe p where p.kind = 'interaction' and p.id = $2
			and not exists (select 1 from graph_transactions t where t.id::text = p.identity_id)),
		(select count(*) from graph_transactions where (xid::text::numeric % 4294967296)::text = $1),
		(select count(*) from graph_node_heads where (locked_xid::text::numeric % 4294967296)::text = $1),
		(select count(*) from going_events where request_id = $2::uuid)
		`, first.XID, id).Scan(&identities, &unidentified, &firstIdentities, &firstHeads, &frames); err != nil {
		t.Fatal(err)
	}
	if identities != 1 || unidentified != 0 || firstIdentities != 0 || firstHeads != 0 || frames != 1 {
		t.Fatalf("replanned frame: committed identities of the interaction=%d writes outside one=%d first-attempt identities=%d held heads=%d frames=%d",
			identities, unidentified, firstIdentities, firstHeads, frames)
	}
}

// The root graphstore binary deliberately admits no production author-only kind.
// This owning-package test exercises WriteRun's real author-only materialization,
// including an alias from-end that has no corresponding session node insert.
func TestARunPlanDeclaresItsAuthorsBeforeTheRequestRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newGoingRig(t)
	database := rig.database
	id := priorOlderRun(t, database, "Alice")
	if _, err := database.Pool.Exec(ctx, `update going_requests set author =
		'{"kind":"user","id":"Alice","act":{"session":"proved-session"}}' where id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	declared := []store.GraphNode{
		{Kind: graphstore.KindInteraction, ID: id},
		{Kind: graphstore.KindPerson, ID: "alice"},
		{Kind: graphstore.KindSession, ID: "proved-session"},
	}
	call := storetest.SingleConnection(t, database)
	priorLockWrite(t, database, call, declared,
		`select 1 from going_requests where id = $1::uuid for update`, []any{id}, func() error {
			plan, err := graphstore.ReadRunPlan(ctx, call.Pool, id)
			if err != nil {
				return err
			}
			return pgx.BeginFunc(ctx, call.Pool, func(tx pgx.Tx) error {
				if err := store.EnableGraphTransaction(tx, goingFrameWriter); err != nil {
					return err
				}
				_, err := graphstore.WriteRun(ctx, tx, plan)
				return err
			})
		}, false)
	aliases, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindSession, "proved-session", []string{graphstore.TupleAliasOf})
	if err != nil || !slices.ContainsFunc(aliases, func(tuple graphstore.Tuple) bool {
		return tuple.ToKind == graphstore.KindPerson && tuple.ToID == "alice"
	}) {
		t.Fatalf("materialization lost the author's alias from-end: %+v, %v", aliases, err)
	}
}

// priorRunDescendants writes a hidden author-only lens under the run and a hidden
// constraint under that lens. Both carry the run's project, so no scope pass edits them.
func priorRunDescendants(t *testing.T, database *store.Store, id string) []graphstore.Node {
	t.Helper()
	who := goingAsker
	who.ID = "hidden-author"
	at := time.Now().UTC()
	nodes := []graphstore.Node{
		{Kind: graphstore.KindLens, ID: "hidden-lens", Supertag: graphstore.KindLens, Visibility: graphstore.VisibilityAuthor,
			State: graphstore.StateLive, Project: "TEST", MadeAt: at, MadeBy: who},
		{Kind: graphstore.KindConstraint, ID: "hidden-grandchild", Supertag: graphstore.KindConstraint, Visibility: graphstore.VisibilityAuthor,
			State: graphstore.StateLive, Project: "TEST", MadeAt: at, MadeBy: who},
	}
	tuples := []graphstore.Tuple{
		{FromKind: nodes[0].Kind, FromID: nodes[0].ID, Kind: graphstore.TuplePartOf, ToKind: graphstore.KindInteraction, ToID: id,
			At: at, Who: who, Asserted: true},
		{FromKind: nodes[1].Kind, FromID: nodes[1].ID, Kind: graphstore.TuplePartOf, ToKind: nodes[0].Kind, ToID: nodes[0].ID,
			At: at, Who: who, Asserted: true},
	}
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(context.Background(), tx, nodes, tuples)
	}); err != nil {
		t.Fatal(err)
	}
	return nodes
}

// priorNodeState reads a node's stored state without decoding kind-specific attributes.
func priorNodeState(t *testing.T, database *store.Store, kind, id string) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(context.Background(),
		`select state from graph_nodes where kind = $1 and id = $2`, kind, id).Scan(&state); err != nil {
		t.Fatalf("read the state of %s/%s: %v", kind, id, err)
	}
	return state
}

func TestGoneRunPlansRefuseNewDescendantsAndReplan(t *testing.T) {
	t.Parallel()
	for _, backfill := range []bool{false, true} {
		t.Run(fmt.Sprintf("backfill=%t", backfill), func(t *testing.T) {
			priorGoneRunReplan(t, backfill, false)
		})
	}
}

func TestAGoneRunPlanOmissionIsDetected(t *testing.T) {
	t.Parallel()
	priorGoneRunReplan(t, false, true)
}

// The concurrent arm runs the real sweep/backfill, adding descendants only once
// its opening plan is held at the root row. The fault arm is a test-only sweep
// writer whose sole omission is the pre-transaction DeclaringGone call.
func priorGoneRunReplan(t *testing.T, backfill, omit bool) {
	ctx := context.Background()
	rig := newGoingRig(t)
	database := rig.database
	id := rig.record(t, "A complete gone-run plan must retain hidden descendants.").ID
	if _, err := appendGoingEvent(ctx, database.Pool, id, going.Text("A retained frame.")); err != nil {
		t.Fatal(err)
	}
	if backfill {
		if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	}
	var descendants []graphstore.Node
	if omit {
		descendants = priorRunDescendants(t, database, id)
	}
	declared := []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}}
	for _, node := range descendants {
		declared = append(declared, store.GraphNode{Kind: node.Kind, ID: node.ID})
	}
	storetest.SeedGraphHeads(t, database, declared)
	storetest.InstallGraphTransactionProbe(t, database)
	call := storetest.SingleConnection(t, database)
	pid := singleConnectionBackend(t, ctx, call)
	realWrite := func() error {
		if backfill {
			_, err := graphcensus.Backfill(ctx, call, io.Discard)
			return err
		}
		_, err := goRunGone(ctx, call.Pool, id)
		return err
	}
	holder := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the gone run's root"},
		graphstore.NodeRowLockSQL, graphstore.KindInteraction, id)
	done := make(chan error, 1)
	go func() {
		if !omit {
			done <- realWrite()
			return
		}
		plan, err := graphstore.ReadRunPlan(ctx, call.Pool, id)
		if err != nil {
			done <- err
			return
		}
		// Fault build: same tracked transaction and real state/deletion writes,
		// but no DeclaringGone before the opening row-lock batch.
		tx, err := beginGoingRun(ctx, call.Pool, id, goingSweepWriter, "the end", &plan)
		if err != nil {
			done <- err
			return
		}
		done <- func() error {
			defer tx.Rollback(ctx)
			node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, tx, graphstore.KindInteraction, id)
			if err != nil {
				return err
			}
			if !held {
				return errors.New("fault lost the real interaction")
			}
			if _, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, graphstore.StateGone, time.Now().UTC(), goingSweepActor); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `delete from going_requests where id = $1::uuid`, id); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder.Tx, pid, done); answered {
		t.Fatalf("gone-run writer never reached its root row: %v", early)
	}
	first, err := storetest.ReadGraphRowWait(ctx, holder.Tx, pid)
	if err != nil {
		t.Fatal(err)
	}
	proof := storetest.CheckGraphRowWait(first, declared)
	if omit {
		if proof == nil || !strings.Contains(proof.Error(), "preceded declared head") {
			t.Fatalf("omitted-descendant writer passed the complete-head assertion, or failed elsewhere: %v", proof)
		}
	} else {
		if proof != nil {
			t.Fatal(proof)
		}
		descendants = priorRunDescendants(t, database, id)
		for _, node := range descendants {
			declared = append(declared, store.GraphNode{Kind: node.Kind, ID: node.ID})
		}
	}
	holder.Release()
	answer := testwait.Receive(t, "the gone-run writer to refuse its expanded subtree", done)
	var refusal *store.GraphPlanError
	if !errors.As(answer, &refusal) || !slices.ContainsFunc(descendants, func(node graphstore.Node) bool {
		return node.Kind == refusal.Kind && node.ID == refusal.ID
	}) {
		t.Fatalf("expanded subtree returned %v; want the newly unplanned descendant's GraphPlanError", answer)
	}
	var identities, heads, probeWrites, requests, frameValues int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from graph_transactions where (xid::text::numeric % 4294967296)::text = $1),
		(select count(*) from graph_node_heads where (locked_xid::text::numeric % 4294967296)::text = $1),
		(select count(*) from graph_write_probe where (xid::text::numeric % 4294967296)::text = $1),
		(select count(*) from going_requests where id = $2::uuid),
		(select count(*) from graph_tuples where from_kind = 'interaction' and from_id = $2::text and kind = 'frame')
	`, first.XID, id).Scan(&identities, &heads, &probeWrites, &requests, &frameValues); err != nil {
		t.Fatal(err)
	}
	expectedRequests := 1
	if backfill {
		expectedRequests = 0
	}
	if identities != 0 || heads != 0 || probeWrites != 0 || requests != expectedRequests || frameValues != 1 {
		t.Fatalf("refused gone-run transaction retained identities=%d heads=%d probe=%d requests=%d frames=%d",
			identities, heads, probeWrites, requests, frameValues)
	}
	for _, node := range append([]graphstore.Node{{Kind: graphstore.KindInteraction, ID: id}}, descendants...) {
		if state := priorNodeState(t, database, node.Kind, node.ID); state != graphstore.StateLive {
			t.Fatalf("refusal wrote a subset: %s/%s is %s", node.Kind, node.ID, state)
		}
	}
	// No in-transaction retry or subset write: the next pass discovers a new plan
	// and opens a new identity before taking the same root row.
	storetest.SeedGraphHeads(t, database, declared)
	next := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the next pass's root"},
		graphstore.NodeRowLockSQL, graphstore.KindInteraction, id)
	go func() { done <- realWrite() }()
	if early, answered := storetest.WaitForQueuedBehind(t, next.Tx, pid, done); answered {
		t.Fatalf("next pass never queued: %v", early)
	}
	second, err := storetest.ReadGraphRowWait(ctx, next.Tx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.CheckGraphRowWait(second, declared); err != nil {
		t.Fatal(err)
	}
	if first.XID == second.XID {
		t.Fatal("replanning reused the failed transaction")
	}
	next.Release()
	if err := testwait.Receive(t, "the next gone-run pass to commit", done); err != nil {
		t.Fatal(err)
	}
	storetest.RequireGraphIdentity(t, database, second)
	for _, node := range append([]graphstore.Node{{Kind: graphstore.KindInteraction, ID: id}}, descendants...) {
		if state := priorNodeState(t, database, node.Kind, node.ID); state != graphstore.StateGone {
			t.Fatalf("next pass left %s/%s %s", node.Kind, node.ID, state)
		}
	}
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from going_requests where id = $1::uuid),
		(select count(*) from graph_tuples where from_kind = 'interaction' and from_id = $2 and kind = 'frame')
	`, id, id).Scan(&requests, &frameValues); err != nil {
		t.Fatal(err)
	}
	if requests != 0 || frameValues != 1 {
		t.Fatalf("gone-run retention: requests=%d retained frame values=%d", requests, frameValues)
	}
}

// This is the materializing counterpart of graphstore's existing-node Declaring
// proof. It keeps the original rollback assertion for the run and its authors in
// the owning binary that actually admits an author-only interaction.
func TestARunMaterializationDeclaresLaterWritesUnderTheSameIdentity(t *testing.T) {
	t.Parallel()
	for _, declare := range []bool{true, false} {
		t.Run(fmt.Sprintf("later-node-declared=%t", declare), func(t *testing.T) {
			ctx := context.Background()
			rig := newGoingRig(t)
			database := rig.database
			id := priorOlderRun(t, database, "materializing-author")
			plan, err := graphstore.ReadRunPlan(ctx, database.Pool, id)
			if err != nil {
				t.Fatal(err)
			}
			extra := graphstore.PersonNode("materialization-extra", graphstore.FrameWriter, time.Now().UTC(), graphstore.NoEvent)
			declared := []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}, {Kind: graphstore.KindPerson, ID: "materializing-author"}}
			if declare {
				plan = plan.Declaring([]graphstore.Node{extra})
				declared = append(declared, store.GraphNode{Kind: extra.Kind, ID: extra.ID})
			}
			storetest.SeedGraphHeads(t, database, declared)
			storetest.InstallGraphTransactionProbe(t, database)
			call := storetest.SingleConnection(t, database)
			pid := singleConnectionBackend(t, ctx, call)
			holder := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the materializing run row"},
				`select 1 from going_requests where id = $1::uuid for update`, id)
			var before, after string
			done := make(chan error, 1)
			go func() {
				done <- pgx.BeginFunc(ctx, call.Pool, func(tx pgx.Tx) error {
					if err := store.EnableGraphTransaction(tx, goingFrameWriter); err != nil {
						return err
					}
					if _, err := graphstore.WriteRun(ctx, tx, plan); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, `select current_setting('dispatch.graph_transaction')`).Scan(&before); err != nil {
						return err
					}
					if err := graphstore.Write(ctx, tx, []graphstore.Node{extra}, nil); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, `select current_setting('dispatch.graph_transaction')`).Scan(&after); err != nil {
						return err
					}
					return nil
				})
			}()
			if early, answered := storetest.WaitForQueuedBehind(t, holder.Tx, pid, done); answered {
				t.Fatalf("materializer never queued: %v", early)
			}
			seen, err := storetest.ReadGraphRowWait(ctx, holder.Tx, pid)
			if err != nil {
				t.Fatal(err)
			}
			if err := storetest.CheckGraphRowWait(seen, declared); err != nil {
				t.Fatal(err)
			}
			holder.Release()
			answer := testwait.Receive(t, "materialization and its later write to finish", done)
			if !declare {
				var refusal *store.GraphPlanError
				if !errors.As(answer, &refusal) || refusal.Kind != extra.Kind || refusal.ID != extra.ID {
					t.Fatalf("omitted later materialization node returned %v; want its GraphPlanError", answer)
				}
				var nodes, identities, heads int
				if err := database.Pool.QueryRow(ctx, `select
					(select count(*) from graph_nodes where (kind = 'interaction' and id = $1) or
						(kind = 'person' and id in ('materializing-author', 'materialization-extra'))),
					(select count(*) from graph_transactions where (xid::text::numeric % 4294967296)::text = $2),
					(select count(*) from graph_node_heads where (locked_xid::text::numeric % 4294967296)::text = $2)
				`, id, seen.XID).Scan(&nodes, &identities, &heads); err != nil {
					t.Fatal(err)
				}
				if nodes != 0 || identities != 0 || heads != 0 {
					t.Fatalf("refused materialization committed nodes=%d identities=%d held heads=%d", nodes, identities, heads)
				}
				return
			}
			if answer != nil {
				t.Fatal(answer)
			}
			identity := storetest.RequireGraphIdentity(t, database, seen)
			if before != identity || after != identity {
				t.Fatalf("materialization and later write used %q and %q; want %q", before, after, identity)
			}
			for _, node := range []store.GraphNode{{Kind: graphstore.KindInteraction, ID: id}, {Kind: graphstore.KindPerson, ID: "materializing-author"}, {Kind: extra.Kind, ID: extra.ID}} {
				if state := priorNodeState(t, database, node.Kind, node.ID); state != graphstore.StateLive {
					t.Fatalf("declared materialization left %s/%s %s", node.Kind, node.ID, state)
				}
			}
		})
	}
}
