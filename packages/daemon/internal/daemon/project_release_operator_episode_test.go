package daemon

import (
	"fmt"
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
	awaitReleaseStartsSettled(t, rig, issue)
	if got, session := registrations(), rig.api.claim(token).Session; got != 2 || session != before || before == "" {
		t.Fatalf("after the live release: registrations=%d session=%q (before %q); want one replacement process on the original session", got, session, before)
	}
	t.Logf("release %d: live completion added %d worker processes", release.ID, registrations()-1)
}

func dropReleaseCompletion(row record.OutboxRow) bool {
	return row.Kind == record.OutboxKindReleaseCompleted
}

func awaitReleaseStartsSettled(t *testing.T, rig *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	idleRigEventually(t, "the issue's owed start to leave the outbox", func() bool {
		return len(rig.outboxRowsOf(issue.key, record.OutboxKindSupervise)) == 0
	})
}

func TestReleaseEpisodeOperatorRecoversAtBootWithoutPublication(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration,
		podLoadSettle: idleRigFastPodLoadSettle, releaseTiming: projectReleaseTiming{poll: movePoll},
		holdOutbox: dropReleaseCompletion,
	}, idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}})
	issue := rig.issue("worker")
	legion := buildLegion(t)
	rig.launch(issue)
	before := rig.api.claim(rig.token(issue)).Session
	ran, release := rig.projectRelease(legion, "--bound", "15s")
	if ran.code != 0 || release.FinishedAt == nil || !releaseLine(t, release, issue.pod).Deleted() {
		t.Fatalf("release before reboot: exit %d, stdout %s, stderr %s", ran.code, ran.stdout, ran.stderr)
	}
	tag, err := rig.pool.Exec(t.Context(), `delete from outbox where kind = 'release_completed' and payload->>'episode' = $1`, fmt.Sprint(release.ID))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("drop the committed completion notice: removed %d rows, error %v; want the one notice for release %d", tag.RowsAffected(), err, release.ID)
	}
	if n := rig.agents.role(issue.key, string(issue.role)).Registered; n != 1 || rig.kube.sandbox(issue.pod) != nil {
		t.Fatalf("before reboot with publication disabled: registrations=%d; want the original process only and no pod", n)
	}
	rig.restart()
	rig.awaitResumed(issue, 2)
	awaitReleaseStartsSettled(t, rig, issue)
	if n, session := rig.agents.role(issue.key, string(issue.role)).Registered, rig.api.claim(rig.token(issue)).Session; n != 2 || session != before {
		t.Fatalf("after boot with publication disabled: registrations=%d, session=%q; want one new process on %q", n, session, before)
	}
	t.Logf("release %d: reboot after a dropped notice added %d worker processes", release.ID, rig.agents.role(issue.key, string(issue.role)).Registered-1)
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
	idleRigEventually(t, "the release completion to be processed while paused", func() bool {
		return rig.count(`select count(*) from outbox where kind = 'release_completed'`) == 0
	})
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
	awaitReleaseStartsSettled(t, rig, issue)
	if got, session := registrations(), rig.api.claim(token).Session; got != 2 || session != before.Session || !rig.second.pod(issue.pod) || len(rig.kube.sandboxNames()) != 0 {
		t.Fatalf("after resume: registrations=%d session=%q destination pod=%t source Sandboxes=%v; want one new destination process on %q and an empty source", got, session, rig.second.pod(issue.pod), rig.kube.sandboxNames(), before.Session)
	}
	t.Logf("release %d: paused source has %d Sandboxes, destination resume added %d worker processes",
		finished.ID, len(rig.kube.sandboxNames()), registrations()-1)
}

func TestReleaseEpisodeDoneDeletesTheSandbox(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, Parents: map[string]string{"child": "root"},
		podLoadSettle: idleRigFastPodLoadSettle,
	}, idleRigSeed{name: "root", roles: []claim.Role{claim.RoleArchitect}},
		idleRigSeed{name: "child", roles: []claim.Role{claim.RoleImplementer}})
	root, child := rig.issue("root"), rig.issue("child")
	rig.launch(child)
	if !rig.kube.pod(child.pod) || rig.kube.sandbox(child.pod) == nil {
		t.Fatalf("the child %s has no live pod before the done event", child.key)
	}
	var seq int64
	if err := rig.pool.QueryRow(t.Context(), `select last_dispatch_seq from issues where key = $1`, child.key).Scan(&seq); err != nil {
		t.Fatalf("read the current issue revision before closing the child: %v", err)
	}
	seq++
	rig.board.place(child.key, "done", root.key, true)
	rig.board.sequence(child.key, "B", seq)
	rig.publishDispatch("notifications.dispatch.issue."+child.key+".issue.closed", map[string]any{
		"issue_key": child.key, "project": rig.cfg.Project, "seq": seq, "type": "issue.closed",
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": child.key, "status": "done", "title": child.key, "parent": root.key, "rank": "B",
			"labels": liveDispatchLabels(true), "last_seq": seq, "project": rig.cfg.Project,
			"resolved_repo": liveRepo, "changed": []string{"status"},
		},
	})
	idleRigEventually(t, "the done event to remove the child's Sandbox and pod", func() bool {
		return rig.kube.sandbox(child.pod) == nil && !rig.kube.pod(child.pod)
	})
	var status string
	if err := rig.pool.QueryRow(t.Context(), `select dispatch_status from issues where key = $1`, child.key).Scan(&status); err != nil || status != "done" {
		t.Fatalf("the child whose pod disappeared has Dispatch status %q (%v), want done", status, err)
	}
}
