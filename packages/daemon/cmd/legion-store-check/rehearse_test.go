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
	if o.given != nil {
		o.given(c)
	}
	dir := t.TempDir()
	steps := []struct {
		name word
		run  func(context.Context) (word, error)
	}{{"versions", c.takeStore}, {"stops", c.stops}, {"migrate", c.migrate}, {"diff", c.migrationDiff}, {"boot", c.boot}, {"base reads", c.judgeBaseReads}, {"read", c.read},
		{"way back", func(ctx context.Context) (word, error) {
			if err := c.copies.create(ctx, again, untouched); err != nil {
				return "", err
			}
			alter(t, c.copies.database(again), "set role "+storeOwner+";"+o.back)
			return c.compare(ctx, "way back", untouched, again, false, nil)
		}}}
	if o.back != "" {
		steps = append(steps[:1], steps[len(steps)-1])
	}
	for _, step := range steps {
		if err = r.run(step.name, func() (word, error) { return step.run(ctx) }); err != nil || r.broken && step.name == "versions" || step.name == last {
			break
		}
	}
	if o.after != nil {
		o.after(c)
	}
	if err == nil && !slices.ContainsFunc(r.Steps, func(s stepResult) bool { return s.Name == last }) {
		t.Fatalf("the check ended before the step %s:\n%s", last, out.String())
	}
	result := outcome{code: r.end(dir, err), stdout: out.String()}
	result.readReports(t, dir)
	t.Logf("exit %d\n%s", result.code, result.stdout)
	return result
}

func (c *check) takeStore(ctx context.Context) (word, error) {
	conn, err := c.copies.connect(ctx, untouched)
	if err != nil {
		return "", err
	}
	defer hangUp(ctx, conn)
	rows, err := conn.Query(ctx, "select version::bigint from schema_version")
	if err != nil {
		return "", err
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return "", err
	}
	return c.readStore(ctx, stored)
}
