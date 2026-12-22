package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A daemon that restarts between the boot's release of a launch the daemon before it left
// unfinished and the relaunch of that launch relaunches it at its own boot, though the claim is
// over. The launch is of a phase retro that runs on after its issue's close, on the claim and entry
// of its own run, the fixture TestBootRecoveryFencesTheContinuedPhaseRetro starts from
// (startedPhaseRetro): its issue closed while the daemon was down, so the release's write leaves
// the claim queued, over, and with the boot's relaunch owed (supervise.Claim.OwedBootRelaunch).
// The first boot stops there. The second boot reads the claims it restores (bootClaims),
// relaunches the unfinished launches as the boot does (launchUnfinished), and resumes the retro's
// exact session once.
//
// The control is an over claim that owes no relaunch, the tester of the same closed issue, queued
// with a session kept: the second boot reads it not, builds no machine of it and launches nothing
// of it. Without the boot's read of an over claim owing a relaunch, the second boot restores
// nothing and the retro's session is never resumed.
func TestARestartBetweenTheBootsReleaseAndItsRelaunchRelaunchesTheContinuedRetro(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const entry = startedRetroEntry
	f := newStartedPhaseRetro(t, entry)
	pool, records, st, issue, token, at, started := f.pool, f.records, f.st, f.issue, f.token, f.at, f.started
	tester := mustClaimToken(t, issue.Key, claim.RoleTester)
	if _, err := st.AdmitClaim(ctx, supervise.Claim{
		Token: tester, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleTester,
		State: supervise.StateQueued, Generation: 2, Session: "ses-tester", SessionFile: "/sessions/tester.jsonl",
	}); err != nil {
		t.Fatalf("write the control's tester, queued with its session kept: %v", err)
	}

	// The issue closes while the daemon is down; its retro runs on, on the claim and entry of its run.
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, changed, err := records.EndRun(ctx, tx, f.original.Ref, ""); err != nil || !changed {
			return fmt.Errorf("end the phase retro's run: changed %t, %v", changed, err)
		}
		closed := issue
		closed.Phase, closed.Status = phase.Done, record.DoneStatus
		if err := records.PutStanding(ctx, tx, closed, record.PhaseCopy{Phase: phase.Done}); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, issue.Key, issue.Generation, issue.Tree,
			at, started.Add(workflow.RetroAfterCloseBound), token, entry)
	}); err != nil {
		t.Fatalf("close the issue while keeping its retro's exact session: %v", err)
	}

	w := &workflowRuntime{pool: pool, records: records}
	boot := func() (*supervisor, *fake.Runtime) {
		rt := fake.NewRuntime()
		sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
		t.Cleanup(sup.stop)
		sup.deps = supervise.Deps{
			Runtime: rt, Conns: fake.NewConns(), Store: st, Clock: &hourClock{}, Log: quietLogger(),
			StepStands: w.stepStands, LeftWorkflow: record.OutOfWorkflow,
			Limits: supervise.Limits{LaunchFailures: 1, PromptFailures: 1, PromptRetires: 1},
			Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second,
				Probe: 5 * time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
			PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0),
			Specs: recordSpecs{read: w.recordedIssue},
		}
		return sup, rt
	}

	// The first boot releases the unfinished launch and stops before it relaunches it.
	first, _ := boot()
	parked, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || !parked.UnfinishedLaunch() {
		t.Fatalf("read the unfinished launch: found %t, %v, %+v", found, err, parked)
	}
	if _, err := first.restore(ctx, []supervise.Claim{parked}); err != nil {
		t.Fatalf("the first boot's restore: %v", err)
	}
	m, found := first.Machine(token)
	if !found {
		t.Fatal("the first boot built no machine of the retro's claim")
	}
	if released, err := m.ReleaseUnfinishedLaunch(ctx); err != nil || !released {
		t.Fatalf("the first boot's release: %t, %v", released, err)
	}
	first.stop()
	released, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || !released.OwedBootRelaunch() || !supervise.ClaimOver(&released) {
		t.Fatalf("premise: the release leaves the claim %s, over %t, relaunch owed at %v (found %t, %v); want it queued, over and owing the relaunch",
			released.State, released.Over, released.RelaunchOwedAt, found, err)
	}
	if control, found, err := st.ReadClaim(ctx, tester); err != nil || !found || !supervise.ClaimOver(&control) || control.OwedBootRelaunch() {
		t.Fatalf("premise: the control is %s, over %t, relaunch owed at %v (found %t, %v); want it queued and over, owing no relaunch",
			control.State, control.Over, control.RelaunchOwedAt, found, err)
	}

	// The second boot reads, restores and relaunches as the daemon's boot does.
	second, rt := boot()
	claims, err := bootClaims(ctx, st, "legion")
	if err != nil {
		t.Fatalf("the second boot's read of its claims: %v", err)
	}
	read := func(token claim.Token) bool {
		return slices.ContainsFunc(claims, func(c supervise.Claim) bool { return c.Token == token })
	}
	if !read(token) || read(tester) {
		t.Fatalf("the second boot read the retro's claim %t and the control's %t; want the claim owing the relaunch and not the control",
			read(token), read(tester))
	}
	waiting, err := second.restore(ctx, claims)
	if err != nil || !slices.Contains(waiting, token) {
		t.Fatalf("the second boot's restore: waiting %v, %v; want the retro's claim among the unfinished launches", waiting, err)
	}
	(&supervision{log: quietLogger(), supervisor: second, refreshGate: supervise.NewRefreshGate(0)}).launchUnfinished(ctx, waiting)
	if m, found := second.Machine(token); found {
		m.Wait()
	}
	resumes := rt.CallsOf("Resume")
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 0 || len(resumes) != 1 || resumes[0].Spec.Claim != token ||
		resumes[0].Spec.ResumeSessionFile != retroAgentSessionFile {
		t.Fatalf("the second boot's relaunch: Spawn=%v Resume=%v; want one resume of the retro's exact session", spawns, resumes)
	}
	if _, found := second.Machine(tester); found {
		t.Fatal("the second boot holds a machine of the control's tester, an over claim owing no relaunch")
	}
}
