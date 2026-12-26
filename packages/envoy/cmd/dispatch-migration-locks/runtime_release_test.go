package main

import (
	"bytes"
	"context"
	"io"
	"slices"
	"testing"
	"testing/fstest"
	"time"
)

func runtimeTarget(t *testing.T, name, sql string, setup ...string) (*checker, *target) {
	t.Helper()
	ctx := judgingContext(t)
	shared := fixtureBase.of(t, func() fstest.MapFS { return setOf(baseFiles) })
	c := checkerOn(t, shared.server, io.Discard)
	template := c.server.nextName("runtime")
	if err := c.server.create(ctx, template, shared.template); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.server.drop(context.WithoutCancel(ctx), template); err != nil {
			t.Errorf("drop the runtime regression's template: %v", err)
		}
	})
	for _, statement := range setup {
		execOn(t, c, template, statement)
	}
	m, set := addedSet(t, c, name, shared.set, "20261225010000_runtime.up.sql", sql)
	target := &target{Migration: m, Set: set, Template: template}
	if err := c.readTarget(ctx, target); err != nil {
		t.Fatal(err)
	}
	return c, target
}

func runtimeReport(t *testing.T, target *target, run runResult) report {
	t.Helper()
	j := judgement{Migration: target.Migration.Name, Statements: target.Statements, Catalog: target.Catalog,
		RunnerTimeout: 5 * time.Second, Kept: map[string]bool{"things": true},
		Transactions: run.Transactions, Probes: run.Probes, Evidence: runLines(run), Failures: run.Failures}
	r := judge(j)
	var out bytes.Buffer
	r.write(&out)
	t.Logf("report:\n%s", out.String())
	if len(run.Failures) != 0 || len(run.Children) != 1 || run.Children[0].Exit != 0 || run.Children[0].Interrupted != "" {
		t.Fatalf("runtime run did not complete: failures %v, children %+v", run.Failures, run.Children)
	}
	return r
}

func TestHoldersSurviveSQLBeforeTheFirstLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		waiting   bool
	}{
		{"pre_lock_delay", set500 + "select pg_sleep(5.2);\nlock table things in access exclusive mode;\n", true},
		{"compatible_fill", "update things set kind = 'filled';\n", false},
		{"short_unobserved_timeout", "set local lock_timeout = '1ms';\nlock table things in access exclusive mode;\n", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, target := runtimeTarget(t, row.name, row.sql)
			run := c.timedRun(judgingContext(t), target, runOptions{Kind: "holder", Relation: target.Catalog.byName["things"],
				Holders: []string{holdRead, holdWrite}, Probes: true, Policy: releaseAfterAttempt})
			runtimeReport(t, target, run)
			waited := waitedFor(&run, "things", "AccessExclusiveLock") > 0
			attempts := run.Children[0].migrationAttempts(target.Migration.Name)
			if row.waiting && !waited && len(attempts) == 0 {
				t.Fatal("the holders ended before the migration's first lock: no observed wait and no real failed attempt")
			}
			if row.name == "pre_lock_delay" && (!waited || !slices.ContainsFunc(run.Probes, func(p probeResult) bool { return p.Trigger == "queued" && p.ObservedWaiting })) {
				t.Fatalf("the delayed first request had no holder/probe coverage: transactions %+v, probes %+v", run.Transactions, run.Probes)
			}
			if row.name == "compatible_fill" && (waited || len(attempts) != 0 || !slices.ContainsFunc(run.Transactions, func(tx observedTransaction) bool { return tx.Committed })) {
				t.Fatalf("compatible holders stopped an ordinary fill: waited %t, attempts %+v, transactions %+v", waited, attempts, run.Transactions)
			}
			t.Logf("%s: child completed after %s; first-attempt failures %d, observed holder wait %t", row.name, run.Children[0].Elapsed, len(attempts), waited)
		})
	}
}
