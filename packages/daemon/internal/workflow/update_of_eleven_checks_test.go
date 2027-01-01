package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// The read of the issue's own checks that the daemon holds at the update, one per row of
// INFRA-8427's case.
const (
	elevenChecksNoRead       = "no read of its checks"
	elevenChecksAllPassed    = "every own check passed"
	elevenChecksOneUnpassed  = "one own after_merge check unpassed"
	elevenChecksRecorded     = 4
	elevenChecksRunningIndex = 4
)

// elevenChecksUpdate is an issue in verifying, as INFRA-8427 stood at the update, with eleven
// production checks an earlier release opened, each with that release's bound: four closed as
// recorded, one whose look runs, and six whose wake is on a later day.
type elevenChecksUpdate struct {
	rig     checkRig
	root    record.Issue
	running record.ProductionCheck
	waiting []record.ProductionCheck
	wakeDay time.Time
	since   int64
}

func newElevenChecksUpdate(t *testing.T, read string) *elevenChecksUpdate {
	t.Helper()
	rig := newCheckRig(t)
	root := lookBootRoot()
	root.Phase, root.Status, root.DispatchStatus = phase.Verifying, PhaseStatus(phase.Verifying), PhaseStatus(phase.Verifying)
	seedAt(t, rig.pool, root, root.Phase)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: root.Key, Repo: root.Repo, Number: 42, Branch: "legion/" + root.Key,
		HeadSHA: "head", MergeSHA: "merge-0", Failing: []string{}})
	if _, err := rig.pool.Exec(t.Context(), `delete from close_reads where issue = $1`, root.Key); err != nil {
		t.Fatalf("delete the read of %s's checks: %v", root.Key, err)
	}
	passed := dispatch.CheckBlock{BlockID: "c-same", ArtifactID: "verification", When: dispatch.CheckAfterMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes}}
	unpassed := passed
	unpassed.BlockID, unpassed.PassStands = "c-own", dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}
	switch read {
	case elevenChecksAllPassed:
		putLookBootCheckRead(t, rig.pool, root, "", []dispatch.CheckBlock{passed})
	case elevenChecksOneUnpassed:
		putLookBootCheckRead(t, rig.pool, root, "", []dispatch.CheckBlock{passed, unpassed})
	}
	u := &elevenChecksUpdate{rig: rig, root: root, wakeDay: checkOpened.Add(96 * time.Hour)}
	for i := range 11 {
		opened := checkOpened.Add(-time.Duration(i+1) * time.Hour)
		check := record.ProductionCheck{Issue: root.Key, Project: "LEGION", Tree: root.Key, Repo: root.Repo, Number: 42 + i, MergeSHA: fmt.Sprintf("merge-%d", i),
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 1, LookWakeAt: &opened,
			LastWakeKind: wakeMerge, LastWakeDetail: fmt.Sprintf("merge-%d", i), LastWakeAt: &opened, OpenedGeneration: root.Generation}
		switch {
		case i < elevenChecksRecorded:
			closed := opened.Add(10 * time.Minute)
			check.ClosedAt, check.Outcome = &closed, record.CheckRecorded
		case i == elevenChecksRunningIndex:
			check.LookOpen = true
			u.running = check
		default:
			wake := u.wakeDay
			check.WakeAt = &wake
			u.waiting = append(u.waiting, check)
		}
		putProductionCheck(t, rig.pool, check)
	}
	u.since = newestOutboxRow(t, rig.pool)
	return u
}

// update boots the daemon the update installs, then sends the running look's report late and lets
// the six later-day wakes come due. After each step the daemon has started no look and sent no
// notice of one, and each check an earlier release left open is closed as not run.
func (u *elevenChecksUpdate) update(t *testing.T) {
	t.Helper()
	bootAfterTheUpdate(t, u.rig)
	u.startsNothing(t, "the boot")

	late := u.rig.apply("late", intake.CheckReport{Issue: u.root.Key, Claim: claim.Token(treeRoleToken(t, u.root.Key, claim.RoleTester)), Look: 1,
		OpenedAt: u.running.OpenedAt, Verdict: "pass", Summary: "production carries merge-4"})
	if late.Refusal == nil || late.Refusal.Code != "CHECK_NOT_OPEN" {
		t.Errorf("the running look's late report after the boot = %+v, want it refused with CHECK_NOT_OPEN: the boot closed its check", late.Refusal)
	}
	u.startsNothing(t, "the running look's late report")

	u.rig.clock.now = u.wakeDay.Add(time.Minute)
	for i, check := range u.waiting {
		u.rig.apply(fmt.Sprintf("wake-%d", i), intake.CheckWakeDue{Issue: u.root.Key, Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt,
			Reason: "production does not carry " + check.MergeSHA + " yet"})
	}
	u.startsNothing(t, "the six later-day wakes")
}

func (u *elevenChecksUpdate) startsNothing(t *testing.T, after string) {
	t.Helper()
	if starts := lookStarts(t, u.rig.pool, u.root.Key); len(starts) != 0 {
		t.Errorf("look starts after %s = %+v, want none: the daemon starts no production look", after, starts)
	}
	if notices := lookNoticesSince(t, u.rig.pool, u.since); len(notices) != 0 {
		t.Errorf("notices of a look after %s = %q, want none", after, notices)
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindCheckWake, record.OutboxKindCheckBound} {
		if rows := outboxKindCount(t, u.rig.pool, u.root.Key, kind); rows != 0 {
			t.Errorf("%s rows after %s = %d, want none", kind, after, rows)
		}
	}
	checks := productionChecksOf(t, u.rig.pool, u.root.Key)
	if len(checks) != 11 {
		t.Fatalf("the checks of %s after %s = %+v, want the eleven an earlier release opened", u.root.Key, after, checks)
	}
	recorded, notRun := 0, 0
	for _, check := range checks {
		switch {
		case check.Open() || check.LookOpen:
			t.Errorf("check of %s at %s after %s = %+v, want it closed: an open check holds the issue and its tree", check.MergeSHA,
				check.OpenedAt.UTC().Format(time.RFC3339), after, check)
		case check.Outcome == record.CheckRecorded:
			recorded++
		case check.Outcome == record.CheckNotRun:
			notRun++
		}
	}
	if recorded != elevenChecksRecorded || notRun != 11-elevenChecksRecorded {
		t.Errorf("the checks after %s: %d recorded and %d not run, want the %d recorded before the update kept and the other %d closed as not run",
			after, recorded, notRun, elevenChecksRecorded, 11-elevenChecksRecorded)
	}
}

// INFRA-8427 at the update, where its Verification asks nothing of production: whether the daemon
// read none of the issue's checks or read each passed, it starts no look, closes the seven open
// checks as not run, and the tree ends at the linger after Dispatch's done.
func TestTheUpdateOfAnIssueWithElevenChecksStartsNoLookAndItsTreeEndsAfterItsDone(t *testing.T) {
	t.Parallel()
	for _, read := range []string{elevenChecksNoRead, elevenChecksAllPassed} {
		t.Run(read, func(t *testing.T) {
			t.Parallel()
			u := newElevenChecksUpdate(t, read)
			u.update(t)

			u.rig.apply("done", intake.DispatchIssue{Key: u.root.Key, Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
			closed := storedIssue(t, u.rig.pool, u.root.Key)
			if closed.Phase != phase.Done || closed.LingerUntil == nil {
				t.Fatalf("%s after Dispatch's done = phase %s lingering until %v, want done and lingering", u.root.Key, closed.Phase, closed.LingerUntil)
			}
			u.rig.clock.now = closed.LingerUntil.Add(time.Minute)
			expiry := intake.LingerExpired{Issue: u.root.Key, Generation: u.root.Generation}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(u.rig.pool), "outbox", "linger:LEGION-208:7", expiry, u.rig.engine, admissionStub{}); err != nil {
				t.Errorf("the linger's expiry = %v, want the tree closed", err)
			}
			everyClaim := map[string]int{}
			for _, role := range claim.Roles {
				everyClaim[u.root.Key+"/"+string(role)]++
			}
			if got := superviseRequests(t, u.rig.pool, "tree_close"); !sameCounts(got, everyClaim) {
				t.Errorf("tree_close rows after the linger = %v, want each claim of the tree once: %v; no production check holds the tree", got, everyClaim)
			}
			u.startsNothing(t, "Dispatch's done and the linger")
		})
	}
}

// INFRA-8427's twin, whose Verification holds an after_merge check that has not passed: the daemon
// starts no look for it either, and holds nothing. That check's production work is Dispatch's
// generated production task, and Dispatch refuses the issue's done (409 ISSUE_CHECKS_NOT_PASSING)
// until the check passes, so no done comes and the issue stays in verifying.
func TestTheUpdateOfAnIssueWithAnUnpassedOwnAfterMergeCheckStartsNoLookAndItStaysInVerifying(t *testing.T) {
	t.Parallel()
	u := newElevenChecksUpdate(t, elevenChecksOneUnpassed)
	u.update(t)
	if issue := storedIssue(t, u.rig.pool, u.root.Key); issue.Phase != phase.Verifying {
		t.Errorf("%s after the update, its late report and its wakes = phase %s, want verifying: only Dispatch's done ends it", u.root.Key, issue.Phase)
	}
}

func newestOutboxRow(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

// lookNoticesSince lists the notices queued after the outbox row since that name a look.
func lookNoticesSince(t *testing.T, pool *pgxpool.Pool, since int64) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload::text from outbox where id > $1 and kind in ($2, $3) order by id`,
		since, string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read the notices after outbox row %d: %v", since, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the notices after outbox row %d: %v", since, err)
	}
	var looks []string
	for _, payload := range payloads {
		if strings.Contains(strings.ToLower(payload), "look") {
			looks = append(looks, payload)
		}
	}
	return looks
}

func productionChecksOf(t *testing.T, pool *pgxpool.Pool, key string) []record.ProductionCheck {
	t.Helper()
	var checks []record.ProductionCheck
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		checks, err = record.NewStore().ProductionChecksOfIssue(t.Context(), tx, key)
		return err
	})
	return checks
}
