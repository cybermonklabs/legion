package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestProjectReleaseHoldsARoleThatReportsBackgroundWork(t *testing.T) {
	t.Parallel()
	plan := idleRigPlan{TakeTurn: true}
	rig := newIdleRigWith(t, idleRigOptions{BeforeBoot: seedReleaseDispatchHistory},
		idleRigSeed{name: "background", roles: []claim.Role{claim.RoleImplementer}},
		idleRigSeed{name: "ended", roles: []claim.Role{claim.RoleImplementer}})
	legion := buildLegion(t)
	background, ended := rig.issue("background"), rig.issue("ended")
	rig.launchReleaseFixtureIssues(background, ended)

	for _, issue := range []idleRigIssue{background, ended} {
		token := rig.token(issue)
		idleRigEventually(t, "the end of the start task's turn of "+issue.key+"'s role", func() bool {
			return rig.api.claim(token).LastTurnEnd != nil
		})
	}
	subagent := plan
	subagent.Background = []string{"subagent"}
	job := plan
	job.Background = []string{"async-job"}
	rig.agents.setPlan(background.key, string(background.role), subagent)
	rig.agents.setPlan(ended.key, string(ended.role), job)
	rig.awaitReported(rig.token(background), "subagent")
	rig.awaitReported(rig.token(ended), "async-job")
	rig.agents.setPlan(ended.key, string(ended.role), plan)
	rig.awaitReported(rig.token(ended), "")

	ran, dry := rig.projectRelease(legion, "--dry-run")
	if ran.code != 0 || !dry.DryRun {
		t.Fatalf("the dry run exited %d with %+v (stderr %q), want 0 and a dry run", ran.code, dry, ran.stderr)
	}
	for _, issue := range []idleRigIssue{background, ended} {
		if line := releaseLine(t, dry, issue.pod); line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 || rig.kube.sandbox(issue.pod) == nil {
			t.Errorf("the dry run gave %s %s, want predicted deletion with the pod still present and no worker request", issue.pod, lineJSON(line))
		}
	}

	rig.awaitReportsSinceLastTurn()
	args := rig.releaseArgs("--bound", "90s")
	done := make(chan idleRigCommand, 1)
	go func() { done <- legionRun(legion, args...) }()
	idleRigEventually(t, "the quiet pod deleted while the pod with background work waits", func() bool {
		release, ok := rig.releaseNow()
		if !ok {
			return false
		}
		waiting, listed := releaseLineNow(release, background.pod)
		if !listed {
			return false
		}
		if waiting.Outcome != api.ReleaseWaiting || rig.kube.sandbox(background.pod) == nil {
			t.Fatalf("the release ended %s as %s while its role reports a running subagent", background.pod, lineJSON(waiting))
		}
		return rig.kube.sandbox(ended.pod) == nil
	})
	heldUntil := time.Now().Add(projectReleaseReread + 2*time.Second)
	idleRigEventually(t, "the pod reports background work continuously across a release reread", func() bool {
		if rig.kube.sandbox(background.pod) == nil {
			t.Fatalf("the release deleted %s while its role still reported a running subagent", background.pod)
		}
		return time.Now().After(heldUntil)
	})

	rig.agents.setPlan(background.key, string(background.role), plan)
	rig.awaitReported(rig.token(background), "")
	ran, release := awaitReleaseCommand(t, done)
	if ran.code != 0 || release.FinishedAt == nil || !release.FinishedAt.Before(release.BoundAt) {
		t.Fatalf("legion project release exited %d with %+v (stderr %q), want it finished before the bound after the normal report cleared", ran.code, release, ran.stderr)
	}
	for _, issue := range []idleRigIssue{background, ended} {
		line := releaseLine(t, release, issue.pod)
		if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 || rig.kube.sandbox(issue.pod) != nil {
			t.Errorf("the live release gave %s %s, want it deleted without a worker request", issue.pod, lineJSON(line))
		}
	}
}
