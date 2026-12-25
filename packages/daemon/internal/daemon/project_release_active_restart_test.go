package daemon

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const activeRestartBound = 10 * time.Minute

const activeRestartCommandWait = 5 * time.Second

const activeRestartHold = 5 * time.Second

type activeRestartPod struct {
	issue      idleRigIssue
	token      claim.Token
	sandboxUID string
	podUID     string
	session    string
	created    int
}

func activeRestartCreated(names []string, name string) int {
	count := 0
	for _, made := range names {
		if made == name {
			count++
		}
	}
	return count
}

func activeRestartDeletedUID(kube *issueSandboxAPI, name string) (string, bool) {
	options, deleted := kube.deleted(name)
	if !deleted || options.Preconditions == nil || options.Preconditions.UID == nil {
		return "", deleted
	}
	return string(*options.Preconditions.UID), true
}

func TestReleaseEpisodeOperatorContinuesAcrossReboot(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, configure: pauseReleaseConfiguration,
		podLoadSettle: idleRigFastPodLoadSettle, outboxSweep: movePoll,
		releaseTiming: projectReleaseTiming{poll: movePoll},
	},
		idleRigSeed{name: "quiet", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true}},
		idleRigSeed{name: "busy", roles: []claim.Role{claim.RoleImplementer}, plan: &idleRigPlan{TakeTurn: true, Background: []string{"subagent"}}},
	)
	rig.launchIssues(rig.issue("quiet"), rig.issue("busy"))
	legion := buildLegion(t)
	registrations := func(issue idleRigIssue) int { return rig.agents.role(issue.key, string(issue.role)).Registered }
	madeBefore := rig.kube.createdNames()
	snapshot := func(issue idleRigIssue) activeRestartPod {
		token := rig.token(issue)
		return activeRestartPod{issue: issue, token: token, sandboxUID: rig.kube.uid(issue.pod), podUID: rig.kube.podUIDOf(issue.pod),
			session: rig.api.claim(token).Session, created: activeRestartCreated(madeBefore, issue.pod)}
	}
	quiet, busy := snapshot(rig.issue("quiet")), snapshot(rig.issue("busy"))
	owed := []activeRestartPod{quiet, busy}
	for _, pod := range owed {
		_, deleted := rig.kube.deleted(pod.issue.pod)
		if got := registrations(pod.issue); got != 1 || pod.sandboxUID == "" || pod.podUID == "" || pod.session == "" || pod.created == 0 || deleted {
			t.Fatalf("before the release, %s has %d registrations, Sandbox %q (made %d times, deleted %t), pod %q, session %q; want one live process in one recorded, undeleted Sandbox",
				pod.issue.key, got, pod.sandboxUID, pod.created, deleted, pod.podUID, pod.session)
		}
	}
	if previous, found := rig.releaseNow(); found {
		t.Fatalf("release %d was recorded before the operator ran legion project release", previous.ID)
	}
	rig.awaitReported(busy.token, "subagent")
	rig.awaitReported(quiet.token, "")
	rig.awaitReportsSinceLastTurn()

	ran := rig.legion(legion, rig.releaseArgs("--bound", activeRestartBound.String(), "--wait", activeRestartCommandWait.String())...)
	var started api.ProjectReleaseResponse
	if err := json.Unmarshal([]byte(ran.stdout), &started); err != nil || started.ID == 0 || started.Bound != activeRestartBound.String() ||
		started.FinishedAt != nil || started.EndedAt != nil {
		t.Fatalf("legion project release --bound %s --wait %s exited %d printing %q (stderr %q, %v); want a release with that bound that goes on in the daemon",
			activeRestartBound, activeRestartCommandWait, ran.code, ran.stdout, ran.stderr, err)
	}
	idleRigEventually(t, fmt.Sprintf("release %d deleting the quiet pod while the busy pod's role reports a running subagent", started.ID), func() bool {
		view, found := rig.releaseNow()
		if !found || view.ID != started.ID {
			return false
		}
		if line, listed := releaseLineNow(view, busy.issue.pod); listed && line.Outcome != api.ReleaseWaiting {
			t.Fatalf("release %d reads the busy pod as %s while its role reports a running subagent, want it waiting", started.ID, lineJSON(line))
		}
		line, listed := releaseLineNow(view, quiet.issue.pod)
		return listed && line.Deleted() && rig.kube.sandbox(quiet.issue.pod) == nil && !rig.kube.pod(quiet.issue.pod)
	})
	if uid, deleted := activeRestartDeletedUID(rig.kube, quiet.issue.pod); !deleted || uid != "" && uid != quiet.sandboxUID {
		t.Fatalf("the quiet pod's Sandbox delete was recorded %t for uid %q, want the delete of its original Sandbox %q", deleted, uid, quiet.sandboxUID)
	}

	holdBroken := func(stage string) string {
		view, found := rig.releaseNow()
		if !found || view.ID != started.ID || view.FinishedAt != nil || view.EndedAt != nil {
			return fmt.Sprintf("%s: the project's release reads %d (found %t, finished %v, ended %v by %q), want episode %d still active",
				stage, view.ID, found, view.FinishedAt, view.EndedAt, view.EndedBy, started.ID)
		}
		if line, listed := releaseLineNow(view, busy.issue.pod); listed && line.Outcome != api.ReleaseWaiting {
			return fmt.Sprintf("%s: release %d reads the busy pod as %s while its role reports a running subagent, want it waiting",
				stage, started.ID, lineJSON(line))
		}
		if made := rig.kube.createdNames(); len(made) != len(madeBefore) {
			return fmt.Sprintf("%s: the cluster made the Sandboxes %v after release %d began, want none before it completes",
				stage, made[len(madeBefore):], started.ID)
		}
		for _, pod := range owed {
			if got := registrations(pod.issue); got != 1 {
				return fmt.Sprintf("%s: the %s role of %s registered %d times, want only its process from before release %d",
					stage, pod.issue.role, pod.issue.key, got, started.ID)
			}
		}
		if rig.kube.sandbox(quiet.issue.pod) != nil || rig.kube.pod(quiet.issue.pod) {
			return fmt.Sprintf("%s: the quiet issue %s has a Sandbox or pod again before release %d completes", stage, quiet.issue.key, started.ID)
		}
		if uid, podUID := rig.kube.uid(busy.issue.pod), rig.kube.podUIDOf(busy.issue.pod); uid != busy.sandboxUID || podUID != busy.podUID {
			return fmt.Sprintf("%s: the busy pod %s holds Sandbox %q and pod %q, want its original Sandbox %q and pod %q while its role reports a running subagent",
				stage, busy.issue.pod, uid, podUID, busy.sandboxUID, busy.podUID)
		}
		if _, deleted := rig.kube.deleted(busy.issue.pod); deleted {
			return fmt.Sprintf("%s: the busy pod %s was deleted while its role reports a running subagent", stage, busy.issue.pod)
		}
		return ""
	}
	if broke := holdBroken("before the reboot"); broke != "" {
		t.Fatal(broke)
	}

	rig.restart()
	after, _ := rig.readRelease()
	if after.ID != started.ID || !after.StartedAt.Equal(started.StartedAt) || !after.BoundAt.Equal(started.BoundAt) ||
		after.FinishedAt != nil || after.EndedAt != nil || after.EndedBy != "" {
		t.Fatalf("after the reboot the project's release reads %d started %s bound %s, finished %v, ended %v by %q; want episode %d still active, started %s, with its original bound %s",
			after.ID, after.StartedAt, after.BoundAt, after.FinishedAt, after.EndedAt, after.EndedBy, started.ID, started.StartedAt, started.BoundAt)
	}
	if broke := holdBroken("as the reboot served"); broke != "" {
		t.Fatal(broke)
	}
	idleRigEventually(t, "the reboot adopting the busy pod's running role", func() bool {
		c := rig.api.claim(busy.token)
		return idleRigRunningWord(c.State) && c.Session == busy.session
	})
	repeat := make(chan idleRigCommand, 1)
	go func() { repeat <- legionRun(legion, rig.releaseArgs()...) }()
	var broke string
	if testwait.Holds(activeRestartHold, movePoll, func() bool {
		select {
		case early := <-repeat:
			broke = fmt.Sprintf("legion project release, run again after the reboot, ended before release %d completed: exit %d, stdout %s, stderr %q",
				started.ID, early.code, early.stdout, early.stderr)
			return true
		default:
		}
		broke = holdBroken("after the reboot")
		return broke != ""
	}) {
		t.Fatal(broke)
	}

	rig.endBackground(busy.issue, busy.issue.role)
	again := testwait.Receive(t, "the end of legion project release, run again after the reboot", repeat)
	var finished api.ProjectReleaseResponse
	if err := json.Unmarshal([]byte(again.stdout), &finished); err != nil || again.err != nil || again.code != 0 ||
		finished.ID != started.ID || finished.FinishedAt == nil || !finished.BoundAt.Equal(started.BoundAt) || finished.FinishedAt.After(finished.BoundAt) {
		t.Fatalf("legion project release, run again after the reboot, exited %d printing %q (stderr %q, %v, %v); want release %d finished before its original bound %s once the busy role's subagent ended",
			again.code, again.stdout, again.stderr, again.err, err, started.ID, started.BoundAt)
	}
	if line, listed := releaseLineNow(finished, busy.issue.pod); !listed || !line.Deleted() {
		t.Errorf("release %d reports the busy pod as %s (listed %t), want it deleted", finished.ID, lineJSON(line), listed)
	}
	if line, listed := releaseLineNow(finished, quiet.issue.pod); listed && !line.Deleted() {
		t.Errorf("release %d reports the quiet pod as %s, want it deleted", finished.ID, lineJSON(line))
	}
	for _, pod := range owed {
		if uid, deleted := activeRestartDeletedUID(rig.kube, pod.issue.pod); !deleted || uid != "" && uid != pod.sandboxUID {
			t.Errorf("the Sandbox delete of %s was recorded %t for uid %q, want the delete of its original Sandbox %q", pod.issue.pod, deleted, uid, pod.sandboxUID)
		}
	}

	idleRigEventually(t, fmt.Sprintf("each owed role started again once release %d completed", finished.ID), func() bool {
		for _, pod := range owed {
			if registrations(pod.issue) < 2 || !idleRigWorking(rig.api.claim(pod.token)) {
				return false
			}
		}
		return true
	})
	for _, pod := range owed {
		awaitReleaseStartsSettled(t, rig, pod.issue)
	}
	made := rig.kube.createdNames()
	for _, pod := range owed {
		seen, c := rig.agents.role(pod.issue.key, string(pod.issue.role)), rig.api.claim(pod.token)
		if seen.Registered != 2 || c.Session != pod.session || seen.RegisteredAt.Before(*finished.FinishedAt) {
			t.Errorf("the %s role of %s registered %d times, last at %s, and runs on session %q; want one start after release %d completed at %s, on its session %q",
				pod.issue.role, pod.issue.key, seen.Registered, seen.RegisteredAt, c.Session, finished.ID, finished.FinishedAt, pod.session)
		}
		if got := activeRestartCreated(made, pod.issue.pod) - pod.created; got != 1 {
			t.Errorf("the cluster made the Sandbox %s %d times after release %d began, want once, at its completion", pod.issue.pod, got, finished.ID)
		}
		if uid, podUID := rig.kube.uid(pod.issue.pod), rig.kube.podUIDOf(pod.issue.pod); uid == "" || uid == pod.sandboxUID || podUID == "" || podUID == pod.podUID {
			t.Errorf("%s holds Sandbox %q and pod %q after release %d, want a new Sandbox and pod in place of the deleted %q and %q",
				pod.issue.pod, uid, podUID, finished.ID, pod.sandboxUID, pod.podUID)
		}
	}
	t.Logf("release %d: active across the reboot with bound %s; completion added %d and %d processes to %s and %s",
		finished.ID, finished.BoundAt, registrations(quiet.issue)-1, registrations(busy.issue)-1, quiet.issue.key, busy.issue.key)
}
