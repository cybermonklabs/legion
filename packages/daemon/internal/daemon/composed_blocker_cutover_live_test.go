//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

//nolint:paralleltest // it sets LEGION_E2E_COMPOSED_EVIDENCE, where its scratch Dispatch and daemons write their logs.
func TestComposedBlockerDeliveryCutover(t *testing.T) {
	testdb.ServerDSN(t)
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if dir == "" {
			dir = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	}
	f := newComposedOutside(t, "blocker-delivery-cutover")
	f.withholdControllerTicks()
	clock := &composedCutoverClock{}
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		tune := rig.tune
		rig.tune = func(o *overrides) {
			tune(o)
			o.clock = clock
		}
	}
	premature := os.Getenv("LEGION_E2E_BLOCKER_MERGE_BEFORE_CUTOVER") == "1"
	if premature {
		enableComposedPlannedBlockerDelivery(t, f.board)
	}
	listener := f.deliveryListener()
	f.home.boot()
	f.other.boot()

	type pair struct {
		blocker, waiter scratchIssue
		pull            composedPull
	}
	var starts []composedWorkerStart
	var receipts []report.Receipt
	prepare := func(label, branch, base string) pair {
		t.Helper()
		blocker := f.issue(f.home, "Producer for "+label, "backlog", "")
		waiter := f.issue(f.other, "Waiter for "+label, "backlog", "")
		guard := f.issue(f.home, "Keep the verification pending for "+label, "backlog", "")
		pull := f.openDeliveryPull(listener, blocker.Key, branch, base)
		task := composedOutsideTask("work")
		task["merges"], task["repository"], task["pull_request"] = true, composedSourceRepo, pull.number
		check := composedTaskAs("verification", "reviewer", "dispatch://"+guard.Key)
		f.ownerPlan("original-plan-"+branch, blocker.Key, f.document(blocker.Key, "work", "verification"), 1, task, check)
		f.selectAs("waiting-plan-"+branch, composedTeam{rig: f.other}, waiter.Key, uuid.NewString(),
			composedPlanBody("default", "", 0, composedOutsideTask("dependent")), http.StatusOK)
		f.other.patch(waiter.Key, asPerson, map[string]any{"blocked_by": []string{blocker.Key}})
		f.other.approve(waiter.PrimaryArtifactID)
		f.other.addLabel(waiter.Key, asPerson, "legion")
		f.other.setStatus(waiter.Key, "todo")
		f.admitWithApprovedSpec(f.home, blocker)
		worker := f.worker(f.home, blocker.Key, claim.RoleImplementer)
		f.assertStart(worker, blocker.Key, f.workflow("blocker-attempt-"+branch, blocker.Key).slot(t, "work"))
		starts = append(starts, worker.start)
		receipts = append(receipts, f.report(worker, report.Facts{Summary: label, Commit: pull.head, Body: `{}`, PullRequest: pull.result()}))
		return pair{blocker, waiter, pull}
	}
	assertHeld := func(label string, row pair) {
		t.Helper()
		raw := f.callWith(f.clients[f.other], label+"-"+row.waiter.Key, http.MethodGet,
			"/api/v2/issues/"+row.waiter.Key+"/workflow", nil, http.StatusOK)
		var snapshot struct {
			Issue     string                      `json:"issue"`
			Admission *dispatch.WorkflowAdmission `json:"admission"`
		}
		if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Issue != row.waiter.Key ||
			snapshot.Admission == nil || snapshot.Admission.Eligible ||
			!slices.Equal(snapshot.Admission.BlockedBy, []string{row.blocker.Key}) {
			t.Fatalf("%s released %s before its blocker %s: %s (%v)", label, row.waiter.Key, row.blocker.Key, raw, err)
		}
		if slot := f.workflow(label+"-attempt-"+row.waiter.Key, row.waiter.Key).slot(t, "dependent"); slot.Attempt != "" {
			t.Fatalf("%s took %s while the issue was blocked: %+v", label, row.waiter.Key, slot)
		}
		for _, launch := range f.workerRuntimes[f.other].launchesFor(row.waiter.Key) {
			if launch.spec.Role == claim.RoleImplementer {
				t.Fatalf("%s started %s before release", label, launch.spec.Claim)
			}
		}
	}
	started := func(label string, row pair) composedWorker {
		t.Helper()
		worker := f.worker(f.other, row.waiter.Key, claim.RoleImplementer)
		f.assertStart(worker, row.waiter.Key, f.workflow(label+"-"+row.waiter.Key, row.waiter.Key).slot(t, "dependent"))
		starts = append(starts, worker.start)
		return worker
	}

	deploy := prepare("the legacy deploy-only hold", "before-cutover-deploy", "main")
	code := prepare("the legacy plain code blocker", "before-cutover-code", "main")
	for _, row := range []pair{deploy, code} {
		assertHeld("before-any-merge", row)
		f.landDeliveryPull(listener, row.pull.branch, row.pull, true)
		if premature {
			started("premature-cutover-start", row)
		}
		assertHeld("after-protected-merge-before-cutover", row)
	}
	clock.advance(24 * time.Hour)
	for _, row := range []pair{deploy, code} {
		f.home.setStatus(row.blocker.Key, "done")
		started("after-blocker-done", row)
	}
	var removed struct {
		Key       string   `json:"key"`
		BlockedBy []string `json:"blocked_by"`
	}
	current := f.other.issue(deploy.waiter.Key)
	dispatchCallAs(t, f.board.base, http.MethodPatch, "/api/v1/issues/"+deploy.waiter.Key,
		map[string]any{"blocked_by": []string{}, "expected_sequence": current.LastSeq}, &removed, asPerson)
	if removed.Key != deploy.waiter.Key || len(removed.BlockedBy) != 0 {
		t.Fatalf("the cutover retained the legacy deploy-only hold of %s: %+v", deploy.waiter.Key, removed)
	}
	enableComposedPlannedBlockerDelivery(t, f.board)
	f.gitHome.Commit(t, "integration", map[string]string{"integration.txt": "intermediate integration\n"}, "Create the intermediate branch")
	intermediate := prepare("the intermediate merge control", "after-cutover-intermediate", "integration")
	assertHeld("before-intermediate-merge", intermediate)
	f.landDeliveryPull(listener, intermediate.pull.branch, intermediate.pull, false)
	assertHeld("after-intermediate-merge", intermediate)

	protected := prepare("the protected code dependency after cutover", "after-cutover-protected", "main")
	assertHeld("before-protected-delivery", protected)
	landed := f.landDeliveryPull(listener, protected.pull.branch, protected.pull, true)
	worker := started("after-protected-delivery", protected)
	view := f.workflow("protected-delivery-at-start", protected.waiter.Key)
	assertWholeIssueFinalizations(t, view, worker.start.Attempt, protected.blocker.Key, landed)
	if state := f.home.issue(protected.blocker.Key).Status; state != "in_progress" {
		t.Fatalf("blocker %s was %s at the dependent start, want in_progress", protected.blocker.Key, state)
	}
	ticks := controllerTicks(t, f.home.pool) + controllerTicks(t, f.other.pool)
	if ticks != 0 {
		t.Fatalf("the protected merge needed %d controller ticks, want zero", ticks)
	}
	composedCapture(t, f.name+"-event-only-start.json", map[string]any{
		"blocker": protected.blocker.Key, "waiter": protected.waiter.Key, "attempt": worker.start.Attempt,
		"finalization_event": landed.Evidence, "merge": landed.Merge, "controller_ticks": ticks,
	})
	clock.advance(24 * time.Hour)
	f.home.setStatus(protected.blocker.Key, "done")
	f.finish(starts, receipts)
}

func (f *composedOutside) withholdControllerTicks() {
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		tune := rig.tune
		rig.tune = func(o *overrides) {
			tune(o)
			o.controllerTicks = make(chan time.Time)
		}
	}
}

type composedCutoverClock struct {
	leftClock
	supervise.RealClock
}

func (c *composedCutoverClock) Now() time.Time { return c.leftClock.Now() }

func (c *composedCutoverClock) At(at time.Time, run func()) supervise.Cancel {
	return c.AfterFunc(at.Sub(c.Now()), run)
}
