package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const (
	untouched = "untouched"
	migrated  = "migrated"
	booted    = "booted"
	rebooted  = "rebooted"
	again     = "again"
)

type snapshotRecord struct {
	Project  string           `json:"project"`
	SHA256   string           `json:"sha256"`
	Versions []int64          `json:"versions"`
	Expected []int64          `json:"expected_versions"`
	Rows     map[string]int64 `json:"rows"`
}

type check struct {
	in       inputs
	manifest *manifest
	report   *report
	copies   *copies

	record   *snapshotRecord
	project  word
	build    []migrations.Migration
	pending  []migrations.Migration
	projects []word
	tables   map[string]int64

	migrated bool

	baseReads *baseReads
}

func (c *check) run(ctx context.Context) error {
	dump, err := copyDump(c.in.dump)
	if dump != nil {
		defer func() {
			if dump.remove() != nil {
				c.report.note("the check's own copy of the dump could not be removed")
			}
		}()
	}
	if err != nil {
		return err
	}
	c.report.Dump = word(dump.sha256)
	if err := c.readRecord(dump); err != nil {
		return err
	}
	if c.copies, err = openCopies(ctx, c.in.dsn, c.report); err != nil {
		return err
	}
	defer c.copies.dropAll(ctx)
	if c.build, err = buildMigrations(); err != nil {
		return unknown("the build's migrations do not load")
	}
	passed, err := must(ctx, c, "dump", func() (*passedDump, word, error) { return c.passDump(ctx, dump) })
	if err != nil {
		return err
	}
	if _, err := must(ctx, c, "schema", func() (none, word, error) { return c.schema(ctx, passed) }); err != nil {
		return err
	}
	if _, err := must(ctx, c, "versions", func() (none, word, error) { return c.versions(ctx, passed) }); err != nil {
		return err
	}
	steps := []struct {
		name word
		run  func(context.Context) (word, error)
	}{
		{"reviewed", c.reviewed},
		{"stops", c.stops},
		{"migrate", c.migrate},
		{"diff", c.migrationDiff},
		{"boot", c.boot},
		{"boot again", c.bootAgain},
		{"base reads", c.judgeBaseReads},
		{"read", c.read},
		{"way back", func(ctx context.Context) (word, error) { return c.wayBack(ctx, passed) }},
	}
	for _, step := range steps {
		if err := c.report.run(step.name, func() (word, error) { return step.run(ctx) }); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !c.copies.sameServer(ctx) {
			c.report.broken = true
			c.report.note("%s", otherServer(step.name))
			return nil
		}
	}
	return nil
}

func otherServer(step word) word {
	return say("after the step %s the scratch server no longer answers as the one on which the check began", step)
}

type none struct{}

func must[T any](ctx context.Context, c *check, name word, step func() (T, word, error)) (T, error) {
	var value T
	var failed error
	if err := c.report.run(name, func() (summary word, err error) {
		value, summary, err = step()
		failed = err
		return summary, err
	}); err != nil {
		return value, err
	}
	switch {
	case ctx.Err() != nil:
		return value, ctx.Err()
	case failed != nil:
		return value, unknown("the step %s could not finish, so nothing after it was run: %s", name, c.report.names.cause(failed))
	case !c.copies.sameServer(ctx):
		return value, unknown("%s", otherServer(name))
	}
	return value, nil
}

func (c *check) readRecord(dump *privateDump) error {
	if c.in.record == "" {
		c.report.note("SNAPSHOT_RECORD is not set: the dump was not compared with its record")
		return nil
	}
	content, err := os.ReadFile(c.in.record)
	if err != nil {
		return unknown("SNAPSHOT_RECORD cannot be read")
	}
	var record snapshotRecord
	if err := json.Unmarshal(content, &record); err != nil {
		return unknown("SNAPSHOT_RECORD does not decode")
	}
	project, is := projectKey(strings.ToUpper(record.Project))
	if !is {
		return unknown("SNAPSHOT_RECORD names a project that is no project key")
	}
	c.record, c.project, c.report.Project = &record, project, project
	if dump.sha256 != record.SHA256 {
		return unknown("the dump is not the one that SNAPSHOT_RECORD describes: its sha256 is another")
	}
	return nil
}

func (c *check) versions(ctx context.Context, passed *passedDump) (none, word, error) {
	if err := c.copies.restore(ctx, untouched, passed); err != nil {
		return none{}, "", err
	}
	summary, err := c.readStore(ctx, passed.versions)
	return none{}, summary, err
}

func (c *check) readStore(ctx context.Context, dumped []int64) (word, error) {
	if err := c.copies.noteSize(ctx, untouched); err != nil {
		return "", err
	}
	conn, err := c.copies.connect(ctx, untouched)
	if err != nil {
		return "", err
	}
	defer hangUp(ctx, conn)
	if c.tables, err = countTables(ctx, conn); err != nil {
		return "", err
	}
	if c.empty() {
		if c.record == nil {
			return "", unknown("the dump holds an empty database, and no record says of which project")
		}
		c.projects, c.baseReads = []word{c.project}, &baseReads{}
		c.compareBuild(nil)
		c.compareRecord(nil)
		return say("an empty database of %s, %d migrations will be applied", c.project, len(c.pending)), nil
	}
	stored, err := storedVersions(ctx, conn)
	if err != nil {
		return "", unknown("the restored database is no Legion store: %s", c.report.names.cause(err))
	}
	if !slices.Equal(stored, slices.Sorted(slices.Values(dumped))) {
		return "", unknown("the restored store holds other schema versions than its dump says")
	}
	c.compareBuild(stored)
	if err := c.readProjects(ctx, conn); err != nil {
		return "", err
	}
	if err := c.readUntouchedBaseReads(ctx, conn); err != nil {
		return "", err
	}
	c.compareRecord(stored)
	return say("%d versions in the store, %d migrations will be applied, %d tables", len(stored), len(c.pending), len(c.tables)), nil
}

func (c *check) compareBuild(stored []int64) {
	known := map[int64]bool{}
	for _, migration := range c.build {
		known[int64(migration.Version)] = true
		if !slices.Contains(stored, int64(migration.Version)) {
			c.pending = append(c.pending, migration)
		}
	}
	expected := c.expectedVersions()
	for _, version := range stored {
		if !known[version] && !slices.Contains(expected, version) {
			c.report.find(nil, "the new daemon does not know version %d, which this store holds", version)
		}
	}
	for _, version := range expected {
		if !known[version] && !slices.Contains(stored, version) {
			c.report.find(nil, "the store does not hold version %d, which the record expects of it", version)
		}
	}
}

func (c *check) empty() bool { return len(c.tables) == 0 }

func storedVersions(ctx context.Context, conn *pgx.Conn) ([]int64, error) {
	rows, err := conn.Query(ctx, "select version::bigint from schema_version order by version")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (c *check) expectedVersions() []int64 {
	if c.record == nil {
		return nil
	}
	return c.record.Expected
}

func (c *check) readProjects(ctx context.Context, conn *pgx.Conn) error {
	tables, err := tablesOf(ctx, conn)
	if err != nil {
		return err
	}
	holds := map[word][]word{}
	for _, t := range tables {
		named := c.manifest.projectOf(t)
		if named == "" {
			continue
		}
		rows, err := conn.Query(ctx, "select distinct upper(coalesce("+named+", '')) from "+t.from())
		if err != nil {
			return unknown("the store does not say which project it is: %s", c.report.names.cause(err))
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return unknown("the store does not say which project it is: %s", c.report.names.cause(err))
		}
		name := c.report.names.relation(t.schema, t.name)
		for _, text := range held {
			if project, is := projectKey(text); is {
				holds[project] = append(holds[project], name)
			} else {
				c.report.find(nil, "a row of %s names a project that is no project key", name)
			}
		}
	}
	if c.record != nil {
		holds[c.project] = nil
	}
	c.projects = slices.Sorted(maps.Keys(holds))
	for _, project := range c.projects {
		if c.record != nil && project != c.project {
			c.report.find(nil, "the store holds rows of %s in %s, and the record names the project %s", project, joined(holds[project], ", "), c.project)
		}
	}
	if len(c.projects) == 0 {
		return unknown("the store names no project, so no daemon can boot on it")
	}
	return nil
}

func (c *check) compareRecord(stored []int64) {
	if c.record == nil {
		return
	}
	recorded := slices.Sorted(slices.Values(c.record.Versions))
	if !slices.Equal(recorded, stored) {
		c.report.find(nil, "the restored store holds other schema versions (%d) than the record names (%d)", len(stored), len(recorded))
	}
	for _, name := range slices.Sorted(maps.Keys(c.record.Rows)) {
		was := c.record.Rows[name]
		is, stands := c.tables[name]
		if !stands {
			c.report.find(nil, "the record names %s, which the restored store does not hold", c.report.names.recorded(name))
		} else if is != was {
			c.report.find(nil, "%s holds %d rows, and the record says %d", c.report.names.recorded(name), is, was)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.tables)) {
		if _, recorded := c.record.Rows[name]; !recorded {
			c.report.find(nil, "%s stands in the restored store, and the record does not name it", c.report.names.recorded(name))
		}
	}
}

const nothingToLose word = "the database is empty, so no migration can lose a row of it"

func (c *check) reviewed(context.Context) (word, error) {
	if c.empty() {
		return nothingToLose, nil
	}
	for _, migration := range c.pending {
		name, digest := migrationName(migration), migrationDigest(migration)
		known, same := c.manifest.reviewed(name, digest)
		switch {
		case !known:
			c.report.find(nil, "the migration %s (version %d, sha256 %s) is not in the reviewed manifest", word(name), migration.Version, word(digest))
		case !same:
			c.report.find(nil, "the migration %s (version %d) changed since its review: its sha256 is now %s", word(name), migration.Version, word(digest))
		}
	}
	proven, cited, held := c.manifest.counts()
	return say("%d migrations compared with the review list; of its %d entries %d pass only a row that proves it, %d rest on a decision or a cited fact, and %d hold", len(c.pending), proven+cited+held, proven, cited, held), nil
}

func (c *check) pendingNamed(name string) bool {
	return slices.ContainsFunc(c.pending, func(m migrations.Migration) bool { return migrationName(m) == name })
}

func (c *check) open(ctx context.Context, role string, key word) (*store.Store, func(), error) {
	project := string(key)
	st, err := store.OpenGated(ctx, c.copies.dsn(role), pg.Gate{Project: project, Deposed: func(*pg.DeposedError) {}}, c.copies.server)
	if err != nil {
		return nil, nil, err
	}
	lock, err := st.TakeProject(ctx, project, store.ProjectLockOptions{})
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	return st, func() {
		_ = lock.Release(context.WithoutCancel(ctx))
		st.Close()
	}, nil
}

func (c *check) openCopy(ctx context.Context, role string) (*store.Store, error) {
	return store.OpenGated(ctx, c.copies.dsn(role), pg.Gate{}, c.copies.server)
}

func (c *check) migrate(ctx context.Context) (word, error) {
	if err := c.copies.create(ctx, migrated, untouched); err != nil {
		return "", err
	}
	booting := pg.Track(ctx, pg.ClassBoot)
	project := c.projects[0]
	st, release, err := c.open(booting, migrated, project)
	if err != nil {
		return "", err
	}
	defer release()
	for _, project := range c.projects {
		token, err := claim.ProjectToken(string(project))
		if err != nil {
			return "", err
		}
		legacy, err := st.HasLegacySandboxClaims(booting, token)
		if err != nil {
			return "", err
		}
		if legacy {
			c.report.find(nil, "a daemon on Kubernetes does not start on this store: a live claim of %s has a Sandbox locator of the older shape", project)
		}
	}
	started := time.Now()
	applied, stopped := st.PG().Migrate(booting, c.build)
	took := time.Since(started)
	if stopped != nil && serverFault(stopped) {
		return "", stopped
	}
	left, fence, err := c.lacking(ctx)
	if err != nil {
		return "", err
	}
	if stopped != nil {
		c.migrationStopped(left, stopped)
		return say("%d of %d migrations applied", applied, len(c.pending)), nil
	}
	if applied != len(c.pending) {
		c.report.find(nil, "the migration applied %d migrations, not the %d that the store lacks", applied, len(c.pending))
	}
	for _, migration := range left {
		c.report.find(nil, "after the migration the store does not hold the version %d (%s)", migration.Version, word(migrationName(migration)))
	}
	if !fence {
		c.report.find(nil, "after the migration the store does not hold the function legion_tree_fence()")
	}
	if len(left) > 0 || !fence {
		return say("%d migrations applied, and the store lacks a part of the new schema", applied), nil
	}
	second, err := st.PG().Migrate(booting, c.build)
	if err != nil {
		return "", err
	}
	if second != 0 {
		c.report.find(nil, "a second migration applied %d migrations, not 0", second)
	}
	c.migrated = true
	return say("%d migrations applied in %.1f s, a second run applied %d", applied, took.Seconds(), second), nil
}

func (c *check) lacking(ctx context.Context) (left []migrations.Migration, fence bool, err error) {
	conn, err := c.copies.connect(ctx, migrated)
	if err != nil {
		return nil, false, err
	}
	defer hangUp(ctx, conn)
	stored, err := storedVersions(ctx, conn)
	if err != nil {
		return nil, false, err
	}
	err = conn.QueryRow(ctx, "select to_regprocedure('legion_tree_fence()') is not null").Scan(&fence)
	return slices.DeleteFunc(slices.Clone(c.build), func(m migrations.Migration) bool { return slices.Contains(stored, int64(m.Version)) }), fence, err
}

var issueNamed = regexp.MustCompile(`\bissue ([A-Z][A-Z0-9]{0,15}-[0-9]{1,9})\b`)

func (c *check) migrationStopped(left []migrations.Migration, err error) {
	name, sql := word("an unknown one"), ""
	if len(left) > 0 {
		name, sql = word(migrationName(left[0])), left[0].SQL
	}
	text := c.report.names.cause(err)
	keys := issues{}
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		if condition, _, cut := strings.Cut(refused.Message, ":"); cut && strings.Contains(sql, "raise exception '"+condition+":") {
			text = word(condition)
		}
		for _, match := range issueNamed.FindAllStringSubmatch(refused.Message, -1) {
			keys.add(match[1])
		}
	}
	c.report.find(keys.sorted(), "the new daemon does not migrate this store: the migration %s stops with %q", name, text)
}

func (c *check) notRun() (word, error) {
	c.report.findUnmeasured(nil, "not run, because the store was not migrated")
	return "not run", nil
}

func (c *check) compare(ctx context.Context, stage word, from, to string, mapped bool, causes func(string) bool) (word, error) {
	if err := c.copies.noteSize(ctx, to); err != nil {
		return "", err
	}
	comparison := &comparison{stage: stage, manifest: c.manifest, mapped: mapped, causes: causes, names: &c.report.names,
		from: func(ctx context.Context) (*pgx.Conn, error) { return c.copies.connect(ctx, from) },
		to:   func(ctx context.Context) (*pgx.Conn, error) { return c.copies.connect(ctx, to) }}
	groups, err := comparison.run(ctx)
	if err != nil {
		return "", err
	}
	c.reportClasses(stage, comparison.classes)
	lost, added := 0, int64(0)
	for _, g := range groups {
		c.report.Groups = append(c.report.Groups, g)
		if g.Difference == rowsAdded {
			added += g.Count
		} else {
			lost++
		}
		for _, review := range g.Reviews {
			if review.Verdict == verdictHold {
				c.report.findNamed(g.Issues, say("%s: %d row(s)%s, %s (%s): %s %s%s", g.text(), g.Count, bracketed(g.seen), review.Verdict, review.ID,
					review.Reason, neededBeforeTheMove, review.Evidence))
			}
		}
		if len(g.Unreviewed) > 0 {
			c.report.findNamed(g.Issues, say("%s: %d row(s)%s, and no reviewed change explains %s", g.text(), g.Count, bracketed(g.seen), unexplained(g)))
		}
	}
	return say("%d groups of rows deleted, changed or dropped, %d rows added", lost, added), nil
}

func unexplained(g *group) word {
	if len(g.Columns) == 0 {
		return "it"
	}
	return "the column(s) " + joined(g.Unreviewed, " ")
}

func (c *check) migrationDiff(ctx context.Context) (word, error) {
	if !c.migrated {
		return c.notRun()
	}
	applied := map[string]bool{}
	for _, migration := range c.pending {
		applied[migrationName(migration)] = true
	}
	return c.compare(ctx, "migration", untouched, migrated, true, func(cause string) bool { return applied[cause] })
}

func (c *check) wayBack(ctx context.Context, passed *passedDump) (word, error) {
	for _, role := range []string{migrated, booted, rebooted} {
		if err := c.copies.drop(ctx, role); err != nil {
			return "", err
		}
	}
	if err := c.copies.restore(ctx, again, passed); err != nil {
		return "", err
	}
	return c.compare(ctx, "way back", untouched, again, false, nil)
}
