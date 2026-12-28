package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A worker the task engine runs takes its task's turn, ends it with its task unreported, and is idle when
// a pause stops it. The resume must bring a holder back to the role: the task engine starts no positional
// step at the resume (workflow/resume.go), so nothing else gives the role a holder.
func TestAPauseStoppedIdleTaskWorkerComesBackAtTheResume(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		k := cfg.Runtime.Kubernetes
		cfg.Runtime.Kubernetes = &config.Kubernetes{Namespace: k.Namespace, Image: k.Image, StorageClass: k.StorageClass,
			IssueVolume: k.IssueVolume, Kubeconfig: k.Kubeconfig, Resources: k.Resources, RepositoryCache: k.RepositoryCache}
		cfg.WorkerWakesPerMinute = 0
		cfg.AdmissionCap = 8
	})
	kept := r.issue(1)
	worker := r.token(kept, claim.RoleImplementer)
	r.seed(r.root(kept, phase.Implementing), inIssueWorkspace(r.running(kept, claim.RoleImplementer, supervise.StateIdle)))
	work := r.taskWork()
	work.give(kept, claim.RoleImplementer)
	r.o.orphanSweep = 200 * time.Millisecond
	r.boot()

	testwait.Eventually(t, "the boot to bind the idle worker's session to its task's launch",
		func() bool { return work.bound(kept, "ses-"+string(worker)) })
	sh := r.dialShim(pauseRigBootToken(worker))
	prompt := r.startTurn(sh, "")
	if given := r.claim(worker).Pending; given == nil || given.TaskLaunch == nil || given.TaskLaunch.Issue != kept {
		t.Fatalf("the worker was prompted holding %+v, want the task launch of %s", given, kept)
	}
	t.Logf("the worker's task turn: %q", prompt.Message)
	r.awaitState(worker, supervise.StateWorking, "the worker's task turn has started")
	sh.send(shimwire.AgentEnd{})
	r.awaitState(worker, supervise.StateIdle, "the worker ended its task's turn with its task unreported")

	launchesBefore, boundBefore := len(r.rt.launchesOf(worker)), work.boundTo(kept)
	pause := r.pauseProject()
	c := r.awaitState(worker, supervise.StateQueued, "the pause stops an idle role at once")
	t.Logf("after the pause's stop: state %s session %q; the pause owes its launch: %v",
		c.State, c.Session, r.owesLaunch(pause.ID, worker))

	held := r.enqueue(kept, record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing,
		To: phase.Implementing, Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: "Read the review."})
	r.eventually("the pause to hold the role's message", func() bool {
		for _, row := range r.state().Paused.Held {
			if row.ID == held {
				return true
			}
		}
		return false
	})

	r.resumeProject()
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if len(r.rt.launchesOf(worker)) > launchesBefore || work.boundTo(kept) > boundBefore {
			break
		}
		if time.Now().After(deadline) {
			c := r.claim(worker)
			t.Fatalf("90s after the resume the idle task worker has %d launches (%d before) and %d bindings (%d before), state %s; "+
				"want the resume to give the role a holder for its task and its held message", len(r.rt.launchesOf(worker)),
				launchesBefore, work.boundTo(kept), boundBefore, c.State)
		}
	}
	t.Logf("after the resume: launches %d (before %d), bindings %d (before %d)",
		len(r.rt.launchesOf(worker)), launchesBefore, work.boundTo(kept), boundBefore)
}
