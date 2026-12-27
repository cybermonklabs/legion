package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

const (
	seedNodeWrite   = "insert into graph_nodes ("
	seedTupleAppend = "with written as ("
)

func TestTheSeedsObjectNodeWritesTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	f := newSeedLockFixture(t)

	t.Run("the issue batch writes its issues' nodes before their rows", func(t *testing.T) {
		issues := f.run.plan.issues
		t.Cleanup(func() { f.run.plan.issues = issues })
		issue := func(number int) issuePlan {
			return issuePlan{
				Key: fmt.Sprintf("%s-%d", seedLockProject, number), Project: 0, Number: number,
				Parent: -1, Rank: fmt.Sprintf("n%d", number), Status: model.IssueStatuses[0],
				CreatedAt: baseTime.Add(time.Duration(number) * time.Hour), Primary: -1,
			}
		}
		f.run.plan.issues = []issuePlan{issue(5), issue(4)}
		if err := f.run.writeIssues(context.Background()); err != nil {
			t.Fatalf("write two issues to cache the batch's statements: %v", err)
		}
		f.run.plan.issues = []issuePlan{issue(3), issue(2)}
		nodes := make([]graphstore.Node, len(f.run.plan.issues))
		for index, planned := range f.run.plan.issues {
			nodes[index] = graphstore.IssueNode(planned.Key, seedLockProject, seedAuthor, planned.CreatedAt)
		}
		first := f.run.plan.issues[0]
		f.followObjectBatch(t, objectBatch{
			run:       "the issue batch",
			table:     "issues",
			owner:     ownerLock{name: "the project's owner lock", owner: store.ProjectOwner(seedLockProject)},
			upper:     nodes[0],
			lower:     nodes[1],
			firstRow:  `copy "issues"`,
			rowLabel:  "the issues row of " + first.Key,
			holdRow:   `insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, $3, 'held', $4::jsonb, 'held')`,
			rowArgs:   []any{first.Key, seedLockProject, first.Number, seedActor},
			write:     f.run.writeIssues,
			keyColumn: "key",
		})
	})

	t.Run("the ask batch writes its asks' nodes before their rows", func(t *testing.T) {
		ask := func(number int) askPlan {
			return askPlan{
				ID:    fmt.Sprintf("5eed0000-0000-4000-a000-%012d", number),
				Issue: 0, Document: -1, BlockDoc: -1, State: "open",
				CreatedAt: baseTime.Add(time.Duration(number) * time.Hour),
			}
		}
		f.run.plan.asks = []askPlan{ask(2), ask(1)}
		nodes := make([]graphstore.Node, len(f.run.plan.asks))
		for index, planned := range f.run.plan.asks {
			nodes[index] = graphstore.AskNode(planned.ID, f.run.itemProject(planned.Issue, planned.Document), nil, seedAuthor, planned.CreatedAt)
		}
		first := f.run.plan.asks[0]
		f.followObjectBatch(t, objectBatch{
			run:       "the ask batch",
			table:     "asks",
			owner:     issueOwnerLock,
			upper:     nodes[0],
			lower:     nodes[1],
			firstRow:  "insert into asks (",
			rowLabel:  "the asks row of " + first.ID,
			holdRow:   `insert into asks (id, issue_key, author, question, options, multiple, urgency, state, created_at, kind) values ($1::uuid, $2, $3::jsonb, 'held', '[]'::jsonb, false, 'med', 'open', $4, 'question')`,
			rowArgs:   []any{first.ID, seedLockIssue, seedActor, first.CreatedAt},
			write:     f.run.writeAsks,
			keyColumn: "id",
		})
	})

	t.Run("the message batch writes its messages' nodes before their rows", func(t *testing.T) {
		message := func(number int) messagePlan {
			return messagePlan{
				ID:    fmt.Sprintf("5eed0000-0000-4000-b000-%012d", number),
				Issue: 0, InReplyTo: -1, RepliesTo: -1, Blocks: 2, MentionTo: -1,
				CreatedAt: baseTime.Add(time.Duration(number) * time.Hour),
			}
		}
		f.run.plan.messages = []messagePlan{message(2), message(1)}
		f.run.plan.sessions = []string{"seed-lock-session"}
		nodes := make([]graphstore.Node, len(f.run.plan.messages))
		for index, planned := range f.run.plan.messages {
			nodes[index] = graphstore.MessageNode(planned.ID, f.run.itemProject(planned.Issue, -1), nil, seedAuthor, planned.CreatedAt)
		}
		first := f.run.plan.messages[0]
		f.followObjectBatch(t, objectBatch{
			run:       "the message batch",
			table:     "messages",
			owner:     issueOwnerLock,
			upper:     nodes[0],
			lower:     nodes[1],
			firstRow:  "insert into messages (",
			rowLabel:  "the messages row of " + first.ID,
			holdRow:   `insert into messages (id, issue_key, author, body, created_at) values ($1::uuid, $2, $3::jsonb, 'held', $4)`,
			rowArgs:   []any{first.ID, seedLockIssue, seedActor, first.CreatedAt},
			write:     f.run.writeMessages,
			keyColumn: "id",
		})
	})
}

type ownerLock struct {
	name  string
	owner store.Owner
	taken bool
}

var issueOwnerLock = ownerLock{name: "the issue's owner lock", owner: store.IssueOwner(seedLockIssue), taken: true}

type objectBatch struct {
	run, table   string
	owner        ownerLock
	upper, lower graphstore.Node
	firstRow     string
	rowLabel     string
	holdRow      string
	rowArgs      []any
	write        func(context.Context) error
	keyColumn    string
}

// holdRowAlone keeps the rows that holder writes from taking a lock on any other row or table, as their triggers would.
func holdRowAlone(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if _, err := holder.Exec(context.Background(), `set local session_replication_role = replica`); err != nil {
		t.Fatalf("turn the holder's triggers off: %v", err)
	}
}

func (f *seedLockFixture) followObjectBatch(t *testing.T, batch objectBatch) {
	t.Helper()
	ctx := context.Background()
	ownerHold := &lockstep.Hold{Name: batch.owner.name, Step: lockstep.StepOwner}
	if batch.owner.taken {
		ownerHold.Taken, ownerHold.Statement = true, lockstep.OwnerLockStatement
		ownerHold.Unlocked = []string{"graph_nodes", "graph_tuples", batch.table}
	}
	owner := lockstep.HoldOwner(t, f.database, ownerHold, batch.owner.owner)
	node := func(held graphstore.Node) *lockstep.Hold {
		hold := &lockstep.Hold{
			Name: "the node row of " + held.Kind + "/" + held.ID, Step: lockstep.StepNode, Taken: true,
			Kind: held.Kind, ID: held.ID, Statement: seedNodeWrite,
			Unlocked: []string{"graph_tuples"}, Unwritten: []string{batch.table},
		}
		lockstep.Begin(t, f.database, hold)
		holdNewSeedLockNode(t, hold.Tx, held)
		return hold
	}
	lower, upper := node(batch.lower), node(batch.upper)
	tuples := &lockstep.Hold{
		Name: "the tuple append", Step: lockstep.StepTuple, Taken: true,
		Statement: seedTupleAppend, Unwritten: []string{batch.table},
	}
	lockstep.Begin(t, f.database, tuples)
	if _, err := tuples.Tx.Exec(ctx, `lock table graph_tuples in share mode`); err != nil {
		t.Fatalf("hold the writes of graph_tuples: %v", err)
	}
	row := &lockstep.Hold{
		Name: batch.rowLabel, Step: lockstep.StepProjection, Taken: true, Names: upper,
		Statement: batch.firstRow,
	}
	lockstep.Begin(t, f.database, row)
	holdRowAlone(t, row.Tx)
	if _, err := row.Tx.Exec(ctx, batch.holdRow, batch.rowArgs...); err != nil {
		t.Fatalf("hold %s: %v", batch.rowLabel, err)
	}
	holds := []*lockstep.Hold{owner, upper, lower, tuples, row}
	pid, done := f.startWrite(t, batch.write)
	queued := lockstep.Follow(t, f.database, batch.run, pid, done, holds)
	want := []*lockstep.Hold{lower, upper, tuples, row}
	if batch.owner.taken {
		want = append([]*lockstep.Hold{owner}, want...)
	}
	if !slices.Equal(queued, want) {
		t.Fatalf("%s queued behind %s, want %s: the batch takes its items' owner locks first where it takes any, graphstore.Write takes the node rows in ascending (kind, id) and appends their tuples, and the batch writes its rows after it",
			batch.run, lockstep.HoldNames(queued), lockstep.HoldNames(want))
	}
	ids := []string{batch.lower.ID, batch.upper.ID}
	var written int
	if err := f.database.Pool.QueryRow(ctx, fmt.Sprintf(`
		select count(*) from %[1]s r
		where r.%[2]s::text = any($1)
		  and exists (
			select 1 from graph_nodes n
			where n.kind = $2 and n.id = r.%[2]s::text and n.project_key = $3)
		  and exists (
			select 1 from graph_tuples t
			where t.from_kind = $2 and t.from_id = r.%[2]s::text
			  and t.kind = $4 and t.to_kind = $5 and t.to_id = $3)
	`, batch.table, batch.keyColumn), ids, batch.upper.Kind, seedLockProject,
		graphstore.AttributeProject, graphstore.KindValue).Scan(&written); err != nil {
		t.Fatalf("read back what %s wrote: %v", batch.run, err)
	}
	if written != len(ids) {
		t.Errorf("%s left %d of its %d %s rows naming a node of the store in %s with its project stated",
			batch.run, written, len(ids), batch.table, seedLockProject)
	}
}

func (f *seedLockFixture) startWrite(t *testing.T, write func(context.Context) error) (uint32, chan error) {
	t.Helper()
	ctx := context.Background()
	var pid int64
	if err := f.run.database.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend the seed runs on: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- write(ctx) }()
	return uint32(pid), done
}
