package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *projectReleaser) takePod(ctx context.Context, run *releaseRun, pod *releasePod) {
	r.wait(ctx, run, pod)
	if ctx.Err() != nil {
		return
	}
	r.stopAndDelete(ctx, run, pod)
}

func (r *projectReleaser) holds(ctx context.Context, issue string) (bool, []any) {
	claims := r.issueViews(issue)
	if len(runningClaims(claims)) == 0 {
		return false, nil
	}
	if inTurn(claims) {
		return true, []any{"inTurn", true}
	}
	hold := r.background(ctx, claims)
	return hold.holds(), hold.attributes()
}

func (r *projectReleaser) wait(ctx context.Context, run *releaseRun, pod *releasePod) {
	held, attributes := r.holds(ctx, pod.sandbox.Issue)
	if !held {
		return
	}
	r.log.Info("project release: a role of the pod is in a turn or reports background work; the release waits for it, up to the bound, before it stops the pod's roles",
		append([]any{"release", run.id, "sandbox", pod.sandbox.Name, "bound", run.bound.Format(time.RFC3339)}, attributes...)...)
	bound := r.boundTimer(run.bound)
	defer bound.Stop()
	reread := time.NewTicker(r.reread)
	defer reread.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-bound.C():
			r.log.Info("project release: the bound came while a role of the pod was in a turn or reported background work; the release stops the pod's roles, which cuts any turn",
				"release", run.id, "sandbox", pod.sandbox.Name)
			return
		case <-reread.C:
		}
		if held, _ = r.holds(ctx, pod.sandbox.Issue); !held {
			return
		}
	}
}

func (r *projectReleaser) background(ctx context.Context, claims []supervise.ClaimView) backgroundHold {
	var hold backgroundHold
	for _, view := range claims {
		if view.Locator == nil || view.Gone() {
			continue
		}
		c := view.Claim
		report, _, err := r.store.ClaimActivity(ctx, c.Token, c.Generation)
		if err != nil {
			r.log.Warn("project release: read the activity report of a claim of the pod; it holds the pod as a claim with no report",
				"claim", c.Token, "generation", c.Generation, "error", err)
			report = supervise.ActivityReport{}
		}
		c.ActivityAt, c.ActivityBackground, c.ActivityKinds = report.At, report.Background, report.Kinds
		hold.weigh(c)
	}
	return hold
}

func (r *projectReleaser) stopAndDelete(ctx context.Context, run *releaseRun, pod *releasePod) {
	tokens := releaseStopTokens(pod.stop)
	pending, err := r.stopClaims(ctx, run, pod.sandbox.Issue, tokens, "the project release stops it to delete its pod")
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		r.recordLeftPod(ctx, run, pod, r.keepWhole(err.Error(), "release", run.id, "sandbox", pod.sandbox.Name))
		return
	}
	if len(pending) > 0 {
		r.leave(ctx, run, pod, "its claims were "+r.stopWaitRanOut()+": "+pendingWords(pending))
		return
	}
	authorized, unsettled := false, ""
	err = r.pods.SuspendIssue(ctx, pod.sandbox.Issue, pod.sandbox.Tree, func(context.Context) (bool, error) {
		authorized = ctx.Err() == nil && !r.mark.finished()
		return authorized, nil
	}, func(ctx context.Context, read runtime.ActRead) error {
		if unsettled = r.settleReplacements(ctx, pod.sandbox.Issue, read); unsettled != "" {
			return errors.New(unsettled)
		}
		return nil
	})
	switch {
	case unsettled != "":
		r.leave(ctx, run, pod, unsettled)
		return
	case err != nil:
		r.leave(ctx, run, pod, "its delete failed: "+err.Error())
		return
	case !authorized:
		r.leave(ctx, run, pod, "the release finished, or the daemon stopped, as its delete began")
		return
	}
	run.mu.Lock()
	run.result.Sandboxes[pod.line].Outcome = api.ReleaseDeleted
	run.mu.Unlock()
	r.log.Info("project release: deleted an issue pod", "release", run.id, "sandbox", pod.sandbox.Name)
	if err := r.store.EndPodHoldStreaks(ctx, r.project, pod.sandbox.Issue); err != nil {
		r.log.Warn("project release: could not end a deleted pod's hold streaks", "release", run.id, "issue", pod.sandbox.Issue, "error", err)
	}
	r.record(ctx, run)
}

func (r *projectReleaser) settleReplacements(ctx context.Context, issue string, read runtime.ActRead) string {
	standing, err := r.store.PodReplacements(ctx, r.project)
	if err != nil {
		return "the records of the replacements of its pod could not be read, and the release does not delete it over a record it cannot settle: " + err.Error()
	}
	var notMade []store.PodReplacement
	for _, recorded := range standing {
		if recorded.Issue != issue {
			continue
		}
		state, err := read(ctx, recorded.Act)
		switch {
		case err != nil:
			return fmt.Sprintf("whether the recorded replacement %s of its pod was made could not be read, and the release does not delete the pod over a record it cannot settle: %v",
				recorded.Operation, err)
		case state == runtime.ActUncertain:
			return fmt.Sprintf("the runtime cannot say whether the recorded replacement %s of its pod was made, and the release does not delete the pod over a record it cannot settle",
				recorded.Operation)
		case state == runtime.ActNotMade:
			notMade = append(notMade, recorded)
		}
	}
	for _, recorded := range notMade {
		if err := r.store.ForgetPodReplacement(ctx, r.project, issue, recorded.Operation); err != nil {
			return fmt.Sprintf("the record of the replacement %s of its pod, which took nothing, could not be forgotten, and the release does not delete the pod over it: %v",
				recorded.Operation, err)
		}
		r.log.Info("project release: forgot the record of a replacement of the issue's pod that took nothing, before it deletes the pod",
			"issue", issue, "pod", recorded.PodUID, "operation", recorded.Operation)
	}
	return ""
}

func (r *projectReleaser) leave(ctx context.Context, run *releaseRun, pod *releasePod, why string) {
	kept := r.keepWhole(why, "release", run.id, "sandbox", pod.sandbox.Name)
	held := releaseStopTokens(pod.stop)
	var others []claim.Token
	for _, v := range r.issueViews(pod.sandbox.Issue) {
		if !slices.Contains(held, v.Token) {
			others = append(others, v.Token)
		}
	}
	r.cutStartsShort(run, held, "the project release leaves its pod: "+kept)
	var unended []string
	err := r.inTaskIssueOrder(ctx, pod.sandbox.Issue, func(ctx context.Context) error {
		var closed closedProjectTasks
		if len(held) > 0 {
			var err error
			closed, err = r.closeIssueTasks(ctx, run, pod.sandbox.Issue)
			if err != nil {
				return err
			}
		}
		unended = r.hold(ctx, run, held, others, "the project release leaves its pod: "+kept)
		if len(closed.tasks) > 0 {
			run.mu.Lock()
			run.heldTasks = append(run.heldTasks, heldTaskRelease{pod: pod, custody: closed})
			run.mu.Unlock()
		}
		return nil
	})
	if err != nil {
		unended = append(unended, r.keepWhole(err.Error(), "release", run.id, "sandbox", pod.sandbox.Name))
	}
	r.recordLeftPod(ctx, run, pod, strings.Join(append([]string{kept}, unended...), reasonSeparator))
}

func (r *projectReleaser) recordLeftPod(ctx context.Context, run *releaseRun, pod *releasePod, reason string) {
	run.mu.Lock()
	line := &run.result.Sandboxes[pod.line]
	line.Outcome, line.Reason = api.ReleaseLeft, reason
	run.mu.Unlock()
	r.log.Warn("project release: left an issue pod and its disk", "release", run.id, "sandbox", pod.sandbox.Name, "reason", reason)
	r.record(ctx, run)
}

func (r *projectReleaser) hold(ctx context.Context, run *releaseRun, held, others []claim.Token, reason string) []string {
	if len(held) > 0 {
		r.log.Info("project release: stops the claims of a Sandbox it leaves, so no boot starts them", "release", run.id,
			"claims", held, "reason", reason)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var unended []string
	add := func(sentence string) {
		mu.Lock()
		unended = append(unended, sentence)
		mu.Unlock()
	}
	take := func(token claim.Token, holds bool) {
		m, ok := r.machines.Machine(token)
		if !ok {
			if holds {
				run.heldRefused.set(token, releaseNoMachine)
			}
			return
		}
		if !holds && m.View().UpdateRound == "" {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := pg.Worker(ctx, pg.ClassSupervise)
			if holds {
				if why := m.UnprovenLaunch(ctx); why != "" {
					r.log.Warn("project release: does not stop a claim of a Sandbox it leaves, since a process of its launch could run there",
						"release", run.id, "claim", token, "detail", why)
					run.heldRefused.set(token, why)
					add(string(token) + ": " + why)
				} else {
					r.stopHeld(ctx, m, token, run.heldRefused)
				}
			}
			if round := m.View().UpdateRound; round != "" {
				if err := m.Handle(ctx, supervise.PodUpdateEnded{Claim: token, Round: round}); err != nil {
					r.log.Warn("project release: take a claim of a Sandbox it leaves out of its update round",
						"release", run.id, "claim", token, "round", round, "error", err)
					add(unendedRound(token, round, err.Error()))
				}
			} else if holds {
				if sentence := r.storedRound(ctx, token, run.heldRefused); sentence != "" {
					r.log.Warn("project release: the store holds a claim of a Sandbox it leaves in an update round its machine holds it in none of",
						"release", run.id, "claim", token, "detail", sentence)
					add(sentence)
				}
			}
		}()
	}
	for _, token := range held {
		take(token, true)
	}
	for _, token := range others {
		take(token, false)
	}
	wg.Wait()
	slices.Sort(unended)
	run.mu.Lock()
	run.held = append(run.held, held...)
	run.mu.Unlock()
	return unended
}

func (r *projectReleaser) storedRound(ctx context.Context, token claim.Token, refused *refusals) string {
	stored, found, err := r.store.ReadClaim(ctx, token)
	switch {
	case err != nil:
		return string(token) + ": its stored record could not be read: " + storetext.FarSideError(err.Error())
	case !found || stored.UpdateRound == "":
		return ""
	}
	why, ok := refused.of(token)
	if !ok {
		why = "the store holds it " + claimStanding(stored)
	}
	return unendedRound(token, stored.UpdateRound, why)
}

func unendedRound(token claim.Token, round, why string) string {
	return fmt.Sprintf("%s is still in pod update round %s, which the release could not end: %s",
		token, round, storetext.FarSideError(why))
}
