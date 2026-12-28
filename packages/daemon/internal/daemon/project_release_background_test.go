package daemon

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestProjectReleaseHoldsAPodWhileItsRoleReportsBackgroundWork(t *testing.T) {
	t.Parallel()
	const check = "E19"
	quiet := idleRigPlan{TakeTurn: true}
	rig := newIdleWakeRigWith(t, idleRigOptions{holdOutbox: dropReleaseCompletion}, map[string]idleRigPlan{"background": quiet, "ended": quiet},
		"background", "ended")
	legion := buildLegion(t)
	background, ended := rig.issue("background"), rig.issue("ended")

	for _, issue := range []idleRigIssue{background, ended} {
		token := rig.token(issue)
		idleRigEventually(t, "the end of the start task's turn of "+issue.key+"'s role", func() bool {
			return rig.api.claim(token).LastTurnEnd != nil
		})
	}
	subagent := quiet
	subagent.Background = []string{"subagent"}
	job := quiet
	job.Background = []string{"async-job"}
	rig.agents.setPlan(background.key, string(background.role), subagent)
	rig.agents.setPlan(ended.key, string(ended.role), job)
	rig.awaitReported(rig.token(background), "subagent")
	rig.awaitReported(rig.token(ended), "async-job")
	rig.agents.setPlan(ended.key, string(ended.role), quiet)
	rig.awaitReported(rig.token(ended), "")
	t.Logf("%s: %s's %s reports a running subagent; %s's %s reported an async job, then that nothing runs",
		check, background.pod, background.role, ended.pod, ended.role)

	ran, dry := rig.projectRelease(legion, "--dry-run")
	if ran.code != 0 || !dry.DryRun {
		t.Fatalf("the dry run exited %d with %+v (stderr %q), want 0 and a dry run", ran.code, dry, ran.stderr)
	}
	for _, issue := range []idleRigIssue{background, ended} {
		if line := releaseLine(t, dry, issue.pod); line.Outcome != api.ReleaseDeleted {
			t.Errorf("the dry run's line of %s is %s, want deleted", issue.pod, lineJSON(line))
		}
	}

	rig.awaitReportsSinceLastTurn()
	args := rig.releaseArgs("--bound", "90s")
	done := make(chan idleRigCommand, 1)
	go func() { done <- legionRun(legion, args...) }()
	var finishOnce sync.Once
	var finished api.ProjectReleaseResponse
	finish := func(t *testing.T) api.ProjectReleaseResponse {
		t.Helper()
		finishOnce.Do(func() {
			var ran idleRigCommand
			ran, finished = awaitReleaseCommand(t, done)
			if finished.FinishedAt == nil || ran.code != 0 {
				t.Fatalf("legion project release exited %d printing %q (stderr %q), want 0 and a finished release",
					ran.code, ran.stdout, ran.stderr)
			}
			t.Logf("%s: legion project release exited 0; release %d started at %s, bound at %s, finished at %s", check, finished.ID,
				finished.StartedAt.UTC().Format(time.RFC3339Nano), finished.BoundAt.UTC().Format(time.RFC3339Nano),
				finished.FinishedAt.UTC().Format(time.RFC3339Nano))
		})
		if finished.FinishedAt == nil {
			t.Fatal("the release did not finish")
		}
		return finished
	}
	var endedGone time.Time
	noteEndedGone := func() {
		if endedGone.IsZero() && rig.kube.sandbox(ended.pod) == nil {
			endedGone = time.Now()
		}
	}
	var reportEnded time.Time

	t.Run("a role reporting background work holds its pod", func(t *testing.T) {
		idleRigEventually(t, "the running release's line of "+background.pod, func() bool {
			noteEndedGone()
			release, ok := rig.releaseNow()
			if !ok {
				return false
			}
			line, ok := releaseLineNow(release, background.pod)
			if !ok {
				return false
			}
			if line.Outcome != api.ReleaseWaiting {
				t.Fatalf("the release ended %s as %s while its role reports a running subagent, want it held", background.pod, lineJSON(line))
			}
			return true
		})
		held := time.Now()
		holdUntil := held.Add(projectReleaseReread + 2*time.Second)
		idleRigEventually(t, background.pod+" held past a reread while its role reports a running subagent", func() bool {
			noteEndedGone()
			if rig.kube.sandbox(background.pod) == nil {
				t.Fatalf("%s's Sandbox is gone %s after the release took it, while its role reports a running subagent", background.pod,
					time.Since(held))
			}
			if release, ok := rig.releaseNow(); ok {
				if line, ok := releaseLineNow(release, background.pod); ok && line.Outcome != api.ReleaseWaiting {
					t.Fatalf("the release ended %s as %s while its role reports a running subagent", background.pod, lineJSON(line))
				}
			}
			return time.Now().After(holdUntil) && !endedGone.IsZero()
		})
		t.Logf("%s: %s stood %s after the release took it, its role still reporting a running subagent", check, background.pod,
			time.Since(held).Round(time.Millisecond))

		rig.agents.setPlan(background.key, string(background.role), quiet)
		reportEnded = time.Now()
		rig.awaitReported(rig.token(background), "")
		reported := time.Now()
		var deleted time.Time
		idleRigEventually(t, background.pod+"'s Sandbox deleted once its role reports nothing running", func() bool {
			if rig.kube.sandbox(background.pod) != nil {
				return false
			}
			deleted = time.Now()
			return true
		})
		t.Logf("%s: the subagent of %s's %s ended at %s, its report that nothing runs was stored %s later, and %s was deleted %s after the subagent ended",
			check, background.pod, background.role, reportEnded.UTC().Format(time.RFC3339Nano), reported.Sub(reportEnded).Round(time.Millisecond),
			background.pod, deleted.Sub(reportEnded).Round(time.Millisecond))

		release := finish(t)
		if !deleted.Before(release.BoundAt) {
			t.Errorf("%s was deleted at %s, at or after the bound %s, want its delete to follow the report's end", background.pod,
				deleted.UTC().Format(time.RFC3339Nano), release.BoundAt.UTC().Format(time.RFC3339Nano))
		}
		if line := releaseLine(t, release, background.pod); line.Outcome != api.ReleaseDeleted {
			t.Errorf("%s's line is %s, want deleted", background.pod, lineJSON(line))
		}
	})

	t.Run("a report that has ended holds nothing", func(t *testing.T) {
		release := finish(t)
		completion := strings.ToUpper(rig.project)
		var standing string
		idleRigEventually(t, "the release's completion held by the rig, or a released pod's Sandbox standing again", func() bool {
			for _, issue := range []idleRigIssue{background, ended} {
				if rig.kube.sandbox(issue.pod) != nil {
					standing = issue.pod
					return true
				}
			}
			rows := rig.outboxRowsOf(completion, record.OutboxKindReleaseCompleted)
			return len(rows) == 1 && rows[0].attempts > 0 && strings.Contains(rows[0].lastError, errOutboxRowHeld.Error())
		})
		if standing != "" {
			t.Fatalf("%s's Sandbox stands again after the release finished: the release's end started the pod's claim again, so a Sandbox's absence is no read of the release's delete",
				standing)
		}
		if line := releaseLine(t, release, ended.pod); line.Outcome != api.ReleaseDeleted {
			t.Errorf("%s's line is %s, want deleted", ended.pod, lineJSON(line))
		}
		if rig.kube.sandbox(ended.pod) != nil {
			t.Fatalf("%s's Sandbox is still there after the release finished", ended.pod)
		}
		switch {
		case endedGone.IsZero():
			t.Fatalf("%s's Sandbox was not seen gone while the release held %s", ended.pod, background.pod)
		case reportEnded.IsZero():
			t.Fatalf("%s's Sandbox was seen gone at %s, but the first subtest stopped before %s's subagent ended, so nothing shows the release held %s meanwhile",
				ended.pod, endedGone.UTC().Format(time.RFC3339Nano), background.pod, background.pod)
		case !endedGone.Before(reportEnded):
			t.Fatalf("%s's Sandbox was seen gone at %s, want it gone at once while %s was still held by its report (until %s)",
				ended.pod, endedGone.UTC().Format(time.RFC3339Nano), background.pod, reportEnded.UTC().Format(time.RFC3339Nano))
		}
		t.Logf("%s: the release deleted %s %s after the release started, %s before %s's subagent ended",
			check, ended.pod, endedGone.Sub(release.StartedAt).Round(time.Millisecond), reportEnded.Sub(endedGone).Round(time.Millisecond),
			background.pod)
	})
}
