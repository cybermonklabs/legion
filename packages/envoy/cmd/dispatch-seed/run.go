package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type seedRun struct {
	database *store.Store
	sizes    sizes
	out      io.Writer
	started  time.Time

	form versions.Form

	plan                  *seedPlan
	random                *rand.Rand
	expertPressDeliveries []delivery

	legion *legionPlan

	progressAt time.Time

	bands map[string]int

	tableRow string

	searchItems, fileText, excerptFreshness, excerptOwed, taskProgressRules, taskProgressOwed, deliveryState bool

	upkeepTriggers triggerSwitch
	feedTriggers   triggerSwitch

	subject subjects
}

type subjects struct {
	Model          string
	QueryVectorRow string
	RareWord       string
	RareHits       int
}

const (
	batchRows      = 2_000
	batchDocuments = 50
	batchItems     = 250
)

func (r *seedRun) startDraw() error {
	r.bands = map[string]int{}
	r.random = rand.New(rand.NewPCG(randomSeed+1, randomSeed^0x5851f42d4c957f2d))
	r.legion = newLegionPlan(r.sizes)
	r.plan = newPlan(r.sizes, r.legion)
	if r.sizes.reader.Login != "" {
		if err := r.plan.planInboxReader(r.sizes.reader); err != nil {
			return err
		}
	}
	if r.sizes.expertPress {
		r.expertPressDeliveries = r.planDeliveries()
		required := len(r.plan.asks) + len(r.expertPressDeliveries)
		r.sizes.TotalEvents = max(r.sizes.TotalEvents, required)
		r.sizes.Events = r.sizes.TotalEvents - required
	}
	if r.sizes.answered.Total > 0 {
		return r.planAnsweredQuestions(r.sizes.answered)
	}
	return nil
}

func (r *seedRun) do(ctx context.Context) error {
	form, err := versions.ReadForm(ctx, r.database.Pool)
	if err != nil {
		return err
	}
	r.form = form
	if r.searchItems, err = schemaCarriesTable(ctx, r.database, "search_items_queue"); err != nil {
		return err
	}
	if r.fileText, err = schemaCarriesTable(ctx, r.database, "file_text"); err != nil {
		return err
	}
	if r.excerptFreshness, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_freshness"); err != nil {
		return err
	}
	if r.excerptOwed, err = schemaCarriesTable(ctx, r.database, "reference_excerpt_owed"); err != nil {
		return err
	}
	if r.taskProgressRules, err = schemaCarriesTable(ctx, r.database, "issue_task_progress_rules"); err != nil {
		return err
	}
	if r.taskProgressOwed, err = schemaCarriesTable(ctx, r.database, "task_progress_owed"); err != nil {
		return err
	}
	if r.deliveryState, err = schemaCarriesTable(ctx, r.database, "event_delivery_state"); err != nil {
		return err
	}
	if r.upkeepTriggers, err = readUpkeepTriggers(ctx, r.database); err != nil {
		return err
	}
	if r.feedTriggers, err = readControllerFeedTriggers(ctx, r.database); err != nil {
		return err
	}

	planned := time.Now()
	if err := r.startDraw(); err != nil {
		return err
	}
	fmt.Fprintf(r.out, "planned %d issues, %d documents, %d asks, %d comments and %d messages in %s\n",
		len(r.plan.issues), len(r.plan.documents), len(r.plan.asks), len(r.plan.comments),
		len(r.plan.messages), time.Since(planned).Round(time.Millisecond))
	if big := r.plan.projects[legionProject]; big.FirstIssue != 0 || big.Issues != r.sizes.BigProjectIssues {
		return fmt.Errorf("the big project holds issues %d to %d of the plan, not the first %d the Legion history works the tail of",
			big.FirstIssue, big.FirstIssue+big.Issues, r.sizes.BigProjectIssues)
	}

	steps := []struct {
		name string
		run  func(context.Context) error
	}{
		{"search upkeep state", r.resetUpkeepState},
		{"projects", r.writeProjects},
		{"meaning vector partitions", r.ensureMeaningVectorPartitions},
		{"architecture", r.writeArchitecture},
		{"issues", r.writeIssues},
		{"issue links", r.writeIssueLinks},
		{"issue components", r.writeIssueComponents},
		{"priorities", r.writePriorities},
		{"documents", r.writeDocuments},
		{"asks", r.writeAsks},
		{"comments", r.writeComments},
		{"messages", r.writeMessages},
		{"events", r.withTriggersOff(r.feedTriggers, "controller feed", r.writeEvents)},
		{"deliveries", r.writeDeliveries},
		{"legion", r.writeLegion},
		{"event counters", r.settleEventCounters},
		{"keyword fill", r.settleKeywordFill},
		{"owed work", r.settleOwedWork},
		{"inbox reader", r.writeInboxReader},
		{"embeddings", r.writeEmbeddings},
		{"term statistics", r.buildTermStatistics},
		{"vacuum", r.vacuum},
	}
	for _, step := range steps {
		started := time.Now()
		if err := step.run(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		fmt.Fprintf(r.out, "%s: done in %s\n", step.name, time.Since(started).Round(time.Millisecond))
	}
	return r.report(ctx)
}

func (r *seedRun) resetUpkeepState(ctx context.Context) error {
	present, err := schemaCarriesTable(ctx, r.database, "search_upkeep_state")
	if err != nil || !present {
		return err
	}
	_, err = r.database.Pool.Exec(ctx, `
		update search_upkeep_state
		   set marking = true, holder = null, activated_at = null, ages_filled_at = null, ages_cursor = null
		 where id`)
	return err
}

func (r *seedRun) ensureMeaningVectorPartitions(ctx context.Context) error {
	present, err := schemaCarriesTable(ctx, r.database, "meaning_vectors")
	if err != nil || !present {
		return err
	}
	return r.database.EnsureMeaningVectorPartitions(ctx)
}

func (r *seedRun) inBatches(ctx context.Context, label string, total, size int, write func(context.Context, pgx.Tx, int, int) error) error {
	if total == 0 {
		return nil
	}
	started := time.Now()
	for from := 0; from < total; from += size {
		to := min(from+size, total)
		if err := r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return write(ctx, tx, from, to)
		}); err != nil {
			return fmt.Errorf("rows %d to %d: %w", from, to, err)
		}
		r.progress(label, to, total, started)
	}
	fmt.Fprintf(r.out, "  %s %d in %s\n", label, total, time.Since(started).Round(time.Millisecond))
	return nil
}

func (r *seedRun) inItemBatches(ctx context.Context, label string, total, size int, write func(context.Context, pgx.Tx, int, int) error) error {
	if r.upkeepTriggers.off == nil {
		return r.inBatches(ctx, label, total, size, write)
	}
	return r.inBatches(ctx, label, total, size, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		for _, statement := range r.upkeepTriggers.off {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("turn off the search upkeep triggers for the batch: %w", err)
			}
		}
		if err := write(ctx, tx, from, to); err != nil {
			return err
		}
		for _, statement := range r.upkeepTriggers.on {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("turn the search upkeep triggers on again: %w", err)
			}
		}
		return nil
	})
}

func (r *seedRun) withTriggersOff(triggers triggerSwitch, what string, step func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		for _, statement := range triggers.off {
			if _, err := r.database.Pool.Exec(ctx, statement); err != nil {
				return fmt.Errorf("turn off the %s triggers: %w", what, err)
			}
		}
		err := step(ctx)
		for _, statement := range triggers.on {
			if _, onErr := r.database.Pool.Exec(context.WithoutCancel(ctx), statement); onErr != nil {
				return errors.Join(err, fmt.Errorf("turn the %s triggers on again: %w", what, onErr))
			}
		}
		return err
	}
}

type triggerSwitch struct{ off, on []string }

func readUpkeepTriggers(ctx context.Context, database *store.Store) (triggerSwitch, error) {
	return readTriggers(ctx, database, "search upkeep",
		[]string{"embeddings", "embedding_queue"}, `^search_upkeep_(embeddings|embedding_queue)_`)
}

func readControllerFeedTriggers(ctx context.Context, database *store.Store) (triggerSwitch, error) {
	return readTriggers(ctx, database, "controller feed", []string{"events"}, `^events_controller_feed(_lock)?$`)
}

func readTriggers(ctx context.Context, database *store.Store, what string, relations []string, names string) (triggerSwitch, error) {
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text, array_agg(t.tgname::text order by t.tgname)
		  from pg_trigger t join pg_class c on c.oid = t.tgrelid
		 where c.relnamespace = 'public'::regnamespace and c.relname = any($1)
		   and not t.tgisinternal and t.tgname ~ $2
		 group by c.relname order by c.relname`, relations, names)
	if err != nil {
		return triggerSwitch{}, fmt.Errorf("read the %s triggers: %w", what, err)
	}
	type table struct {
		name     string
		triggers []string
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (table, error) {
		var t table
		return t, row.Scan(&t.name, &t.triggers)
	})
	if err != nil {
		return triggerSwitch{}, fmt.Errorf("read the %s triggers: %w", what, err)
	}
	var triggers triggerSwitch
	for _, t := range tables {
		off := make([]string, len(t.triggers))
		on := make([]string, len(t.triggers))
		for i, trigger := range t.triggers {
			name := pgx.Identifier{trigger}.Sanitize()
			off[i], on[i] = "disable trigger "+name, "enable trigger "+name
		}
		alter := "alter table " + pgx.Identifier{"public", t.name}.Sanitize() + " "
		triggers.off = append(triggers.off, alter+strings.Join(off, ", "))
		triggers.on = append(triggers.on, alter+strings.Join(on, ", "))
	}
	return triggers, nil
}

func (r *seedRun) inTransaction(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := write(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *seedRun) hasColumn(ctx context.Context, table, column string) (bool, error) {
	var has bool
	if err := r.database.Pool.QueryRow(ctx, `select exists (
		select 1 from information_schema.columns
		where table_schema = current_schema() and table_name = $1 and column_name = $2
	)`, table, column).Scan(&has); err != nil {
		return false, fmt.Errorf("read whether %s carries %s: %w", table, column, err)
	}
	return has, nil
}

const progressInterval = 5 * time.Second

func (r *seedRun) progress(label string, done, total int, started time.Time) {
	now := time.Now()
	if now.Sub(r.progressAt) < progressInterval || done == total {
		return
	}
	r.progressAt = now
	fmt.Fprintf(r.out, "  %s %d/%d (%.0f%%) in %s\n", label, done, total,
		100*float64(done)/float64(total), now.Sub(started).Round(time.Second))
}
