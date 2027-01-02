package actors

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A test exec runs in the issue's own actor, sent on that actor's launcher link to its PID 1, and
// an issue with no actor answers runtime.ErrNoActor with nothing sent.
func TestATestExecRunsInTheIssuesActorThroughItsPID1(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	for _, issue := range []string{testIssue, otherIssue} {
		if _, err := g.r.Spawn(g.ctx, g.spec(issue, claim.RoleTester, 1)); err != nil {
			t.Fatalf("spawn into the actor of %s: %v", issue, err)
		}
	}
	owner := g.owner(testIssue)
	result, err := g.r.TestExec(g.ctx, testIssue, shimwire.LauncherTestExec{Argv: []string{"cat", "/proc/1/status"}, TimeoutMs: 1000})
	if want := "pid1-" + owner.UID + " ran cat /proc/1/status\n"; err != nil || string(result.Stdout) != want || result.Ended != "exit status 0" {
		t.Fatalf("the test exec in %s's actor = %+v (stdout %q), %v; want its PID 1's answer %q", testIssue, result, result.Stdout, err, want)
	}
	if _, err := g.r.TestExec(g.ctx, "LEGION-999", shimwire.LauncherTestExec{Argv: []string{"true"}, TimeoutMs: 1000}); !errors.Is(err, runtime.ErrNoActor) {
		t.Fatalf("the test exec in an issue with no actor = %v, want ErrNoActor", err)
	}
}
