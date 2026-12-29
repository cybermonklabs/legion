package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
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
	Name     string           `json:"name"`
	SHA256   string           `json:"sha256"`
	Versions []int64          `json:"versions"`
	Rows     map[string]int64 `json:"rows"`
}

var tableName = regexp.MustCompile(`^[a-z_]{1,63}\.[a-z0-9_]{1,63}$`)

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

type check struct {
	in       inputs
	manifest *manifest
	report   *report
	copies   *copies

	record   *snapshotRecord
	projects []string
	pending  []migrations.Migration
	prints   map[string]fingerprint
	migrated bool

	baseReads *baseReads
}

func summarize(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func (c *check) run(ctx context.Context) error {
	if err := c.readRecord(); err != nil {
		return err
	}
	var err error
	if c.copies, err = openCopies(ctx, c.in.dsn, c.report); err != nil {
		return err
	}
	defer c.copies.dropAll(ctx)
	steps := []struct {
		name string
		run  func(context.Context) (string, error)
	}{
		{"versions", c.versions},
		{"reviewed", c.reviewed},
		{"stops", c.stops},
		{"migrate", c.migrate},
		{"diff", c.migrationDiff},
		{"boot", c.boot},
		{"boot again", c.bootAgain},
		{"base reads", c.judgeBaseReads},
		{"read", c.read},
		{"way back", c.wayBack},
	}
	for _, step := range steps {
		if err := c.report.run(step.name, func() (string, error) { return step.run(ctx) }); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func (c *check) readRecord() error {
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
	if !plainName.MatchString(record.Project) || !plainName.MatchString(record.Name) {
		return unknown("SNAPSHOT_RECORD has no plain project and name")
	}
	c.record, c.report.Project, c.report.Name = &record, record.Project, record.Name
	dump, err := os.Open(c.in.dump)
	if err != nil {
		return unknown("SNAPSHOT_DUMP cannot be read")
	}
	defer func() { _ = dump.Close() }()
	digest := sha256.New()
	if _, err := io.Copy(digest, dump); err != nil {
		return unknown("SNAPSHOT_DUMP cannot be read")
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != record.SHA256 {
		return unknown("the dump is not the one that SNAPSHOT_RECORD describes: its sha256 is another")
	}
	return nil
}

func (c *check) versions(ctx context.Context) (string, error) {
	if err := c.copies.restore(ctx, untouched, c.in.dump); err != nil {
		return "", err
	}
	if err := c.copies.noteSize(ctx, untouched); err != nil {
		return "", err
	}
	conn, err := c.copies.connect(ctx, untouched)
	if err != nil {
		return "", err
	}
	defer hangUp(ctx, conn)
	if c.prints, err = fingerprints(ctx, conn); err != nil {
		return "", err
	}
	all, err := migrations.All()
	if err != nil {
		return "", unknown("the build's migrations do not load")
	}
	rows, err := conn.Query(ctx, "select version::bigint from schema_version order by version")
	if err != nil {
		return "", unknown("the restored database is no Legion store: %s", cause(err))
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return "", unknown("the restored database is no Legion store: %s", cause(err))
	}
	known := map[int64]bool{}
	for _, migration := range all {
		known[int64(migration.Version)] = true
		if !slices.Contains(stored, int64(migration.Version)) {
			c.pending = append(c.pending, migration)
		}
	}
	for _, version := range stored {
		if !known[version] {
			c.report.find(nil, "the new daemon does not know version %d, which this store holds", version)
		}
	}
	if err := c.readProjects(ctx, conn); err != nil {
		return "", err
	}
	if err := c.readUntouchedBaseReads(ctx, conn); err != nil {
		return "", err
	}
	c.compareRecord(stored)
	return summarize("%d versions in the store, %d migrations will be applied, %d tables", len(stored), len(c.pending), len(c.prints)), nil
}

func (c *check) readProjects(ctx context.Context, conn *pgx.Conn) error {
	rows, err := conn.Query(ctx, "select distinct project from issues order by project")
	if err != nil {
		return err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, project := range held {
		if !claim.IsProjectKey(project) {
			c.report.find(nil, "an issue row names a project that is no project key")
			continue
		}
		c.projects = append(c.projects, project)
	}
	if c.record != nil {
		named := strings.ToUpper(c.record.Project)
		if len(held) > 0 && !slices.Contains(c.projects, named) {
			c.report.find(nil, "the store holds issues of %s, and the record names the project %s", strings.Join(c.projects, " "), named)
		} else {
			c.projects = []string{named}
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
		is, stands := c.prints[name]
		if !stands {
			if !tableName.MatchString(name) {
				name = "a table"
			}
			c.report.find(nil, "the record names %s, which the restored store does not hold", name)
		} else if is.rows != was {
			c.report.find(nil, "%s holds %d rows, and the record says %d", name, is.rows, was)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.prints)) {
		if _, recorded := c.record.Rows[name]; !recorded {
			c.report.find(nil, "%s stands in the restored store, and the record does not name it", name)
		}
	}
}

func (c *check) reviewed(context.Context) (string, error) {
	for _, migration := range c.pending {
		name, digest := migrationName(migration), migrationDigest(migration)
		known, same := c.manifest.reviewed(name, digest)
		switch {
		case !known:
			c.report.find(nil, "the migration %s (version %d, sha256 %s) is not in the reviewed manifest", name, migration.Version, digest)
		case !same:
			c.report.find(nil, "the migration %s (version %d) changed since its review: its sha256 is now %s", name, migration.Version, digest)
		}
	}
	return summarize("%d migrations compared with the manifest", len(c.pending)), nil
}

func (c *check) pendingNamed(name string) bool {
	return slices.ContainsFunc(c.pending, func(m migrations.Migration) bool { return migrationName(m) == name })
}

func (c *check) open(ctx context.Context, role, project string) (*store.Store, func(), error) {
	st, err := store.OpenGated(ctx, c.copies.dsn(role), pg.Gate{Project: project, Deposed: func(*pg.DeposedError) {}}, nil)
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

func (c *check) migrate(ctx context.Context) (string, error) {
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
		token, err := claim.ProjectToken(project)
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
	applied, err := st.Migrate(booting)
	if err != nil {
		if serverFault(err) {
			return "", err
		}
		c.migrationStopped(ctx, applied, err)
		return summarize("%d of %d migrations applied", applied, len(c.pending)), nil
	}
	took := time.Since(started)
	if applied != len(c.pending) {
		c.report.find(nil, "the migration applied %d migrations, not the %d that the store lacks", applied, len(c.pending))
	}
	second, err := st.Migrate(booting)
	if err != nil {
		return "", err
	}
	if second != 0 {
		c.report.find(nil, "a second migration applied %d migrations, not 0", second)
	}
	c.migrated = true
	return summarize("%d migrations applied in %.1f s, a second run applied %d", applied, took.Seconds(), second), nil
}

var issueNamed = regexp.MustCompile(`\bissue ([A-Z][A-Z0-9]{0,15}-[0-9]{1,9})\b`)

func (c *check) migrationStopped(ctx context.Context, applied int, err error) {
	name, sql := "an unknown one", ""
	if applied < len(c.pending) {
		name, sql = migrationName(c.pending[applied]), c.pending[applied].SQL
	}
	text := cause(err)
	keys := issues{}
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		if condition, _, cut := strings.Cut(refused.Message, ":"); cut && strings.Contains(sql, "raise exception '"+condition+":") {
			text = condition
		}
		for _, match := range issueNamed.FindAllStringSubmatch(refused.Message, -1) {
			keys.add(match[1])
		}
	}
	c.report.find(keys.sorted(), "the new daemon does not migrate this store: the migration %s stops with %q", name, text)
}

func (c *check) notRun() (string, error) {
	c.report.findUnmeasured("not run, because the store was not migrated")
	return "not run", nil
}

func (c *check) compare(ctx context.Context, stage, from, to string, mapped bool, causes func(string) bool) (string, error) {
	if err := c.copies.noteSize(ctx, to); err != nil {
		return "", err
	}
	comparison := &comparison{stage: stage, manifest: c.manifest, mapped: mapped, words: &c.report.words,
		from: func(ctx context.Context) (*pgx.Conn, error) { return c.copies.connect(ctx, from) },
		to:   func(ctx context.Context) (*pgx.Conn, error) { return c.copies.connect(ctx, to) }}
	groups, err := comparison.run(ctx)
	if err != nil {
		return "", err
	}
	lost, added := 0, int64(0)
	for _, g := range groups {
		c.report.Groups = append(c.report.Groups, g)
		if g.Difference == rowsAdded {
			added += g.Count
			continue
		}
		lost++
		c.manifest.review(g, causes)
		for _, entry := range g.entries {
			g.Reviews = append(g.Reviews, groupReview{entry.ID, entry.Cause, entry.Verdict, entry.Reason})
			if entry.Verdict == verdictUnsure {
				c.report.findNamed(g.Issues, summarize("%s: %d row(s)%s, UNSURE (%s): %s", g, g.Count, bracketed(g.seen), entry.ID, entry.Reason))
			}
		}
		if len(g.Unreviewed) > 0 {
			c.report.findNamed(g.Issues, summarize("%s: %d row(s)%s, and no reviewed change explains %s", g, g.Count, bracketed(g.seen), unexplained(g)))
		}
	}
	return summarize("%d groups of rows deleted, changed or dropped, %d rows added", lost, added), nil
}

func unexplained(g *group) string {
	if len(g.Columns) == 0 {
		return "it"
	}
	return "the column(s) " + strings.Join(g.Unreviewed, " ")
}

func (c *check) migrationDiff(ctx context.Context) (string, error) {
	if !c.migrated {
		return c.notRun()
	}
	applied := map[string]bool{}
	for _, migration := range c.pending {
		applied[migrationName(migration)] = true
	}
	return c.compare(ctx, "migration", untouched, migrated, true, func(cause string) bool { return applied[cause] })
}

func (c *check) wayBack(ctx context.Context) (string, error) {
	for _, role := range []string{migrated, booted, rebooted} {
		if err := c.copies.drop(ctx, role); err != nil {
			return "", err
		}
	}
	if err := c.releaseUntouched(ctx); err != nil {
		return "", err
	}
	if err := c.copies.restore(ctx, again, c.in.dump); err != nil {
		return "", err
	}
	if err := c.copies.noteSize(ctx, again); err != nil {
		return "", err
	}
	if err := c.sameAsRestored(ctx, again, "a second restore of the dump gives another store"); err != nil {
		return "", err
	}
	return summarize("the dump restores again to the same %d tables, row for row", len(c.prints)), nil
}

func (c *check) sameAsRestored(ctx context.Context, role, otherwise string) error {
	conn, err := c.copies.connect(ctx, role)
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	prints, err := fingerprints(ctx, conn)
	if err != nil {
		return err
	}
	for _, differs := range differingTables(c.prints, prints) {
		c.report.find(nil, "%s: %s", otherwise, differs)
	}
	return nil
}

func (c *check) releaseUntouched(ctx context.Context) error {
	if !c.copies.made[untouched] {
		return nil
	}
	if err := c.sameAsRestored(ctx, untouched, "the check changed its untouched copy"); err != nil {
		return err
	}
	return c.copies.drop(ctx, untouched)
}
