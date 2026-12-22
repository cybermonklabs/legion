package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The tests of the production check in verifying (D6): it opens at the first fresh read after the
// entry, its looks run while the issue waits, the pod stays, its verdicts feed the close, the look
// after not_run, and the daily notice. A counted descendant can target a normal look, including
// one reissued at boot, without replacing the recorded merge or check. A read at or before the
// newest verifying entry cannot retarget it. Each drives the waitRig of close_wait_test.go with
// the tester as the project's production check.

// newBoundWaitRig is newWaitRig with a production check bound of bound.
func newBoundWaitRig(t *testing.T, bound time.Duration) *waitRig {
	t.Helper()
	rig := &waitRig{t: t, pool: migratedPool(t), now: waitMergedAt.Add(time.Minute)}
	rig.engine = New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckBound: bound, ProductionCheckRole: claim.RoleTester, Clock: func() time.Time { return rig.now }}, nil, testCore)
	rig.apply = applyFacts(t, rig.pool, rig.engine)
	return rig
}

// mergedRoot is a rig whose root merged and waits in verifying, its first read of the checks not
// yet applied.
func mergedRoot(t *testing.T, rig *waitRig) {
	t.Helper()
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
}

// lookStarts is issue's start rows of a production check's look, oldest first.
func (r *waitRig) lookStarts(issue string) []record.SuperviseRequest {
	r.t.Helper()
	var looks []record.SuperviseRequest
	for _, start := range superviseRowsOf(r.t, r.pool, issue, "start") {
		if start.CheckLook > 0 {
			looks = append(looks, start)
		}
	}
	return looks
}

// check is issue's production check, failing the test where it has none.
func (r *waitRig) check(issue string) record.ProductionCheck {
	r.t.Helper()
	check := productionCheck(r.t, r.pool, issue)
	if check == nil {
		r.t.Fatalf("%s has no production check", issue)
	}
	return *check
}

func (r *waitRig) rootCheckAtTake() record.ProductionCheck {
	r.t.Helper()
	check := checkOfEachMerge(r.t, r.pool, waitRoot, "taking the root's merge",
		record.Merge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge})[0]
	if !check.Open() || check.Generation != waitGeneration || check.Looks != 1 || !check.LookOpen {
		r.t.Fatalf("the check at the take = %+v, want this generation's first open look", check)
	}
	return check
}

func (r *waitRig) sameRootCheckAfterRead(first record.ProductionCheck) record.ProductionCheck {
	r.t.Helper()
	check := checkOfEachMerge(r.t, r.pool, waitRoot, "reading the root's checks", rootsMerge)[0]
	if !check.OpenedAt.Equal(first.OpenedAt) || !check.BoundAt.Equal(first.BoundAt) ||
		check.Looks != 1 || check.CurrentLookID() != first.CurrentLookID() || len(r.lookStarts(waitRoot)) != 1 {
		r.t.Fatalf("the read changed the root's check or started another look: first %+v, now %+v", first, check)
	}
	return check
}

// report is the tester's report of look on issue's check, as handoff_complete applies it with the
// checkOpenedAt the look's own task named: the test reads that moment from the look's start row
// and holds it to the check's, so the report names the check its task named.
func (r *waitRig) report(issue string, look int, verdict, summary string, wake *time.Time) intake.Result {
	r.t.Helper()
	starts := r.lookStarts(issue)
	if len(starts) == 0 {
		r.t.Fatalf("%s has no look started for its report of look %d", issue, look)
	}
	named := starts[len(starts)-1]
	if named.CheckLook != look || !named.CheckOpenedAt.Equal(r.check(issue).OpenedAt) {
		r.t.Fatalf("the look's task names look %d of the check opened %s, want look %d of the check opened %s", named.CheckLook, named.CheckOpenedAt,
			look, r.check(issue).OpenedAt)
	}
	return r.fact(intake.CheckReport{Issue: issue, Look: look, OpenedAt: named.CheckOpenedAt, Verdict: verdict, Summary: summary, WakeAt: wake})
}

// lastLook comes to the check's bound and starts its last look. A look still open first ends at
// its own bound, nobody having reported it, so the check's bound starts the last look.
func (r *waitRig) lastLook(issue string) {
	r.t.Helper()
	if check := r.check(issue); check.LookOpen {
		r.now = r.now.Add(CheckLookBound)
		r.fact(intake.CheckLookEnded{Issue: issue, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	}
	r.now = r.check(issue).BoundAt.Add(time.Second)
	r.fact(intake.CheckBound{Issue: issue})
	if check := r.check(issue); !check.Last || !check.LookOpen {
		r.t.Fatalf("the check at its bound = %+v, want its last look open", check)
	}
}

// The take opens a check of the current generation and starts its first look. Later reads do
// not start it again. If a child held the check at the take, the first look uses the evidence
// already read when it eventually opens. Its task excludes CI checks, and a proved descendant
// supplies only the production target and after_merge result basis, even if only CI names it.
// The start carries the fence the outbox uses to dispatch its look in verifying.
func TestAProductionCheckOpensAtTheTakeAndItsLookStarts(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	first := rig.rootCheckAtTake()
	ci := noResult("c-ci", waitRootMerge)
	ci.CICheck = "pr-checks"
	live := noResult("c-live", waitRootMerge)
	live.Subject = dispatch.CheckSubjectProduction
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), ci, live))
	check := rig.sameRootCheckAfterRead(first)
	if !check.Open() || check.Generation != waitGeneration || check.MergeSHA != waitRootMerge || check.Looks != 1 || !check.LookOpen {
		t.Fatalf("the check after the first read = %+v, want generation %d's on %s, at look 1 open", check, waitGeneration, waitRootMerge)
	}
	starts := rig.lookStarts(waitRoot)
	if len(starts) != 1 || starts[0].CheckLook != 1 || !starts[0].CheckOpenedAt.Equal(check.OpenedAt) {
		t.Fatalf("the look starts = %+v, want look 1 of the check opened %s", starts, check.OpenedAt)
	}
	if strings.Contains(starts[0].Task, "c-ci") {
		t.Fatalf("the look's task names the check CI runs: %q", starts[0].Task)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	if got := len(rig.lookStarts(waitRoot)); got != 1 {
		t.Fatalf("look starts after a second read = %d, want the one: one check for each generation and merge", got)
	}

	for _, ciBasisOnly := range []bool{false, true} {
		name := "a proved later basis"
		if ciBasisOnly {
			name = "a proved later basis supplied only by CI"
		}
		t.Run(name, func(t *testing.T) {
			rig := newWaitRig(t, claim.RoleTester)
			// Delay opening until after the child leaves, so the first look sees the read's basis.
			rig.seedRoot(phase.Merging, "retro")
			rig.seedChild(waitChild, phase.Implementing, "in_progress")
			rig.mergeRoot()
			checkOfEachMerge(t, rig.pool, waitRoot, "the merge while the child is unfinished")
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done",
				Title: waitChild, Parent: waitRoot, Rank: "V"})
			recorded := rig.issue(waitRoot).Merge
			after := noResult("c-later", waitLaterMerge)
			branch := noResult("c-default", waitRootMerge)
			branch.When = dispatch.CheckDefaultBranch
			if ciBasisOnly {
				after.CICheck = "deployment"
			}
			answer := answerOf(waitRoot, nil, after, branch)
			answer.MergeAncestry = []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitLaterMerge}}
			rig.read(waitRoot, answer)
			check := rig.check(waitRoot)
			if check.MergeSHA != waitRootMerge || check.Number != recorded.Number || check.Repo != recorded.Repo ||
				check.Generation != waitGeneration || check.Looks != 1 || !check.LookOpen || !check.Open() ||
				rig.issue(waitRoot).Merge != recorded {
				t.Fatalf("descendant opening changed the recorded merge/check identity: merge %+v, check %+v", rig.issue(waitRoot).Merge, check)
			}
			assertTarget := func(start record.SuperviseRequest) {
				t.Helper()
				if !strings.Contains(start.Task, "Production target: merge commit "+waitLaterMerge+", which contains the recorded merge.") ||
					!strings.Contains(start.Task, "Check c-default, when default_branch: record its result at a commit of the merge's branch that holds merge commit "+waitRootMerge+".") ||
					start.CheckLook != 1 || !start.CheckOpenedAt.Equal(check.OpenedAt) || start.LookID == "" {
					t.Fatalf("normal look task/fence = %+v, want later production target, unchanged default_branch basis and recorded check identity", start)
				}
				if ciBasisOnly {
					if strings.Contains(start.Task, "c-later") {
						t.Fatalf("normal look lists CI's check: %s", start.Task)
					}
				} else if !strings.Contains(start.Task, "Check c-later, when after_merge: record its result at a commit of the merge's branch that holds merge commit "+waitLaterMerge+".") {
					t.Fatalf("normal look after_merge target is not the counted later basis: %s", start.Task)
				}
			}
			starts := rig.lookStarts(waitRoot)
			if len(starts) != 1 {
				t.Fatalf("descendant opening starts = %+v, want one normal look", starts)
			}
			assertTarget(starts[0])
			rig.read(waitRoot, answer)
			if got := rig.check(waitRoot); !got.OpenedAt.Equal(check.OpenedAt) || got.Looks != 1 || len(rig.lookStarts(waitRoot)) != 1 {
				t.Fatalf("a later read reopened the check or look: %+v", got)
			}
			// A normal boot reissues this same open look, with a new look id but no new check.
			check.LookID, check.LookIDLook, check.LookIDOpenedAt = "", 0, time.Time{}
			putProductionCheck(t, rig.pool, check)
			looks, _ := repairOpenChecks(t, rig.pool, rig.engine)
			starts = rig.lookStarts(waitRoot)
			if looks != 1 || len(starts) != 2 || !starts[1].LookReissue {
				t.Fatalf("boot reissue = %d, starts %+v, want the same look reissued once", looks, starts)
			}
			assertTarget(starts[1])
			if got := rig.check(waitRoot); got.MergeSHA != waitRootMerge || !got.OpenedAt.Equal(check.OpenedAt) || got.Looks != 1 {
				t.Fatalf("boot changed the recorded production identity: %+v", got)
			}
		})
	}
	t.Run("an earlier generation keeps its recorded look target", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		answer := answerOf(waitRoot, nil, noResult("c-later", waitLaterMerge))
		answer.MergeAncestry = []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitLaterMerge}}
		rig.read(waitRoot, answer)
		check := rig.check(waitRoot)
		check.Generation--
		check.LookID, check.LookIDLook, check.LookIDOpenedAt = "", 0, time.Time{}
		putProductionCheck(t, rig.pool, check)
		looks, _ := repairOpenChecks(t, rig.pool, rig.engine)
		starts := rig.lookStarts(waitRoot)
		if looks != 1 || len(starts) != 2 || !starts[1].LookReissue ||
			!strings.Contains(starts[1].Task, "merge commit "+waitRootMerge+". Look 1") ||
			strings.Contains(starts[1].Task, "merge commit "+waitLaterMerge) {
			t.Fatalf("an earlier generation's look used a newer run's descendant target: looks %d, starts %+v", looks, starts)
		}
	})
	t.Run("stale_read_keeps_recorded_look_target", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			entryDelay time.Duration
		}{
			{name: "before_newest_verifying_entry", entryDelay: time.Second},
			{name: "at_newest_verifying_entry"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := newWaitRig(t, claim.RoleTester)
				mergedRoot(t, rig)
				answer := answerOf(waitRoot, nil, noResult("c-later", waitLaterMerge))
				answer.MergeAncestry = []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitLaterMerge}}
				readAt := rig.now.Add(time.Minute)
				rig.read(waitRoot, answer)
				check := rig.check(waitRoot)
				issue := rig.issue(waitRoot)
				recorded := issue.Merge
				if issue.CloseWaitSince == nil || !readAt.After(*issue.CloseWaitSince) {
					t.Fatal("the stale-read fixture must begin after GitHub's merge time")
				}
				since := *issue.CloseWaitSince
				stored := rig.stored(waitRoot)
				// A newer verifying entry makes the same merge's proof stale, not invalid.
				stored.Entered = readAt.Add(tc.entryDelay)
				if err := putStoredWait(&issue, stored); err != nil {
					t.Fatal(err)
				}
				rig.now = stored.Entered.Add(time.Second)
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					if err := recordtest.WriteIssue(t.Context(), tx, record.NewStore(), issue); err != nil {
						return err
					}
					view, err := rig.engine.closeWait(t.Context(), tx, issue)
					if err != nil {
						return err
					}
					if !view.wait.Unread {
						return fmt.Errorf("the close counted a read at or before the newest verifying entry")
					}
					return nil
				})
				check.LookID, check.LookIDLook, check.LookIDOpenedAt = "", 0, time.Time{}
				putProductionCheck(t, rig.pool, check)
				looks, generations := repairOpenChecks(t, rig.pool, rig.engine)
				starts := rig.lookStarts(waitRoot)
				if looks != 1 || generations != 0 || len(starts) != 2 || !starts[1].LookReissue {
					t.Fatalf("stale-read boot reissue = %d looks, %d generations, starts %+v; want the same normal look reissued once", looks, generations, starts)
				}
				got := rig.check(waitRoot)
				after := rig.issue(waitRoot)
				start := starts[1]
				if after.Generation != waitGeneration || after.Merge != recorded ||
					after.CloseWaitSince == nil || !after.CloseWaitSince.Equal(since) ||
					got.Generation != waitGeneration || got.MergeSHA != recorded.SHA || got.Number != recorded.Number || got.Repo != recorded.Repo ||
					!got.OpenedAt.Equal(check.OpenedAt) || !got.Open() || !got.LookOpen || got.Looks != 1 ||
					start.CheckLook != got.Looks || !start.CheckOpenedAt.Equal(got.OpenedAt) ||
					start.LookID == "" || start.LookID != got.CurrentLookID() || start.LookID == starts[0].LookID {
					t.Fatalf("stale-read reissue changed the recorded merge/check identity or normal look fence: issue %+v, check %+v, start %+v", after, got, start)
				}
				if strings.Contains(start.Task, waitLaterMerge) ||
					!strings.Contains(start.Task, "Check c-later, when after_merge: record its result at a commit of the merge's branch that holds merge commit "+waitRootMerge+".") {
					t.Fatalf("stale ancestry retargeted the normal look: read %s, entered %s, task %s", readAt, stored.Entered, start.Task)
				}
			})
		}
	})
}

// The check's look starts the tester's claim, the role the project names, and no implementer's.
func TestTheProductionCheckStartsTheTestersClaim(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	starts := superviseRowsOf(t, rig.pool, waitRoot, "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].CheckLook != 1 {
		t.Fatalf("the starts after the check opened = %+v, want the tester's look 1 alone", starts)
	}
}

// A fail of a look in verifying records a reason of the next change, of kind production, with the
// report's summary, and starts the next change (StartNextChange): a new generation at admitted,
// carrying that reason. The check closes as a defect.
func TestAProductionCheckFailStartsTheNextChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
	var kind, text string
	var generation, carried int64
	if err := rig.pool.QueryRow(t.Context(), "select kind, text, generation, coalesce(carried_by, 0) from defects where issue = $1", waitRoot).Scan(
		&kind, &text, &generation, &carried); err != nil {
		t.Fatalf("read the reason the fail recorded: %v", err)
	}
	if kind != string(record.DefectKindProduction) || text != "the widget cache serves a stale page in production" || generation != waitGeneration {
		t.Fatalf("the reason = %s %q at generation %d, want a production reason with the report's summary at %d", kind, text, generation, waitGeneration)
	}
	if carried != waitGeneration+1 {
		t.Fatalf("the reason is carried by generation %d, want the next change %d", carried, waitGeneration+1)
	}
	if check := rig.check(waitRoot); check.Open() || check.Outcome != record.CheckDefect {
		t.Fatalf("the check after the fail = %+v, want it closed as a defect", check)
	}
	rig.started(waitRoot, waitGeneration+1, 1)
}

// A pending that names its next look ten days ahead tells nobody before the check closes: the
// stored wait shows that look as the production check's next look.
func TestAPendingCheckIsShownWithTheNextLookAndNotToldLate(t *testing.T) {
	t.Parallel()
	rig := newBoundWaitRig(t, 21*24*time.Hour)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	wake := rig.now.Add(10 * 24 * time.Hour).Truncate(time.Microsecond)
	rig.report(waitRoot, 1, "pending", "the check is due in ten days", &wake)
	stored := rig.stored(waitRoot)
	if stored.Production == nil || stored.Production.NextLookAt == nil || !stored.Production.NextLookAt.Equal(wake) {
		t.Fatalf("the stored wait's production check = %+v, want its next look at %s", stored.Production, wake)
	}
	if got := noticesOfKind(t, rig.pool, waitRoot, "close-wait-no-result"); len(got) != 0 {
		t.Fatalf("close-wait-no-result notices before the check closed = %+v, want none", got)
	}
}

// A look that ends with no report names the check's next look, and the stored wait shows that look
// at once, before any tick: at the look's bound, at its checking role's claim failing in it, and at
// that claim failing after the look ended, which moves the next look later.
func TestALookThatEndsWithNoReportShowsItsNextLook(t *testing.T) {
	t.Parallel()
	shows := func(t *testing.T, rig *waitRig) {
		t.Helper()
		check := rig.check(waitRoot)
		stored := rig.stored(waitRoot)
		if check.WakeAt == nil || stored.Production == nil || stored.Production.NextLookAt == nil || !stored.Production.NextLookAt.Equal(*check.WakeAt) {
			t.Fatalf("the stored wait's production check = %+v, want its next look at the check's wake %v", stored.Production, check.WakeAt)
		}
	}
	t.Run("the look's bound", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		check := rig.check(waitRoot)
		rig.now = rig.now.Add(CheckLookBound)
		rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
		shows(t, rig)
	})
	t.Run("its claim fails in the look", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		rig.fact(intake.ClaimFailed{Issue: waitRoot, Role: claim.RoleTester, Reason: "the pod was evicted"})
		if check := rig.check(waitRoot); check.LookOpen || check.FailedLooks != 1 {
			t.Fatalf("the check after its claim failed in the look = %+v, want the look ended as a failed look", check)
		}
		shows(t, rig)
	})
	t.Run("its claim fails after the look ended", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		wake := rig.now.Add(time.Hour).Truncate(time.Microsecond)
		rig.report(waitRoot, 1, "pending", "production runs yesterday's build", &wake)
		rig.fact(intake.ClaimFailed{Issue: waitRoot, Role: claim.RoleTester, Reason: "the pod was evicted"})
		if check := rig.check(waitRoot); check.WakeAt == nil || !check.WakeAt.After(wake) {
			t.Fatalf("the check after its claim failed between looks = %+v, want its next look moved past %s", check, wake)
		}
		shows(t, rig)
	})
}

// The daily notice names each term that holds the close, once each UTC day: two ticks in one day
// tell once, and a tick the next day tells again. A term that no longer stands is not named.
func TestTheDailyTurnNamesEachTermThatStands(t *testing.T) {
	t.Parallel()
	approval := &record.CheckApproval{Version: 1,
		Approved: []dispatch.DocumentBlock{{ID: "c-after", Type: "check", Text: "the page loads"}},
		Current:  []dispatch.DocumentBlock{{ID: "c-after", Type: "check", Text: "the page loads fast"}}}
	for _, tc := range []struct {
		name  string
		role  claim.Role
		setUp func(t *testing.T, rig *waitRig)
		says  string
	}{
		{"unread", "", func(t *testing.T, rig *waitRig) {}, "Its checks are unread since"},
		{"unapproved", "", func(t *testing.T, rig *waitRig) {
			answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
			answer.Approval = approval
			rig.read(waitRoot, answer)
		}, "changed without a person's approval: c-after"},
		{"beneath", "", func(t *testing.T, rig *waitRig) {
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "in_progress"}}, passing("c-after", waitRootMerge)))
		}, waitChild + " beneath it is in the workflow"},
		{"openChildren", "", func(t *testing.T, rig *waitRig) {
			rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: "LEGION-300", Status: "backlog"}}, passing("c-after", waitRootMerge)))
		}, "Its child LEGION-300 is open in Dispatch"},
		{"the production check", claim.RoleTester, func(t *testing.T, rig *waitRig) {
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		}, "Its production check of generation 3 at merge commit " + waitRootMerge},
		// A reason of a live tree waits only until the next change starts, which is the hour after
		// the merge at the latest (changeDue), so the term that stands day after day is a reason in
		// a tree that does not run: the daily notice names the reason itself here, and the sentence
		// about the tree in the case below.
		{"a reason", "", func(t *testing.T, rig *waitRig) {
			rig.seedDefect(waitRoot, "the retro found the cache key unchecked")
			lingerTree(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		}, "waits since " + waitMergedAt.Add(time.Minute).Format("2006-01-02")},
		{"a reason in a parked tree", "", func(t *testing.T, rig *waitRig) {
			rig.seedDefect(waitRoot, "the retro found the cache key unchecked")
			lingerTree(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		}, "does not run while its root lingers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, tc.role)
			rig.seedRoot(phase.Merging, "retro")
			if tc.name == "beneath" {
				rig.seedChild(waitChild, phase.Implementing, "in_progress")
			}
			rig.mergeRoot()
			tc.setUp(t, rig)
			rig.fact(intake.ControllerTick{})
			rig.fact(intake.ControllerTick{})
			told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-standing")
			if len(told) != 1 || !strings.Contains(told[0].Reason, tc.says) {
				t.Fatalf("close-wait-standing notices after two ticks in one day = %+v, want one saying %q", told, tc.says)
			}
			rig.now = rig.now.Add(24 * time.Hour)
			rig.fact(intake.ControllerTick{})
			if told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-standing"); len(told) != 2 {
				t.Fatalf("close-wait-standing notices after a tick the next day = %+v, want two", told)
			}
		})
	}
	t.Run("a check without a pass does not enter a daily notice", func(t *testing.T) {
		rig := newWaitRig(t, "")
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		rig.fact(intake.ControllerTick{})
		if told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-standing"); len(told) != 0 {
			t.Fatalf("the daily notice for a check with no pass = %+v, want none", told)
		}
		rig.now = rig.now.Add(24 * time.Hour)
		rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: "LEGION-300", Status: "backlog"}}, noResult("c-after", waitRootMerge)))
		rig.fact(intake.ControllerTick{})
		told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-standing")
		if len(told) != 1 || strings.Contains(told[0].Reason, "c-after") || !strings.Contains(told[0].Reason, "LEGION-300") {
			t.Fatalf("the second day's notices = %+v, want one naming the open child and not the outstanding check", told)
		}
	})
	// While an agreed check has no pass no production term is named, and a production fail still
	// is: as the reason its fail recorded (productionFail), in a tree that does not run.
	t.Run("a production fail while a check has no pass", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		lingerTree(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		rig.report(waitRoot, 1, "fail", "the page is blank in production", nil)
		if check := rig.check(waitRoot); check.Open() || check.Outcome != record.CheckDefect {
			t.Fatalf("the production check after its fail = %+v, want it closed as a defect", check)
		}
		rig.fact(intake.ControllerTick{})
		told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-standing")
		if len(told) != 1 || !strings.Contains(told[0].Reason, "the page is blank in production") ||
			strings.Contains(told[0].Reason, "Its production check of generation") {
			t.Fatalf("the daily notice = %+v, want one naming the fail's reason and no production check term", told)
		}
	})
}

func TestAnEndedProductionCheckWithAnAgreedCheckStillWaitingSendsNoDailyNotice(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	missing := answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
	rig.read(waitRoot, missing)
	rig.lastLook(waitRoot)
	rig.report(waitRoot, 2, "pending", "the requirement is still unobserved", nil)
	rig.closedAs(record.CheckNotRun, 2)
	rig.read(waitRoot, missing)
	if told := noticesOfKind(t, rig.pool, waitRoot, record.CloseWaitNoResultNotice); len(told) != 1 {
		t.Fatalf("production-check-end notices = %+v, want exactly one", told)
	}
	for day := 1; day <= 3; day++ {
		rig.now = rig.now.Add(24 * time.Hour)
		rig.read(waitRoot, missing)
		rig.fact(intake.ControllerTick{})
		rig.closedAs(record.CheckNotRun, 2)
		rig.stands(waitRoot, phase.Verifying, "testing")
	}
	if told := noticesOfKind(t, rig.pool, waitRoot, record.CloseWaitStandingNotice); len(told) != 0 {
		t.Fatalf("over three daily turns the architect got %d close-wait-standing notices for a wait only a result for c-after can end: %+v", len(told), told)
	}
}

// An open production check whose looks wait for the agreed check's result is the same wait as one
// that closed not_run: only that result, or the check's bound, ends it. So nothing is told to the
// owner on the days the check stays open between looks.
func TestAnOpenProductionCheckWithAnAgreedCheckStillWaitingSendsNoDailyNotice(t *testing.T) {
	t.Parallel()
	rig := newBoundWaitRig(t, 5*24*time.Hour)
	mergedRoot(t, rig)
	missing := answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
	rig.read(waitRoot, missing)
	wake := rig.now.Add(84 * time.Hour)
	rig.report(waitRoot, 1, "pending", "c-after has no result yet", &wake)
	before := noticeKinds(t, rig.pool, waitRoot)
	for day := 0; day <= 3; day++ {
		if day > 0 {
			rig.now = rig.now.Add(24 * time.Hour)
			rig.read(waitRoot, missing)
		}
		rig.fact(intake.ControllerTick{})
		if check := rig.check(waitRoot); !check.Open() || check.LookOpen {
			t.Fatalf("day %d: the production check = %+v, want it open between looks", day, check)
		}
		rig.stands(waitRoot, phase.Verifying, "testing")
	}
	if after := noticeKinds(t, rig.pool, waitRoot); len(after) != len(before) {
		t.Fatalf("over four daily turns with the production check open, the owner's issue has notices %v, want the %v it had before (close-wait-standing: %+v)",
			after, before, noticesOfKind(t, rig.pool, waitRoot, record.CloseWaitStandingNotice))
	}
}

// lingerTree stands the rig's root in a tree that does not run: its linger runs a month out, so
// the daemon starts nothing of it and a reason of it waits while the root lingers (D10).
func lingerTree(t *testing.T, rig *waitRig) {
	t.Helper()
	until := rig.now.Add(30 * 24 * time.Hour)
	root := rig.issue(waitRoot)
	root.LingerUntil = &until
	seedIssue(t, rig.pool, root)
}

// A check of the issue that waits in verifying is deferred while a rerun of the issue runs:
// RunsAgain is true in implementing of a later generation and false in verifying, and a wake that
// comes due in implementing starts no look. The rerun names no next change (Issue.NextChange),
// whose start closes the check as not run instead
// (TestANextChangeStartingWhileALookIsOpenClosesTheCheckAsNotRun).
func TestALookIsDeferredWhileARerunOfTheIssueRuns(t *testing.T) {
	t.Parallel()
	if record.RunsAgain(record.Issue{Phase: phase.Verifying, Status: "testing"}) {
		t.Fatalf("RunsAgain is true in verifying, want false: the looks run while the issue waits")
	}
	if !record.RunsAgain(record.Issue{Phase: phase.Implementing, Status: "in_progress", Generation: waitGeneration + 1}) {
		t.Fatalf("RunsAgain is false in implementing, want true: a rerun of the issue runs")
	}
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	wake := rig.now.Add(time.Hour)
	rig.report(waitRoot, 1, "pending", "production runs yesterday's build", &wake)
	root := rig.issue(waitRoot)
	root.Phase, root.Status, root.Generation = phase.Implementing, "in_progress", waitGeneration+1
	seedAt(t, rig.pool, root, phase.Implementing)
	rig.now = wake
	check := rig.check(waitRoot)
	rig.fact(intake.CheckWakeDue{Issue: waitRoot, Look: 1, OpenedAt: check.OpenedAt, WakeAt: wake, Reason: "production runs yesterday's build"})
	if got := len(rig.lookStarts(waitRoot)); got != 1 {
		t.Fatalf("look starts after a wake in the rerun = %d, want the first alone: the look is deferred", got)
	}
}

// A next change that starts while a look of the issue's production check is open closes the check
// as not run, in the transaction that starts the change (StartNextChange): the change's own roles
// work in the pod, so no look of the check waits for the change. A read whose check fails after
// the merge starts the change while look 1 is open. The record names the open change, and neither
// look 1's bound nor the check's bound starts a look after the close.
func TestANextChangeStartingWhileALookIsOpenClosesTheCheckAsNotRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	opened := rig.check(waitRoot)
	if !opened.Open() || opened.Looks != 1 || !opened.LookOpen {
		t.Fatalf("the check after the first read = %+v, want it open at look 1, the look open", opened)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, check("c-after", waitRootMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail)))
	if closed := rig.check(waitRoot); closed.Open() || closed.Outcome != record.CheckNotRun || closed.LookOpen {
		t.Fatalf("the check after the next change started = %+v, want it closed not_run with no look open", closed)
	}
	rig.started(waitRoot, waitGeneration+1, 1)
	rig.now = rig.now.Add(CheckLookBound)
	rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: 1, Cause: "look bound", OpenedAt: opened.OpenedAt})
	rig.now = opened.BoundAt.Add(time.Second)
	rig.fact(intake.CheckBound{Issue: waitRoot})
	if got := len(rig.lookStarts(waitRoot)); got != 1 {
		t.Fatalf("look starts after the next change started = %d, want look 1 alone: no look waits for the change", got)
	}
}

// A look's end in verifying keeps the checking session live. Its ordinary idle release decides
// the pod, while the check's close closes that claim alone. Neither queues an IssueSuspend.
func TestNothingOfThePodIsDeletedInVerifying(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	wake := rig.now.Add(time.Hour)
	rig.report(waitRoot, 1, "pending", "production runs yesterday's build", &wake)
	if suspended := superviseRequests(t, rig.pool, "suspend"); len(suspended) != 0 {
		t.Fatalf("suspend rows after the look's end = %v, want the checking session kept live", suspended)
	}
	rig.lastLook(waitRoot)
	rig.report(waitRoot, 2, "pending", "the requirement is still unobserved", nil)
	if closed := superviseRequests(t, rig.pool, "issue_close"); closed[waitRoot+"/tester"] != 1 || len(closed) != 1 {
		t.Fatalf("issue_close rows after the check's close = %v, want the tester's alone", closed)
	}
	if got := issueSuspensions(t, rig.pool, waitRoot); len(got) != 0 {
		t.Fatalf("issue suspensions in verifying = %+v, want none", got)
	}
}

// A next-change reason closes the check that opened at the take as not run, without opening
// another check for that merge. A later merge gets its own check.
func TestAProductionCheckClosesWhereAReasonWaits(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	first := rig.rootCheckAtTake()
	rig.seedDefect(waitRoot, "the retro found the cache key unchecked")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if check := rig.sameRootCheckAfterRead(first); check.Open() || check.LookOpen || check.Outcome != record.CheckNotRun {
		t.Fatalf("the check where a reason waits = %+v, want the original check closed not_run", check)
	}
}

// An unread read leaves the look started at the take alone. A counted failed read closes that
// check as not run. No read opens a second check or resets the original check's bound.
func TestAProductionCheckStandsThroughUnreadReadsAndClosesOnAFail(t *testing.T) {
	t.Parallel()
	t.Run("a basis names no merge commit of the newest merge", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		first := rig.rootCheckAtTake()
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", "")))
		if stored := rig.stored(waitRoot); stored.Unread == nil {
			t.Fatalf("the stored wait after a read whose basis names no merge commit = %+v, want it unread", stored)
		}
		if check := rig.sameRootCheckAfterRead(first); !check.LookOpen || !check.Open() {
			t.Fatalf("the unread read changed the open check at the take: %+v", check)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		if check := rig.sameRootCheckAfterRead(first); !check.Open() || check.MergeSHA != waitRootMerge {
			t.Fatalf("the check after the first read that counts = %+v, want it open on %s", check, waitRootMerge)
		}
	})
	t.Run("a check Dispatch computes as failed", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		first := rig.rootCheckAtTake()
		rig.read(waitRoot, answerOf(waitRoot, nil, check("c-after", waitRootMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail)))
		// The read counted at generation 3: c-after's fail starts the next change, which carries it.
		// The change's start is the entry of its own generation (CL-20), so the wait stored then is
		// unread until the change's own read.
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].kind != record.DefectKindCheck || rows[0].check != "c-after" ||
			rows[0].carriedBy != changeGeneration {
			t.Fatalf("the reasons after the fail = %+v, want c-after's fail carried by change %d", rows, changeGeneration)
		}
		if check := rig.sameRootCheckAfterRead(first); check.Open() || check.LookOpen || check.Outcome != record.CheckNotRun {
			t.Fatalf("the check where a computed fail waits = %+v, want the original check closed not_run", check)
		}
	})
	for _, tc := range []struct {
		name   string
		proof  []record.MergeAncestry
		answer string
		reason string
		unread bool
	}{
		{name: "a later basis without ancestry", answer: dispatch.PassStandsYes, unread: true},
		{name: "a later basis with the wrong bound pair", answer: dispatch.PassStandsYes, unread: true,
			proof: []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitLaterMerge, BasisMerge: waitRootMerge}}},
		{name: "a proved later fail", answer: dispatch.PassStandsNo, reason: dispatch.PassStandsReasonFail, unread: true,
			proof: []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitLaterMerge}}},
		{name: "a proved later Dispatch unknown", answer: dispatch.PassStandsUnknown, reason: dispatch.PassStandsReasonNotPlaced,
			proof: []record.MergeAncestry{{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitLaterMerge}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			first := rig.rootCheckAtTake()
			answer := answerOf(waitRoot, nil, check("c-after", waitLaterMerge, tc.answer, tc.reason))
			answer.MergeAncestry = tc.proof
			rig.read(waitRoot, answer)
			got := rig.sameRootCheckAfterRead(first)
			wait := rig.stored(waitRoot)
			if (wait.Unread != nil) != tc.unread {
				t.Fatalf("unread after %s = %+v, want unread %t", tc.name, wait.Unread, tc.unread)
			}
			if tc.reason == dispatch.PassStandsReasonFail {
				// The accepted fail closes the original check and starts a change that needs its own read.
				if wait.EnteredGeneration != changeGeneration || wait.NextChange == nil || wait.NextChange.Generation != changeGeneration {
					t.Fatalf("the wait after the proved fail = %+v, want the entry of unread change %d", wait, changeGeneration)
				}
				if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].kind != record.DefectKindCheck ||
					rows[0].check != "c-after" || rows[0].carriedBy != changeGeneration {
					t.Fatalf("the reasons after the proved fail = %+v, want c-after's fail carried by change %d", rows, changeGeneration)
				}
				if got.Open() || got.LookOpen || got.Outcome != record.CheckNotRun {
					t.Fatalf("a proved later fail left the taken check %+v, want it closed not_run", got)
				}
			} else if !got.Open() || !got.LookOpen {
				t.Fatalf("a read without a proved fail changed the open check: %+v", got)
			}
			if tc.reason == dispatch.PassStandsReasonNotPlaced &&
				(len(wait.Checks) != 1 || wait.Checks[0].Answer != dispatch.PassStandsUnknown || wait.Checks[0].Reason != dispatch.PassStandsReasonNotPlaced) {
				t.Fatalf("proved later Dispatch unknown became unknown ancestry: %+v", wait)
			}
		})
	}
}

// A merged root whose child still runs opens no check at the reads while the child runs. The
// child's leave queues a read, and that read opens the root's check: its OpenedAt is that read's
// time, and its bound's row is due the project's bound after it (M3).
func TestARootsProductionCheckOpensAfterItsLastChildLeft(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.seedChild(waitChild, phase.Implementing, "in_progress")
	rig.mergeRoot()
	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "in_progress"}}, passing("c-after", waitRootMerge)))
	if check := productionCheck(t, rig.pool, waitRoot); check != nil {
		t.Fatalf("the root's check while its child runs = %+v, want none", check)
	}
	rig.now = rig.now.Add(3 * time.Hour)
	rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V"})
	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: waitChild, Status: "done"}}, passing("c-after", waitRootMerge)))
	check := rig.check(waitRoot)
	if !check.OpenedAt.Equal(rig.now.Truncate(time.Microsecond)) {
		t.Fatalf("the root's check opened %s, want the read's time %s", check.OpenedAt, rig.now)
	}
	bounds := issueOutboxOf(t, rig.pool, waitRoot, "check_bound")
	if len(bounds) != 1 || !bounds[0].nextAt.Equal(check.OpenedAt.Add(48*time.Hour)) {
		t.Fatalf("the root's bound rows = %+v, want one due %s", bounds, check.OpenedAt.Add(48*time.Hour))
	}
}

// A tree that lingers past its deadline waits for each open production check of its members
// (lingerExpired). A member that waits in verifying has its check's close re-arm the tree's close,
// a LingerClose due now, as any member's check close does, and the close deletes nothing of the
// member's pod there: its close on its checks does that.
func TestACheckThatClosesInVerifyingReArmsALingeringTreesClose(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	until := rig.now.Add(time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
	if check := rig.check(waitChild); !check.Open() {
		t.Fatalf("the member's check after its first read = %+v, want it open", check)
	}
	rig.now = until.Add(time.Minute)
	rig.report(waitChild, 1, "pass", "the check passed in production", nil)
	rig.stands(waitChild, phase.Verifying, "testing")
	if closes := issueOutboxOf(t, rig.pool, waitRoot, "linger_close"); len(closes) != 1 || !closes[0].nextAt.Equal(rig.now) {
		t.Fatalf("the root's linger_close rows after its member's check closed = %+v, want one due now, %s", closes, rig.now)
	}
	if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
		t.Fatalf("the member's suspensions at its check's close in verifying = %+v, want none", got)
	}
}

// After the check closed not_run, a result recorded for a check without a pass opens one more
// look, the last. The same event delivered twice opens one look. That look's pass closes the check
// recorded, and the read after it closes the issue.
func TestALateResultAfterNotRunOpensOneLookAndCloses(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.lastLook(waitRoot)
	rig.report(waitRoot, 2, "pending", "the check is due after the bound", nil)
	late := intake.DispatchResultChanged{Key: waitRoot, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "pass"}
	rig.fact(late)
	rig.fact(late)
	check := rig.check(waitRoot)
	if !check.Open() || !check.Last || check.Looks != 3 || !check.LookOpen || check.RelookSeq != 50 {
		t.Fatalf("the check after the late result, twice = %+v, want it open at its last look 3, opened by seq 50", check)
	}
	if got := len(rig.lookStarts(waitRoot)); got != 3 {
		t.Fatalf("look starts = %d, want three: the first, the bound's, and one after the late result", got)
	}
	rig.ranOut(waitRoot, "close_read")
	rig.report(waitRoot, 3, "pass", "the check passed in production", nil)
	if check := rig.check(waitRoot); check.Open() || check.Outcome != record.CheckRecorded {
		t.Fatalf("the check after the pass = %+v, want it closed recorded", check)
	}
	if got := rig.rows(waitRoot, "close_read"); got != 1 {
		t.Fatalf("close_read rows after the check's close = %d, want one", got)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

// A late result's look that closes not_run again is not opened a second time by the same event
// redelivered (relook_seq): only a later result opens the look after it.
func TestARedeliveredLateResultOpensNoSecondLook(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.lastLook(waitRoot)
	rig.report(waitRoot, 2, "pending", "the check is due after the bound", nil)
	late := intake.DispatchResultChanged{Key: waitRoot, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"}
	rig.fact(late)
	rig.report(waitRoot, 3, "pending", "the requirement is still unobserved", nil)
	if check := rig.check(waitRoot); check.Open() || check.Outcome != record.CheckNotRun {
		t.Fatalf("the check after the late look's pending = %+v, want it closed not_run again", check)
	}
	rig.fact(late)
	if check := rig.check(waitRoot); check.Open() || check.Looks != 3 {
		t.Fatalf("the check after the same event redelivered = %+v, want it closed at look 3", check)
	}
	later := late
	later.Seq, later.ResultID = 51, "result-later"
	rig.fact(later)
	if check := rig.check(waitRoot); !check.Open() || check.Looks != 4 || check.RelookSeq != 51 {
		t.Fatalf("the check after a later result = %+v, want look 4 open, opened by seq 51", check)
	}
}

// A look whose checking agent recorded each check's pass and ended before it reported closes the
// check not_run with every check passing, so no result recorded after the close is one for a check
// without a pass (lookAfterNotRun), and the issue would wait in verifying until a person's done
// while the daily notice names one more look as its way out. A read made after that close in
// which each check passes opens that look, the last, and its pass closes the check and then the
// issue. A second such read while the look is open opens nothing more. The control is a read after
// the close in which a check still has no pass: it opens no look, since only a result opens one
// for that check.
func TestAReadInWhichEachCheckPassesOpensOneLookAfterNotRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func() record.CheckReadAnswer
		opens  bool
	}{
		{name: "each check passes", answer: func() record.CheckReadAnswer {
			return answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
		}, opens: true},
		{name: "control: a check still has no pass", answer: func() record.CheckReadAnswer {
			return answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			rig.lastLook(waitRoot)
			rig.report(waitRoot, 2, "pending", "the check is due after the bound", nil)
			if check := rig.check(waitRoot); check.Open() || check.Outcome != record.CheckNotRun {
				t.Fatalf("the check after its last look's pending = %+v, want it closed not_run", check)
			}
			rig.read(waitRoot, tc.answer())
			check := rig.check(waitRoot)
			if !tc.opens {
				if check.Open() || check.Looks != 2 {
					t.Fatalf("the check after a read in which a check has no pass = %+v, want it closed not_run at look 2", check)
				}
				rig.stands(waitRoot, phase.Verifying, "testing")
				return
			}
			if !check.Open() || !check.Last || check.Looks != 3 || !check.LookOpen {
				t.Fatalf("the check after a read in which each check passes = %+v, want it open at its last look 3", check)
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.read(waitRoot, tc.answer())
			if check := rig.check(waitRoot); check.Looks != 3 {
				t.Fatalf("the check after a second such read = %+v, want still look 3: the open look fences it", check)
			}
			rig.ranOut(waitRoot, "close_read")
			rig.report(waitRoot, 3, "pass", "the check passed in production", nil)
			if check := rig.check(waitRoot); check.Open() || check.Outcome != record.CheckRecorded {
				t.Fatalf("the check after the look's pass = %+v, want it closed recorded", check)
			}
			rig.read(waitRoot, tc.answer())
			closedOnChecks(t, rig, waitRoot)
		})
	}
}

// The look a read after a not_run close opens is the check's last, once: a look that reopens
// because of its own close is no new look. That look also ends pending here, which closes the check
// not_run again and queues a read, and the read after that close, in which each check passes,
// opens nothing. The bound is a fact of the record, what woke the look that just closed
// (ProductionCheck.LastWakeKind), not a count. Without it the cycle close, read, look, pending,
// close ran without end, each turn costing a tester start, a comment and a notice.
func TestTheLookAReadOpensAfterNotRunIsOpenedOnce(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.lastLook(waitRoot)
	rig.report(waitRoot, 2, "pending", "the check is due after the bound", nil)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if check := rig.check(waitRoot); !check.Open() || check.Looks != 3 || check.LastWakeKind != wakeRead {
		t.Fatalf("the check after the first read in which each check passes = %+v, want look 3 open, woken by the read", check)
	}
	rig.report(waitRoot, 3, "pending", "the requirement is still unobserved", nil)
	if check := rig.check(waitRoot); check.Open() || check.Outcome != record.CheckNotRun {
		t.Fatalf("the check after the extra look's pending = %+v, want it closed not_run", check)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if check := rig.check(waitRoot); check.Open() || check.Looks != 3 {
		t.Fatalf("the check after a read following the extra look's close = %+v, want it closed at look 3: that look was the one this door opens", check)
	}
	rig.stands(waitRoot, phase.Verifying, "testing")
}

// No timer opens a look after not_run: a day passes and the controller ticks, and no look opens.
func TestNoTimerOpensALookAfterNotRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.lastLook(waitRoot)
	rig.report(waitRoot, 2, "pending", "the check is due after the bound", nil)
	rig.now = rig.now.Add(24 * time.Hour)
	rig.fact(intake.ControllerTick{})
	if check := rig.check(waitRoot); check.Open() || check.Looks != 2 {
		t.Fatalf("the check a day after not_run = %+v, want it closed at look 2", check)
	}
}

// An issue whose every check passes, with nothing beneath it, waits only for its production check
// of its generation, closed not_run: the stored wait, close-wait.md and the daily notice name it
// with its generation, merge, outcome and way out. The read that shows it here was made before the
// close and applied after it, so it opens no look: a read made after the close in which each check
// passes opens one more (TestAReadInWhichEachCheckPassesOpensOneLookAfterNotRun). Where no check of
// the issue's generation stands, the turn's read opens one.
func TestProductionOnlyWaitIsVisibleAndReconciled(t *testing.T) {
	t.Parallel()
	t.Run("closed not_run", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.lastLook(waitRoot)
		rig.report(waitRoot, 2, "pending", "the requirement is still unobserved", nil)
		closed := rig.check(waitRoot).ClosedAt
		if closed == nil {
			t.Fatal("the check after its last look's pending has no close, want it closed not_run")
		}
		before := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
		rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: waitGeneration, ReadAt: closed.Add(-time.Second), Answer: &before})
		if check := rig.check(waitRoot); check.Open() {
			t.Fatalf("the check after a read made before its close = %+v, want it closed not_run: only a read after the close opens a look", check)
		}
		stored := rig.stored(waitRoot)
		if stored.Production == nil || stored.Production.Generation != waitGeneration || stored.Production.MergeSHA != waitRootMerge ||
			stored.Production.Outcome != record.CheckNotRun || len(stored.Checks) != 0 {
			t.Fatalf("the stored wait = %+v, want the production check alone, not_run, at generation %d and %s", stored, waitGeneration, waitRootMerge)
		}
		document, err := record.CloseWaitDocument(rig.issue(waitRoot))
		if err != nil || !strings.Contains(document, waitRootMerge) || !strings.Contains(document, "not_run") {
			t.Fatalf("close-wait.md = %q, %v; want it to name the production check's merge and not_run", document, err)
		}
		rig.fact(intake.ControllerTick{})
		told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-standing")
		if len(told) != 1 || !strings.Contains(told[0].Reason, "closed as not_run") || !strings.Contains(told[0].Reason, "Its way out is") {
			t.Fatalf("the daily notice = %+v, want it to name the production check, not_run, and its way out", told)
		}
		rig.now = rig.now.Add(24 * time.Hour)
		rig.fact(intake.ControllerTick{})
		if told := noticesOfKind(t, rig.pool, waitRoot, record.CloseWaitStandingNotice); len(told) != 2 ||
			!strings.Contains(told[1].Reason, "closed as not_run") {
			t.Fatalf("the next day's notices = %+v, want another notice about the production check alone", told)
		}
	})
	t.Run("no check of the issue's generation", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.seedCheck(waitRoot, waitGeneration-1, waitRootMerge, record.CheckRecorded)
		rig.ranOut(waitRoot, "close_read")
		rig.fact(intake.ControllerTick{})
		if got := rig.rows(waitRoot, "close_read"); got != 1 {
			t.Fatalf("close_read rows after the turn = %d, want one", got)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		if check := rig.check(waitRoot); check.Generation != waitGeneration || !check.Open() {
			t.Fatalf("the check after the turn's read = %+v, want one of generation %d open", check, waitGeneration)
		}
	})
}

// A counted read and a partial read both keep the wait visible without sending a no-result
// notice before a production check ends, even when the project runs no production check.
func TestAReadDoesNotSendANoResultNoticeBeforeAProductionCheckEnds(t *testing.T) {
	t.Parallel()
	t.Run("production check off", func(t *testing.T) {
		rig := newWaitRig(t, "")
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), passing("c-done", waitRootMerge)))
		if told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-no-result"); len(told) != 0 {
			t.Fatalf("close-wait-no-result notices at the first counted read = %+v, want none", told)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), passing("c-done", waitRootMerge)))
		if told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-no-result"); len(told) != 0 {
			t.Fatalf("close-wait-no-result notices after a second read = %+v, want none", told)
		}
	})
	t.Run("production check on", func(t *testing.T) {
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		if told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-no-result"); len(told) != 0 {
			t.Fatalf("close-wait-no-result notices at the first read with a production check = %+v, want none before its close", told)
		}
	})
	t.Run("after a read that counts in part", func(t *testing.T) {
		rig := newWaitRig(t, "")
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), passing("c-done", "")))
		if stored := rig.stored(waitRoot); stored.Unread == nil || len(stored.Checks) != 1 {
			t.Fatalf("the stored wait after a read that counts in part = %+v, want it unread with c-after listed", stored)
		}
		if told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-no-result"); len(told) != 0 {
			t.Fatalf("close-wait-no-result notices before a read counts = %+v, want none", told)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), passing("c-done", waitRootMerge)))
		if told := noticesOfKind(t, rig.pool, waitRoot, "close-wait-no-result"); len(told) != 0 {
			t.Fatalf("close-wait-no-result notices at the first read that counts = %+v, want none", told)
		}
	})
}

// A second open for the same merge and generation does nothing. A recorded pass at the
// same merge in an earlier generation is kept, but does not prevent a new check from opening.
func TestOpenCheckOpensOneCheckForEachGenerationAndMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	root := rig.issue(waitRoot)
	rig.seedCheck(waitRoot, waitGeneration-1, waitRootMerge, record.CheckRecorded)
	previous := rig.check(waitRoot)
	rig.now = rig.now.Add(time.Hour)
	open := func() {
		t.Helper()
		factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
			return rig.engine.openCheck(ctx, tx, root, root.Merge, false)
		})
	}
	open()
	first := rig.check(waitRoot)
	rig.now = rig.now.Add(time.Hour)
	open()
	if again := rig.check(waitRoot); !again.OpenedAt.Equal(first.OpenedAt) || again.Looks != 1 {
		t.Fatalf("the check after a second open = %+v, want the first, %s, untouched", again, first.OpenedAt)
	}
	if first.Generation != waitGeneration || !first.Open() || first.MergeSHA != waitRootMerge {
		t.Fatalf("the new check = %+v, want one of generation %d open on %s", first, waitGeneration, waitRootMerge)
	}
	if got := readNamedCheck(t, rig, previous); got.Generation != previous.Generation || got.Outcome != record.CheckRecorded || got.Open() {
		t.Fatalf("the earlier generation's check = %+v, want its recorded pass retained", got)
	}
}
