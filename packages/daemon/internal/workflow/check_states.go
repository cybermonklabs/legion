package workflow

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) checkState(ctx context.Context, tx pgx.Tx, fact intake.DispatchCheckState) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	replaying := intake.FactSource(ctx) == intake.DaemonSource
	var before record.HeadStates
	if !replaying {
		before, err = e.store.HeadStates(ctx, tx, fact.Key, fact.Repo, fact.Head)
		if err != nil {
			return intake.Result{}, err
		}
	}
	changed, err := e.store.PutCheckSet(ctx, tx, fact.Key, fact.Repo, fact.Head, fact.Checks, fact.Mark.Seq)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Check != "" {
		state := record.HeldCheckState{Issue: fact.Key, Repo: fact.Repo, Head: fact.Head, Check: fact.Check,
			State: fact.State, Reason: fact.Reason, CICase: fact.CICase, Roles: fact.Roles, Seq: fact.Mark.Seq}
		stateChanged, err := e.store.PutCheckState(ctx, tx, state)
		if err != nil {
			return intake.Result{}, err
		}
		changed = changed || stateChanged
	}
	if changed {
		e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
			"state", fact.State, "reason", fact.Reason)
	}
	if replaying || !changed {
		return intake.Result{}, nil
	}
	after, err := e.store.HeadStates(ctx, tx, fact.Key, fact.Repo, fact.Head)
	if err != nil || sameDispatchAnswer(before, after) {
		return intake.Result{}, err
	}
	if after.Settled() {
		if err := e.tellDispatchChecks(ctx, tx, *issue, fact.Repo, fact.Head, after); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, e.recheckReviews(ctx, tx, *issue, fact.Repo, fact.Head)
}

func sameDispatchAnswer(before, after record.HeadStates) bool {
	if (before.Checks == nil) != (after.Checks == nil) || len(before.Checks) != len(after.Checks) {
		return false
	}
	members := make(map[string]bool, len(before.Checks))
	for _, check := range before.Checks {
		members[check] = true
	}
	for _, check := range after.Checks {
		a, b := before.States[check], after.States[check]
		if !members[check] || a.State != b.State || a.Reason != b.Reason || a.CICase != b.CICase {
			return false
		}
	}
	return true
}

func matchesCheckHead(pr *record.PullRequest, repo, head string) bool {
	return pr != nil && pr.State == record.PullRequestOpen && pr.HeadSHA == head && strings.EqualFold(pr.Repo, repo)
}

func (e *Engine) tellDispatchChecks(ctx context.Context, tx pgx.Tx, issue record.Issue, repo, head string, answer record.HeadStates) error {
	requests, err := e.store.ProjectionPullRequests(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	prs := requests[issue.Key]
	var failed, noPass []string
	checks := slices.Clone(answer.Checks)
	slices.Sort(checks)
	for _, check := range checks {
		state := answer.States[check]
		switch {
		case state.State == "no" && state.Reason == dispatch.PassStandsReasonFail:
			failed = append(failed, check)
		case state.State == "no":
			noPass = append(noPass, check+" ("+state.CICase+")")
		}
	}
	message := "CI settled at " + head + "."
	if len(failed) > 0 {
		message += " Dispatch reports failed checks " + strings.Join(failed, ", ") + "."
	}
	if len(noPass) > 0 {
		message += " Dispatch reports no passing result for checks " + strings.Join(noPass, ", ") + "."
	}
	switch {
	case len(checks) == 0:
		message += " Dispatch reports no applicable checks."
	case len(failed) == 0 && len(noPass) == 0:
		message += " Dispatch reports that every applicable check passed."
	}
	told := map[claim.Token]bool{}
	tell := func(pr *record.PullRequest) error {
		if !matchesCheckHead(pr, repo, head) {
			return nil
		}
		return e.tellChecks(ctx, tx, issue, pr, message, told)
	}
	if err := tell(prs.Merge); err != nil {
		return err
	}
	for _, task := range slices.Sorted(maps.Keys(prs.Tasks)) {
		if err := tell(prs.Tasks[task]); err != nil {
			return err
		}
	}
	for i := range prs.Set {
		if err := tell(&prs.Set[i]); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) reviewChecksSettled(ctx context.Context, tx pgx.Tx, issue string, pulls roundPulls) (bool, error) {
	settled := func(pr *record.PullRequest) (bool, error) {
		if pr == nil || pr.State != record.PullRequestOpen {
			return true, nil
		}
		held, err := e.store.HeadStates(ctx, tx, issue, pr.Repo, pr.HeadSHA)
		return held.Settled(), err
	}
	if ready, err := settled(pulls.own); err != nil || !ready {
		return ready, err
	}
	for i := range pulls.others {
		pr := &pulls.others[i]
		if mergesInRound(*pr, false) {
			if ready, err := settled(pr); err != nil || !ready {
				return ready, err
			}
		}
	}
	return true, nil
}

func (e *Engine) recheckReviews(ctx context.Context, tx pgx.Tx, issue record.Issue, repo, head string) error {
	if issue.Project != e.cfg.Project || !record.InWorkflow(issue) {
		return nil
	}
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return err
	}
	var moved bool
	for _, s := range scopes {
		if moved {
			s, err = e.scopeAgain(ctx, tx, s)
			if err != nil {
				return err
			}
		}
		if !s.reviewRoundOpen() || s.walk.Wait == record.StepWaitVerifying {
			continue
		}
		own, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		pulls, err := e.roundPullsOn(ctx, tx, s, own)
		if err != nil {
			return err
		}
		if head != "" && !matchesCheckHead(own, repo, head) && !slices.ContainsFunc(pulls.others, func(pr record.PullRequest) bool {
			return mergesInRound(pr, false) && matchesCheckHead(&pr, repo, head)
		}) {
			continue
		}
		row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		before := e.reviewRound(s.roundAt(), row, pulls)
		if before.outcome != roundApproved {
			continue
		}
		advanced, err := e.settleRound(ctx, tx, s, row, pulls, before, "Dispatch's check states")
		if err != nil {
			return err
		}
		moved = moved || advanced
	}
	return nil
}
