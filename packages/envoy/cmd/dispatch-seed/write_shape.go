package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/pgdsn"
)

// settleBound is how long the seed waits for the document service to settle documents of blocks
// blocks together and for the block index to drain what that settlement leaves owed: two minutes,
// and a second more for every 100 blocks, since the INFRA-1196-shaped spec holds about 2,300
// blocks at production-10x and the copies' documents far more.
func settleBound(blocks int) time.Duration {
	return 2*time.Minute + time.Duration(blocks/100)*time.Second
}

// seedShape fills the database databaseURL names with the shape counts names (seedCounts), with no
// migration of its own, whatever --no-migrate says: the database is a clone of the server's
// migrated template, as the template step makes one (templateStep), so a migration here would be
// a seed's own, which a measure's data set never takes. Before any write it refuses a database that
// already holds data (refuseFilledDatabase) and one the migrations of the seed's build have not
// reached (refuseUnmigratedDatabase), then prints `dispatch-seed: the seed ran no migration`.
// shapeName is the shape's name where the caller was handed one (the template step's --shape),
// and "" for a counts file alone. sharedBudget bounds the template seed's connections when its
// process shares the Go tests' server.
func seedShape(ctx context.Context, databaseURL, shapeName string, counts ShapeCounts, subjectsPath string, out io.Writer, sharedBudget bool) error {
	database, err := openShapeStore(ctx, databaseURL, sharedBudget)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	if err := refuseFilledDatabase(ctx, database); err != nil {
		return err
	}
	if err := refuseUnmigratedDatabase(ctx, database, databaseURL); err != nil {
		return err
	}
	fmt.Fprintln(out, "dispatch-seed: the seed ran no migration")
	return seedCounts(ctx, database, shapeName, counts, subjectsPath, out)
}

// openShapeStore keeps the usual store outside the shared budget. Inside it, the shared pool
// (2), rooms (4), room appends (8), compaction (2), horizon (2), and both template connections
// fit one testdb.SlotConnections (20) slot. CheckVersions' direct connection closes before the
// document service starts. Separate pools keep the store's own configuration and sizes.
func openShapeStore(ctx context.Context, databaseURL string, sharedBudget bool) (*store.Store, error) {
	if !sharedBudget {
		return store.Open(ctx, databaseURL)
	}
	config, err := store.PoolConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.MaxConns = 2
	config.MinConns = min(config.MinConns, config.MaxConns)
	config.MinIdleConns = min(config.MinIdleConns, config.MaxConns)
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError("--template-on", databaseURL, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, pgdsn.ConnectError("--template-on", databaseURL, err)
	}
	return &store.Store{Pool: store.NewPool(pool)}, nil
}

// refuseUnmigratedDatabase refuses database, which databaseURL names, where its newest applied
// migration is not the newest the seed's build embeds, naming both, or where a migration of the
// build below that newest one is not applied (store.CheckVersions' Pending), naming how many: a
// --counts seed runs no migration, so it fills only a database the migrations have reached.
//
// The build's newest migration is read through the check: each embedded file is either recorded
// on the database or pending, so it is the newest of the pending files and of the recorded versions
// that have a file (all but the check's NoFile).
func refuseUnmigratedDatabase(ctx context.Context, database *store.Store, databaseURL string) error {
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("read the database's migrations: %w", err)
	}
	var recorded []int
	if present, err := schemaCarriesTable(ctx, database, "schema_migrations"); err != nil {
		return err
	} else if present {
		rows, err := database.Pool.Query(ctx, `select version from schema_migrations`)
		if err == nil {
			recorded, err = pgx.CollectRows(rows, pgx.RowTo[int])
		}
		if err != nil {
			return fmt.Errorf("read the database's migrations: %w", err)
		}
	}
	applied, embedded := 0, 0
	for _, version := range recorded {
		applied = max(applied, version)
		if !slices.Contains(check.NoFile, version) {
			embedded = max(embedded, version)
		}
	}
	for _, name := range check.Pending {
		number, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(number)
		if err != nil {
			return fmt.Errorf("read the version of the build's migration %s: %w", name, err)
		}
		embedded = max(embedded, version)
	}
	const why = "a --counts seed runs no migration, so it fills only a database the migrations have reached, such as a clone of the server's migrated template, which --template-on makes"
	switch {
	case len(recorded) == 0:
		return fmt.Errorf("the database records no migration, and this build's newest is %d: %s", embedded, why)
	case applied != embedded:
		return fmt.Errorf("the database's newest migration is %d, and this build's newest is %d: %s", applied, embedded, why)
	case len(check.Pending) > 0:
		return fmt.Errorf("the database's newest migration is %d, this build's newest, and %d of this build's migrations below it are not applied: %s", applied, len(check.Pending), why)
	}
	return nil
}

// seedCounts fills an open, migrated, empty database with the shape counts names (shape.go), through
// the writers of the default data set where a row of the shape is one of theirs, settles the work
// the writes owe, and writes the --subjects file when subjectsPath is not empty. At the `empty`
// shape it writes the harness's people alone, and the subjects file says the shape is empty.
// shapeName is the shape's name, which each shape-seed-document line names (growLiveDocument), or
// "" where the caller was handed none.
//
// The steps run in the order the rows need. The issues come before every row that names one, the
// documents written as rows and the other issues' own events before the document service writes
// anything, so its events take ids and seqs past theirs. The document service writes A's spec,
// the INFRA-1196-shaped issue's spec and role documents and every document of the copies, settles
// each and drains the block index; each of the five specs is written in the transaction of its
// issue's create, which appends the issue's issue.created, its first event, through the broker
// the service appends through (createLiveDocument). The seed then answers the INFRA-1196-shaped
// spec's question-block asks in the document service's ledger and settles and drains again, and
// only then shuts the service down. The asks, comments, messages, files and priorities follow,
// then the day's events, which take the newest ids, and last the event publication, the counters
// and the owed work.
func seedCounts(ctx context.Context, database *store.Store, shapeName string, counts ShapeCounts, subjectsPath string, out io.Writer) error {
	if err := counts.validate(); err != nil {
		return err
	}
	if counts.isEmpty() {
		run := &seedRun{database: database, out: out, started: time.Now(), plan: &seedPlan{}}
		if err := run.inTransaction(ctx, run.writeShapePeople); err != nil {
			return err
		}
		fmt.Fprintln(out, "dispatch-seed: the empty shape writes the harness's people, alice and bob, and no other row")
		return writeJSONFile(subjectsPath, "the subjects file", emptySubjects())
	}

	// The document service the subject issues' documents are written through: no server, as
	// cmd/dispatch's document subcommands hold one (gatedDocumentService), over the seed's origins
	// so the documents' links are read as the seed's text is, and the broker it appends through,
	// which the subject issues' creates append through too.
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: seedOrigins})
	shutDown := false
	defer func() {
		if !shutDown {
			_ = documents.Shutdown(context.WithoutCancel(ctx))
		}
	}()

	shape, err := newShapePlan(counts)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "dispatch-seed: shape of %d projects and %d issues (%d in %s, %d open), a subject issue of %d comments (%d with a # candidate), %d asks and %d block asks, a spec of %d bytes, %d other open asks (%d on the reader), %d documents written through the document service, %d priorities, %d events on %s, random seed %d, base time %s\n",
		len(shape.plan.projects), len(shape.plan.issues), counts.ProjectIssues, shapeProjectKey, counts.ProjectOpenIssues,
		counts.SubjectIssue.Comments, counts.SubjectIssue.Candidates, counts.SubjectIssue.Asks, counts.SubjectIssue.BlockAsks,
		counts.SubjectIssue.SpecBytes, counts.OtherOpenAsks, counts.ReaderWaitingAsks, len(shape.liveDocuments)+1,
		counts.Priorities, counts.DayEvents, shapeEventsDay, randomSeed, baseTime.Format(time.RFC3339))

	run := &seedRun{
		database:    database,
		out:         out,
		started:     time.Now(),
		plan:        shape.plan,
		bands:       map[string]int{},
		random:      newRunRandom(),
		documents:   documents,
		broker:      broker,
		editingRoom: docs.NewPgVersioned(database),
		shape:       shapeName,
		writers:     shapeBatchWriters,
	}
	// The priorities are the default data set's (writePriorities), at the count of the shape and
	// with no member: the advances relations are the plan's sizes, which the shape leaves at 0.
	run.sizes.Priorities = counts.Priorities
	if err := run.readSchemaTables(ctx); err != nil {
		return err
	}
	if err := run.runSteps(ctx, []runStep{
		{"people and projects", run.writeShapeProjects},
		{"issues", run.writeIssues},
		{"pull request link", func(ctx context.Context) error { return run.writeShapePullRequest(ctx, shape) }},
		{"documents", run.writeDocuments},
		{"issue events", run.writeShapeIssueEvents},
		{"rows' block index", run.drainRowsBlockIndex},
		{"subject spec", func(ctx context.Context) error { return run.writeShapeSpec(ctx, shape) }},
		{"subject issues' documents", func(ctx context.Context) error { return run.writeShapeDocuments(ctx, shape) }},
		{"question answers", func(ctx context.Context) error {
			if err := run.answerShapeQuestions(ctx, shape); err != nil {
				return err
			}
			shutDown = true
			return documents.Shutdown(ctx)
		}},
		{"asks", func(ctx context.Context) error {
			if err := run.numberShapeAskEvents(ctx); err != nil {
				return err
			}
			return run.writeAsks(ctx)
		}},
		{"comments", run.writeComments},
		{"messages", run.writeMessages},
		{"files", func(ctx context.Context) error { return run.writeShapeFiles(ctx, shape) }},
		{"priorities", run.writePriorities},
		{"day's events", func(ctx context.Context) error { return run.writeShapeDayEvents(ctx, shape) }},
		{"event publication", run.publishShapeEvents},
		{"event counters", run.settleShapeEventCounters},
		{"owed work", run.settleOwedWork},
		{"term statistics", run.buildTermStatistics},
		{"vacuum", run.vacuum},
	}); err != nil {
		return err
	}
	if err := writeJSONFile(subjectsPath, "the subjects file", shape.subjects); err != nil {
		return err
	}
	fmt.Fprintf(out, "dispatch-seed: the shape is seeded in %s\n", time.Since(run.started).Round(time.Millisecond))
	return nil
}

// writeShapePeople writes the harness's people, alice (the reader) and bob (the other person,
// resetLogins of e2e/api.ts), as people who have signed in, so a write naming one is not refused
// (api/issue_assignee.go's allowedLogin). Every shape writes them, the empty one included.
func (r *seedRun) writeShapePeople(ctx context.Context, tx pgx.Tx) error {
	for _, login := range []string{shapeReaderLogin, shapeOtherLogin} {
		if _, err := tx.Exec(ctx, `
			insert into people (email, signed_in_at) values ($1, $2) on conflict (email) do nothing
		`, login, baseTime); err != nil {
			return fmt.Errorf("person %s: %w", login, err)
		}
	}
	return nil
}

// writeShapeProjects writes the two people of the shape (writeShapePeople), then each project of
// the plan - P, the other projects and the marker project M - each with bob as its default
// assignee.
func (r *seedRun) writeShapeProjects(ctx context.Context) error {
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.writeShapePeople(ctx, tx); err != nil {
			return err
		}
		for index, project := range r.plan.projects {
			if _, err := tx.Exec(ctx, `
				insert into projects (key, name, default_assignee, default_repo, next_number, created_at, last_seq)
				values ($1, $2, $3, $4, 1, $5, 0)
			`, project.Key, project.Name, shapeOtherLogin, project.Repo, baseTime.Add(time.Duration(index)*time.Second)); err != nil {
				return fmt.Errorf("project %s: %w", project.Key, err)
			}
		}
		return nil
	})
}

// writeShapePullRequest links the subject issue to its pull request, the link the issue page
// reads the pull request's checks through.
func (r *seedRun) writeShapePullRequest(ctx context.Context, shape *shapePlan) error {
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_pr')
		`, shape.subjects.SubjectIssue, shape.subjects.PullRequestURL)
		return err
	})
}

// writeShapeSpec writes the subject issue's spec through the document service (writeLiveSpec, the
// steps of the issue create), has the service settle it now so the spec's question blocks are
// asks, and drains what that settlement leaves owed to the block index: the spec's and its block
// asks' index and embedding windows, with the server's own tick.
func (r *seedRun) writeShapeSpec(ctx context.Context, shape *shapePlan) error {
	if err := r.writeLiveSpec(ctx, 0); err != nil {
		return err
	}
	specID := shape.subjects.SpecArtifactID
	bound := settleBound(shape.counts.SubjectIssue.SpecBytes / 64)
	if err := r.settleShapeDocuments(ctx, bound, specID); err != nil {
		return err
	}
	if err := r.drainBlockIndex(ctx, bound); err != nil {
		return err
	}
	return r.checkBlockAsks(ctx, specID, shape.subjects.SubjectIssue, shape.counts.SubjectIssue.BlockAsks)
}

// checkBlockAsks refuses a settlement that opened another number of block asks on the document
// artifactID of issue than want, its question blocks.
func (r *seedRun) checkBlockAsks(ctx context.Context, artifactID, issue string, want int) error {
	var blockAsks int
	if err := r.database.Pool.QueryRow(ctx, `
		select count(*) from asks where block_artifact_id = $1::uuid and state = 'open'
	`, artifactID).Scan(&blockAsks); err != nil {
		return fmt.Errorf("count the block asks of %s's spec: %w", issue, err)
	}
	if blockAsks != want {
		return fmt.Errorf("settlement opened %d block asks on %s, not the %d the counts name", blockAsks, issue, want)
	}
	return nil
}

// settleShapeDocuments has the document service settle each document of artifactIDs that owes a
// settlement at once (docs.Service.SettleNow, which the server's own tests use for the same wait)
// and waits, at most bound, until the pending-settlement row each seeded update wrote is gone.
func (r *seedRun) settleShapeDocuments(ctx context.Context, bound time.Duration, artifactIDs ...string) error {
	const pending = `select array(select artifact_id::text from doc_settlements_pending where artifact_id = any($1::uuid[]))`
	var owed []string
	if err := r.database.Pool.QueryRow(ctx, pending, artifactIDs).Scan(&owed); err != nil {
		return fmt.Errorf("read which documents owe a settlement: %w", err)
	}
	if len(owed) == 0 {
		return nil
	}
	for _, artifactID := range owed {
		r.documents.SettleNow(artifactID)
	}
	return waitFor(ctx, fmt.Sprintf("the settlement of %d documents", len(owed)), bound, func() (bool, error) {
		if err := r.database.Pool.QueryRow(ctx, pending, owed).Scan(&owed); err != nil {
			return false, fmt.Errorf("read which documents still owe a settlement: %w", err)
		}
		return len(owed) == 0, nil
	})
}

// drainBlockIndex runs the block index tick (docs.Service.ReconcileBlockIndex), the server's own
// pass over what a version write and a settlement leave owed, until a tick finds nothing to do,
// for at most bound: the documents' blocks, their block asks' parts, and the windows of both. A
// document above deferBlockIndexBlocks blocks leaves its whole index to this tick.
func (r *seedRun) drainBlockIndex(ctx context.Context, bound time.Duration) error {
	var cursors docs.BlockIndexCursors
	return waitFor(ctx, "the block index to drain", bound, func() (bool, error) {
		tick, err := r.documents.ReconcileBlockIndex(ctx, cursors, nil)
		if err != nil {
			return false, fmt.Errorf("run the block index tick: %w", err)
		}
		cursors = tick.Cursor
		worked := tick.Documents + tick.Items + tick.ItemBlocks + tick.Texts + tick.Windows + tick.Retired +
			tick.Marked + tick.ObjectNodes + tick.OrphansGone
		if tick.Full || worked > 0 {
			return false, nil
		}
		if owed := tick.OwedDocuments + tick.OwedTexts + tick.OwedItems + tick.OwedItemBlocks; owed > 0 {
			return false, fmt.Errorf("the block index tick did nothing and left %d documents, %d texts, %d items and %d item blocks owed",
				tick.OwedDocuments, tick.OwedTexts, tick.OwedItems, tick.OwedItemBlocks)
		}
		return true, nil
	})
}

// rowsBlockIndexBound is how long the seed waits for the block index tick to drain the work the
// rows written before the document service leave owed (drainRowsBlockIndex): two minutes, a second
// more for every 100 sources and documents owed an index, and one for every page of events after
// the build's cursor (blockIndexEventPage, 1,000), the most one tick reads. At a fifth of
// production the tick drained the documents' 4,384 owed sources in about 3.5 s, some 1,250 a
// second, in an issue pod of two cores shared with other work.
func rowsBlockIndexBound(owed, events int) time.Duration {
	return 2*time.Minute + time.Duration(owed/100+events/1000)*time.Second
}

// drainRowsBlockIndex drains, with the server's own tick (drainBlockIndex), what the documents
// written as rows and the other issues' events leave the block index, before the document service
// writes anything: each document's row of refs_grammar_owed, which its version's trigger writes
// (artifact_versions_refs_grammar_owed) and the tick re-indexes with this build's whole grammar,
// 200 to a tick, any document owed a block index, and the events after the build's cursor, which
// the tick reads 1,000 to a tick. That work grows with the documents and the issues, not with the
// subject spec, so it is a step of its own, bounded by what it waits on (rowsBlockIndexBound), and
// the subject spec's drain (writeShapeSpec) waits on the spec's own work alone, which its bound
// counts.
func (r *seedRun) drainRowsBlockIndex(ctx context.Context) error {
	var owed, events int
	if err := r.database.Pool.QueryRow(ctx, `
		select (select count(*) from refs_grammar_owed)
		       + (select count(*) from document_block_versions where version is null),
		       (select count(*) from events)
	`).Scan(&owed, &events); err != nil {
		return fmt.Errorf("count the block index's owed work: %w", err)
	}
	return r.drainBlockIndex(ctx, rowsBlockIndexBound(owed, events))
}

// waitFor runs done until it answers true, or fails with its error, or with what it waited on once
// bound has passed.
func waitFor(ctx context.Context, what string, bound time.Duration, done func() (bool, error)) error {
	deadline := time.Now().Add(bound)
	for {
		finished, err := done()
		if err != nil {
			return err
		}
		if finished {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s", bound, what)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// numberShapeAskEvents gives each ask of the plan the id and the seq of its opening event, past
// the events the steps before it wrote - the other issues' own events, the settlements' and the
// answers to the question blocks - which took ids from the events sequence and seqs from their
// owners: the opening events are then numbered as the broker would number them, an owner's seqs
// running in id order.
func (r *seedRun) numberShapeAskEvents(ctx context.Context) error {
	lastID, err := r.newestEventID(ctx)
	if err != nil {
		return err
	}
	seqs, err := r.issueSeqs(ctx)
	if err != nil {
		return err
	}
	for index := range r.plan.asks {
		key := r.plan.issues[r.plan.asks[index].Issue].Key
		seqs[key]++
		lastID++
		r.plan.asks[index].EventID, r.plan.asks[index].EventSeq = lastID, seqs[key]
	}
	return nil
}

// issueSeqs is the highest seq each issue's events carry, by key, for a writer that numbers more
// events of the issues past them.
func (r *seedRun) issueSeqs(ctx context.Context) (map[string]int, error) {
	rows, err := r.database.Pool.Query(ctx, `
		select issue_key, max(seq) from events where issue_key is not null group by issue_key
	`)
	if err != nil {
		return nil, fmt.Errorf("read the issues' newest seqs: %w", err)
	}
	seqs := map[string]int{}
	var issue string
	var newest int
	if _, err := pgx.ForEachRow(rows, []any{&issue, &newest}, func() error {
		seqs[issue] = newest
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the issues' newest seqs: %w", err)
	}
	return seqs, nil
}

// publishShapeEvents marks every event the document service appended as published, as every
// event the seed writes is (`notify` false, `published_at` set), so a server started on the
// database finds no backlog for its outbox.
func (r *seedRun) publishShapeEvents(ctx context.Context) error {
	if _, err := r.database.Pool.Exec(ctx, `
		update events set notify = false, published_at = created_at where published_at is null
	`); err != nil {
		return fmt.Errorf("mark the settlement's events published: %w", err)
	}
	return nil
}

// settleShapeEventCounters is settleEventCounters, then the events sequence set past the newest
// event whoever wrote it: the settlements' events drew their ids from it, the asks' and the day's
// were numbered past them.
func (r *seedRun) settleShapeEventCounters(ctx context.Context) error {
	if err := r.settleEventCounters(ctx); err != nil {
		return err
	}
	return r.setEventsSequencePastNewest(ctx)
}

// setEventsSequencePastNewest sets the events sequence to the newest event's id, so the next id
// it gives, to the document service or to a server started on the database, is past every event
// the seed wrote with an id of its own.
func (r *seedRun) setEventsSequencePastNewest(ctx context.Context) error {
	lastID, err := r.newestEventID(ctx)
	if err != nil {
		return err
	}
	if lastID == 0 {
		return nil
	}
	if _, err := r.database.Pool.Exec(ctx, `select setval('events_id_seq', $1, true)`, lastID); err != nil {
		return fmt.Errorf("set the events sequence past the shape's ids: %w", err)
	}
	return nil
}

// newestEventID is the id of the newest event, whoever wrote it, and 0 where there is none.
func (r *seedRun) newestEventID(ctx context.Context) (int64, error) {
	var id int64
	if err := r.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		return 0, fmt.Errorf("read the newest event id: %w", err)
	}
	return id, nil
}
