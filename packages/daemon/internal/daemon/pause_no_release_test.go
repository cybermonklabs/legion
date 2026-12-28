package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPauseWithNoIdleReleaseResumesTheWorkflowsWorkAndNoBackloggedIssue(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		k := cfg.Runtime.Kubernetes
		cfg.Runtime.Kubernetes = &config.Kubernetes{Namespace: k.Namespace, Image: k.Image, StorageClass: k.StorageClass,
			IssueVolume: k.IssueVolume, Kubeconfig: k.Kubeconfig, Resources: k.Resources, RepositoryCache: k.RepositoryCache}
		cfg.WorkerWakesPerMinute = 0
		cfg.AdmissionCap = 8
	})
	kept, parked := r.issue(1), r.issue(2)
	worker := func(issue string) claim.Token { return r.token(issue, claim.RoleImplementer) }
	// The first issue's work comes by task launch: the task-synchronized engine gives a ready phase worker no
	// phase task (workflow/catch_up.go claimReady) and starts no positional step at the resume (workflow/resume.go).
	// Its worker takes its task's turn and is idle, its task unreported, when the pause stops it.
	r.seed(r.root(kept, phase.Implementing), inIssueWorkspace(r.running(kept, claim.RoleImplementer, supervise.StateIdle)))
	r.seed(r.root(parked, phase.Implementing), r.running(parked, claim.RoleImplementer, supervise.StateIdle))
	work := r.taskWork()
	work.give(kept, claim.RoleImplementer)
	r.o.orphanSweep = 200 * time.Millisecond
	r.boot()
	testwait.Eventually(t, "the boot to bind the first issue's worker to its task's launch",
		func() bool { return work.bound(kept, "ses-"+string(worker(kept))) })
	sh := r.dialShim(pauseRigBootToken(worker(kept)))
	r.startTurn(sh, "")
	r.awaitState(worker(kept), supervise.StateWorking, "the first issue's worker's task turn has started")
	sh.send(shimwire.AgentEnd{})
	r.awaitState(worker(kept), supervise.StateIdle, "the first issue's worker ended its task's turn with its task unreported")

	r.pauseProject()
	for _, issue := range []string{kept, parked} {
		c := r.awaitState(worker(issue), supervise.StateQueued, "the pause stops an idle role at once")
		if c.Session == "" {
			t.Fatalf("%s after the pause's stop is %s with session %q, want it queued with its session kept",
				worker(issue), c.State, c.Session)
		}
	}
	prompt := r.enqueue(kept, record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing,
		To: phase.Implementing, Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: "Read the review."})
	r.eventually("the pause to hold the hook's prompt", func() bool {
		for _, held := range r.state().Paused.Held {
			if held.ID == prompt {
				return true
			}
		}
		return false
	})
	if sent := r.envoy.publishedTo(worker(kept)); len(sent) != 0 {
		t.Fatalf("the paused worker was sent %+v, want nothing while the pause stands", sent)
	}

	r.board.show(parked, "backlog")
	r.applyFact("dispatch", "park", intake.DispatchIssue{Key: parked, Seq: 2, Type: "task", Status: "backlog", Title: parked,
		Rank: "U", HandedOver: true, ResolvedRepo: liveRepo})
	r.eventually("the second issue to stand in backlog", func() bool {
		return r.count(`select count(*) from issues where key = $1 and status = 'backlog'`, parked) == 1
	})

	keptBefore, parkedBefore := len(r.rt.launchesOf(worker(kept))), len(r.rt.launchesOf(worker(parked)))
	if resumed := r.resumeProject(); resumed.Released == 0 {
		t.Fatalf("the resume released no held row, want the hook's prompt among them")
	}
	r.eventually("the resume to start the first issue's worker again", func() bool {
		return len(r.rt.launchesOf(worker(kept))) > keptBefore
	})
	r.awaitFullSweep()
	if launched := len(r.rt.launchesOf(worker(parked))) - parkedBefore; launched != 0 {
		t.Fatalf("the resume launched the backlogged issue's worker %d times, want none", launched)
	}
	if c := r.claim(worker(parked)); c.State != supervise.StateQueued {
		t.Fatalf("the backlogged issue's worker is %s after the resume, want it queued, its session ended", c.State)
	}
}
