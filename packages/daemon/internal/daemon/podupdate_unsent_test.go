package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type unsentReportsRuntime struct {
	*fake.Runtime
	held runtime.UnsentReports
}

func (r *unsentReportsRuntime) UnsentReports(issue, pod string) runtime.UnsentReports {
	if issue != podUpdateIssue || pod != podUpdatePod {
		return runtime.UnsentReports{}
	}
	return r.held
}

func (r *podUpdateRig) holdsUnsent(held runtime.UnsentReports) *unsentReportsRuntime {
	pods := &unsentReportsRuntime{Runtime: r.rt, held: held}
	r.s.runtime = pods
	return pods
}

func TestPodUpdateWaitsForTheReportsThatOnlyTheDiskHolds(t *testing.T) {
	t.Parallel()
	role := claim.RoleImplementer
	unknown := []string{"the launcher of the implementer is not connected"}
	rounds := map[string]struct {
		open     func(t *testing.T) *podUpdateRig
		replaced func(*podUpdateRig) []fake.Call
	}{
		"through a process": {func(t *testing.T) *podUpdateRig {
			rig := newPodUpdateRig(t, readyWorker(role))
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(role, podUpdateRound)
			rig.settleAll()
			return rig
		}, (*podUpdateRig).replacements},
		"by issue": {podlessBreakingRound, (*podUpdateRig).issueReplacements},
	}
	for name, tc := range map[string]struct {
		held       runtime.UnsentReports
		knownAgain bool
		says       string
	}{
		"each launcher tells its reports":    {held: runtime.UnsentReports{Count: 2}, says: "2 unsent reports"},
		"one launcher tells its reports":     {held: runtime.UnsentReports{Count: 1, Unknown: unknown}, says: "1 unsent reports"},
		"no launcher tells them":             {held: runtime.UnsentReports{Unknown: unknown}, says: unknown[0]},
		"no launcher tells them for a while": {held: runtime.UnsentReports{Unknown: unknown}, knownAgain: true, says: unknown[0]},
	} {
		for by, round := range rounds {
			t.Run(name+" "+by, func(t *testing.T) {
				t.Parallel()
				rig := round.open(t)
				pods := rig.holdsUnsent(tc.held)

				rig.sweepsSettled(2)
				if calls := round.replaced(rig); len(calls) != 0 {
					t.Fatalf("the pod was replaced %d times, and its disk held reports without an answer", len(calls))
				}
				lines := loggedLines(t, rig.logs.String(), "was no longer due when its pod's launch turn came")
				if len(lines) == 0 {
					t.Fatalf("no line says why the pod stays:\n%s", rig.logs.String())
				}
				if reason, _ := lines[0]["reason"].(string); !strings.Contains(reason, podUpdatePod) || !strings.Contains(reason, tc.says) {
					t.Errorf("the pod stays because of %q, want the pod %s and %q", reason, podUpdatePod, tc.says)
				}

				if tc.knownAgain {
					pods.held = runtime.UnsentReports{}
					rig.sweepsSettled(1)
					if calls := round.replaced(rig); len(calls) != 1 {
						t.Fatalf("the pod is known to hold no report, and it was replaced %d times, want once", len(calls))
					}
					return
				}

				rig.clockAt(podUpdateBound.Add(time.Minute))
				rig.sweepsSettled(1)
				if calls := round.replaced(rig); len(calls) != 0 {
					t.Fatalf("an hour later the pod was replaced %d times, and its disk held reports without an answer", len(calls))
				}
				if notices := rig.stallNotices(); len(notices) != 0 {
					t.Errorf("the architect heard %q, want nothing: the wait ends by itself with the answer", notices)
				}
				pods.held = runtime.UnsentReports{}
				rig.sweepsSettled(1)
				if calls := round.replaced(rig); len(calls) != 1 {
					t.Fatalf("nothing holds the pod any more, and it was replaced %d times, want once", len(calls))
				}
			})
		}
	}
}

func TestALaunchStartsInThePodWhoseDiskHoldsReports(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		held runtime.UnsentReports
		at   time.Time
		ends bool
	}{
		"with a report, past the bound":           {held: runtime.UnsentReports{Count: 1}, at: podUpdateBound.Add(time.Minute)},
		"with a report, before the bound":         {held: runtime.UnsentReports{Count: 1}, at: podUpdateStart},
		"perhaps with a report, before the bound": {held: runtime.UnsentReports{Unknown: []string{"no answer"}}, at: podUpdateStart},
		"perhaps with a report, past the bound":   {held: runtime.UnsentReports{Unknown: []string{"no answer"}}, at: podUpdateBound.Add(time.Minute)},
		"without a report":                        {at: podUpdateStart, ends: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := podlessBreakingRound(t)
			rig.holdsUnsent(tc.held)
			rig.clockAt(tc.at)
			ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.tokens[claim.RoleImplementer], podUpdatePod, roundTestRepository)
			if err != nil || ends != tc.ends {
				t.Fatalf("the launch ends the pod: %t, %v; want %t", ends, err, tc.ends)
			}
		})
	}
}

func TestPodUpdateMatchesTheRetiredLaunchOfEachReport(t *testing.T) {
	t.Parallel()
	reportIssue := "LEG-7"
	refused := runtime.ReportAuthorityRefusal{Claim: mustClaimToken(t, reportIssue, claim.RoleImplementer), LauncherReportAuthorityRefusal: shimwire.LauncherReportAuthorityRefusal{
		Issue: reportIssue, Attempt: "a1", Launch: 2, BindingID: "b2",
	}}
	for _, tc := range []struct {
		name, issue, attempt, binding string
		claimIssue, teamIssue         string
		number                        uint64
		retired, want                 bool
	}{
		{name: "same retired launch", issue: "LEG-7", attempt: "a1", number: 2, binding: "b2", retired: true, want: true},
		{name: "same retired local launch without a served binding", issue: "LEG-7", attempt: "a1", number: 2, retired: true, want: true},
		{name: "same retired outside launch", issue: "LEG-7", attempt: "a1", claimIssue: "LEG-8", teamIssue: "LEG-8", number: 2, binding: "b2", retired: true, want: true},
		{name: "outside launch without a served binding", issue: "LEG-7", attempt: "a1", claimIssue: "LEG-8", teamIssue: "LEG-8", number: 2, retired: true},
		{name: "outside launch without visible team identity", issue: "LEG-7", attempt: "a1", claimIssue: "LEG-8", number: 2, retired: true},
		{name: "snapshot names another team", issue: "LEG-7", attempt: "a1", teamIssue: "LEG-8", number: 2, retired: true},
		{name: "another issue", issue: "LEG-8", attempt: "a1", number: 2, binding: "b2", retired: true},
		{name: "another number", issue: "LEG-7", attempt: "a1", number: 3, binding: "b2", retired: true},
		{name: "another local launch number without a served binding", issue: "LEG-7", attempt: "a1", number: 3, retired: true},
		{name: "another attempt", issue: "LEG-7", attempt: "a2", number: 2, binding: "b2", retired: true},
		{name: "another local attempt without a served binding", issue: "LEG-7", attempt: "a2", number: 2, retired: true},
		{name: "another binding", issue: "LEG-7", attempt: "a1", number: 2, binding: "b3", retired: true},
		{name: "same launch still open", issue: "LEG-7", attempt: "a1", number: 2, binding: "b2"},
		{name: "same local launch still open without a served binding", issue: "LEG-7", attempt: "a1", number: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := refused
			if tc.claimIssue != "" {
				sender.Claim = mustClaimToken(t, tc.claimIssue, claim.RoleImplementer)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: tc.issue, Attempts: []dispatch.WorkflowAttempt{
				{ID: tc.attempt, TeamIssue: tc.teamIssue, Launches: []dispatch.WorkflowLaunch{{Number: tc.number, BindingID: tc.binding, Retired: tc.retired}}},
			}}
			if got := retiredReportLaunch(snapshot, sender); got != tc.want {
				t.Fatalf("Dispatch retirement matches the saved report: %t, want %t", got, tc.want)
			}
		})
	}
}

type reportWorkflowFunc func(context.Context, string) (dispatch.WorkflowSnapshot, error)

func (f reportWorkflowFunc) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return f(ctx, issue)
}

func TestPodUpdateReadsReportRetirementBeforeTakingTheLaunchTurn(t *testing.T) {
	t.Parallel()
	role := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	worker := rig.claimOf(role)
	launch := recordsLaunchersTask(t, rig.st, worker, podUpdateIssue)
	initial := runtime.ReportAuthorityRefusal{Claim: worker.Token, LauncherReportAuthorityRefusal: shimwire.LauncherReportAuthorityRefusal{
		Key: "first", Issue: launch.Issue, Attempt: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID,
	}}
	another := initial
	another.Key = "another"
	pods := rig.holdsUnsent(runtime.UnsentReports{})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(role, podUpdateRound)
	rig.settleAll()

	var reads int
	readable := false
	rig.s.plan.reportWorkflows = reportWorkflowFunc(func(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
		reads++
		if issue != launch.Issue {
			t.Errorf("the sweep read %s, want %s", issue, launch.Issue)
		}
		if !readable {
			return dispatch.WorkflowSnapshot{}, errors.New("Dispatch is away")
		}
		return dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{
			{ID: launch.Attempt, Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Retired: true}}},
		}}, nil
	})
	rig.rt.HoldReplacePod(func() {
		pods.held = runtime.UnsentReports{Count: 2, AuthorityRefusals: []runtime.ReportAuthorityRefusal{initial, another}}
	})
	rig.sweepSettled()
	if replaced := len(rig.replacements()); reads != 0 || replaced != 0 {
		t.Fatalf("a refusal first seen at the launch turn caused %d Dispatch reads and %d replacements, want neither", reads, replaced)
	}

	rig.rt.HoldReplacePod(func() {
		if reads == 0 {
			t.Error("the pod reached the launch turn before the sweep read Dispatch")
		}
	})
	rig.sweepSettled()
	if replaced := len(rig.replacements()); reads != 1 || replaced != 0 {
		t.Fatalf("the sweep with an unreadable workflow made %d Dispatch reads and %d replacements, want one read and no replacement", reads, replaced)
	}

	readable = true
	rig.sweepSettled()
	if replaced := len(rig.replacements()); reads != 2 || replaced != 1 {
		t.Fatalf("after retirement is readable there have been %d Dispatch reads and %d replacements, want two reads and one replacement", reads, replaced)
	}
}
