package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEachRowOfACheckActsOnTheCheckItNames(t *testing.T) {
	t.Parallel()
	type run func(*testing.T, *waitRig, record.ProductionCheck, record.ProductionCheck)
	end := func(rig *waitRig, first record.ProductionCheck) {
		rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Verdict: "pending", Summary: "the deploy has not carried the merge"})
	}
	unchanged := func(t *testing.T, rig *waitRig, second record.ProductionCheck) {
		t.Helper()
		if got := readNamedCheck(t, rig, second); !reflect.DeepEqual(got, second) {
			t.Fatalf("the second check changed: %+v -> %+v", second, got)
		}
	}
	started := func(last bool) run {
		return func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
			got := readNamedCheck(t, rig, first)
			if !got.Open() || !got.LookOpen || got.Looks != 2 || got.Last != last {
				t.Fatalf("first check = %+v, want look 2 open with Last=%t", got, last)
			}
			starts := superviseRowsOf(t, rig.pool, waitRoot, "start")
			if start := starts[len(starts)-1]; start.CheckLook != 2 || !start.CheckOpenedAt.Equal(first.OpenedAt) {
				t.Fatalf("start = %+v, want the first check's second look", start)
			}
			unchanged(t, rig, second)
		}
	}
	closed := func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
		for _, check := range []record.ProductionCheck{first, second} {
			if got := readNamedCheck(t, rig, check); got.Open() || got.Outcome != record.CheckNotRun {
				t.Fatalf("old check = %+v, want it retained as not_run", got)
			}
		}
	}
	for _, tc := range []struct {
		name      string
		act, want run
	}{
		{"held start",
			func(_ *testing.T, rig *waitRig, first, _ record.ProductionCheck) {
				rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Cause: heldStartCause})
			},
			func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				if got := readNamedCheck(t, rig, first); got.LookOpen || !got.Open() || got.WakeAt != nil {
					t.Fatalf("first check after its held start = %+v", got)
				}
				row := onlyWake(t, rig.pool, waitRoot)
				if wake := decodeWake(t, row); !row.nextAt.Equal(rig.now.Add(CheckLookBound)) || !wake.RecheckHold || wake.Look != 1 || !wake.OpenedAt.Equal(first.OpenedAt) {
					t.Fatalf("the check_wake row = %+v due %s, want the first check's hold recheck due at %s", wake, row.nextAt, rig.now.Add(CheckLookBound))
				}
				if got := rig.controllerNotices(waitRoot, string(record.ProductionCheckHeldNotice)); got != 1 {
					t.Fatalf("%s controller notices = %d, want one", record.ProductionCheckHeldNotice, got)
				}
				unchanged(t, rig, second)
			}},
		{"check_wake and start",
			func(t *testing.T, rig *waitRig, first, _ record.ProductionCheck) {
				end(rig, first)
				check := readNamedCheck(t, rig, first)
				if check.WakeAt == nil {
					t.Fatal("the first check did not name a wake")
				}
				rig.now = *check.WakeAt
				rig.fact(intake.CheckWakeDue{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, WakeAt: *check.WakeAt})
			}, started(false)},
		{"check_bound",
			func(_ *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				end(rig, first)
				rig.now = second.BoundAt.Add(time.Hour)
				rig.fact(intake.CheckBound{Issue: waitRoot, OpenedAt: first.OpenedAt})
			}, started(true)},
		{"report",
			func(t *testing.T, rig *waitRig, first, _ record.ProductionCheck) {
				if answer := rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Verdict: "pass"}); answer.Refusal != nil {
					t.Fatal(answer.Refusal)
				}
			},
			func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				if got := readNamedCheck(t, rig, first); got.Open() || got.Outcome != record.CheckRecorded {
					t.Fatalf("first check after its pass = %+v", got)
				}
				if rig.rows(waitRoot, "issue_suspend") != 0 {
					t.Fatal("the first pass suspended the issue while the second look was open")
				}
				unchanged(t, rig, second)
			}},
		{"leave",
			func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				rig.seedChild(waitChild, phase.Done, "done")
				child := rig.issue(waitChild)
				second.Number = 44
				seedPR(t, rig.pool, record.PullRequest{Issue: child.Key, Repo: waitRepo, Number: second.Number,
					Branch: "legion/" + child.Key, Base: "main", State: record.PullRequestMerged, MergeSHA: second.MergeSHA})
				first.Issue, second.Issue = child.Key, child.Key
				second.ClosedAt, second.Outcome, second.LookOpen = &rig.now, record.CheckRecorded, false
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					if err := records.PutProductionCheck(t.Context(), tx, first); err != nil {
						return err
					}
					return records.PutProductionCheck(t.Context(), tx, second)
				})
				leave := func() {
					factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
						return rig.engine.leave(ctx, tx, child, "done", "a test")
					})
				}
				leave()
				if got := rig.rows(child.Key, "issue_suspend"); got != 0 {
					t.Fatalf("leave with the earlier check open queued %d pod suspensions, want none", got)
				}
				first.ClosedAt, first.Outcome, first.LookOpen = &rig.now, record.CheckRecorded, false
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().PutProductionCheck(t.Context(), tx, first)
				})
				leave()
			},
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				if got := rig.rows(waitChild, "issue_suspend"); got != 1 {
					t.Fatalf("leave with both checks closed queued %d pod suspensions, want one", got)
				}
			}},
		{"re-entry",
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				root := rig.issue(waitRoot)
				root.Key, root.Tree, root.Phase, root.Status = waitChild, waitChild, phase.Implementing, "in_progress"
				seedIssue(t, rig.pool, root)
				seedTreeLifecycle(t, rig.pool, root.Key)
				child := rig.issue(waitRoot)
				child.Tree, child.Parent = root.Key, &root.Key
				seedIssue(t, rig.pool, child)
				todo := intake.DispatchIssue{Key: child.Key, Parent: root.Key, Type: "issue.updated",
					Status: "todo", Title: child.Title, Rank: child.Rank, Seq: 2, PersonActor: "alice"}
				apply := func() {
					factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
						return rig.engine.ReenterChild(ctx, tx, child, todo)
					})
				}
				apply()
				if got := rig.issue(child.Key); got.Generation != child.Generation {
					t.Fatalf("a todo without a proven move readmitted the child at generation %d, want %d", got.Generation, child.Generation)
				}
				if got := superviseRowsOf(t, rig.pool, child.Key, "retire_look"); len(got) != 0 {
					t.Fatalf("a todo without a proven move retired check looks: %+v", got)
				}
				todo.StatusChanged, todo.StatusMoveSeq = true, todo.Seq
				apply()
				if got := rig.issue(child.Key); got.Generation != child.Generation+1 || got.ReadmittedSeq != todo.Seq {
					t.Fatalf("the child's proven todo left generation %d and readmitted sequence %d, want %d and %d",
						got.Generation, got.ReadmittedSeq, child.Generation+1, todo.Seq)
				}
			}, func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				retired := superviseRowsOf(t, rig.pool, waitRoot, "retire_look")
				for _, check := range []record.ProductionCheck{first, second} {
					unchanged(t, rig, check)
					if !slices.ContainsFunc(retired, func(row record.SuperviseRequest) bool {
						return row.CheckOpenedAt.Equal(check.OpenedAt) && row.CheckLook == check.Looks
					}) {
						t.Errorf("re-entry did not retire the task of check %s", check.OpenedAt)
					}
				}
			}},
		{"Dispatch reopens a verified root",
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				verified := rig.now
				mustTake(t, "the verified close", rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2,
					Type: "issue.closed", Status: record.DoneStatus, ResolvedRepo: waitRepo,
					Title: "root", Rank: "U", VerifiedCloseAt: &verified}))
				issue := rig.issue(waitRoot)
				if issue.ClosedOnChecksAt == nil {
					t.Fatal("the dispatched verified close was not recorded")
				}
				request := RequestOf(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo"})
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					started, err := rig.engine.StartRequestedChange(ctx, tx, waitRoot, request, ChangePlace{})
					if err == nil && (started == nil || started.Generation != issue.Generation+1 || started.NextChange != started.Generation) {
						t.Errorf("the requested change started %+v, want generation %d", started, issue.Generation+1)
					}
					return err
				})
			}, closed},
		{"new generation",
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				issue := rig.issue(waitRoot)
				issue.Generation++
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					return rig.engine.openCheck(ctx, tx, issue, record.Merge{Number: 43, SHA: "next", Repo: waitRepo}, false)
				})
			}, closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, first, second := twoMergeChecks(t, phase.Done, "done")
			tc.act(t, rig, first, second)
			tc.want(t, rig, first, second)
		})
	}
}

func TestTheLastActiveLookKeepsItsRoleLiveIfAnotherCheckStillNeedsIt(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Done, phase.Verifying} {
		for _, verdict := range []string{"pass", "fail"} {
			t.Run(string(at)+"/"+verdict, func(t *testing.T) {
				status := PhaseStatus(at)
				rig, first, second := twoMergeChecks(t, at, status)
				rig.fact(intake.CheckReport{Issue: waitRoot, OpenedAt: first.OpenedAt, Look: 1, Verdict: "pending", Summary: "waiting for deployment"})
				pending := readNamedCheck(t, rig, first)
				rig.fact(intake.CheckReport{Issue: waitRoot, OpenedAt: second.OpenedAt, Look: 1, Verdict: verdict, Summary: "the second merge was checked"})
				if got := superviseRowsOf(t, rig.pool, waitRoot, "end_session"); len(got) != 0 {
					t.Fatalf("suspensions after last active look %s = %+v, want the pending checker's live session kept", verdict, got)
				}
				if got := rig.rows(waitRoot, "issue_suspend"); got != 0 {
					t.Fatalf("issue suspend rows = %d, want ordinary idle release to decide the pod", got)
				}
				if got := readNamedCheck(t, rig, first); !reflect.DeepEqual(got, pending) {
					t.Fatalf("closing the second check changed the pending first check: %+v -> %+v", pending, got)
				}
			})
		}
	}
}

func TestADroppedWakeOfOneCheckLeavesTheOtherChecksWakes(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Done, "done")
	for _, check := range []record.ProductionCheck{first, second} {
		wake := check.OpenedAt.Add(time.Hour)
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			for _, at := range []time.Time{{}, wake} {
				payload := record.CheckWakeDue{OpenedAt: check.OpenedAt, Look: 1, WakeAt: at, Reason: "queued retry"}
				if err := rig.engine.enqueueAt(t.Context(), tx, waitRoot, payload, wake); err != nil {
					return err
				}
			}
			return nil
		})
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.NewStore().DropUnfencedCheckWakes(t.Context(), tx, first) })
	rows := issueOutboxOf(t, rig.pool, waitRoot, "check_wake")
	if len(rows) != 3 {
		t.Fatalf("wakes after drop = %d, want three", len(rows))
	}
	for _, row := range rows {
		var wake record.CheckWakeDue
		if err := json.Unmarshal(row.payload, &wake); err != nil {
			t.Fatal(err)
		}
		if wake.OpenedAt.Equal(first.OpenedAt) && wake.WakeAt.IsZero() {
			t.Fatalf("the named check's unfenced wake survived: %+v", wake)
		}
	}
}

func TestAFailedClaimCountsAgainstTheCheckItWorked(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Done, "done")
	fact := failedClaim(waitRoot, claim.RoleTester)
	fact.OpenedAt = first.OpenedAt
	rig.fact(fact)
	got, other := readNamedCheck(t, rig, first), readNamedCheck(t, rig, second)
	if got.LookOpen || got.FailedLooks != 1 || !got.Open() || !reflect.DeepEqual(other, second) {
		t.Fatalf("after named failure: first = %+v, second = %+v, want only the first to back off", got, other)
	}
	fact.OpenedAt = time.Time{}
	rig.fact(fact)
	if after := readNamedCheck(t, rig, first); !reflect.DeepEqual(after, got) {
		t.Fatalf("legacy failure changed the first check: %+v -> %+v", got, after)
	}
	if after := readNamedCheck(t, rig, second); after.LookOpen || after.FailedLooks != 1 {
		t.Fatalf("legacy failure left the newest check %+v, want its look ended and counted", after)
	}
}

func TestAFailedClaimCountsAgainstItsPendingLookBeforeTheTurnStarts(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Verifying, "testing")
	first.Generation--
	closedAt := rig.now
	first.ClosedAt, first.LookOpen, first.Outcome = &closedAt, false, record.CheckNotRun
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(t.Context(), tx, first)
	})
	first = readNamedCheck(t, rig, first)
	previous := supervise.CheckLook{Look: first.Looks, OpenedAt: first.OpenedAt}
	pending := supervise.CheckLook{Look: second.Looks, OpenedAt: second.OpenedAt}
	failure := failedClaim(waitRoot, claim.RoleTester)
	c := supervise.Claim{Issue: waitRoot, Role: claim.RoleTester, State: supervise.StateFailed,
		ServingCheckLook: previous, Pending: &supervise.Delivery{CheckLook: pending, Generation: second.Generation},
		Failure: "could not start the check", FailureCause: failure.Cause, Budgets: failure.Budgets}
	if got := c.ServingCheck(); got != previous {
		t.Fatalf("claim serves %+v, want the stored look until the pending task starts", got)
	}
	rig.fact(intake.ClaimFailedOf(c, failure.Limits))
	if got := readNamedCheck(t, rig, second); got.FailedLooks != 1 || got.LookOpen || !got.Open() {
		t.Fatalf("pending check after claim failure: failedLooks=%d lookOpen=%t open=%t, want one failure and its look ended", got.FailedLooks, got.LookOpen, got.Open())
	}
	if got := readNamedCheck(t, rig, first); !reflect.DeepEqual(got, first) {
		t.Fatalf("old check changed: %+v -> %+v", first, got)
	}
}

func TestAFailedClaimWithAPendingTaskOfNoLookCountsAgainstTheCheckItServed(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Done, phase.Verifying} {
		status := PhaseStatus(at)
		for _, tc := range []struct {
			name    string
			pending func(second record.ProductionCheck) *supervise.Delivery
			ownLook bool
		}{
			{name: "a phase task", pending: func(second record.ProductionCheck) *supervise.Delivery {
				return &supervise.Delivery{Phase: phase.Testing, Generation: second.Generation, Entry: 1}
			}},
			{name: "an operator's task", pending: func(record.ProductionCheck) *supervise.Delivery {
				return &supervise.Delivery{ID: "operator-task", Task: "Read the deploy log."}
			}},
			{name: "an unread look of the newer check", ownLook: true, pending: func(second record.ProductionCheck) *supervise.Delivery {
				return &supervise.Delivery{CheckLook: supervise.CheckLook{Look: second.Looks, OpenedAt: second.OpenedAt}, Generation: second.Generation}
			}},
		} {
			t.Run(string(at)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig, first, second := twoMergeChecks(t, at, status)
				failure := failedClaim(waitRoot, claim.RoleTester)
				c := supervise.Claim{Issue: waitRoot, Role: claim.RoleTester, State: supervise.StateFailed,
					ServingCheckLook: supervise.CheckLook{Look: first.Looks, OpenedAt: first.OpenedAt}, Pending: tc.pending(second),
					Failure: "could not start the task", FailureCause: failure.Cause, Budgets: failure.Budgets}
				rig.fact(intake.ClaimFailedOf(c, failure.Limits))
				charged, other := first, second
				if tc.ownLook {
					charged, other = second, first
				}
				if got := readNamedCheck(t, rig, charged); got.FailedLooks != 1 || got.LookOpen || !got.Open() {
					t.Fatalf("the check the failure names after it: failedLooks=%d lookOpen=%t open=%t, want one failure and its look ended",
						got.FailedLooks, got.LookOpen, got.Open())
				}
				if got := readNamedCheck(t, rig, other); !reflect.DeepEqual(got, other) {
					t.Fatalf("the failure changed the other check: %+v -> %+v", other, got)
				}
			})
		}
	}
}

func TestAFailedClaimNamingALookThatNoLongerHoldsChargesNoCheck(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Done, phase.Verifying} {
		status := PhaseStatus(at)
		for _, tc := range []struct {
			name string
			look func(t *testing.T, rig *waitRig, first record.ProductionCheck) supervise.CheckLook
		}{
			{"a stale look number", func(t *testing.T, rig *waitRig, first record.ProductionCheck) supervise.CheckLook {
				rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Verdict: "pending", Summary: "the deploy has not carried the merge"})
				ended := readNamedCheck(t, rig, first)
				if ended.WakeAt == nil {
					t.Fatal("the first check named no wake after its pending")
				}
				rig.now = *ended.WakeAt
				rig.fact(intake.CheckWakeDue{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, WakeAt: *ended.WakeAt})
				if got := readNamedCheck(t, rig, first); got.Looks != 2 || !got.LookOpen {
					t.Fatalf("the first check after its wake = %+v, want look 2 open", got)
				}
				return supervise.CheckLook{Look: 1, OpenedAt: first.OpenedAt}
			}},
			{"a closed check", func(t *testing.T, rig *waitRig, first record.ProductionCheck) supervise.CheckLook {
				closed := rig.now
				first.ClosedAt, first.LookOpen, first.Outcome = &closed, false, record.CheckNotRun
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().PutProductionCheck(t.Context(), tx, first)
				})
				return supervise.CheckLook{Look: first.Looks, OpenedAt: first.OpenedAt}
			}},
			{"an opening with no check", func(_ *testing.T, _ *waitRig, first record.ProductionCheck) supervise.CheckLook {
				return supervise.CheckLook{Look: 1, OpenedAt: first.OpenedAt.Add(time.Hour)}
			}},
		} {
			t.Run(string(at)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig, first, second := twoMergeChecks(t, at, status)
				look := tc.look(t, rig, first)
				first, second = readNamedCheck(t, rig, first), readNamedCheck(t, rig, second)
				before := rig.issue(waitRoot)
				died := len(noticesOfKind(t, rig.pool, waitRoot, "worker-died"))
				failure := failedClaim(waitRoot, claim.RoleTester)
				c := supervise.Claim{Issue: waitRoot, Role: claim.RoleTester, State: supervise.StateFailed,
					Pending: &supervise.Delivery{CheckLook: look, Generation: first.Generation},
					Failure: "could not start the look", FailureCause: failure.Cause, Budgets: failure.Budgets}
				rig.fact(intake.ClaimFailedOf(c, failure.Limits))
				for _, check := range []record.ProductionCheck{first, second} {
					if got := readNamedCheck(t, rig, check); !reflect.DeepEqual(got, check) {
						t.Fatalf("a failure naming a look that no longer holds changed a check: %+v -> %+v", check, got)
					}
				}
				if got := rig.issue(waitRoot); got.Phase != before.Phase || got.Status != before.Status || got.Phase != at {
					t.Fatalf("a failure naming a look that no longer holds moved the issue: %s (%s), want %s (%s)", got.Phase, got.Status, before.Phase, before.Status)
				}
				want := died
				if at == phase.Verifying {
					want++
				}
				notices := noticesOfKind(t, rig.pool, waitRoot, "worker-died")
				if len(notices) != want {
					t.Fatalf("worker-died notices = %d after the failure, want %d", len(notices), want)
				}
				if want > died {
					if told := notices[len(notices)-1]; told.Role != claim.RoleTester || told.Phase != at || told.Failure == nil ||
						told.Failure.Cause != string(failure.Cause) {
						t.Fatalf("the worker-died = %+v, want the tester's at %s with its failure of cause %s", told, at, failure.Cause)
					}
				}
			})
		}
	}
}

func TestAnOpenCheckWithNoGenerationIsOfNoEarlierRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Done, "done")
	rig.seedCheck(waitRoot, 0, waitRootMerge, "")
	unbound := rig.check(waitRoot)
	rig.now = rig.now.Add(time.Hour)
	issue := rig.issue(waitRoot)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.openCheck(ctx, tx, issue, record.Merge{Repo: waitRepo, Number: 44, SHA: waitLaterMerge}, false)
	})
	if got := readNamedCheck(t, rig, unbound); !got.Open() {
		t.Fatalf("the check with no generation after a later merge's check opened = %+v, want it open: it is of no earlier run", got)
	}
	if check := rig.check(waitRoot); !check.Open() || check.MergeSHA != waitLaterMerge {
		t.Fatalf("the newest check = %+v, want the later merge's open", check)
	}
}

func TestAReportThatNamesNoOpeningReadsTheNewestCheck(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Done, "done")
	var result intake.Result
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = rig.engine.checkReported(ctx, tx, intake.CheckReport{Issue: waitRoot, Look: 1, Verdict: "pass", Summary: "seen"})
		return err
	})
	if result.Refusal != nil {
		t.Fatalf("the report that names no opening was refused: %+v", result.Refusal)
	}
	if got := readNamedCheck(t, rig, second); got.Open() || got.Outcome != record.CheckRecorded {
		t.Fatalf("the newest check after the report = %+v, want it recorded", got)
	}
	if got := readNamedCheck(t, rig, first); !got.Open() {
		t.Fatalf("the first check after the report = %+v, want it still open", got)
	}
}

func TestAReportOfNoCheckNamesTheOpenCheckInTheRoutesWords(t *testing.T) {
	t.Parallel()
	rig, _, second := twoMergeChecks(t, phase.Done, "done")
	var result intake.Result
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = rig.engine.checkReported(ctx, tx, intake.CheckReport{Issue: waitRoot, Look: 1, Verdict: "pass", Summary: "seen",
			OpenedAt: second.OpenedAt.Add(time.Minute)})
		return err
	})
	if result.Refusal == nil || result.Refusal.Code != "CHECK_NOT_OPEN" || !strings.Contains(result.Refusal.Message, intake.AnotherCheckOpen(second.Looks)) {
		t.Fatalf("the report of no check = %+v, want CHECK_NOT_OPEN naming %q", result.Refusal, intake.AnotherCheckOpen(second.Looks))
	}
}
