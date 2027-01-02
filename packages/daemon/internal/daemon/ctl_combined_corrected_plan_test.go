package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const ctlCombinedQuietFor = 1500 * time.Millisecond

func (r *ctlCombinedRig) ctlCombinedLaterStarts(from int) int {
	n := 0
	for _, started := range r.ctlCombinedStarts(from) {
		if strings.HasPrefix(started, string(ctlCombinedLaterRole)+" ") {
			n++
		}
	}
	return n
}

func (r *ctlCombinedRig) ctlCombinedStaysRefused(stage, refused string, from, told int, reason string) {
	t := r.t
	t.Helper()
	if testwait.Holds(ctlCombinedQuietFor, testwait.Poll, func() bool {
		return r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt != refused || r.ctlCombinedLaterStarts(from) != 0
	}) {
		t.Fatalf("%s: the later task holds attempt %s after %d starts, want the refused attempt %s and no start",
			stage, r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt, r.ctlCombinedLaterStarts(from), refused)
	}
	r.ctlCombinedArchitectTold(told, reason)
}

func (r *ctlCombinedRig) ctlCombinedRefusedKept(stage string, refused ...string) {
	t := r.t
	t.Helper()
	view := readTypedPlan(t, r.client, r.key)
	for _, id := range refused {
		a := attestationAttempt(t, view, id)
		if a.Current || a.Report != nil || slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Session != "" }) {
			t.Fatalf("%s: the refused attempt %s = %+v, want it kept beside the current attempt with no report and no bound session", stage, id, a)
		}
	}
}

func (r *ctlCombinedRig) ctlCombinedModelGoneByVersion(version int, refused string, trace ctlCombinedTrace) string {
	t := r.t
	t.Helper()
	from := len(r.rt.Calls())
	r.ctlCombinedSelect(version, ctlCombinedPlanOf(r.key, "Audit the build again.", ctlCombinedRetired))
	var next string
	if !testwait.Holds(ctlCombinedBound, testwait.Poll, func() bool {
		next = r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt
		return next != "" && next != refused
	}) {
		t.Fatalf("the version that changes the later task's model left it on the refused attempt %s; want a new attempt after it", refused)
	}
	reason := fmt.Sprintf("task role %q uses unavailable model %q", ctlCombinedLaterRole, ctlCombinedRetired)
	if attempt := r.ctlCombinedRefused(reason, refused); attempt != next {
		t.Fatalf("the launch without the later task's model refused attempt %s, want the new attempt %s", attempt, next)
	}
	if a := attestationAttempt(t, readTypedPlan(t, r.client, r.key), next); a.Previous != refused {
		t.Fatalf("the attempt the model's version opened follows %q, want the refused attempt %s", a.Previous, refused)
	}
	r.ctlCombinedArchitectTold(2, reason)
	r.ctlCombinedKept("the version that names a model the deployment does not list", from, trace.build, trace.test)
	r.ctlCombinedRefusedKept("the version that names a model the deployment does not list", refused)
	return next
}

func (r *ctlCombinedRig) ctlCombinedCorrected(version int, refused string) attestationTask {
	t := r.t
	t.Helper()
	from := len(r.rt.Calls())
	r.ctlCombinedSelect(version, ctlCombinedPlanOf(r.key, "Audit the build again.", ctlCombinedListed))
	check := r.ctlCombinedTakeLater()
	next := attestationAttempt(t, readTypedPlan(t, r.client, r.key), check.start.Run)
	model := lastLaunch(t, r.rt, check.worker.token).Model
	if check.start.Run == refused || next.Previous != refused || check.start.Launch != 1 || r.ctlCombinedLaterStarts(from) != 1 ||
		model != ctlCombinedListed || len(next.Launches) != 1 || next.Launches[0].Session != check.saved.Session {
		t.Fatalf("the corrected version started the later task %d times: attempt %s launch %d after %q on %s with launches %+v; want one start of a new attempt after %s, launch 1 on %s",
			r.ctlCombinedLaterStarts(from), check.start.Run, check.start.Launch, next.Previous, model, next.Launches, refused, ctlCombinedListed)
	}
	return check
}

func (r *ctlCombinedRig) ctlCombinedReplayed(version int, check ctlCombinedTaskAgent, trace ctlCombinedTrace) {
	t := r.t
	t.Helper()
	from := len(r.rt.Calls())
	if status, body := r.registerPlan(r.artifact, version); status != http.StatusOK {
		t.Fatalf("select version %d of the story's plan again = %d %s, want 200", version, status, body)
	}
	r.d.stop()
	booted := r.ctlCombinedBoot()
	if testwait.Holds(ctlCombinedQuietFor, testwait.Poll, func() bool {
		return r.ctlCombinedLaterStarts(from) != 0 || r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt != check.start.Run
	}) {
		t.Fatalf("a replay of the corrected version and a boot left the later task at attempt %s after %d more starts, want attempt %s started once",
			r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt, r.ctlCombinedLaterStarts(from), check.start.Run)
	}
	r.ctlCombinedKept("the replay of the corrected version and a boot", booted, trace.build, trace.test, check)
}

func (r *ctlCombinedRig) ctlCombinedRunningKept(version int, check ctlCombinedTaskAgent) {
	t := r.t
	t.Helper()
	from := len(r.rt.Calls())
	r.ctlCombinedSelect(version, ctlCombinedPlanOf(r.key, "Audit the build once more.", ctlCombinedRetired))
	moved := func() bool {
		c := r.ctlCombinedClaim(check.worker.token)
		return r.ctlCombinedLaterStarts(from) != 0 || r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt != check.start.Run ||
			c.State != supervise.StateWorking || c.Locator == nil || c.Locator.Incarnation != check.saved.ProcessLocator.Incarnation ||
			c.Generation != check.saved.ProcessGeneration
	}
	if testwait.Holds(ctlCombinedQuietFor, testwait.Poll, moved) {
		c := r.ctlCombinedClaim(check.worker.token)
		t.Fatalf("a version that changes the model of the running later task left it %s at generation %d with locator %+v on attempt %s after %d more starts; want its process %s in its turn on attempt %s",
			c.State, c.Generation, c.Locator, r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt, r.ctlCombinedLaterStarts(from),
			check.saved.ProcessLocator.Incarnation, check.start.Run)
	}
}

func TestACorrectedPlanStartsTheRefusedLaterTaskOnceAndNoOtherVersionDoes(t *testing.T) {
	t.Parallel()
	r := newCtlCombinedRig(t)
	open := r.ctlCombinedTake()
	trace := ctlCombinedTrace{build: open.build, test: open.test}
	trace.test = r.ctlCombinedRoleGoneAtBoot(trace)
	roleGone := r.ctlCombinedLaterSlot(readTypedPlan(t, r.client, r.key)).Attempt
	roleReason := fmt.Sprintf("task role %q is undefined for %s", ctlCombinedLaterRole, r.key)

	r.repo.Commit(t, "main", map[string]string{repositoryRolePath(ctlCombinedLaterRole): ctlCombinedRoleFile(ctlCombinedListed)},
		"Define the auditor again")
	from := len(r.rt.Calls())
	r.ctlCombinedSelect(2, ctlCombinedPlanOf(r.key, "Audit the build again.", ""))
	r.d.stop()
	r.cfg.Models = []string{ctlCombinedListed}
	booted := r.ctlCombinedBoot()
	r.ctlCombinedStaysRefused("the role back, a version that changes only the later task's text, and a boot", roleGone, from, 1, roleReason)
	r.ctlCombinedKept("the boot after the version that changes only the text", booted, trace.build, trace.test)

	modelGone := r.ctlCombinedModelGoneByVersion(3, roleGone, trace)
	trace.check = ctlCombinedTaskAgent{r.ctlCombinedCorrected(4, modelGone)}
	r.ctlCombinedRefusedKept("the corrected version", roleGone, modelGone)
	r.ctlCombinedReplayed(4, trace.check, trace)
	r.ctlCombinedRunningKept(5, trace.check)

	view := readTypedPlan(t, r.client, r.key)
	current := r.ctlCombinedLaterSlot(view).Attempt
	launches := attestationAttempt(t, view, current).Launches
	if len(launches) != 1 || launches[0].Placement == nil || launches[0].Placement.Revision == "" {
		t.Fatalf("the corrected attempt %s holds launches %+v, want one launch bound to a revision", current, launches)
	}
	receipt := trace.check.submit(t, r.client, report.Facts{Summary: "Audited the build.", Commit: launches[0].Placement.Revision})
	if kept := attestationAttempt(t, readTypedPlan(t, r.client, r.key), current); receipt.Run != current || kept.Report == nil || kept.Report.ID != receipt.ID {
		t.Fatalf("the later task's report %s for run %s left the corrected attempt %s with report %+v, want that report on it", receipt.ID, receipt.Run, current, kept.Report)
	}
	r.ctlCombinedRefusedKept("the later task's report", roleGone, modelGone)
	told, copies := r.ctlCombinedTold()
	if len(told) != 2 || copies != 0 || told[0].Failure == nil || !strings.Contains(told[0].Failure.Detail, roleReason) ||
		told[1].Failure == nil || !strings.Contains(told[1].Failure.Detail, string(ctlCombinedRetired)) {
		t.Fatalf("after the later task's report the architect was told %+v and the controller got %d copies; want the missing role's reason, then the missing model's, and no copy",
			told, copies)
	}
}
