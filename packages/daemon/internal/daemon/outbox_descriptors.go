package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func effect[P record.OutboxPayload](r *outbox, run func(context.Context, record.OutboxRow, P) error, retry outboxkit.Retry) outboxkit.Entry {
	return outboxkit.Describe(outboxkit.Descriptor[P, struct{}]{
		Retry: retry,
		Execute: func(ctx context.Context, row record.OutboxRow, payload P, _ struct{}) error {
			if r.beforeExecute != nil {
				r.beforeExecute(row)
			}
			return run(ctx, row, payload)
		},
	})
}

func validatedEffect[P record.OutboxPayload, R any](r *outbox, validate func(context.Context, record.OutboxRow, P) (R, outboxkit.Verdict, error), run func(context.Context, record.OutboxRow, P, R) error, retry outboxkit.Retry) outboxkit.Entry {
	return outboxkit.Describe(outboxkit.Descriptor[P, R]{
		Validate: validate, Retry: retry,
		Execute: func(ctx context.Context, row record.OutboxRow, payload P, read R) error {
			if r.beforeExecute != nil {
				r.beforeExecute(row)
			}
			return run(ctx, row, payload, read)
		},
	})
}

func dispatchRefused(err error) bool {
	_, permanent := dispatch.PermanentRefusal(err)
	return permanent
}
func branchRefused(err error) bool { _, permanent := ghbranch.PermanentRefusal(err); return permanent }
func designGatesRefused(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
}
func roleHoldersRefused(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Code != "" && (refusal.Status == http.StatusBadRequest || refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound)
}
func stateRefused(err error) bool {
	var denied notify.ErrPublishDenied
	var refused notify.ErrMessageRefused
	return errors.As(err, &denied) || errors.As(err, &refused)
}
func hookRefused(err error) bool {
	var undelivered *keptRoleMessageUndelivered
	return errors.As(err, &undelivered)
}

// descriptors is the executable vocabulary of the outbox.
func (r *outbox) descriptors() []outboxkit.Entry {
	ordinary := outboxkit.Retry{}
	board := outboxkit.Retry{Permanent: dispatchRefused}
	branch := outboxkit.Retry{Permanent: branchRefused, Budgets: []githubrest.Budget{githubrest.BudgetCore, githubrest.BudgetSecondary}}
	github := outboxkit.Retry{Budgets: []githubrest.Budget{githubrest.BudgetCore, githubrest.BudgetSecondary}}
	route := outboxkit.Retry{RouteWait: true}
	recordRetry := outboxkit.Retry{Permanent: recordRefused, RouteWait: true}
	state := outboxkit.Retry{Permanent: stateRefused}
	return []outboxkit.Entry{
		validatedEffect(r, r.validateSupervise, r.superviseEffect, ordinary),
		effect(r, r.suspendIssue, ordinary),
		effect(r, r.checkIssueWorkspace, ordinary),
		effect(r, r.releaseIssue, ordinary),
		effect(r, r.linger, ordinary),
		effect(r, r.removeWorkspace, ordinary),
		effect(r, r.seedGate, ordinary),
		effect(r, r.seedPendingBasis, ordinary),
		effect(r, r.seedReparent, ordinary),
		validatedEffect(r, r.validateIssueBranch, r.issueBranch, branch),
		effect(r, r.taskBranch, github),
		effect(r, r.checkWake, ordinary),
		effect(r, r.checkLook, ordinary),
		effect(r, r.checkBound, ordinary),
		effect(r, r.retroBound, ordinary),
		effect(r, r.status, board),
		effect(r, r.message, board),
		validatedEffect(r, r.validateNotice, r.noticeEffect, ordinary),
		validatedEffect(r, r.validateControllerNotice, func(ctx context.Context, row record.OutboxRow, p record.ControllerNotice, _ struct{}) error {
			return r.controllerNotice(ctx, row, p)
		}, outboxkit.Retry{Permanent: func(err error) bool { return errors.Is(err, alertline.ErrNoTopic) }}),
		effect(r, r.roleMessage, ordinary),
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.GatedStepsPublish) error {
			return r.publishGatedSteps(ctx, p)
		}, ordinary),
		effect(r, func(ctx context.Context, row record.OutboxRow, _ record.ProjectControllerPublish) error {
			return r.publishProjectController(ctx, row.Issue)
		}, route),
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.DesignGatesPublish) error {
			return r.publishDesignGates(ctx, p)
		}, outboxkit.Retry{Permanent: designGatesRefused}),
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.RoleHoldersPublish) error {
			return r.publishRoleHolders(ctx, p)
		}, outboxkit.Retry{Permanent: roleHoldersRefused, RouteWait: true}),
		effect(r, r.closeWaitPublish, ordinary),
		effect(r, r.phaseEnded, ordinary),
		effect(r, r.hookPrompt, outboxkit.Retry{Permanent: hookRefused}),
		effect(r, r.capPrompt, ordinary),
		effect(r, r.updateAsk, ordinary),
		effect(r, r.mergeQueueRead, ordinary),
		effect(r, r.mergeQueueRemoval, ordinary),
		effect(r, r.conflictConfirm, ordinary),
		effect(r, r.mergeForwardMessage, ordinary),
		effect(r, r.pullRequestLinkRead, ordinary),
		effect(r, r.pullRequestBranchRead, ordinary),
		effect(r, r.releaseClaim, board),
		effect(r, func(ctx context.Context, row record.OutboxRow, _ record.DesignNewsReconcile) error {
			return r.designChanges(ctx, row)
		}, ordinary),
		effect(r, func(ctx context.Context, row record.OutboxRow, _ record.CloseRead) error {
			return r.closeRead(ctx, row)
		}, ordinary),
		validatedEffect(r, r.validateMergeRead, r.mergeRead, github),
		effect(r, r.forwardMergeRead, ordinary),
		effect(r, r.stepRecordEffect, recordRetry),
		effect(r, r.publishPlanRecord, recordRetry),
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateChange) error {
			return r.stateEvents(ctx, row, p)
		}, state),
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateAdmission) error {
			return r.stateEvents(ctx, row, p)
		}, state),
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateBoot) error {
			return r.stateEvents(ctx, row, p)
		}, state),
	}
}

func (r *outbox) superviseEffect(ctx context.Context, row record.OutboxRow, p record.SuperviseRequest, read superviseValidation) error {
	if err := r.supervise(ctx, row, p, read); err != nil {
		return err
	}
	return r.settleKept(ctx, row, p, false)
}

func (r *outbox) effectRegistry() *outboxkit.Registry {
	r.registryOnce.Do(func() {
		var kinds []record.OutboxKind
		for _, lane := range record.OutboxLanes() {
			kinds = append(kinds, record.LaneKinds(lane)...)
		}
		var err error
		r.registry, err = outboxkit.NewRegistry(kinds, outboxTransient, r.descriptors()...)
		if err != nil {
			panic(err)
		}
	})
	return r.registry
}
