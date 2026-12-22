package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A pause holds on a daemon whose Kubernetes block names no idle release and that paces no wake.
// Two issues each have an idle worker of their open phase. The pause stops both, each suspended by
// the daemon with its session kept, and holds a hook's prompt queued for the first worker. The
// second issue is moved to backlog while the project is paused. The resume releases the held
// prompt and starts the first worker again, and never launches the backlogged issue's worker,
// which the park's close then retires: a resume never starts a backlogged issue.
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
	r.seed(r.root(kept, phase.Implementing), r.running(kept, claim.RoleImplementer, supervise.StateIdle))
	r.seed(r.root(parked, phase.Implementing), r.running(parked, claim.RoleImplementer, supervise.StateIdle))
	// The rig sweeps once an hour; the check after the resume waits out whole sweeps of its own.
	r.o.orphanSweep = 200 * time.Millisecond
	r.boot()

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
	// A person's backlog stops the issue and keeps its own status (R36 of
	// dispatch://INFRA-3570/spec): the record shows Dispatch's backlog and its stop.
	r.eventually("the second issue to stand in backlog", func() bool {
		return r.count(`select count(*) from issues where key = $1 and dispatch_status = 'backlog' and backlog_at is not null`, parked) == 1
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
