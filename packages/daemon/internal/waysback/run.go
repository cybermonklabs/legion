// Package waysback runs, inside one transaction, the ways back that take a daemon store back to an
// earlier release: those of the migrations the store recorded and that release does not hold, and
// the procedures of packages/daemon/internal/store whose change that release lacks
// (docs/kubernetes/the-ways-back-a-rollback-runs.md).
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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The exit codes of legiond ways-back.
const (
	ExitDone    = 0
	ExitError   = 1
	ExitUsage   = 2
	ExitRefused = 3
)

// dropOutboxKinds is 20261207062440_drop_outbox_kinds, whose way back puts back the table of the
// outbox kinds it lists.
const dropOutboxKinds = 20261207062440

type Options struct {
	DSN      string
	Manifest Manifest
	// Plan reads and prints what a run would do, in a read-only transaction that takes no lock.
	Plan bool
	// Projects names the projects that roll back where no migration's way back runs.
	Projects []string
	// Migrations are the newer release's migrations; nil reads the embedded ones.
	Migrations []migrations.Migration
	// SQLFiles holds every .sql file of packages/daemon/internal/store by name.
	SQLFiles map[string]string
	Out      io.Writer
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
	// Err is the error of a run that exited 1.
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
	file, feature, text string
}

var projectKey = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

type refused struct{}

func (refused) Error() string { return "the run refused" }

type runner struct {
	o          Options
	out        io.Writer
	result     Result
	newer      []migrations.Migration
	procedures []procedure
	refusals   []string
}

// Run takes the store at o.DSN back to the release o.Manifest describes, or with o.Plan says what
// that would do, and returns the exit code of legiond ways-back with what it found.
func Run(ctx context.Context, o Options) Result {
	r := &runner{o: o, out: o.Out, result: Result{Deleted: map[string]int64{}}}
	if r.out == nil {
		r.out = io.Discard
	}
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

func (r *runner) run(ctx context.Context) int {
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
	pool, err := pg.Open(ctx, r.o.DSN)
	if err != nil {
		return r.fail(fmt.Errorf("connect to the database: %w", err))
	}
	defer pool.Close()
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
	case err != nil:
		return r.fail(fmt.Errorf("the transaction rolled back, so the run changed nothing: %w", err))
	}
	if len(r.result.Selected)+len(r.result.Procedures)+len(r.result.Deleted) > 0 {
		_, _ = fmt.Fprintln(r.out, "committed")
	}
	return ExitDone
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
			if _, refusal := checkProcedure(r.o.SQLFiles[name], "LEGION"); refusal != "" {
				r.refuse("the procedure %s cannot run inside the runner's transaction: %s", name, refusal)
				continue
			}
			r.procedures = append(r.procedures, procedure{file: name, feature: feature.Commit, text: r.o.SQLFiles[name]})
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
	}
	recorded, err := readRecorded(ctx, tx)
	if err != nil {
		return 0, err
	}
	if recorded == nil {
		r.refuse("the database records no migration: it holds no schema_version")
	}
	steps, refusals := selectSteps(recorded, r.o.Manifest.Migrations, r.newer)
	r.refusals = append(r.refusals, refusals...)
	shared := false
	for _, s := range steps {
		r.result.Selected = append(r.result.Selected, Selected{Version: s.Migration.Version, Name: s.Migration.Name, WayBack: s.WayBack != ""})
		if s.Refusal != "" {
			r.refuse("%s: %s", migrationName(s.Migration), s.Refusal)
		}
		shared = shared || s.WayBack != ""
	}

	discovered, err := projectsOf(ctx, tx)
	if err != nil {
		return 0, err
	}
	keys := slices.Clone(r.o.Projects)
	if shared {
		keys = discovered
		if given := slices.Sorted(slices.Values(r.o.Projects)); len(given) > 0 && !slices.Equal(slices.Compact(given), discovered) {
			r.refuse("--project names %s, and the database holds the projects %s: a migration's way back changes the schema every project of the database shares, so every one of them rolls back; leave --project out",
				strings.Join(given, ", "), strings.Join(discovered, ", "))
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	safe := keys[:0:0]
	for _, key := range keys {
		if projectKey.MatchString(key) {
			safe = append(safe, key)
		} else if shared {
			r.refuse("the database holds the project key %q, which the runner does not put into SQL", key)
		}
	}
	keys = safe
	r.result.Projects = keys
	for _, p := range r.procedures {
		r.result.Procedures = append(r.result.Procedures, ProcedureRun{File: p.file, Feature: p.feature, Projects: keys})
	}

	known := slices.Clone(r.o.Manifest.OutboxKinds)
	for _, s := range steps {
		if s.Migration.Version == dropOutboxKinds && s.WayBack != "" {
			known = append(known, restoredKinds(s.WayBack)...)
		}
	}
	scope := keys
	if shared {
		scope = nil
	}
	counts, err := outboxCounts(ctx, tx, known, scope, false)
	if err != nil {
		return 0, err
	}
	r.result.Deleted = counts
	if !shared && len(r.o.Projects) == 0 && len(r.procedures)+len(counts) > 0 {
		var work []string
		for _, p := range r.procedures {
			work = append(work, p.file)
		}
		if len(counts) > 0 {
			work = append(work, "the deletes of queued rows of kinds the target does not know")
		}
		r.refuse("no migration's way back runs, so name each project that rolls back with --project KEY: %s take that project's rows alone, and another project of the database can stay on this release",
			strings.Join(work, " and "))
	}

	if err := r.checkDaemons(ctx, tx, keys, write); err != nil {
		return 0, err
	}
	r.printPlan(steps)
	if len(r.refusals) > 0 {
		return ExitRefused, nil
	}
	if !write {
		return ExitDone, nil
	}
	if len(steps)+len(r.procedures)+len(counts) == 0 {
		_, _ = fmt.Fprintln(r.out, "nothing to do: the store holds no migration the target lacks, and no procedure or delete applies")
		return ExitDone, nil
	}
	return r.write(ctx, tx, steps, keys, known, scope)
}

func (r *runner) write(ctx context.Context, tx *pg.MigrationTx, steps []step, keys, known, scope []string) (int, error) {
	for _, p := range r.procedures {
		for _, key := range keys {
			sql, _ := checkProcedure(p.text, key)
			if _, err := tx.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
				return r.refusedBy(fmt.Sprintf("the procedure %s for project %s", p.file, key), err)
			}
			_, _ = fmt.Fprintf(r.out, "ran %s for %s\n", p.file, key)
		}
	}
	deleted, err := outboxCounts(ctx, tx, known, scope, true)
	if err != nil {
		return 0, err
	}
	r.result.Deleted = deleted
	for _, kind := range slices.Sorted(maps.Keys(deleted)) {
		_, _ = fmt.Fprintf(r.out, "deleted %d queued rows of kind %s\n", deleted[kind], kind)
	}
	var versions []int64
	for _, s := range steps {
		versions = append(versions, int64(s.Migration.Version))
		if s.WayBack == "" {
			continue
		}
		began := time.Now()
		if _, err := tx.Exec(ctx, s.WayBack, pgx.QueryExecModeSimpleProtocol); err != nil {
			return r.refusedBy(migrationName(s.Migration), err)
		}
		_, _ = fmt.Fprintf(r.out, "ran the way back of %s in %s\n", migrationName(s.Migration), time.Since(began).Round(time.Millisecond))
	}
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
	return ExitDone, nil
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

// projectsOf reads every project key the database holds rows of, and each a daemon's session names.
func projectsOf(ctx context.Context, tx *pg.MigrationTx) ([]string, error) {
	var parts []string
	for _, source := range []struct{ table, key string }{
		{"leader", "project"}, {"daemon_boot", "project"}, {"issues", "project"},
		{"outbox", "split_part(issue, '-', 1)"}, {"step_starts", "split_part(issue, '-', 1)"},
	} {
		var exists bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, source.table).Scan(&exists); err != nil {
			return nil, fmt.Errorf("read whether %s exists: %w", source.table, err)
		}
		if exists {
			parts = append(parts, "select "+source.key+" as project from "+source.table)
		}
	}
	parts = append(parts, `select split_part(substr(application_name, 8), ' boot ', 1) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and application_name like 'legion % boot %'`)
	rows, err := tx.Query(ctx, `select distinct project from (`+strings.Join(parts, " union ")+`) p where project <> '' order by 1`)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the database: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

var kindLiteral = regexp.MustCompile(`'([^']+)'`)

// restoredKinds reads the kinds the way back of 20261207062440_drop_outbox_kinds puts back.
func restoredKinds(wayBack string) []string {
	var kinds []string
	lower := strings.ToLower(wayBack)
	for at := strings.Index(lower, "insert into outbox_kinds"); at >= 0; {
		end := strings.IndexByte(lower[at:], ';')
		if end < 0 {
			end = len(lower) - at
		}
		for _, match := range kindLiteral.FindAllStringSubmatch(wayBack[at:at+end], -1) {
			kinds = append(kinds, match[1])
		}
		next := strings.Index(lower[at+end:], "insert into outbox_kinds")
		if next < 0 {
			break
		}
		at += end + next
	}
	return kinds
}

// outboxCounts counts, or deletes, the queued rows of each kind outside known, of the projects of
// scope where it names any.
func outboxCounts(ctx context.Context, tx *pg.MigrationTx, known, scope []string, remove bool) (map[string]int64, error) {
	counts := map[string]int64{}
	var exists bool
	if err := tx.QueryRow(ctx, `select to_regclass('outbox') is not null`).Scan(&exists); err != nil || !exists {
		return counts, err
	}
	where := `kind <> all($1::text[])`
	args := []any{known}
	if scope != nil {
		where += ` and split_part(issue, '-', 1) = any($2::text[])`
		args = append(args, scope)
	}
	query := `select kind, count(*) from outbox where ` + where + ` group by kind`
	if remove {
		query = `with gone as (delete from outbox where ` + where + ` returning kind) select kind, count(*) from gone group by kind`
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the queued rows of kinds the target does not know: %w", err)
	}
	var kind string
	var count int64
	_, err = pgx.ForEachRow(rows, []any{&kind, &count}, func() error {
		counts[kind] = count
		return nil
	})
	return counts, err
}

const holderOf = `select a.pid, coalesce(a.application_name, '') from pg_locks l join pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'advisory' and l.granted and l.objsubid = 1
	  and l.database = (select oid from pg_database where datname = current_database())
	  and l.classid::bigint = ($1::bigint >> 32) & 4294967295 and l.objid::bigint = $1::bigint & 4294967295
	  and l.pid <> pg_backend_pid() limit 1`

// checkDaemons finds the daemon of each project that holds its project's lock. A run takes each
// lock for its transaction, which also keeps a daemon from starting until it ends, and refuses
// where one is held; a plan reports the holder.
func (r *runner) checkDaemons(ctx context.Context, tx *pg.MigrationTx, keys []string, write bool) error {
	for _, project := range keys {
		var key int64
		if err := tx.QueryRow(ctx, `select hashtextextended('legion.daemon:' || $1::text, 0)`, project).Scan(&key); err != nil {
			return err
		}
		if write {
			var took bool
			if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1::bigint)`, key).Scan(&took); err != nil {
				return err
			}
			if took {
				continue
			}
		}
		var pid int32
		var name string
		switch err := tx.QueryRow(ctx, holderOf, key).Scan(&pid, &name); {
		case errors.Is(err, pgx.ErrNoRows):
			if write {
				r.refuse("project %s's lock is held by a session the runner cannot see; stop every daemon of the database and run again", project)
			}
			continue
		case err != nil:
			return err
		}
		finding := fmt.Sprintf("project %s: the session %q (server pid %d) holds the project's lock", project, name, pid)
		r.result.Daemons = append(r.result.Daemons, finding)
		if write {
			r.refuse("a daemon runs: %s; stop every daemon of the database and run again", finding)
		}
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
		case s.WayBack == "":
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
	for _, kind := range slices.Sorted(maps.Keys(r.result.Deleted)) {
		_, _ = fmt.Fprintf(w, "outbox: %d queued rows of kind %s, which the target does not know, to delete\n", r.result.Deleted[kind], kind)
	}
	for _, daemon := range r.result.Daemons {
		_, _ = fmt.Fprintf(w, "daemon: %s\n", daemon)
	}
	for _, refusal := range r.refusals {
		_, _ = fmt.Fprintf(w, "refused: %s\n", refusal)
	}
}
