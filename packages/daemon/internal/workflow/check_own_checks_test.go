package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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

var (
	ownCheckPassed   = dispatch.PassStands{Answer: dispatch.PassStandsYes}
	ownCheckUnpassed = dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}
)

// earlierReleaseBound is the bound a release before SAMI-1 gave a check: 14 days after it opened.
const earlierReleaseBound = 336 * time.Hour

func ownCheck(id, when string, stands dispatch.PassStands) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: id, ArtifactID: "verification", When: when, PassStands: stands}
}

// seedOwnCheck stores a read of the issue's checks that lists one after_merge check with no standing pass.
// close_reads references issues, so a read of an issue the test has not stored yet is kept in
// seeded_check_reads and stored by a trigger as the issue's first row is.
func seedOwnCheck(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	checks := []dispatch.CheckBlock{ownCheck("c-after", dispatch.CheckAfterMerge, ownCheckUnpassed)}
	var stored bool
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from issues where key = $1)`, key).Scan(&stored); err != nil {
		t.Fatalf("read whether %s is stored: %v", key, err)
	}
	if stored {
		putLookBootCheckRead(t, pool, record.Issue{Key: key, Generation: generation}, "", checks)
		return
	}
	answer, err := json.Marshal(answerOf(key, nil, checks...))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`create table if not exists seeded_check_reads (issue text primary key, generation bigint not null,
			read_at timestamptz not null, answer jsonb not null)`,
		`create or replace function seed_check_read() returns trigger language plpgsql as $$
		begin
			insert into close_reads (issue, generation, read_at, answer, recorded_at)
				select issue, generation, read_at, answer, read_at from seeded_check_reads where issue = new.key
				on conflict (issue) do nothing;
			delete from seeded_check_reads where issue = new.key;
			return null;
		end $$`,
		`create or replace trigger seed_check_read after insert on issues for each row execute function seed_check_read()`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("hold the read of %s's checks until the issue is stored: %v", key, err)
		}
	}
	if _, err := pool.Exec(t.Context(), `insert into seeded_check_reads (issue, generation, read_at, answer) values ($1, $2, $3, $4)
		on conflict (issue) do update set generation = excluded.generation, read_at = excluded.read_at, answer = excluded.answer`,
		key, int64(generation), lookBootWoken, answer); err != nil {
		t.Fatalf("hold the read of %s's checks until the issue is stored: %v", key, err)
	}
}

// dropCheckRead deletes the stored read of the issue's checks, which the rigs seed, and a read held
// for an issue not stored yet.
func dropCheckRead(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from close_reads where issue = $1`, key); err != nil {
		t.Fatalf("delete the read of %s's checks: %v", key, err)
	}
	var held bool
	if err := pool.QueryRow(t.Context(), `select to_regclass('seeded_check_reads') is not null`).Scan(&held); err != nil {
		t.Fatalf("read whether a read of %s's checks is held: %v", key, err)
	}
	if !held {
		return
	}
	if _, err := pool.Exec(t.Context(), `delete from seeded_check_reads where issue = $1`, key); err != nil {
		t.Fatalf("delete the held read of %s's checks: %v", key, err)
	}
}

// verifyingLookBootChild is lookBootChild in verifying, where a look of its check can start.
func verifyingLookBootChild() record.Issue {
	child := lookBootChild()
	child.Phase, child.Status, child.DispatchStatus = phase.Verifying, PhaseStatus(phase.Verifying), PhaseStatus(phase.Verifying)
	return child
}

func checksOfIssue(t *testing.T, pool *pgxpool.Pool, key string) []record.ProductionCheck {
	t.Helper()
	var checks []record.ProductionCheck
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		checks, err = record.NewStore().ProductionChecksOfIssue(t.Context(), tx, key)
		return err
	})
	return checks
}

func TestAMergeOpensNoCheckWhereTheProjectChecksNothingInProduction(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	cfg := rig.engine.cfg
	cfg.ProductionCheckRole = ""
	rig.engine = New(record.NewStore(), cfg, rig.engine.log, testCore)
	rig.apply = applyFacts(t, rig.pool, rig.engine)
	seedMergingChild(t, rig.pool, lookBootRoot())
	seedOwnCheck(t, rig.pool, waitChild, 7)
	takeMergeOf(t, rig, waitChild, 43, "merge-43")
	if check := productionCheck(t, rig.pool, waitChild); check != nil {
		t.Fatalf("production_check off opened %+v, want no check", check)
	}
	if starts := lookStarts(t, rig.pool, waitChild); len(starts) != 0 {
		t.Fatalf("production_check off started looks %+v, want none", starts)
	}
	if bounds := outboxKindCount(t, rig.pool, waitChild, record.OutboxKindCheckBound); bounds != 0 {
		t.Fatalf("production_check off queued %d check_bound rows, want none", bounds)
	}
	if child := storedIssue(t, rig.pool, waitChild); child.Phase != phase.Done {
		t.Fatalf("the merged child with production_check off = phase %s, want done: nothing holds it in verifying", child.Phase)
	}
}

// An open check in a lingering tree holds nothing: the linger's expiry closes the tree and closes
// the check as not run.
func TestAnOpenCheckHoldsNotTheTreesCloseWhichClosesItAsNotRun(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	root := record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION", Title: "root",
		Phase: phase.Merging, Generation: 7, Status: "retro", Rank: "U", LastDispatchSeq: 1}
	seedAt(t, rig.pool, root, phase.Merging)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitRoot, Repo: waitRepo, Number: 42, Branch: "legion/" + waitRoot,
		HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
	rig.apply("root-closed", intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	if closed := storedIssue(t, rig.pool, waitRoot); closed.LingerUntil == nil {
		t.Fatalf("premise: the root after its close = %+v, want it lingering", closed)
	}
	rig.clock.now = checkOpened.Add(time.Minute)
	opened := rig.clock.now
	putProductionCheck(t, rig.pool, record.ProductionCheck{Issue: waitRoot, Project: "LEGION", Tree: waitRoot, Repo: waitRepo, Number: 42, MergeSHA: "merge",
		Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened, Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: wakeMerge, LastWakeDetail: "merge", LastWakeAt: &opened, OpenedGeneration: 7})

	rig.clock.now = checkOpened.Add(time.Hour)
	expiry := intake.LingerExpired{Issue: waitRoot, Generation: 7}
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(rig.pool), "outbox", "linger:LEGION-208:7", expiry, rig.engine, admissionStub{}); err != nil {
		t.Fatalf("the linger's expiry with the check open = %v, want the tree closed: an open check holds nothing", err)
	}
	everyClaim := map[string]int{}
	for _, role := range claim.Roles {
		everyClaim[waitRoot+"/"+string(role)]++
	}
	if got := superviseRequests(t, rig.pool, "tree_close"); !sameCounts(got, everyClaim) {
		t.Fatalf("tree_close rows = %v, want each tree claim once: %v", got, everyClaim)
	}
	if check := productionCheck(t, rig.pool, waitRoot); check == nil || check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen {
		t.Fatalf("the root's check after the tree's close = %+v, want it closed as not run", check)
	}
}

// queueEarlierReleaseRows queues the check_wake and check_bound rows a release before SAMI-1 queued
// for its check.
func queueEarlierReleaseRows(t *testing.T, rig checkRig, check record.ProductionCheck) {
	t.Helper()
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.engine.enqueueAt(ctx, tx, check.Issue, record.CheckWakeDue{Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt,
			Reason: "production does not carry " + check.MergeSHA + " yet"}, *check.WakeAt); err != nil {
			return err
		}
		return rig.engine.enqueueAt(ctx, tx, check.Issue, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt)
	})
}

// applyEarlierReleaseRows applies the facts of the rows queueEarlierReleaseRows queued, each when it
// comes due.
func applyEarlierReleaseRows(rig checkRig, id string, check record.ProductionCheck) {
	rig.clock.now = *check.WakeAt
	rig.apply(id+"-wake", intake.CheckWakeDue{Issue: check.Issue, Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt,
		Reason: "production does not carry " + check.MergeSHA + " yet"})
	rig.clock.now = check.BoundAt
	rig.apply(id+"-bound", intake.CheckBound{Issue: check.Issue, OpenedAt: check.OpenedAt})
}

// The boot closes as not run each open check, which only a release before SAMI-1 opened, and the wake
// and bound rows that release queued start nothing. A tree past its linger closes again: that release
// put the tree's close off to a check's bound, with the reason in the row's last error, and the boot
// makes it due whether the child verifies or runs again, and whether the check was still open at the
// boot or had closed before it. A close that waits for another reason keeps its time: an ordinary
// retry, and the close a retro put off to the hour after it ended. The boot queues no second close of
// a generation that has one saved, since the two share an event; it queues one where none is saved.
func TestTheBootClosesEachOpenCheckAndTheRowsAnEarlierReleaseQueuedStartNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		rootPastItsLinger        bool
		implementingChild        bool
		checkClosedBeforeTheBoot bool
		ordinaryRetry            bool
		wakeBeforeTheBoot        bool
		noBound                  bool
		noSavedClose             bool
		wantLingerCloseRow       bool
	}{
		{name: "a check of a verifying child of a running root"},
		{name: "a check of a verifying child of a root past its linger", rootPastItsLinger: true, wantLingerCloseRow: true},
		{name: "a check of an implementing child of a root past its linger", rootPastItsLinger: true, implementingChild: true, wantLingerCloseRow: true},
		{name: "a check of an implementing child of a root past its linger that closed before the boot", rootPastItsLinger: true, implementingChild: true,
			checkClosedBeforeTheBoot: true, wantLingerCloseRow: true},
		{name: "an ordinary retry of the close of a tree past its linger whose check closed before the boot", rootPastItsLinger: true,
			checkClosedBeforeTheBoot: true, ordinaryRetry: true},
		{name: "an ordinary retry of the close of a tree past its linger whose verifying child's check is open at the boot", rootPastItsLinger: true,
			ordinaryRetry: true},
		{name: "an ordinary retry of the close of a tree past its linger whose implementing child's check is open at the boot", rootPastItsLinger: true,
			implementingChild: true, ordinaryRetry: true},
		{name: "a check of a verifying child of a root past its linger whose tree has no saved close", rootPastItsLinger: true, noSavedClose: true,
			wantLingerCloseRow: true},
		{name: "a check of an implementing child of a root past its linger whose tree has no saved close", rootPastItsLinger: true, implementingChild: true,
			noSavedClose: true, wantLingerCloseRow: true},
		{name: "a check whose wake comes due before the boot", wakeBeforeTheBoot: true},
		{name: "a check with no bound", noBound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckRig(t)
			root, child := lookBootRoot(), verifyingLookBootChild()
			if tc.rootPastItsLinger {
				until := lookBootWoken
				root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, record.DoneStatus, record.DoneStatus, &until
			}
			if tc.implementingChild {
				child.Phase, child.Status, child.DispatchStatus = phase.Implementing, PhaseStatus(phase.Implementing), PhaseStatus(phase.Implementing)
			}
			wake := lookBootWoken.Add(2 * time.Hour)
			check := lookBootCheck()
			if !tc.noBound {
				check.BoundAt = check.OpenedAt.Add(earlierReleaseBound)
			}
			check.LookOpen, check.WakeAt = false, &wake
			if check.BoundAt.After(check.OpenedAt) == tc.noBound || check.Looks != 2 {
				t.Fatalf("premise: the seeded check %+v is not open at look 2 with a bound %t", check, !tc.noBound)
			}
			wantOutcome := record.CheckNotRun
			if tc.checkClosedBeforeTheBoot {
				passed := lookBootWoken
				check.ClosedAt, check.Outcome, wantOutcome = &passed, record.CheckRecorded, record.CheckRecorded
			}
			rig.clock.now = lookBootWoken.Add(time.Hour)
			seedAt(t, rig.pool, root, root.Phase)
			seedAt(t, rig.pool, child, child.Phase)
			putProductionCheck(t, rig.pool, check)
			queueEarlierReleaseRows(t, rig, check)
			lingerClosesBefore := 0
			ended, retroDue := rig.clock.now.Add(-30*time.Minute), rig.clock.now.Add(30*time.Minute)
			closeAt := check.BoundAt
			if tc.ordinaryRetry {
				closeAt = rig.clock.now.Add(10 * time.Minute)
			}
			if tc.rootPastItsLinger {
				waited := fmt.Sprintf("apply linger expiration for %s: tree %s lingers past its deadline; member %s's production check is open", root.Key, root.Key, child.Key)
				if tc.ordinaryRetry {
					waited = fmt.Sprintf("apply linger expiration for %s: read the open retros of tree %s: conn closed", root.Key, root.Key)
				}
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					if !tc.noSavedClose {
						if err := rig.engine.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation}, closeAt); err != nil {
							return err
						}
					}
					return rig.engine.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation, RetrosEnded: &ended}, retroDue)
				})
				if _, err := rig.pool.Exec(t.Context(), `update outbox set attempts = 1, last_error = $2 where issue = $1 and kind = $3 and payload->'retrosEnded' is null`,
					root.Key, waited, string(record.OutboxKindLingerClose)); err != nil {
					t.Fatalf("store the last error of %s's put-off close: %v", root.Key, err)
				}
				lingerClosesBefore = 2
				if tc.noSavedClose {
					lingerClosesBefore = 1
				}
			}
			if got := issueOutboxOf(t, rig.pool, root.Key, string(record.OutboxKindLingerClose)); len(got) != lingerClosesBefore {
				t.Fatalf("premise: linger_close rows of %s before the boot = %+v, want %d: where the root is past its linger, the one an earlier release put off to the check's bound (or an ordinary retry) and a retro's",
					root.Key, got, lingerClosesBefore)
			}

			if tc.wakeBeforeTheBoot {
				rig.clock.now = wake
				rig.apply("wake-before-boot", intake.CheckWakeDue{Issue: child.Key, Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: wake,
					Reason: "production does not carry merge-43 yet"})
				if got := productionCheck(t, rig.pool, child.Key); got == nil || got.Open() || got.Outcome != record.CheckNotRun || got.Looks != check.Looks {
					t.Fatalf("the check after its wake before the boot = %+v, want it closed as not run at look %d: such a check starts no further look", got, check.Looks)
				}
				if starts := lookStarts(t, rig.pool, child.Key); len(starts) != 0 {
					t.Fatalf("look starts after the wake before the boot = %+v, want none", starts)
				}
			}

			bootAt := rig.clock.now
			if result := rig.apply("boot", intake.DaemonBooted{Boot: 1}); result.Refusal != nil {
				t.Fatalf("the boot = %+v, want it applied", result.Refusal)
			}
			closed := productionCheck(t, rig.pool, child.Key)
			if closed == nil || closed.Open() || closed.Outcome != wantOutcome || closed.LookOpen || closed.Looks != check.Looks {
				t.Fatalf("the check after the boot = %+v, want it closed as %s at look %d", closed, wantOutcome, check.Looks)
			}
			lingerCloses := issueOutboxOf(t, rig.pool, root.Key, string(record.OutboxKindLingerClose))
			due := slices.ContainsFunc(lingerCloses, func(row outboxRow) bool {
				return !strings.Contains(string(row.payload), "retrosEnded") && !row.nextAt.After(bootAt)
			})
			if due != tc.wantLingerCloseRow {
				t.Fatalf("linger_close rows of %s after the boot = %+v, want one due at the boot %s = %t: a tree past its linger closes again once no check is open",
					root.Key, lingerCloses, bootAt, tc.wantLingerCloseRow)
			}
			plain, wantPlain := 0, 0
			for _, row := range lingerCloses {
				if !strings.Contains(string(row.payload), "retrosEnded") {
					plain++
				}
			}
			if tc.rootPastItsLinger {
				wantPlain = 1
			}
			if plain != wantPlain {
				t.Fatalf("linger_close rows of %s after the boot = %+v, want %d close of the tree at its generation: the boot queues no second close beside a saved one, since the two share an event",
					root.Key, lingerCloses, wantPlain)
			}
			if tc.ordinaryRetry && !slices.ContainsFunc(lingerCloses, func(row outboxRow) bool {
				return !strings.Contains(string(row.payload), "retrosEnded") && row.nextAt.Equal(closeAt)
			}) {
				t.Fatalf("linger_close rows of %s after the boot = %+v, want the ordinary retry still at %s: the boot makes due only a close an earlier release put off to a check's bound",
					root.Key, lingerCloses, closeAt)
			}
			retroPutOff := slices.ContainsFunc(lingerCloses, func(row outboxRow) bool {
				return strings.Contains(string(row.payload), "retrosEnded") && row.nextAt.Equal(retroDue)
			})
			if retroPutOff != tc.rootPastItsLinger {
				t.Fatalf("linger_close rows of %s after the boot = %+v, want the retro's close still put off to %s = %t: the boot makes due no close a retro put off",
					root.Key, lingerCloses, retroDue, tc.rootPastItsLinger)
			}

			applyEarlierReleaseRows(rig, "earlier", check)
			if starts := lookStarts(t, rig.pool, child.Key); len(starts) != 0 {
				t.Fatalf("look starts after the earlier release's wake and bound = %+v, want none", starts)
			}
			if after := productionCheck(t, rig.pool, child.Key); after == nil || after.Open() || after.Outcome != wantOutcome || after.Looks != check.Looks {
				t.Fatalf("the check after the earlier release's wake and bound = %+v, want it still closed as %s at look %d", after, wantOutcome, check.Looks)
			}
		})
	}
}

// roleLessCheck is a check whose look's worker cannot be named, as a stored check with no role's:
// its look's task cannot be retired.
func roleLessCheck() record.ProductionCheck {
	check := lookBootCheck()
	check.OpenedAt, check.Number, check.MergeSHA, check.Role = check.OpenedAt.Add(time.Minute), 44, "merge-44", ""
	check.BoundAt = check.OpenedAt.Add(earlierReleaseBound)
	return check
}

func assertRetirementFailureLogged(t *testing.T, rig checkRig, check record.ProductionCheck) {
	t.Helper()
	if logged := rig.logged.String(); !strings.Contains(logged, "stays with its claim, since its retirement failed") ||
		!strings.Contains(logged, "is not a role") {
		t.Fatalf("the engine's log = %q, want the failed retirement of %s's look logged with its error", logged, check.MergeSHA)
	}
}

// A check whose look's task cannot be retired still closes as not run at the boot, beside the
// project's other checks; the failed retirement is logged.
func TestACheckWhoseLookCannotBeRetiredClosesAtTheBootBesideTheOthers(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	root, child := lookBootRoot(), verifyingLookBootChild()
	seedAt(t, rig.pool, root, root.Phase)
	seedAt(t, rig.pool, child, child.Phase)
	closes := lookBootCheck()
	closes.BoundAt = closes.OpenedAt.Add(earlierReleaseBound)
	roleLess := roleLessCheck()
	putProductionCheck(t, rig.pool, closes)
	putProductionCheck(t, rig.pool, roleLess)
	rig.clock.now = lookBootWoken.Add(time.Hour)

	bootAfterTheUpdate(t, rig)
	got := checksOfIssue(t, rig.pool, child.Key)
	if len(got) != 2 {
		t.Fatalf("the checks of %s after the boot = %+v, want the two seeded", child.Key, got)
	}
	for _, check := range got {
		if check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen {
			t.Fatalf("the check of %s after the boot = %+v, want it closed as not run", check.MergeSHA, check)
		}
	}
	assertRetirementFailureLogged(t, rig, roleLess)
}

// checksOfIssueFail fails the read of one issue's open checks, as a database error would.
type checksOfIssueFail struct {
	record.Store
	issue string
}

func (s checksOfIssueFail) OpenProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]record.ProductionCheck, error) {
	if issue == s.issue {
		return nil, fmt.Errorf("read the open checks of %s: the test fails it", issue)
	}
	return s.Store.OpenProductionChecksOfIssue(ctx, tx, issue)
}

// A check whose close fails at the boot stays open and is logged, and the boot still applies and
// closes the project's other checks.
func TestACheckWhoseCloseFailsAtTheBootStaysOpenAndTheBootClosesTheOthers(t *testing.T) {
	t.Parallel()
	const failing = "LEGION-210"
	rig := newCheckRig(t)
	rig.engine = New(checksOfIssueFail{Store: record.NewStore(), issue: failing}, rig.engine.cfg, rig.engine.log, testCore)
	rig.apply = applyFacts(t, rig.pool, rig.engine)
	root, child := lookBootRoot(), verifyingLookBootChild()
	other := verifyingLookBootChild()
	other.Key, other.Title = failing, "another child"
	for _, issue := range []record.Issue{root, child, other} {
		seedAt(t, rig.pool, issue, issue.Phase)
	}
	closes := lookBootCheck()
	closes.BoundAt = closes.OpenedAt.Add(earlierReleaseBound)
	fails := roleLessCheck()
	fails.Issue, fails.Role = failing, claim.RoleTester
	putProductionCheck(t, rig.pool, closes)
	putProductionCheck(t, rig.pool, fails)
	rig.clock.now = lookBootWoken.Add(time.Hour)

	bootAfterTheUpdate(t, rig)
	if check := productionCheck(t, rig.pool, child.Key); check == nil || check.Open() || check.Outcome != record.CheckNotRun {
		t.Fatalf("the check of %s after the boot = %+v, want it closed as not run", child.Key, check)
	}
	if check := productionCheck(t, rig.pool, failing); check == nil || !check.Open() {
		t.Fatalf("the check of %s after the boot = %+v, want it left open: its close failed and rolled back", failing, check)
	}
	if logged := rig.logged.String(); !strings.Contains(logged, "the boot leaves open a production check") || !strings.Contains(logged, "the test fails it") {
		t.Fatalf("the engine's log = %q, want the failed close of %s's check logged with its error", logged, failing)
	}
}

// The boot closes the check of an issue that is still verifying and ends no claim of its team: it
// retires the look's task alone, so the team's other work and Dispatch tasks stay.
func TestTheBootClosesAVerifyingIssuesCheckAndEndsNoClaimOfItsTeam(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	root, child := lookBootRoot(), verifyingLookBootChild()
	seedAt(t, rig.pool, root, root.Phase)
	seedAt(t, rig.pool, child, child.Phase)
	check := lookBootCheck()
	check.BoundAt = check.OpenedAt.Add(earlierReleaseBound)
	putProductionCheck(t, rig.pool, check)
	rig.clock.now = lookBootWoken.Add(time.Hour)

	bootAfterTheUpdate(t, rig)
	if closed := productionCheck(t, rig.pool, child.Key); closed == nil || closed.Open() || closed.Outcome != record.CheckNotRun {
		t.Fatalf("the check after the boot = %+v, want it closed as not run", closed)
	}
	if closes := superviseRequests(t, rig.pool, "issue_close"); len(closes) != 0 {
		t.Fatalf("issue_close rows after the boot = %v, want none: an issue_close of the checker releases every Dispatch task its team runs", closes)
	}
	retired := superviseRowsOf(t, rig.pool, child.Key, "retire_look")
	if len(retired) != 1 || retired[0].Role != claim.RoleTester || retired[0].CheckLook != check.Looks || !retired[0].CheckOpenedAt.Equal(check.OpenedAt) {
		t.Fatalf("retire_look rows after the boot = %+v, want the tester's look %d of the check alone", retired, check.Looks)
	}
	if got := storedIssue(t, rig.pool, child.Key); got.Phase != phase.Verifying {
		t.Fatalf("%s after the boot stands in %s, want verifying", child.Key, got.Phase)
	}
}

// The done of an issue closes its open check whose look's task cannot be retired, and the issue
// leaves: the failed retirement is logged and holds nothing.
func TestADoneClosesTheIssueWhoseChecksLookCannotBeRetired(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	root, child := lookBootRoot(), verifyingLookBootChild()
	seedAt(t, rig.pool, root, root.Phase)
	seedAt(t, rig.pool, child, child.Phase)
	roleLess := roleLessCheck()
	putProductionCheck(t, rig.pool, roleLess)
	rig.clock.now = lookBootWoken.Add(time.Hour)

	rig.apply("child-done", intake.DispatchIssue{Key: child.Key, Seq: 3, Type: "issue.closed", Status: record.DoneStatus, Title: child.Title,
		Parent: root.Key, Rank: child.Rank})
	if got := storedIssue(t, rig.pool, child.Key); got.Status != record.DoneStatus || got.Phase != phase.Done {
		t.Fatalf("%s after its done = %s (%s), want done", child.Key, got.Phase, got.Status)
	}
	if check := productionCheck(t, rig.pool, child.Key); check == nil || check.Open() || check.Outcome != record.CheckNotRun {
		t.Fatalf("the check after the done = %+v, want it closed as not run", check)
	}
	assertRetirementFailureLogged(t, rig, roleLess)
}

// The linger's expiry closes the tree with an open check whose look's task cannot be retired, and
// closes that check as not run.
func TestTheLingersExpiryClosesATreeWhoseChecksLookCannotBeRetired(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	root := record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION", Title: "root",
		Phase: phase.Merging, Generation: 7, Status: "retro", Rank: "U", LastDispatchSeq: 1}
	seedAt(t, rig.pool, root, phase.Merging)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitRoot, Repo: waitRepo, Number: 42, Branch: "legion/" + waitRoot,
		HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
	rig.apply("root-closed", intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	if closed := storedIssue(t, rig.pool, waitRoot); closed.LingerUntil == nil {
		t.Fatalf("premise: the root after its close = %+v, want it lingering", closed)
	}
	rig.clock.now = checkOpened.Add(time.Minute)
	opened := rig.clock.now
	roleLess := record.ProductionCheck{Issue: waitRoot, Project: "LEGION", Tree: waitRoot, Repo: waitRepo, Number: 42, MergeSHA: "merge",
		OpenedAt: opened, BoundAt: opened.Add(earlierReleaseBound), Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: wakeMerge, LastWakeDetail: "merge", LastWakeAt: &opened, OpenedGeneration: 7}
	putProductionCheck(t, rig.pool, roleLess)

	rig.clock.now = checkOpened.Add(time.Hour)
	expiry := intake.LingerExpired{Issue: waitRoot, Generation: 7}
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(rig.pool), "outbox", "linger:LEGION-208:7", expiry, rig.engine, admissionStub{}); err != nil {
		t.Fatalf("the linger's expiry with a check whose look cannot be retired = %v, want the tree closed", err)
	}
	if got := superviseRequests(t, rig.pool, "tree_close"); len(got) == 0 {
		t.Fatalf("tree_close rows = %v, want the tree's claims closed", got)
	}
	if check := productionCheck(t, rig.pool, waitRoot); check == nil || check.Open() || check.Outcome != record.CheckNotRun {
		t.Fatalf("the root's check after the tree's close = %+v, want it closed as not run", check)
	}
	assertRetirementFailureLogged(t, rig, roleLess)
}

// INFRA-8427: an issue whose Verification checks each stand passed, none waiting for production,
// took eleven merges, and an earlier release opened a check with a bound for each. The merge opens no
// check now, and the boot closes each check that earlier release opened.
func TestNoMergeOfAnIssueWhoseChecksStandPassedOpensACheckAndTheBootClosesEachEarlierOne(t *testing.T) {
	t.Parallel()
	const merges = 11
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, lookBootRoot())
	ci := func(block dispatch.CheckBlock) dispatch.CheckBlock {
		block.CICheck = "deploy"
		return block
	}
	nine := []dispatch.CheckBlock{
		ownCheck("c-before-1", dispatch.CheckBeforeMerge, ownCheckPassed),
		ownCheck("c-before-2", dispatch.CheckBeforeMerge, ownCheckPassed),
		ownCheck("c-after-1", dispatch.CheckAfterMerge, ownCheckPassed),
		ownCheck("c-after-2", dispatch.CheckAfterMerge, ownCheckPassed),
		ownCheck("c-after-3", dispatch.CheckAfterMerge, ownCheckPassed),
		ownCheck("c-branch-1", dispatch.CheckDefaultBranch, ownCheckPassed),
		ownCheck("c-branch-2", dispatch.CheckDefaultBranch, ownCheckPassed),
		ci(ownCheck("c-after-ci-1", dispatch.CheckAfterMerge, ownCheckPassed)),
		ci(ownCheck("c-after-ci-2", dispatch.CheckAfterMerge, ownCheckPassed)),
	}
	putLookBootCheckRead(t, rig.pool, record.Issue{Key: waitChild, Generation: 7}, "", nine)

	takeMergeOf(t, rig, waitChild, 43, "merge-43")
	if got := checksOfIssue(t, rig.pool, waitChild); len(got) != 0 {
		t.Fatalf("the checks of %s after its merge = %+v, want none: the daemon opens no production check", waitChild, got)
	}
	if starts := lookStarts(t, rig.pool, waitChild); len(starts) != 0 {
		t.Fatalf("look starts after the merge = %+v, want none", starts)
	}
	if bounds := outboxKindCount(t, rig.pool, waitChild, record.OutboxKindCheckBound); bounds != 0 {
		t.Fatalf("check_bound rows after the merge = %d, want none", bounds)
	}

	earlier := make([]record.ProductionCheck, 0, merges)
	for i := range merges {
		opened := checkOpened.Add(time.Duration(i-merges) * time.Hour)
		wake := checkOpened.Add(time.Duration(i+1) * time.Hour)
		number := 43 + i
		check := record.ProductionCheck{Issue: waitChild, Project: "LEGION", Tree: waitRoot, Repo: waitRepo, Number: number, MergeSHA: fmt.Sprintf("merge-%d", number),
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(earlierReleaseBound), Looks: 1, WakeAt: &wake, LookWakeAt: &opened,
			LastWakeKind: wakeMerge, LastWakeDetail: fmt.Sprintf("merge-%d", number), LastWakeAt: &opened, OpenedGeneration: 7}
		putProductionCheck(t, rig.pool, check)
		queueEarlierReleaseRows(t, rig, check)
		earlier = append(earlier, check)
	}
	if got := checksOfIssue(t, rig.pool, waitChild); len(got) != merges {
		t.Fatalf("premise: the checks an earlier release opened = %+v, want %d", got, merges)
	}

	if result := rig.apply("boot", intake.DaemonBooted{Boot: 1}); result.Refusal != nil {
		t.Fatalf("the boot = %+v, want it applied", result.Refusal)
	}
	assertClosedNotRun := func(after string) {
		t.Helper()
		got := checksOfIssue(t, rig.pool, waitChild)
		if len(got) != merges {
			t.Fatalf("the checks of %s after %s = %+v, want the %d an earlier release opened", waitChild, after, got, merges)
		}
		for _, check := range got {
			if check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen || check.Looks != 1 {
				t.Fatalf("check %+v after %s, want it closed as not run at look 1", check, after)
			}
		}
	}
	assertClosedNotRun("the boot")

	for i, check := range earlier {
		applyEarlierReleaseRows(rig, fmt.Sprintf("earlier-%d", i), check)
	}
	if starts := lookStarts(t, rig.pool, waitChild); len(starts) != 0 {
		t.Fatalf("look starts after the earlier release's wakes and bounds = %+v, want none", starts)
	}
	assertClosedNotRun("the earlier release's wakes and bounds")
}

// The root's done starts its linger beside a verifying child whose open check's worker cannot be
// named, as a stored check with no role's: the check keeps no worker, and the root's close does not
// stop on it.
func TestARootsDoneLingersBesideAChildsCheckWhoseWorkerCannotBeNamed(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	root := record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION", Title: "root",
		Phase: phase.Merging, Generation: 7, Status: "retro", Rank: "U", LastDispatchSeq: 1}
	child := verifyingLookBootChild()
	seedAt(t, rig.pool, root, phase.Merging)
	seedAt(t, rig.pool, child, child.Phase)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitRoot, Repo: waitRepo, Number: 42, Branch: "legion/" + waitRoot,
		HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
	roleLess := roleLessCheck()
	putProductionCheck(t, rig.pool, roleLess)
	rig.clock.now = lookBootWoken.Add(time.Hour)

	closed := intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"}
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(rig.pool), "dispatch", "root-done", closed, rig.engine, admissionStub{}); err != nil {
		t.Fatalf("the root's done beside a child's check whose worker cannot be named = %v, want the tree to linger", err)
	}
	if got := storedIssue(t, rig.pool, waitRoot); got.LingerUntil == nil || got.Status != record.DoneStatus {
		t.Fatalf("the root after its done = %+v, want it done and lingering", got)
	}
}

// The boot closes the last check of a verifying child that the parked root's linger left running,
// and queues no suspension of the child's pod: a suspension releases every Dispatch task the child's
// team holds, and the park spared the child.
func TestTheBootClosesTheLastCheckOfAChildTheRootsParkSparedAndSuspendsNoPod(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	until := lookBootWoken.Add(24 * time.Hour)
	root, child := lookBootRoot(), verifyingLookBootChild()
	root.Status, root.DispatchStatus, root.StoppedBy, root.LingerUntil = "backlog", "backlog", "person", &until
	seedAt(t, rig.pool, root, root.Phase)
	seedAt(t, rig.pool, child, child.Phase)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.SpareThroughLinger(t.Context(), tx, root, []string{child.Key}) })
	if !record.LingerHolds(root) {
		t.Fatalf("premise: the root %+v does not hold its linger", root)
	}
	check := lookBootCheck()
	check.BoundAt = check.OpenedAt.Add(earlierReleaseBound)
	putProductionCheck(t, rig.pool, check)
	rig.clock.now = lookBootWoken.Add(time.Hour)

	bootAfterTheUpdate(t, rig)
	if closed := productionCheck(t, rig.pool, child.Key); closed == nil || closed.Open() || closed.Outcome != record.CheckNotRun {
		t.Fatalf("the check after the boot = %+v, want it closed as not run", closed)
	}
	if got := issueSuspensions(t, rig.pool, child.Key); len(got) != 0 {
		t.Fatalf("suspensions of %s after the boot = %+v, want none: the park spared it, and a suspension releases its team's Dispatch tasks", child.Key, got)
	}
	if closes := superviseRequests(t, rig.pool, "issue_close"); len(closes) != 0 {
		t.Fatalf("issue_close rows after the boot = %v, want none", closes)
	}
}
