package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A lost lease must not let an older compute overwrite a successor's publication. One of the
// older round's marks is left for it to delete, so the test also checks that a partial deletion
// rolls back, and a mark added after the successor's publication is never consumed by that round.
func TestCheckStatesLostLeaseCannotPublishStaleCompute(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	a, b := rig.settler, rig.newSettler(t, "check states successor")
	a.schedule.rounds = 1
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)

	pass := eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	rig.owe(t, rig.issue)
	read := marksHeld(t, rig.database, rig.issue)
	if len(read) < 2 {
		t.Fatalf("the first round needs at least two marks, got %v", markIDs(read))
	}
	hold := newHoldOnce(t)
	a.hooks.afterCompute = hold.hook
	ctx := store.WithTransactionTracking(t.Context())
	done := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := a.settle(ctx, rig.issue)
		done <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "the first settler after its compute")
	if ran, _, _ := b.settle(ctx, rig.issue); ran {
		t.Fatal("the successor acquired the lease before its session died")
	}

	// Find only this issue's session-level lease, then terminate that backend while A's
	// process and its compute remain alive. Wait for PostgreSQL to release the lock.
	var pid int32
	err := rig.database.Pool.QueryRow(ctx, `
		select pid from pg_locks
		where locktype = 'advisory' and granted and objsubid = 2
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = $1::oid and objid = hashtext($2)::oid`,
		int64(0x4C4F4F50), checkStatesLeasePrefix+rig.issue).Scan(&pid)
	if err != nil {
		t.Fatalf("find the first settler's lease session: %v", err)
	}
	var terminated bool
	if err := rig.database.Pool.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate lease backend %d: terminated=%v err=%v", pid, terminated, err)
	}
	testwait.Until(t, "the terminated lease backend to leave", func() (bool, bool) {
		var held bool
		if err := rig.database.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = $1 and locktype = 'advisory' and granted)`, pid).Scan(&held); err != nil {
			t.Fatalf("read the terminated backend's locks: %v", err)
		}
		return held, !held
	})

	// B consumes some, but not all, of A's marks. The postponed mark remains in A's
	// read set and lets the assertion distinguish rollback from a partial commit.
	rig.exec(t, `update check_states_owed set due_at = now() + interval '1 hour' where id = $1`, read[0].id)
	if retracted := retractAsPerson(t, rig.handler, pass, "The result no longer applies."); retracted.Code != http.StatusCreated {
		t.Fatalf("retract the first result: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	wantEvents(t, "the successor's newer compute", eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1), stateWant{"k1", eachHeadH1, "no", "fail"})
	remaining := markIDs(marksHeld(t, rig.database, rig.issue))
	if !slices.Contains(remaining, read[0].id) || slices.Contains(remaining, read[1].id) {
		t.Fatalf("the successor left marks %v; want first old mark %d but not consumed mark %d", remaining, read[0].id, read[1].id)
	}
	rig.owe(t, rig.issue)
	before := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(before) <= len(remaining) {
		t.Fatalf("the later write left no new mark: before=%v after=%v", remaining, before)
	}
	after := lastEventID(t, rig.database)
	var serialBefore int64
	if err := rig.database.Pool.QueryRow(ctx, `select serial from check_state_serials where issue_key = $1`, rig.issue).Scan(&serialBefore); err != nil {
		t.Fatalf("read the successor's serial: %v", err)
	}
	hold.release()
	outcome := testwait.Receive(t, "the first settler to finish", done)
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("the stale compute published events %v", eventLines(events))
	}
	if outcome != [3]bool{true, true, false} {
		t.Fatalf("the first settle answered ran, failed, owed = %v, want a failed settle", outcome)
	}
	if got := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(got, before) {
		t.Fatalf("after the failed settle the marks are %v, want %v", got, before)
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "no" || row.reason != "fail" {
		t.Fatalf("after the failed settle the published state is %s/%s (held %v), want no/fail", row.state, row.reason, held)
	}
	var serialAfter int64
	if err := rig.database.Pool.QueryRow(ctx, `select serial from check_state_serials where issue_key = $1`, rig.issue).Scan(&serialAfter); err != nil || serialAfter != serialBefore {
		t.Fatalf("serial after stale settle = %d (err %v), want %d", serialAfter, err, serialBefore)
	}
	if events := settleBy(t, rig, b); len(events) != 0 {
		t.Fatalf("settling the later mark published unexpected events %v", eventLines(events))
	}
	if got := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(got, remaining) {
		t.Fatalf("after the successor settles the new mark, marks are %v, want the postponed marks %v", got, remaining)
	}
}

func TestCheckStatesRepositoryReadFailureIsNotAnAbsentRepository(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := rig.settler.ownRepository(ctx, rig.issue); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled repository read returned %v, want context.Canceled", err)
	}
}

func TestCheckStatesExpiryDoesNotRewriteUnchangedHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set ci_gave_up_sha = head_sha where repo = $1 and number = 70`, ciJobRepository)
	ctx := store.WithTransactionTracking(t.Context())
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	computed := checkStatesComputed{expiries: []checkStateExpiry{{
		repo: ciJobRepository, head: eachHeadH1,
		byPR: map[int]prExpiry{70: {earliest: expiry, latest: expiry}},
	}}}
	if err := rig.settler.recordCIExpiry(ctx, &computed); err != nil {
		t.Fatalf("store the first expiry: %v", err)
	}
	if !computed.expiresAt.Equal(expiry) {
		t.Fatalf("gave-up head needs an expiry mark at %s, got %s", expiry, computed.expiresAt)
	}
	var before string
	if err := rig.database.Pool.QueryRow(ctx, `select xmin::text from pull_request_heads where repo = $1 and number = 70`, ciJobRepository).Scan(&before); err != nil {
		t.Fatalf("read the head row's transaction: %v", err)
	}
	computed.expiresAt = time.Time{}
	if err := rig.settler.recordCIExpiry(ctx, &computed); err != nil {
		t.Fatalf("store the same expiry again: %v", err)
	}
	var after string
	if err := rig.database.Pool.QueryRow(ctx, `select xmin::text from pull_request_heads where repo = $1 and number = 70`, ciJobRepository).Scan(&after); err != nil {
		t.Fatalf("read the head row's transaction again: %v", err)
	}
	if before != after {
		t.Fatalf("unchanged expiry rewrote the head: xmin changed from %s to %s", before, after)
	}
	if !computed.expiresAt.Equal(expiry) {
		t.Fatalf("gave-up head still needs an expiry mark at %s, got %s", expiry, computed.expiresAt)
	}
}

func TestCheckStatesFailedIssueDoesNotStarveAnotherIssue(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	settleOwed(t, rig)
	rig.settler.schedule.batch = 1
	writeHead(t, rig.database, ciJobRepository, 70, "not-a-sha", "open", rig.issue)
	healthy := rig.fileIssue(t, "A healthy issue")
	rig.upload(t, healthy, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH1, "open", healthy)
	ctx := store.WithTransactionTracking(t.Context())
	after := lastEventID(t, rig.database)
	rig.settler.pass(ctx)
	if marksOf(t, rig.database, rig.issue) == 0 {
		t.Fatal("the failed issue lost its marks")
	}
	rig.settler.pass(ctx)
	if marksOf(t, rig.database, healthy) != 0 {
		t.Fatal("the healthy issue was starved behind the failed issue")
	}
	events := checkStateEventsAfter(t, rig.database, after)
	wantEventSet(t, "the healthy issue behind the failed issue", events,
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	for _, event := range events {
		if event.Issue != healthy {
			t.Fatalf("the failed issue published an event: %s", event.line())
		}
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.settler.retryIssues[rig.issue] = time.Now().Add(-time.Second)
	rig.settler.pass(ctx)
	if marksOf(t, rig.database, rig.issue) != 0 {
		t.Fatal("the repaired issue did not settle after its retry time")
	}
}
