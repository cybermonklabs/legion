package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// descriptors is the descriptor of every kind the outbox runs, in the order record.LaneKinds lists
// the kinds of each lane: what a row of the kind checks before it acts (its validator), what it
// does (its executor) and how a failure of its run is read (its retry rules). The registry
// (effects) refuses a list that leaves a kind out or names one twice, and
// TestEveryEffectKindHasOneDescriptor builds it from this list.
func (r *outbox) descriptors() []outboxkit.Entry {
	none := outboxkit.Retry{}
	// A Dispatch status write, message post, claim release or outage write ends on a refusal
	// Dispatch makes the same way every time (dispatchWriteRefused).
	dispatchWriteRetry := outboxkit.Retry{Permanent: dispatchWriteRefused}
	// The GitHub budgets a row spends as the implement App: an issue branch's create; a task
	// branch's create, merges, comparisons and pull request; the read, comment and close of a
	// task's pull request; and an older issue's merge read, which counts its attempts in its own
	// progress, so a deferral spends none. A kind with no budget is never deferred for a limit
	// another row met. The merge-queue read and the second read of a conflicting head stay out on
	// purpose: a deferral would spend one of the read's mergeStateLadderReads attempts with no
	// read made, so their failed reads wait for the longer of the runtime's wait and GitHub's
	// Retry-After, a rate limit of readBaseRules among them. A next change's branch move is
	// GraphQL (ghbranch.Reset): a limit fails its row, whose retry waits for Retry-After. A close
	// read's merge snapshots and ancestry comparisons use its own failed-read retry.
	githubRetry := outboxkit.Retry{Budgets: []githubrest.Budget{githubrest.BudgetCore, githubrest.BudgetSecondary}}
	issueBranchRetry := outboxkit.Retry{Permanent: issueBranchRefused, Budgets: githubRetry.Budgets}
	// The record lane's writes, the role holders' and project controller's publications, and the
	// outage write wait on a Dispatch router's 404 (Retry.RouteWait): it means the write route
	// has not deployed yet, so the daemon and Dispatch can deploy in either order.
	stepRecordRetry := outboxkit.Retry{Permanent: recordRefused, RouteWait: true}
	stateEventRetry := outboxkit.Retry{Permanent: stateEventRefused}
	return []outboxkit.Entry{
		// record.LaneLifecycle
		// Its checks that stay in its executor are atomic with an act there or follow one: a pause stop's decision and the retirements' look and task fences (the machine lock); a start's supervise.ErrStartLeft (judged under the machine lock); the drop of a start whose issue left the workflow, or whose tree began to linger, while it created its claim (retireUnstartedOfLeftIssue reads the issue after the create); the end of a start whose launch a stop cut short (supervise.ErrStartStopped, which only the launch answers); a reserved tree close with no machine (it still drives the cleanup); and, in a start's own path, checkLookHeld on a role a rule holds (it ends the look), the second checkerWakeEnded (after the wake marks the claim's waiting message) and the boot rule-resume of a failed claim (inside the start's decision on the claim's state).
		validated(r, r.validateSupervise, r.superviseEffect, none),
		// Its stale checks are atomic with its act: the runtime's pod lock, and store.IssueSuspension under the lifecycle serializer.
		effect(r, r.suspendIssue, none),
		validated(r, r.validateIssueWorkspaceCheck, withoutValidationRead(r.checkIssueWorkspace), none),
		// Its read of the release stays in its executor, inside the runtime's authorize callback: it is atomic with the release.
		validated(r, r.validateIssueRelease, r.releaseIssue, none),
		// No stale check here: the handler fences the fact in its own transaction (workflow's lingerExpired).
		effect(r, r.linger, none),
		validated(r, r.validateWorkspaceRemove, r.removeWorkspace, none),
		// No validator: the handlers fence its facts in their own transactions (workflow's gate.go and gate_basis.go), and seedGateBasis's read of the gate stays in the executor because it reads the gate after the fact seedGateDocument applies.
		effect(r, r.seedGate, none),
		// No stale check here: the handler fences the fact in its own transaction (workflow's pendingBasisRead).
		effect(r, r.seedPendingBasis, none),
		// No stale check here: the handler fences the fact in its own transaction (workflow's reparentRead).
		effect(r, r.seedReparent, none),
		validated(r, r.validateIssueBranch, r.issueBranch, issueBranchRetry),
		validated(r, r.validateTaskBranch, r.taskBranch, githubRetry),
		// Its generation is its one stale check: a pull request GitHub shows closed already is the close's own answer.
		validated(r, validateGeneration(r, "outbox close of task pull requests serves an earlier generation; finished without acting",
			func(p record.TaskPullRequestsClose) uint64 { return p.Generation }), r.closeTaskPullRequests, githubRetry),
		validated(r, r.validateTaskCopyRemove, r.removeTaskCopy, none),
		// No stale check here: the handler reads the check in the fact's own transaction (workflow's checkWakeDue).
		effect(r, r.checkWake, none),
		validated(r, r.validateCheckLook, r.checkLook, none),
		// No stale check here: the handler fences the fact in its own transaction (workflow's checkBound).
		effect(r, r.checkBound, none),
		validated(r, r.validateRetroBound, withoutValidationRead(r.retroBound), none),
		// No stale check here: the handler fences the fact in its own transaction (workflow's waitDue).
		effect(r, r.waitDue, none),
		// record.LaneBoard
		validated(r, r.validateStatus, r.status, dispatchWriteRetry),
		validated(r, r.validateMessage, func(ctx context.Context, row record.OutboxRow, p record.MessagePost, _ struct{}) error {
			return r.postMessage(ctx, row, p)
		}, dispatchWriteRetry),
		validated(r, r.validateNotice, r.noticeEffect, none),
		validated(r, r.validateControllerNotice, func(ctx context.Context, row record.OutboxRow, p record.ControllerNotice, _ struct{}) error {
			return r.controllerNotice(ctx, row, p)
		}, outboxkit.Retry{Permanent: alertHasNoTopic}),
		// A conflict notice's sent-launch end stays in its executor (deliverHeld): it follows the executor's waits, since a wake that acts returns a wait first.
		validated(r, r.validateRoleMessage, r.roleMessage, none),
		// No validator: a boot replaces the payload of the project's one row (record.Store.EnqueueGatedSteps), so it sends the newest list.
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.GatedStepsPublish) error {
			return r.publishGatedSteps(ctx, p)
		}, none),
		// No validator: it reads the controller's publication when it runs (store.ControllerPublication), so it is never stale.
		effect(r, func(ctx context.Context, row record.OutboxRow, _ record.ProjectControllerPublish) error {
			return r.publishProjectController(ctx, row.Issue)
		}, outboxkit.Retry{RouteWait: true}),
		// No validator: a gate change replaces the payload of the issue's one row (record.Store.EnqueueDesignGates), so it sends the newest set.
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.DesignGatesPublish) error {
			return r.publishDesignGates(ctx, p)
		}, outboxkit.Retry{Permanent: designGatesRefused}),
		// No validator: it reads the issue's role holders when it runs (record.Store.RoleHolders), so it is never stale.
		effect(r, func(ctx context.Context, _ record.OutboxRow, p record.RoleHoldersPublish) error {
			return r.publishRoleHolders(ctx, p)
		}, outboxkit.Retry{Permanent: roleHoldersRefused, RouteWait: true}),
		validated(r, r.validateCloseWait, r.closeWaitPublish, none),
		// No validator: a join after its item ended is answered ended, posting nothing, by Dispatch's outage route, and a repeat replays under its effect's key (packages/envoy/internal/dispatch/api/legion_outage.go, (*server).postLegionOutage); a daemon-side check would read what that route decides.
		effect(r, r.coreOutage, outboxkit.Retry{Permanent: dispatchWriteRefused, RouteWait: true}),
		// record.LaneRoleMessage
		validated(r, r.validatePhaseEnded, r.phaseEnded, none),
		validated(r, r.validateHookPrompt, r.hookPrompt, outboxkit.Retry{Permanent: hookPromptUndelivered}),
		validated(r, r.validateCapPrompt, r.capPrompt, none),
		// Its outcomes stay in its executor: supervise.Machine.PublishUpdateAsk reads them under the machine lock, atomic with the ask.
		validated(r, r.validateUpdateAsk, r.updateAsk, none),
		validated(r, r.validateMergeQueueRead, r.mergeQueueRead, none),
		// Its sent-launch end stays in its executor (deliverHeld): it follows the executor's waits, since a wake that acts returns a wait first.
		validated(r, r.validateMergeQueueRemoval, r.mergeQueueRemoval, none),
		validated(r, r.validateConflictConfirm, r.conflictConfirm, none),
		// Its sent-launch end stays in its executor (deliverHeld): it follows the executor's waits, since a wake that acts returns a wait first.
		validated(r, r.validateMergeForwardMessage, r.mergeForwardMessage, none),
		// No validator: the read is the act, and the workflow fences what it read when its fact
		// applies: a link its issue no longer takes records nothing (workflow's pullRequestLinkRead).
		effect(r, r.pullRequestLinkRead, none),
		validated(r, r.validatePullRequestBranchRead, r.pullRequestBranchRead, none),
		// No validator: no code of this build queues or delivers an agent message (agentMessageUnrun).
		effect(r, agentMessageUnrun, none),
		// record.LaneClaim
		validated(r, r.validateClaimRelease, r.releaseClaim, dispatchWriteRetry),
		// record.LaneDocuments
		// settleNews's re-checks stay in its executor: they run under the fact lock, atomic with the settle.
		validated(r, r.validateDesignChanges, r.designChanges, none),
		// The checks after completing a merge snapshot or committing a failed read stay in the executor: each reads what that fact left.
		validated(r, r.validateCloseRead, r.closeRead, none),
		validated(r, r.validateMergeRead, r.mergeRead, githubRetry),
		validated(r, r.validateForwardMergeRead, r.forwardMergeRead, none),
		effect(r, r.stackedCarryRead, none),
		// record.LaneRecord
		// No validator: a step record is history of a run that went on without it, owed whatever the
		// issue did since; only Dispatch's answer ends it (recordRefused).
		effect(r, r.stepRecord, stepRecordRetry),
		// No validator: a plan record is history of a run that went on without it, as a step record is.
		effect(r, r.publishPlanRecord, stepRecordRetry),
		// No validator: Dispatch orders the attestation against the one it holds. A row queued
		// without a step record must finish refused so the executor's failure is logged.
		effect(r, r.publishAttestationRecord, outboxkit.Retry{
			Permanent: func(err error) bool { return errors.Is(err, errAttestationNoStep) || recordRefused(err) },
			RouteWait: true,
		}),
		// record.LaneState
		// No validator, for each of the three state kinds: a state event is owed in its sequence
		// whatever moved since, and once the listener takes its message stateEvents finishes it with
		// the rows published beside it in one transaction fenced on its lease (FinishStateRows).
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateChange) error {
			return r.stateEvents(ctx, row, p)
		}, stateEventRetry),
		// No validator: as the state change above.
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateAdmission) error {
			return r.stateEvents(ctx, row, p)
		}, stateEventRetry),
		// No validator: as the state change above.
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.StateBoot) error {
			return r.stateEvents(ctx, row, p)
		}, stateEventRetry),
		// record.LaneCorePoint
		// No validator: its stale checks must run under the runner's lock in the point's own apply (packages/daemon/internal/corerun/apply.go, Runner.DeliverPoint; corerun/workflowcore/composed.go, composedCore.PointEvent; TestAPointOfAnEndedObligationIsNotDelivered holds its table check).
		effect(r, func(ctx context.Context, row record.OutboxRow, p record.CorePoint) error {
			return r.corePoint(ctx, row.Issue, p)
		}, none),
		// record.LaneGatewayClass
		// The runtime checks the Sandbox UID and fence in the write itself; the executor settles the row and its follow-up together.
		effect(r, r.gatewayClass, none),
	}
}

// effects is the registry of the outbox's descriptors, built on its first use, because tests build
// the outbox as a literal. A list the registry refuses is a defect of this build, which
// TestEveryEffectKindHasOneDescriptor fails, so it panics rather than run rows of a kind with no
// descriptor.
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

// outboxKinds is every kind the outbox runs: the kinds of every lane (record.OutboxLanes).
func outboxKinds() []record.OutboxKind {
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		kinds = append(kinds, record.LaneKinds(lane)...)
	}
	return kinds
}

// effect is the descriptor of a kind that checks nothing before its executor runs.
func effect[P record.OutboxPayload](r *outbox, execute func(context.Context, record.OutboxRow, P) error, retry outboxkit.Retry) outboxkit.Entry {
	return validated(r, nil, withoutValidationRead(execute), retry)
}

// withoutValidationRead adapts an executor whose validator passes it no data.
func withoutValidationRead[P record.OutboxPayload](execute func(context.Context, record.OutboxRow, P) error) func(context.Context, record.OutboxRow, P, struct{}) error {
	return func(ctx context.Context, row record.OutboxRow, payload P, _ struct{}) error {
		return execute(ctx, row, payload)
	}
}

// validated is the descriptor of a kind whose validator decides, before its executor runs, whether
// a row is still owed. Every kind that publishes a message to one role also ends on the listener's
// refusal of the message itself (messageRefused), read before the kind's own rule.
func validated[P record.OutboxPayload, R any](r *outbox, validate func(context.Context, record.OutboxRow, P) (R, outboxkit.Verdict, error),
	execute func(context.Context, record.OutboxRow, P, R) error, retry outboxkit.Retry) outboxkit.Entry {
	var zero P
	if kind, own := zero.OutboxKind(), retry.Permanent; kind.WaitsForRole() {
		retry.Permanent = func(err error) bool { return messageRefused(kind, err) || own != nil && own(err) }
	}
	return outboxkit.Describe(outboxkit.Descriptor[P, R]{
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

// dispatchWriteRefused is a Dispatch status write's, message post's, claim release's or outage
// write's failure no retry repairs, which Dispatch answers the same way every time
// (dispatch.PermanentRefusal): a refused status would hold every later status of its issue behind
// it, and a refused post, a block over Dispatch's own bound among them, or a refused outage write,
// its effect's key sent with another body (KEY_REUSED) among them, would retry on its backoff for
// ever and tell nobody. The outage route's 503 OUTAGE_NOT_READY, an end before its join or a join
// while another item is open, is a 5xx, which this rule retries. A claim release is the shared
// Dispatch rule whole: its executor answers both of Dispatch's 409s as waits of its own before this
// is read (claimHeldWait, claimContendedWait), and each wraps no *dispatch.Error on purpose,
// because a refusal the kind names ends the row even where a wait wraps it
// (outboxkit.Registry.Permanent), so a wait that let the refusal through would be finished rather
// than retried. A 404, and every other coded 4xx, stay permanent and end the row.
func dispatchWriteRefused(err error) bool {
	_, permanent := dispatch.PermanentRefusal(err)
	return permanent
}

// issueBranchRefused is GitHub's, or the deployment's, refusal of an issue branch's create or move
// that the same write meets again (ghbranch.PermanentRefusal): retried, the row would fail for ever
// and tell nobody while every start of its issue's roles waits behind it.
func issueBranchRefused(err error) bool {
	_, permanent := ghbranch.PermanentRefusal(err)
	return permanent
}

// designGatesRefused is the design-gates route's own 404 ISSUE_NOT_FOUND alone: an issue Dispatch
// does not know is one it will not know on the retry either, and nothing an operator does here
// would land that set. dispatch.PermanentRefusal is deliberately not used, because it calls every
// coded 4xx permanent, which would end every publication against a Dispatch older than the route:
// that server's router answers the unknown path 404 under the code NOT_FOUND, a coded refusal
// that is not this one. It, a 5xx and a transport failure all end on their own, and the set is
// sent again when they do.
func designGatesRefused(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
}

// roleHoldersRefused is the design-gates rule (designGatesRefused), and a 400 that carries
// Dispatch's code besides: the route refuses a set it will never store (INVALID_ROLE_HOLDER), and
// the set is read from the same claims on the retry, so a retry would send it for as long as the
// issue lives. A 400 with no code is from whatever stands in front of Dispatch, and it is retried
// as an outage.
func roleHoldersRefused(err error) bool {
	if designGatesRefused(err) {
		return true
	}
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Code != "" && refusal.Status == http.StatusBadRequest
}

// stateEventRefused is the listener answering a state event the same way however often it is
// sent, which the Envoy boundary's state-publish rule classes permanent
// (fault.EnvoyStatePublishFailure): its own NATS grant denies the subject, which ends a notice too,
// or it refuses the message itself, a field, the topic or a size NATS does not take. The state lane
// publishes in sequence order (record.LaneState), so such a row would hold every later state event
// of the project behind it for ever. Every other failure — the listener, NATS or the stream down or
// full, a bearer the listener does not take — ends with an outage or an operator's repair, and the
// row retries on its backoff, keeping its sequence.
func stateEventRefused(err error) bool {
	return fault.EnvoyStatePublishFailure(err).Class == fault.Permanent
}

// hookPromptUndelivered is a hook prompt whose role will not hold its topic in time
// (keptRoleMessageEnded): a retry meets the same answer, and the finish posts the message on the
// issue that says so.
func hookPromptUndelivered(err error) bool {
	var undelivered *keptRoleMessageUndelivered
	return errors.As(err, &undelivered)
}

// alertHasNoTopic is a controller notice of an alert whose route has no topic
// (alertline.ErrNoTopic): a retry meets the same route, which only a daemon started again with a
// topic changes, and the row on its issue's board lane would hold every later status write and
// notice of the issue, the controller's wakes among them, behind it for ever.
func alertHasNoTopic(err error) bool { return errors.Is(err, alertline.ErrNoTopic) }

// stepRecord publishes a step record. One carrying a rating is the rating a retro gave the plan,
// which Dispatch takes on the record's rating route alone (publishStepRating). One naming a commit
// sends its commits after that write, on the record's commits route alone (publishStepCommits),
// and one naming the experiment and the variant of its issue sends them after those, on the
// record's experiment route alone (publishStepExperiment), so a Dispatch older than either route
// takes the record, and the row waits at the write of the route it lacks, with what comes after
// it. A refusal of the commits for good costs the record neither its experiment nor its variant:
// the pair is sent all the same, and the refusal goes back after it (stepCommitsRefused), so the
// row ends with the line that says Dispatch holds the record without its commits. Any other
// failure of the commits goes back as it is, and the row retries on its backoff with the pair
// still to send.
func (r *outbox) stepRecord(ctx context.Context, row record.OutboxRow, value record.StepRecord) error {
	publish := r.publishStepRecord
	if value.PlanRating != nil {
		publish = r.publishStepRating
	}
	if err := publish(ctx, row, value); err != nil {
		return err
	}
	var refused error
	if commits, named := stepCommitsOf(value); named {
		if err := r.publishStepCommits(ctx, row, value, commits); err != nil {
			if !recordRefused(err) {
				return err
			}
			refused = err
		}
	}
	if value.StepExperiment != nil {
		if err := r.publishStepExperiment(ctx, row, value); err != nil {
			if refused != nil {
				return fmt.Errorf("%w; Dispatch refused the record's commits for good before it: %v", err, refused)
			}
			return err
		}
	}
	if refused != nil {
		return &stepCommitsRefused{err: refused}
	}
	return nil
}

// waitDue applies the fact of a worker's declared wait whose time came (intake.WaitDue).
func (r *outbox) waitDue(ctx context.Context, row record.OutboxRow, value record.WaitDue) error {
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", "wait-due:"+value.ID, intake.WaitDue{Issue: row.Issue, ID: value.ID}, r.handlers...)
	return err
}

// agentMessageUnrun is the executor of an agent_message row (record.AgentMessage): no code of this
// build queues one or delivers one, so a row of the kind fails at every attempt and stays queued.
func agentMessageUnrun(_ context.Context, row record.OutboxRow, payload record.AgentMessage) error {
	return fmt.Errorf("outbox row %d: no executor for %T", row.ID, payload)
}

// superviseEffect is a supervise row's executor. Whatever the row made of itself — a task
// delivered, an earlier generation, a phase left, a lingering tree — the decisions it named are
// settled after it (settleKept), reading from the claim what became of the task: the run itself
// is over, and what it did is on the claim. A row its validator drops settles them there.
func (r *outbox) superviseEffect(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) error {
	if payload.Recovery != nil {
		if err := r.recovery(ctx, row, payload); err != nil {
			return err
		}
		return errRecoverySettled
	}
	if err := r.supervise(ctx, row, payload, read); err != nil {
		return err
	}
	return r.settleKept(ctx, row, payload, false)
}
