package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestARoundReplacementRefusedByProjectReleaseForgetsItsRecordAndTellsNoLateRound(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("sandbox runtime: replace pod: %w", runtime.ErrProjectReleased)

	t.Run("through_a_process", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
		rig.rt.FailReplacePod(refused)
		rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "for the call the project release refused")

		if records := rig.replacementRecords(); records != 0 {
			t.Fatalf("the store holds %d pod_replacements record(s) after ErrProjectReleased, want none", records)
		}
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("the controller was told %+v of a replacement the project release refused, want no late-round notice", notices)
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
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("the controller was told %+v of a by-issue replacement the project release refused, want no late-round notice", notices)
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
			t.Fatalf("the implementer records round %q after ErrProjectReleased by issue, want the round still open", c.UpdateRound)
		}
		if !strings.Contains(rig.logs.String(), "project release holds this update round's pod") {
			t.Errorf("the log does not record the project release refusal:\n%s", rig.logs.String())
		}
	})
}

type actingLogHandler struct {
	slog.Handler
	line string
	act  func()
}

func (h actingLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.line {
		h.act()
	}
	return h.Handler.Handle(ctx, r)
}

func TestARoundPodEndsAtLaunchRefusedByProjectReleaseForgetsItsRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		marks    func(rig *podUpdateRig, release *projectRelease)
		outcomes []string
	}{
		{name: "during_the_workspace_read", marks: func(rig *podUpdateRig, release *projectRelease) {
			rig.rt.OnWorkspaceWork(func() { release.mark() })
		}},
		{name: "after_the_decision", outcomes: []string{"released"}, marks: func(rig *podUpdateRig, release *projectRelease) {
			rig.s.log = slog.New(actingLogHandler{Handler: rig.s.log.Handler(), line: "supervise: pod update replacement decided", act: func() { release.mark() }})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podlessBreakingRound(t)
			release := &projectRelease{}
			rig.s.plan.release = release
			tc.marks(rig, release)
			rig.intoRoundPod(claim.RoleImplementer)

			token := rig.tokens[claim.RoleImplementer]
			_, err := rig.rt.Resume(rig.ctx, nil, runtime.SpawnSpec{Claim: token, Issue: podUpdateIssue, Role: claim.RoleImplementer})
			if !release.held() {
				t.Fatal("nothing set the project release mark, or this case proves nothing")
			}
			if !errors.Is(err, runtime.ErrProjectReleased) {
				t.Fatalf("the launch whose RoundPodEnds read raced with the project release = %v, want runtime.ErrProjectReleased", err)
			}
			if records := rig.replacementRecords(); records != 0 {
				t.Fatalf("the store holds %d pod_replacements record(s) after RoundPodEnds saw the project release, want none", records)
			}
			if got, marked := rig.s.launchReplaced(podUpdateIssue, podUpdateRound); marked {
				t.Fatalf("launchReplaced marked %+v after RoundPodEnds saw the project release, want none", got)
			}
			decided := rig.decisions()
			var outcomes []string
			for _, op := range rig.operations() {
				outcomes = append(outcomes, fmt.Sprint(op["outcome"]))
			}
			if len(decided) != len(tc.outcomes) || !slices.Equal(outcomes, tc.outcomes) {
				t.Fatalf("the launch logged the decisions %+v and the outcomes %q, want one decision for each of %q: a project release holds every decision from its start", decided, outcomes, tc.outcomes)
			}
		})
	}
}
