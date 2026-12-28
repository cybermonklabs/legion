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
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *projectReleaser) readAll(ctx context.Context, run *releaseRun, pods []*releasePod) []releaseRead {
	reads := make([]releaseRead, len(pods))
	var wg sync.WaitGroup
	for i, pod := range pods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := pg.Worker(ctx, pg.ClassSupervise)
			if pod.class == releaseByLauncher {
				reads[i] = r.launcherRead(ctx, pod.sandbox.Issue)
			} else {
				reads[i] = r.readPod(ctx, pod.sandbox.Issue)
			}
			r.noteRead(run, pod, reads[i])
		}()
	}
	wg.Wait()
	return reads
}

func (r *projectReleaser) readPod(ctx context.Context, issue string) releaseRead {
	if read := r.read(ctx, issue); read.read {
		return read
	}
	return r.launcherRead(ctx, issue)
}

func (r *projectReleaser) read(ctx context.Context, issue string) releaseRead {
	running := runningClaims(r.issueViews(issue))
	i := slices.IndexFunc(running, func(c supervise.ClaimView) bool { return c.Role != claim.RoleReviewer })
	if i < 0 {
		return releaseRead{}
	}
	picked := running[i]
	request, err := r.unpushedRead(ctx, issue)
	var work runtime.UnpushedWork
	if err == nil {
		work, err = r.pods.ReadUnpushed(ctx, request, picked.Token)
	}
	if err != nil {
		return releaseRead{read: true, refusal: r.keepWhole(err.Error(), "issue", issue, "claim", picked.Token, "role", picked.Role)}
	}
	return releaseRead{read: true, work: work}
}

func (r *projectReleaser) launcherRead(ctx context.Context, issue string) releaseRead {
	work, err := readWithMergedHeads(ctx, r.store, r.project, issue, func(heads []string) (runtime.WorkspaceWork, error) {
		return r.pods.PodWorkspaceWork(ctx, issue, heads)
	})
	if err != nil {
		return releaseRead{launcher: true, refusal: r.keepWhole(err.Error(), "issue", issue, "read", "launcher")}
	}
	return releaseRead{read: true, launcher: true, work: runtime.UnpushedWork{Commits: work.Count, WorkingCopyChanged: work.Changed}}
}

func (r *projectReleaser) unpushedRead(ctx context.Context, issue string) (runtime.UnpushedRead, error) {
	merged, err := r.store.PullRequestMerged(ctx, issue)
	if err != nil {
		return runtime.UnpushedRead{}, fmt.Errorf("read whether the pull request of %s merged, for the read of its workspace: %w", issue, err)
	}
	heads, err := r.store.MergedHeads(ctx, r.project, issue)
	if err != nil {
		return runtime.UnpushedRead{}, fmt.Errorf("read the merged heads of %s, for the read of its workspace: %w", issue, err)
	}
	claims, err := r.store.IssueClaims(ctx, r.project, issue)
	if err != nil {
		return runtime.UnpushedRead{}, fmt.Errorf("for the read of %s's workspace: %w", issue, err)
	}
	var sessions []string
	for _, c := range claims {
		holds, err := r.store.ClaimHolds(ctx, r.project, c.Token)
		if err != nil {
			return runtime.UnpushedRead{}, fmt.Errorf("read the session names %s holds, for the read of %s's workspace: %w", c.Token, issue, err)
		}
		for _, h := range holds {
			if (h.Kind == supervise.HoldSessionID || h.Kind == supervise.HoldFileID) && claim.SessionIDRule.MatchString(h.Name) {
				sessions = append(sessions, h.Name)
			}
		}
	}
	slices.Sort(sessions)
	sessions = slices.Compact(sessions)
	if len(sessions) > shimwire.MaxReadUnpushedSessions {
		return runtime.UnpushedRead{}, fmt.Errorf("the claims of %s hold %d session names, more than the %d a read of its workspace carries, so the daemon did not read it",
			issue, len(sessions), shimwire.MaxReadUnpushedSessions)
	}
	return runtime.UnpushedRead{Issue: issue, Merged: merged, Sessions: sessions, MergedHeads: heads}, nil
}

func (r *projectReleaser) noteRead(run *releaseRun, pod *releasePod, read releaseRead) {
	run.mu.Lock()
	defer run.mu.Unlock()
	writeRead(&run.result.Sandboxes[pod.line], read)
}

func writeRead(line *api.ReleasedSandbox, read releaseRead) {
	line.Commits, line.WorkingCopyChanged, line.Refusal = nil, nil, ""
	if read.launcher {
		line.Reason = launcherReason(read)
	}
	if !read.read {
		return
	}
	if read.refusal != "" {
		line.Refusal = read.refusal
		return
	}
	commits, changed := read.work.Commits, read.work.WorkingCopyChanged
	line.Commits, line.WorkingCopyChanged = &commits, &changed
}

func launcherReason(read releaseRead) string {
	if !read.read {
		return releaseLauncherUnread + read.refusal
	}
	return releaseLauncherRead
}

func (r *projectReleaser) asks(ctx context.Context, read releaseRead, claims []supervise.ClaimView) (bool, backgroundHold) {
	if !read.read && len(runningClaims(claims)) == 0 {
		return false, backgroundHold{}
	}
	if read.work.Commits > 0 || read.refusal != "" || inTurn(claims) {
		return true, backgroundHold{}
	}
	hold := r.background(ctx, claims)
	return hold.holds(), hold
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

func (r *projectReleaser) takePod(ctx context.Context, run *releaseRun, pod *releasePod) {
	if pod.class == releaseByLauncher {
		r.stopAndDelete(ctx, run, pod, releaseRead{})
		return
	}
	first := r.read(ctx, pod.sandbox.Issue)
	r.noteRead(run, pod, first)
	firstAsks, hold := r.asks(ctx, first, r.issueViews(pod.sandbox.Issue))
	if firstAsks {
		asked, err := r.ask(ctx, run, pod, hold)
		if asked {
			err = r.wait(ctx, run, pod)
		}
		if err != nil {
			r.leave(ctx, run, pod, err.Error())
			return
		}
	}
	last := r.read(ctx, pod.sandbox.Issue)
	lastAsks := false
	if !firstAsks {
		lastAsks, hold = r.asks(ctx, last, r.issueViews(pod.sandbox.Issue))
	}
	if lastAsks {
		asked, err := r.ask(ctx, run, pod, hold)
		if last.read && (asked || err != nil) {
			r.noteRead(run, pod, last)
		}
		if asked {
			err = r.wait(ctx, run, pod)
		}
		if err != nil {
			r.leave(ctx, run, pod, err.Error())
			return
		}
		if asked {
			last = r.read(ctx, pod.sandbox.Issue)
		}
	}
	if ctx.Err() != nil {
		return
	}
	r.stopAndDelete(ctx, run, pod, last)
}

func (r *projectReleaser) ask(ctx context.Context, run *releaseRun, pod *releasePod, hold backgroundHold) (bool, error) {
	wait := r.retry
	for {
		asked, err := r.askOnce(ctx, run, pod, hold)
		if err == nil {
			if asked && !r.now().Before(run.bound) {
				r.atBound(run, pod)
				r.log.Error("project release: enqueue the ask to the pod's roles; it was written only at the bound, which left its roles no time to answer, so the release leaves the pod",
					"release", run.id, "sandbox", pod.sandbox.Name, "bound", run.bound.Format(time.RFC3339))
				return false, errors.New(releaseAskAtBound)
			}
			return asked, nil
		}
		if ctx.Err() != nil {
			return false, nil
		}
		left := run.bound.Sub(r.now())
		if left <= 0 {
			r.log.Error("project release: enqueue the ask to the pod's roles; it could not be written by the bound, so no role of the pod is asked and the release leaves the pod",
				"release", run.id, "sandbox", pod.sandbox.Name, "error", err)
			return false, fmt.Errorf("%s: %w", releaseAskUnwritten, err)
		}
		pause := min(wait, left)
		r.log.Warn("project release: enqueue the ask to the pod's roles; writing it again",
			"release", run.id, "sandbox", pod.sandbox.Name, "retryIn", pause.String(), "error", err)
		if backoff.Sleep(ctx, pause) != nil {
			return false, nil
		}
		wait = min(2*wait, projectReleaseRetryMax)
	}
}

func (r *projectReleaser) askOnce(ctx context.Context, run *releaseRun, pod *releasePod, hold backgroundHold) (bool, error) {
	running := runningClaims(r.issueViews(pod.sandbox.Issue))
	if len(running) == 0 {
		return false, nil
	}
	if r.enqueue == nil {
		r.log.Info("project release: this deployment has no outbox, so no role of the pod is asked",
			"release", run.id, "sandbox", pod.sandbox.Name)
		return false, nil
	}
	round := projectReleaseRound(run.id)
	text := supervise.ReleaseTask(round, pod.sandbox.Issue, run.bound)
	rows := make([]record.OutboxPayload, len(running))
	for i, c := range running {
		named, err := record.SuperviseClaimNamed(r.project, pod.sandbox.Issue, c.Role, c.Token)
		if err != nil {
			return false, fmt.Errorf("name the claim %s of %s for the release's ask: %w", c.Token, pod.sandbox.Issue, err)
		}
		rows[i] = record.UpdateAsk{Role: c.Role, Claim: named, Round: round, Pod: pod.sandbox.PodUID, Text: text}
	}
	run.mu.Lock()
	line := &run.result.Sandboxes[pod.line]
	before := len(line.Asked)
	for _, c := range running {
		run.asked[c.Token] = releaseAsk{line: pod.line, nudge: pod.nudge}
		line.Asked = append(line.Asked, api.ReleasedAsk{Token: c.Token, Role: c.Role})
	}
	run.mu.Unlock()
	written, err := r.enqueue(ctx, pod.sandbox.Issue, rows...)
	if err == nil && !written {
		err = fmt.Errorf("the asks to the roles of %s: %w", pod.sandbox.Issue, claim.ErrKeyOfAnotherProject)
	}
	if err != nil {
		run.mu.Lock()
		line = &run.result.Sandboxes[pod.line]
		line.Asked = line.Asked[:before]
		for _, c := range running {
			delete(run.asked, c.Token)
		}
		run.mu.Unlock()
		return false, err
	}
	r.log.Info("project release: asked each running role of the pod to push what it keeps and end its turn",
		append([]any{"release", run.id, "sandbox", pod.sandbox.Name, "roles", len(rows), "bound", run.bound.Format(time.RFC3339)},
			hold.attributes()...)...)
	r.record(ctx, run)
	return true, nil
}

func (r *projectReleaser) wait(ctx context.Context, run *releaseRun, pod *releasePod) error {
	bound := r.boundTimer(run.bound)
	defer bound.Stop()
	reread := time.NewTicker(r.reread)
	defer reread.Stop()
	for {
		if run.answeredAll(pod) {
			claims := r.issueViews(pod.sandbox.Issue)
			if !inTurn(claims) && !r.background(ctx, claims).holds() {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-bound.C():
			kept := r.atBound(run, pod)
			r.record(ctx, run)
			if !kept {
				return errors.New(releaseAskUnreached)
			}
			return nil
		case <-reread.C:
		case <-pod.nudge:
		}
	}
}

func (run *releaseRun) answeredAll(pod *releasePod) bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	for _, asked := range run.result.Sandboxes[pod.line].Asked {
		if asked.AnsweredAt == nil {
			return false
		}
	}
	return true
}

func (run *releaseRun) reach(token claim.Token, now time.Time) {
	run.mu.Lock()
	defer run.mu.Unlock()
	asked, ok := run.asked[token]
	if !ok || !now.Before(run.bound) {
		return
	}
	asked.reached = true
	run.asked[token] = asked
}

func (r *projectReleaser) atBound(run *releaseRun, pod *releasePod) bool {
	dropped, kept := run.passBound(pod)
	for _, token := range dropped {
		r.log.Warn("project release: the ask reached no session of the role by the bound, so the pod's line does not name it asked",
			"release", run.id, "sandbox", pod.sandbox.Name, "claim", token)
	}
	return kept
}

func (run *releaseRun) passBound(pod *releasePod) (dropped []claim.Token, kept bool) {
	run.mu.Lock()
	defer run.mu.Unlock()
	line := &run.result.Sandboxes[pod.line]
	line.Asked = slices.DeleteFunc(line.Asked, func(ask api.ReleasedAsk) bool {
		if ask.AnsweredAt != nil || run.asked[ask.Token].reached {
			return false
		}
		delete(run.asked, ask.Token)
		dropped = append(dropped, ask.Token)
		return true
	})
	for i := range line.Asked {
		if line.Asked[i].AnsweredAt == nil {
			line.Asked[i].Bound = true
		}
	}
	return dropped, len(line.Asked) > 0
}

func (r *projectReleaser) stopAndDelete(ctx context.Context, run *releaseRun, pod *releasePod, last releaseRead) {
	tokens := releaseStopTokens(pod.stop)
	pending, stopDeadline := r.stopClaims(ctx, run, tokens, "the project release stops it to delete its pod")
	if ctx.Err() != nil {
		return
	}
	if len(pending) > 0 {
		r.leave(ctx, run, pod, "its claims were "+r.stopWaitRanOut()+": "+pendingWords(pending))
		return
	}
	if !last.read && run.unreached(pod) {
		last = r.launcherRead(ctx, pod.sandbox.Issue)
	}
	reader, readsSave := r.pods.(runtime.PodWorkspaceSaveReader)
	saveReason := ""
	if readsSave {
		saveReason = r.waitForWorkspaceSave(ctx, reader, pod.sandbox.Issue, pod.sandbox.PodUID, stopDeadline)
	}
	if ctx.Err() != nil {
		return
	}
	authorized, unsettled := false, ""
	err := r.pods.SuspendIssue(ctx, pod.sandbox.Issue, pod.sandbox.Tree, func(context.Context) (bool, error) {
		if readsSave {
			current, known := reader.IssuePod(pod.sandbox.Issue)
			if !known || (current != "" && current != pod.sandbox.PodUID) {
				unsettled = "the runtime could not confirm that the release still named the pod it was about to delete"
				return false, nil
			}
		}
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
	line := &run.result.Sandboxes[pod.line]
	writeDeleted(line, last)
	if saveReason != "" {
		if line.Reason != "" {
			line.Reason += reasonSeparator
		}
		line.Reason += saveReason
	}
	outcome := line.Outcome
	run.mu.Unlock()
	r.log.Info("project release: deleted an issue pod", "release", run.id, "sandbox", pod.sandbox.Name, "outcome", outcome)
	if err := r.store.EndPodHoldStreaks(ctx, r.project, pod.sandbox.Issue); err != nil {
		r.log.Warn("project release: could not end a deleted pod's hold streaks", "release", run.id, "issue", pod.sandbox.Issue, "error", err)
	}
	r.record(ctx, run)
}

func (r *projectReleaser) waitForWorkspaceSave(ctx context.Context, reader runtime.PodWorkspaceSaveReader, issue, pod string, deadline time.Time) string {
	clock := r.settlementClock()
	bound := clock.NewTimer(deadline.Sub(clock.Now()))
	defer bound.Stop()
	reread := time.NewTicker(r.reread)
	defer reread.Stop()
	// detail is the last state a read found not saved. The first read always runs, with the read's
	// own bound when the release bound is spent or nearly so: a pod with a virtual workspace still
	// has its state read and noted, and the release goes on right after. A pod with no virtual
	// workspace answers at once, and its answer adds no note. A later read that gets no answer
	// leaves the last state read in force.
	detail := ""
	for {
		if current, known := reader.IssuePod(issue); known && (current == "" || current != pod) {
			return ""
		}
		left := deadline.Sub(clock.Now())
		if detail != "" && left <= 0 {
			return "the final workspace save was unconfirmed at the release bound: " + detail
		}
		wait := left
		if detail == "" {
			wait = max(left, runtime.PodWorkspaceSaveReadBound)
		}
		probe, cancel := context.WithTimeout(ctx, wait)
		ready, answered, why := finalWorkspaceSaveStatus(probe, reader, issue, pod)
		cancel()
		switch {
		case !answered && detail != "":
		case ready:
			return ""
		default:
			detail = why
		}
		select {
		case <-ctx.Done():
			return ""
		case <-bound.C():
			return "the final workspace save was unconfirmed at the release bound: " + detail
		case <-reread.C:
		}
	}
}

func (run *releaseRun) unreached(pod *releasePod) bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	line := run.result.Sandboxes[pod.line]
	return line.Commits == nil && line.Refusal == ""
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

func writeDeleted(line *api.ReleasedSandbox, last releaseRead) {
	if !last.read && (line.Commits != nil || line.Refusal != "") {
		line.Outcome, line.Reason = api.ReleaseDeletedReadRefused, releaseNoRoleAtLastRead
		return
	}
	writeRead(line, last)
	line.Outcome = deletedOutcome(last)
}

func deletedOutcome(read releaseRead) api.ReleaseOutcome {
	switch {
	case !read.read:
		return api.ReleaseDeletedUnread
	case read.refusal != "":
		return api.ReleaseDeletedReadRefused
	case read.work.Commits > 0:
		return api.ReleaseDeletedLost
	}
	return api.ReleaseDeletedClean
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
	unended := r.hold(ctx, run, held, others, "the project release leaves its pod: "+kept)
	run.mu.Lock()
	line := &run.result.Sandboxes[pod.line]
	reason := strings.Join(append([]string{kept}, unended...), reasonSeparator)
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
				r.stopHeld(ctx, m, token, run.heldRefused)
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
