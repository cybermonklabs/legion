package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func rehearse(t *testing.T, store string, o options, last word) outcome {
	t.Helper()
	ctx := t.Context()
	reviewed, _ := reviewedFor(t, o)
	m, err := loadManifest(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	build, err := faultyBuild(o.build)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ParseConfig(storesServer(t).dsn)
	if err != nil {
		t.Fatal(err)
	}
	worker := admin.Copy()
	worker.User = storeOwner
	var out strings.Builder
	r := &report{out: &out, Project: "FIX", Steps: []stepResult{}, Findings: []finding{}, Groups: []*group{}, Notes: []word{}}
	c := &check{manifest: m, report: r, build: build, copies: &copies{admin: admin, worker: worker, tls: "disable", prefix: strings.TrimSuffix(store, untouched),
		made: map[string]bool{untouched: true}, report: r}}
	defer c.copies.dropAll(context.WithoutCancel(ctx))
	dir := t.TempDir()
	r.step = "versions"
	if err := c.takeStore(ctx); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name word
		run  func(context.Context) (word, error)
	}{{"stops", c.stops}, {"migrate", c.migrate}, {"diff", c.migrationDiff}, {"boot", c.boot}, {"base reads", c.judgeBaseReads}, {"read", c.read}}
	for _, step := range steps {
		if err = r.run(step.name, func() (word, error) { return step.run(ctx) }); err != nil || step.name == last {
			break
		}
	}
	if err == nil && !slices.ContainsFunc(r.Steps, func(s stepResult) bool { return s.Name == last }) {
		t.Fatalf("no step has the name %s", last)
	}
	result := outcome{code: r.end(dir, err), stdout: out.String()}
	result.readReports(t, dir)
	t.Logf("exit %d\n%s", result.code, result.stdout)
	return result
}

func (c *check) takeStore(ctx context.Context) error {
	conn, err := c.copies.connect(ctx, untouched)
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	if c.prints, err = fingerprints(ctx, conn); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, "select version::bigint from schema_version")
	if err != nil {
		return err
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, migration := range c.build {
		if !slices.Contains(stored, int64(migration.Version)) {
			c.pending = append(c.pending, migration)
		}
	}
	if err := c.readProjects(ctx, conn); err != nil {
		return err
	}
	return c.readUntouchedBaseReads(ctx, conn)
}
