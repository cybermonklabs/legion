package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
			rig.awaitAsked(role, podUpdateRound)
			rig.signal(role, "")
			rig.awaitClaim(role, "the round was answered", func(c supervise.Claim) bool { return c.UpdateSignalledAt != nil })
			return rig
		}, (*podUpdateRig).replacements},
		"by issue": {podlessBreakingRound, (*podUpdateRig).issueReplacements},
	}
	for name, tc := range map[string]struct {
		held       runtime.UnsentReports
		pastBound  bool
		knownAgain bool
		says       string
	}{
		"each launcher tells its reports":    {held: runtime.UnsentReports{Count: 2}, pastBound: true, says: "2 unsent reports"},
		"one launcher tells its reports":     {held: runtime.UnsentReports{Count: 1, Unknown: unknown}, pastBound: true, says: "1 unsent reports"},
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
				if calls := round.replaced(rig); len(calls) != 0 == tc.pastBound {
					t.Fatalf("past the bound the pod was replaced %d times; want it to stay: %t", len(calls), tc.pastBound)
				}
				if !tc.pastBound {
					if warned := loggedLines(t, rig.logs.String(), "not known if the disk holds unsent reports"); len(warned) != 1 || warned[0]["unknown"] != tc.says {
						t.Errorf("the pod went with a disk that nobody could read, and the lines about it are %v, want one with %q", warned, tc.says)
					}
					return
				}
				if notices := rig.notices(); len(notices) != 1 || !strings.Contains(notices[0].Reason, tc.says) {
					t.Errorf("past the bound the controller heard %+v, want one notice that says %q", notices, tc.says)
				}
				pods.held = runtime.UnsentReports{}
				rig.sweepsSettled(1)
				if calls := round.replaced(rig); len(calls) != 1 {
					t.Fatalf("each report has its answer, and the pod was replaced %d times, want once", len(calls))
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
		"perhaps with a report, past the bound":   {held: runtime.UnsentReports{Unknown: []string{"no answer"}}, at: podUpdateBound.Add(time.Minute), ends: true},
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
