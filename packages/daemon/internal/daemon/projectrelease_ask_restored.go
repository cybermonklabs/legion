package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Control fixture for Task E c-sandbox (INFRA-9487): the release-asks-a-role dependency of legion
// 62641b88 projectrelease_pod.go, restored verbatim so the release census must find it.

const (
	releaseAskUnwritten = "the ask to its running roles could not be written"
	releaseAskAtBound   = "the ask to its running roles was written only at the bound, which left them no time to answer"
	releaseAskUnreached = "the ask reached no session of its running roles by the bound"
)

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
	text := supervise.ReleaseTask(round, run.bound)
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
