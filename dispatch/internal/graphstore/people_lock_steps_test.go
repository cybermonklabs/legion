package graphstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

var peopleLockAt = time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)

func TestAuthoredAndReachedTakeTheStoreLockOrder(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)

	for index, arm := range []struct {
		name  string
		actor model.Actor
		held  func(login, thing string, actor model.Actor, event int64) Tuple
	}{
		{
			name:  "its authored_by tuple",
			actor: model.Actor{Kind: "user", ID: "authored-relation"},
			held: func(login, thing string, actor model.Actor, event int64) Tuple {
				return Tuple{
					FromKind: "comment", FromID: thing, Kind: LinkAuthoredBy, ToKind: KindPerson, ToID: login,
					At: peopleLockAt, Who: actor, SourceEvent: event, Asserted: true,
				}
			},
		},
		{
			name:  "its recorded_as value",
			actor: model.Actor{Kind: "user", ID: "Authored-Value"},
			held: func(login, _ string, actor model.Actor, event int64) Tuple {
				return Tuple{
					FromKind: KindPerson, FromID: login, Attribute: TupleRecordedAs, ToKind: KindValue, ToID: actor.ID,
					At: peopleLockAt, Who: actor, SourceEvent: event, Asserted: true,
				}
			},
		},
	} {
		t.Run("QueueAuthored writes a new author's node before "+arm.name, func(t *testing.T) {
			event := int64(9400001 + index)
			thing := "GRAPH-1/authored-" + arm.actor.ID
			login := model.CanonicalLogin(arm.actor.ID)
			node := PersonNode(login, arm.actor, peopleLockAt, event)
			tuple := arm.held(login, thing, arm.actor, event)

			nodeHolder, releaseNode := beginHolder(t, ctx, database)
			insertNodeRow(t, ctx, nodeHolder, node)
			tupleHolder, releaseTuple := beginHolder(t, ctx, database)
			insertTupleRow(t, ctx, tupleHolder, tuple)

			conn, _, done := startPeopleWrite(t, ctx, database, func(ctx context.Context, tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return QueueAuthored(b, "comment", thing, arm.actor, peopleLockAt, event)
				})
			})
			behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "QueueAuthored")
			if behindTuple || !behindNode {
				t.Errorf("QueueAuthored waits on the transaction holding %s (%v) rather than on the one holding its author's node %s/%s (%v): it appended a tuple before it wrote the node the tuple is about",
					arm.name, behindTuple, node.Type.Kind(), node.ID, behindNode)
			}
			releaseNode()
			requireQueued(t, tupleHolder, conn, done, "QueueAuthored past its author's node")
			releaseTuple()
			requireCommitted(t, done, "QueueAuthored")

			requirePeopleRows(t, database, node, 1, tuple, 1)
		})
	}

	t.Run("QueueAuthored takes no row of an author the store already holds", func(t *testing.T) {
		actor := model.Actor{Kind: "user", ID: "authored-again"}
		login := model.CanonicalLogin(actor.ID)
		first, second := int64(9400011), int64(9400012)
		runPeopleWrite(t, ctx, database, "the author's first write", func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueAuthored(b, "comment", "GRAPH-1/authored-first", actor, peopleLockAt, first)
			})
		})
		node := PersonNode(login, actor, peopleLockAt, second)
		tuple := Tuple{
			FromKind: "comment", FromID: "GRAPH-1/authored-second", Kind: LinkAuthoredBy, ToKind: KindPerson, ToID: login,
			At: peopleLockAt, Who: actor, SourceEvent: second, Asserted: true,
		}

		nodeHolder, releaseNode := beginHolder(t, ctx, database)
		lockNodeRow(t, ctx, nodeHolder, node)
		tupleHolder, releaseTuple := beginHolder(t, ctx, database)
		insertTupleRow(t, ctx, tupleHolder, tuple)

		conn, _, done := startPeopleWrite(t, ctx, database, func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueAuthored(b, "comment", "GRAPH-1/authored-second", actor, peopleLockAt, second)
			})
		})
		behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "QueueAuthored of a known author")
		if behindNode || !behindTuple {
			t.Errorf("QueueAuthored of an author the store holds waits on the transaction holding the author's row %s/%s (%v) rather than on the one holding its tuple (%v): the node arm upserts `do nothing`, which locks no row that is already there",
				node.Type.Kind(), node.ID, behindNode, behindTuple)
		}
		releaseTuple()
		requireCommitted(t, done, "QueueAuthored of a known author while another transaction holds the author's row")
		releaseNode()

		requirePeopleRows(t, database, node, 1, tuple, 1)
	})

	t.Run("the settle waits at a new session's node", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const receipt = int64(9400101)
		node := SessionNode("reached-new", who, peopleLockAt, receipt)
		holder, release := beginHolder(t, ctx, database)
		insertNodeRow(t, ctx, holder, node)

		conn, pid, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, receipt))
		requireQueued(t, holder, conn, done, "the settle of a new session")
		t.Logf("held at the session's node, the settle waits on: %s", runningStatement(t, ctx, database, pid))
		release()
		requireCommitted(t, done, "the settle of a new session")

		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Type.Kind(), FromID: node.ID, Attribute: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: receipt, Asserted: true,
		}, 1)
	})

	t.Run("the settle appends its base attributes after the session's node", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const receipt = int64(9400102)
		node := SessionNode("reached-attributes", who, peopleLockAt, receipt)
		visibility := Tuple{
			FromKind: node.Type.Kind(), FromID: node.ID, Attribute: AttributeVisibility, ToKind: KindValue, ToID: node.Visibility,
			At: peopleLockAt, Who: who, SourceEvent: receipt, Asserted: true,
		}
		nodeHolder, releaseNode := beginHolder(t, ctx, database)
		insertNodeRow(t, ctx, nodeHolder, node)
		tupleHolder, releaseTuple := beginHolder(t, ctx, database)
		insertTupleRow(t, ctx, tupleHolder, visibility)

		conn, _, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, receipt))
		behindNode, behindTuple := waitForTheHolderItWaitsOn(t, ctx, nodeHolder, tupleHolder, conn, done, "the settle")
		if behindTuple || !behindNode {
			t.Errorf("the settle waits on the transaction holding its session's visibility (%v) rather than on the one holding its node %s/%s (%v): it appended a base attribute before it wrote the node the attribute is about",
				behindTuple, node.Type.Kind(), node.ID, behindNode)
		}
		releaseNode()
		requireQueued(t, tupleHolder, conn, done, "the settle past its session's node")
		releaseTuple()
		requireCommitted(t, done, "the settle")

		requirePeopleRows(t, database, node, 1, visibility, 1)
	})

	t.Run("the settle takes no row of a session the store already holds", func(t *testing.T) {
		who := model.Actor{Kind: "user", ID: "alice"}
		const first, second = int64(9400103), int64(9400104)
		node := SessionNode("reached-again", who, peopleLockAt, first)
		runPeopleWrite(t, ctx, database, "the session's first settle", settleWrite(node.ID, who, first))
		holder, release := beginHolder(t, ctx, database)
		lockNodeRow(t, ctx, holder, node)

		_, pid, done := startPeopleWrite(t, ctx, database, settleWrite(node.ID, who, second))
		requireUnblockedBy(t, ctx, database, holder, pid, done, "the settle of a known session while another transaction holds its row",
			"the node arm upserts `do nothing`, which locks no row that is already there, and a settle that made no node states no base attribute")
		release()

		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Type.Kind(), FromID: node.ID, Attribute: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: first, Asserted: true,
		}, 1)
		requirePeopleRows(t, database, node, 1, Tuple{
			FromKind: node.Type.Kind(), FromID: node.ID, Attribute: AttributeVisibility, ToKind: KindValue, ToID: VisibilityProject,
			SourceEvent: second, Asserted: true,
		}, 0)
	})
	storetest.RequireNoMarkedCause(t, database, "QueueAuthored, QueueReached and the settles that caused them")
}

func settleWrite(session string, who model.Actor, receipt int64) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return QueueReached(b, model.DeliveryStateSent, session, who, peopleLockAt, receipt)
		})
	}
}

func startPeopleWrite(t *testing.T, ctx context.Context, database *store.Store, write func(context.Context, pgx.Tx) error) (*pgxpool.Conn, uint32, chan error) {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the write: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		done <- func() error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := write(ctx, tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	return conn, pid, done
}

func runPeopleWrite(t *testing.T, ctx context.Context, database *store.Store, what string, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	_, _, done := startPeopleWrite(t, ctx, database, write)
	requireCommitted(t, done, what)
}

func requireUnblockedBy(t *testing.T, ctx context.Context, database *store.Store, holder pgx.Tx, pid uint32, done chan error, what, why string) {
	t.Helper()
	answer, answered := storetest.WaitForQueuedBehind(t, holder, pid, done)
	if !answered {
		t.Fatalf("%s queued behind the holder, waiting on %q: %s", what, runningStatement(t, ctx, database, pid), why)
	}
	if answer != nil {
		t.Fatalf("%s: %v%s", what, answer, deadlockNote(answer))
	}
}

func requirePeopleRows(t *testing.T, database *store.Store, node Node, nodes int, tuple Tuple, tuples int) {
	t.Helper()
	var gotNodes, gotTuples int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_nodes where kind = $1 and id = $2),
		       (select count(*) from graph_tuples
		        where from_kind = $3 and from_id = $4 and kind = $5 and to_kind = $6 and to_id = $7 and source_event = $8)`,
		node.Type.Kind(), node.ID, tuple.FromKind, tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID, tuple.SourceEvent,
	).Scan(&gotNodes, &gotTuples); err != nil {
		t.Fatalf("read back what the write left: %v", err)
	}
	if gotNodes != nodes || gotTuples != tuples {
		t.Errorf("the write left %d rows of node %s/%s and %d of its %s tuple to %s/%s under event %d, want %d and %d",
			gotNodes, node.Type.Kind(), node.ID, gotTuples, tuple.Name(), tuple.ToKind, tuple.ToID, tuple.SourceEvent, nodes, tuples)
	}
}
