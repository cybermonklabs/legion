package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestASecondStopOfAClaimAfterAFailedSettlementMakesNoSecondCut(t *testing.T) {
	t.Parallel()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	pane := workingPane(token)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateReady,
		Locator: pane, ActivityAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	stop := []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
		Session: "ses_implementer", State: supervise.StateReady}}
	standing := store.PodReplacement{Operation: "op-standing", Issue: "LEGION-208", PodUID: "uid-208", Act: runtime.VolumeAct("uid-sandbox-208")}
	sandboxes := []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}
	ends := func() []fake.Call {
		var of []fake.Call
		for _, call := range rt.Calls() {
			if call.Method == "Stop" && call.Locator.Claim == token || call.Method == "Release" && call.Released.Claim == token {
				of = append(of, call)
			}
		}
		return of
	}
	release := func(act runtime.ActState) (api.ReleasedSandbox, []string) {
		t.Helper()
		records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop,
			replacements: []store.PodReplacement{standing}}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		pods := &releasePods{sandboxes: sandboxes, acts: map[runtime.RecordedAct]runtime.ActState{standing.Act: act}}
=======
		pods := &releasePods{sandboxes: sandboxes,
			acts: map[runtime.RecordedAct]runtime.ActState{standing.Act: act}}
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods)}, "legion-legion-legion-208")
		pods.mu.Lock()
		defer pods.mu.Unlock()
		return line, slices.Clone(pods.deleted)
	}

	line, deleted := release(runtime.ActUncertain)
	if line.Outcome != api.ReleaseLeft || len(deleted) != 0 || !strings.Contains(line.Reason, "cannot say whether the recorded replacement op-standing") {
		t.Fatalf("the pod's line after the settlement that failed is %s with the pods of %v deleted, want it left over op-standing", lineJSON(line), deleted)
	}
	if got := ends(); len(got) != 1 || got[0].Method != "Stop" || got[0].Locator.Incarnation != pane.Incarnation {
		t.Fatalf("the runtime calls that end %s after the release's stop and its failed settlement are %+v, want the one stop of incarnation %s: "+
			"the second stop of the claim carries the stop it already has and makes no second cut", token, got, pane.Incarnation)
	}
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("no machine supervises %s after the release", token)
	}
	if c := m.Claim(); c.State != supervise.StateQueued || c.ProjectReleaseStopped {
		t.Fatalf("the claim of the left pod is %s with the release mark %t, want it queued with no mark, so that no boot starts it", c.State, c.ProjectReleaseStopped)
	}

	line, deleted = release(runtime.ActNotMade)
	if line.Outcome == api.ReleaseLeft || !slices.Equal(deleted, []string{"LEGION-208"}) {
		t.Fatalf("the pod's line after the retry is %s with the pods of %v deleted, want LEGION-208's deleted", lineJSON(line), deleted)
	}
	if got := ends(); len(got) != 1 {
		t.Fatalf("the runtime calls that end %s after the retry are %+v, want the release's first stop alone", token, got)
	}
}
