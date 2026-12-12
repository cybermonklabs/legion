package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// The statements the steps of an object batch are read by, lower-cased with their whitespace
// collapsed, as lockstep reads the statement a writer waits at: graphstore.Write's insert of the
// node rows (queueNodes), its append of the base attributes those nodes carry (queueAppend), and
// the plain insert it appends tuples with where the write holds no node to state them of
// (queueAppendStatement), as the issue links batch's does.
const (
	seedNodeWrite        = "insert into graph_nodes ("
	seedTupleAppend      = "with written as ("
	seedPlainTupleAppend = "insert into graph_tuples ("
)

// TestTheSeedsObjectNodeWritesTakeTheStoreLockOrder holds the seed's writes of its issues', its
// asks' and its messages' nodes to the lock order written on api/inbox_read.go's
// markInboxReadThreads, against a real Postgres. writeIssues writes a batch's issue nodes through
// graphstore.Write and then copies the batch's issues rows; writeAsks and writeMessages write the
// nodes of an ask batch and of a message batch the same way, before the batch's
// first asks or messages row. The issue batch takes no owner lock; an item batch takes the owner
// lock of each of its items first, in owner key order, since the window write after its rows takes
// each item's (refs.WriteItemWindows). Each batch writes its nodes in ascending (kind, id),
// whatever order it lists them in, graphstore.Write appends the base attributes those nodes carry
// right after them, and only then does the batch write its rows, each of which names its node by
// its own key. The issue and the message batches state their tuples at the sentinel. The ask batch
// states each ask's under the ask's opening event (askOpenedEventID), which the seed numbers
// itself and the batch copies after its rows.
//
// Each batch is followed through one hold of each step, every hold taken before the batch starts
// (lockstep.Follow), and the test reads where the batch's own backend waits behind each and which
// tables it holds locks on by then. The owner lock is held for the whole run: the project's for
// the issue batch, the lock an issue's create allocates its number under and a project's event is
// appended under, which that batch must never queue behind, and the issue's for the item batches,
// which every ask and message of the plan belongs to (store.LockOwners, the advisory lock every
// writer of the server takes first), which they must queue behind first, holding no lock of a
// node, a tuple or a row. The two nodes are new, so each is held as a row another transaction
// inserted and has not committed; they are listed with the higher one first. The issue and the
// message batches' tuples carry the sentinel, which no repeat key covers, so the tuple append is
// held as the table it writes, in share mode, which conflicts with an insert's lock and with no
// read; that hold conflicts as well with the ask batch's append, whose tuples carry each ask's
// opening event. The node write is the batch's first write of graph_tuples. The first row the
// batch writes is held as a row of its key another transaction inserted and has not committed.
//
// Each run is held to the store's invariants (lockstep.RequireTheStoreLockOrder) and to the order
// the code takes its steps in: the owner lock where it takes one, the lower node, the upper node,
// the tuple append, then the row. What the batch wrote is then read back, so the run followed is
// the one that committed.
//
// writeIssueLinks appends the needs tuple of each link of a batch through graphstore.Write and then
// copies the batch's issue_links rows. It writes no node: the issues' nodes are writeIssues', which
// runs before it. So it takes neither the project's owner lock nor the node row of any issue a link
// names, each held for the whole run as a row it must never queue behind, and the order it is held
// to is the tuple append, held as the table in share mode since its tuples carry the sentinel, then
// its first row, held as a row of its key another transaction inserted and has not committed.
func TestTheSeedsObjectNodeWritesTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	f := newSeedLockFixture(t)

	t.Run("the issue batch writes its issues' nodes before their rows", func(t *testing.T) {
		// writeIssues writes every issue of the plan, so the plan holds the batch's two issues
		// alone while it runs; the item batches below read the fixture's issue from it.
		issues := f.run.plan.issues
		t.Cleanup(func() { f.run.plan.issues = issues })
		// The batch is the first write of graphstore's statements on the run's one connection, and
		// pgx prepares a statement that connection has not cached in a round trip of its own before
		// the batch runs (QueryExecModeCacheStatement): parsing the tuple append takes its row
		// exclusive lock on graph_tuples then, before the node insert runs, which no writer's
		// statement waits on but the tuple hold's share lock does. So an unheld batch of two other
		// issues writes first, and the batch followed below runs its statements as a deployment's
		// warm connection does.
		f.run.plan.issues = []issuePlan{seedLockIssuePlan(5), seedLockIssuePlan(4)}
		if err := f.run.writeIssues(context.Background()); err != nil {
			t.Fatalf("write two issues to cache the batch's statements: %v", err)
		}
		f.run.plan.issues = []issuePlan{seedLockIssuePlan(3), seedLockIssuePlan(2)}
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
		// The first batch of messages writes the one mention of a session (writeSessionMention).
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

	t.Run("the issue links batch appends its needs tuples before their rows", func(t *testing.T) {
		// writeIssueLinks writes every link of the plan (blockedByLinks), so the plan holds the
		// batch's issues and link sizes alone while it runs: two hub links, the hub blocked by the
		// two issues after it, and no other link.
		plan := f.run.plan
		issues, sizes, hub := plan.issues, plan.sizes, plan.hub
		t.Cleanup(func() { plan.issues, plan.sizes, plan.hub = issues, sizes, hub })
		plan.issues = []issuePlan{seedLockIssuePlan(6), seedLockIssuePlan(7), seedLockIssuePlan(8),
			seedLockIssuePlan(9), seedLockIssuePlan(10), seedLockIssuePlan(11)}
		plan.sizes.BlockedBy, plan.sizes.HubLinks = 2, 2
		// The links name issues whose rows and nodes writeIssues writes first, as the run's steps
		// do. Then, as the issue batch above does, an unheld batch of the last three issues' links
		// writes first, so the batch followed below runs its statements as a deployment's warm
		// connection does.
		if err := f.run.writeIssues(context.Background()); err != nil {
			t.Fatalf("write the links' issues: %v", err)
		}
		plan.hub = 3
		if err := f.run.writeIssueLinks(context.Background()); err != nil {
			t.Fatalf("write two links to cache the batch's statements: %v", err)
		}
		plan.hub = 0
		f.followIssueLinksBatch(t, plan.issues[0], plan.issues[1:3])
	})
}

// seedLockIssuePlan is the fixture project's issue of number as the plan holds one: a root, open,
// ranked and created by its number.
func seedLockIssuePlan(number int) issuePlan {
	return issuePlan{
		Key: fmt.Sprintf("%s-%d", seedLockProject, number), Project: 0, Number: number,
		Parent: -1, Rank: fmt.Sprintf("n%d", number), Status: model.IssueStatuses[0],
		CreatedAt: baseTime.Add(time.Duration(number) * time.Hour), Primary: -1,
	}
}

// followIssueLinksBatch holds each step of the issue links batch whose links make waiting wait on
// each of blockers, runs it, and follows it through the holds (lockstep.Follow): the project's
// owner lock and the node rows of waiting and of its blockers, none of which the batch takes, the
// tuple append, then the first issue_links row. It then reads back that every row of the batch
// has the needs tuple that projects it, asserted out of waiting's node into the blocker's, signed
// by the seed's author at waiting's creation and at the sentinel.
func (f *seedLockFixture) followIssueLinksBatch(t *testing.T, waiting issuePlan, blockers []issuePlan) {
	t.Helper()
	ctx := context.Background()
	const run = "the issue links batch"
	holds := []*lockstep.Hold{lockstep.HoldOwner(t, f.database,
		&lockstep.Hold{Name: "the project's owner lock", Step: lockstep.StepOwner}, store.ProjectOwner(seedLockProject))}
	for _, issue := range append([]issuePlan{waiting}, blockers...) {
		holds = append(holds, lockstep.HoldRow(t, f.database, &lockstep.Hold{
			Name: "the node row of " + graphstore.KindIssue + "/" + issue.Key, Step: lockstep.StepNode,
		}, `select 1 from graph_nodes where kind = $1 and id = $2 for update`, graphstore.KindIssue, issue.Key))
	}
	keys := make([]string, len(blockers))
	for index, blocker := range blockers {
		keys[index] = blocker.Key
	}
	tuples := &lockstep.Hold{
		Name: "the tuple append", Step: lockstep.StepTuple, Taken: true,
		Statement: seedPlainTupleAppend, Unlocked: []string{"issue_links"},
	}
	lockstep.Begin(t, f.database, tuples)
	if _, err := tuples.Tx.Exec(ctx, `lock table graph_tuples in share mode`); err != nil {
		t.Fatalf("hold the writes of graph_tuples: %v", err)
	}
	row := &lockstep.Hold{
		Name: "the issue_links row of " + waiting.Key + " blocked by " + blockers[0].Key,
		Step: lockstep.StepProjection, Taken: true, Statement: `copy "issue_links"`,
	}
	lockstep.Begin(t, f.database, row)
	if _, err := row.Tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`,
		waiting.Key, blockers[0].Key); err != nil {
		t.Fatalf("hold %s: %v", row.Name, err)
	}
	holds = append(holds, tuples, row)
	pid, done := f.startWrite(t, f.run.writeIssueLinks)
	queued := lockstep.Follow(t, f.database, run, pid, done, holds)
	if want := []*lockstep.Hold{tuples, row}; !slices.Equal(queued, want) {
		t.Fatalf("%s queued behind %s, want %s: the batch takes no owner lock and no node row, appends its needs tuples through graphstore.Write and writes its rows after it",
			run, lockstep.HoldNames(queued), lockstep.HoldNames(want))
	}
	var written int
	if err := f.database.Pool.QueryRow(ctx, `
		select count(*) from issue_links l
		where l.issue_key = $1 and l.kind = 'blocked_by' and l.target_key = any($2)
		  and exists (
			select 1 from graph_tuples t
			where t.from_kind = $3 and t.from_id = l.issue_key and t.kind = $4
			  and t.to_kind = $3 and t.to_id = l.target_key and t.asserted
			  and t.source_event = $5 and t.at = $6 and t.who->>'id' = $7)
	`, waiting.Key, keys, graphstore.KindIssue, graphstore.TupleNeeds, graphstore.NoEvent, waiting.CreatedAt,
		seedAuthor.ID).Scan(&written); err != nil {
		t.Fatalf("read back what %s wrote: %v", run, err)
	}
	if written != len(keys) {
		t.Errorf("%s left %d of its %d issue_links rows of %s with the needs tuple that projects it",
			run, written, len(keys), waiting.Key)
	}
}

// ownerLock is the owner whose lock a batch is held to: how a failure names it, the owner, and
// whether the batch takes it, first, or must never queue behind it.
type ownerLock struct {
	name  string
	owner store.Owner
	taken bool
}

// issueOwnerLock is the fixture's issue, the owner of every ask and message the item batches write
// and of the opening event the ask batch appends for each ask, which those batches lock first.
var issueOwnerLock = ownerLock{name: "the issue's owner lock", owner: store.IssueOwner(seedLockIssue), taken: true}

// objectBatch is one batch of the seed whose nodes graphstore.Write writes before the batch writes
// the rows that name them: the batch as a failure names it and the table of its rows, the owner
// whose lock it must not take, its two nodes, listed in the plan with upper first, how the
// statement that writes its first row starts, that row as a failure names it and the statement
// that holds its key, and the write that runs the batch. keyColumn is the column of table holding
// the id of the row's node.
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

// followObjectBatch holds each step of batch, runs it, and follows it through the holds
// (lockstep.Follow): the owner lock where the batch takes one, the node rows in ascending (kind,
// id), the tuple append, then the first row, which names the upper node. It then reads back that
// every row of the batch names a node of the store in the fixture's project with the project the
// node write stated of it.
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
			Unlocked: []string{"graph_tuples", batch.table},
		}
		lockstep.Begin(t, f.database, hold)
		holdNewSeedLockNode(t, hold.Tx, held)
		return hold
	}
	lower, upper := node(batch.lower), node(batch.upper)
	tuples := &lockstep.Hold{
		Name: "the tuple append", Step: lockstep.StepTuple, Taken: true,
		Statement: seedTupleAppend, Unlocked: []string{batch.table},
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

// startWrite runs write on the run's one connection and answers that connection's backend and
// the channel the write's result arrives on.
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
