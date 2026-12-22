//go:build e2e

package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A real issue Sandbox has only one current pod. As the existing in-flight split fixtures do,
// this case seeds only the temporary claim/process identity state. BOTH pods are real Sandbox
// pods; every drift/pod/probe read is delegated to the real physical process before its identity
// is attributed to the in-flight claim. No split decision, successful read or scheduler is faked.
type schedulingAlias struct {
	physical runtime.Locator
	logical  runtime.Locator
}

func (r *schedulingRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	r.rig.mu.Lock()
	alias, aliased := r.rig.aliases[loc.Claim]
	r.rig.mu.Unlock()
	if !aliased {
		return r.Runtime.Probe(ctx, loc)
	}
	observation, err := r.Runtime.Probe(ctx, alias.physical)
	observation.Locator = alias.logical
	return observation, err
}
func (r *schedulingRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	input, err := r.Runtime.Observe(ctx)
	if err != nil {
		return nil, err
	}
	output := make(chan runtime.Observation)
	go func() {
		defer close(output)
		for observation := range input {
			r.rig.mu.Lock()
			_, suppress := r.rig.aliases[observation.Locator.Claim]
			var copies []runtime.Observation
			for _, alias := range r.rig.aliases {
				if alias.physical.Claim == observation.Locator.Claim {
					copy := observation
					copy.Locator = alias.logical
					copies = append(copies, copy)
				}
			}
			r.rig.mu.Unlock()
			if !suppress {
				copies = append(copies, observation)
			}
			for _, copy := range copies {
				select {
				case output <- copy:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return output, nil
}

func schedulingSplitCase(t *testing.T) {
	r := newSchedulingHoldRig(t, true)
	h := r.openAsked()
	const issue, spare = schedulingHoldIssue, "SCHED-99"
	b := r.token(issue, schedulingRoles.B)
	spareToken := r.token(spare, schedulingRoles.B)
	r.board.show(spare, "in_progress")
	seedWorkflowTree(r.t, r.cfg.PostgresDSN, r.project, record.Issue{Key: spare, Project: r.cfg.Project, Tree: spare,
		Repo: schedulingRepository.String(), GitHubRepo: schedulingRepository.String(), DefaultBranch: "master",
		Title: spare, Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"})
	// Operator spawn is a real daemon launch through the configured boot runtime.
	r.d.spawn(api.SpawnRequest{Tree: spare, Issue: spare, Role: schedulingRoles.B, Prompt: "Wait for the fixture."})
	if !r.ready(spareToken, time.Now().Add(12*time.Minute)) {
		r.t.Fatal("setup: second real split pod never ready")
	}
	r.assertPod(spareToken)
	// Keep a short unread setup barrier until the exact in-flight state is durably seeded.
	r.setUnread(true)
	r.tell(b, schedulingPlan{Answer: h.round, Report: true})
	if !r.until(time.Now().Add(time.Minute), func() bool { return r.settled(issue, h.round, "") }) {
		r.t.Fatal("setup: split has unrelated answer/turn/report hold")
	}
	original := r.stored(b)
	physical := r.stored(spareToken)
	if original.Locator == nil || physical.Locator == nil || original.Locator.Sandbox.PodUID == physical.Locator.Sandbox.PodUID {
		r.t.Fatal("setup: split needs two distinct real pods")
	}
	originalProcess := *original.Locator
	r.quietAgents()
	r.d.stop()
	logical := *physical.Locator
	logical.Claim = b
	original.Locator = &logical
	r.mu.Lock()
	r.aliases = map[claim.Token]schedulingAlias{b: {physical: *physical.Locator, logical: logical}}
	r.mu.Unlock()
	if _, err := r.st.PutClaim(r.ctx, original); err != nil {
		r.t.Fatal(err)
	}
	r.setUnread(false)
	r.boot()
	r.resumeAgentPosts()
	r.snapshot(issue)
	for _, x := range r.group(issue) {
		if x.State == supervise.StateQueued || x.State == supervise.StateWorking || x.UpdateSignalledAt == nil ||
			claim.ReadSessionWork(x.ActivityAt, x.LastTurnStart, x.ActivityBackground) != claim.WorkSettled {
			r.t.Fatal("setup: unrelated hold masks split")
		}
		if _, err := r.rt.PodDrift(r.ctx, runtime.Known{Claim: x.Token, Locator: x.Locator}); err != nil {
			r.t.Fatalf("setup: real split pod read failed: %v", err)
		}
		r.assertPod(x.Token)
	}
	if _, found, err := r.st.OpenPause(r.ctx, r.cfg.Project); err != nil || found {
		r.t.Fatal("setup: unrelated pause masks split")
	}
	start := r.watchHold(h, "split", "decision or replacement crossed two valid real pod records")
	// Settle the same claim identity back to its real original process, as the in-flight
	// replacement's claim writes would settle it. Startup scheduling, not a manual walk, decides.
	r.quietAgents()
	r.d.stop()
	restored := r.stored(b)
	restored.Locator = &originalProcess
	if _, err := r.st.PutClaim(r.ctx, restored); err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	r.aliases = nil
	r.mu.Unlock()
	cleared := time.Now().UTC()
	r.boot()
	r.resumeAgentPosts()
	h.row["holds"] = []map[string]any{{"kind": "split", "startedAt": start, "endedAt": cleared, "evidence": "two Kubernetes UID reads, real runtime drift reads, seeded in-flight process identity"}}
	h.row["dueAtBound"] = true
	h.row["lastHoldClearedAt"] = cleared
	r.decide(h.row, cleared, cleared.Add(schedulingLimit))
	r.finish()
}
