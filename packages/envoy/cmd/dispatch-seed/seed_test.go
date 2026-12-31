package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.RunProcesses(0, 0, func(int) int { return testwait.Run(m) }, false))
}

func createSeedOutputFile(testName string, seedIndex int) (*os.File, error) {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, testName)
	return os.CreateTemp(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"),
		fmt.Sprintf("dispatch-seed-%s-seed-%d-*.log", name, seedIndex))
}

func seedOutputFile(t *testing.T, seedIndex int) *os.File {
	t.Helper()
	file, err := createSeedOutputFile(t.Name(), seedIndex)
	if err != nil {
		t.Fatalf("create output file for %s seed %d: %v", t.Name(), seedIndex, err)
	}
	t.Logf("%s seed %d output: %s", t.Name(), seedIndex, file.Name())
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close output file for %s seed %d: %v", t.Name(), seedIndex, err)
		}
	})
	return file
}

func seedAtOnce(t *testing.T, scale float64, databases ...*store.Store) []*seedRun {
	t.Helper()
	runs := make([]*seedRun, len(databases))
	failures := make([]error, len(databases))
	outputs := make([]*os.File, len(databases))
	stores := make([]*store.Store, len(databases))
	for index, database := range databases {
		outputs[index], stores[index] = seedOutputFile(t, index+1), seedStoreOf(t, database)
	}
	var seeds sync.WaitGroup
	for index, database := range stores {
		seeds.Go(func() {
			started := time.Now()
			runs[index], failures[index] = seed(context.Background(), database, newSizes(scale), outputs[index])
			t.Logf("seed %d of %d at scale %v in %s", index+1, len(databases), scale,
				time.Since(started).Round(time.Millisecond))
		})
	}
	seeds.Wait()
	for index, failure := range failures {
		if failure != nil {
			t.Fatalf("seed %d of %d at scale %v: %v", index+1, len(databases), scale, failure)
		}
	}
	return runs
}

const testScale = 0.01

const seededPairs = `
	with stored as (select issue_key, session_id, first_at from issue_sessions),
	     logged as (select issue_key, actor->>'id' as session_id, min(created_at) as first_at
	                  from events
	                 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
	                 group by 1, 2)
	select (select count(*) from logged), (select count(*) from stored),
	       (select count(*) from (select * from stored except all select * from logged) extra),
	       (select count(*) from (select * from logged except all select * from stored) missing)`

func checkSeededPairs(t testing.TB, database *store.Store) {
	t.Helper()
	var logged, stored, extra, missing int
	if err := database.Pool.QueryRow(context.Background(), seededPairs).Scan(&logged, &stored, &extra, &missing); err != nil {
		t.Fatalf("read the seeded pairs: %v", err)
	}
	if stored == 0 {
		t.Errorf("issue_sessions holds no pair after the seed, of the %d main's group by reads from its events", logged)
	}
	if extra+missing > 0 {
		t.Errorf("issue_sessions differs from main's group by over the seeded events: it holds %d rows the group by does not, and lacks %d of the group by's %d",
			extra, missing, logged)
	}
	t.Logf("issue_sessions holds %d pairs; main's group by over the seeded events reads %d", stored, logged)
}

// TestSeedPopulatesIssueSessionsThroughTheTrigger calls the seed's own event writer
// (seedRun.writeEvents: its plan of the log, its COPY into events and the commit of each batch) on
// a small fixture (writeFixtureEvents), on a fresh database migrated to this head on an empty log
// (storetest.Open, the state Seed's own migration of an empty database leaves). The COPY writes
// every (issue, session) pair through 20261204124951's insert trigger, which fires at the batch's
// commit. The writer is held to issue_sessions equalling main's group by over events, with more
// than 0 pairs (checkSeededPairs).
//
// The fixture is one project, one issue, two sessions and six events. Six is the most events whose
// document share (artifactEventShare, 16%) rounds to none: the fixture holds no document, and
// writeEvents refuses a plan that holds fewer rows than its budget. The issue takes the first four
// events and the project the last two (eventBudgets). The sessions write turns 0 to 2 of every
// five (eventTurns, fillerActor): on the issue, the first session writes the events at positions 0
// and 2 and the second the one at 1, so the issue holds two pairs, and the first session's is at
// its earlier event's time, which the group by's first_at holds the trigger to. The session event
// at position 5 is the project's and names no pair.
//
// The seed's other writers of events, the asks' opening events (writeAsks) and the deliveries
// (writeDeliveries), are held to the same check over a whole seed in TestSeedAtASmallScale.
//
// Control: a second database, written by the same fixture with events_issue_sessions_inserted
// disabled, holds no pair, and the check must fail it.
func TestSeedPopulatesIssueSessionsThroughTheTrigger(t *testing.T) {
	t.Parallel()
	seeded, control := storetest.Open(t), storetest.Open(t)
	if _, err := control.Pool.Exec(context.Background(),
		`alter table events disable trigger events_issue_sessions_inserted`); err != nil {
		t.Fatalf("disable events_issue_sessions_inserted on the control's database: %v", err)
	}
	writeFixtureEvents(t, "the seeded database", seeded)
	writeFixtureEvents(t, "the control's database", control)
	checkSeededPairs(t, seeded)
	explaintest.RequireControlFails(t, "a seed with events_issue_sessions_inserted disabled", "the control",
		"a seed whose COPY writes the pairs through the trigger from one that writes none", nil,
		func(tb testing.TB) { checkSeededPairs(tb, control) })
}

func writeFixtureEvents(t *testing.T, what string, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	const project, issue = "SEED1", "SEED1-1"
	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ($1, 'Seed events', $2)`,
		project, seedAuthor.ID); err != nil {
		t.Fatalf("create the project on %s: %v", what, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'The seed''s events', $3::jsonb, 'n')
	`, issue, project, seedActor); err != nil {
		t.Fatalf("create the issue on %s: %v", what, err)
	}
	fixture := sizes{Events: 6, Sessions: 2}
	plan := &seedPlan{
		sizes:    fixture,
		projects: []projectPlan{{Key: project}},
		issues:   []issuePlan{{Key: issue, Project: 0, Status: model.IssueStatusTriage}},
	}
	plan.planSessions()
	run := &seedRun{database: database, sizes: fixture, out: io.Discard, plan: plan, legion: newLegionPlan(fixture)}
	if err := run.writeEvents(ctx); err != nil {
		t.Fatalf("write the fixture's events on %s: %v", what, err)
	}
}

func TestSeedReplyPlansInheritTheirOwnersAndAskThreads(t *testing.T) {
	t.Parallel()
	s := newSizes(testScale)
	plan := newPlan(s, newLegionPlan(s))
	var issueBlocks, projectBlocks int
	for index, ask := range plan.asks {
		if ask.BlockDoc < 0 {
			continue
		}
		wantIssue := plan.documents[ask.BlockDoc].Issue
		wantDocument := -1
		if wantIssue < 0 {
			wantDocument = ask.BlockDoc
			projectBlocks++
		} else {
			issueBlocks++
		}
		if ask.Issue != wantIssue || ask.Document != wantDocument {
			t.Errorf("ask %d on block document %d has owner (%d,%d), want (%d,%d)",
				index, ask.BlockDoc, ask.Issue, ask.Document, wantIssue, wantDocument)
		}
	}
	if issueBlocks == 0 || projectBlocks == 0 {
		t.Errorf("block asks: issue-owned=%d project-owned=%d, want both", issueBlocks, projectBlocks)
	}
	for index, comment := range plan.comments {
		parent := comment.ReplyTo
		if comment.RepliesTo >= 0 {
			parent = comment.RepliesTo
		}
		if parent >= 0 {
			owner := plan.comments[parent]
			if comment.Issue != owner.Issue || comment.Document != owner.Document || comment.Ask != owner.Ask {
				t.Errorf("comment %d replies to %d but owner/thread (%d,%d,%d) differs from (%d,%d,%d)",
					index, parent, comment.Issue, comment.Document, comment.Ask, owner.Issue, owner.Document, owner.Ask)
			}
		}
		if comment.Ask >= 0 {
			ask := plan.asks[comment.Ask]
			if comment.Issue != ask.Issue || comment.Document != ask.Document {
				t.Errorf("comment %d answers ask %d but its owner (%d,%d) differs from (%d,%d)",
					index, comment.Ask, comment.Issue, comment.Document, ask.Issue, ask.Document)
			}
		}
	}
}

// TestSeedRefusesAFilledDatabaseWithoutMigratingIt holds the seed to refusing a database that
// already holds rows before it has written anything to it, its migrations included. A
// --database-url that names a database in use by mistake is the case the order decides: applying
// this release's migrations to somebody else's database is not something the refusal that follows
// takes back.
//
// Each case reads schema_migrations before and after, whole and in order. A database with no
// Dispatch schema carries no such table, so "it did not change" is "it is still not there": a
// migrate-first run creates schema_migrations before it applies anything (store.prepareVersionTable),
// so it shows there whichever migration it then fails on.
func TestSeedRefusesAFilledDatabaseWithoutMigratingIt(t *testing.T) {
	t.Parallel()
	t.Run("a database that is not Dispatch's", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		for _, statement := range []string{
			`drop schema public cascade`,
			`create schema public`,
			`create table projects (key text primary key, owner text not null)`,
			`insert into projects (key, owner) values ('ledger', 'somebody else')`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if before := migrationVersionsOf(t, database); before != nil {
			t.Fatalf("the database carries schema_migrations %v before the seed was pointed at it", before)
		}

		err := Seed(ctx, Options{DatabaseURL: databaseURLOf(t, database), Sizes: newSizes(testScale),
			Migrate: true, Out: io.Discard})
		assertFilledDatabaseRefusal(t, err, "1 projects rows")

		if after := migrationVersionsOf(t, database); after != nil {
			t.Errorf("the seed migrated the database it refused: schema_migrations holds %v", after)
		}
		var dispatchTable bool
		if err := database.Pool.QueryRow(ctx, `select to_regclass('issues') is not null`).Scan(&dispatchTable); err != nil {
			t.Fatalf("look for the issues table: %v", err)
		}
		if dispatchTable {
			t.Error("the seed created Dispatch's issues table in the database it refused")
		}
	})

	t.Run("a Dispatch database that already holds rows", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee, next_number, created_at, last_seq)
			values ('INUSE', 'a database in use', 'seed@dispatch.invalid', 1, now(), 0)
		`); err != nil {
			t.Fatalf("fill the database: %v", err)
		}
		before := migrationVersionsOf(t, database)
		if len(before) == 0 {
			t.Fatal("the test database records no migration, so its before and after compare nothing")
		}

		err := Seed(ctx, Options{DatabaseURL: databaseURLOf(t, database), Sizes: newSizes(testScale),
			Migrate: true, Out: io.Discard})
		assertFilledDatabaseRefusal(t, err, "1 projects rows")

		if after := migrationVersionsOf(t, database); !slices.Equal(after, before) {
			t.Errorf("schema_migrations holds %v after the refusal and held %v before it", after, before)
		}
	})

	t.Run("an empty database and an empty schema both pass", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		if err := refuseFilledDatabase(ctx, database); err != nil {
			t.Errorf("a migrated database holding no row was refused: %v", err)
		}
		for _, statement := range []string{`drop schema public cascade`, `create schema public`} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		if err := refuseFilledDatabase(ctx, database); err != nil {
			t.Errorf("a database carrying no table at all was refused: %v", err)
		}
	})
}

func seedStoreOf(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	opened, err := openSeedStore(context.Background(), databaseURLOf(t, database))
	if err != nil {
		t.Fatalf("open the store the way the seed does: %v", err)
	}
	t.Cleanup(opened.Pool.Close)
	return opened
}

func databaseURLOf(t *testing.T, database *store.Store) string {
	t.Helper()
	return database.Pool.Config().ConnString()
}

func migrationVersionsOf(t *testing.T, database *store.Store) []int {
	t.Helper()
	ctx := context.Background()
	var present bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('schema_migrations') is not null`).Scan(&present); err != nil {
		t.Fatalf("look for schema_migrations: %v", err)
	}
	if !present {
		return nil
	}
	rows, err := database.Pool.Query(ctx, `select version from schema_migrations order by version`)
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return versions
}

func assertFilledDatabaseRefusal(t *testing.T, err error, counted string) {
	t.Helper()
	if err == nil {
		t.Error("the seed accepted a database that already holds rows")
		return
	}
	for _, want := range []string{"the database already holds data", counted} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
}

func holdTable(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds %s: %v", table, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("lift the %s holder's statement_timeout: %v", table, err)
	}
	if _, err := holder.Exec(ctx, `lock table `+table+` in access exclusive mode`); err != nil {
		t.Fatalf("hold %s: %v", table, err)
	}
	return holder
}

var (
	armKindLiteral   = regexp.MustCompile(`'([a-z_]+)'::text AS kind`)
	armToKindLiteral = regexp.MustCompile(`'([a-z_]+)'::text AS to_kind`)
)
