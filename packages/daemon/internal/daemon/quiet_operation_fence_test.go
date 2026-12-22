package daemon

import (
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The quiet operation owns the issue before it writes any replacement record. A controller
// request during the workspace read must not open another operation over that same pod: it waits
// for the quiet operation's end (podOperationEnd) with no round opened and no record written, and
// then decides afresh and opens the round over the pod the quiet read kept.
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
	type requested struct {
		answer api.PodUpdateResponse
		err    error
	}
	answered := make(chan requested, 1)
	go func() {
		answer, _, err := rig.s.postRequestedPodUpdate(rig.worker(), podUpdateIssue)
		answered <- requested{answer, err}
	}()
	testwait.Eventually(t, "the request to wait for the quiet operation, or to answer", func() bool {
		return len(answered) > 0 || len(loggedLines(t, rig.logs.String(), `"msg":"`+podUpdateWaitLine+`"`)) > 0
	})
	select {
	case got := <-answered:
		t.Fatalf("request while the quiet read was blocked answered %+v, %v; want it to wait for the quiet operation", got.answer, got.err)
	default:
	}
	if records, err := rig.st.PodReplacements(rig.ctx, podUpdateProject); err != nil || len(records) != 0 {
		t.Fatalf("while the request waited: replacement records = %v, %v; want none", records, err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.settle(role)
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Fatalf("the %s records round %q while the request waited for the quiet operation, want none", role, c.UpdateRound)
		}
	}
	letGo()
	got := testwait.Receive(t, "the waiting request's answer once the quiet operation ended", answered)
	if got.err != nil || got.answer.Round != podUpdateRound {
		t.Fatalf("request after the quiet read ended: %+v, %v; want a round of the still-live pod", got.answer, got.err)
	}
	<-drained
	rig.s.wg.Wait()
	if got := rig.methodsOf(quietCalls...); len(got) != 1 || got[0] != "WorkspaceWork" {
		t.Fatalf("quiet operation ran %v, want one workspace read and no replacement of unpushed work", got)
	}
}
