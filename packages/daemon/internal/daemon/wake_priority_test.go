package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func TestWakePriorityUsesTheAdmissionRuleAndAppliedSequence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		issue    record.Issue
		class    wakepace.Class
		priority string
	}{
		{"own P0", record.Issue{Priority: record.P0}, wakepace.P0, "P0"},
		{"inherited P0", record.Issue{Priority: record.P2, Resolved: record.Resolved{Known: true, Priority: record.P0, From: "LEGION-9"}}, wakepace.P0, "P0"},
		{"resolved below overrides own", record.Issue{Priority: record.P0, Resolved: record.Resolved{Known: true, Priority: record.P1}}, wakepace.Below, "P1"},
		{"resolved none overrides own", record.Issue{Priority: record.P0, Resolved: record.Resolved{Known: true}}, wakepace.Below, ""},
		{"none", record.Issue{}, wakepace.Below, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.issue.LastDispatchSeq = 42
			got := wakePriorityOf(tc.issue)
			if got.class != tc.class || got.priority.ResolvedPriority != tc.priority || got.priority.Seq != 42 {
				t.Fatalf("scheduler observation = %+v, want %s %s at 42", got, tc.class, tc.priority)
			}
		})
	}
}

func storedCatchUpLet(t *testing.T, pool *store.Pool, id int64) wakepace.Let {
	t.Helper()
	var metadata []byte
	if err := pool.QueryRow(context.Background(), `select payload->'paced_let' from outbox where id = $1`, id).Scan(&metadata); err != nil {
		t.Fatalf("read catch-up %d's immutable turn: %v", id, err)
	}
	var let wakepace.Let
	if err := json.Unmarshal(metadata, &let); err != nil {
		t.Fatalf("decode catch-up %d's immutable turn: %v", id, err)
	}
	return let
}

func TestCommittedPriorityChangesReachMachinesAndIndependentCatchUps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	base := record.NewStore()
	noticeTree(t, pool, base, false)
	clock := &waveClock{now: wakeOrigin}
	pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, 1, nil), clock)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Clock = clock
	sup.deps.WakePace = supervise.WakePace{Pacer: pacing.pacer, Interval: testWakeInterval, Rate: testWakeRate, Burst: 1}
	w := &workflowRuntime{catchUps: pacing}
	w.outboxWake.Store(&outbox{supervisor: sup})
	records := projectRecords{Store: base, project: "LEGION", catchUps: pacing, priorityChanged: w.priorityChanged}
	pacing.pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	id := pacedCatchUp(t, pool, base, "LEGION-1", 1, clock.Now(), record.CatchUpHeldAt)
	if err := pacing.join(ctx, id, "LEGION-1"); err != nil {
		t.Fatal(err)
	}
	token := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
	m, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	pacing.mu.Lock()
	place := pacing.places[id].place
	pacing.mu.Unlock()
	changed := recordOf(t, pool, base, "LEGION-1")
	changed.Priority, changed.Resolved, changed.LastDispatchSeq = record.P2, record.Resolved{Known: true, Priority: record.P0, From: "LEGION-9"}, 42
	abort := errors.New("roll back this priority observation")
	err = store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, changed); err != nil {
			return err
		}
		if class, _ := m.WakePriority(); class != wakepace.Below || place.Class() != wakepace.Below {
			t.Error("an uncommitted observation changed the scheduler")
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("rolled-back observation = %v, want %v", err, abort)
	}
	if class, _ := m.WakePriority(); class != wakepace.Below || place.Class() != wakepace.Below {
		t.Fatal("a rolled-back observation reached a waiting wake")
	}
	putOutboxIssue(t, pool, records, changed)
	if class, priority := m.WakePriority(); class != wakepace.P0 || priority.Seq != 42 || priority.ResolvedPriority != "P0" {
		t.Fatalf("the committed observation did not reach the machine: %s %+v", class, priority)
	}
	if place.Class() != wakepace.P0 || place.Queue() != wakepace.Second {
		t.Fatal("the independent waiting catch-up did not move to P0's same queue")
	}
	// No machine owns this catch-up's place; its own notification must update it.
	changed.Resolved.Priority, changed.LastDispatchSeq = record.P1, 43
	putOutboxIssue(t, pool, records, changed)
	if place.Class() != wakepace.Below || place.Queue() != wakepace.Second {
		t.Fatal("the catch-up did not move below P0 at the next committed observation")
	}
}

// An issue written outside a commit scope has no commit for a hook to wait on, so the write tells
// its priority at once, as it asks at once for its read of the live records (liveOnCommit).
//
// The negative control is the hook registered with no check of the scope: store.OnCommit panics
// on the unscoped write, and nothing is told.
func TestAnIssueWrittenOutsideACommitScopeTellsItsPriority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	base := record.NewStore()
	noticeTree(t, pool, base, false)
	issue := recordOf(t, pool, base, "LEGION-1")
	issue.Resolved, issue.LastDispatchSeq = record.Resolved{Known: true, Priority: record.P0}, 9
	var told []record.Issue
	records := projectRecords{Store: base, project: "LEGION", priorityChanged: func(changed record.Issue) { told = append(told, changed) }}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := records.PutIssue(ctx, tx, issue); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || told[0].Key != issue.Key || wakePriorityOf(told[0]) != wakePriorityOf(issue) {
		t.Fatalf("the unscoped write told %+v, want %s's P0 observation at sequence 9, once", told, issue.Key)
	}
}

func TestCatchUpsJoinAndRestoreWithTheIssuesResolvedPriority(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		name := "normal join"
		if restore {
			name = "restored row"
		}
		t.Run(name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			base := record.NewStore()
			noticeTree(t, pool, base, false)
			issue := recordOf(t, pool, base, "LEGION-1")
			issue.Resolved, issue.LastDispatchSeq = record.Resolved{Known: true, Priority: record.P0, From: "LEGION-9"}, 7
			putOutboxIssue(t, pool, base, issue)
			clock := &waveClock{now: wakeOrigin}
			pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, 1, nil), clock)
			pacing.pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
			olderBelow := pacing.pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
			id := pacedCatchUp(t, pool, base, issue.Key, 1, clock.Now(), record.CatchUpHeldAt)
			var err error
			if restore {
				err = pacing.restore(t.Context(), base, "LEGION")
			} else {
				err = pacing.join(t.Context(), id, issue.Key)
			}
			if err != nil {
				t.Fatal(err)
			}
			pacing.mu.Lock()
			entry := pacing.places[id]
			pacing.mu.Unlock()
			if entry == nil || entry.issue != issue.Key || entry.place.Class() != wakepace.P0 || !entry.place.Before(olderBelow) {
				t.Fatalf("catch-up entry = %+v; want the issue's P0 place before the below backlog", entry)
			}
			letOutCatchUps(t, clock, 1)
			let := storedCatchUpLet(t, pool, id)
			if let.Class != wakepace.P0 || let.PrioritySeq != 7 || let.ResolvedPriority != "P0" || let.P0Waiting != 1 || let.BelowWaiting != 1 {
				t.Fatalf("stored turn = %+v; want the inherited-P0 observation and both waiting counts", let)
			}
			issue.Resolved.Priority, issue.LastDispatchSeq = record.P3, 8
			pacing.priorityChanged(issue.Key, wakePriorityOf(issue))
			if after := storedCatchUpLet(t, pool, id); after != let {
				t.Fatalf("a later priority changed the persisted turn: before %+v, after %+v", let, after)
			}
		})
	}
}

func TestAPriorityNotificationReachesACatchUpWhoseJoinIsInFlight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	base := record.NewStore()
	noticeTree(t, pool, base, false)
	clock := &waveClock{now: wakeOrigin}
	pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, 1, nil), clock)
	pacing.pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	id := pacedCatchUp(t, pool, base, "LEGION-1", 1, clock.Now(), record.CatchUpHeldAt)
	lock, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(ctx, `lock table outbox in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	joined := make(chan error, 1)
	go func() { joined <- pacing.join(context.Background(), id, "LEGION-1") }()
	awaitOneLockWaiter(t, pool, "the catch-up join's row read to wait on the test's lock")
	issue := recordOf(t, pool, base, "LEGION-1")
	issue.Resolved, issue.LastDispatchSeq = record.Resolved{Known: true, Priority: record.P0}, 12
	w := &workflowRuntime{catchUps: pacing}
	records := projectRecords{Store: base, project: "LEGION", catchUps: pacing, priorityChanged: w.priorityChanged}
	putOutboxIssue(t, pool, records, issue)
	pacing.mu.Lock()
	entry := pacing.places[id]
	latest := pacing.priorities["LEGION-1"]
	observed := entry != nil && entry.place == nil && latest.class == wakepace.P0 && latest.priority.Seq == 12
	pacing.mu.Unlock()
	if !observed {
		t.Fatal("the committed priority did not reach the catch-ups while the join was in flight")
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the catch-up join to finish after its read is released", joined); err != nil {
		t.Fatal(err)
	}
	pacing.mu.Lock()
	place := pacing.places[id].place
	pacing.mu.Unlock()
	if place.Class() != wakepace.P0 {
		t.Fatal("the completed join overwrote the committed priority notification")
	}
	letOutCatchUps(t, clock, 1)
	if let := storedCatchUpLet(t, pool, id); let.PrioritySeq != 12 || let.Class != wakepace.P0 {
		t.Fatalf("the in-flight join let out with the wrong observation: %+v", let)
	}
}

// A catch-up's join can read a newer observation of its issue than the registry holds, and the
// hook of an older commit that runs after the join leaves the place where the join put it, as a
// machine's wake refuses an older observation (supervise.Machine.SetWakePriority); the hook of a
// newer commit still moves it.
//
// The negative control is the place moved on the registry's check alone: the older hook passes
// it, since the registry held an older observation still, and puts the place back below P0.
func TestAnOlderPriorityNotificationLeavesACatchUpWhoseJoinReadANewerOne(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	base := record.NewStore()
	noticeTree(t, pool, base, false)
	clock := &waveClock{now: wakeOrigin}
	pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, 1, nil), clock)
	pacing.pacer.Join(wakepace.Below, wakepace.Second, wakepace.Priority{})
	pacing.priorityChanged("LEGION-1", issueWakePriority{class: wakepace.Below, priority: wakepace.Priority{ResolvedPriority: "P2", Seq: 5}})
	// The commit of sequence 12 has landed, and its hook has not yet run when the join reads it.
	issue := recordOf(t, pool, base, "LEGION-1")
	issue.Resolved, issue.LastDispatchSeq = record.Resolved{Known: true, Priority: record.P0}, 12
	putOutboxIssue(t, pool, base, issue)
	id := pacedCatchUp(t, pool, base, issue.Key, 1, clock.Now(), record.CatchUpHeldAt)
	if err := pacing.join(t.Context(), id, issue.Key); err != nil {
		t.Fatal(err)
	}
	pacing.mu.Lock()
	place := pacing.places[id].place
	pacing.mu.Unlock()
	if place.Class() != wakepace.P0 {
		t.Fatal("the join did not take the P0 place of the observation it read")
	}
	pacing.priorityChanged(issue.Key, issueWakePriority{class: wakepace.Below, priority: wakepace.Priority{ResolvedPriority: "P1", Seq: 8}})
	if place.Class() != wakepace.P0 {
		t.Fatal("the hook of an older commit moved the catch-up below the P0 its join read")
	}
	pacing.priorityChanged(issue.Key, issueWakePriority{class: wakepace.Below, priority: wakepace.Priority{ResolvedPriority: "P1", Seq: 13}})
	if place.Class() != wakepace.Below {
		t.Fatal("the hook of a newer commit did not move the catch-up below P0")
	}
}

func TestANewMachinesInitialPriorityCannotOverwriteACommittedNotification(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	reading, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	sup.readPriority = func(context.Context, string) (issueWakePriority, error) {
		close(reading)
		<-release
		return issueWakePriority{class: wakepace.Below, priority: wakepace.Priority{ResolvedPriority: "P2", Seq: 1}}, nil
	}
	token := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
	type answer struct {
		machine *supervise.Machine
		err     error
	}
	created := make(chan answer, 1)
	go func() {
		m, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
			Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
		created <- answer{m, err}
	}()
	testwait.Receive(t, "the new machine to begin reading its issue priority", reading)
	sup.priorityChanged("LEGION-1", issueWakePriority{class: wakepace.P0, priority: wakepace.Priority{ResolvedPriority: "P0", Seq: 2}})
	unblock()
	got := testwait.Receive(t, "the claim's machine to be created", created)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if class, priority := got.machine.WakePriority(); class != wakepace.P0 || priority.Seq != 2 {
		t.Fatalf("the new machine lost the committed notification: %s %+v", class, priority)
	}
}

// Create reads the issue's priority before the admission commits the claim row, so a read that
// fails stores no claim that no machine supervises, and the caller's retry admits it afresh.
//
// The negative control is the read after the admission: Create then answers the failure with the
// claim already stored.
func TestAClaimWhosePriorityReadFailsIsNotStored(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	failed := errors.New("the priority read failed")
	sup.readPriority = func(context.Context, string) (issueWakePriority, error) { return issueWakePriority{}, failed }
	token := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
	_, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if !errors.Is(err, failed) {
		t.Fatalf("Create = %v, want the failed read %v", err, failed)
	}
	if _, stored, err := sup.deps.Store.ReadClaim(context.Background(), token); err != nil || stored {
		t.Fatalf("after the failed read the claim is stored: %t (%v), with no machine for it", stored, err)
	}
}

func TestALegacyCatchUpDoesNotInventTurnMetadata(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	logs := &syncBuffer{}
	runner := &outbox{project: "legion", supervisor: sup, log: slog.New(slog.NewJSONHandler(logs, nil)), now: func() time.Time { return wakeOrigin }}
	runner.wakeRan(record.OutboxRow{Issue: "LEGION-1"}, record.Notice{PacedAt: wakeOrigin, PacedFrom: wakeOrigin.Add(-time.Minute), PacedTurns: 3})
	lines := wakeLines(t, logs.String())
	if len(lines) != 1 {
		t.Fatalf("legacy wake lines = %v, want one", lines)
	}
	if lines[0]["letOutAt"] != wakeOrigin.UTC().Format(time.RFC3339Nano) || lines[0]["turnsWaited"] != float64(3) || lines[0]["legacyPacing"] != true ||
		lines[0]["paced"] != true || lines[0]["waitedFor"] != float64(time.Minute) {
		t.Fatalf("the legacy row lost its original let-out record: %v", lines[0])
	}
	for _, field := range []string{"queue", "class", "prioritySeq", "p0Run", "p0Waiting", "belowWaiting", "joinedAt"} {
		if _, present := lines[0][field]; present {
			t.Fatalf("the legacy row invented %s: %v", field, lines[0])
		}
	}
}

// A catch-up the previous release's pacing let out at its join and then re-held is stored with
// neither paced_turns nor paced_let: its JSON leaves the count of zero turns out
// (record.Notice.PacedTurns), and its paced_at, the real let-out moment, stands a minute after its
// paced_from. Decoded as the outbox decodes its row, its line says it waited nothing and names
// zero turns, as that release's line did: an absent count and a zero count are one record.
//
// The negative control is catchUpWaited answering PacedAt minus PacedFrom for a count the payload
// omits: the line then says waited=true and names that minute as waitedFor.
func TestALegacyCatchUpThatRecordsNoTurnCountWaitedNothing(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	logs := &syncBuffer{}
	runner := &outbox{project: "legion", supervisor: sup, log: slog.New(slog.NewJSONHandler(logs, nil)), now: func() time.Time { return wakeOrigin }}
	const stored = `{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":2,"gates":[],"issues":[]},` +
		`"paced_at":"2026-11-05T09:00:00Z","paced_from":"2026-11-05T08:59:00Z"}`
	row := record.OutboxRow{Kind: record.OutboxKindNotice, Issue: "LEGION-1", Payload: json.RawMessage(stored)}
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	runner.wakeRan(row, decoded.(record.Notice))
	lines := wakeLines(t, logs.String())
	if len(lines) != 1 {
		t.Fatalf("legacy wake lines = %v, want one", lines)
	}
	got := lines[0]
	if _, named := got["waitedFor"]; named || got["waited"] != false || got["turnsWaited"] != float64(0) || got["legacyPacing"] != true {
		t.Fatalf("the line of a re-held zero-turn release with no count = %v, want waited=false, no waitedFor, turnsWaited 0 and legacyPacing", got)
	}
}

func TestRestoredOldHeldCatchUpKeepsActualReleaseTimeWithoutPacedLet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, dropLet := range []bool{false, true} {
		name := "normal immediate release"
		if dropLet {
			name = "faulted without paced_let"
		}
		t.Run(name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			// The old daemon wrote this row held before the upgrade; the new daemon
			// boots later and releases it at once on its fresh burst (zero turns).
			beforeUpgrade := wakeOrigin.Add(-10 * time.Minute)
			newBoot := wakeOrigin
			id := pacedCatchUp(t, pool, records, "LEGION-1", 1, beforeUpgrade, record.CatchUpHeldAt)
			clock := &waveClock{now: newBoot}
			pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, 1, nil), clock)
			if err := pacing.restore(ctx, records, "LEGION"); err != nil {
				t.Fatal(err)
			}
			rows := noticeRows(t, pool)
			if len(rows) != 1 || rows[0].id != id || !rows[0].pacedAt.Equal(newBoot) || !rows[0].nextAt.Equal(newBoot) {
				t.Fatalf("restored immediate release = %+v, want actual release time %s, not pre-upgrade %s", rows, newBoot, beforeUpgrade)
			}
			if dropLet {
				// Even if paced_let is lost, paced_at still records the actual release time
				// at or after the new boot, so a production checker rejects any legacy label.
				if _, err := pool.Exec(ctx, `update outbox set payload = payload - 'paced_let' where id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			logs := &syncBuffer{}
			runner := &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				notices: &holderPublisher{}, supervisor: sup, project: "legion", now: clock.Now}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			lines := wakeLines(t, logs.String())
			if len(lines) != 1 {
				t.Fatalf("wake lines = %v, want one", lines)
			}
			got := lines[0]
			if got["letOutAt"] != newBoot.UTC().Format(time.RFC3339Nano) {
				t.Fatalf("letOutAt = %v, want actual release time %s >= new boot", got["letOutAt"], newBoot)
			}
			// A zero-turn release waited nothing, whether or not its row kept paced_let: the
			// wait is read from the turn count the release stored, not from paced_at less the
			// pre-upgrade paced_from.
			if got["waited"] != false || got["turnsWaited"] != float64(0) {
				t.Fatalf("restored immediate release line = %v, want zero wait and zero turns", got)
			}
			if dropLet {
				if got["legacyPacing"] != true {
					t.Fatalf("faulted row without paced_let = %v, want legacyPacing=true with post-boot letOutAt so the production check rejects it", got)
				}
				if _, present := got["joinedAt"]; present {
					t.Fatalf("faulted row without paced_let named a join it no longer records: %v", got)
				}
				return
			}
			if got["class"] != "below" || got["joinedAt"] != newBoot.UTC().Format(time.RFC3339Nano) {
				t.Fatalf("restored immediate release line = %v, want its full metadata and its join at the new boot", got)
			}
			if _, present := got["legacyPacing"]; present {
				t.Fatalf("new release marked legacyPacing: %v", got)
			}
		})
	}
}

// A release that waited no turn waited nothing, also when its row lost its paced_let and its first
// publish went unconfirmed, so that a re-held copy publishes it (noticeAnswered, reholdNotice): the
// copy's JSON leaves the count of zero turns out (record.Notice.PacedTurns), as the previous
// release's copy did, an absent count reads as zero turns, and the copy's line says it waited
// nothing, not the time since the pre-upgrade hold its paced_from records. The row is one the
// previous daemon held before the upgrade and this daemon released at once.
//
// The negative control is catchUpWaited answering PacedAt minus PacedFrom whatever the count: the
// copy then reports the ten-minute pre-upgrade hold as its wait.
func TestAZeroTurnReleaseThatLostItsPacedLetWaitsNothingThroughAReHeldCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	beforeUpgrade, newBoot := wakeOrigin.Add(-10*time.Minute), wakeOrigin
	id := pacedCatchUp(t, pool, records, "LEGION-1", 1, beforeUpgrade, record.CatchUpHeldAt)
	clock := &waveClock{now: newBoot}
	pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, 1, nil), clock)
	if err := pacing.restore(ctx, records, "LEGION"); err != nil {
		t.Fatal(err)
	}
	if let := storedCatchUpLet(t, pool, id); let.Turns != 0 || !let.At.Equal(newBoot) {
		t.Fatalf("the restored hold's turn = %+v, want it let out at the new boot after no turn", let)
	}
	if _, err := pool.Exec(ctx, `update outbox set payload = payload - 'paced_let' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	// The architect's session is registered and takes no receipt, so the first publish is re-held.
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_live")}
	runner := &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: publisher, supervisor: sup, project: "legion", now: clock.Now}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the released catch-up: %v", err)
	}
	if lines := wakeLines(t, logs.String()); len(lines) != 0 {
		t.Fatalf("the publish nobody confirmed wrote %d wake lines, want none: %s", len(lines), logs.String())
	}
	copied := noticeRows(t, pool)
	if len(copied) != 1 || copied[0].id == id || !copied[0].pacedAt.Equal(newBoot) {
		t.Fatalf("the rows after the unconfirmed publish are %+v, want one copy of row %d released at %s", copied, id, newBoot)
	}

	publisher.err = nil
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the copy: %v", err)
	}

	lines := wakeLines(t, logs.String())
	if len(lines) != 1 {
		t.Fatalf("wake lines over the two publishes = %v, want the one the copy wrote", lines)
	}
	got := lines[0]
	if got["waited"] != false || got["turnsWaited"] != float64(0) || got["legacyPacing"] != true ||
		got["letOutAt"] != newBoot.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("the copy's line = %v, want no wait, zero turns, legacyPacing and the release at the new boot", got)
	}
}

// Whether a catch-up's line says the pacing held it is the row's own record, never the pace the
// daemon runs at when it publishes: a hold a daemon pacing nothing released joined no place, so its
// line says paced=false and names no turn and no join, though the publishing daemon paces; a hold
// the pacer released names its turn and its join, though the publishing daemon paces nothing.
//
// The negative control is the line reading the current pace, or naming every catch-up paced.
func TestACatchUpLineIsPacedByItsOwnReleaseNotByThePaceAtPublication(t *testing.T) {
	t.Parallel()
	for _, pacedRelease := range []bool{false, true} {
		name := "released with the pacing off, published while it paces"
		if pacedRelease {
			name = "released paced, published with the pacing off"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			clock := &waveClock{now: wakeOrigin}
			id := pacedCatchUp(t, pool, records, "LEGION-1", 1, clock.Now(), record.CatchUpHeldAt)
			var pacing *catchUpPacing
			if pacedRelease {
				pacing = testCatchUpPacing(t, pool, wakepace.New(testWakeRate, 1, nil), clock)
			} else {
				pacing = &catchUpPacing{ctx: t.Context(), pool: pool, now: clock.Now, log: quietLogger()}
				sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
			}
			if err := pacing.restore(ctx, records, "LEGION"); err != nil {
				t.Fatal(err)
			}
			if rows := noticeRows(t, pool); len(rows) != 1 || rows[0].id != id || !rows[0].nextAt.Equal(wakeOrigin) {
				t.Fatalf("the released hold = %+v, want row %d due at its release", rows, id)
			}
			logs := &syncBuffer{}
			runner := &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				notices: &holderPublisher{}, supervisor: sup, project: "legion", now: clock.Now}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}

			lines := wakeLines(t, logs.String())
			if len(lines) != 1 {
				t.Fatalf("wake lines = %v, want one", lines)
			}
			got := lines[0]
			if got["paced"] != pacedRelease || got["waited"] != false {
				t.Fatalf("the line = %v, want paced %t and no wait", got, pacedRelease)
			}
			if _, present := got["legacyPacing"]; present {
				t.Fatalf("a release of this daemon marked legacyPacing: %v", got)
			}
			for _, field := range []string{"queue", "turnsWaited", "class", "letOutAt", "prioritySeq", "joinedAt"} {
				if _, present := got[field]; present != pacedRelease {
					t.Fatalf("the line names %s %t, want %t: %v", field, present, pacedRelease, got)
				}
			}
			if pacedRelease && got["joinedAt"] != wakeOrigin.UTC().Format(time.RFC3339Nano) {
				t.Fatalf("the paced release's joinedAt = %v, want its place's join at %s", got["joinedAt"], wakeOrigin)
			}
		})
	}
}
