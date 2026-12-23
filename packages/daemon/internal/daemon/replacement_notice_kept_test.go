package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *podUpdateRig) refuseWorkspaceTaken() (lift func()) {
	r.t.Helper()
	for _, statement := range []string{
		`create function refuse_workspace_taken() returns trigger language plpgsql as $$
		begin
			if new.kind = '` + string(record.OutboxKindNotice) + `' and (new.payload::jsonb)->>'kind' = '` + string(record.WorkspaceTakenNotice) + `' then
				raise exception 'the store refuses the workspace-taken notice';
			end if;
			return new;
		end $$`,
		`create trigger refuse_workspace_taken before insert on outbox for each row execute function refuse_workspace_taken()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			r.t.Fatalf("make the store refuse the workspace-taken notice: %v", err)
		}
	}
	return func() {
		r.t.Helper()
		if _, err := r.pool.Exec(r.ctx, `drop trigger refuse_workspace_taken on outbox`); err != nil {
			r.t.Fatalf("lift the store's refusal: %v", err)
		}
	}
}

func (r *podUpdateRig) wantToldOnce(what string) {
	r.t.Helper()
	r.wantToldOnceNaming(what, passedOverCommit)
}

func (r *podUpdateRig) wantToldOnceNaming(what, naming string) {
	r.t.Helper()
	for range roundSweeps {
		r.tick()
	}
	told := r.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 || !strings.Contains(told[0].Reason, naming) {
		r.t.Fatalf("the architect was told %+v %s, want one workspace-taken notice naming %s", told, what, naming)
	}
}

func TestAWorkspaceTakenNoticeTheStoreRefusedGoesOutOnceTheStoreTakesIt(t *testing.T) {
	t.Parallel()

	t.Run("a_round's_replacement", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
		lift := rig.refuseWorkspaceTaken()
		rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
		rig.awaitReplacement(1, "of a round over a drift that breaks the pod")
		rig.wantRoundOpenWhileRefused()
		lift()
		rig.wantToldOnce("once the store takes the row")
		rig.wantRoundEnded()
	})

	t.Run("a_launch's_own_replacement", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
		lift := rig.refuseWorkspaceTaken()
		taken := movedFacetTaken(rig, "launch-op-1", roundUnpushed, nil)
		if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
			t.Fatalf("record what the launch takes: %v", err)
		}
		rig.s.tellLaunchTook(rig.ctx, taken)
		if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
			t.Fatalf("the store refused every workspace-taken notice, yet the outbox holds %+v", told)
		}
		rig.rt.ScriptSuspendedOver(podUpdatePod)
		lift()
		rig.wantToldOnce("once the store takes the row")
	})
}

func (r *podUpdateRig) wantRoundOpenWhileRefused() {
	r.t.Helper()
	for range roundSweeps {
		r.tick()
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := r.claimOf(role); c.UpdateRound != podUpdateRound {
			r.t.Fatalf("the %s records round %q while the store refuses the round's notice, want the round still open", role, c.UpdateRound)
		}
	}
	if told := r.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
		r.t.Fatalf("the store refused every workspace-taken notice, yet the outbox holds %+v", told)
	}
	r.drifts()
}

func (r *podUpdateRig) wantRoundEnded() {
	r.t.Helper()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		r.awaitSwept(role, "its round to end once its notice is queued", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

// The Legion reviewer's point D on fa9deb04: a round over a drift that breaks the pod replaces a pod
// whose disk is a kept volume that the issue's next pod mounts, over a read that found an unpushed
// commit. The store refuses the notice. The round stays open, and once the store takes
// the notice, the notice is the one the replacement built: the work is on the kept volume, which is
// still there.
func TestARoundWhoseNoticeTheStoreRefusedIsToldWhatItsReplacementFound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	lift := rig.refuseWorkspaceTaken()
	rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
	rig.awaitReplacement(1, "of a pod whose disk is a kept volume, over a drift that breaks the pod")
	rig.wantRoundOpenWhileRefused()
	lift()
	rig.wantToldOnce("once the store takes the row")
	rig.wantRoundEnded()
	told := rig.architectNotices(record.WorkspaceTakenNotice)
	if reason := told[0].Reason; !strings.Contains(reason, "the volume is still there") {
		t.Fatalf("the architect was told %q, want the notice the replacement built: the work is on the kept volume, which is still there", reason)
	}
}
