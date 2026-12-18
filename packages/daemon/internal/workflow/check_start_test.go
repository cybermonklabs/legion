package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// queuedStallRead is one stall read the outbox holds, and when it is due.
type queuedStallRead struct {
	read record.StallRead
	due  time.Time
}

// stallReads is every stall read the outbox holds for LEGION-208, oldest first.
func stallReads(t *testing.T, pool *pgxpool.Pool) []queuedStallRead {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload, next_at from outbox where kind = $1 and issue = 'LEGION-208' order by id`,
		string(record.OutboxKindStallRead))
	if err != nil {
		t.Fatalf("read the stall reads: %v", err)
	}
	defer rows.Close()
	var got []queuedStallRead
	for rows.Next() {
		var payload []byte
		var queued queuedStallRead
		if err := rows.Scan(&payload, &queued.due); err != nil {
			t.Fatalf("scan a stall read: %v", err)
		}
		if err := json.Unmarshal(payload, &queued.read); err != nil {
			t.Fatalf("decode a stall read: %v", err)
		}
		got = append(got, queued)
	}
	return got
}

// The deadline is 883 seconds: the p99 of the first check run's start after a head push, over every
// head of the pull requests merged in the measured week (dispatch://INFRA-6565 R4's decision).
func TestTheCheckStartDeadlineIs883Seconds(t *testing.T) {
	t.Parallel()
	if CheckStartDeadline != 883*time.Second {
		t.Fatalf("CheckStartDeadline = %s, want 883s", CheckStartDeadline)
	}
}

// Each head the record comes to hold arms one read of its required checks, due the check-start
// deadline after the head was seen. The same head seen again, and a push onto the base, arm no
// second read and move the first no later; a head the branch returns to arms a read of its own.
func TestAHeadArmsOneCheckStartReadAtTheDeadline(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	sync := func(from, to string) intake.PullRequestSynchronized {
		return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: to, Before: from}
	}
	seen := firstConflictRead.Add(time.Minute)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), sync(conflictHead, forwardHead))
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), sync(conflictHead, forwardHead), basePushOntoMain)
	reads := stallReads(t, pool)
	if len(reads) != 1 || reads[0].read.What != record.StallReadCheckStart || reads[0].read.Head != forwardHead ||
		!reads[0].read.Since.Equal(seen) || !reads[0].due.Equal(seen.Add(CheckStartDeadline)) {
		t.Fatalf("stall reads = %+v, want one check-start read of %s seen at %s and due 883s later", reads, forwardHead, seen)
	}
	back := firstConflictRead.Add(3 * time.Minute)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), sync(forwardHead, conflictHead))
	reads = stallReads(t, pool)
	if len(reads) != 2 || reads[1].read.Head != conflictHead || !reads[1].due.Equal(back.Add(CheckStartDeadline)) {
		t.Fatalf("stall reads after the head returned = %+v, want a second read of %s due 883s after %s", reads, conflictHead, back)
	}
}

// A head the branch returns to while the read of its first life is still queued, and a pull
// request reopened at the head it closed at, are each a new life of that head: each arms a read of
// its own, due the deadline after the head was seen again, and the read of the earlier life,
// applied late, tells nothing, while the new life's read tells what it found.
func TestAHeadThatReturnsOrReopensArmsANewRead(t *testing.T) {
	t.Parallel()
	missing := func(head string, since time.Time) intake.CheckStartRead {
		return intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: head, Since: since, Required: []string{"build"}, Missing: []intake.MissingCheck{{Context: "build"}}}
	}
	freshRead := func(t *testing.T, pool *pgxpool.Pool, head string, seen time.Time) {
		t.Helper()
		reads := stallReads(t, pool)
		for _, r := range reads {
			if r.read.What == record.StallReadCheckStart && r.read.Head == head && r.read.Since.Equal(seen) && r.due.Equal(seen.Add(CheckStartDeadline)) {
				return
			}
		}
		t.Fatalf("stall reads = %+v, want a read of %s seen again at %s and due 883s later", reads, head, seen)
	}
	t.Run("a head the branch returns to", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		sync := func(from, to string) intake.PullRequestSynchronized {
			return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: to, Before: from}
		}
		first, again := firstConflictRead.Add(time.Minute), firstConflictRead.Add(3*time.Minute)
		applyRefusingNothing(t, pool, readsAfter(time.Minute), sync(conflictHead, forwardHead))
		applyRefusingNothing(t, pool, readsAfter(2*time.Minute), sync(forwardHead, conflictHead))
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), sync(conflictHead, forwardHead))
		freshRead(t, pool, forwardHead, again)
		applyRefusingNothing(t, pool, readsAfter(16*time.Minute), missing(forwardHead, first))
		if rows := stallRows(t, pool); len(rows) != 0 {
			t.Fatalf("stall notices after the first life's read = %+v, want none", rows)
		}
		applyRefusingNothing(t, pool, readsAfter(18*time.Minute), missing(forwardHead, again))
		if row := onlyStallRow(t, pool); row.Stall.Cause != record.StallChecksMissing || row.Stall.Detail != "build" {
			t.Fatalf("stall notice after the new life's read = %+v, want build missing", row)
		}
	})
	t.Run("a pull request reopened at its head", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		first, again := firstConflictRead.Add(time.Minute), firstConflictRead.Add(3*time.Minute)
		applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead})
		applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42,
			HeadSHA: forwardHead, UpdatedAt: firstConflictRead.Add(2 * time.Minute)})
		applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, UpdatedAt: firstConflictRead.Add(3 * time.Minute), Reopened: true})
		freshRead(t, pool, forwardHead, again)
		applyRefusingNothing(t, pool, readsAfter(16*time.Minute), missing(forwardHead, first))
		if rows := stallRows(t, pool); len(rows) != 0 {
			t.Fatalf("stall notices after the closed life's read = %+v, want none", rows)
		}
		applyRefusingNothing(t, pool, readsAfter(18*time.Minute), missing(forwardHead, again))
		if row := onlyStallRow(t, pool); row.Stall.Cause != record.StallChecksMissing {
			t.Fatalf("stall notice after the reopened life's read = %+v, want build missing", row)
		}
	})
}

// An open head the record held before this release, with no read armed, is armed at the boot,
// due the deadline after the boot: no push clock of it is known, so the boot is its first
// observation. A later boot arms nothing more and moves nothing, whether the read is still queued
// or already ran; a head whose arming a way back dropped is armed again at the next boot.
func TestTheBootArmsAnOpenHeadWithNoRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	boot := func(after time.Duration) int {
		t.Helper()
		var armed int
		engine := readsAfter(after)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			armed, err = engine.ArmCheckStarts(ctx, tx)
			return err
		})
		return armed
	}
	booted := firstConflictRead.Add(5 * time.Minute)
	if armed := boot(5 * time.Minute); armed != 1 {
		t.Fatalf("the first boot armed %d reads, want one", armed)
	}
	reads := stallReads(t, pool)
	if len(reads) != 1 || reads[0].read.What != record.StallReadCheckStart || reads[0].read.Head != conflictHead ||
		!reads[0].read.Since.Equal(booted) || !reads[0].due.Equal(booted.Add(CheckStartDeadline)) {
		t.Fatalf("stall reads after the boot = %+v, want one read of %s seen at %s and due 883s later", reads, conflictHead, booted)
	}
	if armed := boot(6 * time.Minute); armed != 0 || len(stallReads(t, pool)) != 1 || !stallReads(t, pool)[0].due.Equal(booted.Add(CheckStartDeadline)) {
		t.Fatalf("a second boot armed %d reads, reads %+v; want none and the first due as it was", armed, stallReads(t, pool))
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = $1`, string(record.OutboxKindStallRead)); err != nil {
		t.Fatalf("finish the read: %v", err)
	}
	if armed := boot(30 * time.Minute); armed != 0 || len(stallReads(t, pool)) != 0 {
		t.Fatalf("a boot after the read ran armed %d reads, want none", armed)
	}
	// The way back drops the column the arming is kept in, and the roll forward adds it again,
	// null, at an unchanged head.
	if _, err := pool.Exec(t.Context(), `update pull_requests set check_start = null where issue = 'LEGION-208'`); err != nil {
		t.Fatalf("roll back and forward: %v", err)
	}
	if armed := boot(time.Hour); armed != 1 || len(stallReads(t, pool)) != 1 || !stallReads(t, pool)[0].read.Since.Equal(firstConflictRead.Add(time.Hour)) {
		t.Fatalf("the boot after a roll forward armed %d reads, reads %+v; want one seen at the boot", armed, stallReads(t, pool))
	}
}

// armedSeed records on LEGION-208's seeded pull request that the check-start read of conflictHead
// is armed for the life that began at the first read, as armCheckStart does for a head the record
// takes, and answers that time: the Since a read of that life carries.
func armedSeed(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	start, err := json.Marshal(record.CheckStart{Head: conflictHead, Since: firstConflictRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update pull_requests set check_start = $1 where issue = 'LEGION-208'`, start); err != nil {
		t.Fatalf("arm the seeded head's read: %v", err)
	}
	return firstConflictRead
}

// The read tells the phase owner of each required check no run or status of the head names, and a
// check that starts later, in Envoy's progress, resolves its stall. A read that failed every
// attempt tells that the checks could not be read, and a later read that answers resolves it. A
// read of a head the record no longer holds tells nobody.
func TestACheckStartReadTellsEachMissingRequiredCheck(t *testing.T) {
	t.Parallel()
	t.Run("missing, then started", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		since := armedSeed(t, pool)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute), intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead,
			Since: since, Required: []string{"build", "lint"}, Missing: []intake.MissingCheck{{Context: "build"}}})
		row := onlyStallRow(t, pool)
		if row.Role != treeRoleToken(t, "LEGION-208", claim.RoleImplementer) || row.Stall.Cause != record.StallChecksMissing || row.Stall.Detail != "build" {
			t.Fatalf("stall notice = %+v, want build missing told to the implementer", row)
		}
		applyRefusingNothing(t, pool, readsAfter(16*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 9, "queued", "", 16*time.Minute)}))
		if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
			t.Fatalf("stalls after build started = %+v, want none", notices)
		}
	})
	t.Run("unread, then read", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
		since := armedSeed(t, pool)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute), intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead,
			Since: since, Unread: "GitHub answered GET /commits/x/check-runs with 502"})
		if row := onlyStallRow(t, pool); row.Stall.Cause != record.StallChecksUnread || row.Role != treeRoleToken(t, "LEGION-208", claim.RoleTester) {
			t.Fatalf("stall notice = %+v, want the unread checks told to the tester", row)
		}
		applyRefusingNothing(t, pool, readsAfter(20*time.Minute), intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead,
			Since: since, Required: []string{"build"}})
		if notices := recordedPR(t, pool, "LEGION-208").StallNotices; len(notices) != 0 {
			t.Fatalf("stalls after a read that answered = %+v, want none", notices)
		}
	})
	t.Run("another head", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute), intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: forwardHead,
			Required: []string{"build"}, Missing: []intake.MissingCheck{{Context: "build"}}})
		if rows := stallRows(t, pool); len(rows) != 0 {
			t.Fatalf("stall notices after a read of another head = %+v, want none", rows)
		}
	})
}

// checkRechecks is each recheck of LEGION-208's required checks the outbox holds.
func checkRechecks(t *testing.T, pool *pgxpool.Pool) []queuedStallRead {
	t.Helper()
	var rechecks []queuedStallRead
	for _, read := range stallReads(t, pool) {
		if read.read.What == record.StallReadCheckRecheck {
			rechecks = append(rechecks, read)
		}
	}
	return rechecks
}

// A start the record kept before an older read's answer was applied wins over that answer: the
// read is made outside the fact's transaction, so a check can start after GitHub answered and its
// progress be applied first. A required check any App may run is started by a run or a status of
// its name the record keeps. One the base holds to an App is not told missing on a run of its name
// the read did not see, whose App a progress does not name: the head is read again at once, and the
// answer of that read stands, so a run the second read saw of another App leaves it missing.
func TestAStartKeptBeforeAnOlderReadWins(t *testing.T) {
	t.Parallel()
	read := func(since time.Time, recheck bool, missing ...intake.MissingCheck) intake.CheckStartRead {
		return intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since, Recheck: recheck,
			Required: []string{"build"}, Missing: missing}
	}
	started := progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 9, "queued", "", 15*time.Minute+time.Second)})
	t.Run("a run started while the read was in flight", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		since := armedSeed(t, pool)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+time.Second), started)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+2*time.Second), read(since, false, intake.MissingCheck{Context: "build"}))
		if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 0 {
			t.Fatalf("stall notices after an older read of a check that had started = %+v, want none", got)
		}
	})
	t.Run("a status started while the read was in flight", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		since := armedSeed(t, pool)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+time.Second), progressOf(conflictHead, nil,
			intake.ProgressStatus{Context: "build", State: "success", CreatedAt: firstConflictRead.Add(15*time.Minute + time.Second)}))
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+2*time.Second), read(since, false, intake.MissingCheck{Context: "build"}))
		if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 0 {
			t.Fatalf("stall notices after an older read of a check whose status had come = %+v, want none", got)
		}
	})
	t.Run("an App's check with a run of its name the read did not see", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		since := armedSeed(t, pool)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+time.Second), started)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+2*time.Second), read(since, false, intake.MissingCheck{Context: "build", App: 15368}))
		if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 0 {
			t.Fatalf("stall notices after a read that missed a run of the check's name = %+v, want none until a read sees it", got)
		}
		rechecks := checkRechecks(t, pool)
		if len(rechecks) != 1 || rechecks[0].read.Head != conflictHead || !rechecks[0].read.Since.Equal(since) ||
			!rechecks[0].due.Equal(firstConflictRead.Add(15*time.Minute+2*time.Second)) {
			t.Fatalf("rechecks = %+v, want one of the head's life due at once", rechecks)
		}
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+3*time.Second), read(since, true, intake.MissingCheck{Context: "build", App: 15368, Runs: []int64{9}}))
		if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 1 || got[0].Cause != record.StallChecksMissing || got[0].Detail != "build" || got[0].App != 15368 {
			t.Fatalf("stall notices after the recheck saw the run of another App = %+v, want build missing, held to its App", got)
		}
		if rechecks := checkRechecks(t, pool); len(rechecks) != 1 {
			t.Fatalf("rechecks after the recheck's answer = %+v, want no second: a recheck's answer stands", rechecks)
		}
	})
	t.Run("an App's check with a run of its name the read saw of another App", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		since := armedSeed(t, pool)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+time.Second), started)
		applyRefusingNothing(t, pool, readsAfter(15*time.Minute+2*time.Second), read(since, false, intake.MissingCheck{Context: "build", App: 15368, Runs: []int64{9}}))
		if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 1 || got[0].Detail != "build" {
			t.Fatalf("stall notices = %+v, want build missing: the only run of its name is another App's", got)
		}
		if rechecks := checkRechecks(t, pool); len(rechecks) != 0 {
			t.Fatalf("rechecks = %+v, want none", rechecks)
		}
	})
}

// A required check the base holds to a GitHub App is not resolved by a progress's run of its name,
// which names no App, nor by a commit status of its name, which never satisfies an App's check: its
// notice stays owed, and the run queues one read of the head at once, whose answer resolves it or
// keeps it. A check any App may run is resolved by a run or a status of its name.
func TestAnAppsMissingCheckIsResolvedOnlyByARead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	since := armedSeed(t, pool)
	applyRefusingNothing(t, pool, readsAfter(15*time.Minute), intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since,
		Required: []string{"build", "lint"}, Missing: []intake.MissingCheck{{Context: "build", App: 15368, Runs: []int64{5}}, {Context: "lint"}}})
	var build record.RoleMessage
	for _, row := range stallRows(t, pool) {
		if row.Stall.Detail == "build" {
			build = row
		}
	}
	if len(stallRows(t, pool)) != 2 || build.Stall == nil {
		t.Fatalf("stall notices = %+v, want build and lint missing", stallRows(t, pool))
	}
	at := firstConflictRead.Add(16 * time.Minute)
	applyRefusingNothing(t, pool, readsAfter(16*time.Minute), progressOf(conflictHead, nil,
		intake.ProgressStatus{Context: "build", State: "success", CreatedAt: at}, intake.ProgressStatus{Context: "lint", State: "success", CreatedAt: at}))
	if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 1 || got[0].Detail != "build" {
		t.Fatalf("stall notices after statuses of both = %+v, want lint resolved and build still owed", got)
	}
	if rechecks := checkRechecks(t, pool); len(rechecks) != 0 {
		t.Fatalf("rechecks after a status = %+v, want none: a status never satisfies an App's check", rechecks)
	}
	applyRefusingNothing(t, pool, readsAfter(17*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 9, "queued", "", 17*time.Minute)}))
	applyRefusingNothing(t, pool, readsAfter(18*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 9, "in_progress", "", 18*time.Minute)}))
	if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 1 || got[0].Detail != "build" || !stallStillOwed(t, pool, readsAfter(18*time.Minute), build) {
		t.Fatalf("stall notices after a run of build's name = %+v, want build still owed to its owner", got)
	}
	if rechecks := checkRechecks(t, pool); len(rechecks) != 1 || !rechecks[0].read.Since.Equal(since) {
		t.Fatalf("rechecks after two observations of a run of build's name = %+v, want one of the head's life", rechecks)
	}
	applyRefusingNothing(t, pool, readsAfter(19*time.Minute), intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since,
		Recheck: true, Required: []string{"build", "lint"}})
	if got := recordedPR(t, pool, "LEGION-208").StallNotices; len(got) != 0 {
		t.Fatalf("stall notices after the recheck found build started = %+v, want none", got)
	}
}

// A failure whose progress reached the daemon before the head it is of was recorded - the progress
// applied before the synchronize, or one a daemon of an earlier release read no fact of - is told at
// the head's check-start read, from the runs and statuses the read found, though no later progress
// or settlement comes: a check that never finishes beside it holds every other. The progress
// delivered again afterwards tells nothing twice.
func TestAFailureWhoseProgressCameBeforeItsHeadIsToldAtTheRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	failed := checkRun("unit", 73, "completed", "failure", time.Minute)
	running := checkRun("lint", 74, "in_progress", "", time.Minute)
	errored := intake.ProgressStatus{Context: "ci/legacy", State: "error", CreatedAt: firstConflictRead.Add(time.Minute), Failed: true}
	early := progressOf(forwardHead, []intake.ProgressCheck{failed, running}, errored)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), early)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead})
	if rows := stallRows(t, pool); len(rows) != 0 {
		t.Fatalf("stall notices after a progress of a head not yet recorded = %+v, want none", rows)
	}
	reads := stallReads(t, pool)
	if len(reads) != 1 || reads[0].read.Head != forwardHead {
		t.Fatalf("stall reads after the synchronize = %+v, want the new head's check-start read", reads)
	}
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute+CheckStartDeadline), intake.CheckStartRead{Issue: "LEGION-208", Number: 42,
		Head: forwardHead, Since: reads[0].read.Since, Checks: []intake.ProgressCheck{failed, running}, Statuses: []intake.ProgressStatus{errored}})
	told := map[string]record.StallCause{}
	for _, row := range stallRows(t, pool) {
		told[row.Stall.Detail] = row.Stall.Cause
		if row.Role != treeRoleToken(t, "LEGION-208", claim.RoleTester) {
			t.Fatalf("stall notice %+v, want it told to the tester", row)
		}
	}
	if len(told) != 2 || told["unit"] != record.StallChecksFailed || told["ci/legacy"] != record.StallStatusFailed {
		t.Fatalf("stalls told at the read = %v, want unit failed and ci/legacy errored", told)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute+CheckStartDeadline), early)
	if rows := stallRows(t, pool); len(rows) != 2 {
		t.Fatalf("stall notices after the progress came again = %+v, want the two alone", rows)
	}
}
