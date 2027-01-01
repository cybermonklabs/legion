package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARoundReplacementRefusedByProjectReleaseForgetsItsRecordAndTellsNoLateRound(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("sandbox runtime: replace pod: %w", runtime.ErrProjectReleased)

	t.Run("through_a_process", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.FailReplacePod(refused)
		rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "for the call the project release refused")

		if records := rig.replacementRecords(); records != 0 {
			t.Fatalf("the store holds %d pod_replacements record(s) after ErrProjectReleased, want none", records)
		}
		if notices := rig.stallNotices(); len(notices) != 0 {
			t.Fatalf("the issue's architect was told %+v of a replacement the project release refused, want no late-round notice", notices)
		}
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
			if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
				t.Fatalf("the %s records round %q after ErrProjectReleased, want the round still open", role, c.UpdateRound)
			}
		}
		if !strings.Contains(rig.logs.String(), "project release holds this update round's pod") {
			t.Errorf("the log does not record the project release refusal:\n%s", rig.logs.String())
		}
	})

	t.Run("by_issue", func(t *testing.T) {
		t.Parallel()
		rig := podlessBreakingRound(t)
		rig.rt.FailReplaceIssuePod(refused)
		rig.clockAt(podUpdateBound)
		rig.tick()

		if asked := rig.byIssueAsks(); len(asked) != 1 {
			t.Fatalf("the replacement by issue was asked %+v, want once", asked)
		}
		if records := rig.replacementRecords(); records != 0 {
			t.Fatalf("the store holds %d pod_replacements record(s) after ErrProjectReleased by issue, want none", records)
		}
		if notices := rig.stallNotices(); len(notices) != 0 {
			t.Fatalf("the issue's architect was told %+v of a by-issue replacement the project release refused, want no late-round notice", notices)
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
			t.Fatalf("the implementer records round %q after ErrProjectReleased by issue, want the round still open", c.UpdateRound)
		}
		if !strings.Contains(rig.logs.String(), "project release holds this update round's pod") {
			t.Errorf("the log does not record the project release refusal:\n%s", rig.logs.String())
		}
	})
}

// A round replacement the runtime refuses with runtime.ErrNoPodReplacement, as the actor runtime
// refuses each, takes nothing: the store keeps no pod_replacements record, no late-round notice goes
// out, the round stays open, and the log names the refusal. A drift read the runtime refuses the
// same way opens no round, calls no ReplacePod and logs no failed read. The control is a daemon that
// takes either refusal as any other failure: the replacement's record stays, the drift read is
// logged as failed, and the test fails at each.
func TestARoundReplacementTheRuntimeRefusesTakesNothingAndKeepsTheRoundOpen(t *testing.T) {
	t.Parallel()

	t.Run("the replacement", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.FailReplacePod(fmt.Errorf("actor runtime: replace the pod: %w", runtime.ErrNoPodReplacement))
		rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "for the call the runtime refused")

		if records := rig.replacementRecords(); records != 0 {
			t.Fatalf("the store holds %d pod_replacements record(s) after ErrNoPodReplacement, want none", records)
		}
		if notices := rig.stallNotices(); len(notices) != 0 {
			t.Fatalf("the issue's architect was told %+v of a replacement the runtime refused, want no late-round notice", notices)
		}
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
			if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
				t.Fatalf("the %s records round %q after ErrNoPodReplacement, want the round still open", role, c.UpdateRound)
			}
		}
		if logs := rig.logs.String(); !strings.Contains(logs, "the runtime replaces no pod") || strings.Contains(logs, "replace the pod of a finished update round") {
			t.Errorf("the log does not name the runtime's refusal alone:\n%s", logs)
		}
	})

	t.Run("the drift read", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
		rig.drifts(podUpdateDrift)
		rig.s.runtime = noPodDrift{Runtime: rig.rt}
		rig.tick()

		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
			t.Fatalf("the implementer records round %q after the runtime refused the drift read, want none", c.UpdateRound)
		}
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("ReplacePod was called %d times after the runtime refused the drift read, want none", len(calls))
		}
		if logs := rig.logs.String(); !strings.Contains(logs, "the runtime reads no drift of this issue's pod") || strings.Contains(logs, "read whether this issue's pod has drifted") {
			t.Errorf("the log does not name the runtime's refusal of the drift read alone:\n%s", logs)
		}
	})
}

type noPodDrift struct{ runtime.Runtime }

func (r noPodDrift) PodDrift(_ context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	return nil, fmt.Errorf("actor runtime: pod drift of %s: %w", k.Claim, runtime.ErrNoPodReplacement)
}

func TestARoundPodEndsAtLaunchRefusedByProjectReleaseForgetsItsRecord(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	release := &projectRelease{}
	rig.s.plan.release = release
	rig.intoRoundPod(claim.RoleImplementer)

	token := rig.tokens[claim.RoleImplementer]
	letGo := rig.holdRecordWrites()
	done := make(chan error, 1)
	go func() {
		_, err := rig.rt.Resume(rig.ctx, nil, runtime.SpawnSpec{Claim: token, Issue: podUpdateIssue, Role: claim.RoleImplementer})
		done <- err
	}()
	rig.awaitRecordWriteHeld()
	release.mark()
	letGo()
	if err := testwait.Receive(t, "the launch to see the release mark", done); !errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatalf("the launch raced with a project release during the record write: %v, want runtime.ErrProjectReleased", err)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d pod_replacements record(s) after RoundPodEnds saw the project release, want none", records)
	}
	if got, marked := rig.s.launchReplaced(podUpdateIssue, podUpdateRound); marked {
		t.Fatalf("launchReplaced marked %+v after RoundPodEnds saw the project release, want none", got)
	}
}
