package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReleaseEpisodeOperatorStartsWithoutReboot(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration,
		podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: projectReleaseTiming{poll: movePoll},
	}, idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	issue := rig.issue("worker")
	token := rig.token(issue)
	rig.launch(issue)
	legion := buildLegion(t)
	registrations := func() int { return rig.agents.role(issue.key, string(issue.role)).Registered }
	if got := registrations(); got != 1 {
		t.Fatalf("original worker registered %d times, want one live process before the release", got)
	}
	before := rig.api.claim(token).Session
	ran, release := rig.projectRelease(legion, "--bound", "15s")
	if ran.code != 0 || release.FinishedAt == nil || !releaseLine(t, release, issue.pod).Deleted() {
		t.Fatalf("legion project release: exit %d, stdout %s, stderr %s; want a finished release that deleted %s", ran.code, ran.stdout, ran.stderr, issue.pod)
	}
	testwait.WithinPolling(t, 12*time.Second, idleRigPoll, "the release to start a worker on this daemon, without reboot", func() bool {
		return registrations() > 1 && idleRigWorking(rig.api.claim(token))
	})
	if got, session := registrations(), rig.api.claim(token).Session; got != 2 || session != before || before == "" {
		t.Fatalf("after the live release: registrations=%d session=%q (before %q); want one replacement process on the original session", got, session, before)
	}
}

func TestReleaseEpisodeOperatorRecoversAtBootWithoutPublication(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration,
		podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: projectReleaseTiming{poll: movePoll},
		holdOutbox: func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindReleaseDisposition },
	}, idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	issue := rig.issue("worker")
	legion := buildLegion(t)
	rig.launch(issue)
	before := rig.api.claim(rig.token(issue)).Session
	ran, release := rig.projectRelease(legion, "--bound", "15s")
	if ran.code != 0 || release.FinishedAt == nil || !releaseLine(t, release, issue.pod).Deleted() {
		t.Fatalf("release before reboot: exit %d, stdout %s, stderr %s", ran.code, ran.stdout, ran.stderr)
	}
	if n := rig.agents.role(issue.key, string(issue.role)).Registered; n != 1 || rig.kube.sandbox(issue.pod) != nil {
		t.Fatalf("before reboot with publication disabled: registrations=%d; want the original process only and no pod", n)
	}
	rig.restart()
	rig.awaitResumed(issue, 2)
	if n, session := rig.agents.role(issue.key, string(issue.role)).Registered, rig.api.claim(rig.token(issue)).Session; n != 2 || session != before {
		t.Fatalf("after boot with publication disabled: registrations=%d, session=%q; want one new process on %q", n, session, before)
	}
}

func TestReleaseEpisodeOperatorPauseAcrossMove(t *testing.T) {
	t.Parallel()
	const check = "release-episode move"
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration, secondCluster: true,
		podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: projectReleaseTiming{poll: movePoll},
	}, idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	issue := rig.issue("worker")
	token := rig.token(issue)
	rig.launch(issue)
	legion := buildLegion(t)
	registrations := func() int { return rig.agents.role(issue.key, string(issue.role)).Registered }
	before := rig.api.claim(token)
	if got := registrations(); got != 1 || before.Session == "" || !rig.kube.pod(issue.pod) {
		t.Fatalf("source fixture: registrations=%d session=%q pod=%t; want one registered worker in the source pod", got, before.Session, rig.kube.pod(issue.pod))
	}
	if taken := rig.operatorCommand(check, legion, "project", "pause", "--reason", "moving to the other cluster"); taken.code != 0 {
		t.Fatalf("pause before release: exit %d, want success", taken.code)
	}
	idleRigEventually(t, "the pause to stop the source worker", func() bool {
		return rig.api.claim(token).State == stoppedByAPause
	})
	if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
		t.Fatalf("source pod %s disappeared under pause alone; pause is not a drain", issue.pod)
	}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key, record.SuperviseRequest{
		Op: "start", Tree: issue.tree, Role: issue.role, Generation: before.Generation,
		Phase: phase.Implementing, Task: "Continue the work on the destination.",
	}, time.Now().UTC()))
	ran := rig.operatorCommand(check, legion, "project", "release", "--json", "--bound", "15s")
	if ran.code != 0 {
		t.Fatalf("release of the paused project: exit %d, stderr %s; want success", ran.code, ran.stderr)
	}
	finished, _ := rig.readRelease()
	if names, got := rig.kube.sandboxNames(), registrations(); finished.FinishedAt == nil || !releaseLine(t, finished, issue.pod).Deleted() || len(names) != 0 || got != 1 {
		t.Fatalf("after release under pause: finished=%v source Sandboxes=%v registrations=%d; want completed, empty source, no new worker", finished.FinishedAt, names, got)
	}
	rig.stopDaemon()
	rig.aimAt(rig.second)
	rig.restart()
	if got := rig.count(`select count(*) from project_pauses where ended_at is null`); got != 1 {
		t.Fatalf("the reboot on the destination has %d open pauses, want the operator's one pause", got)
	}
	if got := registrations(); got != 1 || rig.second.sandbox(issue.pod) != nil {
		t.Fatalf("destination boot while paused: registrations=%d; want one prior registration and no new Sandbox", got)
	}
	if resumed := rig.operatorCommand(check, legion, "project", "resume"); resumed.code != 0 {
		t.Fatalf("resume on the destination: exit %d, want success", resumed.code)
	}
	rig.awaitResumed(issue, 2)
	if got, session := registrations(), rig.api.claim(token).Session; got != 2 || session != before.Session || !rig.second.pod(issue.pod) || len(rig.kube.sandboxNames()) != 0 {
		t.Fatalf("after resume: registrations=%d session=%q destination pod=%t source Sandboxes=%v; want one new destination process on %q and an empty source", got, session, rig.second.pod(issue.pod), rig.kube.sandboxNames(), before.Session)
	}
}
