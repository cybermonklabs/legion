package daemon

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	newRuntime := func(r *podUpdateRig) *sandbox.Runtime {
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
		r.s.runtime = &scopedRoundReplacementRuntime{Runtime: r.rt, issue: podUpdateIssue, target: token, actual: actual}
		return actual
	}
	newRuntime(rig)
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
	if cluster.pod(name) || cluster.diskID(name) != disk || !strings.Contains(rig.logs.String(), "test refuses deletion of a pending replacement") {
		t.Fatal("the replacement must take the real pod, keep its disk, and reach the refused receipt settlement")
	}
	pending, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(pending) != 1 || pending[0].Act != runtime.PodAct(podUpdatePod) {
		t.Fatalf("the refused settlement must leave the original replacement pending: %+v, err=%v", pending, err)
	}
	var encoded map[string]json.RawMessage
	var current replacementRecord
	if err := json.Unmarshal(pending[0].Record, &current); err != nil || current.OpenedAt == nil || !current.OpenedAt.Equal(*opened) ||
		current.Repository != podUpdateRepo {
		t.Fatalf("fixture needs a persisted replacement with its opening cutoff and original repository: %+v, err=%v", current, err)
	}
	if err := json.Unmarshal(pending[0].Record, &encoded); err != nil {
		t.Fatal(err)
	}
	delete(encoded, "openedAt")
	changed, err := rig.pool.Exec(rig.ctx, `update pod_replacements set record = record - 'openedAt'
		where project = $1 and issue = $2 and operation = $3 and record ? 'openedAt'`, podUpdateProject, podUpdateIssue, pending[0].Operation)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("omit only openedAt from the unfinished act, updated=%d, err=%v", changed.RowsAffected(), err)
	}
	legacy, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(legacy) != 1 || legacy[0].Operation != pending[0].Operation {
		t.Fatalf("the exact legacy record must still stand: %+v, err=%v", legacy, err)
	}
	var persisted map[string]json.RawMessage
	if err := json.Unmarshal(legacy[0].Record, &persisted); err != nil || !reflect.DeepEqual(encoded, persisted) {
		t.Fatalf("the legacy mutation must preserve every field except openedAt: %s, err=%v", legacy[0].Record, err)
	}

	next := rig.restart()
	next.s.log = next.log
	setPodUpdateCodexIssues(t, next.s, podUpdateIssue)
	next.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	actual := newRuntime(next)
	if state := actual.IssuePodProcess(podUpdateIssue, podUpdatePod); state != runtime.IssuePodProcessAbsent {
		t.Fatalf("the new runtime reads the original pod status as %v, want confirmed absent", state)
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
	if lost := unansweredRoundWorkers(next.snapshot(), podUpdateRound); len(lost) != 0 {
		t.Fatalf("all members answered, so no substitute gone report applies: %+v", lost)
	}

	newPodUpdateRoute(t, next.s, next.sup, next.log).refused(podUpdateIssue, http.StatusConflict, "POD_UPDATE_ADMISSION_CONFLICT")
	next.settleAll()
	if cutoff := roundOpenedAt(next.snapshot(), podUpdateRound); cutoff == nil || !cutoff.Equal(*opened) {
		t.Errorf("the refused request erased the legacy act's only opening cutoff: got %v, want %v", cutoff, *opened)
	}
	if rows, err := next.st.PodReplacements(next.ctx, podUpdateProject); err != nil || !reflect.DeepEqual(rows, legacy) {
		t.Errorf("the request changed the old act or read: records=%+v, err=%v", rows, err)
	}
	if messages := next.messages(); len(messages) != 0 {
		t.Errorf("the refusal must not write an outcome while the act stands: messages=%q", messages)
	}

	lift()
	next.sweepsSettled(roundSweeps)
	line := scopedReplacementOutcome(t, next)
	if messages := next.messages(); len(messages) != 0 || line["diskRecovery"] != "kept" || line["keptVolume"] != true {
		t.Fatalf("want one confirmed kept-volume outcome and no unrelated disappearance report: outcome=%+v messages=%q", line, messages)
	}
	if roundOpenedAt(next.snapshot(), podUpdateRound) != nil || next.replacementRecords() != 0 || cluster.pod(name) || cluster.diskID(name) != disk {
		t.Fatal("the original replacement must settle its answered round and act without changing the retained disk")
	}
	cluster.requireServed(t)
}
