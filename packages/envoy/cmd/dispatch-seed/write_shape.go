package main

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// settleBound is how long the seed waits for the document service to settle the subject spec and
// for the block index to drain what that settlement leaves owed.
const settleBound = 2 * time.Minute

// seedCounts fills an open, migrated, empty database with the shape counts names (shape.go), through
// the writers of the default data set where a row of the shape is one of theirs, settles the work
// the writes owe, and writes the --subjects file when subjectsPath is not empty. At the `empty`
// shape nothing is written to the database and the subjects file says so.
func seedCounts(ctx context.Context, database *store.Store, counts ShapeCounts, subjectsPath string, out io.Writer) error {
	if out == nil {
		out = io.Discard
	}
	if err := counts.validate(); err != nil {
		return err
	}
	if counts.isEmpty() {
		fmt.Fprintln(out, "dispatch-seed: the empty shape writes no row")
		return writeSubjectsFile(subjectsPath, emptySubjects())
	}

	// The document service the subject spec is written through: no server, as cmd/dispatch's
	// document subcommands hold one (gatedDocumentService), over the seed's origins so the spec's
	// links are read as the seed's text is.
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Origins: seedOrigins})
	shutDown := false
	defer func() {
		if !shutDown {
			_ = documents.Shutdown(context.WithoutCancel(ctx))
		}
	}()

	shape, err := newShapePlan(counts, documents)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "dispatch-seed: shape of %d issues in %s, a subject issue of %d comments (%d with a # candidate), %d asks and %d block asks, a spec of %d bytes, %d other open asks (%d on the reader), random seed %d, base time %s\n",
		counts.ProjectIssues, shapeProjectKey, counts.SubjectIssue.Comments, counts.SubjectIssue.Candidates,
		counts.SubjectIssue.Asks, counts.SubjectIssue.BlockAsks, counts.SubjectIssue.SpecBytes,
		counts.OtherOpenAsks, counts.ReaderWaitingAsks, randomSeed, baseTime.Format(time.RFC3339))

	run := &seedRun{
		database: database,
		out:      out,
		started:  time.Now(),
		plan:     shape.plan,
		bands:    map[string]int{},
		random:   rand.New(rand.NewPCG(randomSeed+1, randomSeed^0x5851f42d4c957f2d)),
	}
	steps := []struct {
		name string
		run  func(context.Context) error
	}{
		{"people and projects", run.writeShapeProjects},
		{"issues", run.writeIssues},
		{"pull request link", func(ctx context.Context) error { return run.writeShapePullRequest(ctx, shape) }},
		{"subject spec", func(ctx context.Context) error {
			if err := run.writeShapeSpec(ctx, shape, documents); err != nil {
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
		{"event publication", run.publishShapeEvents},
		{"event counters", run.settleShapeEventCounters},
		{"owed work", run.settleOwedWork},
		{"term statistics", run.buildTermStatistics},
		{"vacuum", run.vacuum},
	}
	for _, step := range steps {
		started := time.Now()
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		fmt.Fprintf(out, "%s: done in %s\n", step.name, time.Since(started).Round(time.Millisecond))
	}
	if err := writeSubjectsFile(subjectsPath, shape.subjects); err != nil {
		return err
	}
	fmt.Fprintf(out, "dispatch-seed: the shape is seeded in %s\n", time.Since(run.started).Round(time.Millisecond))
	return nil
}

// writeShapeProjects writes the two people of the shape, alice and bob, as people who have signed
// in (so a write naming one is not refused, api/issue_assignee.go's allowedLogin), then project P
// and the marker project M, each with bob as its default assignee.
func (r *seedRun) writeShapeProjects(ctx context.Context) error {
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, login := range []string{shapeReaderLogin, shapeOtherLogin} {
			if _, err := tx.Exec(ctx, `
				insert into people (email, signed_in_at) values ($1, $2) on conflict (email) do nothing
			`, login, baseTime); err != nil {
				return fmt.Errorf("person %s: %w", login, err)
			}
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

// writeShapeSpec writes the subject issue's spec through the document service (writeDocument's
// live path, the steps of the issue create), has the service settle it now so the spec's question
// blocks are asks, and drains what that settlement leaves owed to the block index: the spec's and
// its block asks' index and embedding windows, with the server's own tick.
func (r *seedRun) writeShapeSpec(ctx context.Context, shape *shapePlan, documents *docs.Service) error {
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// writeDocument commits tx itself when the document carries a live spec: its ledger's commit
	// is the transaction's.
	if err := r.writeDocument(ctx, tx, 0); err != nil {
		return err
	}
	if err := r.settleShapeSpec(ctx, documents, shape.specID); err != nil {
		return err
	}
	if err := r.drainBlockIndex(ctx, documents); err != nil {
		return err
	}
	var blockAsks int
	if err := r.database.Pool.QueryRow(ctx, `
		select count(*) from asks where block_artifact_id = $1::uuid and state = 'open'
	`, shape.specID).Scan(&blockAsks); err != nil {
		return fmt.Errorf("count the spec's block asks: %w", err)
	}
	if blockAsks != shape.counts.SubjectIssue.BlockAsks {
		return fmt.Errorf("settlement opened %d block asks on %s, not the %d the counts name",
			blockAsks, shape.subjects.SubjectIssue, shape.counts.SubjectIssue.BlockAsks)
	}
	return nil
}

// settleShapeSpec has the document service settle the spec at once (docs.Service.SettleNow, which
// the server's own tests use for the same wait) and waits until the pending-settlement row the
// seeded update wrote is gone.
func (r *seedRun) settleShapeSpec(ctx context.Context, documents *docs.Service, artifactID string) error {
	const pending = `select exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid)`
	var owed bool
	if err := r.database.Pool.QueryRow(ctx, pending, artifactID).Scan(&owed); err != nil {
		return fmt.Errorf("read whether the spec owes a settlement: %w", err)
	}
	if !owed {
		return nil
	}
	documents.SettleNow(artifactID)
	return waitFor(ctx, "the spec's settlement", func() (bool, error) {
		if err := r.database.Pool.QueryRow(ctx, pending, artifactID).Scan(&owed); err != nil {
			return false, fmt.Errorf("read whether the spec still owes a settlement: %w", err)
		}
		return !owed, nil
	})
}

// drainBlockIndex runs the block index tick (docs.Service.ReconcileBlockIndex), the server's own
// pass over what a version write and a settlement leave owed, until a tick finds nothing to do:
// the spec's blocks, its block asks' parts, and the windows of both.
func (r *seedRun) drainBlockIndex(ctx context.Context, documents *docs.Service) error {
	var cursors docs.BlockIndexCursors
	return waitFor(ctx, "the block index to drain", func() (bool, error) {
		tick, err := documents.ReconcileBlockIndex(ctx, cursors, nil)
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

// waitFor runs done until it answers true, or fails with its error, or with what it waited on once
// settleBound has passed.
func waitFor(ctx context.Context, what string, done func() (bool, error)) error {
	deadline := time.Now().Add(settleBound)
	for {
		finished, err := done()
		if err != nil {
			return err
		}
		if finished {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s", settleBound, what)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// numberShapeAskEvents gives each ask of the plan the id and the seq of its opening event, past
// the events the settlement of the spec appended, which took ids from the events sequence and seqs
// from their owners: the opening events are then numbered as the broker would number them, an
// owner's seqs running in id order.
func (r *seedRun) numberShapeAskEvents(ctx context.Context) error {
	var lastID int64
	if err := r.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&lastID); err != nil {
		return fmt.Errorf("read the newest event id: %w", err)
	}
	rows, err := r.database.Pool.Query(ctx, `
		select issue_key, max(seq) from events where issue_key is not null group by issue_key
	`)
	if err != nil {
		return fmt.Errorf("read the issues' newest seqs: %w", err)
	}
	last, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]any, error) {
		var key string
		var seq int
		err := row.Scan(&key, &seq)
		return [2]any{key, seq}, err
	})
	if err != nil {
		return fmt.Errorf("read the issues' newest seqs: %w", err)
	}
	seqs := make(map[string]int, len(last))
	for _, held := range last {
		seqs[held[0].(string)] = held[1].(int)
	}
	for index := range r.plan.asks {
		key := r.plan.issues[r.plan.asks[index].Issue].Key
		seqs[key]++
		lastID++
		r.plan.asks[index].EventID, r.plan.asks[index].EventSeq = lastID, seqs[key]
	}
	return nil
}

// publishShapeEvents marks every event the settlement of the spec appended as published, as every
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
// event whoever wrote it: the settlement's events drew their ids from it, the asks' were numbered
// past them (numberShapeAskEvents).
func (r *seedRun) settleShapeEventCounters(ctx context.Context) error {
	if err := r.settleEventCounters(ctx); err != nil {
		return err
	}
	var lastID int64
	if err := r.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&lastID); err != nil {
		return fmt.Errorf("read the newest event id: %w", err)
	}
	if lastID == 0 {
		return nil
	}
	if _, err := r.database.Pool.Exec(ctx, `select setval('events_id_seq', $1, true)`, lastID); err != nil {
		return fmt.Errorf("set the events sequence past the shape's ids: %w", err)
	}
	return nil
}
