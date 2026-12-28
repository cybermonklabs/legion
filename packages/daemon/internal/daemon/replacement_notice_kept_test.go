package daemon

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *podUpdateRig) refuseReplacementFinish() func() {
	r.t.Helper()
	for _, statement := range []string{
		`create function refuse_replacement_finish() returns trigger language plpgsql as $$
		begin
			raise exception 'test refuses deletion of a pending replacement';
		end $$`,
		`create trigger refuse_replacement_finish before update or delete on pod_replacements for each row execute function refuse_replacement_finish()`,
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

func TestScopedControllerRefusalPreservesALegacyKeptVolumeCutoff(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]))
	token := rig.tokens[roles[0]]
	name := sandbox.SandboxName(token)
	object := keptIssueSandbox(name, "sandbox-with-retained-volume", podUpdateIssue, podUpdateIssue, "Running")
	object["metadata"].(map[string]any)["creationTimestamp"] = podUpdateStart.Add(-time.Minute).Format(time.RFC3339)
	cluster := scopedReviewPodAPI(t, object, podUpdatePod, podUpdateRepo)
	cluster.run(t)
	disk := cluster.diskID(name)
	if disk == "" {
		t.Fatal("the old release must hold a globally kept issue disk")
	}
	newRuntime := func(r *podUpdateRig) *scopedRoundReplacementRuntime {
		opts := issueSandboxOptions(t, r.st, quietLogger())
		opts.Sandbox = sandbox.SandboxConfig{
			Type: sandbox.SandboxMicroVM,
			MicroVM: &sandbox.MicroVM{
				ComputeClass: "example-microvm", StorageClass: "example-microvm-rwo",
				RuntimeClass: "microvm", DefaultMemory: 256, KeepVolume: true,
			},
		}
		actual, err := sandbox.New(t.Context(), sandboxRESTConfig(cluster.serve(t)), opts)
		if err != nil {
			t.Fatal(err)
		}
		rt := &scopedRoundReplacementRuntime{Runtime: r.rt, issue: podUpdateIssue, target: token, actual: actual}
		r.s.runtime = rt
		return rt
	}
	rt := newRuntime(rig)
	for _, role := range roles {
		rig.rt.ScriptPodRepository(rig.tokens[role], podUpdateRepo)
	}
	lift := rig.refuseReplacementFinish()
	rig.answerRound(roundBreakingDrift, roles...)
	opened := roundOpenedAt(rig.snapshot(), podUpdateRound)
	if opened == nil {
		t.Fatal("the answered round must persist its opening cutoff")
	}
	rig.sweepsSettled(1)
	if rt.mark != runtime.Marked || cluster.roundDisplacedPod(name) != podUpdatePod || cluster.diskID(name) != disk {
		t.Fatalf("the replacement must mark its decision over the real pod on the Sandbox and keep its disk: mark=%s round-displaced=%q disk=%q",
			rt.mark, cluster.roundDisplacedPod(name), cluster.diskID(name))
	}
	pending, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(pending) != 1 || pending[0].Act != runtime.PodAct(podUpdatePod) {
		t.Fatalf("the refused finish must leave the original replacement pending: %+v, err=%v", pending, err)
	}

	next := rig.restart()
	setPodUpdateCodexIssues(t, next.s, podUpdateIssue)
	next.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	actual := newRuntime(next).actual
	if _, err := actual.IssuePodDrift(next.ctx, podUpdateIssue, podUpdatePod, roles); !errors.Is(err, runtime.ErrPodDecided) {
		t.Fatalf("the new runtime reads the original pod's drift as %v, want the round's decision over it", err)
	}
	if recovered := actual.IssueVolumeRecovery(podUpdateIssue, *opened); !recovered.Kept || recovered.BlockedBy != "" {
		t.Fatalf("the old cutoff must independently recognize the compatible retained disk: %+v", recovered)
	}
	for _, role := range roles {
		c, found, err := next.st.ReadClaim(next.ctx, next.tokens[role])
		if err != nil || !found || c.UpdateRound != podUpdateRound || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(*opened) ||
			c.UpdateSignalledAt == nil || c.UpdateRepository.StringOrEmpty() != podUpdateRepo {
			t.Fatalf("%s must restore an answered member with the only remaining cutoff: found=%t round=%q repository=%s err=%v", role, found, c.UpdateRound, c.UpdateRepository, err)
		}
	}

	newPodUpdateRoute(t, next.s, next.sup, next.log).refused(podUpdateIssue, http.StatusConflict, "POD_UPDATE_ADMISSION_CONFLICT")
	next.settleAll()
	if cutoff := roundOpenedAt(next.snapshot(), podUpdateRound); cutoff == nil || !cutoff.Equal(*opened) {
		t.Errorf("the refused request erased the legacy act's only opening cutoff: got %v, want %v", cutoff, *opened)
	}
	if rows, err := next.st.PodReplacements(next.ctx, podUpdateProject); err != nil || !reflect.DeepEqual(rows, pending) {
		t.Errorf("the request changed the old act or read: records=%+v, err=%v", rows, err)
	}
	if messages := next.messages(); len(messages) != 0 {
		t.Errorf("the refusal must not write any outcome while the act stands: messages=%q", messages)
	}

	lift()
	next.sweepsSettled(roundSweeps)
	if messages := next.messages(); len(messages) != 0 {
		t.Fatalf("the settled act must write no gone report, got %q", messages)
	}
	if roundOpenedAt(next.snapshot(), podUpdateRound) != nil || next.replacementRecords() != 0 || cluster.roundDisplacedPod(name) != podUpdatePod || cluster.diskID(name) != disk {
		t.Fatal("the replay must settle its answered round and act, leave the decision over the pod to its next launch, and keep the retained disk")
	}
	cluster.requireServed(t)
}

func (a *issueSandboxAPI) roundDisplacedPod(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	meta, _ := a.objects["sandboxes"][name]["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	pod, _ := annotations["legion.dev/round-displaced-pod"].(string)
	return pod
}
