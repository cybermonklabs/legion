//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	handoverRollVersion = 20261227215723
	// handoverRollOldApp and handoverRollMigrateApp name the previous build's and the migrate
	// run's connections (their DATABASE_URL's application_name), so the lock sampler tells a
	// write of the previous build from the migrate run that holds it.
	handoverRollOldApp     = "handover-previous-build"
	handoverRollMigrateApp = "handover-migrate"
	// handoverRollHoldApp names the test's hold of the first issue of the fill's second batch.
	handoverRollHoldApp = "handover-hold"
	// handoverRollWriteBound is the longest a read or a write of the previous build may wait while
	// this build migrates and fills. The previous build sets no lock or statement timeout on an
	// issue's write, so a write waits as long as a lock it needs is held; the Legion daemon gives
	// a Dispatch request 10 s (requestTimeout in packages/daemon/internal/dispatch/client.go). The
	// bound is the migrate runner's lock_timeout, the longest one of its statements queues a write
	// behind it.
	handoverRollWriteBound = pgmigrate.LockTimeout
	// handoverRollScaleEnv runs the test at production's volume (13,000 issues, about 3,000,000
	// events), the measurement of the waits a write meets, which then must include a wait on the
	// migrate run's locks; without it, 1,100 issues with 10 to 40 events each, three fill batches.
	handoverRollScaleEnv = "DISPATCH_HANDOVER_FILL_SCALE"
	// handoverRollMigrationLockTimeout is 20261227215723's own lock_timeout from its CREATE
	// TRIGGER on: the longest the previous build's appends queue behind one attempt's request.
	handoverRollMigrationLockTimeout = 500 * time.Millisecond
	// handoverRollGateHold is how long the gate holds events after the migration first waits on
	// it, as a long transaction of the previous build that appended an event would: longer than
	// pgmigrate.LockTimeout, so a migration bounded only by the runner's 5 s would hold the
	// previous build's appends about 5 s, and one bounded by its own 500 ms holds them at most
	// that per attempt, its runner trying again after each pause.
	handoverRollGateHold = pgmigrate.LockTimeout + time.Second
	// handoverRollWriters is how many writers of the previous build run at once.
	handoverRollWriters = 4
	// handoverRollBatch is the fill's batch, the issues each of its transactions locks.
	handoverRollBatch = store.IssueHandoverFactsFillBatch
	// handoverRollFillWaitBound is the longest a write of the previous build may wait on a lock
	// the fill holds: a batch locks its issues for a moment, and the migrations that lock a written
	// table for a moment wait at most 500 ms (store.EmbeddingsWriteCountsTriggersLockTimeout), the
	// bound 20261227215723 sets on its own wait for events.
	handoverRollFillWaitBound = 500 * time.Millisecond
	// handoverRollOldPatchApp is the application_name the previous build gives each issue
	// write's transaction when built with testhooks, as both builds of this row are
	// (d8e9c87e internal/dispatch/api/issue_patch.go:32, :319): a sampler that reads only
	// handoverRollOldApp does not see the previous build's writes wait.
	handoverRollOldPatchApp = "dispatch-issue-patch"
)

// The previous build serves every read and write while this build's migrate run adds the
// handover facts (20261227215723_issues_handover_facts) and fills them in batches, including a
// write of an issue in the batch being filled, and no write waits past handoverRollWriteBound.
// What the previous build writes during the fill, and across a migrate run killed in the middle
// of a batch and run again, is kept: a person's label on a triage root and the person's later
// move back to triage answer each other (status_seq > legion_label_seq), a person's label with no
// later move still hands the issue over (status_seq <= legion_label_seq, legion_label_by user),
// and a comment changes no fact. Every issue's facts then agree with its history, and this
// build's reads and listings serve them.
//
//nolint:paralleltest // it starts this tree's process while the earlier build's runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestThePreviousBuildServesAndKeepsItsHandoversWhileThisBuildFillsTheHandoverFacts(t *testing.T) {
	earlier := openPreviousBuild(t)
	b := unmigratedPair(t, earlier)
	ctx := testwait.Context(t)
	dsn := b.databaseURL(t)
	oldDSN := releaseDSN(t, dsn, "application_name", handoverRollOldApp)
	migrateDSN := releaseDSN(t, dsn, "application_name", handoverRollMigrateApp)

	// The previous build migrates the empty database to its schema at its boot; the seed then
	// writes as a replica, as an import does, before the previous build serves it.
	stop(t, b.startPrevious(t, nil))
	if migrateRead[bool](t, b.database, `select exists (select from schema_migrations where version = $1)`, handoverRollVersion) {
		t.Skipf("the earlier build (%s) already carries %d_issues_handover_facts, so no migrate run of this build adds the facts beside it",
			shortCommit(earlier.commit), handoverRollVersion)
	}
	scale := os.Getenv(handoverRollScaleEnv) == "1"
	issues, spread := 1100, 30
	if scale {
		issues, spread = 13000, 880
	}
	seeding := time.Now()
	seed := handoverRollConn(t, ctx, dsn)
	for _, statement := range handoverRollSeed(issues, spread) {
		if _, err := seed.Exec(ctx, statement); err != nil {
			t.Fatalf("seed (%.60s): %v", statement, err)
		}
	}
	var seededEvents int64
	if err := seed.QueryRow(ctx, `select count(*) from events`).Scan(&seededEvents); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded %d issues and %d events in %s", issues, seededEvents, time.Since(seeding).Round(time.Millisecond))

	old := b.build.executable().start(t, oldDSN, handoverRollPreviousOptions(b))
	waitTwoBuildHealthy(t, old)
	b.a = old
	old.createProject(t, "AAH", "Filled first")
	old.createProject(t, "ZZH", "Filled last")
	commented := handoverRollCreate(t, old, "AAH", "Calibrate the tide gauges")
	genuine := handoverRollCreate(t, old, "ZZH", "Rotate the staging certificate")
	retriaged := handoverRollCreate(t, old, "ZZH", "Archive the nightly export bucket")
	for _, key := range []string{commented, genuine, retriaged} {
		if status := migrateRead[string](t, b.database, `select status from issues where key = $1`, key); status != "triage" {
			t.Fatalf("the previous build created %s in %s; want triage", key, status)
		}
	}

	// Phase 1: the migration and the fill's first batch, with the previous build serving. The
	// test holds the issue at offset handoverRollBatch, the first of the fill's second batch, so the second
	// batch waits on it with its transaction open. It takes that hold while the migrate run is
	// inside 20261227215723, after every earlier migration of the release: the hold's transaction
	// has an xid, and CREATE INDEX CONCURRENTLY waits for every older transaction to end, so a
	// hold taken before the run stops the release's concurrent index builds, and the previous
	// build's own, which no write of the previous build does. The gate holds events in ROW
	// EXCLUSIVE, as an append does, with no xid, which stops the migration's CREATE TRIGGER until
	// the hold is taken and no index build. The migration locks no row of issues, so the hold is
	// granted at once. The previous build's appends queue behind the migration's CREATE TRIGGER
	// while the gate holds it and until the migration commits, which the phase's longest wait
	// includes.
	phase1 := startHandoverRoll(t, ctx, old, dsn, "")
	held := handoverRollAvoid(t, b, phase1, handoverRollBatch)
	openGate := handoverRollGate(t, ctx, dsn)
	page := lanePage(t)
	migrating := time.Now()
	step := startLaneMigrate(t, b.executable, migrateDSN, page)
	handoverRollAwaitTheMigrationAtTheGate(t, b, step.Process)
	gated := time.Now()
	t.Logf("the migrate run reached 20261227215723, after the release's earlier migrations, %s after it started", gated.Sub(migrating).Round(time.Millisecond))
	triggerLock := handoverRollWatchTheTriggerLock(t, ctx, dsn)
	release := handoverRollHoldOf(t, ctx, releaseDSN(t, dsn, "application_name", handoverRollHoldApp), held)
	testwait.Span(t, time.Until(gated.Add(handoverRollGateHold)), "the gate stands for a long transaction of the previous build that appended an event, which ends on its own time and no state of the migrate run: it must outlast pgmigrate.LockTimeout, so that a migration bounded by the runner's 5 s alone would hold the previous build's appends that long")
	openGate()
	opened := time.Now()
	handoverRollAwaitFillWait(t, b, step.Process)
	filling := time.Now()
	heldTrigger, committed := triggerLock()
	retries := strings.Count(step.Process.Output.String(), "gave up waiting for a lock")
	t.Logf("the gate held events %s after the migration first waited on it; the migration's attempts gave up %d times; once granted, it held SHARE ROW EXCLUSIVE on events %s, to its commit; its fill's second batch waited on %s %s after the gate opened, %s after the run started",
		opened.Sub(gated).Round(time.Millisecond), retries, heldTrigger.Round(time.Millisecond), held, filling.Sub(opened).Round(time.Millisecond), filling.Sub(migrating).Round(time.Millisecond))
	if !migrateRead[bool](t, b.database, `select exists (select from schema_migrations where version = $1)`, handoverRollVersion) {
		t.Fatalf("the fill waits on %s with 20261227215723 not applied; want the migration committed before its fill", held)
	}
	lastOfFirst := handoverRollCursor(t, b)
	if lastOfFirst == "" || !handoverRollBefore(t, b, lastOfFirst, held) || handoverRollBefore(t, b, lastOfFirst, commented) {
		t.Fatalf("the fill's cursor is %q with its second batch waiting on %s; want its first batch, which holds %s, committed", lastOfFirst, held, commented)
	}

	// A comment on an issue the fill has filled changes none of its facts.
	before := handoverRollFacts(t, b, commented)
	if before.statusSeq == "null" {
		t.Fatalf("%s, in the fill's first batch, holds %s; want a known status_seq", commented, before)
	}
	old.call(t, http.MethodPost, "/api/v1/issues/"+commented+"/comments", `{"body":"The gauges drift after a storm."}`, http.StatusCreated)
	if after := handoverRollFacts(t, b, commented); after.handoverRollFactsOnly() != before.handoverRollFactsOnly() || after.lastSeq <= before.lastSeq {
		t.Fatalf("the previous build's comment on %s moved its facts from %s to %s; want its last_seq moved and no fact", commented, before, after)
	}

	// A person's label on each ZZH root, not yet filled: the trigger writes the label facts in the
	// label's own transaction, and the status move stays unknown until the fill reaches it.
	for _, key := range []string{genuine, retriaged} {
		old.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"labels_add":["legion"]}`, http.StatusOK)
		labelSeq := handoverRollEventSeq(t, b, key, "labels")
		facts := handoverRollFacts(t, b, key)
		if facts.statusSeq != "null" || facts.labelSeq != strconv.FormatInt(labelSeq, 10) || facts.labelBy != "user" {
			t.Fatalf("after the previous build's write of a person's label at %d on %s, before the fill reaches it, it holds %s; want status_seq null, legion_label_seq %d, legion_label_by user",
				labelSeq, key, facts, labelSeq)
		}
	}
	phase1.finish(t, "the migration and the first batch")
	phase1Ended := time.Now()
	gateWrites, gateFailed, gateLongest := phase1.during(gated, committed)
	waitSamples, longestOnEvents := phase1.waitsDuring(gated, committed.Add(time.Second), handoverRollOnEvents)
	t.Logf("from the migration's first wait on the gate to its commit, %s: the previous build had %d writes in flight, %d failed, the longest %s; in %d lock samples one of its connections waited for events, the longest %s (the migration's lock_timeout %s, its held time %s)",
		committed.Sub(gated).Round(time.Millisecond), gateWrites, gateFailed, gateLongest.Round(time.Millisecond), waitSamples, longestOnEvents.Round(time.Millisecond),
		handoverRollMigrationLockTimeout, heldTrigger.Round(time.Millisecond))
	if bound := handoverRollMigrationLockTimeout + heldTrigger + 250*time.Millisecond; heldTrigger == 0 || gateWrites == 0 || gateFailed != 0 || waitSamples == 0 || longestOnEvents > bound || retries == 0 {
		t.Errorf("with the gate holding events %s: the watch saw the migration hold its lock %s; %d writes of the previous build, %d failed; in %d samples one waited for events, the longest %s; the migration's attempts gave up %d times; want the hold seen, writes, none failed, a wait for events seen and none past %s (the migration's lock_timeout, its held time and 250 ms for the sampling), and at least one attempt given up",
			opened.Sub(gated).Round(time.Millisecond), heldTrigger.Round(time.Millisecond), gateWrites, gateFailed, waitSamples, longestOnEvents.Round(time.Millisecond), retries, bound)
	}

	// The run dies in the middle of its second batch, which commits nothing.
	if err := step.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	releaseProcessExit(t, step.Process, -1)
	release()
	testwait.Eventually(t, "the killed migrate run's connections to end", func() bool {
		return migrateRead[int](t, b.database, `select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`, handoverRollMigrateApp) == 0
	})
	if cursor := handoverRollCursor(t, b); cursor != lastOfFirst {
		t.Fatalf("after the run died in its second batch, the fill's cursor is %q; want %q, the first batch's last issue", cursor, lastOfFirst)
	}

	// Between the runs the person moves the retriaged root to backlog, and during the next run
	// back to triage.
	old.call(t, http.MethodPatch, "/api/v1/issues/"+retriaged, `{"status":"backlog"}`, http.StatusOK)

	// Phase 2: the next run resumes at the cursor; its third batch waits on a held issue while
	// the person moves the retriaged root back to triage, then the fill runs to its end.
	heldAgain, releaseAgain := handoverRollHold(t, ctx, b, dsn, 2*handoverRollBatch)
	phase2 := startHandoverRoll(t, ctx, old, dsn, heldAgain)
	page = lanePage(t)
	resuming := time.Now()
	resumed := startLaneMigrate(t, b.executable, migrateDSN, page)
	handoverRollAwaitFillWait(t, b, resumed.Process)
	if cursor := handoverRollCursor(t, b); cursor == "" || !handoverRollBefore(t, b, lastOfFirst, cursor) || !handoverRollBefore(t, b, cursor, heldAgain) {
		t.Fatalf("the resumed run waits on %s with its cursor at %q; want its first batch, the one after %s, committed", heldAgain, cursor, lastOfFirst)
	}
	old.call(t, http.MethodPatch, "/api/v1/issues/"+retriaged, `{"status":"triage"}`, http.StatusOK)
	releaseAgain()
	releasedAgain := time.Now()
	requireLaneMigrate(t, b.database, page, resumed)
	t.Logf("the resumed migrate run took %s, %s of it the test's hold of %s; its fill: %s", time.Since(resuming).Round(time.Millisecond),
		releasedAgain.Sub(resuming).Round(time.Millisecond), heldAgain, handoverRollFillLine(resumed.Output.String()))
	phase2.finish(t, "the resumed fill")
	fill1Samples, fill1Longest := phase1.waitsDuring(committed, phase1Ended, handoverRollOnAnIssue)
	fill2Samples, fill2Longest := phase2.waitsDuring(resuming, time.Now(), handoverRollOnAnIssue)
	t.Logf("in batches of %d issues, the previous build's issue writes waited on a lock other than events in %d samples, the longest %s, during the first run's fill, and in %d, the longest %s, during the resumed fill",
		handoverRollBatch, fill1Samples, fill1Longest.Round(time.Millisecond), fill2Samples, fill2Longest.Round(time.Millisecond))
	if longest := max(fill1Longest, fill2Longest); longest > handoverRollFillWaitBound || (scale && fill1Samples+fill2Samples == 0) {
		t.Errorf("in batches of %d issues, a write of the previous build waited %s on a lock during the fill, in %d samples; want none past %s, and at production volume a wait seen",
			handoverRollBatch, longest.Round(time.Millisecond), fill1Samples+fill2Samples, handoverRollFillWaitBound)
	}
	if owed := migrateRead[bool](t, b.database, `select exists (select from issue_handover_facts_fill)`); owed {
		t.Fatal("the resumed run ended with the fill still owed")
	}
	if filled := handoverRollFilledCount(resumed.Output.String()); filled <= 0 || filled > int64(issues+3-handoverRollBatch) {
		t.Fatalf("the resumed run filled %d issues; want between 1 and %d, the issues after the first run's batch:\n%s", filled, issues+3-handoverRollBatch, resumed.Output.String())
	}

	// What the previous build wrote is kept.
	labelSeq := handoverRollEventSeq(t, b, genuine, "labels")
	if got, want := handoverRollFacts(t, b, genuine).handoverRollFactsOnly(), fmt.Sprintf("status_seq 1, legion_label_seq %d, legion_label_by user", labelSeq); got != want {
		t.Errorf("%s, labelled by a person in triage during the fill with no later move, holds %s; want %s, still handed over", genuine, got, want)
	}
	retriagedLabel, retriagedMove := handoverRollEventSeq(t, b, retriaged, "labels"), handoverRollEventSeq(t, b, retriaged, "status")
	if got, want := handoverRollFacts(t, b, retriaged).handoverRollFactsOnly(), fmt.Sprintf("status_seq %d, legion_label_seq %d, legion_label_by user", retriagedMove, retriagedLabel); got != want || retriagedMove <= retriagedLabel {
		t.Errorf("%s, labelled at %d and moved back to triage at %d across the killed run, holds %s; want %s, the move answering the label", retriaged, retriagedLabel, retriagedMove, got, want)
	}
	if got := handoverRollFacts(t, b, commented).handoverRollFactsOnly(); got != before.handoverRollFactsOnly() {
		t.Errorf("%s holds %s after the fill; want %s, as before its comment", commented, got, before.handoverRollFactsOnly())
	}
	var wrong []string
	if err := handoverRollConn(t, ctx, dsn).QueryRow(ctx, handoverRollDisagreements).Scan(&wrong); err != nil {
		t.Fatalf("read the issues whose facts their history does not give: %v", err)
	}
	if len(wrong) != 0 {
		t.Errorf("%d issues hold facts their history does not give, the first: %v", len(wrong), wrong[:min(len(wrong), 5)])
	}

	// This build serves the same facts on each read and listing row.
	current := b.startCurrent(t, nil)
	for _, key := range []string{genuine, retriaged, commented} {
		want := handoverRollFacts(t, b, key).handoverRollFactsOnly()
		project, _, _ := strings.Cut(key, "-")
		for _, path := range []string{"/api/v1/issues/" + key, "/api/v2/issues/" + key, "/api/v1/issues?project=" + project} {
			if got := handoverRollServed(t, current, path, key); got != want {
				t.Errorf("this build's %s answers %s for %s; want %s, the row's", path, got, key, want)
			}
		}
	}
	if scale {
		phase1.requireWaitedOnTheRun(t, phase2)
	}
}

func handoverRollPreviousOptions(b *twoBuilds) dispatchOptions {
	options := b.options(nil)
	options.WebDist = b.build.path("web")
	return options
}

func handoverRollConn(t *testing.T, ctx context.Context, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(ctx)) })
	if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func handoverRollCreate(t *testing.T, old *dispatchProcess, project, title string) string {
	t.Helper()
	created := old.call(t, http.MethodPost, "/api/v1/issues",
		fmt.Sprintf(`{"project":%q,"title":%q,"spec":"Follow the runbook.","force":true}`, project, title), http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create %q in %s: %v: %s", title, project, err, created)
	}
	return issue.Key
}

// handoverRollAvoid names the issue at offset in key order, the first issue of a later fill
// batch, and has roll stop writing it, so none of the roll's writes waits on a hold of it.
func handoverRollAvoid(t *testing.T, b *twoBuilds, roll *handoverRoll, offset int) string {
	t.Helper()
	key := migrateRead[string](t, b.database, `select key from issues order by key offset $1 limit 1`, offset)
	roll.avoid(key)
	since := roll.writes.Load()
	testwait.Eventually(t, "two more writes of the previous build, none of them of "+key, func() bool { return roll.writes.Load() >= since+2 })
	return key
}

// handoverRollGate holds events in ROW EXCLUSIVE, the lock each append takes, in a transaction of
// its own until the returned func. Appends go on beside it; the migration's CREATE TRIGGER, which
// needs SHARE ROW EXCLUSIVE on events, waits for it.
func handoverRollGate(t *testing.T, ctx context.Context, dsn string) func() {
	t.Helper()
	conn := handoverRollConn(t, ctx, dsn)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `lock table events in row exclusive mode`); err != nil {
		t.Fatalf("hold events in ROW EXCLUSIVE: %v", err)
	}
	var once sync.Once
	open := func() {
		once.Do(func() {
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("end the gate's hold of events: %v", err)
			}
		})
	}
	t.Cleanup(open)
	return open
}

// handoverRollAwaitTheMigrationAtTheGate waits until the migrate run, in 20261227215723, waits for
// a lock on events, its CREATE TRIGGER behind the gate.
func handoverRollAwaitTheMigrationAtTheGate(t *testing.T, b *twoBuilds, run *cmdtest.Process) {
	t.Helper()
	if !testwait.Holds(handoverRollStepBound, 20*time.Millisecond, func() bool {
		select {
		case <-run.Exited:
			t.Fatalf("%v exited before it reached the gate:\n%s", run.Cmd.Args, run.Output.String())
		default:
		}
		return migrateRead[bool](t, b.database, `select exists (select from pg_stat_activity a
			 where a.datname = current_database() and a.application_name = $1 and a.query like '%issue_handover_facts%'
			   and exists (select from pg_locks l where l.pid = a.pid and not l.granted and l.relation = 'events'::regclass))`, handoverRollMigrateApp)
	}) {
		t.Fatalf("the migrate run did not wait at the gate inside 20261227215723 within %s; %s", handoverRollStepBound, handoverRollState(t, b, run))
	}
}

// handoverRollWatchTheTriggerLock watches, every 5 ms until the returned func, whether the
// migrate run holds SHARE ROW EXCLUSIVE on events, its CREATE TRIGGER's lock, and the func returns
// the longest unbroken span it saw it held, how long every append of the previous build waited
// behind the migration whatever its lock_timeout, and when that span ended, the migration's
// commit.
func handoverRollWatchTheTriggerLock(t *testing.T, ctx context.Context, dsn string) func() (time.Duration, time.Time) {
	t.Helper()
	conn := handoverRollConn(t, ctx, dsn)
	type span struct {
		longest time.Duration
		ended   time.Time
	}
	stop, done := make(chan struct{}), make(chan span, 1)
	go func() {
		var longest time.Duration
		var since, ended time.Time
		for {
			var held bool
			err := conn.QueryRow(ctx, `select exists (select from pg_locks l join pg_stat_activity a on a.pid = l.pid
				where a.application_name = $1 and l.locktype = 'relation' and l.relation = 'events'::regclass
				  and l.mode = 'ShareRowExclusiveLock' and l.granted)`, handoverRollMigrateApp).Scan(&held)
			now := time.Now()
			switch {
			case err == nil && held && since.IsZero():
				since = now
			case !held && !since.IsZero():
				if now.Sub(since) >= longest {
					longest, ended = now.Sub(since), now
				}
				since = time.Time{}
			}
			select {
			case <-stop:
				if !since.IsZero() && now.Sub(since) >= longest {
					longest, ended = now.Sub(since), now
				}
				done <- span{longest, ended}
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	var once sync.Once
	var seen span
	finish := func() (time.Duration, time.Time) {
		once.Do(func() {
			close(stop)
			seen = <-done
		})
		return seen.longest, seen.ended
	}
	t.Cleanup(func() { finish() })
	return finish
}

// handoverRollBefore reports whether issue key a comes before c in issues' key order, the order of
// the fill's batches: the database's collation, which is not Go's byte order ("SC1-12280" sorts
// after "SC10-7289").
func handoverRollBefore(t *testing.T, b *twoBuilds, a, c string) bool {
	t.Helper()
	return migrateRead[bool](t, b.database, `select x.key < y.key from issues x, issues y where x.key = $1 and y.key = $2`, a, c)
}

// handoverRollHoldOf holds key FOR UPDATE, on a connection to dsn, until the returned func, so the
// fill batch that reaches it waits in the middle, its transaction open.
func handoverRollHoldOf(t *testing.T, ctx context.Context, dsn, key string) func() {
	t.Helper()
	conn := handoverRollConn(t, ctx, dsn)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select from issues where key = $1 for update`, key); err != nil {
		t.Fatalf("hold %s: %v", key, err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("release %s: %v", key, err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// handoverRollHold holds the issue at offset in key order, the first issue of a later fill
// batch, until release, so the batch that reaches it waits in the middle, its transaction open.
func handoverRollHold(t *testing.T, ctx context.Context, b *twoBuilds, dsn string, offset int) (string, func()) {
	t.Helper()
	key := migrateRead[string](t, b.database, `select key from issues order by key offset $1 limit 1`, offset)
	return key, handoverRollHoldOf(t, ctx, dsn, key)
}

// handoverRollStepBound is how long the test waits for the migrate run to reach a step it watches
// for before it fails, naming what every connection was doing.
const handoverRollStepBound = 3 * time.Minute

func handoverRollAwaitFillWait(t *testing.T, b *twoBuilds, run *cmdtest.Process) {
	t.Helper()
	if !testwait.Holds(handoverRollStepBound, 50*time.Millisecond, func() bool {
		select {
		case <-run.Exited:
			t.Fatalf("%v exited before its fill waited on the held issue:\n%s", run.Cmd.Args, run.Output.String())
		default:
		}
		return migrateRead[int](t, b.database, `select count(*) from pg_stat_activity where datname = current_database()
			and application_name = $1 and `+lockwaittest.WaitingOn("transactionid")+` and query like '%for no key update%'`, handoverRollMigrateApp) == 1
	}) {
		t.Fatalf("the fill's batch did not wait on the held issue within %s; %s", handoverRollStepBound, handoverRollState(t, b, run))
	}
}

// handoverRollSessions names each client connection of the test's database: its application, its
// state, what it waits on and which connections block it, how long its transaction has been open,
// and its statement.
const handoverRollSessions = `
	select coalesce(array_agg(format('pid %s (%s) %s, waits on %s, blocked by %s, transaction open %s: %s',
	       a.pid, coalesce(nullif(a.application_name, ''), '-'), coalesce(a.state, '-'),
	       coalesce(a.wait_event_type || '/' || a.wait_event, 'nothing'), pg_blocking_pids(a.pid)::text,
	       coalesce(date_trunc('milliseconds', clock_timestamp() - a.xact_start)::text, 'no'),
	       left(regexp_replace(a.query, '\s+', ' ', 'g'), 240)) order by a.pid), '{}')
	  from pg_stat_activity a
	 where a.datname = current_database() and a.pid <> pg_backend_pid() and a.backend_type = 'client backend'`

// handoverRollWaits names each lock a connection of the test's database waits for.
const handoverRollWaits = `
	select coalesce(array_agg(format('pid %s waits for %s (%s) on %s', l.pid, l.mode, l.locktype,
	       coalesce(l.relation::regclass::text, l.transactionid::text, l.virtualxid, '-')) order by l.pid), '{}')
	  from pg_locks l
	 where not l.granted and (l.database is null or l.database = (select oid from pg_database where datname = current_database()))`

// handoverRollState is, for a failure's message, what each connection of the test's database does
// and waits on, the newest migration applied, and the end of the migrate run's output.
func handoverRollState(t *testing.T, b *twoBuilds, run *cmdtest.Process) string {
	t.Helper()
	sessions := migrateRead[[]string](t, b.database, handoverRollSessions)
	waits := migrateRead[[]string](t, b.database, handoverRollWaits)
	newest := migrateRead[int64](t, b.database, `select coalesce(max(version), 0)::bigint from schema_migrations`)
	output := run.Output.String()
	if len(output) > 8000 {
		output = "..." + output[len(output)-8000:]
	}
	return fmt.Sprintf("the newest applied migration is %d; the connections:\n  %s\nthe locks they wait for:\n  %s\nthe end of the migrate run's output:\n%s",
		newest, strings.Join(sessions, "\n  "), strings.Join(waits, "\n  "), output)
}

func handoverRollCursor(t *testing.T, b *twoBuilds) string {
	t.Helper()
	return migrateRead[string](t, b.database, `select coalesce((select issue_key from issue_handover_facts_fill), '')`)
}

// handoverRollEventSeq is the seq of the newest issue.updated on key whose changed names member.
func handoverRollEventSeq(t *testing.T, b *twoBuilds, key, member string) int64 {
	t.Helper()
	return migrateRead[int64](t, b.database, `select coalesce(max(seq), 0) from events
		where issue_key = $1 and type = 'issue.updated' and payload -> 'changed' ? $2`, key, member)
}

type handoverRollRow struct {
	statusSeq, labelSeq, labelBy string
	lastSeq                      int64
}

func (r handoverRollRow) handoverRollFactsOnly() string {
	return fmt.Sprintf("status_seq %s, legion_label_seq %s, legion_label_by %s", r.statusSeq, r.labelSeq, r.labelBy)
}

func (r handoverRollRow) String() string {
	return fmt.Sprintf("%s (last_seq %d)", r.handoverRollFactsOnly(), r.lastSeq)
}

func handoverRollFacts(t *testing.T, b *twoBuilds, key string) handoverRollRow {
	t.Helper()
	var row handoverRollRow
	if err := b.database.Pool.QueryRow(testwait.Context(t), `select coalesce(f.status_seq::text, 'null'), coalesce(f.legion_label_seq::text, 'null'),
		coalesce(f.legion_label_by, 'null'), i.last_seq from issues i left join issue_handover_facts f on f.issue_key = i.key where i.key = $1`, key).Scan(&row.statusSeq, &row.labelSeq, &row.labelBy, &row.lastSeq); err != nil {
		t.Fatalf("read the facts of %s: %v", key, err)
	}
	return row
}

// handoverRollServed reads key's facts on a read or a listing row of process p, in the form
// handoverRollFactsOnly writes.
func handoverRollServed(t *testing.T, p *dispatchProcess, path, key string) string {
	t.Helper()
	body := p.call(t, http.MethodGet, path, "", http.StatusOK)
	type members struct {
		Key            string          `json:"key"`
		StatusSeq      json.RawMessage `json:"status_seq"`
		LegionLabelSeq json.RawMessage `json:"legion_label_seq"`
		LegionLabelBy  json.RawMessage `json:"legion_label_by"`
	}
	var found *members
	var rows []members
	if err := json.Unmarshal(body, &rows); err == nil {
		for i := range rows {
			if rows[i].Key == key {
				found = &rows[i]
			}
		}
	} else {
		var one members
		if err := json.Unmarshal(body, &one); err != nil {
			t.Fatalf("%s: %v: %s", path, err, body)
		}
		found = &one
	}
	if found == nil {
		t.Fatalf("%s has no row of %s", path, key)
	}
	text := func(raw json.RawMessage) string {
		var value any
		if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value == nil {
			return "null"
		}
		return fmt.Sprint(value)
	}
	return fmt.Sprintf("status_seq %s, legion_label_seq %s, legion_label_by %s", text(found.StatusSeq), text(found.LegionLabelSeq), text(found.LegionLabelBy))
}

// handoverRollFillLine is the fill's own line that it finished, with its issues, batches and
// duration, from a migrate run's output.
func handoverRollFillLine(output string) string {
	for entry := range strings.SplitSeq(output, "\n") {
		if strings.Contains(entry, "issue handover facts fill finished") {
			return strings.TrimSpace(entry)
		}
	}
	return "no line"
}

func handoverRollFilledCount(output string) int64 {
	const line = "dispatch: filled the handover facts of the issues stored before this release"
	for entry := range strings.SplitSeq(output, "\n") {
		if !strings.Contains(entry, line) {
			continue
		}
		_, after, ok := strings.Cut(entry, "issues=")
		if !ok {
			continue
		}
		count, err := strconv.ParseInt(strings.Fields(after)[0], 10, 64)
		if err == nil {
			return count
		}
	}
	return 0
}

// handoverRollDisagreements names each issue whose facts are not what its whole history gives:
// status_seq the newest issue.* event whose status differs from the one before it (or the
// issue.created), and, while the newest one carries legion, legion_label_seq and legion_label_by
// the newest event that added it.
const handoverRollDisagreements = `
	with history as (
		select issue_key, seq, type, actor ->> 'kind' as kind, payload ->> 'status' as status,
		       issue_payload_carries_legion(payload -> 'labels') as carries,
		       lag(payload ->> 'status') over w as previous_status,
		       lag(issue_payload_carries_legion(payload -> 'labels')) over w as previous_carries,
		       row_number() over (partition by issue_key order by seq desc) as newness
		  from events
		 where issue_key is not null and type in ('issue.created', 'issue.updated', 'issue.closed')
		window w as (partition by issue_key order by seq)
	), expected as (
		select issue_key,
		       max(seq) filter (where type = 'issue.created' or status is distinct from previous_status) as status_seq,
		       bool_or(carries) filter (where newness = 1) as carries_now,
		       max(seq) filter (where carries and (type = 'issue.created' or not coalesce(previous_carries, false))) as label_seq,
		       (array_agg(kind order by seq desc) filter (where carries and (type = 'issue.created' or not coalesce(previous_carries, false))))[1] as label_kind
		  from history group by issue_key
	)
	select coalesce(array_agg(i.key || ': ' || coalesce(f.status_seq::text, 'null') || '/' || coalesce(f.legion_label_seq::text, 'null') || '/' ||
	       coalesce(f.legion_label_by, 'null') || ' want ' || coalesce(e.status_seq::text, 'null') || '/' ||
	       coalesce(case when e.carries_now then e.label_seq end::text, 'null') order by i.key), '{}')
	  from issues i join expected e on e.issue_key = i.key
	  left join issue_handover_facts f on f.issue_key = i.key
	 where f.status_seq is distinct from e.status_seq
	    or f.legion_label_seq is distinct from case when e.carries_now then e.label_seq end
	    or f.legion_label_by is distinct from case when e.carries_now then e.label_kind end`

// handoverRollSeed writes issues issues in 20 projects, each with 10 to 10+spread events, skewed
// toward few; at spread 880, production's density (the store test
// TestTheHandoverFactsFillFitsTheMigrateStepAtProductionVolume). 40% of the events are
// issue.updated with a payload of about 1 KB and 60% comments; a third of the issues carry legion.
// It writes as a replica (no trigger runs) and leaves each issue's row as its newest issue.* event
// left it. Each project gets the owner projects_owner_from_default gives an insert, its default
// assignee, since a replica's insert runs no trigger and every build refuses to start over a
// project with no owner.
func handoverRollSeed(issues, spread int) []string {
	return []string{
		`set session_replication_role = replica`,
		`insert into projects (key, name, default_assignee, owner, next_number)
		 select 'SC' || p, 'Scale ' || p, 'alice', 'alice', 100000 from generate_series(1, 20) p`,
		fmt.Sprintf(`create temporary table scale_issues as
		 select n, 'SC' || (n %% 20 + 1) || '-' || n as key, 'SC' || (n %% 20 + 1) as project,
		        10 + floor(%d * power(((n::bigint * 7919) %% 1000) / 1000.0, 3))::int as events
		   from generate_series(1, %d) n`, spread, issues),
		`insert into issues (key, project_key, number, title, status, labels, created_by, rank, last_seq)
		 select key, project, n, 'Scale issue ' || n, 'triage', '{}', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), events
		   from scale_issues`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
		 select i.key, s,
		        case when s = 1 then 'issue.created' when s % 10 < 4 then 'issue.updated' else 'comment.created' end,
		        case when s % 2 = 0 then '{"kind":"user","id":"alice"}'::jsonb else '{"kind":"session","id":"s-1"}'::jsonb end,
		        case when s = 1 or s % 10 < 4 then jsonb_build_object(
		               'key', i.key, 'title', 'Scale issue ' || i.n,
		               'status', case when s = 1 then 'triage' else (array['triage', 'backlog', 'todo', 'in_progress', 'done'])[1 + ((i.n + s / 4) % 5)] end,
		               'labels', case when i.n % 3 = 0 and s >= 2 + i.n % 7 then '["legion"]'::jsonb else '[]'::jsonb end,
		               'changed', '["status"]'::jsonb,
		               'description', repeat('x', 700))
		             else jsonb_build_object('id', md5(i.key || s), 'body', repeat('y', 300)) end,
		        false, timestamptz '2026-01-01' + make_interval(secs => i.n * 1000 + s), now()
		   from scale_issues i cross join lateral generate_series(1, i.events) s`,
		`update issues i set status = e.payload ->> 'status', labels = array(select jsonb_array_elements_text(e.payload -> 'labels'))
		   from (select distinct on (issue_key) issue_key, payload from events
		          where type in ('issue.created', 'issue.updated', 'issue.closed') order by issue_key, seq desc) e
		  where e.issue_key = i.key`,
		`reset session_replication_role`,
		`analyze issues`,
		`analyze events`,
	}
}

// handoverRoll is one phase's load on the previous build: a writer of the issues in the batch the
// fill holds (each issue after the fill's cursor, its title, a label or its status), a read of
// one issue and of a listing, and a sampler of the locks the previous build's connections wait
// on.
type handoverRoll struct {
	old     *dispatchProcess
	reads   []*laneReadStream
	stop    chan struct{}
	done    sync.WaitGroup
	avoided atomic.Pointer[[]string]

	writes, failed, slow atomic.Int64
	longestWrite         atomic.Int64
	firstFailure         atomic.Pointer[string]
	records              []handoverRollWrite

	samples, sawOld, blockedSamples atomic.Int64
	mu                              sync.Mutex
	longestWait, longestBlocked     time.Duration
	blocker                         string
	waits                           []handoverRollWait
}

// handoverRollWait is one sample of a connection of the previous build waiting for a lock: when it
// was read, how long the connection had waited, from pg_locks.waitstart, whether the lock is on
// events, an append's wait, and whether the connection is in an issue write's transaction
// (handoverRollOldPatchApp), not one of the previous build's own loops, such as its index builds.
type handoverRollWait struct {
	at              time.Time
	wait            time.Duration
	onEvents, write bool
}

// handoverRollOnEvents keeps a wait for a lock on events; handoverRollOnAnIssue an issue write's
// wait for another lock, an issue's row.
func handoverRollOnEvents(w handoverRollWait) bool  { return w.onEvents }
func handoverRollOnAnIssue(w handoverRollWait) bool { return w.write && !w.onEvents }

// waitsDuring counts the samples from from to to in which a connection of the previous build
// waited for a lock that keep keeps, and the longest such wait.
func (r *handoverRoll) waitsDuring(from, to time.Time, keep func(handoverRollWait) bool) (samples int, longest time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range r.waits {
		if !keep(w) || w.at.Before(from) || w.at.After(to) {
			continue
		}
		samples++
		longest = max(longest, w.wait)
	}
	return samples, longest
}

func startHandoverRoll(t *testing.T, ctx context.Context, old *dispatchProcess, dsn, avoid string) *handoverRoll {
	t.Helper()
	roll := &handoverRoll{old: old, stop: make(chan struct{})}
	roll.avoided.Store(&[]string{avoid})
	roll.done.Add(handoverRollWriters + 1)
	for writer := range handoverRollWriters {
		go roll.write(ctx, handoverRollConn(t, ctx, dsn), writer)
	}
	go roll.sample(ctx, handoverRollConn(t, ctx, dsn))
	roll.reads = []*laneReadStream{
		startLaneReadStream(t, old, "/api/v1/issues/SC1-20", 50*time.Millisecond),
		startLaneReadStream(t, old, "/api/v1/issues?project=SC2", 100*time.Millisecond),
	}
	for _, read := range roll.reads {
		read.waitForAnswer(t)
	}
	testwait.Eventually(t, "the previous build's first write of the phase", func() bool { return roll.writes.Load() > 0 })
	t.Cleanup(func() { roll.halt() })
	return roll
}

func (r *handoverRoll) avoid(key string) {
	keys := append(append([]string{}, *r.avoided.Load()...), key)
	r.avoided.Store(&keys)
}

func (r *handoverRoll) halt() {
	select {
	case <-r.stop:
	default:
		close(r.stop)
	}
	r.done.Wait()
}

func (r *handoverRoll) stopped() bool {
	select {
	case <-r.stop:
		return true
	default:
		return false
	}
}

// handoverRollWrite is one write of the previous build: when it was sent and answered, and whether
// it failed.
type handoverRollWrite struct {
	begin, end time.Time
	failed     bool
}

// during counts the writes in flight at any time from from to to, how many failed, and the
// longest: a write sent before from and still waiting counts, as each writer stuck behind the
// migration is.
func (r *handoverRoll) during(from, to time.Time) (writes, failed int, longest time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range r.records {
		if w.end.Before(from) || w.begin.After(to) {
			continue
		}
		writes++
		if w.failed {
			failed++
		}
		longest = max(longest, w.end.Sub(w.begin))
	}
	return writes, failed, longest
}

func (r *handoverRoll) write(ctx context.Context, conn *pgx.Conn, writer int) {
	defer r.done.Done()
	for n := 0; !r.stopped(); n++ {
		key, status, err := r.target(ctx, conn)
		if err != nil {
			r.fail(fmt.Sprintf("choose an issue to write: %v", err))
			return
		}
		body := fmt.Sprintf(`{"title":"Scale issue rolled %d-%d"}`, writer, n)
		switch {
		case n%3 == 1:
			body = fmt.Sprintf(`{"labels_add":["roll%d"]}`, n%7)
		case n%3 == 2 && status == "triage":
			body = `{"status":"backlog"}`
		case n%3 == 2 && status == "backlog":
			body = `{"status":"triage"}`
		}
		begin := time.Now()
		answer, err := r.old.trySend(http.MethodPatch, "/api/v1/issues/"+key, body, asUser(dispatchTestLogin))
		elapsed := time.Since(begin)
		r.writes.Add(1)
		if ns := elapsed.Nanoseconds(); ns > r.longestWrite.Load() {
			r.longestWrite.Store(ns)
		}
		if elapsed > 100*time.Millisecond {
			r.slow.Add(1)
		}
		switch {
		case err != nil:
			r.fail(fmt.Sprintf("PATCH %s %s: %v", key, body, err))
		case answer.status != http.StatusOK:
			r.fail(fmt.Sprintf("PATCH %s %s: status %d: %s", key, body, answer.status, answer.body))
		}
		r.mu.Lock()
		r.records = append(r.records, handoverRollWrite{begin: begin, end: begin.Add(elapsed), failed: err != nil || answer.status != http.StatusOK})
		r.mu.Unlock()
	}
}

func (r *handoverRoll) fail(failure string) {
	r.failed.Add(1)
	r.firstFailure.CompareAndSwap(nil, &failure)
}

// target picks one of the issues the fill locks next: the handoverRollBatch after its cursor, or any seeded
// issue before the migration and after the fill.
func (r *handoverRoll) target(ctx context.Context, conn *pgx.Conn) (string, string, error) {
	var cursor string
	if err := conn.QueryRow(ctx, `select case when to_regclass('public.issue_handover_facts_fill') is null then '' else
		coalesce((select coalesce(issue_key, '') from issue_handover_facts_fill), '') end`).Scan(&cursor); err != nil {
		// The table goes between the check and the read only when the fill ends.
		cursor = ""
	}
	rows, err := conn.Query(ctx, `select key, status from issues where key like 'SC%' and key > $1 and key <> all($2) order by key limit $3`,
		cursor, *r.avoided.Load(), handoverRollBatch)
	if err != nil {
		return "", "", err
	}
	type candidate struct{ Key, Status string }
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return "", "", err
	}
	if len(candidates) == 0 {
		return "SC1-20", "", nil
	}
	chosen := candidates[rand.IntN(len(candidates))]
	return chosen.Key, chosen.Status, nil
}

const handoverRollLocks = `
	select extract(epoch from clock_timestamp() - coalesce((select min(l.waitstart) from pg_locks l where l.pid = a.pid and not l.granted), a.query_start))::float8,
	       coalesce((select string_agg(coalesce(nullif(m.application_name, ''), m.backend_type) || ': ' ||
	                        left(regexp_replace(m.query, '\s+', ' ', 'g'), 160), '; ')
	                   from pg_stat_activity m where m.pid = any(pg_blocking_pids(a.pid)) and m.application_name not in ($1, $2)), ''),
	       exists (select from pg_locks l where l.pid = a.pid and not l.granted and l.locktype = 'relation' and l.relation = 'events'::regclass),
	       a.application_name = $2
	  from pg_stat_activity a
	 where a.datname = current_database() and a.application_name in ($1, $2) and a.wait_event_type = 'Lock'`

func (r *handoverRoll) sample(ctx context.Context, conn *pgx.Conn) {
	defer r.done.Done()
	for !r.stopped() {
		r.samples.Add(1)
		var present int
		if err := conn.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and application_name in ($1, $2)`,
			handoverRollOldApp, handoverRollOldPatchApp).Scan(&present); err == nil && present > 0 {
			r.sawOld.Add(1)
		}
		rows, err := conn.Query(ctx, handoverRollLocks, handoverRollOldApp, handoverRollOldPatchApp)
		if err == nil {
			blocked := false
			for rows.Next() {
				var seconds float64
				var blocker string
				var onEvents, write bool
				if rows.Scan(&seconds, &blocker, &onEvents, &write) != nil {
					continue
				}
				wait := time.Duration(seconds * float64(time.Second))
				r.mu.Lock()
				r.longestWait = max(r.longestWait, wait)
				r.waits = append(r.waits, handoverRollWait{at: time.Now(), wait: wait, onEvents: onEvents, write: write})
				if blocker != "" && wait >= r.longestBlocked {
					r.longestBlocked, r.blocker = wait, blocker
				}
				r.mu.Unlock()
				blocked = blocked || blocker != ""
			}
			rows.Close()
			if blocked {
				r.blockedSamples.Add(1)
			}
		} else if !errors.Is(err, context.Canceled) {
			r.mu.Lock()
			r.blocker = "the sampler's read failed: " + err.Error()
			r.mu.Unlock()
		}
		select {
		case <-r.stop:
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (r *handoverRoll) finish(t *testing.T, phase string) {
	t.Helper()
	r.halt()
	for _, read := range r.reads {
		read.finish(t, handoverRollWriteBound)
	}
	longest := time.Duration(r.longestWrite.Load())
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Logf("%s: the previous build answered %d writes (%d over 100ms, longest %s, %d failed); its connections waited on a lock at most %s; in %d of %d lock samples one waited on a connection of another process, longest %s (%s)",
		phase, r.writes.Load(), r.slow.Load(), longest.Round(time.Millisecond), r.failed.Load(), r.longestWait.Round(time.Millisecond),
		r.blockedSamples.Load(), r.samples.Load(), r.longestBlocked.Round(time.Millisecond), r.blocker)
	if r.writes.Load() == 0 || r.failed.Load() != 0 {
		failure := ""
		if first := r.firstFailure.Load(); first != nil {
			failure = *first
		}
		t.Errorf("%s: the previous build answered %d writes, %d of them failed; want each answered; the first failure: %s", phase, r.writes.Load(), r.failed.Load(), failure)
	}
	if longest > handoverRollWriteBound {
		t.Errorf("%s: a write of the previous build took %s; want none past %s", phase, longest, handoverRollWriteBound)
	}
	if r.sawOld.Load() == 0 {
		t.Errorf("%s: the lock sampler saw no connection named %s in %d samples; it cannot see the previous build's waits", phase, handoverRollOldApp, r.samples.Load())
	}
}

// requireWaitedOnTheRun fails where no write or read of the previous build ever waited on another
// process's lock: then the writer never met a batch the fill held, and its waits show nothing.
func (r *handoverRoll) requireWaitedOnTheRun(t *testing.T, others ...*handoverRoll) {
	t.Helper()
	blocked := r.blockedSamples.Load()
	for _, other := range others {
		blocked += other.blockedSamples.Load()
	}
	if blocked == 0 {
		t.Errorf("no connection of the previous build waited on the migrate run's locks in any sample; the writes met no batch the fill held, so their waits show nothing")
	}
}
