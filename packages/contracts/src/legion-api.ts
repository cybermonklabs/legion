import { z } from "zod";
import { DISPATCH_HANDOFF_BODY_MAX, isJsonObjectText, PROJECT_KEY_PATTERN } from "./dispatch-tools";
import {
  PlanTaskArchiveSchema,
  PlanTaskCancellationSchema,
  PlanTaskTransferSchema,
} from "./dispatch-verified-close";
import { goBlankPattern } from "./go-blank";
import { lazySchema } from "./lazy-schema";
import { legionStepRole as stepRole } from "./legion-claim-recovery";
import {
  DESIGN_GATE_STEPS,
  DISPATCH_KEY_PATTERN,
  GATED_STEPS,
  LEGION_PLAN_RATING_LEAST,
  LEGION_PLAN_RATING_MOST,
  LEGION_PLAN_REASON_MAX,
} from "./legion-roles";

export {
  LegionCancelTurnResponse,
  LegionClaimRequest,
  LegionCompactResponse,
  LegionFreshSessionResponse,
  LegionIssueRetryResponse,
  LegionPodDeleteResponse,
} from "./legion-claim-recovery";

const nonEmptyString = z.string().min(1);
const issueKey = z.string().regex(DISPATCH_KEY_PATTERN);
const timestamp = z.iso.datetime({ offset: true });

const dispatchPriority = /* @__PURE__ */ lazySchema("dispatchPriority", () =>
  z.number().int().min(0).max(3).nullable().optional()
);
const optionalNonEmptyString = nonEmptyString.optional();
const optionalTimestamp = /* @__PURE__ */ lazySchema("optionalTimestamp", () =>
  timestamp.optional()
);
const optionalString = z.string().optional();
const optionalBoolean = z.boolean().optional();
const positiveInt = z.number().int().positive();
const optionalPositiveInt = /* @__PURE__ */ lazySchema("optionalPositiveInt", () =>
  positiveInt.optional()
);
const nonnegativeInt = z.number().int().nonnegative();
const optionalNonnegativeInt = /* @__PURE__ */ lazySchema("optionalNonnegativeInt", () =>
  nonnegativeInt.optional()
);

export const LegionInstant = /* @__PURE__ */ lazySchema("LegionInstant", () =>
  timestamp.regex(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/, {
    error: "an RFC 3339 time with seconds, as 2026-11-02T09:00:00Z is",
  })
);

export const LEGION_WORKFLOW_PHASES = [
  "admitted",
  "awaiting_person",
  "awaiting_children",
  "planning",
  "implementing",
  "testing",
  "reviewing",
  "step",
  "accepting",
  "retro",
  "merging",
  "verifying",
  "integrating",
  "done",
  "held",
] as const;

export const LEGION_PHASE_BACKWARD_TARGETS = [
  "admitted",
  "planning",
  "implementing",
  "testing",
  "reviewing",
  "step",
  "accepting",
  "retro",
  "merging",
  "done",
  "held",
] as const;

export const LEGION_PHASES = [...LEGION_WORKFLOW_PHASES, "unrecorded"] as const;

export type LegionPhase = (typeof LEGION_PHASES)[number];

export const LEGION_CLAIM_STATES = [
  "queued",
  "starting",
  "running",
  "failed to start",
  "exhausted",
  "launch_uncertain",
  "launching",
  "shim_connected",
  "registered",
  "ready",
  "working",
  "idle",
  "suspended",
  "failed",
  "retired",
] as const;

export type LegionClaimState = (typeof LEGION_CLAIM_STATES)[number];

const legionLauncherConnection = /* @__PURE__ */ lazySchema("legionLauncherConnection", () =>
  z.object({
    launcherId: nonEmptyString,
    connectionId: nonEmptyString,
    preparedAt: optionalTimestamp,
  })
);

const legionLocator = /* @__PURE__ */ lazySchema("legionLocator", () =>
  z.discriminatedUnion("runtime", [
    z.object({
      runtime: z.literal("tmux"),
      claim: optionalNonEmptyString,
      incarnation: optionalNonEmptyString,
      outsideTask: optionalBoolean,
      preparedOn: legionLauncherConnection.optional(),
      tmux: z
        .object({
          window: optionalNonEmptyString,
          pane: optionalNonEmptyString,
          generation: optionalPositiveInt,
        })
        .optional(),
    }),
    z.object({
      runtime: z.literal("sandbox"),
      claim: optionalNonEmptyString,
      incarnation: optionalNonEmptyString,
      outsideTask: optionalBoolean,
      preparedOn: legionLauncherConnection.optional(),
      sandbox: z
        .object({
          namespace: optionalNonEmptyString,
          name: optionalNonEmptyString,
          podUid: optionalNonEmptyString,
          container: optionalNonEmptyString,
          generation: optionalPositiveInt,
          taskRepository: optionalNonEmptyString,
        })
        .optional(),
    }),
    z.object({
      runtime: z.literal("actors"),
      claim: optionalNonEmptyString,
      incarnation: optionalNonEmptyString,
      outsideTask: optionalBoolean,
      actor: z
        .object({
          atespace: optionalNonEmptyString,
          name: optionalNonEmptyString,
          uid: optionalNonEmptyString,
          role: optionalNonEmptyString,
          roleGeneration: optionalPositiveInt,
        })
        .optional(),
    }),
  ])
);

const legionCapabilityReportView = /* @__PURE__ */ lazySchema("legionCapabilityReportView", () =>
  z.object({
    measuredAt: optionalTimestamp,
    incarnation: optionalString,
    ok: z.array(nonEmptyString).optional(),
    open: z
      .array(z.object({ name: optionalNonEmptyString, detail: optionalNonEmptyString }))
      .optional(),
  })
);

const legionStepView = /* @__PURE__ */ lazySchema("legionStepView", () =>
  z.object({
    at: optionalTimestamp,
    turnStartedAt: optionalTimestamp,
    tool: optionalNonEmptyString,
    callId: optionalNonEmptyString,
    argsBytes: optionalPositiveInt,
    argsHash: optionalNonEmptyString,
    startedAt: optionalTimestamp,
    endedAt: optionalTimestamp,
  })
);

const legionPacedWake = /* @__PURE__ */ lazySchema("legionPacedWake", () => ({
  kind: nonEmptyString.optional(),
  dueAt: timestamp.optional(),
}));

export const LEGION_FAILURE_CAUSES = [
  "launch_refused",
  "died",
  "never_registered",
  "stale_plugin",
  "prompt_retires_exhausted",
  "provider_error",
  "cyber_policy",
  "assigned_head_moved",
  "unrecorded",
] as const;

const legionFailureCause = /* @__PURE__ */ lazySchema("legionFailureCause", () =>
  z.enum(LEGION_FAILURE_CAUSES)
);

const legionClaimFailureView = /* @__PURE__ */ lazySchema("legionClaimFailureView", () =>
  z.object({
    cause: legionFailureCause.optional(),
    detail: optionalString,
    at: optionalTimestamp,
    attempts: z
      .object({
        launchFailures: optionalNonnegativeInt,
        deaths: optionalNonnegativeInt,
        promptFailures: optionalNonnegativeInt,
        promptRetires: optionalNonnegativeInt,
      })
      .optional(),
  })
);

const legionPendingTaskView = /* @__PURE__ */ lazySchema("legionPendingTaskView", () =>
  z.object({
    phase: z.enum(LEGION_WORKFLOW_PHASES).optional(),
    queuedAt: optionalTimestamp,
    sendFailures: optionalPositiveInt,
    lastSendError: optionalNonEmptyString,
  })
);

const legionWaitView = z.object({
  id: nonEmptyString,
  issue: issueKey.optional(),
  generation: z.number().int().nonnegative().optional(),
  task: nonEmptyString.optional(),
  kind: z.string().optional(),
  position: z.number().int().nonnegative().optional(),
  attempt: z.number().int().nonnegative().optional(),
  claim: nonEmptyString.optional(),
  waitingOn: nonEmptyString.optional(),
  wakeAt: timestamp.optional(),
  declaredAt: timestamp.optional(),
  takenEntry: z.number().int().nonnegative().optional(),
  takenDelivery: nonEmptyString.optional(),
  taskAttempt: nonEmptyString.optional(),
  taskLaunch: z.number().int().positive().optional(),
});

const legionClaimView = /* @__PURE__ */ lazySchema("legionClaimView", () =>
  z.object({
    session: optionalString,
    state: z.enum(LEGION_CLAIM_STATES),
    inTurn: optionalBoolean,
    locator: legionLocator.optional(),
    capabilities: legionCapabilityReportView.optional(),
    servingGeneration: optionalPositiveInt,
    pluginContract: optionalNonnegativeInt,
    updateRound: optionalNonEmptyString,
    updateHead: optionalNonEmptyString,
    updateReasons: optionalNonEmptyString,
    updateState: z.enum(["none", "open", "asked", "answered"]).optional(),
    providerErrorRun: optionalPositiveInt,
    pendingTask: legionPendingTaskView.optional(),
    lastTurnStart: optionalTimestamp,
    lastTurnEnd: optionalTimestamp,
    lastDeathCause: optionalNonEmptyString,
    lastDeathAt: optionalTimestamp,
    lastStartFailure: optionalNonEmptyString,
    lastStartFailureAt: optionalTimestamp,
    lastReady: optionalTimestamp,
    step: legionStepView.optional(),
    wake: z.object(legionPacedWake).optional(),
    failure: legionClaimFailureView.optional(),
    pendingCause: legionFailureCause.optional(),
    leakCheckCause: optionalNonEmptyString,
    launchProfile: optionalNonEmptyString,
    registrationDeadline: optionalTimestamp,
    launchFailures: optionalNonnegativeInt,
    launchFailureLimit: optionalPositiveInt,
  })
);

// An architect never spends a retry budget, so the daemon serves no architect `exhausted`.
const legionArchitectClaimView = /* @__PURE__ */ lazySchema("legionArchitectClaimView", () =>
  legionClaimView.extend({
    state: z.enum(LEGION_CLAIM_STATES).exclude(["exhausted"]),
  })
);

const legionHandoffRecordView = /* @__PURE__ */ lazySchema("legionHandoffRecordView", () =>
  z.object({
    id: optionalNonEmptyString,
    version: optionalPositiveInt,
  })
);

const legionPhaseView = /* @__PURE__ */ lazySchema("legionPhaseView", () =>
  z.object({
    claim: legionClaimView.optional(),
    handoffCommit: optionalNonEmptyString,
    handoffRecord: legionHandoffRecordView.optional(),
    pass: optionalNonnegativeInt,
    rounds: optionalNonnegativeInt,
    backwardMoves: z.record(z.string(), positiveInt).optional(),
  })
);

const legionMergeState = /* @__PURE__ */ lazySchema("legionMergeState", () =>
  z.enum(["clean", "unstable", "has_hooks", "blocked", "dirty", "behind", "draft", "unknown"])
);

const legionPullRequestView = /* @__PURE__ */ lazySchema("legionPullRequestView", () =>
  z.object({
    repo: optionalNonEmptyString,
    number: optionalPositiveInt,
    head: optionalNonEmptyString,
    state: z.enum(["open", "merged", "closed"]).optional(),
    mergeState: legionMergeState.optional(),
    reviewDecision: optionalNonEmptyString,
  })
);

const legionSetPullRequestView = /* @__PURE__ */ lazySchema("legionSetPullRequestView", () =>
  legionPullRequestView.extend({
    task: optionalNonEmptyString,
    linked: optionalBoolean,
  })
);

const legionMergeWaitView = /* @__PURE__ */ lazySchema("legionMergeWaitView", () =>
  z.object({
    waitsOn: optionalNonEmptyString,
    mergeState: legionMergeState.optional(),
    stateReadAt: optionalTimestamp,
    headUpdatedAt: optionalTimestamp,
    checkRuns: optionalNonnegativeInt,
    toldHead: optionalNonEmptyString,
    toldState: legionMergeState.optional(),
  })
);

/**
 * The task fields a root architect's goal context reads (LegionGoalStateResponse). legionTaskView
 * takes these same definitions, so the goal read and the state read take each field alike. They
 * stay plain, not lazy: a root architect's first turn reads them, and a start uses no lazy schema.
 */
const legionGoalTaskFields = {
  id: nonEmptyString.optional(),
  state: nonEmptyString.optional(),
  workerInTurn: z.boolean().optional(),
  lastMovedAt: timestamp.optional(),
};

const legionTaskView = /* @__PURE__ */ lazySchema("legionTaskView", () =>
  z.object({
    id: legionGoalTaskFields.id,
    state: legionGoalTaskFields.state,
    needs: z.array(nonEmptyString).optional(),
    kind: nonEmptyString.optional(),
    phase: nonEmptyString.optional(),
    branch: nonEmptyString.optional(),
    position: z.number().int().positive().optional(),
    role: nonEmptyString.optional(),
    agent: nonEmptyString.optional(),
    claim: nonEmptyString.optional(),
    workerState: nonEmptyString.optional(),
    workerInTurn: legionGoalTaskFields.workerInTurn,
    lastMovedAt: legionGoalTaskFields.lastMovedAt,
    phaseEntry: z.number().int().nonnegative().optional(),
    givenEntry: z.number().int().nonnegative().optional(),
    phaseEntryRole: nonEmptyString.optional(),
    holdReason: nonEmptyString.optional(),
    stoppedReason: nonEmptyString.optional(),
    wait: nonEmptyString.optional(),
    waitsFor: z
      .object({
        agent: nonEmptyString.optional(),
        task: nonEmptyString.optional(),
        position: z.number().int().positive().optional(),
      })
      .optional(),
    pullRequest: legionPullRequestView
      .extend({ state: nonEmptyString.optional(), mergeState: nonEmptyString.optional() })
      .optional(),
    mergeWait: legionMergeWaitView
      .extend({ mergeState: nonEmptyString.optional(), toldState: nonEmptyString.optional() })
      .optional(),
    counts: z
      .object({
        pass: z.number().int().nonnegative().optional(),
        rounds: z.number().int().nonnegative().optional(),
      })
      .optional(),
  })
);

const legionGateView = /* @__PURE__ */ lazySchema("legionGateView", () =>
  z.object({
    artifactId: optionalNonEmptyString,
    currentVersion: optionalPositiveInt,
    approvedVersion: positiveInt.nullable().optional(),
  })
);

const legionDesignStep = /* @__PURE__ */ lazySchema("legionDesignStep", () =>
  z.enum(DESIGN_GATE_STEPS)
);

const legionGatedStepBasis = /* @__PURE__ */ lazySchema("legionGatedStepBasis", () =>
  z.object({
    issue: issueKey,
    artifactId: optionalNonEmptyString,
    version: positiveInt,
    approver: optionalNonEmptyString,
    approvedAt: optionalTimestamp,
    askId: optionalNonEmptyString,
  })
);

const legionGatedStepView = /* @__PURE__ */ lazySchema("legionGatedStepView", () =>
  z.object({
    // kept for one release: contract-read-side
    step: z.enum(GATED_STEPS).optional(),
    artifactId: optionalNonEmptyString,
    currentVersion: optionalPositiveInt,
    approvedVersion: positiveInt.nullable().optional(),
    status: z
      .enum([
        "unregistered",
        "waiting",
        "approved",
        "changes_requested",
        "open_on_basis",
        "pending_on_basis",
      ])
      .optional(),
    changesReason: optionalNonEmptyString,
    basis: legionGatedStepBasis.optional(),
  })
);

const legionSlotView = /* @__PURE__ */ lazySchema("legionSlotView", () =>
  z.object({
    index: optionalNonnegativeInt,
    admittedAt: optionalTimestamp,
    state: optionalNonEmptyString,
    since: optionalTimestamp,
  })
);

const legionWaitingLineView = /* @__PURE__ */ lazySchema("legionWaitingLineView", () =>
  z.object({
    place: optionalPositiveInt,
    length: optionalPositiveInt,
    part: z.enum(["returned", "starting"]).optional(),
    kind: z
      .enum(["returning", "answered", "queued_root", "first_phase", "waiting_on_issue"])
      .optional(),
    partPlace: optionalPositiveInt,
    partLength: optionalPositiveInt,
    holdsSlot: optionalBoolean,
    since: optionalTimestamp,
    rootRank: optionalNonEmptyString,
    ownRank: optionalNonEmptyString,
    rootKey: issueKey.optional(),
    priority: dispatchPriority,
    reason: optionalNonEmptyString,
    waitingOn: z.string().optional(),
  })
);

const legionWhyView = /* @__PURE__ */ lazySchema("legionWhyView", () =>
  z.object({
    state: z.enum(["claim_stopped", "waiting", "blocked", "unlisted"]).optional(),
    reason: optionalNonEmptyString,
  })
);

const legionCheckWakeView = /* @__PURE__ */ lazySchema("legionCheckWakeView", () =>
  z.object({
    kind: optionalNonEmptyString,
    detail: optionalString,
    at: optionalTimestamp,
  })
);

const legionCheckView = /* @__PURE__ */ lazySchema("legionCheckView", () =>
  z.object({
    repo: optionalNonEmptyString,
    pullRequest: optionalPositiveInt,
    mergeCommit: optionalString,
    openedAt: optionalTimestamp,
    role: optionalNonEmptyString,
    looks: optionalNonnegativeInt,
    lookOpen: optionalBoolean,
    lastWake: legionCheckWakeView.optional(),
    nextWakeAt: optionalTimestamp,
    last: optionalBoolean,
  })
);

export const LEGION_WAIT_ANSWERS = [
  "ask",
  "retracted",
  "closed",
  "reply",
  "declined",
  "turn",
  "approved",
  "changes_requested",
  "version",
] as const;

const legionWaitTimes = /* @__PURE__ */ lazySchema("legionWaitTimes", () => ({
  since: optionalTimestamp,
  answeredAt: optionalTimestamp,
  answeredBy: z.enum(LEGION_WAIT_ANSWERS).optional(),
}));

const legionWaitingOn = /* @__PURE__ */ lazySchema("legionWaitingOn", () =>
  z
    .discriminatedUnion("kind", [
      z.object({ kind: z.literal("ask"), ask: optionalNonEmptyString, ...legionWaitTimes }),
      z.object({
        kind: z.literal("gate"),
        gateVersion: optionalPositiveInt,
        artifactId: optionalNonEmptyString,
        ...legionWaitTimes,
      }),
    ])
    .refine((wait) => (wait.answeredAt === undefined) === (wait.answeredBy === undefined), {
      message: "answeredAt and answeredBy appear together",
    })
);

const legionPendingStatusWrite = /* @__PURE__ */ lazySchema("legionPendingStatusWrite", () =>
  z.object({
    issue: nonEmptyString.optional(),
    payload: z.record(z.string(), z.unknown()).optional(),
    attempts: z.number().int().nonnegative().optional(),
    nextAt: timestamp.optional(),
    lastError: z.string().optional(),
  })
);

const legionHeldOutboxRow = /* @__PURE__ */ lazySchema("legionHeldOutboxRow", () =>
  z.object({
    id: z.number().int().positive().optional(),
    kind: nonEmptyString.optional(),
    issue: nonEmptyString.optional(),
    waitedSeconds: z.number().int().nonnegative().optional(),
    waitsOn: z.number().int().positive().optional(),
  })
);

const legionWakeWaiting = /* @__PURE__ */ lazySchema("legionWakeWaiting", () =>
  z.object({
    claim: nonEmptyString.optional(),
    issue: issueKey.optional(),
    role: stepRole.optional(),
    ...legionPacedWake,
    dueAt: timestamp,
  })
);

const legionAssignment = /* @__PURE__ */ lazySchema("legionAssignment", () =>
  z.object({
    experiment: optionalNonEmptyString,
    variant: optionalString,
    mode: optionalString,
    drawnAt: optionalTimestamp,
    plan: optionalNonEmptyString,
    ownerPlanSelected: z.boolean().optional(),
  })
);

const legionPodHold = /* @__PURE__ */ lazySchema("legionPodHold", () =>
  z.object({
    reason: optionalNonEmptyString,
    firstAt: optionalTimestamp,
    at: optionalTimestamp,
    detail: optionalNonEmptyString,
  })
);

const legionCloseWaitIssue = /* @__PURE__ */ lazySchema("legionCloseWaitIssue", () =>
  z.object({
    key: issueKey.optional(),
    status: z.string().optional(),
    since: timestamp.optional(),
  })
);

const legionCloseWaitPullRequest = /* @__PURE__ */ lazySchema("legionCloseWaitPullRequest", () =>
  z.object({
    repo: optionalString,
    number: optionalPositiveInt,
    hold: optionalString,
    since: optionalTimestamp,
  })
);

const legionCloseWaitHead = /* @__PURE__ */ lazySchema("legionCloseWaitHead", () =>
  z.object({
    task: z.string().optional(),
    head: z.string().optional(),
    since: timestamp.optional(),
  })
);

const legionCloseWaitProduction = /* @__PURE__ */ lazySchema("legionCloseWaitProduction", () =>
  z.object({
    state: optionalString,
    generation: optionalNonnegativeInt,
    merge: optionalString,
    outcome: optionalString,
    nextLookAt: optionalTimestamp,
    since: optionalTimestamp,
  })
);

const legionCloseWait = /* @__PURE__ */ lazySchema("legionCloseWait", () =>
  z.object({
    since: optionalTimestamp,
    beneath: z.array(legionCloseWaitIssue).optional(),
    openChildren: z.array(legionCloseWaitIssue).optional(),
    pullRequests: z.array(legionCloseWaitPullRequest).optional(),
    inFlight: z.array(legionCloseWaitHead).optional(),
    checks: z
      .array(
        z.object({
          id: optionalString,
          when: optionalString,
          answer: optionalString,
          reason: optionalString,
          since: optionalTimestamp,
        })
      )
      .optional(),
    production: legionCloseWaitProduction.optional(),
    productionChecks: z
      .array(legionCloseWaitProduction.extend({ openedAt: optionalTimestamp }))
      .optional(),
    defects: z
      .array(
        z.object({
          id: optionalString,
          kind: optionalString,
          role: optionalString,
          text: optionalString,
          head: optionalString,
          check: optionalString,
          since: optionalTimestamp,
        })
      )
      .optional(),
    nextChanges: optionalNonnegativeInt,
    unapproved: z
      .object({ checks: z.array(z.string()).optional(), since: optionalTimestamp })
      .optional(),
    unread: z.object({ cause: optionalString, since: optionalTimestamp }).optional(),
  })
);

const legionBranchRefused = /* @__PURE__ */ lazySchema("legionBranchRefused", () =>
  z.object({
    row: optionalNonnegativeInt,
    write: optionalString,
    kind: optionalString,
    reason: optionalString,
    at: optionalTimestamp,
  })
);

const legionClaimLeft = /* @__PURE__ */ lazySchema("legionClaimLeft", () =>
  z.object({
    holder: optionalNonEmptyString,
    reason: z
      .enum([
        "unread",
        "person",
        "daemon",
        "controller",
        "other-tree",
        "unattributed",
        "operator-tree",
        "issue-runs",
        "works-now",
        "held-an-hour",
        "refused",
      ])
      .optional(),
    at: optionalTimestamp,
  })
);

export const LEGION_REVIEW_EVENTS = ["approve", "request_changes", "comment"] as const;

const legionSubmittedReview = /* @__PURE__ */ lazySchema("legionSubmittedReview", () =>
  z.object({
    repo: nonEmptyString.optional(),
    number: z.number().int().positive().optional(),
    reviewId: z.number().int().positive().optional(),
    event: nonEmptyString.optional(),
    head: nonEmptyString.optional(),
    claim: nonEmptyString.optional(),
    session: z.string().optional(),
    entry: z.number().int().nonnegative().optional(),
    submittedAt: timestamp.optional(),
  })
);

/**
 * The issue fields a root architect's goal context reads (LegionGoalStateResponse). legionIssue
 * takes these same definitions, and they stay plain for the reason legionGoalTaskFields does.
 */
const legionGoalIssueFields = {
  tree: issueKey.optional(),
  goal: z.object({ openedAt: timestamp.optional(), nextCheckAt: timestamp.optional() }).optional(),
  plan: z
    .object({
      document: nonEmptyString.optional(),
      version: z.number().int().nonnegative().optional(),
      source: nonEmptyString.optional(),
    })
    .optional(),
  noPlanSelected: z.boolean().optional(),
};

const legionIssue = /* @__PURE__ */ lazySchema("legionIssue", () =>
  z.object({
    key: optionalNonEmptyString,
    generation: optionalNonnegativeInt,
    phase: z.enum(LEGION_PHASES),
    completionPhase: z
      .enum([
        "admitted",
        "awaiting_person",
        "awaiting_children",
        "planning",
        "implementing",
        "testing",
        "reviewing",
        "step",
        "accepting",
        "retro",
        "merging",
        "verifying",
        "done",
        "held",
      ])
      .optional(),
    completionRetroReport: optionalBoolean,
    stepRole: stepRole.optional(),
    status: optionalNonEmptyString,
    tree: legionGoalIssueFields.tree,
    rank: optionalNonEmptyString,
    rootRank: optionalNonEmptyString,
    treeRuns: optionalBoolean,
    repo: optionalNonEmptyString,
    defaultBranch: optionalNonEmptyString,
    repoBefore: optionalNonEmptyString,
    repoCorrectedAt: optionalTimestamp,
    repoChangePending: optionalNonEmptyString,
    repoChangeReason: optionalNonEmptyString,
    holdReason: z.enum(["escalated", "task-stopped", "children", "plan-sinks"]).optional(),
    heldFrom: z.enum(LEGION_WORKFLOW_PHASES).optional(),
    lingerUntil: optionalTimestamp,
    ancestry: z.array(issueKey).optional(),
    waits: z.array(legionWaitView).optional(),
    submittedReviews: z.array(legionSubmittedReview).optional(),
    architect: legionArchitectClaimView.optional(),
    priority: dispatchPriority,
    resolvedPriority: dispatchPriority,
    priorityFrom: issueKey.optional(),
    workers: z.partialRecord(z.string(), legionPhaseView).optional(),
    claims: z
      .partialRecord(
        z.string(),
        z.object({ role: stepRole.optional(), claim: legionClaimView.optional() })
      )
      .optional(),
    pullRequest: legionPullRequestView.optional(),
    pullRequests: z.array(legionSetPullRequestView).optional(),
    designGate: legionGateView.optional(),
    gatedSteps: z.array(legionGatedStepView).optional(),
    slot: legionSlotView.optional(),
    waitingLine: legionWaitingLineView.optional(),
    why: legionWhyView.optional(),
    waitingOn: legionWaitingOn.optional(),
    check: legionCheckView.optional(),
    productionChecks: z.array(legionCheckView).optional(),
    mergeWait: legionMergeWaitView.optional(),
    memoryGroup: z.enum(["memory", "none"]).optional(),
    memoryDrawMode: z.enum(["off", "on", "random"]).optional(),
    memoryDrawnAt: optionalTimestamp,
    phaseEntry: optionalNonnegativeInt,
    givenEntry: optionalNonnegativeInt,
    phaseEntryRole: optionalString,
    entryQueuedAt: optionalTimestamp,
    entryConfirmedAt: optionalTimestamp,
    treeMovedAt: optionalTimestamp,
    quietHours: z.number().nonnegative().optional(),
    assignments: z.array(legionAssignment).optional(),
    podHold: legionPodHold.optional(),
    closeWait: legionCloseWait.optional(),
    goal: legionGoalIssueFields.goal,
    branchRefused: legionBranchRefused.optional(),
    claimLeft: legionClaimLeft.optional(),
    startWaitsForPod: z
      .array(
        z.union([stepRole, z.object({ role: stepRole.optional(), token: optionalNonEmptyString })])
      )
      .optional(),
    tasks: z.array(legionTaskView).optional(),
    plan: legionGoalIssueFields.plan,
    noPlanSelected: legionGoalIssueFields.noPlanSelected,
  })
);

const daemonInfo = /* @__PURE__ */ lazySchema("daemonInfo", () =>
  z.object({
    project: nonEmptyString.optional(),
    schemaVersion: z.number().int().nonnegative().optional(),
    boots: z.number().int().nonnegative().optional(),
    firstBootAt: timestamp.optional(),
    startedAt: timestamp.optional(),
    stateSeq: z.number().int().nonnegative().optional(),
    stateId: z.uuid().optional(),
    stateRun: z.uuid().optional(),
  })
);

const legionContract = /* @__PURE__ */ lazySchema("legionContract", () =>
  z.object({
    daemon: z.number().int().positive().optional(),
    caller: z.number().int().positive().optional(),
  })
);

const legionBlockedIssue = /* @__PURE__ */ lazySchema("legionBlockedIssue", () =>
  z.object({
    issue: issueKey.optional(),
    blockedBy: z.array(issueKey).optional(),
    cycle: issueKey.optional(),
  })
);

export const LEGION_HELD_REASONS = [
  "root_merge_read",
  "tree_closed",
  "tree_parked",
  "label_off",
  "ancestry",
  "root_awaiting_person",
  "awaiting_children",
  "design_gate",
  "dispatch_blocker",
  "children_first",
  "accepted_ancestor",
  "children_before_retro",
  "task_stopped",
  "close_waits",
  "at_work",
  "unclassified",
] as const;

const legionHeldIssue = /* @__PURE__ */ lazySchema("legionHeldIssue", () =>
  z.object({
    issue: issueKey.optional(),
    reason: z.enum(LEGION_HELD_REASONS).optional(),
    heldBy: z.array(issueKey).optional(),
  })
);

const legionStateCount = /* @__PURE__ */ lazySchema("legionStateCount", () =>
  z.object({
    count: z.number().int().nonnegative().optional(),
    oldest: timestamp.optional(),
  })
);

const legionSlotsReading = /* @__PURE__ */ lazySchema("legionSlotsReading", () =>
  z.object({
    inUse: z.number().int().nonnegative().optional(),
    cap: z.number().int().nonnegative().optional(),
    p0: z.number().int().nonnegative().optional(),
    working: legionStateCount.optional(),
    stopped: legionStateCount.optional(),
    person: legionStateCount.optional(),
    issue: legionStateCount.optional(),
    idle: legionStateCount.optional(),
    waitOnlyForSlot: legionStateCount.optional(),
    startedWithoutSlot: legionStateCount.optional(),
    belowFirstWaiting: z
      .object({
        count: z.number().int().nonnegative().optional(),
        first: issueKey.optional(),
      })
      .optional(),
    line: nonEmptyString.optional(),
  })
);

const legionPauseActor = /* @__PURE__ */ lazySchema("legionPauseActor", () =>
  z.discriminatedUnion("kind", [
    z.object({ kind: z.literal("controller"), session: nonEmptyString }),
    z.object({ kind: z.literal("operator") }),
  ])
);

export const LegionP0BoundNumber = /* @__PURE__ */ lazySchema("LegionP0BoundNumber", () =>
  z.number().int().positive().max(2147483647)
);

const legionP0Bound = /* @__PURE__ */ lazySchema("legionP0Bound", () =>
  z.object({
    bound: LegionP0BoundNumber.nullable(),
    configured: LegionP0BoundNumber.nullable().optional(),
    live: z
      .object({
        bound: LegionP0BoundNumber.nullable(),
        setBy: legionPauseActor,
        setAt: timestamp,
        reason: nonEmptyString,
      })
      .optional(),
  })
);

const legionAdmission = /* @__PURE__ */ lazySchema("legionAdmission", () =>
  z.object({
    cap: z.number().int().nonnegative().optional(),
    p0Holders: z.number().int().nonnegative().optional(),
    p0Bound: legionP0Bound.optional(),
    flow: z
      .object({
        repositories: z.array(
          z.object({
            repo: nonEmptyString,
            inFlight: z.number().int().nonnegative(),
            delivered: z.number().int().nonnegative(),
            reasons: z.array(nonEmptyString),
          })
        ),
        runs: z.array(
          z.object({
            id: z.number().int().positive(),
            issue: issueKey,
            repo: z.string(),
            admittedAt: timestamp,
            endedAt: timestamp.nullable(),
            deliveredAt: timestamp.nullable(),
            deliveryRepo: z.string().nullable(),
          })
        ),
      })
      .optional(),
    active: z.array(nonEmptyString).optional(),
    waiting: z.array(nonEmptyString).optional(),
    trees: z.array(issueKey).optional(),
    blocked: z.array(legionBlockedIssue).optional(),
    held: z.array(legionHeldIssue).optional(),
    rank: z
      .object({
        setting: z.enum(["priority_first", "board_rank_alone"]).optional(),
        order: z.array(issueKey).optional(),
        revision: z.number().int().positive().optional(),
        readAt: timestamp.nullable().optional(),
        unread: z
          .object({ reason: nonEmptyString.optional(), since: timestamp.optional() })
          .nullable()
          .optional(),
      })
      .optional(),
    slots: legionSlotsReading.optional(),
  })
);

const legionControllerLocator = /* @__PURE__ */ lazySchema("legionControllerLocator", () =>
  z.object({
    runtime: z.enum(["tmux", "kubernetes", "actors"]).optional(),
    external: z.literal(true).optional(),
    sessionId: nonEmptyString.optional(),
    registeredAt: timestamp.optional(),
    pluginContract: z.number().int().nonnegative().optional(),
  })
);

const legionAgentSecretsLoginView = /* @__PURE__ */ lazySchema("legionAgentSecretsLoginView", () =>
  z.object({
    state: z.string().optional(),
  })
);

const legionDispatchCredentialView = /* @__PURE__ */ lazySchema(
  "legionDispatchCredentialView",
  () =>
    z.object({
      session: nonEmptyString.optional(),
      transitionLaunches: z.number().int().nonnegative().optional(),
      lastTransitionLaunchAt: timestamp.nullable().optional(),
      liveLaunchesWithDispatchToken: z.number().int().nonnegative().optional(),
      liveLaunchesComplete: z.boolean().optional(),
    })
);

const legionCapabilityState = /* @__PURE__ */ lazySchema("legionCapabilityState", () =>
  z.object({
    name: nonEmptyString.optional(),
    status: z.enum(["present", "unchecked", "withheld", "decided", "open"]).optional(),
    detail: nonEmptyString.optional(),
    decision: nonEmptyString.optional(),
    configLine: nonEmptyString.optional(),
    source: z.enum(["configuration", "boot", "caches"]).optional(),
  })
);

const legionSettings = /* @__PURE__ */ lazySchema("legionSettings", () =>
  z.looseObject({
    worker_boot_timeout_seconds: z.number().int().positive().optional(),
    goal_check_interval_minutes: z.number().positive().optional(),
  })
);

const legionCacheView = /* @__PURE__ */ lazySchema("legionCacheView", () =>
  z.object({
    repo: nonEmptyString.optional(),
    sandbox: nonEmptyString.optional(),
    state: z.enum(["starting", "cloning", "ready", "failing", "refused"]).optional(),
    reason: nonEmptyString.optional(),
    ready: z.boolean().optional(),
    address: nonEmptyString.optional(),
    head: nonEmptyString.optional(),
    lastFetchAt: timestamp.optional(),
    bytes: z.number().int().positive().optional(),
    healthError: nonEmptyString.optional(),
    retainedUntil: timestamp.optional(),
  })
);

const legionAppInstallations = /* @__PURE__ */ lazySchema("legionAppInstallations", () =>
  z.object({
    implement: z.boolean().optional(),
    review: z.boolean().optional(),
  })
);

const legionLiveRepository = /* @__PURE__ */ lazySchema("legionLiveRepository", () =>
  z.object({
    repo: nonEmptyString.optional(),
    servedAs: nonEmptyString.optional(),
    apps: legionAppInstallations.optional(),
    readError: nonEmptyString.optional(),
    cache: legionCacheView.optional(),
  })
);

const legionWebhookAppGap = /* @__PURE__ */ lazySchema("legionWebhookAppGap", () =>
  z.object({
    repo: nonEmptyString.optional(),
    reason: nonEmptyString.optional(),
  })
);

const legionRepositories = /* @__PURE__ */ lazySchema("legionRepositories", () =>
  z.object({
    live: z.array(legionLiveRepository).optional(),
    withoutWebhookApp: z.array(legionWebhookAppGap).optional(),
    caches: z.array(legionCacheView).optional(),
  })
);

const legionConsumerLag = /* @__PURE__ */ lazySchema("legionConsumerLag", () =>
  z.object({
    name: nonEmptyString.optional(),
    waiting: z.number().int().nonnegative().optional(),
    oldestAt: timestamp.nullable().optional(),
    oldestAgeSeconds: z.number().int().nullable().optional(),
    lastHandledAt: timestamp.nullable().optional(),
    stalled: z.boolean().optional(),
    unavailable: nonEmptyString.optional(),
  })
);

const legionReleasedAsk = /* @__PURE__ */ lazySchema("legionReleasedAsk", () =>
  z.object({
    token: nonEmptyString.optional(),
    role: stepRole.optional(),
    answeredAt: timestamp.optional(),
    bound: z.boolean().optional(),
  })
);

export const LEGION_RELEASE_OUTCOMES = [
  "waiting",
  "deleted_clean",
  "deleted_unread",
  "deleted_lost",
  "deleted_read_refused",
  "deleted",
  "left",
] as const;

export const LEGION_PROJECT_RELEASE_ENDERS = ["boot"] as const;

export const LEGION_RELEASED_CLAIM_ENDS = [
  "queued",
  "launch_uncertain",
  "launching",
  "shim_connected",
  "registered",
  "ready",
  "working",
  "idle",
  "failed",
  "exhausted",
  "retired",
  "unknown",
  "operator",
  "controller",
  "daemon",
  "exit",
  "released",
  "project_release",
  "unrecorded",
] as const;

const legionReleasedSandbox = /* @__PURE__ */ lazySchema("legionReleasedSandbox", () =>
  z.object({
    name: nonEmptyString.optional(),
    kind: z.enum(["issue", "controller", "cache", "probe", "unknown"]).optional(),
    issue: issueKey.optional(),
    outcome: z.enum(LEGION_RELEASE_OUTCOMES).optional(),
    reason: nonEmptyString.optional(),
    commits: z.number().int().nonnegative().optional(),
    workingCopyChanged: z.boolean().optional(),
    refusal: nonEmptyString.optional(),
    otherImage: z.boolean().optional(),
    asked: z.array(legionReleasedAsk).optional(),
  })
);

const legionReleasedClaim = /* @__PURE__ */ lazySchema("legionReleasedClaim", () =>
  z.object({
    token: nonEmptyString.optional(),
    issue: issueKey.optional(),
    role: z.union([stepRole, z.literal("controller")]).optional(),
    session: nonEmptyString.optional(),
    ended: z.enum(LEGION_RELEASED_CLAIM_ENDS).optional(),
    bootStarts: z.boolean().optional(),
    detail: nonEmptyString.optional(),
  })
);

export const LegionProjectReleaseRequest = /* @__PURE__ */ lazySchema(
  "LegionProjectReleaseRequest",
  () =>
    z.strictObject({
      bound: nonEmptyString.optional(),
      dryRun: z.boolean().optional(),
    })
);

export const LegionProjectReleaseResponse = /* @__PURE__ */ lazySchema(
  "LegionProjectReleaseResponse",
  () =>
    z.object({
      id: z.number().int().positive().optional(),
      dryRun: z.boolean().optional(),
      startedAt: timestamp.optional(),
      boundAt: timestamp.optional(),
      bound: nonEmptyString.optional(),
      finishedAt: timestamp.optional(),
      endedAt: timestamp.optional(),
      endedBy: z.enum(LEGION_PROJECT_RELEASE_ENDERS).optional(),
      result: z
        .object({
          sandboxes: z.array(legionReleasedSandbox).optional(),
          claims: z.array(legionReleasedClaim).optional(),
          failure: nonEmptyString.optional(),
        })
        .optional(),
    })
);

export type LegionProjectRelease = z.output<typeof LegionProjectReleaseResponse>;

const LEGION_INTAKE_GIVE_UP_REASONS = [
  "bound",
  "did not end",
  "retention",
  "undecodable",
  "consumer moved past",
  "gone",
] as const;

const legionIntakeGiveUpCount = /* @__PURE__ */ lazySchema("legionIntakeGiveUpCount", () =>
  z.object({
    name: nonEmptyString,
    open: z.number().int().positive(),
    newestSeq: z.number().int().positive(),
  })
);

const legionIntakeGiveUp = /* @__PURE__ */ lazySchema("legionIntakeGiveUp", () =>
  z.object({
    id: z.number().int().positive().optional(),
    consumer: nonEmptyString.optional(),
    subject: nonEmptyString.optional(),
    streamSeq: z.number().int().positive().optional(),
    storedAt: timestamp.optional(),
    eventId: nonEmptyString.nullable().optional(),
    deliveries: z.number().int().nonnegative().optional(),
    gaveUpAt: timestamp.optional(),
    reason: z.enum(LEGION_INTAKE_GIVE_UP_REASONS).optional(),
    lastError: z.string().optional(),
  })
);

const legionIntakeGiveUps = /* @__PURE__ */ lazySchema("legionIntakeGiveUps", () =>
  z.object({
    consumers: z.array(legionIntakeGiveUpCount),
    newest: z.array(legionIntakeGiveUp).optional(),
  })
);

const pauseFields = /* @__PURE__ */ lazySchema("pauseFields", () => ({
  id: z.number().int().positive(),
  since: timestamp,
  by: legionPauseActor,
  reason: nonEmptyString,
}));

const legionPause = /* @__PURE__ */ lazySchema("legionPause", () =>
  z.object({
    ...pauseFields,
    endedAt: timestamp.optional(),
    endedBy: legionPauseActor.optional(),
  })
);

const legionEndedPause = /* @__PURE__ */ lazySchema("legionEndedPause", () =>
  z.object({
    ...pauseFields,
    endedAt: timestamp,
    endedBy: legionPauseActor,
  })
);

const legionPauseStop = /* @__PURE__ */ lazySchema("legionPauseStop", () =>
  z.object({
    claim: nonEmptyString,
    issue: issueKey,
    role: stepRole,
    askedAt: timestamp.optional(),
  })
);

const legionPauseHeldRow = /* @__PURE__ */ lazySchema("legionPauseHeldRow", () =>
  z.object({
    id: z.number().int().positive().optional(),
    kind: nonEmptyString.optional(),
    issue: nonEmptyString.optional(),
    claim: nonEmptyString.optional(),
    waitedSeconds: z.number().int().nonnegative().optional(),
  })
);

const legionPaused = /* @__PURE__ */ lazySchema("legionPaused", () =>
  z.object({
    ...pauseFields,
    waitsOn: z.array(legionPauseStop),
    held: z.array(legionPauseHeldRow),
  })
);

const legionKeptVolumes = /* @__PURE__ */ lazySchema("legionKeptVolumes", () =>
  z.object({
    claims: z.number().int().nonnegative(),
    limit: z.number().int().nonnegative().optional(),
    refusals: z.number().int().nonnegative(),
  })
);

export const LegionStateResponse = /* @__PURE__ */ lazySchema("LegionStateResponse", () =>
  z.object({
    daemon: daemonInfo.optional(),
    contract: legionContract.optional(),
    admission: legionAdmission.optional(),
    issues: z.record(z.string(), legionIssue),
    pendingStatusWrites: z.array(legionPendingStatusWrite).optional(),
    heldOutboxRows: z.array(legionHeldOutboxRow).optional(),
    wakesWaiting: z.array(legionWakeWaiting).optional(),
    claimsToRefresh: z.number().int().nonnegative().optional(),
    paused: legionPaused.optional(),
    lastPause: legionEndedPause.optional(),
    controllerLocator: legionControllerLocator.optional(),
    agentSecretsLogin: legionAgentSecretsLoginView.optional(),
    dispatchCredential: legionDispatchCredentialView.optional(),
    capabilities: z.array(legionCapabilityState).optional(),
    repositories: legionRepositories.optional(),
    settings: legionSettings.optional(),
    consumers: z.array(legionConsumerLag).optional(),
    lowestPluginContract: z.number().int().positive().optional(),
    intakeGiveUps: legionIntakeGiveUps.optional(),
    projectRelease: LegionProjectReleaseResponse.optional(),
    keptVolumes: legionKeptVolumes.optional(),
  })
);

export type LegionState = z.output<typeof LegionStateResponse>;
export type LegionIssue = LegionState["issues"][string];

/**
 * The part of the state answer a root architect's goal context reads: each issue's tree, goal,
 * selected plan, whether Dispatch selects no plan for it (an issue imported into Dispatch's task
 * workflow, which then runs no task, not even the default one), and its tasks' ID, state, worker
 * turn and last move. It takes those fields from the definitions the state's issue and task schemas
 * take (legionGoalIssueFields and legionGoalTaskFields), so a change to the contract changes this
 * schema too. The goal read parses with this one small schema, not LegionStateResponse.
 *
 * It is plain, not a lazySchema: a root architect's first turn reads it, and that start uses no
 * lazy schema (the Legion entry's lazy-schema test). So it and the fields it takes are on the list
 * of the Legion entry's schemas-at-import test, and it builds on no lazy schema.
 */
export const LegionGoalStateResponse = z.object({
  issues: z.record(
    z.string(),
    z.object({
      tree: legionGoalIssueFields.tree,
      goal: legionGoalIssueFields.goal,
      tasks: z.array(z.object(legionGoalTaskFields)).optional(),
      plan: legionGoalIssueFields.plan,
      noPlanSelected: legionGoalIssueFields.noPlanSelected,
    })
  ),
});
export type LegionGoalState = z.output<typeof LegionGoalStateResponse>;

const legionObservedClaim = /* @__PURE__ */ lazySchema("legionObservedClaim", () =>
  z.object({
    state: z.enum(LEGION_CLAIM_STATES),
    inTurn: z.boolean().optional(),
  })
);

const legionObservedIssue = /* @__PURE__ */ lazySchema("legionObservedIssue", () =>
  z.object({
    key: nonEmptyString,
    generation: z.number().int().positive().optional(),
    phase: z.enum(LEGION_PHASES),
    stepRole: stepRole.optional(),
    tree: issueKey.optional(),
    slot: z.object({ index: z.number().int().nonnegative() }).optional(),
    waitingOn: legionWaitingOn.optional(),
    architect: legionObservedClaim.optional(),
    workers: z.partialRecord(z.string(), z.object({ claim: legionObservedClaim })).optional(),
  })
);

export const LegionObservedStateResponse = /* @__PURE__ */ lazySchema(
  "LegionObservedStateResponse",
  () =>
    z.object({
      daemon: daemonInfo,
      settings: legionSettings,
      admission: legionAdmission,
      issues: z.record(z.string(), legionObservedIssue),
    })
);

export type LegionObservedState = z.output<typeof LegionObservedStateResponse>;

const LEGION_STATE_FIELDS = [
  "phase",
  "tree",
  "slot",
  "waitingOn",
  "claim",
  "inTurn",
  "stepRole",
  "generation",
  "designGate",
] as const;

const legionStateFieldValues = /* @__PURE__ */ lazySchema(
  "legionStateFieldValues",
  () =>
    ({
      phase: z.enum(LEGION_PHASES),
      tree: issueKey,
      slot: z.number().int().nonnegative(),
      waitingOn: legionWaitingOn,
      claim: z.enum(LEGION_CLAIM_STATES),
      inTurn: z.boolean(),
      stepRole: stepRole,
      generation: z.number().int().positive(),
      designGate: z.enum(["open", "closed"]),
    }) satisfies Record<(typeof LEGION_STATE_FIELDS)[number], z.ZodType>
);

const legionStateValue = /* @__PURE__ */ lazySchema("legionStateValue", () =>
  z
    .union([
      legionStateFieldValues.phase,
      legionStateFieldValues.tree,
      legionStateFieldValues.slot,
      legionStateFieldValues.waitingOn,
      legionStateFieldValues.claim,
      legionStateFieldValues.inTurn,
      legionStateFieldValues.stepRole,
      legionStateFieldValues.generation,
      legionStateFieldValues.designGate,
    ])
    .nullable()
);

const CLAIM_STATE_FIELDS: Partial<Record<(typeof LEGION_STATE_FIELDS)[number], true>> = {
  claim: true,
  inTurn: true,
};

const legionStateChange = /* @__PURE__ */ lazySchema("legionStateChange", () =>
  z
    .object({
      field: z.enum(LEGION_STATE_FIELDS),
      role: stepRole.optional(),
      step: legionDesignStep.optional(),
      old: legionStateValue,
      new: legionStateValue,
    })
    .superRefine((change, ctx) => {
      if ((change.role !== undefined) !== (CLAIM_STATE_FIELDS[change.field] === true)) {
        ctx.addIssue({
          code: "custom",
          path: ["role"],
          message:
            "a claim or an inTurn change names its role, and a change of any other field names none",
        });
      }
      if ((change.step !== undefined) !== (change.field === "designGate")) {
        ctx.addIssue({
          code: "custom",
          path: ["step"],
          message: "a designGate change names its step, and a change of any other field names none",
        });
      }
      for (const side of ["old", "new"] as const) {
        const value = change[side];
        if (value !== null && !legionStateFieldValues[change.field].safeParse(value).success) {
          ctx.addIssue({
            code: "custom",
            path: [side],
            message: `${side} is no ${change.field} value`,
          });
        }
      }
    })
);

const legionStateSeq = /* @__PURE__ */ lazySchema("legionStateSeq", () =>
  z.number().int().positive()
);

const legionStateEvent = /* @__PURE__ */ lazySchema("legionStateEvent", () =>
  z.discriminatedUnion("kind", [
    z.object({
      seq: legionStateSeq,
      kind: z.literal("change"),
      issue: issueKey,
      changes: z.array(legionStateChange),
    }),
    z.object({
      seq: legionStateSeq,
      kind: z.literal("admission"),
      issue: z.never().optional(),
      admission: legionAdmission,
    }),
    z.object({
      seq: legionStateSeq,
      kind: z.literal("boot"),
      settings: legionSettings,
      schemaVersion: z.number().int().nonnegative(),
    }),
  ])
);

export const legionStateMessage = /* @__PURE__ */ lazySchema("legionStateMessage", () =>
  z
    .object({
      project: z.string().regex(PROJECT_KEY_PATTERN),
      run: z.uuid(),
      stateId: z.uuid(),
      firstSeq: legionStateSeq,
      seq: legionStateSeq,
      at: timestamp,
      more: z.literal(true).optional(),
      events: z.array(legionStateEvent).min(1),
    })
    .refine(
      (message) =>
        message.events.length === message.seq - message.firstSeq + 1 &&
        message.events.every((event, index) => event.seq === message.firstSeq + index),
      { path: ["events"], message: "the events run from firstSeq to seq, one sequence each" }
    )
);

export type LegionStateMessage = z.output<typeof legionStateMessage>;

const workerIdentity = /* @__PURE__ */ lazySchema("workerIdentity", () => ({
  issue: issueKey,
  role: stepRole,
  session: nonEmptyString,
}));

export const WORKER_TEXT_SHA256_PATTERN = /^[0-9a-f]{64}$/;
const workerTextSHA256 = /* @__PURE__ */ lazySchema("workerTextSHA256", () =>
  z.string().regex(WORKER_TEXT_SHA256_PATTERN)
);

export const legionWorkerMessage = /* @__PURE__ */ lazySchema("legionWorkerMessage", () =>
  z.object({
    project: z.string().regex(PROJECT_KEY_PATTERN),
    run: z.uuid(),
    at: timestamp,
    events: z
      .array(
        z.discriminatedUnion("kind", [
          z
            .object({
              kind: z.literal("launch"),
              ...workerIdentity,
              model: z.string(),
              release: nonEmptyString,
              image: z.string().optional(),
              start: z.enum(["fresh", "resume"]),
              resumes: nonEmptyString.optional(),
            })
            .refine((event) => (event.start === "resume") === (event.resumes !== undefined), {
              path: ["resumes"],
              message: "a resumed launch names its session; a fresh launch resumes none",
            }),
          z.object({
            kind: z.literal("prompt"),
            ...workerIdentity,
            delivery: nonEmptyString,
            send: nonEmptyString,
            reason: nonEmptyString,
          }),
          z.object({
            kind: z.literal("prompt_result"),
            ...workerIdentity,
            delivery: nonEmptyString,
            send: nonEmptyString,
            outcome: nonEmptyString,
          }),
          z.object({
            kind: z.literal("prompt_confirmed"),
            ...workerIdentity,
            delivery: nonEmptyString,
            send: nonEmptyString,
          }),
          z.object({
            kind: z.literal("prompt_refused"),
            ...workerIdentity,
            delivery: nonEmptyString,
            send: nonEmptyString,
            reason: nonEmptyString,
          }),
          z.object({ kind: z.literal("release"), ...workerIdentity, pod: z.string() }),
          z.object({ kind: z.literal("end"), ...workerIdentity }),
          z.object({
            kind: z.literal("notice"),
            issue: issueKey,
            role: z.union([stepRole, z.literal("controller")]),
            session: nonEmptyString.optional(),
            notice: nonEmptyString,
            reason: nonEmptyString,
            text_sha256: workerTextSHA256,
          }),
          z.object({
            kind: z.literal("send_back"),
            issue: issueKey,
            role: stepRole,
            from: z.enum(LEGION_WORKFLOW_PHASES),
            to: z.enum(LEGION_WORKFLOW_PHASES),
            reason: nonEmptyString,
            text_sha256: workerTextSHA256,
          }),
          z.object({ kind: z.literal("tick"), state_seq: z.number().int().nonnegative() }),
        ])
      )
      .min(1),
  })
);

export type LegionWorkerMessage = z.output<typeof legionWorkerMessage>;

export const LegionIssueRecordResponse = legionIssue;

export const LegionHealthResponse = /* @__PURE__ */ lazySchema("LegionHealthResponse", () =>
  z.object({
    status: nonEmptyString.optional(),
    project: nonEmptyString,
  })
);

export type LegionHealth = z.output<typeof LegionHealthResponse>;

export const LegionRegisterResponse = z.object({
  claimToken: nonEmptyString,
  tree: nonEmptyString,
  issue: nonEmptyString,
  role: stepRole,
  generation: positiveInt,
  secret: nonEmptyString,
  promptAgents: z.array(nonEmptyString),
  replaces: optionalNonEmptyString,
});

export type LegionRegistration = z.output<typeof LegionRegisterResponse>;

export const LegionCapabilityReport = /* @__PURE__ */ lazySchema("LegionCapabilityReport", () =>
  z.strictObject({
    measuredAt: timestamp,
    elapsedMs: z.number().int().nonnegative(),
    rows: z.array(z.strictObject({ name: nonEmptyString, ok: z.boolean(), detail: z.string() })),
  })
);

export type LegionCapabilityReportBody = z.output<typeof LegionCapabilityReport>;
export type LegionCapabilityRow = LegionCapabilityReportBody["rows"][number];

export const LegionReadyRequest = /* @__PURE__ */ lazySchema("LegionReadyRequest", () =>
  z.strictObject({
    claimToken: nonEmptyString,
    sessionId: nonEmptyString,
    secret: nonEmptyString,
    generation: z.number().int().positive(),
    capabilities: LegionCapabilityReport.optional(),
  })
);

export type LegionReadyRequestBody = z.output<typeof LegionReadyRequest>;

const turnOutcomeFields = {
  generation: positiveInt,
  sequence: positiveInt,
  outcome: z.enum(["clean", "refused"]),
  message: optionalString,
  httpStatus: z.number().int().min(100).max(599).optional(),
  unprompted: optionalBoolean,
  code: z.literal("cyber_policy").optional(),
  carried: nonEmptyString.optional(),
};

export const LegionTurnOutcomeAgentRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  ...turnOutcomeFields,
});

export const LegionTurnOutcomeBootRequest = /* @__PURE__ */ lazySchema(
  "LegionTurnOutcomeBootRequest",
  () =>
    z.strictObject({
      bootToken: nonEmptyString,
      ...turnOutcomeFields,
    })
);

export const LegionTurnOutcomeRequest = z.union([
  LegionTurnOutcomeAgentRequest,
  LegionTurnOutcomeBootRequest,
]);

export type LegionTurnOutcomeRequestBody = z.output<typeof LegionTurnOutcomeRequest>;

export const LegionTurnOutcomeResponse = z.object({
  refusedRun: nonnegativeInt,
  failed: z.boolean(),
});

export type LegionTurnOutcome = z.output<typeof LegionTurnOutcomeResponse>;

export const LegionReadyForUpdateRequest = /* @__PURE__ */ lazySchema(
  "LegionReadyForUpdateRequest",
  () =>
    z.strictObject({
      claimToken: nonEmptyString,
      sessionId: nonEmptyString,
      secret: nonEmptyString,
      generation: z.number().int().positive(),
      round: nonEmptyString,
      head: z.string().optional(),
    })
);

export type LegionReadyForUpdateRequestBody = z.output<typeof LegionReadyForUpdateRequest>;

export const LegionSessionActivity = /* @__PURE__ */ lazySchema("LegionSessionActivity", () =>
  z.strictObject({
    at: timestamp,
    backgroundWork: z.strictObject({ running: z.boolean(), kinds: z.array(nonEmptyString) }),
    phase: z.strictObject({ nextReminderAt: timestamp.nullable() }),
  })
);

export type LegionSessionActivityBody = z.output<typeof LegionSessionActivity>;

export const LegionActivityRequest = /* @__PURE__ */ lazySchema("LegionActivityRequest", () =>
  z.strictObject({
    claimToken: nonEmptyString,
    sessionId: nonEmptyString,
    secret: nonEmptyString,
    activity: LegionSessionActivity,
  })
);

export type LegionActivityRequestBody = z.output<typeof LegionActivityRequest>;

export const LegionOwedRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
});

export type LegionOwedRequestBody = z.output<typeof LegionOwedRequest>;

export const LegionWaitRequest = /* @__PURE__ */ lazySchema("LegionWaitRequest", () =>
  z.strictObject({
    claimToken: nonEmptyString,
    sessionId: nonEmptyString,
    secret: nonEmptyString,
    waitingOn: z.string(),
    wakeAt: LegionInstant,
  })
);

export const LegionWaitResponse = /* @__PURE__ */ lazySchema("LegionWaitResponse", () =>
  z.object({ wait: legionWaitView })
);

export const LegionWaitNewsRequest = /* @__PURE__ */ lazySchema("LegionWaitNewsRequest", () =>
  z.strictObject({
    claimToken: nonEmptyString,
    sessionId: nonEmptyString,
    secret: nonEmptyString,
    waitId: nonEmptyString,
    deliveryKey: nonEmptyString.optional(),
  })
);

export const LegionWaitNewsResponse = /* @__PURE__ */ lazySchema("LegionWaitNewsResponse", () =>
  z.object({
    ended: z.boolean(),
    updateAsk: z.boolean().optional(),
  })
);

export type LegionWaitNews = z.output<typeof LegionWaitNewsResponse>;

export const LegionOwedResponse = z
  .object({
    owes: z.boolean(),
    work: z.string(),
    workId: optionalNonEmptyString,
    architect: optionalNonEmptyString,
    wait: legionWaitView.optional(),
  })
  .refine((body) => body.owes === (body.work !== ""), {
    message: "work names the owed work exactly when owes is true",
  })
  .refine((body) => body.workId === undefined || body.owes, {
    message: "workId names owed work, so an answer that owes nothing carries none",
    path: ["workId"],
  });

export type LegionOwed = z.output<typeof LegionOwedResponse>;

export const LegionClaimTaskRequest = /* @__PURE__ */ lazySchema("LegionClaimTaskRequest", () =>
  z.union([
    z.strictObject({
      claimToken: nonEmptyString,
      sessionId: nonEmptyString,
      secret: nonEmptyString,
      forget: nonEmptyString.optional(),
      carried: nonEmptyString.optional(),
    }),
    z.strictObject({
      bootToken: nonEmptyString,
      generation: z.number().int().positive(),
      deliveryId: nonEmptyString,
      taskLaunch: z.strictObject({
        issue: nonEmptyString,
        task: nonEmptyString,
        attempt: nonEmptyString,
        launch: z.number().int().positive(),
      }),
    }),
  ])
);

export type LegionClaimTaskRequestBody = z.output<typeof LegionClaimTaskRequest>;

export const LegionClaimTaskResponse = /* @__PURE__ */ lazySchema("LegionClaimTaskResponse", () =>
  z.object({
    task: z.string(),
    deliveryId: nonEmptyString.optional(),
  })
);

export type LegionClaimTask = z.output<typeof LegionClaimTaskResponse>;

const legionRepositorySkillFile = /* @__PURE__ */ lazySchema("legionRepositorySkillFile", () =>
  z.object({
    path: nonEmptyString,
    content: z.string(),
    executable: z.boolean().optional(),
  })
);

export const LegionControllerRegisterResponse = /* @__PURE__ */ lazySchema(
  "LegionControllerRegisterResponse",
  () =>
    z.object({
      claimToken: nonEmptyString,
      role: z.literal("controller").optional(),
      generation: z.number().int().positive(),
      secret: nonEmptyString,
      replaces: nonEmptyString.optional(),
      repositorySkills: z.array(legionRepositorySkillFile).optional(),
    })
);

export type LegionControllerRegistration = z.output<typeof LegionControllerRegisterResponse>;

export const LegionControllerSecretResponse = /* @__PURE__ */ lazySchema(
  "LegionControllerSecretResponse",
  () =>
    z.object({
      secret: nonEmptyString,
      roleProfile: z.enum(["legacy", "rebuilt"]).optional(),
      repositoryRole: z.string().optional(),
      repositorySkills: z.array(legionRepositorySkillFile).optional(),
      designGateSteps: z.array(legionDesignStep),
    })
);

export const LegionControllerCredentialResponse = /* @__PURE__ */ lazySchema(
  "LegionControllerCredentialResponse",
  () =>
    z.object({
      owners: z.record(
        nonEmptyString,
        z.object({
          hosts: nonEmptyString,
          config: nonEmptyString,
        })
      ),
      default: nonEmptyString,
      app: z.enum(["implement", "review"]),
      expiresAt: timestamp,
      renames: z.array(z.object({ from: nonEmptyString, to: nonEmptyString })).optional(),
      installed: z.array(nonEmptyString),
    })
);

export const LegionErrorResponse = /* @__PURE__ */ lazySchema("LegionErrorResponse", () =>
  z.object({
    error: nonEmptyString,
    code: nonEmptyString.optional(),
    // The cause beside `error`, which the goal state's refusal of the tree's plans and tasks gives
    // (api.GoalTasksRefusal); the client shows it with the refusal.
    reason: nonEmptyString.optional(),
  })
);

const legionDeliveryView = /* @__PURE__ */ lazySchema("legionDeliveryView", () =>
  z.object({
    id: nonEmptyString,
    task: nonEmptyString,
    phase: z.enum(LEGION_WORKFLOW_PHASES).optional(),
    queuedAt: timestamp,
    deliveredAt: timestamp.optional(),
    confirmedAt: timestamp.optional(),
    interrupted: z.literal(true).optional(),
    sendFailures: z.number().int().nonnegative().optional(),
    lastSendFailureAt: timestamp.optional(),
    lastSendError: nonEmptyString.optional(),
  })
);

export const LegionAgentActionResponse = /* @__PURE__ */ lazySchema(
  "LegionAgentActionResponse",
  () =>
    z.object({
      state: z.enum(LEGION_CLAIM_STATES).optional(),
      claim: nonEmptyString.optional(),
      phaseNotRestarted: z.string().optional(),
    })
);

export const LegionPodUpdateRequest = /* @__PURE__ */ lazySchema("LegionPodUpdateRequest", () =>
  z.strictObject({
    grantId: nonEmptyString,
    issue: nonEmptyString,
  })
);

export const LegionPodUpdateResponse = /* @__PURE__ */ lazySchema("LegionPodUpdateResponse", () =>
  z.object({
    round: nonEmptyString.optional(),
    reasons: z.string().optional(),
    opened: z.boolean().optional(),
  })
);

export const LegionControllerNoticeRequest = /* @__PURE__ */ lazySchema(
  "LegionControllerNoticeRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      key: nonEmptyString,
    })
);

export const LegionControllerNoticeResponse = /* @__PURE__ */ lazySchema(
  "LegionControllerNoticeResponse",
  () =>
    z.object({
      issue: nonEmptyString,
      notice: z.record(z.string(), z.unknown()),
    })
);

export const LegionOperatorClaimResponse = /* @__PURE__ */ lazySchema(
  "LegionOperatorClaimResponse",
  () =>
    z.object({
      token: nonEmptyString,
      tree: nonEmptyString,
      issue: nonEmptyString,
      role: stepRole,
      generation: z.number().int().nonnegative(),
      state: z.enum(LEGION_CLAIM_STATES),
      inTurn: z.boolean(),
      session: z.string(),
      sessionFile: z.string(),
      phaseNotRestarted: nonEmptyString.optional(),
      locator: legionLocator.optional(),
      budgets: z.object({
        launchFailures: z.number().int().nonnegative(),
        deaths: z.number().int().nonnegative(),
        promptFailures: z.number().int().nonnegative(),
        promptRetires: z.number().int().nonnegative(),
      }),
      uncertainStreak: z.number().int().nonnegative(),
      pending: legionDeliveryView.optional(),
      compacting: z.literal(true).optional(),
      processGone: z.literal(true).optional(),
      pluginContract: z.number().int().nonnegative(),
      updateRound: nonEmptyString.optional(),
      updateHead: nonEmptyString.optional(),
      lastTurnStart: timestamp.optional(),
      lastTurnEnd: timestamp.optional(),
      lastDeathCause: nonEmptyString.optional(),
      lastDeathAt: timestamp.optional(),
      lastStartFailure: nonEmptyString.optional(),
      lastStartFailureAt: timestamp.optional(),
      lastReady: timestamp.optional(),
      step: legionStepView.optional(),
      failure: legionClaimFailureView.optional(),
      leakCheckCause: nonEmptyString.optional(),
      launchProfile: nonEmptyString.optional(),
    })
);

export type LegionOperatorClaim = z.output<typeof LegionOperatorClaimResponse>;

const legionPodUpdateRounds = /* @__PURE__ */ lazySchema("legionPodUpdateRounds", () =>
  z.object({
    swept: z.boolean(),
    max_open_rounds: z.number().int().nullable(),
    rounds_per_minute: z.number().int().nullable(),
    in_round: z.array(nonEmptyString),
    waiting_on_max_open_rounds: z.array(nonEmptyString),
    waiting_on_rounds_per_minute: z.array(nonEmptyString),
  })
);

export const LegionOperatorClaimsResponse = /* @__PURE__ */ lazySchema(
  "LegionOperatorClaimsResponse",
  () =>
    z.object({
      claims: z.array(LegionOperatorClaimResponse),
      pod_update_rounds: legionPodUpdateRounds,
      next: nonEmptyString.optional(),
    })
);

export const LegionGrantResponse = /* @__PURE__ */ lazySchema("LegionGrantResponse", () =>
  z.object({
    grantId: nonEmptyString,
    expiresAt: timestamp.optional(),
  })
);
export type LegionGrant = z.output<typeof LegionGrantResponse>;

export const LegionEmptyResponse = /* @__PURE__ */ lazySchema("LegionEmptyResponse", () =>
  z.object({})
);
export const LegionHandoffCompleteResponse = /* @__PURE__ */ lazySchema(
  "LegionHandoffCompleteResponse",
  () => z.object({})
);
const legionAnsweredPause = /* @__PURE__ */ lazySchema("legionAnsweredPause", () =>
  z.object({
    id: z.number().int().positive().optional(),
    since: timestamp.optional(),
    by: legionPauseActor.optional(),
    reason: nonEmptyString.optional(),
    endedAt: timestamp.optional(),
    endedBy: legionPauseActor.optional(),
  })
);

export const LegionPlanRegisterResponse = /* @__PURE__ */ lazySchema(
  "LegionPlanRegisterResponse",
  () =>
    z.object({
      plan: z
        .object({
          version: z.number().int().positive().optional(),
          added: z.array(nonEmptyString).optional(),
          attempts: z
            .array(
              z.object({
                task: nonEmptyString,
                task_key: nonEmptyString,
                attempt: nonEmptyString,
                state: z.enum(["running", "waiting"]),
              })
            )
            .optional(),
          tasks: z
            .array(
              z.object({
                id: nonEmptyString.optional(),
                role: nonEmptyString.optional(),
                agent: nonEmptyString.optional(),
                model: nonEmptyString.optional(),
                steps: z.array(nonEmptyString).optional(),
                needs: z.array(nonEmptyString).optional(),
                running: z
                  .array(
                    z.object({
                      kind: nonEmptyString.optional(),
                      place: z.number().int().nonnegative().optional(),
                      role: nonEmptyString.optional(),
                    })
                  )
                  .optional(),
              })
            )
            .optional(),
        })
        .optional(),
    })
);
export const LegionProjectPauseResponse = /* @__PURE__ */ lazySchema(
  "LegionProjectPauseResponse",
  () =>
    z.object({
      pause: legionAnsweredPause.optional(),
    })
);

export const LegionProjectResumeResponse = /* @__PURE__ */ lazySchema(
  "LegionProjectResumeResponse",
  () =>
    z.object({
      pause: legionAnsweredPause.optional(),
      released: z.number().int().nonnegative().optional(),
    })
);

export const LegionP0BoundResponse = legionP0Bound;

export const LegionPauseFailureResponse = /* @__PURE__ */ lazySchema(
  "LegionPauseFailureResponse",
  () =>
    z.object({
      code: nonEmptyString,
      error: nonEmptyString,
      pause: legionPause.optional(),
      lastPause: legionEndedPause.optional(),
    })
);

const LEGION_INTAKE_REPLAY_OUTCOMES = ["applied", "already applied", "no fact", "failed"] as const;

export const LegionIntakeReplayResponse = /* @__PURE__ */ lazySchema(
  "LegionIntakeReplayResponse",
  () =>
    z.object({
      replayed: z
        .array(
          z.object({
            id: z.number().int().positive().optional(),
            consumer: nonEmptyString.optional(),
            streamSeq: z.number().int().positive().optional(),
            outcome: z.enum(LEGION_INTAKE_REPLAY_OUTCOMES).optional(),
            error: nonEmptyString.optional(),
          })
        )
        .optional(),
      remaining: z.number().int().nonnegative().optional(),
    })
);

export type LegionIntakeReplay = z.output<typeof LegionIntakeReplayResponse>;

export const LegionIntakeDiscardResponse = /* @__PURE__ */ lazySchema(
  "LegionIntakeDiscardResponse",
  () =>
    z.object({
      discarded: z.array(z.number().int().positive()).optional(),
    })
);

export type LegionIntakeDiscard = z.output<typeof LegionIntakeDiscardResponse>;

export const LegionGrantRequest = /* @__PURE__ */ lazySchema("LegionGrantRequest", () =>
  z.strictObject({
    sessionId: nonEmptyString,
    secret: nonEmptyString,
    tree: nonEmptyString,
    issue: nonEmptyString,
  })
);

export const LegionControllerGrantRequest = /* @__PURE__ */ lazySchema(
  "LegionControllerGrantRequest",
  () =>
    z.strictObject({
      sessionId: nonEmptyString,
      secret: nonEmptyString,
    })
);

export { LEGION_PLAN_RATING_LEAST, LEGION_PLAN_RATING_MOST, LEGION_PLAN_REASON_MAX };

export function legionPlanRatingScale(rating: z.ZodNumber, refusal?: string): z.ZodNumber {
  const error = refusal === undefined ? undefined : { error: refusal };
  return rating.int(error).min(LEGION_PLAN_RATING_LEAST, error).max(LEGION_PLAN_RATING_MOST, error);
}

export function legionPlanReasonRules(
  reason: z.ZodString,
  refusals: { readonly blank: string; readonly long: string }
): z.ZodString {
  return reason
    .refine((text) => !goBlankPattern.test(text), { error: refusals.blank, abort: true })
    .refine((text) => [...text].length <= LEGION_PLAN_REASON_MAX, { error: refusals.long });
}

const legionPlanReason = /* @__PURE__ */ lazySchema("legionPlanReason", () =>
  legionPlanReasonRules(z.string(), {
    blank: "planReason says why",
    long: `planReason holds at most ${LEGION_PLAN_REASON_MAX} characters`,
  })
);

export function legionPlanRatingLoneField(
  rating: number | undefined,
  reason: string | undefined
): "rating" | "reason" | undefined {
  if (rating !== undefined && reason === undefined) return "rating";
  if (reason !== undefined && rating === undefined) return "reason";
  return undefined;
}

export function legionHandoffReportRules(
  report: z.ZodString,
  refusals: { readonly object: string; readonly long: string }
): z.ZodString {
  return report
    .refine(isJsonObjectText, { error: refusals.object, abort: true })
    .refine((text) => new TextEncoder().encode(text).byteLength <= DISPATCH_HANDOFF_BODY_MAX, {
      error: refusals.long,
    });
}

export const LegionHandoffCompleteRequest = /* @__PURE__ */ lazySchema(
  "LegionHandoffCompleteRequest",
  () =>
    z
      .strictObject({
        grantId: nonEmptyString,
        summary: nonEmptyString,
        verdict: z.string(),
        commit: nonEmptyString.optional(),
        report: legionHandoffReportRules(z.string(), {
          object: "report is one JSON object",
          long: `report holds at most ${DISPATCH_HANDOFF_BODY_MAX} bytes`,
        }).optional(),
        checkOpenedAt: LegionInstant.optional(),
        lookId: nonEmptyString.optional(),
        wakeAt: LegionInstant.optional(),
        planRating: legionPlanRatingScale(z.number()).optional(),
        planReason: legionPlanReason.optional(),
        returnTo: z.number().int().positive().optional(),
        failedTasks: z
          .array(nonEmptyString)
          .min(1)
          .refine((tasks) => new Set(tasks).size === tasks.length)
          .optional(),
      })
      .refine(
        (request) =>
          legionPlanRatingLoneField(request.planRating, request.planReason) === undefined,
        { message: "planRating and planReason appear together" }
      )
      .refine((request) => request.returnTo === undefined || request.verdict === "fail", {
        message: "returnTo is carried only by a completion with the verdict fail",
      })
      .refine(
        (request) =>
          request.checkOpenedAt === undefined ||
          (request.commit === undefined &&
            request.report === undefined &&
            request.failedTasks === undefined),
        {
          message: "a report naming checkOpenedAt carries no commit and no handoff report",
        }
      )
      .refine((request) => request.lookId === undefined || request.checkOpenedAt !== undefined, {
        message: "lookId is carried only by a report naming checkOpenedAt",
      })
);

export const LegionReviewSubmitResponse = /* @__PURE__ */ lazySchema(
  "LegionReviewSubmitResponse",
  () =>
    z.object({
      reviewId: z.number().int().positive().optional(),
      head: nonEmptyString.optional(),
    })
);

export const LegionProjectPauseRequest = /* @__PURE__ */ lazySchema(
  "LegionProjectPauseRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      reason: nonEmptyString,
    })
);

export const LegionProjectResumeRequest = /* @__PURE__ */ lazySchema(
  "LegionProjectResumeRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
    })
);

export const LegionProjectP0BoundRequest = /* @__PURE__ */ lazySchema(
  "LegionProjectP0BoundRequest",
  () =>
    z.union([
      z.strictObject({
        grantId: nonEmptyString,
        bound: LegionP0BoundNumber,
        reason: nonEmptyString,
      }),
      z.strictObject({
        grantId: nonEmptyString,
        unbounded: z.literal(true),
        reason: nonEmptyString,
      }),
    ])
);

export const LegionProjectP0BoundClearRequest = /* @__PURE__ */ lazySchema(
  "LegionProjectP0BoundClearRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      reason: nonEmptyString,
    })
);

const checkRescheduleFields = () => ({
  issue: issueKey,
  openedAt: timestamp,
  looks: z.number().int().nonnegative(),
  wakeAt: timestamp,
});

export const LegionCheckRescheduleRequest = /* @__PURE__ */ lazySchema(
  "LegionCheckRescheduleRequest",
  () => z.strictObject({ grantId: nonEmptyString, ...checkRescheduleFields() })
);

export const LegionOperatorCheckRescheduleRequest = /* @__PURE__ */ lazySchema(
  "LegionOperatorCheckRescheduleRequest",
  () => z.strictObject(checkRescheduleFields())
);

export const LegionCheckRescheduleResponse = /* @__PURE__ */ lazySchema(
  "LegionCheckRescheduleResponse",
  () => z.object({ wakeAt: timestamp })
);

const oneGiveUp = /* @__PURE__ */ lazySchema("oneGiveUp", () => ({
  giveUp: z.number().int().positive(),
}));
const giveUpsThroughSeq = /* @__PURE__ */ lazySchema("giveUpsThroughSeq", () => ({
  consumer: nonEmptyString,
  throughSeq: z.number().int().positive(),
}));

export const LegionIntakeReplayRequest = /* @__PURE__ */ lazySchema(
  "LegionIntakeReplayRequest",
  () =>
    z.union([
      z.strictObject({ grantId: nonEmptyString, ...oneGiveUp }),
      z.strictObject({ grantId: nonEmptyString, ...giveUpsThroughSeq }),
    ])
);

export type LegionIntakeReplayRequestBody = z.output<typeof LegionIntakeReplayRequest>;

export const LegionIntakeDiscardRequest = /* @__PURE__ */ lazySchema(
  "LegionIntakeDiscardRequest",
  () =>
    z.union([
      z.strictObject({ grantId: nonEmptyString, ...oneGiveUp, reason: nonEmptyString }),
      z.strictObject({ grantId: nonEmptyString, ...giveUpsThroughSeq, reason: nonEmptyString }),
    ])
);

export type LegionIntakeDiscardRequestBody = z.output<typeof LegionIntakeDiscardRequest>;

export const LegionOperatorProjectPauseRequest = /* @__PURE__ */ lazySchema(
  "LegionOperatorProjectPauseRequest",
  () =>
    z.strictObject({
      reason: nonEmptyString,
    })
);

export const LegionOperatorProjectP0BoundRequest = /* @__PURE__ */ lazySchema(
  "LegionOperatorProjectP0BoundRequest",
  () =>
    z.union([
      z.strictObject({ bound: LegionP0BoundNumber, reason: nonEmptyString }),
      z.strictObject({ unbounded: z.literal(true), reason: nonEmptyString }),
    ])
);
export const LegionOperatorProjectP0BoundClearRequest = /* @__PURE__ */ lazySchema(
  "LegionOperatorProjectP0BoundClearRequest",
  () =>
    z.strictObject({
      reason: nonEmptyString,
    })
);

export const LegionGateRegisterRequest = /* @__PURE__ */ lazySchema(
  "LegionGateRegisterRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      issue: nonEmptyString,
      artifactId: z.uuid(),
      version: z.number().int().positive(),
      step: legionDesignStep.optional(),
      basisArtifactId: z.uuid().optional(),
      basisVersion: z.number().int().positive().optional(),
      reason: nonEmptyString.optional(),
    })
);

export const LegionPhaseBackwardRequest = /* @__PURE__ */ lazySchema(
  "LegionPhaseBackwardRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      to: z.enum(LEGION_PHASE_BACKWARD_TARGETS),
      reason: nonEmptyString,
      issue: nonEmptyString.optional(),
      returnTo: z.number().int().positive().optional(),
      task: nonEmptyString.optional(),
    })
);

export const LegionEscalateRequest = /* @__PURE__ */ lazySchema("LegionEscalateRequest", () =>
  z.strictObject({
    grantId: nonEmptyString,
    requestId: z.uuid(),
    reason: nonEmptyString,
  })
);

export const LegionStallStoppedRequest = /* @__PURE__ */ lazySchema(
  "LegionStallStoppedRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      toolCallId: z.string().regex(/^[A-Za-z0-9_.:|-]{1,128}$/),
      tool: z.string().regex(/^[A-Za-z0-9_.:-]{1,128}$/),
      stop: z.enum([
        "evidence-unwritten",
        "exit-count-unreadable",
        "exit-count-unwritable",
        "exit-cap",
      ]),
      exits: z.number().int().positive().optional(),
    })
);

export const LegionSignOffRequest = /* @__PURE__ */ lazySchema("LegionSignOffRequest", () =>
  z.strictObject({
    grantId: nonEmptyString,
    issue: nonEmptyString,
    task: nonEmptyString.optional(),
  })
);

export const LegionRootCloseRequest = /* @__PURE__ */ lazySchema("LegionRootCloseRequest", () =>
  z.strictObject({
    grantId: nonEmptyString,
    issue: nonEmptyString,
    reason: nonEmptyString,
  })
);

export const LegionPlanRegisterRequest = /* @__PURE__ */ lazySchema(
  "LegionPlanRegisterRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      issue: nonEmptyString,
      artifactId: z.uuid(),
      version: z.number().int().positive(),
      cancellations: z.array(PlanTaskCancellationSchema.strict()).optional(),
      transfers: z.array(PlanTaskTransferSchema.strict()).optional(),
      archives: z.array(PlanTaskArchiveSchema.strict()).optional(),
    })
);

export const LegionTaskStopRequest = /* @__PURE__ */ lazySchema("LegionTaskStopRequest", () =>
  z.strictObject({
    grantId: nonEmptyString,
    issue: nonEmptyString,
    task: nonEmptyString,
  })
);

export const LegionTaskTakeRequest = /* @__PURE__ */ lazySchema("LegionTaskTakeRequest", () =>
  z.strictObject({
    grantId: nonEmptyString,
    issue: nonEmptyString,
    task: nonEmptyString,
  })
);

export const LegionTaskTakeResponse = /* @__PURE__ */ lazySchema("LegionTaskTakeResponse", () =>
  z.object({
    issue: nonEmptyString,
    task: nonEmptyString,
    attempt: nonEmptyString,
  })
);

export const LegionDefectReportRequest = /* @__PURE__ */ lazySchema(
  "LegionDefectReportRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      issue: nonEmptyString,
      defect: nonEmptyString,
      head: nonEmptyString,
      check: nonEmptyString.optional(),
    })
);

export const LegionDefectReportResponse = /* @__PURE__ */ lazySchema(
  "LegionDefectReportResponse",
  () =>
    z.object({
      defect: nonEmptyString.optional(),
      state: nonEmptyString.optional(),
      nextChange: z.number().int().positive().optional(),
    })
);

export const LegionDefectWithdrawRequest = /* @__PURE__ */ lazySchema(
  "LegionDefectWithdrawRequest",
  () =>
    z.strictObject({
      grantId: nonEmptyString,
      issue: nonEmptyString,
      defect: nonEmptyString,
      reason: nonEmptyString,
    })
);

export const LegionDefectWithdrawResponse = /* @__PURE__ */ lazySchema(
  "LegionDefectWithdrawResponse",
  () =>
    z.object({
      defect: nonEmptyString.optional(),
      state: nonEmptyString.optional(),
    })
);
const ISSUE_RECORD_READS = [
  "phase",
  "completionPhase",
  "completionRetroReport",
  "tree",
  "goal",
  "plan",
  "plan.document",
  "plan.version",
  "noPlanSelected",
  "waits[].id",
  "tasks",
  "tasks[].id",
  "tasks[].lastMovedAt",
  "tasks[].workerState",
  "tasks[].claim",
  "tasks[].state",
  "tasks[].wait",
  "tasks[].branch",
  "tasks[].phase",
  "tasks[].pullRequest",
  "tasks[].pullRequest.state",
  "tasks[].pullRequest.head",
  "pullRequest",
  "pullRequest.state",
  "pullRequest.head",
  "status",
  "holdReason",
  "architect",
  "architect.state",
  "architect.lastTurnStart",
  "architect.lastTurnEnd",
  "workers",
  "workers{}.claim",
  "workers{}.claim.state",
  "workers{}.claim.lastTurnStart",
  "workers{}.claim.lastTurnEnd",
  "claims",
  "claims{}.role",
  "claims{}.claim",
  "claims{}.claim.state",
  "claims{}.claim.lastTurnStart",
  "claims{}.claim.lastTurnEnd",
  "designGate",
  "designGate.currentVersion",
  "designGate.approvedVersion",
  "gatedSteps",
  "gatedSteps[].step",
  "gatedSteps[].status",
  "gatedSteps[].basis",
  "gatedSteps[].basis.issue",
  "gatedSteps[].basis.version",
  "slot",
  "slot.index",
  "slot.admittedAt",
] as const;

export const LEGION_ANSWER_READS: Readonly<Record<string, readonly string[]>> = {
  LegionStateResponse: [
    "issues",
    ...ISSUE_RECORD_READS.map((field) => `issues{}.${field}`),
    "admission",
    "admission.blocked[].issue",
    "admission.blocked[].blockedBy",
    "admission.blocked[].cycle",
    "admission.held[].issue",
    "admission.held[].reason",
    "admission.held[].heldBy",
    "admission.p0Bound.bound",
    "admission.p0Bound.live",
    "admission.p0Bound.live.bound",
    "admission.p0Bound.live.setBy",
    "admission.p0Bound.live.setBy|0.kind",
    "admission.p0Bound.live.setBy|1.kind",
    "admission.p0Bound.live.setBy|0.session",
    "admission.p0Bound.live.setAt",
    "admission.p0Bound.live.reason",
    "capabilities",
    "capabilities[].name",
    "capabilities[].status",
    "capabilities[].detail",
    "capabilities[].configLine",
    "admission.slots.line",
    "repositories",
    "repositories.live",
    "repositories.live[].repo",
    "repositories.live[].servedAs",
    "repositories.live[].apps",
    "repositories.live[].apps.implement",
    "repositories.live[].apps.review",
    "repositories.live[].readError",
    "wakesWaiting",
    "wakesWaiting[].dueAt",
    "paused",
    "paused.id",
    "paused.since",
    "paused.by",
    "paused.by|0.kind",
    "paused.by|1.kind",
    "paused.by|0.session",
    "paused.reason",
    "paused.waitsOn",
    "paused.waitsOn[].issue",
    "paused.waitsOn[].role",
    "paused.waitsOn[].claim",
    "paused.held",
    "paused.held[].issue",
    "lastPause",
    "lastPause.id",
    "lastPause.since",
    "lastPause.by",
    "lastPause.by|0.kind",
    "lastPause.by|1.kind",
    "lastPause.by|0.session",
    "lastPause.reason",
    "lastPause.endedAt",
    "lastPause.endedBy",
    "lastPause.endedBy|0.kind",
    "lastPause.endedBy|1.kind",
    "lastPause.endedBy|0.session",
    "intakeGiveUps",
    "intakeGiveUps.consumers",
    "intakeGiveUps.consumers[].name",
    "intakeGiveUps.consumers[].open",
    "intakeGiveUps.consumers[].newestSeq",
    "consumers[].name",
    "projectRelease.result.claims[].role",
  ],
  LegionIssueRecordResponse: ISSUE_RECORD_READS,
  LegionHealthResponse: ["project"],
  LegionRegisterResponse: [
    "claimToken",
    "tree",
    "issue",
    "role",
    "generation",
    "secret",
    "promptAgents",
    "replaces",
  ],
  LegionControllerRegisterResponse: [
    "claimToken",
    "generation",
    "secret",
    "replaces",
    "repositorySkills",
    "repositorySkills[].path",
    "repositorySkills[].content",
    "repositorySkills[].executable",
  ],
  LegionGrantResponse: ["grantId"],
  LegionControllerNoticeResponse: ["issue", "notice"],
  LegionErrorResponse: ["error", "code", "reason"],
  LegionProjectPauseResponse: [
    "pause.by|0.kind",
    "pause.by|1.kind",
    "pause.by|0.session",
    "pause.endedBy|0.kind",
    "pause.endedBy|1.kind",
    "pause.endedBy|0.session",
  ],
  LegionP0BoundResponse: [
    "bound",
    "live.bound",
    "live.setBy",
    "live.setBy|0.kind",
    "live.setBy|1.kind",
    "live.setBy|0.session",
    "live.setAt",
    "live.reason",
  ],
  LegionProjectResumeResponse: [
    "pause.by|0.kind",
    "pause.by|1.kind",
    "pause.by|0.session",
    "pause.endedBy|0.kind",
    "pause.endedBy|1.kind",
    "pause.endedBy|0.session",
  ],
  LegionTurnOutcomeResponse: ["refusedRun", "failed"],
  LegionOwedResponse: ["owes", "work", "workId", "architect", "wait", "wait.id", "wait.wakeAt"],
  LegionClaimTaskResponse: ["task", "deliveryId"],
  LegionWaitResponse: ["wait", "wait.id", "wait.wakeAt"],
  LegionWaitNewsResponse: ["ended", "updateAsk"],
};
