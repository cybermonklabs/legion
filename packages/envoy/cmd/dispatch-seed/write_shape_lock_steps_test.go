package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// TestTheSeedsLiveDocumentWriteTakesTheStoreLockOrder holds the seed's write of one document
// through the document service (writeLiveSpec, the writer of a --counts shape's subject issues'
// documents) to the lock order written on api/inbox_read.go's markInboxReadThreads, against a real
// Postgres. It takes no owner lock and no owner row, as writeDocument takes none: it writes the
// document's node through graphstore.Write, which appends the base attributes that node carries
// right after it, and then the document's row, which names the node by its ref_key, as the
// server's upload writes the two (api's storeArtifact). It then joins the document service's
// ledger to its transaction and seeds the document's text, its stored state in doc_updates; the
// ledger's write phase writes the version, whose insert writes the document's revision fence row
// (the trigger document_block_versions_owe), and the block index's plan: the fence row again, the
// blocks' nodes in ascending (kind, id) in one statement, and their document_blocks rows, which
// name those nodes. Only then, once the write phase has landed (Ledger.CommitReading), does it
// append what the index stated, under the sentinel, since no event recorded the version
// (graphstore.Caused).
//
// Each step is held, with one write of a new document per step, in a second transaction, and the
// test reads where the write's own backend waits and which tables it has written by then, as
// TestTheSeedsDocumentWriteTakesTheStoreLockOrder reads writeDocument. A first write that nothing
// holds comes before them, so the statements are prepared on the run's connection and the seq the
// index's first tuple draws is known.
func TestTheSeedsLiveDocumentWriteTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeedLockFixture(t)
	f.withDocumentService(t)

	warm := f.nextLiveDocument()
	before := f.lastTupleSeq(t)
	if err := f.run.writeLiveSpec(ctx, warm); err != nil {
		t.Fatalf("write a document nothing holds: %v", err)
	}
	// The tuples the write appends before the block index's: its document node's base attributes,
	// and whatever else the document service states ahead of the index in its write phase.
	var first int64
	if err := f.database.Pool.QueryRow(ctx, `
		select coalesce(min(seq), 0) from graph_tuples where seq > $1 and from_kind = $2 and from_id like $3 || '#%'
	`, before, refs.BlockNodeKind, f.run.plan.documents[warm].RefKey).Scan(&first); err != nil {
		t.Fatalf("read the seq of the block index's first tuple: %v", err)
	}
	if first == 0 {
		t.Fatal("the write that nothing holds appended no tuple of its document's blocks")
	}
	ahead := first - before - 1
	f.requireLiveDocumentWritten(t, warm)

	t.Run("the write takes no owner lock and no owner row", func(t *testing.T) {
		for _, held := range []struct {
			name string
			hold func(t *testing.T, holder pgx.Tx)
		}{
			{"the issue's owner lock", func(t *testing.T, holder pgx.Tx) {
				if err := store.LockOwner(ctx, holder, store.IssueOwner(seedLockIssue)); err != nil {
					t.Fatalf("hold the issue's owner lock: %v", err)
				}
			}},
			{"the issue's owner row", func(t *testing.T, holder pgx.Tx) {
				var open bool
				if err := holder.QueryRow(ctx,
					`select closed_at is null from issues where key = $1 for no key update`, seedLockIssue).Scan(&open); err != nil {
					t.Fatalf("hold the issue's row: %v", err)
				}
			}},
		} {
			index := f.nextLiveDocument()
			holder, release := beginSeedLockHolder(t, f.database)
			held.hold(t, holder)
			pid, done := f.startLiveDocument(t, index)
			f.requireUnblocked(t, holder, pid, done, held.name,
				"the seed's document write takes no owner lock or row; one that took it after its document's node took the owner out of the order")
			release()
			f.requireLiveDocumentWritten(t, index)
		}
	})

	holdTable := func(table string) func(*testing.T, pgx.Tx, int) {
		return func(t *testing.T, holder pgx.Tx, _ int) {
			t.Helper()
			if _, err := holder.Exec(ctx, "lock table "+table+" in share mode"); err != nil {
				t.Fatalf("hold the writes of %s: %v", table, err)
			}
		}
	}
	holdIndexTuple := func(t *testing.T, holder pgx.Tx, _ int) {
		t.Helper()
		var next int64
		if err := holder.QueryRow(ctx, `
			select coalesce(pg_sequence_last_value(pg_get_serial_sequence('graph_tuples', 'seq')::regclass), 0) + 1
		`).Scan(&next); err != nil {
			t.Fatalf("read the next seq of graph_tuples: %v", err)
		}
		if _, err := holder.Exec(ctx, `
			insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, 'held', 'held', 'held', 'held', 'held', $2, $3::jsonb, 0, true)
		`, next+ahead, baseTime, seedActor); err != nil {
			t.Fatalf("hold the seq of the block index's first tuple: %v", err)
		}
	}
	steps := []struct {
		name, table, statement string
		hold                   func(t *testing.T, holder pgx.Tx, index int)
	}{
		{"the document's node", "graph_nodes", seedNodeWrite, holdTable("graph_nodes")},
		{"the document's tuples", "graph_tuples", seedTupleAppend, holdTable("graph_tuples")},
		{"the document's row", "artifacts", "insert into artifacts (", holdTable("artifacts")},
		{"the document's stored state", "doc_updates", "with appended as ( insert into doc_updates", holdTable("doc_updates")},
		// The version's insert, whose trigger writes the fence row (document_block_versions_owe).
		{"the revision fence", "document_block_versions", "with head as (", holdTable("document_block_versions")},
		{"the block nodes", "graph_nodes", seedNodeWrite, f.holdLiveBlockNode},
		{"the block rows", "document_blocks", "insert into document_blocks (", holdTable("document_blocks")},
		{"the tuple append", "graph_tuples", seedTupleAppend, holdIndexTuple},
	}
	tables := make([]string, len(steps))
	for position, step := range steps {
		tables[position] = step.table
	}
	for at, step := range steps {
		t.Run("the write waits at "+step.name+" holding only the steps before it", func(t *testing.T) {
			index := f.nextLiveDocument()
			holder, release := beginSeedLockHolder(t, f.database)
			step.hold(t, holder, index)
			pid, done := f.startLiveDocument(t, index)
			f.waitForHolder(t, []pgx.Tx{holder}, pid, done, "the document write")
			running := strings.TrimSpace(seedLockStatement(t, f.database, pid))
			locked := seedLockWrites(t, f.database, pid)
			t.Logf("held at %s, the document write waits on: %s", step.name, running)
			t.Logf("held at %s, the document write holds write locks on: %v", step.name, locked)
			if !strings.HasPrefix(running, step.statement) {
				t.Errorf("the document write held at %s waits on %q, which is not the statement that takes it (%q)", step.name, running, step.statement)
			}
			for position, other := range steps {
				written := slices.Contains(tables[:at+1], other.table)
				switch has := slices.Contains(locked, other.table); {
				case position < at && !has:
					t.Errorf("the document write held at %s holds no lock on %s (it holds %v): it reached %s before %s, an earlier step",
						step.name, other.table, locked, step.name, other.name)
				case position > at && has && !written:
					t.Errorf("the document write held at %s already holds a lock on %s (it holds %v): it took %s, a later step, before %s",
						step.name, other.table, locked, other.name, step.name)
				}
			}
			release()
			requireSeedLockCommitted(t, done)
			f.requireLiveDocumentWritten(t, index)
			storetest.RequireNoMarkedCause(t, f.database, "the seed's live document write held at "+step.name)
		})
	}
}

// TestTheSeedsFileWriteTakesTheStoreLockOrder holds the seed's write of a copy's files
// (writeShapeFiles) to the lock order written on api/inbox_read.go's markInboxReadThreads, as
// TestTheSeedsObjectNodeWritesTakeTheStoreLockOrder holds the seed's other object batches: a
// batch writes its files' artifact nodes through graphstore.Write, in ascending (kind, id)
// whatever order it lists them in, which appends their base attributes right after them, at the
// sentinel, and only then their artifacts rows, each naming its node by its ref_key, and their
// versions. It takes no owner lock: the issue's is held for the whole run, and the batch must never
// queue behind it.
func TestTheSeedsFileWriteTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	f := newSeedLockFixture(t)
	files := func(numbers ...int) *shapePlan {
		shape := &shapePlan{}
		for _, number := range numbers {
			name := fmt.Sprintf("figure-%02d.png", number)
			shape.files = append(shape.files, shapeFilePlan{
				ID: fmt.Sprintf("5eed0000-0000-4000-d000-%012d", number), Issue: 0, Name: name,
				Slug: fmt.Sprintf("figure-%02d-png", number), CreatedAt: baseTime.Add(time.Duration(number) * time.Hour),
			})
		}
		return shape
	}
	// The batch is the first write of graphstore's statements on the run's one connection, whose
	// first prepare of the tuple append takes its lock on graph_tuples ahead of the node insert
	// (TestTheSeedsObjectNodeWritesTakeTheStoreLockOrder says why), so a batch of two issues that
	// nothing holds writes first, through the same two statements.
	f.run.plan.issues = append(f.run.plan.issues, issuePlan{
		Key: seedLockProject + "-2", Project: 0, Number: 2, Parent: -1, Rank: "n2", Status: "triage", CreatedAt: baseTime, Primary: -1,
	})
	issues := f.run.plan.issues
	f.run.plan.issues = issues[1:]
	if err := f.run.writeIssues(context.Background()); err != nil {
		t.Fatalf("write an issue nothing holds: %v", err)
	}
	f.run.plan.issues = issues
	shape := files(2, 1)
	nodes := make([]graphstore.Node, len(shape.files))
	for index, file := range shape.files {
		nodes[index] = graphstore.ArtifactNode(graphstore.ArtifactRefKey(seedLockIssue, seedLockProject, "", file.Slug),
			seedLockProject, "", shapeReaderActor, file.CreatedAt)
	}
	first := shape.files[0]
	f.followObjectBatch(t, objectBatch{
		run:      "the file batch",
		table:    "artifacts",
		owner:    ownerLock{name: "the issue's owner lock", owner: store.IssueOwner(seedLockIssue)},
		upper:    nodes[0],
		lower:    nodes[1],
		firstRow: "insert into artifacts (",
		rowLabel: "the artifacts row of " + first.Name,
		holdRow: `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
			values ($1::uuid, $2, $3, 'held-file', 'held', 'image', false, $4::jsonb, $5)`,
		rowArgs:   []any{first.ID, seedLockIssue, seedLockProject, seedActor, first.CreatedAt},
		write:     func(ctx context.Context) error { return f.run.writeShapeFiles(ctx, shape) },
		keyColumn: "ref_key",
	})
}

// TestTheSeedsQuestionAnswerTakesTheStoreLockOrder holds the seed's answer to a question-block
// ask of a --counts shape (answerQuestion) to the lock order written on api/inbox_read.go's
// markInboxReadThreads, against a real Postgres. It takes the ask's issue's owner lock first
// (store.LockOwners), before it reads the ask, as the answer route takes it (transitionAskTx); in
// the document service's ledger joined to its transaction, the one writer of an ask's answer state
// (Ledger.PlanSettle) queues the node write of what the answer states - the answerer's person node
// - and then the asks row, which the write phase writes in that order (asks.Settled.Queue); and
// once that phase has landed, the seed indexes the ask's parts, appends the ask.answered event and
// then the tuples of the answer under it (graphstore.Caused), the event before the tuples it
// causes.
//
// The run is followed through one hold of each step it takes of the store's order, every hold
// taken before it starts (lockstep.Follow): the owner lock, the answerer's node row, which is
// there already, as it is for every answer of a run but the first, and the asks row. A first answer
// nothing holds comes first. Each answer is of another question block of one spec, which the
// document service wrote and settled into its asks before the test starts.
func TestTheSeedsQuestionAnswerTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeedLockFixture(t)
	f.withDocumentService(t)
	const questions = 2
	markdown := ""
	for number := 1; number <= questions; number++ {
		markdown += fmt.Sprintf(":::ask{#lq%d urgency=\"med\" multiple=\"false\"}\nWhich way does question %d settle?\n:::\n\n", number, number)
	}
	spec := f.nextLiveDocument()
	f.run.plan.documents[spec].LiveSpec.Markdown = markdown
	if err := f.run.writeLiveSpec(ctx, spec); err != nil {
		t.Fatalf("write the spec of the questions: %v", err)
	}
	id := f.run.plan.documents[spec].ID
	if err := f.run.settleShapeDocuments(ctx, settleBound(2*questions), id); err != nil {
		t.Fatalf("settle the spec of the questions: %v", err)
	}
	if err := f.run.drainBlockIndex(ctx, settleBound(2*questions)); err != nil {
		t.Fatalf("drain the spec's block index: %v", err)
	}
	askOf := func(question int) string {
		t.Helper()
		var askID string
		if err := f.database.Pool.QueryRow(ctx, `
			select id::text from asks where block_artifact_id = $1::uuid and block_id = $2
		`, id, fmt.Sprintf("lq%d", question)).Scan(&askID); err != nil {
			t.Fatalf("read the ask of question block lq%d: %v", question, err)
		}
		return askID
	}
	at := baseTime.Add(time.Hour)
	if err := f.run.answerQuestion(ctx, seedLockIssue, askOf(1), at); err != nil {
		t.Fatalf("answer a question nothing holds: %v", err)
	}

	askID := askOf(2)
	owner := lockstep.HoldOwner(t, f.database, &lockstep.Hold{
		Name: "the issue's owner lock", Step: lockstep.StepOwner, Taken: true, Statement: lockstep.OwnerLockStatement,
		Unlocked: []string{"graph_nodes", "graph_tuples", "asks", "events"},
	}, store.IssueOwner(seedLockIssue))
	_, answerer, _ := graphstore.AuthorOf(shapeOtherActor)
	node := lockstep.HoldRow(t, f.database, &lockstep.Hold{
		Name: "the node row of " + graphstore.KindPerson + "/" + answerer, Step: lockstep.StepNode, Taken: true,
		Kind: graphstore.KindPerson, ID: answerer, Statement: seedNodeWrite, Unlocked: []string{"events"},
	}, `select 1 from graph_nodes where kind = $1 and id = $2 for no key update`, graphstore.KindPerson, answerer)
	row := lockstep.HoldRow(t, f.database, &lockstep.Hold{
		Name: "the asks row of " + askID, Step: lockstep.StepProjection, Taken: true,
		Statement: "update asks set state", Unlocked: []string{"events"},
	}, `select 1 from asks where id = $1::uuid for share`, askID)
	holds := []*lockstep.Hold{owner, node, row}
	pid, done := f.startWrite(t, func(ctx context.Context) error {
		return f.run.answerQuestion(ctx, seedLockIssue, askID, at.Add(time.Minute))
	})
	queued := lockstep.Follow(t, f.database, "the answer", pid, done, holds)
	if want := []*lockstep.Hold{owner, node, row}; !slices.Equal(queued, want) {
		t.Fatalf("the answer queued behind %s, want %s: it takes the issue's owner lock first, then the settle's node write and then the asks row",
			lockstep.HoldNames(queued), lockstep.HoldNames(want))
	}
	var state string
	var events int
	if err := f.database.Pool.QueryRow(ctx, `
		select a.state, (select count(*) from events e where e.issue_key = $2 and e.type = 'ask.answered' and e.payload->>'id' = $1)
		from asks a where a.id = $1::uuid
	`, askID, seedLockIssue).Scan(&state, &events); err != nil {
		t.Fatalf("read back the answer: %v", err)
	}
	if state != "answered" || events != 1 {
		t.Errorf("the answer left ask %s %s with %d ask.answered events, want answered with 1", askID, state, events)
	}
}

// withDocumentService gives the fixture's run the document service a --counts shape writes its
// subject issues' documents through, over the fixture's database, shut down when the test ends,
// and the editing room's store a document heavier than a new document may be grows through, as
// seedCounts gives a run both.
func (f *seedLockFixture) withDocumentService(t *testing.T) {
	t.Helper()
	f.run.documents = docs.New(docs.Deps{Store: f.database, Events: events.NewBroker(), Origins: seedOrigins})
	f.run.editingRoom = docs.NewPgVersioned(f.database)
	t.Cleanup(func() {
		if err := f.run.documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
}

// nextLiveDocument plans one more document of the fixture's issue that writeLiveSpec writes: one
// requirement block, whose id its markdown names, so its block node's address is known before the
// write mints the id of the paragraph inside it. It answers the document's index in the plan.
func (f *seedLockFixture) nextLiveDocument() int {
	f.batches++
	slug := fmt.Sprintf("seed-lock-live-%d", f.batches)
	f.run.plan.documents = append(f.run.plan.documents, documentPlan{
		ID:   fmt.Sprintf("5eed0000-0000-4000-c000-%012d", f.batches),
		Slug: slug, RefKey: seedLockIssue + "/" + slug, Issue: 0, Project: 0, Versions: 1, Chain: -1,
		LiveSpec: &liveSpecPlan{
			Actor: seedAuthor, Markdown: ":::requirement{#r1}\nThe read succeeds.\n:::\n", Name: slug + ".md", Blocks: 2,
		},
	})
	return len(f.run.plan.documents) - 1
}

// holdLiveBlockNode holds the node row of the requirement block r1 of document index as a row
// another transaction inserted and has not committed: the address the block index writes a block's
// node at, the document's ref_key, '#' and the block's id.
func (f *seedLockFixture) holdLiveBlockNode(t *testing.T, holder pgx.Tx, index int) {
	t.Helper()
	holdNewSeedLockNode(t, holder, graphstore.Node{
		Kind: refs.BlockNodeKind, ID: f.run.plan.documents[index].RefKey + "#r1", Supertag: refs.BlockSupertag,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
		MadeAt: baseTime, MadeBy: seedAuthor, SourceEvent: graphstore.NoEvent,
	})
}

// startLiveDocument runs writeLiveSpec over the planned document on the run's one connection and
// answers that connection's backend and the channel the write's result arrives on.
func (f *seedLockFixture) startLiveDocument(t *testing.T, index int) (uint32, chan error) {
	t.Helper()
	return f.startWrite(t, func(ctx context.Context) error { return f.run.writeLiveSpec(ctx, index) })
}

// lastTupleSeq is the seq graph_tuples last drew.
func (f *seedLockFixture) lastTupleSeq(t *testing.T) int64 {
	t.Helper()
	var last int64
	if err := f.database.Pool.QueryRow(context.Background(), `
		select coalesce(pg_sequence_last_value(pg_get_serial_sequence('graph_tuples', 'seq')::regclass), 0)
	`).Scan(&last); err != nil {
		t.Fatalf("read the last seq of graph_tuples: %v", err)
	}
	return last
}

// requireLiveDocumentWritten holds a write to what it writes: the document's stored state, and
// every block row of it naming its block's node, a node of the store with its in_document tuple.
func (f *seedLockFixture) requireLiveDocumentWritten(t *testing.T, index int) {
	t.Helper()
	document := f.run.plan.documents[index]
	var updates, rows, named, stated int
	if err := f.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from doc_updates where artifact_id = $1::uuid),
		       count(*),
		       count(*) filter (where exists (
		           select 1 from graph_nodes n where n.kind = b.node_kind and n.id = b.node_address)),
		       count(*) filter (where exists (
		           select 1 from graph_tuples t
		           where t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = $2))
		from document_blocks b where b.artifact_id = $1::uuid
	`, document.ID, refs.TupleInDocument).Scan(&updates, &rows, &named, &stated); err != nil {
		t.Fatalf("read back document %s: %v", document.RefKey, err)
	}
	if updates == 0 || rows != document.LiveSpec.Blocks || named != rows || stated != rows {
		t.Errorf("the write left document %s with %d stored updates and %d block rows, %d naming a node of the store and %d with an in_document tuple, want a stored update and %d of each",
			document.RefKey, updates, rows, named, stated, document.LiveSpec.Blocks)
	}
}
