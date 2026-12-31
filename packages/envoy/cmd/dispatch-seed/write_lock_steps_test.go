package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
			form:     versions.HeadForm,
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
		t.Fatalf("encode the maker of node %s/%s: %v", node.Kind, node.ID, err)
	}
	if _, err := holder.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $3, $4, $5, '{}'::jsonb, $6, $7::jsonb, $8)`,
		node.Kind, node.ID, node.Supertag, node.Visibility, node.State, node.MadeAt, string(madeBy), node.SourceEvent); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", node.Kind, node.ID, err)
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
