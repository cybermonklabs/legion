package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *outbox) descriptors() []outboxkit.Entry {
	none := outboxkit.Retry{}
	dispatchWrite := outboxkit.Retry{Permanent: dispatchWriteRefused}
	recordWrite := outboxkit.Retry{Permanent: recordRefused, RouteWait: true}
	stateEvent := outboxkit.Retry{Permanent: stateEventRefused}
	return []outboxkit.Entry{
		validated(r, r.validateSuperviseEffect, r.superviseEffect, none),
		ownedEffect(r.suspendIssue, none),
		ownedEffect(r.linger, none),
		validated(r, r.validateWorkspaceRemove, r.removeWorkspace, none),
		validated(r, r.validateGateSeed, r.seedGate, none),
		validated(r, r.validatePendingBasisSeed, unread(r.seedPendingBasis), none),
		ownedEffect(r.seedReparent, none),
		ownedEffect(r.checkWake, none),
		effect(r, r.checkBound, none),
		validated(r, r.validateWaitDue, r.waitDue, none),
		effect(r, r.selectedClaimRefresh, none),

		validated(r, r.validateStatus, r.status, dispatchWrite),
		validated(r, r.validateMessage, unread(r.postMessage), dispatchWrite),
		describe(r, record.OutboxKindNotice, r.validateNotice, r.executeNotice, none),
		effect(r, r.controllerNotice, outboxkit.Retry{Permanent: alertHasNoTopic}),
		validated(r, r.validateRoleMessage, r.roleMessage, none),
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.GatedStepsPublish) error {
			return r.publishGatedSteps(ctx, p)
		}, none),
		effect(r, func(ctx context.Context, row record.OutboxRow, _ record.ProjectControllerPublish) error {
			return r.publishProjectController(ctx, row.Issue)
		}, outboxkit.Retry{RouteWait: true}),
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.DesignGatesPublish) error {
			return r.publishDesignGates(ctx, p)
		}, outboxkit.Retry{Permanent: designGatesRefused}),
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.RoleHoldersPublish) error {
			return r.publishRoleHolders(ctx, p)
		}, outboxkit.Retry{Permanent: roleHoldersRefused, RouteWait: true}),
		outboxkit.DescribeAtomic(r.validateCoreOutage, effectRetry(record.OutboxKindCoreOutage, outboxkit.Retry{
			Permanent: dispatchWriteRefused, RouteWait: true,
		})),
		validated(r, r.validateOutstandingDeliveryChecks, r.queueOutstandingDeliveryChecks, none),

		validated(r, r.validatePhaseEnded, r.phaseEnded, none),
		validated(r, r.validateHookPrompt, r.hookPrompt, outboxkit.Retry{Permanent: hookPromptUndelivered}),
		validated(r, r.validateCapPrompt, r.capPrompt, none),
		validated(r, r.validateUpdateAsk, r.publishUpdateAsk, none),
		ownedEffect(r.agentMessage, none),
		ownedEffect(r.sendReportReturn, none),

		validated(r, r.validateClaimRelease, r.releaseClaim, dispatchWrite),

		validated(r, r.validateDesignChanges, r.reconcileDesignChanges, none),
		ownedEffect(r.goalCheckDue, none),
		ownedEffect(func(ctx context.Context, row record.OutboxRow, p record.RunReportRead) error {
			return r.readRunReport(ctx, row.Issue, p)
		}, none),

		effect(r, r.stepRecord, recordWrite),
		effect(r, r.publishPlanRecord, recordWrite),
		effect(r, r.publishAttestationRecord, outboxkit.Retry{
			Permanent: func(err error) bool { return errors.Is(err, errAttestationNoStep) || recordRefused(err) },
			RouteWait: true,
		}),
		effect(r, r.publishTaskLaunchExecution, outboxkit.Retry{Permanent: taskLaunchExecutionRefused, RouteWait: true}),
		effect(r, r.publishRoleFailure, outboxkit.Retry{Permanent: roleFailureRefused, RouteWait: true}),

		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateChange) error {
			return r.stateEvents(ctx, row, p)
		}, stateEvent),
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateAdmission) error {
			return r.stateEvents(ctx, row, p)
		}, stateEvent),
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateBoot) error {
			return r.stateEvents(ctx, row, p)
		}, stateEvent),

		effect(r, r.publishWorkerEvent, outboxkit.Retry{Permanent: workerEventRefused}),

		outboxkit.DescribeAtomic(func(ctx context.Context, row record.OutboxRow, p record.CorePoint) (outboxkit.Verdict, error) {
			applied, err := r.corePoint(ctx, row.Issue, p)
			if err == nil && !applied {
				return outboxkit.Verdict{Drop: "the core point owes neither an event nor a task reconciliation"}, nil
			}
			return outboxkit.Verdict{}, err
		}, effectRetry(record.OutboxKindCorePoint, none)),

		ownedEffect(r.gatewayClass, none),
	}
}

func (r *outbox) effects() *outboxkit.Registry {
	r.effectsOnce.Do(func() {
		registry, err := outboxkit.NewRegistry(outboxKinds(), r.descriptors()...)
		if err != nil {
			panic(fmt.Sprintf("the outbox's descriptors: %v", err))
		}
		r.registry = registry
	})
	return r.registry
}

func outboxKinds() []record.OutboxKind {
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		kinds = append(kinds, record.LaneKinds(lane)...)
	}
	return kinds
}

func effect[P record.OutboxPayload](r *outbox, execute func(context.Context, record.OutboxRow, P) error, retry outboxkit.Retry) outboxkit.Entry {
	return validated(r, nil, unread(execute), retry)
}

func ownedEffect[P record.OutboxPayload](apply func(context.Context, record.OutboxRow, P) error, retry outboxkit.Retry) outboxkit.Entry {
	var zero P
	return outboxkit.DescribeOwned(apply, effectRetry(zero.OutboxKind(), retry))
}

func unread[P record.OutboxPayload](execute func(context.Context, record.OutboxRow, P) error) func(context.Context, record.OutboxRow, P, struct{}) error {
	return func(ctx context.Context, row record.OutboxRow, payload P, _ struct{}) error {
		return execute(ctx, row, payload)
	}
}

func validated[P record.OutboxPayload, R any](r *outbox, validate func(context.Context, record.OutboxRow, P) (R, outboxkit.Verdict, error),
	execute func(context.Context, record.OutboxRow, P, R) error, retry outboxkit.Retry) outboxkit.Entry {
	var zero P
	return describe(r, zero.OutboxKind(), validate, execute, retry)
}

func describe[P record.OutboxPayload, R any](r *outbox, kind record.OutboxKind, validate func(context.Context, record.OutboxRow, P) (R, outboxkit.Verdict, error),
	execute func(context.Context, record.OutboxRow, P, R) error, retry outboxkit.Retry) outboxkit.Entry {
	retry = effectRetry(kind, retry)
	return outboxkit.DescribeKind(kind, outboxkit.Descriptor[P, R]{
		Validate: validate,
		Retry:    retry,
		Execute: func(ctx context.Context, row record.OutboxRow, payload P, read R) error {
			if r.beforeExecute != nil {
				r.beforeExecute(row)
			}
			return execute(ctx, row, payload, read)
		},
	})
}

func effectRetry(kind record.OutboxKind, retry outboxkit.Retry) outboxkit.Retry {
	own := retry.Permanent
	retry.Permanent = func(err error) bool { return messageRefused(kind, err) || own != nil && own(err) }
	return retry
}

func dispatchWriteRefused(err error) bool {
	_, permanent := dispatch.PermanentRefusal(err)
	return permanent
}

func designGatesRefused(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
}

func roleHoldersRefused(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Code != "" &&
		(refusal.Status == http.StatusBadRequest || refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound)
}

func stateEventRefused(err error) bool {
	return fault.EnvoyStatePublishFailure(err).Class == fault.Permanent
}

func workerEventRefused(err error) bool {
	return fault.EnvoyWorkerPublishFailure(err).Class == fault.Permanent
}

func taskLaunchExecutionRefused(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && (refusal.Status == http.StatusBadRequest || refusal.Status == http.StatusConflict)
}

func hookPromptUndelivered(err error) bool {
	var undelivered *keptRoleMessageUndelivered
	return errors.As(err, &undelivered)
}

func alertHasNoTopic(err error) bool { return errors.Is(err, alertline.ErrNoTopic) }
