package daemon

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	lift := rig.refuseWorkspaceTaken()
	rig.answerRound(roundBreakingDrift, roles...)
	opened := roundOpenedAt(rig.snapshot(), podUpdateRound)
	if opened == nil {
		t.Fatal("the answered round must persist its opening cutoff")
	}
	rig.sweepsSettled(1)
	if cluster.pod(name) || cluster.diskID(name) != disk || !strings.Contains(rig.logs.String(), "the store refuses the workspace-taken notice") {
		t.Fatal("the replacement must take the real pod, keep its disk, and reach the refused notice insert")
	}
	pending, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(pending) != 1 || pending[0].Act != runtime.PodAct(podUpdatePod) {
		t.Fatalf("the refused insert must leave the original replacement pending: %+v, err=%v", pending, err)
	}
	var encoded map[string]json.RawMessage
	var current replacementRecord
	if err := json.Unmarshal(pending[0].Record, &current); err != nil || current.OpenedAt == nil || !current.OpenedAt.Equal(*opened) ||
		current.At.IsZero() || current.Repository != podUpdateRepo || !slices.Contains(current.Commits, passedOverCommit) {
		t.Fatalf("fixture needs a real persisted read with its opening cutoff, original repository and commit: %+v, err=%v", current, err)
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
	if lost := lostClaims(next.snapshot(), podUpdateRound, next.s.roundPodHoldsEarlierWork(next.ctx, podUpdateIssue, podUpdateRound)); len(lost) != 0 {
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
	if messages, notes := next.messages(), next.architectNotices(record.WorkspaceTakenNotice); len(messages)+len(notes) != 0 {
		t.Errorf("the refusal must not write any outcome while the act stands: messages=%q, notices=%+v", messages, notes)
	}

	lift()
	next.sweepsSettled(roundSweeps)
	notes := next.architectNotices(record.WorkspaceTakenNotice)
	if messages := next.messages(); len(notes) != 1 || len(messages) != 0 {
		t.Fatalf("want exactly the original workspace-taken outcome, notices=%+v, unrelated gone reports=%q", notes, messages)
	}
	reason := notes[0].Reason
	for _, want := range []string{"the volume is still there", passedOverCommit, podUpdateOldWorkspace, podUpdateCorrectedRepo} {
		if !strings.Contains(reason, want) {
			t.Errorf("replay of the old read omitted %q: %s", want, reason)
		}
	}
	if strings.Contains(reason, "cannot determine whether its disk survived") {
		t.Errorf("replay treated the original retained disk as unknown: %s", reason)
	}
	if roundOpenedAt(next.snapshot(), podUpdateRound) != nil || next.replacementRecords() != 0 || cluster.pod(name) || cluster.diskID(name) != disk {
		t.Fatal("the original notice must settle its answered round and act without changing the retained disk")
	}
	cluster.requireServed(t)
}
