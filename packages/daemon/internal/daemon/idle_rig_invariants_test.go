package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type idleRigCheckWatch struct {
	runtime.Runtime
	reader    runtime.WorkspaceWorkReader
	releaser  runtime.IssueReleaser
	suspender runtime.IssueSuspender
	pods      issuePods
	observe   func()
}

func (w *idleRigCheckWatch) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	w.observe()
	return w.reader.WorkspaceWork(ctx, issue, token, mergedHeads)
}

func (w *idleRigCheckWatch) ReleaseIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	return w.releaser.ReleaseIssue(ctx, issue, tree, authorize, writing)
}

func (w *idleRigCheckWatch) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	return w.suspender.SuspendIssue(ctx, issue, tree, authorize, settle...)
}

var (
	_ runtime.IssueSuspender = (*idleRigCheckWatch)(nil)
	_ runtime.IssueReleaser  = (*idleRigCheckWatch)(nil)
)

func (w *idleRigCheckWatch) IssueSandbox(issue string) (string, bool) {
	return w.pods.IssueSandbox(issue)
}

func (w *idleRigCheckWatch) IssuePod(issue string) (string, bool) {
	return w.pods.IssuePod(issue)
}

func (w *idleRigCheckWatch) IssueKeepsVolume(issue string, since time.Time) bool {
	return w.pods.IssueKeepsVolume(issue, since)
}

func TestTheReleaseChecksTheWorkspaceWhileTheRolesProcessIsStillRunning(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, false)
	parkChild(t, rig)
	rig.drain(t)
	leftPodGone(rig)
	resumeAsOperator(t, rig)

	inner := rig.sup.deps.Runtime
	reader, ok := inner.(runtime.WorkspaceWorkReader)
	if !ok {
		t.Fatal("the rig's runtime reads no workspace")
	}
	releaser, ok := inner.(runtime.IssueReleaser)
	if !ok {
		t.Fatal("the rig's runtime releases no issue")
	}
	suspender, ok := inner.(runtime.IssueSuspender)
	if !ok {
		t.Fatal("the rig's runtime suspends no issue")
	}
	podRuntime, ok := inner.(issuePods)
	if !ok {
		t.Fatal("the rig's runtime reads no issue pod")
	}
	var checks int
	var atCheck supervise.Claim
	rig.sup.deps.Runtime = &idleRigCheckWatch{Runtime: inner, reader: reader, releaser: releaser, suspender: suspender,
		pods: podRuntime, observe: func() {
			checks++
			atCheck = rig.machine.Claim()
		}}

	if got := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(got, []string{"issue_bundle"}) {
		t.Fatalf("queued rows = %v, want the close's workspace check alone", got)
	}
	rig.drain(t)

	if checks != 1 {
		t.Fatalf("the close read the workspace %d times, want exactly once", checks)
	}
	if atCheck.State == supervise.StateQueued || atCheck.Locator == nil {
		t.Fatalf("at the check the claim was %s with locator %v; want its role process still running",
			atCheck.State, atCheck.Locator)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("after the close the claim = %s, want it queued", got.State)
	}
	if rig.declined(t) {
		t.Fatal("the close of a clean workspace recorded a decline")
	}
}
