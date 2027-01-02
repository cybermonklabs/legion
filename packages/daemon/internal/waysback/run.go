// Package waysback runs, inside one transaction, the ways back that take a daemon store back to an
// earlier release: those of the migrations the store recorded and that release does not hold, and
// the procedures of packages/daemon/internal/store whose change that release lacks. The help of
// legiond ways-back says how an operator runs it, and what to do where it refuses.
package waysback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The exit codes of legiond ways-back. ExitError says that no write of the run committed: the run
// ended before its transaction began, or its transaction rolled back, or PostgreSQL said that it did
// not commit. ExitOutcomeUnknown says that the reply to the run's commit was lost and PostgreSQL
// could not say whether the transaction committed; legiond ways-back --outcome reads it later.
const (
	ExitDone           = 0
	ExitError          = 1
	ExitUsage          = 2
	ExitRefused        = 3
	ExitOutcomeUnknown = 4
)

// dropOutboxKinds is 20261207062440_drop_outbox_kinds, whose way back puts back the table of the
// outbox kinds it lists.
const dropOutboxKinds = 20261207062440

type Options struct {
	DSN      string
	Manifest Manifest
	// Plan reads and prints what a run would do, in a read-only transaction that takes no advisory
	// lock, only the read locks of its queries.
	Plan bool
	// Projects names the projects that roll back where no selected step changes what every project
	// shares (step.Shared).
	Projects []string
	// Migrations are the newer release's migrations; nil reads the embedded ones.
	Migrations []migrations.Migration
	// SQLFiles holds every .sql file of packages/daemon/internal/store by name.
	SQLFiles map[string]string
	Out      io.Writer
	// Outcome, where it is set, is the ID of the transaction of a run whose commit's outcome the
	// store could not say: Run reads only whether that transaction committed.
	Outcome string
}

type Result struct {
	Code       int
	Selected   []Selected
	Procedures []ProcedureRun
	Projects   []string
	// Deleted counts the queued outbox rows deleted, or that a plan would delete, by kind.
	Deleted  map[string]int64
	Refusals []string
	Daemons  []string
	// Kept are the selected versions that stay recorded after the run.
	Kept []int
	// Err is the error of a run that exited 1 or 4.
	Err error
}

type Selected struct {
	Version int
	Name    string
	WayBack bool
}

type ProcedureRun struct {
	File, Feature string
	Projects      []string
}

type procedure struct {
	file, feature string
	// statements are the procedure's statements, <PROJECT> still in them.
	statements []string
}

var projectKey = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// transactionID is the form of the transaction ID that --outcome reads, as PostgreSQL prints an xid8.
var transactionID = regexp.MustCompile(`^[0-9]+$`)

// IsTransactionID says whether s has the form of a transaction ID that Options.Outcome reads.
func IsTransactionID(s string) bool { return transactionID.MatchString(s) }

type refused struct{}

func (refused) Error() string { return "the run refused" }

type runner struct {
	o          Options
	out        io.Writer
	result     Result
	newer      []migrations.Migration
	procedures []procedure
	kinds      []kindPlan
	refusals   []string
	// sequences are the sequences a statement of the run can change.
	sequences []sequence
	// step names what the run sends now, for the notices the server sends back.
	step atomic.Pointer[string]
	// wrote is set once the run sends its first write.
	wrote bool
}

// lockedWriter keeps the lines of the run and of the notices a connection hands over whole.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// Run takes the store at o.DSN back to the release o.Manifest describes, or with o.Plan says what
// that would do, and returns the exit code of legiond ways-back with what it found.
func Run(ctx context.Context, o Options) Result {
	out := o.Out
	if out == nil {
		out = io.Discard
	}
	r := &runner{o: o, out: &lockedWriter{w: out}, result: Result{Deleted: map[string]int64{}}}
	r.at("the runner")
	r.result.Code = r.run(ctx)
	r.result.Refusals = r.refusals
	return r.result
}

func (r *runner) refuse(format string, a ...any) {
	r.refusals = append(r.refusals, fmt.Sprintf(format, a...))
}

func (r *runner) fail(err error) int {
	r.result.Err = err
	_, _ = fmt.Fprintf(r.out, "error: %v\n", err)
	return ExitError
}

func (r *runner) at(step string) { r.step.Store(&step) }

// sayOutcome prints what the store says of the transaction that --outcome names, and exits as the
// run would have: 0 where it committed, 1 where it did not, and 4 while the store cannot say.
func (r *runner) sayOutcome(status *string, err error) int {
	xid := r.o.Outcome
	switch {
	case err != nil:
		r.result.Err = fmt.Errorf("read whether transaction %s committed: %w", xid, err)
	case status == nil:
		r.result.Err = fmt.Errorf("the store keeps no status of transaction %s: it is older than the oldest status the store keeps", xid)
	case *status == "committed":
		_, _ = fmt.Fprintf(r.out, "transaction %s committed: the store holds every write of the run\n", xid)
		return ExitDone
	case *status == "aborted":
		_, _ = fmt.Fprintf(r.out, "transaction %s did not commit: the store holds no write of the run\n", xid)
		return ExitError
	default:
		_, _ = fmt.Fprintf(r.out, "transaction %s is still in progress: run legiond ways-back --outcome %s again once its session has ended\n", xid, xid)
		return ExitOutcomeUnknown
	}
	_, _ = fmt.Fprintf(r.out, "error: %v\n", r.result.Err)
	return ExitOutcomeUnknown
}

// notice prints a notice the server sent, such as the list a way back raises of what an operator
// does next, under the name of what the run sent.
func (r *runner) notice(n *pgconn.Notice) {
	line := fmt.Sprintf("%s from %s: %s", n.Severity, *r.step.Load(), n.Message)
	if n.Detail != "" {
		line += "; " + n.Detail
	}
	if n.Hint != "" {
		line += "; " + n.Hint
	}
	_, _ = fmt.Fprintln(r.out, line)
}

func (r *runner) run(ctx context.Context) int {
	// --outcome reads only whether one transaction committed: it checks no release and no target.
	outcome := r.o.Outcome != ""
	if outcome && !transactionID.MatchString(r.o.Outcome) {
		_, _ = fmt.Fprintf(r.out, "error: --outcome %q is no transaction ID: give the number that the run printed\n", r.o.Outcome)
		return ExitUsage
	}
	if !outcome {
		r.newer = r.o.Migrations
		if r.newer == nil {
			all, err := migrations.All()
			if err != nil {
				return r.fail(fmt.Errorf("read this release's migrations: %w", err))
			}
			r.newer = all
		}
		if err := r.o.Manifest.check(); err != nil {
			return r.fail(fmt.Errorf("the target manifest %w", err))
		}
		r.checkFiles()
		for _, project := range r.o.Projects {
			if !projectKey.MatchString(project) {
				r.refuse("--project %q is no project key: a key holds letters, digits and underscores alone", project)
			}
		}
	}
	pool, err := pg.Open(ctx, r.o.DSN, pg.WithNotices(r.notice))
	if err != nil {
		err = fmt.Errorf("connect to the database: %w", err)
		if outcome {
			return r.sayOutcome(nil, err)
		}
		return r.fail(err)
	}
	defer func() { pool.Close() }()
	if outcome {
		// The one query of --outcome names pg_catalog's function and type, so no search path
		// changes what it reads.
		var status *string
		err = pool.ReadWaysBack(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
			return tx.QueryRow(ctx, `select pg_catalog.pg_xact_status($1::pg_catalog.xid8)`, r.o.Outcome).Scan(&status)
		})
		return r.sayOutcome(status, err)
	}
	if pool, err = pinnedPool(ctx, pool, r.o.DSN, r.notice); err != nil {
		return r.fail(err)
	}
	mode := "run"
	if r.o.Plan {
		mode = "plan"
	}
	_, _ = fmt.Fprintf(r.out, "ways back to %s (%s)\n", r.o.Manifest.Revision, mode)
	code := ExitDone
	if r.o.Plan || len(r.refusals) > 0 {
		err = pool.ReadWaysBack(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
			var err error
			code, err = r.inTransaction(ctx, tx, false)
			return err
		})
		if err != nil {
			return r.fail(err)
		}
		if len(r.refusals) > 0 {
			return ExitRefused
		}
		return code
	}
	err = pool.WaysBack(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		var err error
		if code, err = r.inTransaction(ctx, tx, true); err == nil && code != ExitDone {
			return refused{}
		}
		return err
	})
	switch {
	case errors.Is(err, refused{}):
		_, _ = fmt.Fprintln(r.out, "the transaction rolled back: the run changed nothing, and this release can start again")
		return code
	case errors.Is(err, pg.ErrCommitOutcomeUnknown):
		xid := pg.TransactionOfUnknownOutcome(err)
		_, _ = fmt.Fprintf(r.out, "the reply to the commit was lost, and the store could not say whether transaction %s committed: the store holds all of the run's writes or none of them. "+
			"Before anything else runs on the store, run legiond ways-back --outcome %s with the same --config: it exits 0 where the run committed, 1 where it did not, and 4 while the store still cannot say\n", xid, xid)
		r.result.Err = err
		_, _ = fmt.Fprintf(r.out, "error: %v\n", err)
		return ExitOutcomeUnknown
	case errors.Is(err, pg.ErrCommitRefused):
		if _, unnamed := r.refusedBy("the commit", err); unnamed != nil {
			return r.fail(fmt.Errorf("the transaction rolled back, so the run changed nothing: %w", unnamed))
		}
		_, _ = fmt.Fprintln(r.out, "the transaction rolled back: the run changed nothing, and this release can start again")
		return ExitRefused
	case err != nil:
		return r.fail(fmt.Errorf("the transaction rolled back, so the run changed nothing: %w", err))
	}
	if r.wrote {
		_, _ = fmt.Fprintln(r.out, "committed")
	}
	return ExitDone
}

// pinnedSearchPath is the search path of each session of the runner, where schema is the store's
// schema, quoted where it must be: the store's schema, then pg_temp, which PostgreSQL searches
// first for a table where the path leaves it out. The path does not name pg_catalog, so PostgreSQL
// searches it ahead of both, and no function, operator or type of the store's schema, or of a
// schema ahead of it in the search path that the runner's session would start with, stands in for
// a builtin that the runner or a way back names. The store's schema comes first, so a way back
// creates there what it names with no schema; a path that named pg_catalog first would create it
// in pg_catalog. The help of legiond ways-back gives the psql command that sets it for a rollback
// by hand.
func pinnedSearchPath(schema string) string {
	return schema + ", pg_temp"
}

// storeSchema reads, quoted where it must be, the schema that holds schema_version and that the
// search path finds first, as the store finds it (pg.SchemaVersionExists). It names pg_catalog's
// objects alone, so the search path it runs under changes nothing it reads.
const storeSchema = `select pg_catalog.quote_ident(n.nspname) from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
	where c.relname operator(pg_catalog.=) 'schema_version' and n.nspname operator(pg_catalog.=) any (pg_catalog.current_schemas(true))
	order by pg_catalog.array_position(pg_catalog.current_schemas(true), n.nspname) limit 1`

// pinnedPool is a pool of the database at dsn whose sessions start with the search path
// pinnedSearchPath of the store's schema, whatever the DSN, the role or the database sets, in place
// of pool, which it closes. It reads nothing else before, so each read of the runner, and each way
// back it runs, finds each name as the psql command of the help finds it. Where no schema of the
// search path holds schema_version, it keeps pool: the run then refuses, as the database records no
// migration. On an error it returns pool, which the caller still closes.
func pinnedPool(ctx context.Context, pool *pg.Pool, dsn string, notice func(*pgconn.Notice)) (*pg.Pool, error) {
	var schema string
	err := pool.ReadWaysBack(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		if err := tx.QueryRow(ctx, storeSchema).Scan(&schema); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if err != nil {
		return pool, fmt.Errorf("look for the schema that holds schema_version: %w", err)
	}
	if schema == "" {
		return pool, nil
	}
	pinned, err := pg.Open(ctx, dsn, pg.WithNotices(notice), pg.WithSearchPath(pinnedSearchPath(schema)))
	if err != nil {
		return pool, fmt.Errorf("connect to the database with the search path %s: %w", pinnedSearchPath(schema), err)
	}
	pool.Close()
	return pinned, nil
}

// checkFiles holds each SQL file of the store to its rule, and reads which procedures apply.
func (r *runner) checkFiles() {
	answers := map[string]ProcedureAnswer{}
	for _, answer := range r.o.Manifest.Procedures {
		answers[answer.File] = answer
	}
	names := slices.Sorted(maps.Keys(r.o.SQLFiles))
	if len(names) == 0 {
		r.refuse("this release names no SQL file of packages/daemon/internal/store, so the runner cannot tell which procedures this rollback needs")
	}
	for _, name := range names {
		if !strings.HasSuffix(name, "_way_back.sql") {
			if _, ok := NotRollbackSQL[name]; !ok {
				r.refuse("packages/daemon/internal/store/%s has no rule of the runner: it is neither a procedure of waysback.Features nor a file waysback.NotRollbackSQL names", name)
			}
			continue
		}
		feature, ok := featureOf(name)
		if !ok {
			r.refuse("packages/daemon/internal/store/%s is a procedure for which waysback.Features names no feature commit, so the runner cannot tell whether this rollback needs it", name)
			continue
		}
		answer, ok := answers[name]
		switch {
		case !ok:
			r.refuse("the target manifest has no answer for %s: build it with this release's legiond ways-back manifest", name)
		case answer.Feature != feature.Commit:
			r.refuse("the target manifest answers for %s with the feature commit %s, and this release names %s: build it with this release's legiond ways-back manifest", name, answer.Feature, feature.Commit)
		case answer.Applies:
			statements, refusal := prepare(r.o.SQLFiles[name], true)
			if refusal != "" {
				r.refuse("the procedure %s cannot run inside the runner's transaction: %s", name, refusal)
				continue
			}
			r.procedures = append(r.procedures, procedure{file: name, feature: feature.Commit, statements: statements})
		}
	}
	for _, feature := range Features {
		if _, ok := r.o.SQLFiles[feature.File]; !ok {
			r.refuse("waysback.Features names %s, which this release's store does not hold", feature.File)
		}
	}
	for _, answer := range r.o.Manifest.Procedures {
		if _, ok := r.o.SQLFiles[answer.File]; !ok {
			r.refuse("the target manifest answers for %s, which this release's store does not hold", answer.File)
		}
	}
}

func (r *runner) inTransaction(ctx context.Context, tx *pg.MigrationTx, write bool) (int, error) {
	if write {
		if _, err := tx.Exec(ctx, `select set_config('application_name', 'legion ways-back', true)`); err != nil {
			return 0, err
		}
		refused, err := r.lockLedger(ctx, tx)
		if err != nil {
			return 0, err
		}
		if refused {
			// The session that holds schema_version may hold it in a mode that keeps each read of it
			// waiting, so the run reads nothing more: it prints the refusal and ends.
			for _, refusal := range r.refusals {
				_, _ = fmt.Fprintf(r.out, "refused: %s\n", refusal)
			}
			return ExitRefused, nil
		}
	}
	recorded, err := readRecorded(ctx, tx)
	if err != nil {
		return 0, err
	}
	if recorded == nil {
		r.refuse("the database records no migration: it holds no schema_version")
	}
	steps, refusals := selectSteps(recorded, r.o.Manifest.Migrations, r.newer, NoWayBack)
	r.refusals = append(r.refusals, refusals...)
	// shared says whether a selected step, a way back run here or by hand or a restore of the
	// database, changes what every project of the database shares (step.Shared), so that every
	// project rolls back and each check reads every project.
	shared := slices.ContainsFunc(steps, func(s step) bool { return s.Shared })
	// Where every selected step is one project's by its text, no step changes the schema, so the
	// catalog read here is the one each way back meets when run by hand, under the same search path:
	// a foreign key, a trigger, a rule or other code that PostgreSQL runs on the change of a table it
	// changes, or a name in its text that finds code outside pg_catalog, can carry the change to the
	// rows of every other project, and the step is then shared. Where a step is shared already,
	// every project rolls back anyway.
	if !shared {
		for i, s := range steps {
			why, err := widens(ctx, tx, s.Changes)
			if err != nil {
				return 0, err
			}
			if why != "" {
				steps[i].Shared, shared = true, true
				steps[i].Refusal += "; run for one project, it also changes the rows of other projects: " + why
			}
		}
	}
	// runs says whether a way back runs here.
	runs := false
	for _, s := range steps {
		r.result.Selected = append(r.result.Selected, Selected{Version: s.Migration.Version, Name: s.Migration.Name, WayBack: s.WayBack != nil})
		if s.Refusal != "" {
			r.refuse("%s: %s", migrationName(s.Migration), s.Refusal)
		}
		runs = runs || s.WayBack != nil
	}

	projects, err := census(ctx, tx)
	if err != nil {
		return 0, err
	}
	keys := slices.Compact(slices.Sorted(slices.Values(r.o.Projects)))
	if shared {
		if len(keys) > 0 && !slices.Equal(keys, projects) {
			r.refuse("--project names %s, and the database holds the projects %s: a selected migration changes what every project of the database shares (its way back, run here or by hand, or a restore of the database), so every one of them rolls back; leave --project out",
				strings.Join(keys, ", "), strings.Join(projects, ", "))
		}
		keys = projects
		if len(r.procedures) > 0 {
			for _, key := range keys {
				if !projectKey.MatchString(key) {
					r.refuse("the database holds the project key %q, which the runner does not put into SQL: each procedure runs once for each project with the key in its text, and a key holds letters, digits and underscores alone", key)
				}
			}
		}
	}
	r.result.Projects = keys
	for _, p := range r.procedures {
		r.result.Procedures = append(r.result.Procedures, ProcedureRun{File: p.file, Feature: p.feature, Projects: keys})
	}

	// A selected step changes what every project shares, so the rows of every project go; else the
	// rows of the projects --project names alone.
	scope := keys
	if shared {
		scope = nil
	}
	counts, err := outboxCounts(ctx, tx, r.o.Manifest.OutboxKinds, scope)
	if err != nil {
		return 0, err
	}
	applying := map[string]bool{}
	for _, p := range r.procedures {
		applying[p.file] = true
	}
	kinds, refusals := planKinds(counts, steps, recorded, applying)
	r.refusals = append(r.refusals, refusals...)
	r.kinds = kinds
	var deletable []string
	for _, k := range kinds {
		switch k.Action {
		case deleteRows:
			r.result.Deleted[k.Kind] = k.Rows
			deletable = append(deletable, k.Kind)
		case takeBackByProcedure:
			deletable = append(deletable, k.Kind)
		}
	}
	if err := r.checkCrossings(ctx, tx, steps, scope); err != nil {
		return 0, err
	}
	// A run writes where a migration's way back, a procedure or a delete runs. One that writes
	// nothing changes no sequence, so it holds none and refuses none.
	if runs || len(r.procedures)+len(deletable) > 0 {
		if r.sequences, err = readSequences(ctx, tx); err != nil {
			return 0, err
		}
		for _, s := range r.sequences {
			if !s.altered {
				r.refuse("sequence %s belongs to role %s, of which the run's role is no member, so the run cannot take back what a statement does to it: run legiond ways-back as that role", s.name, s.owner)
			}
		}
	}
	if !shared && len(r.o.Projects) == 0 && len(r.procedures)+len(deletable) > 0 {
		var work []string
		for _, p := range r.procedures {
			work = append(work, p.file)
		}
		if len(deletable) > 0 {
			work = append(work, "the deletes of queued rows of kinds the target does not decode")
		}
		r.refuse("no migration's way back runs, so name each project that rolls back with --project KEY: %s take that project's rows alone, and another project of the database can stay on this release",
			strings.Join(work, " and "))
	}

	// Every daemon of the database is held off, not only those of the projects that roll back: a
	// daemon of another project shares the schema and the outbox.
	held := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(projects), keys...))))
	if err := r.checkDaemons(ctx, tx, held, write); err != nil {
		return 0, err
	}
	r.printPlan(steps)
	if len(r.refusals) > 0 {
		return ExitRefused, nil
	}
	if !write {
		return ExitDone, nil
	}
	switch {
	case len(steps)+len(r.procedures)+len(deletable) == 0:
		_, _ = fmt.Fprintln(r.out, "nothing to do: the store holds no migration the target lacks, and no procedure or delete applies")
		return ExitDone, nil
	case !runs && len(r.procedures)+len(deletable) == 0:
		for _, s := range steps {
			r.result.Kept = append(r.result.Kept, s.Migration.Version)
			_, _ = fmt.Fprintf(r.out, "stays recorded: %d\n", s.Migration.Version)
		}
		_, _ = fmt.Fprintln(r.out, "nothing to write: each migration the target lacks carries no way back and stays recorded, and no procedure or delete applies")
		return ExitDone, nil
	}
	return r.write(ctx, tx, steps, keys, scope, deletable, held)
}

// census reads every project key the database names: each value of a column named project of a
// table in the search path, the project of each issue key that outbox and step_starts queue, and
// the project each daemon's hold session names.
func census(ctx context.Context, tx *pg.MigrationTx) ([]string, error) {
	rows, err := tx.Query(ctx, `select n.nspname, c.relname, a.attname from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relkind in ('r', 'p') and not c.relispartition and n.nspname = any(current_schemas(false))
		  and (a.attname = 'project' or a.attname = 'issue' and c.relname in ('outbox', 'step_starts'))
		order by 1, 2, 3`)
	if err != nil {
		return nil, fmt.Errorf("read the tables that name a project: %w", err)
	}
	var parts []string
	var schema, table, column string
	if _, err := pgx.ForEachRow(rows, []any{&schema, &table, &column}, func() error {
		name := pgx.Identifier{schema, table}.Sanitize()
		if column == "project" {
			parts = append(parts, "select distinct project::text from "+name)
		} else {
			parts = append(parts, "select distinct split_part(issue::text, '-', 1) from "+name)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the tables that name a project: %w", err)
	}
	// PostgreSQL keeps a transaction's first read of pg_stat_activity until it ends, and the second
	// census, just before the commit, must read the sessions as they are then.
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return nil, fmt.Errorf("clear the snapshot of the sessions of the database: %w", err)
	}
	parts = append(parts, `select split_part(substr(application_name, 8), ' boot ', 1) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and application_name like 'legion % boot %'`)
	rows, err = tx.Query(ctx, `select distinct project from (`+strings.Join(parts, " union ")+`) p (project)
		where project is not null and project <> '' order by 1`)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the database: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects of the database: %w", err)
	}
	return projects, nil
}

// checkDaemons finds every daemon of the database: each session named as a daemon's hold, and each
// session that holds a project's daemon lock or leader gate, or the claim index build's lock. A run
// takes each of those locks for its transaction, which keeps a daemon from starting or writing
// until it ends; a plan reads who holds them. Either refuses each daemon it finds.
func (r *runner) checkDaemons(ctx context.Context, tx *pg.MigrationTx, projects []string, write bool) error {
	read := tx.DaemonHolders
	if write {
		read = tx.HoldDaemonsOff
	}
	holders, err := read(ctx, projects)
	if err != nil {
		return err
	}
	for _, holder := range holders {
		r.result.Daemons = append(r.result.Daemons, holder.String())
		r.refuse("a daemon runs: %s; stop every daemon of the database and run again", holder)
	}
	return nil
}

// lockLedger takes schema_version for the run's transaction, without waiting, in the mode that keeps
// every other session from reading it. A daemon's boot reads the ledger before its first write, after
// it takes its project's hold, so a daemon of any project that starts while the run holds the ledger
// waits for the run to end and reads the ledger the run leaves; one that started before is a hold
// session the census and the recheck read. A session that holds a lock on schema_version refuses the
// run, by name, and lockLedger says so: that session may hold the ledger in access exclusive mode,
// and then each read of it waits until that session ends.
func (r *runner) lockLedger(ctx context.Context, tx *pg.MigrationTx) (bool, error) {
	exists, err := pg.SchemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return false, err
	}
	if _, err := tx.Exec(ctx, `savepoint ways_back_ledger`); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `lock table schema_version in access exclusive mode nowait`)
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		_, err = tx.Exec(ctx, `release savepoint ways_back_ledger`)
		return false, err
	case !errors.As(err, &pgErr) || pgErr.Code != "55P03":
		return false, fmt.Errorf("lock schema_version: %w", err)
	}
	if _, err := tx.Exec(ctx, `rollback to savepoint ways_back_ledger`); err != nil {
		return false, err
	}
	// A prepared transaction holds its locks with no session: pg_locks gives it no pid, and the
	// virtual transaction of the session that prepared it, under which it also holds the lock on its
	// own transaction ID, the ID pg_prepared_xacts names it by. A session that only waits for the
	// ledger holds nothing, and a lock of another database names a relation of that database.
	rows, err := tx.Query(ctx, `select distinct case
			when a.pid is not null then format('pid %s, application_name %L', a.pid, a.application_name)
			else coalesce((select format('the prepared transaction %L', p.gid)
				from pg_locks x join pg_prepared_xacts p on p.transaction = x.transactionid
				where l.pid is null and x.pid is null and x.locktype = 'transactionid' and x.virtualtransaction = l.virtualtransaction
				limit 1), format('virtual transaction %s', l.virtualtransaction)) end
		from pg_locks l
		left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'relation' and l.relation = 'schema_version'::regclass and l.granted
			and l.database = (select oid from pg_database where datname = current_database())
			and l.pid is distinct from pg_backend_pid()
		order by 1`)
	if err != nil {
		return false, err
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	who := "a session that ended before the run read who"
	if len(holders) > 0 {
		who = strings.Join(holders, "; ")
	}
	r.refuse("another session holds a lock on schema_version (%s): a daemon's boot reads it before its first write, and the run must hold it alone so that no daemon starts on the ledger it takes back; stop every daemon of the database and run again", who)
	return true, nil
}

// checkCrossings refuses each project that rolls back and that the crossing of a selected migration
// keeps on this release: every project where scope is nil, else the projects of scope.
func (r *runner) checkCrossings(ctx context.Context, tx *pg.MigrationTx, steps []step, scope []string) error {
	for _, s := range steps {
		cross, ok := crossings[s.Migration.Version]
		if !ok {
			continue
		}
		staying, err := cross(ctx, tx)
		if err != nil {
			return err
		}
		for _, project := range slices.Sorted(maps.Keys(staying)) {
			if len(scope) > 0 && !slices.Contains(scope, project) {
				continue
			}
			r.refuse("project %s cannot go back past %s: %s", project, migrationName(s.Migration), staying[project])
		}
	}
	return nil
}

func (r *runner) write(ctx context.Context, tx *pg.MigrationTx, steps []step, keys, scope, deletable, held []string) (int, error) {
	r.wrote = true
	if code, err := r.holdSequences(ctx, tx); err != nil || code != ExitDone {
		return code, err
	}
	for _, p := range r.procedures {
		for _, key := range keys {
			r.at(fmt.Sprintf("%s for %s", p.file, key))
			for _, sql := range forProject(p.statements, key) {
				if _, err := tx.ExecStatement(ctx, sql); err != nil {
					return r.refusedBy(fmt.Sprintf("the procedure %s for project %s", p.file, key), err)
				}
			}
			_, _ = fmt.Fprintf(r.out, "ran %s for %s\n", p.file, key)
		}
	}
	r.at("the runner")
	deleted, err := deleteOutbox(ctx, tx, deletable, scope)
	if err != nil {
		return 0, err
	}
	r.result.Deleted = deleted
	for _, kind := range slices.Sorted(maps.Keys(deleted)) {
		_, _ = fmt.Fprintf(r.out, "deleted %d queued rows of kind %s\n", deleted[kind], kind)
	}
	if err := fence(ctx, tx, scope); err != nil {
		return 0, err
	}
	var versions []int64
	for _, s := range steps {
		versions = append(versions, int64(s.Migration.Version))
		if s.WayBack == nil {
			continue
		}
		began := time.Now()
		r.at(migrationName(s.Migration))
		for _, sql := range s.WayBack {
			if _, err := tx.ExecStatement(ctx, sql); err != nil {
				return r.refusedBy(migrationName(s.Migration), err)
			}
		}
		_, _ = fmt.Fprintf(r.out, "ran the way back of %s in %s\n", migrationName(s.Migration), time.Since(began).Round(time.Millisecond))
	}
	r.at("the runner")
	rows, err := tx.Query(ctx, `select version::bigint from schema_version where version = any($1::bigint[]) order by 1`, versions)
	if err != nil {
		return 0, err
	}
	kept, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	for _, version := range kept {
		r.result.Kept = append(r.result.Kept, int(version))
		_, _ = fmt.Fprintf(r.out, "stays recorded: %d\n", version)
	}
	return r.recheck(ctx, tx, held)
}

// recheck reads, just before the commit, what may have changed while the ways back ran: a daemon's
// hold session, a project the census did not hold, and each lock the run took and must still hold.
// A session that starts between this read and the commit is not seen here: the run's lock on
// schema_version (lockLedger) keeps its boot from reading the ledger, and so from its first write,
// until the run ends.
func (r *runner) recheck(ctx context.Context, tx *pg.MigrationTx, held []string) (int, error) {
	before := len(r.refusals)
	holders, err := tx.DaemonHolders(ctx, held)
	if err != nil {
		return 0, err
	}
	for _, holder := range holders {
		r.refuse("a daemon started while the ways back ran: %s; stop every daemon of the database and run again", holder)
	}
	projects, err := census(ctx, tx)
	if err != nil {
		return 0, err
	}
	for _, project := range projects {
		if !slices.Contains(held, project) {
			r.refuse("project %s appeared while the ways back ran, and the run holds no lock of its daemon; stop every daemon of the database and run again", project)
		}
	}
	missing, err := tx.DaemonLocksNotHeld(ctx, held)
	if err != nil {
		return 0, err
	}
	for _, lock := range missing {
		r.refuse("the run does not hold %s, so a daemon could start before the commit", lock)
	}
	if len(r.refusals) == before {
		return ExitDone, nil
	}
	for _, refusal := range r.refusals[before:] {
		_, _ = fmt.Fprintf(r.out, "refused: %s\n", refusal)
	}
	return ExitRefused, nil
}

// refusedBy reads the error of a statement the run sent: PostgreSQL's refusal ends the run with
// code 3, and the transaction rolls back.
func (r *runner) refusedBy(what string, err error) (int, error) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	refusal := fmt.Sprintf("%s refused: SQLSTATE %s: %s", what, pgErr.Code, pgErr.Message)
	if pgErr.Detail != "" {
		refusal += "; " + pgErr.Detail
	}
	if pgErr.Hint != "" {
		refusal += "; " + pgErr.Hint
	}
	r.refusals = append(r.refusals, refusal)
	_, _ = fmt.Fprintf(r.out, "refused: %s\n", refusal)
	return ExitRefused, nil
}

func readRecorded(ctx context.Context, tx *pg.MigrationTx) ([]recordedVersion, error) {
	exists, err := pg.SchemaVersionExists(ctx, tx)
	if err != nil || !exists {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select version::bigint, applied_at from schema_version`)
	if err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	recorded := []recordedVersion{}
	var version int64
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&version, &at}, func() error {
		recorded = append(recorded, recordedVersion{Version: int(version), AppliedAt: at})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read schema_version: %w", err)
	}
	return recorded, nil
}

// outboxScope is the condition of the outbox rows of the projects of scope, or of every project
// where scope is nil, with scope as the argument numbered argument.
func outboxScope(scope []string, argument int) string {
	if scope == nil {
		return ""
	}
	return fmt.Sprintf(" and split_part(issue, '-', 1) = any($%d::text[])", argument)
}

func outboxExists(ctx context.Context, tx *pg.MigrationTx) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `select to_regclass('outbox') is not null`).Scan(&exists)
	return exists, err
}

func kindCounts(rows pgx.Rows) (map[string]int64, error) {
	counts := map[string]int64{}
	var kind string
	var count int64
	_, err := pgx.ForEachRow(rows, []any{&kind, &count}, func() error {
		counts[kind] = count
		return nil
	})
	return counts, err
}

// outboxCounts counts the queued rows of each kind outside decoded, of the projects of scope where
// it names any.
func outboxCounts(ctx context.Context, tx *pg.MigrationTx, decoded, scope []string) (map[string]int64, error) {
	if exists, err := outboxExists(ctx, tx); err != nil || !exists {
		return map[string]int64{}, err
	}
	args := []any{decoded}
	if scope != nil {
		args = append(args, scope)
	}
	rows, err := tx.Query(ctx, `select kind, count(*) from outbox where kind <> all($1::text[])`+outboxScope(scope, 2)+` group by kind`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the queued rows of kinds the target does not decode: %w", err)
	}
	return kindCounts(rows)
}

// deleteOutbox deletes the queued rows of kinds, of the projects of scope where it names any.
func deleteOutbox(ctx context.Context, tx *pg.MigrationTx, kinds, scope []string) (map[string]int64, error) {
	if len(kinds) == 0 {
		return map[string]int64{}, nil
	}
	args := []any{kinds}
	if scope != nil {
		args = append(args, scope)
	}
	rows, err := tx.Query(ctx, `with gone as (delete from outbox where kind = any($1::text[])`+outboxScope(scope, 2)+` returning kind)
		select kind, count(*) from gone group by kind`, args...)
	if err != nil {
		return nil, fmt.Errorf("delete the queued rows of kinds the target does not decode: %w", err)
	}
	return kindCounts(rows)
}

// fence moves the leader epoch of each project of scope, or of every project where scope is nil,
// on and clears its boot: a daemon that held a project before the run and writes after it sees
// another epoch, and commits nothing.
func fence(ctx context.Context, tx *pg.MigrationTx, scope []string) error {
	var exists bool
	if err := tx.QueryRow(ctx, `select to_regclass('leader') is not null`).Scan(&exists); err != nil || !exists {
		return err
	}
	var err error
	if scope == nil {
		_, err = tx.Exec(ctx, `update leader set epoch = epoch + 1, boot = null`)
	} else {
		_, err = tx.Exec(ctx, `update leader set epoch = epoch + 1, boot = null where project = any($1::text[])`, scope)
	}
	if err != nil {
		return fmt.Errorf("move the leader epochs on: %w", err)
	}
	return nil
}

func (r *runner) printPlan(steps []step) {
	w := r.out
	_, _ = fmt.Fprintf(w, "%d migrations to take back, newest first by what the store recorded:\n", len(steps))
	for _, s := range steps {
		what := "way back"
		switch {
		case s.Refusal != "":
			what = "refused: " + s.Refusal
		case s.WayBack == nil:
			what = "carries no way back; stays recorded"
		}
		_, _ = fmt.Fprintf(w, "  %s: %s\n", migrationName(s.Migration), what)
	}
	projects := "none"
	if len(r.result.Projects) > 0 {
		projects = strings.Join(r.result.Projects, ", ")
	}
	_, _ = fmt.Fprintf(w, "projects: %s\n", projects)
	for _, p := range r.result.Procedures {
		_, _ = fmt.Fprintf(w, "procedure %s (feature %s, which the target lacks): %s\n", p.File, p.Feature, strings.Join(p.Projects, ", "))
	}
	for _, k := range r.kinds {
		action := k.Action.String()
		switch k.Action {
		case takeBackByProcedure:
			action += " " + k.Procedure + ", and the rows it leaves deleted"
		case deleteRows:
			action = "to delete"
		}
		_, _ = fmt.Fprintf(w, "outbox: %d queued rows of kind %s, which the target does not decode: %s\n", k.Rows, k.Kind, action)
	}
	for _, daemon := range r.result.Daemons {
		_, _ = fmt.Fprintf(w, "daemon: %s\n", daemon)
	}
	for _, refusal := range r.refusals {
		_, _ = fmt.Fprintf(w, "refused: %s\n", refusal)
	}
}
