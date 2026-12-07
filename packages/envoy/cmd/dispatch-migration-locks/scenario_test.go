package main

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The kept-table run inventory: every relation the selector keeps gets exactly one holder run,
// whose reader and writer hold their locks through every attempt of a fresh child, with probes,
// and exactly one unheld run, a fresh child with probes and no holder; a touched relation the
// release does not reach gets neither. A kept relation missing a run of either kind fails by name.
// Here the migration takes SHARE on things and people, both of which the release's code reaches,
// and ACCESS EXCLUSIVE on gadgets, which only the head's first migration created.
func TestEachKeptTableGetsAHolderRunAndAnUnheldRun(t *testing.T) {
	// Not parallel: the runs hold locks and time waits in real time.
	ctx := testwait.Context(t)
	r, _ := releaseFixture(t,
		files(migration("20261207110000_gadgets.up.sql"), "create table gadgets (id bigserial primary key, name text);\n"),
		files(migration("20261207120000_kind_indexes.up.sql"), "set local lock_timeout = '500ms';\ncreate index things_kind on things (kind);\ncreate index people_kind on people (member_kind);\nalter table gadgets add column note text;\n"),
	)
	ch, err := readChange(ctx, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Added) != 2 {
		t.Fatalf("the fixture adds %d migrations, want 2", len(ch.Added))
	}
	var out bytes.Buffer
	c := testChecker(t, r.dir, &out)
	release, _, err := resolveRelease(ctx, ch.Root)
	if err != nil {
		t.Fatal(err)
	}
	if c.release, err = readReleaseSource(ctx, ch.Root, release); err != nil {
		t.Fatal(err)
	}
	set, migrations, err := readBaseSet(ctx, ch.Root, ch.Base)
	if err != nil {
		t.Fatal(err)
	}
	template, err := c.buildBase(ctx, ch.Base, set, migrations)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	sets := make([]string, len(ch.Added))
	progress := maps.Clone(set)
	for i, m := range ch.Added {
		progress["migrations/"+m.Name] = &fstest.MapFile{Data: []byte(m.SQL)}
		if sets[i], err = writeSet(c.scratch, fmt.Sprintf("set-%d", i+1), progress); err != nil {
			t.Fatal(err)
		}
	}
	if applied, err := c.applyOnce(ctx, template, sets[0], "progress"); err != nil || applied.Exit != 0 {
		t.Fatalf("apply the first added migration to the progressing schema: %v %s", err, applied.Error)
	}

	result := c.judgeMigration(ctx, &target{Migration: ch.Added[1], Set: sets[1], Template: template})
	var report bytes.Buffer
	result.Report.write(&report)
	t.Logf("report:\n%s", report.String())
	if len(result.Report.Failures) > 0 {
		t.Fatalf("the migration's runs failed: %v", result.Report.Failures)
	}
	var kept []string
	for _, k := range result.Selection.Kept {
		kept = append(kept, k.Info.Name)
	}
	if want := []string{"people", "things"}; !slices.Equal(kept, want) {
		t.Fatalf("kept %v, want %v (gadgets is touched, and the release's code does not reach it)\n%s", kept, want, report.String())
	}
	runs := map[string][]runResult{}
	for _, run := range result.Runs {
		runs[run.Options.label()] = append(runs[run.Options.label()], run)
	}
	for _, name := range kept {
		holder, unheld := runs["holder "+name], runs["unheld "+name]
		if len(holder) != 1 {
			t.Errorf("kept %s has %d holder runs, want 1", name, len(holder))
		} else if o := holder[0].Options; !slices.Equal(o.Holders, []string{holdRead, holdWrite}) || !o.Probes || o.Policy != releaseAtExit || !holder[0].Retried {
			t.Errorf("kept %s's holder run had holders %v, probes %t, policy %v and retried %t; want a reader and a writer held through every attempt, probes, and a fresh child completing after them",
				name, o.Holders, o.Probes, o.Policy, holder[0].Retried)
		}
		if len(unheld) != 1 {
			t.Errorf("kept %s has %d unheld runs, want 1", name, len(unheld))
		} else if o := unheld[0].Options; len(o.Holders) != 0 || !o.Probes || len(unheld[0].Children) != 1 || unheld[0].Children[0].Exit != 0 {
			t.Errorf("kept %s's unheld run had holders %v, probes %t and children %+v; want no holder, probes and one fresh child that completes", name, o.Holders, o.Probes, unheld[0].Children)
		}
	}
	for label := range runs {
		switch label {
		case "discovery", "holder people", "unheld people", "holder things", "unheld things":
		default:
			t.Errorf("a run %q of no kept relation", label)
		}
	}
	if len(runs["discovery"]) != 1 {
		t.Errorf("%d discovery runs, want 1", len(runs["discovery"]))
	}
	if !result.Applied {
		t.Errorf("the migration did not apply to the progressing schema after its runs")
	}
}
