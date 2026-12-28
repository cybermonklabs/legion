package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestAReleaseThatLeavesASandboxOverAnActItCannotSettleKeepsTheActsItLeftInItsStoredResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   runtime.ActState
		left    []string
		deleted bool
	}{
		{name: "an act the runtime cannot settle", state: runtime.ActUncertain, left: []string{"op-standing", "op-made"}},
		{name: "every act settled", state: runtime.ActNotMade, deleted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateReady,
				Locator: workingPane(token), ActivityAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			standing := store.PodReplacement{Operation: "op-standing", Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-sandbox-208")}
			made := store.PodReplacement{Operation: "op-made", Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-made-208")}
			elsewhere := store.PodReplacement{Operation: "op-elsewhere", Issue: "LEGION-209", PodUID: "uid-209", Act: runtime.VolumeAct("uid-sandbox-209")}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
				stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
					Session: "ses_implementer", State: supervise.StateReady}},
				replacements: []store.PodReplacement{standing, made, elsewhere}}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
				Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}, unpushed: &runtime.UnpushedWork{},
				acts: map[runtime.RecordedAct]runtime.ActState{standing.Act: tc.state, made.Act: runtime.ActMade, elsewhere.Act: runtime.ActUncertain}}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if _, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, false); err != nil || !started {
				t.Fatalf("Start = started %v, %v; want the release started", started, err)
			}
			var raw json.RawMessage
			select {
			case raw = <-records.finished:
			case <-time.After(time.Minute):
				t.Fatal("the release did not record its finish")
			}
			var stored struct {
				LeftOver []string `json:"leftOver"`
			}
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			view, err := api.ProjectReleaseResponseOf(store.ProjectRelease{ID: 1, Result: raw})
			if err != nil {
				t.Fatal(err)
			}
			line := releaseLine(t, view, "legion-legion-legion-208")
			if line.Deleted() != tc.deleted {
				t.Fatalf("the pod's line is %s, want it deleted %t", lineJSON(line), tc.deleted)
			}
			if !slices.Equal(stored.LeftOver, tc.left) {
				t.Fatalf("the release's stored result keeps the acts %v as the acts it left the Sandbox over, want %v", stored.LeftOver, tc.left)
			}
			shown, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(shown), "leftOver") {
				t.Fatalf("the operator's view of the release shows the acts it left: %s", shown)
			}
		})
	}
}

func (r *podUpdateRig) releasedOver(ops ...string) {
	r.t.Helper()
	release, _, err := r.st.StartProjectRelease(r.ctx, "LEGION", r.clock.Now, time.Hour)
	if err != nil {
		r.t.Fatalf("record the project release: %v", err)
	}
	result, err := json.Marshal(map[string]any{"sandboxes": []any{}, "claims": []any{}, "leftOver": ops})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.FinishProjectRelease(r.ctx, release.ID, result, r.clock.Now()); err != nil {
		r.t.Fatalf("finish the project release: %v", err)
	}
}

func TestAStartAfterAReleaseLeftItsSandboxOverItsOwnActWaitsUntilTheActSettles(t *testing.T) {
	t.Parallel()
	this := supervise.StartWork{Generation: 7, PlanTask: "the-task-of-this-start"}
	identity := runtime.StartIdentity{Generation: 7, PlanTask: "the-task-of-this-start"}
	for _, tc := range []struct {
		name     string
		start    supervise.StartWork
		recorded *runtime.StartIdentity
		bare     bool
		released bool
		holds    bool
	}{
		{name: "the same start over the act its stopped try recorded, which the release left the Sandbox over",
			start: this, recorded: &identity, released: true, holds: true},
		{name: "a launch with no stored start over the act of its stopped try, which had no Locator, left by the release",
			released: true, holds: true},
		{name: "the same start over a record of the claim with no start and no generation", start: this, bare: true, holds: true},
		{name: "a launch with no stored start over a record of the claim with no start and no generation", bare: true, holds: true},
		{name: "control: the same start over its own act with no release that left the Sandbox over it", start: this, recorded: &identity},
		{name: "control: a launch with no stored start over its stopped try's act with no release that left the Sandbox over it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer))
			token := rig.tokens[claim.RoleImplementer]
			var op string
			if tc.bare {
				op = rig.recordRaw(podUpdateIssue, `{"claim":"`+string(token)+`","why":"the driver's forced replacement","at":"2026-10-29T09:00:00Z"}`,
					runtime.VolumeAct("uid-sandbox"))
			} else {
				op = rig.recordStartAct(podUpdateIssue, token, rig.claimOf(claim.RoleImplementer).Generation, tc.recorded, runtime.VolumeAct("uid-sandbox"))
			}
			if tc.released {
				rig.releasedOver(op)
			}
			launch := newDisplacementLaunch(rig, claim.RoleImplementer, false)
			m := rig.heldMachine(claim.RoleImplementer)
			err := m.Handle(rig.ctx, supervise.RequestSpawn{Claim: token, Start: tc.start})
			testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start answered %v, want it made or held as a wait", err)
			}
			calls := append(rig.rt.CallsOf("Spawn"), rig.rt.CallsOf("Resume")...)
			if want := tc.start.Generation != 0; len(calls) == 0 || (calls[0].Spec.Start == identity) != want {
				t.Fatalf("the start launched %+v, want it to carry the start %+v: %t", calls, identity, want)
			}
			if !tc.holds {
				launch.want(t, "over its own act", 1, 1)
				return
			}
			launch.want(t, "over the act", 1, 0)
			if err := launch.lastAnswer(); !displacementWaits(err) {
				t.Fatalf("the daemon answered %v, want a wait", err)
			}
			rig.wantPending(claim.RoleImplementer, "over the act")
			if !rig.actStands(op) {
				t.Fatal("the act's record is gone, want it kept while the act cannot be settled")
			}
			launch.set(func(l *displacementLaunch) { l.state = runtime.ActNotMade })
			rig.retry(claim.RoleImplementer)
			launch.want(t, "once the act settled", 2, 1)
		})
	}
}
