package daemon

import (
	"errors"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The quiet operation owns the issue before it writes any replacement record. A controller
// request during the workspace read must not open another operation over that same pod.
func TestAQuietImageOperationFencesARequestedRoundBeforeItWritesItsRecord(t *testing.T) {
	t.Parallel()
	rig := quietRig(t)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: "0123456789abcdef", Changed: true})
	rig.startsWithANewImage()
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	entered, release, drained := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	var first sync.Once
	rig.rt.OnWorkspaceWork(func() { first.Do(func() { close(entered); <-release }) })
	t.Cleanup(func() { letGo(); <-drained; rig.s.wg.Wait() })
	go func() {
		defer close(drained)
		rig.s.wakeDueQuiet(rig.worker(), nil)
	}()
	testwait.Receive(t, "the quiet workspace read", entered)
	if records, err := rig.st.PodReplacements(rig.ctx, podUpdateProject); err != nil || len(records) != 0 {
		t.Fatalf("before the workspace read returned: replacement records = %v, %v; want none", records, err)
	}
	if answer, _, err := rig.s.postRequestedPodUpdate(rig.worker(), podUpdateIssue); err == nil {
		t.Errorf("request while the quiet read was blocked opened round %q", answer.Round)
	} else {
		var refused *api.PodUpdateRefused
		if !errors.As(err, &refused) || refused.Refusal != api.PodUpdatePodChanging {
			t.Errorf("request while the quiet read was blocked: %v, want POD_CHANGING", err)
		}
	}
	letGo()
	<-drained
	rig.s.wg.Wait()
	if got := rig.methodsOf(quietCalls...); len(got) != 1 || got[0] != "WorkspaceWork" {
		t.Fatalf("quiet operation ran %v, want one workspace read and no replacement of unpushed work", got)
	}
	if answer, _, err := rig.s.postRequestedPodUpdate(rig.worker(), podUpdateIssue); err != nil || answer.Round != podUpdateRound {
		t.Fatalf("request after the quiet read ended: %+v, %v; want a round of the still-live pod", answer, err)
	}
}
