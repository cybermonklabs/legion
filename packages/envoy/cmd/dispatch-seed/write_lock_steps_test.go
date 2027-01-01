package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions/versionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const seedLockWait = 20 * time.Second

const (
	seedLockProject = "SEEDLOCK"
	seedLockIssue   = "SEEDLOCK-1"
)

const (
	seedNodeStatement       = "insert into graph_nodes"
	seedProjectionStatement = "insert into comments"
)

// If this test fails because it is brittle, delete it.
func TestTheSeedsCommentWriteTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeedLockFixture(t)

	t.Run("the batch takes no owner row", func(t *testing.T) {
		lower, upper := f.nextBatch()
		holder, release := beginSeedLockHolder(t, f.database)
		var open bool
		if err := holder.QueryRow(ctx,
			`select closed_at is null from issues where key = $1 for no key update`, seedLockIssue).Scan(&open); err != nil {
			t.Fatalf("hold the issue's row: %v", err)
		}
		pid, done := f.startBatch(t)
		f.requireUnblocked(t, holder, pid, done, "the issue's owner row",
			"the seed takes no owner row; a batch that takes one after its graph_nodes rows takes the owner after the nodes")
		release()
		f.requireWritten(t, lower, upper)
	})

	t.Run("the batch takes its node rows in ascending (kind, id)", func(t *testing.T) {
		lower, upper := f.nextBatch()
		person := graphstore.Node{Type: graphstore.TypePerson, ID: f.author}
		held := []struct {
			node    graphstore.Node
			hold    func(t *testing.T, holder pgx.Tx, node graphstore.Node)
			holder  pgx.Tx
			release func()
		}{
			{node: lower, hold: holdNewSeedLockNode},
			{node: upper, hold: holdNewSeedLockNode},
			{node: person, hold: holdSeedLockNodeRow},
		}
		holders := make([]pgx.Tx, len(held))
		for index := range held {
			held[index].holder, held[index].release = beginSeedLockHolder(t, f.database)
			held[index].hold(t, held[index].holder, held[index].node)
			holders[index] = held[index].holder
		}
		pid, done := f.startBatch(t)
		for index, step := range held {
			name := step.node.Type.Kind() + "/" + step.node.ID
			behind := f.waitForHolder(t, holders, pid, done, "the batch")
			if behind != index {
				waited := held[behind].node
				t.Fatalf("the batch queued behind the holder of %s/%s while the one of %s holds a node that sorts before it: a batch takes its graph_nodes rows in ascending (kind, id), whatever order it lists them in",
					waited.Type.Kind(), waited.ID, name)
			}
			running := seedLockStatement(t, f.database, pid)
			locked, written := seedLockTables(t, f.database, pid), seedLockWrites(t, f.database, pid)
			t.Logf("held at %s, the batch waits on: %s", name, running)
			t.Logf("held at %s, the batch holds locks on: %v, and has written: %v", name, locked, written)
			if !strings.Contains(running, seedNodeStatement) {
				t.Errorf("the batch held at node %s waits on %q, which is not its graph_nodes write (%q)", name, running, seedNodeStatement)
			}
			if slices.Contains(locked, "graph_tuples") {
				t.Errorf("the batch held at node %s already holds a lock on graph_tuples (it holds %v): it appended its tuples before it took its node rows",
					name, locked)
			}
			if slices.Contains(written, "comments") {
				t.Errorf("the batch held at node %s has already written comments (it has written %v): it wrote its rows before it took its node rows",
					name, written)
			}
			step.release()
			holders[index] = nil
		}
		requireSeedLockCommitted(t, done)
		f.requireWritten(t, lower, upper)
	})

	t.Run("the batch's tuple append waits on nothing", func(t *testing.T) {
		lower, upper := f.nextBatch()
		holder, release := beginSeedLockHolder(t, f.database)
		holdSeedLockTuple(t, holder, graphstore.Tuple{
			FromKind: lower.Type.Kind(), FromID: lower.ID, Kind: graphstore.LinkAuthoredBy,
			ToKind: graphstore.KindPerson, ToID: f.author,
			At: lower.MadeAt, Who: seedAuthor, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
		pid, done := f.startBatch(t)
		f.requireUnblocked(t, holder, pid, done, "a copy of its authored_by tuple",
			"the seed's tuples carry the sentinel, which no repeat key covers, so appending one locks nothing and can wait on no other writer")
		release()
		f.requireWritten(t, lower, upper)
	})

	t.Run("the batch writes its comments rows after its nodes and its tuples", func(t *testing.T) {
		lower, upper := f.nextBatch()
		first := f.run.plan.comments[0]
		holder, release := beginSeedLockHolder(t, f.database)
		if _, err := holder.Exec(ctx, `
			insert into comments (id, issue_key, author, body, node_kind) values ($1::uuid, $2, $3::jsonb, 'held', null)
		`, first.ID, seedLockIssue, seedActor); err != nil {
			t.Fatalf("hold the id of the batch's first comments row: %v", err)
		}
		pid, done := f.startBatch(t)
		f.waitForHolder(t, []pgx.Tx{holder}, pid, done, "the batch")
		running := seedLockStatement(t, f.database, pid)
		locked := seedLockTables(t, f.database, pid)
		t.Logf("held at its first comments row, the batch waits on: %s", running)
		t.Logf("held at its first comments row, the batch holds locks on: %v", locked)
		if !strings.Contains(running, seedProjectionStatement) {
			t.Errorf("the batch held at its first comments row waits on %q, which is not its comments write (%q)", running, seedProjectionStatement)
		}
		for _, earlier := range []struct{ table, step string }{
			{"graph_nodes", "the node rows"},
			{"graph_tuples", "the tuple append"},
		} {
			if !slices.Contains(locked, earlier.table) {
				t.Errorf("the batch held at its first comments row holds no lock on %s (it holds %v): it reached the projection rows before %s",
					earlier.table, locked, earlier.step)
			}
		}
		release()
		requireSeedLockCommitted(t, done)
		f.requireWritten(t, lower, upper)
	})

	t.Run("fresh comments keep their catalog-bound owner lock", func(t *testing.T) {
		binding := newSeedLockFixture(t)
		lower, upper := binding.nextBatch()
		if _, err := binding.database.Pool.Exec(ctx, `
			create function public.pg_advisory_xact_lock(pg_catalog.int4, pg_catalog.int4)
			returns void language plpgsql as $$ begin raise exception 'seed owner shadow called'; end $$
		`); err != nil {
			t.Fatalf("plant an unqualified owner-lock shadow: %v", err)
		}
		if _, err := binding.run.database.Pool.Exec(ctx, `set search_path = public, pg_catalog`); err != nil {
			t.Fatalf("select the shadow before pg_catalog: %v", err)
		}
		if err := binding.run.writeComments(ctx); err != nil {
			t.Fatalf("write fresh comments under the catalog-bound owner lock: %v", err)
		}
		binding.requireWritten(t, lower, upper)
	})
}

func TestTheSeedsCommentBatchKeepsTheEditedBlockHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeedLockFixture(t)
	f.nextBatch()
	f.run.plan.comments[1].Edited = true
	reply := f.run.plan.comments[0]
	reply.ID = "5eed0000-0000-4000-8000-000000000003"
	reply.ReplyTo, reply.RepliesTo = 1, 1
	f.run.plan.comments = append(f.run.plan.comments, reply)
	if err := f.run.writeComments(ctx); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	edited := f.run.plan.comments[1]
	var revision, nextBlock, blocks, current, unknown, removed int
	if err := f.database.Pool.QueryRow(ctx, `
		select s.revision, s.next_block, count(*),
		       count(*) filter (where b.position is not null),
		       count(*) filter (where b.made_at is null),
		       count(*) filter (where b.position is null and b.removed_at = $2)
		from comment_block_state s join comment_blocks b on b.comment_id = s.comment_id
		where s.comment_id = $1::uuid group by s.revision, s.next_block
	`, edited.ID, edited.CreatedAt.Add(time.Hour)).
		Scan(&revision, &nextBlock, &blocks, &current, &unknown, &removed); err != nil {
		t.Fatalf("read the edited comment's blocks: %v", err)
	}
	if revision != 2 || nextBlock != 4 || blocks != 3 || current != 2 || unknown != 3 || removed != 1 {
		t.Fatalf("the edited comment has revision %d, next block %d, %d blocks, %d current, %d with unknown making time and %d removed at its edit; want 2, 4, 3, 2, 3 and 1",
			revision, nextBlock, blocks, current, unknown, removed)
	}
	for _, at := range []int{1, 2} {
		block, err := refs.ItemBlockAt(ctx, f.database.Pool, refs.ItemComment, edited.ID, "b3", at)
		if err != nil {
			t.Fatalf("read the removed block at revision %d: %v", at, err)
		}
		if block.Current != 2 || block.RemovedRevision != 2 || (block.Text != nil) != (at == 1) ||
			block.Text != nil && *block.Text == "" {
			t.Fatalf("the removed block at revision %d is %+v; want nonempty text only at revision 1, current revision 2 and removal revision 2", at, block)
		}
	}
	var fresh, windowed int
	if err := f.database.Pool.QueryRow(ctx, `
		select
		  (select count(*) from comment_blocks b join comments c on c.id = b.comment_id
		   where c.edited_at is null and b.made_at = c.created_at
		     and b.position is not null and b.removed_at is null),
		  (select count(*) from comment_block_state s
		   where s.windows_owed_at is null and exists (
		     select 1 from embeddings e where e.kind = 'comment_block'
		       and e.id like 'comment/' || s.comment_id::text || '#%'))
	`).Scan(&fresh, &windowed); err != nil {
		t.Fatalf("read the fresh blocks and comment windows: %v", err)
	}
	if fresh != 4 || windowed != 3 {
		t.Fatalf("the batch has %d fresh blocks and %d windowed comments; want 4 and 3", fresh, windowed)
	}
	var parent, block string
	if err := f.database.Pool.QueryRow(ctx, `
		select reply_to::text, replies_to_block from comments where id = $1::uuid
	`, reply.ID).Scan(&parent, &block); err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if parent != edited.ID || block != "comment/"+edited.ID+"#b1" {
		t.Fatalf("the reply names comment %q and block %q; want %q and its b1", parent, block, edited.ID)
	}
}

func TestTheSeedsMessageBatchKeepsTheEarlierParsersRemovedBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeedLockFixture(t)
	first := messagePlan{
		ID: "5eed0000-0000-4000-b000-000000000001", Issue: 0,
		InReplyTo: -1, RepliesTo: -1, Reindexed: true,
		Blocks: 2, MentionTo: -1, CreatedAt: baseTime,
	}
	reply := first
	reply.ID = "5eed0000-0000-4000-b000-000000000002"
	reply.InReplyTo, reply.RepliesTo, reply.Reindexed = 0, 0, false
	f.run.plan.messages = []messagePlan{first, reply}
	f.run.plan.sessions = []string{"seed-batch-session"}
	if err := f.run.writeMessages(ctx); err != nil {
		t.Fatalf("write the messages: %v", err)
	}
	var blocks, current, removed, windowed int
	if err := f.database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where b.position is not null),
		       count(*) filter (where b.block_id = 'b3' and b.position is null
		         and b.made_at = $2 and b.changed_at = $2 and b.removed_at = $2
		         and b.excerpt <> ''),
		       (select count(*) from message_block_state s
		        where s.windows_owed_at is null and exists (
		          select 1 from embeddings e where e.kind = 'message_block'
		            and e.id like 'message/' || s.message_id::text || '#%'))
		from message_blocks b where b.message_id = $1::uuid
	`, first.ID, first.CreatedAt).Scan(&blocks, &current, &removed, &windowed); err != nil {
		t.Fatalf("read the reindexed message's blocks and windows: %v", err)
	}
	if blocks != 3 || current != 2 || removed != 1 || windowed != 2 {
		t.Fatalf("the reindexed message has %d blocks, %d current and %d removed by the later parser; %d messages have windows; want 3, 2, 1 and 2",
			blocks, current, removed, windowed)
	}
	var parent, block string
	if err := f.database.Pool.QueryRow(ctx, `
		select in_reply_to::text, replies_to_block from messages where id = $1::uuid
	`, reply.ID).Scan(&parent, &block); err != nil {
		t.Fatalf("read the message reply: %v", err)
	}
	if parent != first.ID || block != "message/"+first.ID+"#b1" {
		t.Fatalf("the reply names message %q and block %q; want %q and its b1", parent, block, first.ID)
	}
	var sessionMentions int
	if err := f.database.Pool.QueryRow(ctx, `
		select count(*) from refs where from_kind = 'message' and from_id = $1
		  and to_kind = 'session' and to_id = 'seed-batch-session'
	`, first.ID).Scan(&sessionMentions); err != nil {
		t.Fatalf("read the message's session mention: %v", err)
	}
	if sessionMentions != 1 {
		t.Fatalf("the message has %d session mentions; want 1", sessionMentions)
	}
}

type seedLockFixture struct {
	database *store.Store
	run      *seedRun
	author   string
	batches  int
}

func newSeedLockFixture(t *testing.T) *seedLockFixture {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ($1, 'Seed lock order', $2)`,
		seedLockProject, seedAuthor.ID); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'The seed''s comments', $3::jsonb, 'n')
	`, seedLockIssue, seedLockProject, seedActor); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
	kind, author, ok := graphstore.AuthorOf(seedAuthor)
	if !ok || kind != graphstore.KindPerson {
		t.Fatalf("the seed's author %s names no person of the store", seedAuthor.ID)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the author's node: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx,
		[]graphstore.Node{graphstore.PersonNode(author, seedAuthor, baseTime, graphstore.NoEvent)}, nil); err != nil {
		t.Fatalf("write the author's node: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the author's node: %v", err)
	}
	return &seedLockFixture{
		database: database,
		run: &seedRun{
			database: storetest.SingleConnection(t, database),
			out:      io.Discard,
			form:     versionstest.HeadForm,
			plan: &seedPlan{
				vocabulary: newVocabulary(),
				random:     newRandom(),
				projects:   []projectPlan{{Key: seedLockProject}},
				issues:     []issuePlan{{Key: seedLockIssue, Project: 0}},
			},
			random: rand.New(rand.NewPCG(randomSeed+1, randomSeed^0x5851f42d4c957f2d)),
		},
		author: author,
	}
}

func (f *seedLockFixture) nextBatch() (lower, upper graphstore.Node) {
	f.batches++
	at := baseTime.Add(time.Duration(f.batches) * time.Hour)
	comment := func(number int) commentPlan {
		return commentPlan{
			ID:    fmt.Sprintf("5eed0000-0000-4000-8000-%012d", number),
			Issue: 0, Document: -1, ReplyTo: -1, Ask: -1, RepliesTo: -1,
			Blocks: 2, CreatedAt: at, MentionTo: -1,
		}
	}
	f.run.plan.comments = []commentPlan{comment(2 * f.batches), comment(2*f.batches - 1)}
	nodes, _ := f.run.commentStoreWrite(0, len(f.run.plan.comments))
	return nodes[1], nodes[0]
}

func (f *seedLockFixture) startBatch(t *testing.T) (uint32, chan error) {
	t.Helper()
	ctx := context.Background()
	var pid int64
	if err := f.run.database.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend the seed runs on: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- f.run.writeComments(ctx) }()
	return uint32(pid), done
}

func (f *seedLockFixture) waitForHolder(t *testing.T, holders []pgx.Tx, pid uint32, done chan error, what string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), seedLockWait)
	defer cancel()
	var queuedBehind int
	if !testwait.Holds(seedLockWait, testwait.Poll, func() bool {
		select {
		case err := <-done:
			t.Fatalf("%s finished without waiting for any holder: %v", what, err)
		default:
		}
		for index, holder := range holders {
			if holder == nil {
				continue
			}
			queued, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatalf("inspect the locks %s waits on: %v", what, err)
			}
			if queued {
				queuedBehind = index
				return true
			}
		}
		return false
	}) {
		t.Fatalf("%s queued behind no holder within %s", what, seedLockWait)
	}
	return queuedBehind
}

func (f *seedLockFixture) requireUnblocked(t *testing.T, holder pgx.Tx, pid uint32, done chan error, held, why string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), seedLockWait)
	defer cancel()
	if !testwait.Holds(seedLockWait, testwait.Poll, func() bool {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("the batch while another transaction holds %s: %v", held, err)
			}
			return true
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, holder, pid)
		if err != nil {
			t.Fatalf("inspect the locks the batch waits on: %v", err)
		}
		if queued {
			t.Fatalf("the batch queued behind the holder of %s, waiting on %q with locks on %v: %s",
				held, seedLockStatement(t, f.database, pid), seedLockTables(t, f.database, pid), why)
		}
		return false
	}) {
		t.Fatalf("the batch did not finish within %s while another transaction holds %s", seedLockWait, held)
	}
}

func (f *seedLockFixture) requireWritten(t *testing.T, nodes ...graphstore.Node) {
	t.Helper()
	ids := make([]string, len(nodes))
	for index, node := range nodes {
		ids[index] = node.ID
	}
	var written int
	if err := f.database.Pool.QueryRow(context.Background(), `
		select count(*) from comments c
		where c.id = any($1::uuid[]) and c.node_kind = $2 and c.node_address = c.id::text
		  and exists (
			select 1 from graph_tuples t
			where t.from_kind = c.node_kind and t.from_id = c.node_address
			  and t.kind = $3 and t.to_kind = $4 and t.to_id = $5)
	`, ids, graphstore.KindComment, graphstore.TupleAuthoredBy, graphstore.KindPerson, f.author).Scan(&written); err != nil {
		t.Fatalf("read back what the batch wrote: %v", err)
	}
	if written != len(nodes) {
		t.Errorf("the batch wrote %d of its %d comments as a row naming its node with an authored_by tuple to %s", written, len(nodes), f.author)
	}
}

func beginSeedLockHolder(t *testing.T, database *store.Store) (pgx.Tx, func()) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin a holder: %v", err)
	}
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = tx.Rollback(context.Background())
	}
	t.Cleanup(release)
	return tx, release
}

func holdNewSeedLockNode(t *testing.T, holder pgx.Tx, node graphstore.Node) {
	t.Helper()
	madeBy, err := json.Marshal(node.MadeBy)
	if err != nil {
		t.Fatalf("encode the maker of node %s/%s: %v", node.Type.Kind(), node.ID, err)
	}
	if _, err := holder.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $3, $4, $5, '{}'::jsonb, $6, $7::jsonb, $8)`,
		node.Type.Kind(), node.ID, node.Type.Supertag(), node.Visibility, node.State, node.MadeAt, string(madeBy), node.SourceEvent); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", node.Type.Kind(), node.ID, err)
	}
}

func holdSeedLockNodeRow(t *testing.T, holder pgx.Tx, node graphstore.Node) {
	t.Helper()
	var id string
	if err := holder.QueryRow(context.Background(),
		`select id from graph_nodes where kind = $1 and id = $2 for no key update`, node.Type.Kind(), node.ID).Scan(&id); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", node.Type.Kind(), node.ID, err)
	}
}

func holdSeedLockTuple(t *testing.T, holder pgx.Tx, tuple graphstore.Tuple) {
	t.Helper()
	who, err := json.Marshal(tuple.Who)
	if err != nil {
		t.Fatalf("encode the writer of the held tuple: %v", err)
	}
	if _, err := holder.Exec(context.Background(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9)`,
		tuple.FromKind, tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID, tuple.At, string(who),
		tuple.SourceEvent, tuple.Asserted); err != nil {
		t.Fatalf("hold the tuple %s %s/%s: %v", tuple.Name(), tuple.FromKind, tuple.FromID, err)
	}
}

func requireSeedLockCommitted(t *testing.T, done chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), seedLockWait)
	defer cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the batch: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("the batch did not finish within %s after its holders let go", seedLockWait)
	}
}

var seedLockSpaces = regexp.MustCompile(`\s+`)

func seedLockStatement(t *testing.T, database *store.Store, pid uint32) string {
	t.Helper()
	var query string
	if err := database.Pool.QueryRow(context.Background(),
		`select query from pg_stat_activity where pid = $1`, pid).Scan(&query); err != nil {
		t.Fatalf("read the statement backend %d is running: %v", pid, err)
	}
	return strings.ToLower(seedLockSpaces.ReplaceAllString(query, " "))
}

func seedLockTables(t *testing.T, database *store.Store, pid uint32) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select distinct c.relname::text from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and c.relkind in ('r', 'p')
		order by 1`, pid)
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	return tables
}
