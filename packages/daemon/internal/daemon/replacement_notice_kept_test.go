package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *podUpdateRig) refuseReplacementFinish() func() {
	r.t.Helper()
	for _, statement := range []string{
		`create function refuse_replacement_finish() returns trigger language plpgsql as $$
		begin
			raise exception 'test refuses deletion of a pending replacement';
		end $$`,
		`create trigger refuse_replacement_finish before delete on pod_replacements for each row execute function refuse_replacement_finish()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			r.t.Fatal(err)
		}
	}
	return func() {
		r.t.Helper()
		if _, err := r.pool.Exec(r.ctx, `drop trigger refuse_replacement_finish on pod_replacements`); err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestAReplacementStaysPendingUntilItsFinishCommits(t *testing.T) {
	t.Parallel()
	for _, keptVolume := range []bool{false, true} {
		name := "ephemeral volume"
		if keptVolume {
			name = "retained volume"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			if keptVolume {
				rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))
			}
			lift := rig.refuseReplacementFinish()
			rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
			rig.awaitReplacement(1, "before the store rejects settlement")
			rig.wantRoundOpenWhileRefused()
			lift()
			rig.wantRoundEnded()
			if pending, calls := rig.replacementRecords(), len(rig.replacements()); pending != 0 || calls != 1 {
				t.Fatalf("pending replacements = %d and replacement calls = %d, want zero and one", pending, calls)
			}
			if keptVolume && !rig.rt.IssueKeepsVolume(podUpdateIssue, podUpdateStart) {
				t.Fatal("a pod-only replacement took the Sandbox volume")
			}
		})
	}
}

func TestALaunchReplacementSettlesAfterTheStoreRecovers(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	lift := rig.refuseReplacementFinish()
	taken := movedFacetTaken(rig, "launch-op-1")
	if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
		t.Fatal(err)
	}
	rig.s.tellLaunchTook(rig.ctx, taken)
	if pending := rig.replacementRecords(); pending != 1 {
		t.Fatalf("pending replacements after refused finish = %d, want one", pending)
	}
	rig.rt.ScriptSuspendedOver(podUpdatePod)
	lift()
	rig.sweepsSettled(roundSweeps)
	if pending := rig.replacementRecords(); pending != 0 {
		t.Fatalf("pending replacements after reconciliation = %d, want none", pending)
	}
}

func (r *podUpdateRig) wantRoundOpenWhileRefused() {
	r.t.Helper()
	r.sweepsSettled(roundSweeps)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := r.claimOf(role); c.UpdateRound != podUpdateRound {
			r.t.Fatalf("%s records round %q before settlement, want %q", role, c.UpdateRound, podUpdateRound)
		}
	}
	if pending := r.replacementRecords(); pending != 1 {
		r.t.Fatalf("pending replacements before settlement = %d, want one", pending)
	}
	r.drifts()
}

func (r *podUpdateRig) wantRoundEnded() {
	r.t.Helper()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		r.awaitSwept(role, "its round to end once the replacement settles", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}
