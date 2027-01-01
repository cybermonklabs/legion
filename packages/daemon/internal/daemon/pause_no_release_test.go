package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	r.o.orphanSweep = 200 * time.Millisecond
	r.bootTaskImplementersForBacklog(parked, kept, parked)
	originals := make(map[string]runtime.Locator)
	for _, issue := range []string{kept, parked} {
		c := r.claim(worker(issue))
		if c.Locator == nil || c.Session == "" {
			t.Fatalf("the original worker of %s did not start: %+v", issue, c)
		}
		originals[issue] = *c.Locator
	}
	r.envoy.hold(worker(kept))

	r.pauseProject()
	for _, issue := range []string{kept, parked} {
		initial := originals[issue]
		c := r.claim(worker(issue))
		observed, err := r.rt.Probe(r.ctx, initial)
		if c.Locator == nil || c.Locator.Incarnation != initial.Incarnation || observed.Kind != runtime.Alive || err != nil {
			t.Fatalf("Pause changed the live worker of %s: claim %+v, probe %+v, error %v", issue, c, observed, err)
		}
	}
	const hook = "Read the review after this Pause."
	prompt := r.enqueue(kept, record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing,
		To: phase.Implementing, Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: hook})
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
	r.applyFact("dispatch", "park", asTheIssueWorkerReads(t, r.pool, intake.DispatchIssue{Key: parked, Seq: pauseTaskWorkRevision + 1,
		Type: "issue.updated", Status: "backlog", Title: parked, Rank: "U", HandedOver: true, ResolvedRepo: liveRepo,
		PersonActor: "a-person", StatusMoveSeq: pauseTaskWorkRevision + 1}))
	r.eventually("the Backlog move to stop the original worker", func() bool {
		stopped, err := r.st.IssueStopSource(r.ctx, parked)
		observed, probeErr := r.rt.Probe(r.ctx, originals[parked])
		return err == nil && stopped == parked && probeErr == nil && observed.Kind == runtime.Gone
	})

	keptBefore, parkedBefore := len(r.rt.launchesOf(worker(kept))), len(r.rt.launchesOf(worker(parked)))
	if resumed := r.resumeProject(); resumed.Released == 0 {
		t.Fatalf("the resume released no held row, want the hook's prompt among them")
	}
	countHook := func() int {
		count := 0
		for _, sent := range r.envoy.publishedTo(worker(kept)) {
			if strings.Contains(sent.Message, hook) {
				count++
			}
		}
		return count
	}
	r.eventually("the held hook prompt to reach the active worker", func() bool { return countHook() > 0 })
	r.awaitFullSweep()
	if observed, err := r.rt.Probe(r.ctx, originals[kept]); countHook() != 1 ||
		len(r.rt.launchesOf(worker(kept))) != keptBefore || err != nil || observed.Kind != runtime.Alive {
		t.Errorf("Resume sent the hook %d times with %d new starts and original-worker probe %+v, %v",
			countHook(), len(r.rt.launchesOf(worker(kept)))-keptBefore, observed, err)
	}
	if launched := len(r.rt.launchesOf(worker(parked))) - parkedBefore; launched != 0 {
		t.Fatalf("the resume launched the backlogged issue's worker %d times, want none", launched)
	}
	if c := r.claim(worker(parked)); c.State != supervise.StateQueued {
		t.Fatalf("the backlogged issue's worker is %s after the resume, want it queued, its session ended", c.State)
	}
}
