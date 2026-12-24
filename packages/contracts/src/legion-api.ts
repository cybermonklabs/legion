import { z } from "zod";
import { DISPATCH_HANDOFF_BODY_MAX, isJsonObjectText, PROJECT_KEY_PATTERN } from "./dispatch-tools";
import { COMMIT_ID_PATTERN } from "./dispatch-tools-constants";
import { goBlankPattern } from "./go-blank";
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
  LegionClaimRequest,
  LegionCompactResponse,
  LegionFreshSessionResponse,
} from "./legion-claim-recovery";

const nonEmptyString = z.string().min(1);
const issueKey = z.string().regex(DISPATCH_KEY_PATTERN);
const timestamp = z.iso.datetime({ offset: true });

export const LegionRepositoryVisibilityResponse = z.object({
  visibility: z.string(),
  readAt: timestamp,
});
const dispatchPriority = z.number().int().min(0).max(3).nullable().optional();

export const LegionInstant = timestamp.regex(
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/,
  { error: "an RFC 3339 time with seconds, as 2026-11-02T09:00:00Z is" }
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

const legionLocator = z.discriminatedUnion("runtime", [
  z.object({
    runtime: z.literal("tmux"),
    claim: nonEmptyString.optional(),
    incarnation: nonEmptyString.optional(),
    tmux: z
      .object({ window: nonEmptyString.optional(), pane: nonEmptyString.optional() })
      .optional(),
  }),
  z.object({
    runtime: z.literal("sandbox"),
    claim: nonEmptyString.optional(),
    incarnation: nonEmptyString.optional(),
    sandbox: z
      .object({
        namespace: nonEmptyString.optional(),
        name: nonEmptyString.optional(),
        podUid: nonEmptyString.optional(),
        container: nonEmptyString.optional(),
        generation: z.number().int().positive().optional(),
      })
      .optional(),
  }),
]);

const legionCapabilityReportView = z.object({
  measuredAt: timestamp.optional(),
  incarnation: z.string().optional(),
  ok: z.array(nonEmptyString).optional(),
  open: z
    .array(z.object({ name: nonEmptyString.optional(), detail: nonEmptyString.optional() }))
    .optional(),
});

const legionStepView = z.object({
  at: timestamp.optional(),
  turnStartedAt: timestamp.optional(),
  tool: nonEmptyString.optional(),
  callId: nonEmptyString.optional(),
  argsBytes: z.number().int().positive().optional(),
  argsHash: nonEmptyString.optional(),
  startedAt: timestamp.optional(),
  endedAt: timestamp.optional(),
});

const legionPacedWake = {
  kind: nonEmptyString.optional(),
  dueAt: timestamp.optional(),
};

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

const legionFailureCause = z.enum(LEGION_FAILURE_CAUSES);

const legionClaimFailureView = z.object({
  cause: legionFailureCause.optional(),
  detail: z.string().optional(),
  at: timestamp.optional(),
  attempts: z
    .object({
      launchFailures: z.number().int().nonnegative().optional(),
      deaths: z.number().int().nonnegative().optional(),
      promptFailures: z.number().int().nonnegative().optional(),
      promptRetires: z.number().int().nonnegative().optional(),
    })
    .optional(),
});

const legionPendingTaskView = z.object({
  phase: z.enum(LEGION_WORKFLOW_PHASES).optional(),
  queuedAt: timestamp.optional(),
  sendFailures: z.number().int().positive().optional(),
  lastSendError: nonEmptyString.optional(),
});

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
  endsOn: z.array(nonEmptyString).optional(),
});

const legionClaimView = z.object({
  session: z.string().optional(),
  state: z.enum(LEGION_CLAIM_STATES),
  locator: legionLocator.optional(),
  capabilities: legionCapabilityReportView.optional(),
  servingGeneration: z.number().int().positive().optional(),
  pluginContract: z.number().int().nonnegative().optional(),
  updateRound: nonEmptyString.optional(),
  updateHead: nonEmptyString.optional(),
  updateReasons: nonEmptyString.optional(),
  updateState: z.enum(["none", "open", "asked", "answered"]).optional(),
  providerErrorRun: z.number().int().positive().optional(),
  pendingTask: legionPendingTaskView.optional(),
  lastTurnStart: timestamp.optional(),
  lastTurnEnd: timestamp.optional(),
  lastDeathCause: nonEmptyString.optional(),
  lastDeathAt: timestamp.optional(),
  lastStartFailure: nonEmptyString.optional(),
  lastStartFailureAt: timestamp.optional(),
  lastReady: timestamp.optional(),
  step: legionStepView.optional(),
  wake: z.object(legionPacedWake).optional(),
  failure: legionClaimFailureView.optional(),
  pendingCause: legionFailureCause.optional(),
  leakCheckCause: nonEmptyString.optional(),
  launchProfile: nonEmptyString.optional(),
  requestId: nonEmptyString.optional(),
  runEpoch: z.number().int().positive().optional(),
  modeEpoch: z.number().int().positive().optional(),
  attempt: nonEmptyString.optional(),
  attemptState: z.enum(["wanted", "starting", "running", "failed"]).optional(),
});

const legionHandoffRecordView = z.object({
  id: nonEmptyString.optional(),
  version: z.number().int().positive().optional(),
});

const legionPhaseView = z.object({
  claim: legionClaimView.optional(),
  handoffCommit: nonEmptyString.optional(),
  handoffRecord: legionHandoffRecordView.optional(),
  pass: z.number().int().nonnegative().optional(),
  rounds: z.number().int().nonnegative().optional(),
  backwardMoves: z.record(z.string(), z.number().int().positive()).optional(),
});

const legionMergeState = z.enum([
  "clean",
  "unstable",
  "has_hooks",
  "blocked",
  "dirty",
  "behind",
  "draft",
  "unknown",
]);

const legionPullRequestView = z.object({
  repo: nonEmptyString.optional(),
  number: z.number().int().positive().optional(),
  head: nonEmptyString.optional(),
  state: z.enum(["open", "merged", "closed"]).optional(),
  mergeState: legionMergeState.optional(),
  reviewDecision: nonEmptyString.optional(),
});

const legionSetPullRequestView = legionPullRequestView.extend({
  task: nonEmptyString.optional(),
  linked: z.boolean().optional(),
});

const legionMergeWaitView = z.object({
  waitsOn: nonEmptyString.optional(),
  mergeState: legionMergeState.optional(),
  stateReadAt: timestamp.optional(),
  headUpdatedAt: timestamp.optional(),
  checkRuns: z.number().int().nonnegative().optional(),
  toldHead: nonEmptyString.optional(),
  toldState: legionMergeState.optional(),
});

const legionTaskView = z.object({
  id: nonEmptyString.optional(),
  state: nonEmptyString.optional(),
  needs: z.array(nonEmptyString).optional(),
  kind: nonEmptyString.optional(),
  phase: nonEmptyString.optional(),
  branch: nonEmptyString.optional(),
  position: z.number().int().positive().optional(),
  role: nonEmptyString.optional(),
  agent: nonEmptyString.optional(),
  claim: nonEmptyString.optional(),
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
});

const legionGateView = z.object({
  artifactId: nonEmptyString.optional(),
  currentVersion: z.number().int().positive().optional(),
  approvedVersion: z.number().int().positive().nullable().optional(),
});

const legionDesignStep = z.enum(DESIGN_GATE_STEPS);

const legionGatedStepBasis = z.object({
  issue: issueKey,
  artifactId: nonEmptyString.optional(),
  version: z.number().int().positive(),
  approver: nonEmptyString.optional(),
  approvedAt: timestamp.optional(),
  askId: nonEmptyString.optional(),
});

const legionGatedStepView = z.object({
  // kept for one release: contract-read-side
  step: z.enum(GATED_STEPS).optional(),
  artifactId: nonEmptyString.optional(),
  currentVersion: z.number().int().positive().optional(),
  approvedVersion: z.number().int().positive().nullable().optional(),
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
  changesReason: nonEmptyString.optional(),
  basis: legionGatedStepBasis.optional(),
});

const legionSlotView = z.object({
  index: z.number().int().nonnegative().optional(),
  admittedAt: timestamp.optional(),
  state: nonEmptyString.optional(),
  since: timestamp.optional(),
});

const legionWaitingLineView = z.object({
  place: z.number().int().positive().optional(),
  length: z.number().int().positive().optional(),
  part: z.enum(["returned", "starting"]).optional(),
  kind: z
    .enum(["returning", "answered", "queued_root", "first_phase", "waiting_on_issue"])
    .optional(),
  partPlace: z.number().int().positive().optional(),
  partLength: z.number().int().positive().optional(),
  holdsSlot: z.boolean().optional(),
  since: timestamp.optional(),
  rootRank: nonEmptyString.optional(),
  ownRank: nonEmptyString.optional(),
  rootKey: issueKey.optional(),
  priority: dispatchPriority,
  reason: nonEmptyString.optional(),
  waitingOn: z.string().optional(),
});

const legionWhyView = z.object({
  state: z.enum(["claim_stopped", "waiting", "blocked", "unlisted"]).optional(),
  reason: nonEmptyString.optional(),
});

const legionCheckWakeView = z.object({
  kind: nonEmptyString.optional(),
  detail: z.string().optional(),
  at: timestamp.optional(),
});

const legionCheckView = z.object({
  repo: nonEmptyString.optional(),
  pullRequest: z.number().int().positive().optional(),
  mergeCommit: z.string().optional(),
  openedAt: timestamp.optional(),
  role: nonEmptyString.optional(),
  looks: z.number().int().nonnegative().optional(),
  lookOpen: z.boolean().optional(),
  lastWake: legionCheckWakeView.optional(),
  nextWakeAt: timestamp.optional(),
  last: z.boolean().optional(),
});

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

const legionWaitTimes = {
  since: timestamp.optional(),
  answeredAt: timestamp.optional(),
  answeredBy: z.enum(LEGION_WAIT_ANSWERS).optional(),
};

const legionWaitingOn = z
  .discriminatedUnion("kind", [
    z.object({ kind: z.literal("ask"), ask: nonEmptyString.optional(), ...legionWaitTimes }),
    z.object({
      kind: z.literal("gate"),
      gateVersion: z.number().int().positive().optional(),
      artifactId: nonEmptyString.optional(),
      ...legionWaitTimes,
    }),
  ])
  .refine((wait) => (wait.answeredAt === undefined) === (wait.answeredBy === undefined), {
    message: "answeredAt and answeredBy appear together",
  });

const legionPendingStatusWrite = z.object({
  issue: nonEmptyString.optional(),
  payload: z.record(z.string(), z.unknown()).optional(),
  attempts: z.number().int().nonnegative().optional(),
  nextAt: timestamp.optional(),
  lastError: z.string().optional(),
});

const legionStrandedClaim = z.object({
  issue: issueKey.optional(),
  role: stepRole.optional(),
  state: z.enum(["suspended", "failed", "retired"]).optional(),
});

const legionHeldOutboxRow = z.object({
  id: z.number().int().positive().optional(),
  kind: nonEmptyString.optional(),
  issue: nonEmptyString.optional(),
  waitedSeconds: z.number().int().nonnegative().optional(),
  waitsOn: z.number().int().positive().optional(),
});

const legionWakeWaiting = z.object({
  claim: nonEmptyString.optional(),
  issue: issueKey.optional(),
  role: stepRole.optional(),
  ...legionPacedWake,
  dueAt: timestamp,
});

const legionAssignment = z.object({
  experiment: nonEmptyString.optional(),
  variant: z.string().optional(),
  mode: z.string().optional(),
  drawnAt: timestamp.optional(),
  plan: nonEmptyString.optional(),
  ownerPlanSelected: z.boolean().optional(),
});

const legionPodHold = z.object({
  reason: nonEmptyString.optional(),
  firstAt: timestamp.optional(),
  at: timestamp.optional(),
  detail: nonEmptyString.optional(),
});

const legionCloseWaitIssue = z.object({
  key: issueKey.optional(),
  status: z.string().optional(),
  since: timestamp.optional(),
});

const legionCloseWaitPullRequest = z.object({
  repo: z.string().optional(),
  number: z.number().int().positive().optional(),
  hold: z.string().optional(),
  since: timestamp.optional(),
});

const legionCloseWaitProduction = z.object({
  state: z.string().optional(),
  generation: z.number().int().nonnegative().optional(),
  merge: z.string().optional(),
  outcome: z.string().optional(),
  nextLookAt: timestamp.optional(),
  since: timestamp.optional(),
});

const legionCloseWait = z.object({
  since: timestamp.optional(),
  beneath: z.array(legionCloseWaitIssue).optional(),
  openChildren: z.array(legionCloseWaitIssue).optional(),
  pullRequests: z.array(legionCloseWaitPullRequest).optional(),
  checks: z
    .array(
      z.object({
        id: z.string().optional(),
        when: z.string().optional(),
        answer: z.string().optional(),
        reason: z.string().optional(),
        since: timestamp.optional(),
      })
    )
    .optional(),
  production: legionCloseWaitProduction.optional(),
  productionChecks: z
    .array(legionCloseWaitProduction.extend({ openedAt: timestamp.optional() }))
    .optional(),
  defects: z
    .array(
      z.object({
        id: z.string().optional(),
        kind: z.string().optional(),
        role: z.string().optional(),
        text: z.string().optional(),
        head: z.string().optional(),
        check: z.string().optional(),
        since: timestamp.optional(),
      })
    )
    .optional(),
  nextChanges: z.number().int().nonnegative().optional(),
  unapproved: z
    .object({ checks: z.array(z.string()).optional(), since: timestamp.optional() })
    .optional(),
  unread: z.object({ cause: z.string().optional(), since: timestamp.optional() }).optional(),
});

const legionBranchRefused = z.object({
  row: z.number().int().nonnegative().optional(),
  write: z.string().optional(),
  kind: z.string().optional(),
  reason: z.string().optional(),
  at: timestamp.optional(),
});

const legionClaimLeft = z.object({
  holder: nonEmptyString.optional(),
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
  at: timestamp.optional(),
});

const legionNoReaderNotice = z.object({
  outboxId: z.number().int().positive().optional(),
  queued: z.boolean().optional(),
  attempts: z.number().int().nonnegative().optional(),
  lastError: z.string().optional(),
  nextAt: timestamp.optional(),
  outcome: z.string().optional(),
  deliveredAt: timestamp.optional(),
});

const legionPodReleaseRecords = z.object({
  observations: z
    .array(
      z.object({
        podUid: nonEmptyString.optional(),
        operation: z.string().optional(),
        evidence: z.array(z.string()).optional(),
        observedAt: timestamp.optional(),
        lastReadAt: timestamp.optional(),
        lastEvidence: z.array(z.string()).optional(),
        architectNotice: legionNoReaderNotice.optional(),
        controllerNotice: legionNoReaderNotice.optional(),
      })
    )
    .optional(),
  confirmations: z
    .array(
      z.object({
        id: z.number().int().positive().optional(),
        podUid: nonEmptyString.optional(),
        caller: z
          .object({ kind: z.string().optional(), session: nonEmptyString.optional() })
          .optional(),
        confirmedBy: nonEmptyString.optional(),
        source: nonEmptyString.optional(),
        reason: nonEmptyString.optional(),
        confirmedAt: timestamp.optional(),
        startedRow: z.number().int().nonnegative().optional(),
        turnStart: timestamp.optional(),
        usedAt: timestamp.optional(),
        usedAct: z.string().optional(),
      })
    )
    .optional(),
});

export const LEGION_REVIEW_EVENTS = ["approve", "request_changes", "comment"] as const;

const legionSubmittedReview = z.object({
  repo: nonEmptyString.optional(),
  number: z.number().int().positive().optional(),
  reviewId: z.number().int().positive().optional(),
  event: nonEmptyString.optional(),
  head: nonEmptyString.optional(),
  claim: nonEmptyString.optional(),
  session: z.string().optional(),
  entry: z.number().int().nonnegative().optional(),
  submittedAt: timestamp.optional(),
});

const legionIssue = z.object({
  key: nonEmptyString.optional(),
  generation: z.number().int().nonnegative().optional(),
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
  completionRetroReport: z.boolean().optional(),
  stepRole: stepRole.optional(),
  status: nonEmptyString.optional(),
  tree: issueKey.optional(),
  rank: nonEmptyString.optional(),
  rootRank: nonEmptyString.optional(),
  treeRuns: z.boolean().optional(),
  repo: nonEmptyString.optional(),
  defaultBranch: nonEmptyString.optional(),
  repoBefore: nonEmptyString.optional(),
  repoCorrectedAt: timestamp.optional(),
  repoChangePending: nonEmptyString.optional(),
  repoChangeReason: nonEmptyString.optional(),
  holdReason: z.enum(["escalated", "task-stopped", "children", "plan-sinks"]).optional(),
  heldFrom: z.enum(LEGION_WORKFLOW_PHASES).optional(),
  lingerUntil: timestamp.optional(),
  ancestry: z.array(issueKey).optional(),
  waits: z.array(legionWaitView).optional(),
  submittedReviews: z.array(legionSubmittedReview).optional(),
  architect: legionClaimView.optional(),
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
  memoryDrawnAt: timestamp.optional(),
  phaseEntry: z.number().int().nonnegative().optional(),
  givenEntry: z.number().int().nonnegative().optional(),
  phaseEntryRole: z.string().optional(),
  entryQueuedAt: timestamp.optional(),
  entryConfirmedAt: timestamp.optional(),
  architectStalls: z
    .array(z.enum(["took-nothing", "claim-unreachable", "slow-before-gate"]))
    .optional(),
  treeMovedAt: timestamp.optional(),
  quietHours: z.number().nonnegative().optional(),
  assignments: z.array(legionAssignment).optional(),
  podHold: legionPodHold.optional(),
  closeWait: legionCloseWait.optional(),
  branchRefused: legionBranchRefused.optional(),
  claimLeft: legionClaimLeft.optional(),
  startWaitsForPod: z
    .array(
      z.union([stepRole, z.object({ role: stepRole.optional(), token: nonEmptyString.optional() })])
    )
    .optional(),
  tasks: z.array(legionTaskView).optional(),
  podReleaseRecords: legionPodReleaseRecords.optional(),
  mode: z.enum(["a1", "a2"]).optional(),
  runEpoch: z.number().int().positive().optional(),
  modeEpoch: z.number().int().positive().optional(),
});

const daemonInfo = z.object({
  project: nonEmptyString.optional(),
  schemaVersion: z.number().int().nonnegative().optional(),
  boots: z.number().int().nonnegative().optional(),
  firstBootAt: timestamp.optional(),
  startedAt: timestamp.optional(),
  stateSeq: z.number().int().nonnegative().optional(),
  stateId: z.uuid().optional(),
  stateRun: z.uuid().optional(),
});

const legionContract = z.object({
  daemon: z.number().int().positive().optional(),
  caller: z.number().int().positive().optional(),
});

const legionBlockedIssue = z.object({
  issue: issueKey.optional(),
  blockedBy: z.array(issueKey).optional(),
  cycle: issueKey.optional(),
});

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

const legionHeldIssue = z.object({
  issue: issueKey.optional(),
  reason: z.enum(LEGION_HELD_REASONS).optional(),
  heldBy: z.array(issueKey).optional(),
});

const legionStateCount = z.object({
  count: z.number().int().nonnegative().optional(),
  oldest: timestamp.optional(),
});

const legionSlotsReading = z.object({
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
});

const legionPauseActor = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("controller"), session: nonEmptyString }),
  z.object({ kind: z.literal("operator") }),
]);

export const LegionP0BoundNumber = z.number().int().positive().max(2147483647);

const legionP0Bound = z.object({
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
});

const legionAdmission = z.object({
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
      readAt: timestamp.nullable().optional(),
      unread: z
        .object({ reason: nonEmptyString.optional(), since: timestamp.optional() })
        .nullable()
        .optional(),
    })
    .optional(),
  slots: legionSlotsReading.optional(),
});

const legionControllerLocator = z.object({
  runtime: z.enum(["tmux", "kubernetes"]).optional(),
  external: z.literal(true).optional(),
  sessionId: nonEmptyString.optional(),
  registeredAt: timestamp.optional(),
  pluginContract: z.number().int().nonnegative().optional(),
});

const legionAgentSecretsLoginView = z.object({
  state: z.string().optional(),
});

const legionDispatchCredentialView = z.object({
  session: nonEmptyString.optional(),
  transitionLaunches: z.number().int().nonnegative().optional(),
  lastTransitionLaunchAt: timestamp.nullable().optional(),
  liveLaunchesWithDispatchToken: z.number().int().nonnegative().optional(),
  liveLaunchesComplete: z.boolean().optional(),
});

const legionCapabilityState = z.object({
  name: nonEmptyString.optional(),
  status: z.enum(["present", "unchecked", "withheld", "decided", "open"]).optional(),
  detail: nonEmptyString.optional(),
  decision: nonEmptyString.optional(),
  configLine: nonEmptyString.optional(),
  source: z.enum(["configuration", "boot", "caches"]).optional(),
});

const legionSettings = z.looseObject({
  worker_boot_timeout_seconds: z.number().int().positive().optional(),
  blocker_merge_ends_wait: z.boolean().optional(),
});

const legionCacheView = z.object({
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
});

const legionAppInstallations = z.object({
  implement: z.boolean().optional(),
  review: z.boolean().optional(),
});

const legionLiveRepository = z.object({
  repo: nonEmptyString.optional(),
  servedAs: nonEmptyString.optional(),
  apps: legionAppInstallations.optional(),
  readError: nonEmptyString.optional(),
  cache: legionCacheView.optional(),
});

const legionWebhookAppGap = z.object({
  repo: nonEmptyString.optional(),
  reason: nonEmptyString.optional(),
});

const legionRepositories = z.object({
  live: z.array(legionLiveRepository).optional(),
  withoutWebhookApp: z.array(legionWebhookAppGap).optional(),
  caches: z.array(legionCacheView).optional(),
});

const legionConsumerLag = z.object({
  name: nonEmptyString.optional(),
  waiting: z.number().int().nonnegative().optional(),
  oldestAt: timestamp.nullable().optional(),
  oldestAgeSeconds: z.number().int().nullable().optional(),
  lastHandledAt: timestamp.nullable().optional(),
  stalled: z.boolean().optional(),
  unavailable: nonEmptyString.optional(),
});

const legionReleasedAsk = z.object({
  token: nonEmptyString.optional(),
  role: stepRole.optional(),
  answeredAt: timestamp.optional(),
  bound: z.boolean().optional(),
});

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

const legionReleasedSandbox = z.object({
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
});

const legionReleasedClaim = z.object({
  token: nonEmptyString.optional(),
  issue: issueKey.optional(),
  role: z.union([stepRole, z.literal("controller")]).optional(),
  session: nonEmptyString.optional(),
  ended: z.enum(LEGION_RELEASED_CLAIM_ENDS).optional(),
  bootStarts: z.boolean().optional(),
  detail: nonEmptyString.optional(),
});

export const LegionProjectReleaseRequest = z.strictObject({
  bound: nonEmptyString.optional(),
  dryRun: z.boolean().optional(),
});

export const LegionProjectReleaseResponse = z.object({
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
});

export type LegionProjectRelease = z.output<typeof LegionProjectReleaseResponse>;

const LEGION_INTAKE_GIVE_UP_REASONS = [
  "bound",
  "did not end",
  "retention",
  "undecodable",
  "consumer moved past",
  "gone",
] as const;

const legionIntakeGiveUpCount = z.object({
  name: nonEmptyString,
  open: z.number().int().positive(),
  newestSeq: z.number().int().positive(),
});

const legionIntakeGiveUp = z.object({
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
});

const legionIntakeGiveUps = z.object({
  consumers: z.array(legionIntakeGiveUpCount),
  newest: z.array(legionIntakeGiveUp).optional(),
});

const pauseFields = {
  id: z.number().int().positive(),
  since: timestamp,
  by: legionPauseActor,
  reason: nonEmptyString,
};

const legionPause = z.object({
  ...pauseFields,
  endedAt: timestamp.optional(),
  endedBy: legionPauseActor.optional(),
});

const legionEndedPause = z.object({
  ...pauseFields,
  endedAt: timestamp,
  endedBy: legionPauseActor,
});

const legionPauseStop = z.object({
  claim: nonEmptyString,
  issue: issueKey,
  role: stepRole,
  askedAt: timestamp.optional(),
});

const legionPauseHeldRow = z.object({
  id: z.number().int().positive().optional(),
  kind: nonEmptyString.optional(),
  issue: nonEmptyString.optional(),
  claim: nonEmptyString.optional(),
  waitedSeconds: z.number().int().nonnegative().optional(),
});

const legionPaused = z.object({
  ...pauseFields,
  waitsOn: z.array(legionPauseStop),
  held: z.array(legionPauseHeldRow),
});

export const LegionStateResponse = z.object({
  daemon: daemonInfo.optional(),
  contract: legionContract.optional(),
  admission: legionAdmission.optional(),
  issues: z.record(z.string(), legionIssue),
  pendingStatusWrites: z.array(legionPendingStatusWrite).optional(),
  heldOutboxRows: z.array(legionHeldOutboxRow).optional(),
  strandedClaims: z.array(legionStrandedClaim).optional(),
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
});

export type LegionState = z.output<typeof LegionStateResponse>;
export type LegionIssue = LegionState["issues"][string];

const legionObservedClaim = z.object({
  state: z.enum(LEGION_CLAIM_STATES),
});

const legionObservedIssue = z.object({
  key: nonEmptyString,
  generation: z.number().int().positive().optional(),
  phase: z.enum(LEGION_PHASES),
  stepRole: stepRole.optional(),
  tree: issueKey.optional(),
  slot: z.object({ index: z.number().int().nonnegative() }).optional(),
  waitingOn: legionWaitingOn.optional(),
  architect: legionObservedClaim.optional(),
  workers: z.partialRecord(z.string(), z.object({ claim: legionObservedClaim })).optional(),
});

export const LegionObservedStateResponse = z.object({
  daemon: daemonInfo,
  settings: legionSettings,
  admission: legionAdmission,
  issues: z.record(z.string(), legionObservedIssue),
});

export type LegionObservedState = z.output<typeof LegionObservedStateResponse>;

const LEGION_STATE_FIELDS = [
  "phase",
  "tree",
  "slot",
  "waitingOn",
  "claim",
  "stepRole",
  "generation",
  "designGate",
] as const;

const legionStateFieldValues = {
  phase: z.enum(LEGION_PHASES),
  tree: issueKey,
  slot: z.number().int().nonnegative(),
  waitingOn: legionWaitingOn,
  claim: z.enum(LEGION_CLAIM_STATES),
  stepRole: stepRole,
  generation: z.number().int().positive(),
  designGate: z.enum(["open", "closed"]),
} satisfies Record<(typeof LEGION_STATE_FIELDS)[number], z.ZodType>;

const legionStateValue = z
  .union([
    legionStateFieldValues.phase,
    legionStateFieldValues.tree,
    legionStateFieldValues.slot,
    legionStateFieldValues.waitingOn,
    legionStateFieldValues.claim,
    legionStateFieldValues.stepRole,
    legionStateFieldValues.generation,
    legionStateFieldValues.designGate,
  ])
  .nullable();

const legionStateChange = z
  .object({
    field: z.enum(LEGION_STATE_FIELDS),
    role: stepRole.optional(),
    step: legionDesignStep.optional(),
    old: legionStateValue,
    new: legionStateValue,
  })
  .superRefine((change, ctx) => {
    if ((change.role !== undefined) !== (change.field === "claim")) {
      ctx.addIssue({
        code: "custom",
        path: ["role"],
        message: "a claim change names its role, and a change of any other field names none",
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
  });

const legionStateSeq = z.number().int().positive();

const legionStateEvent = z.discriminatedUnion("kind", [
  z.object({
    seq: legionStateSeq,
    kind: z.literal("change"),
    issue: issueKey,
    changes: z.array(legionStateChange).min(1),
  }),
  z.object({ seq: legionStateSeq, kind: z.literal("admission"), admission: legionAdmission }),
  z.object({
    seq: legionStateSeq,
    kind: z.literal("boot"),
    settings: legionSettings,
    schemaVersion: z.number().int().nonnegative(),
  }),
]);

export const legionStateMessage = z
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
  );

export type LegionStateMessage = z.output<typeof legionStateMessage>;

const workerIdentity = {
  issue: issueKey,
  role: stepRole,
  session: nonEmptyString,
};

export const WORKER_TEXT_SHA256_PATTERN = /^[0-9a-f]{64}$/;
const workerTextSHA256 = z.string().regex(WORKER_TEXT_SHA256_PATTERN);

export const legionWorkerMessage = z.object({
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
});

export type LegionWorkerMessage = z.output<typeof legionWorkerMessage>;

export const LegionIssueRecordResponse = legionIssue;

export const LegionHealthResponse = z.object({
  status: nonEmptyString.optional(),
  project: nonEmptyString,
});

export type LegionHealth = z.output<typeof LegionHealthResponse>;

export const LegionRegisterResponse = z.object({
  claimToken: nonEmptyString,
  tree: nonEmptyString,
  issue: nonEmptyString,
  role: stepRole,
  generation: z.number().int().positive(),
  secret: nonEmptyString,
  promptAgents: z.array(nonEmptyString),
  replaces: nonEmptyString.optional(),
});

export type LegionRegistration = z.output<typeof LegionRegisterResponse>;

export const LegionCapabilityReport = z.strictObject({
  measuredAt: timestamp,
  elapsedMs: z.number().int().nonnegative(),
  rows: z.array(z.strictObject({ name: nonEmptyString, ok: z.boolean(), detail: z.string() })),
});

export type LegionCapabilityReportBody = z.output<typeof LegionCapabilityReport>;
export type LegionCapabilityRow = LegionCapabilityReportBody["rows"][number];

export const LegionReadyRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  generation: z.number().int().positive(),
  capabilities: LegionCapabilityReport.optional(),
});

export type LegionReadyRequestBody = z.output<typeof LegionReadyRequest>;

const turnOutcomeFields = {
  generation: z.number().int().positive(),
  sequence: z.number().int().positive(),
  outcome: z.enum(["clean", "refused"]),
  message: z.string().optional(),
  httpStatus: z.number().int().min(100).max(599).optional(),
  unprompted: z.boolean().optional(),
  code: z.literal("cyber_policy").optional(),
  carried: nonEmptyString.optional(),
};

export const LegionTurnOutcomeAgentRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  ...turnOutcomeFields,
});

export const LegionTurnOutcomeBootRequest = z.strictObject({
  bootToken: nonEmptyString,
  ...turnOutcomeFields,
});

export const LegionTurnOutcomeRequest = z.union([
  LegionTurnOutcomeAgentRequest,
  LegionTurnOutcomeBootRequest,
]);

export type LegionTurnOutcomeRequestBody = z.output<typeof LegionTurnOutcomeRequest>;

export const LegionTurnOutcomeResponse = z.object({
  refusedRun: z.number().int().nonnegative(),
  failed: z.boolean(),
});

export type LegionTurnOutcome = z.output<typeof LegionTurnOutcomeResponse>;

export const LegionReadyForUpdateRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  generation: z.number().int().positive(),
  round: nonEmptyString,
  head: z.string().optional(),
});

export type LegionReadyForUpdateRequestBody = z.output<typeof LegionReadyForUpdateRequest>;

export const LegionSessionActivity = z.strictObject({
  at: timestamp,
  backgroundWork: z.strictObject({ running: z.boolean(), kinds: z.array(nonEmptyString) }),
  phase: z.strictObject({ nextReminderAt: timestamp.nullable() }),
});

export type LegionSessionActivityBody = z.output<typeof LegionSessionActivity>;

export const LegionActivityRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  activity: LegionSessionActivity,
});

export type LegionActivityRequestBody = z.output<typeof LegionActivityRequest>;

export const LegionOwedRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
});

export type LegionOwedRequestBody = z.output<typeof LegionOwedRequest>;

export const LegionWaitRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  waitingOn: z.string(),
  wakeAt: LegionInstant,
  waitId: nonEmptyString.optional(),
  endsOn: z.array(nonEmptyString).optional(),
});

export const LegionWaitResponse = z.object({ wait: legionWaitView });

export const LegionWaitNewsRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  waitId: nonEmptyString,
  deliveryKey: nonEmptyString.optional(),
});

export const LegionWaitNewsResponse = z.object({
  ended: z.boolean(),
  updateAsk: z.boolean().optional(),
});

export type LegionWaitNews = z.output<typeof LegionWaitNewsResponse>;

export const LegionOwedResponse = z
  .object({
    owes: z.boolean(),
    work: z.string(),
    architect: nonEmptyString.optional(),
    wait: legionWaitView.optional(),
  })
  .refine((body) => body.owes === (body.work !== ""), {
    message: "work names the owed work exactly when owes is true",
  });

export type LegionOwed = z.output<typeof LegionOwedResponse>;

export const LegionClaimTaskRequest = z.strictObject({
  claimToken: nonEmptyString,
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  forget: nonEmptyString.optional(),
  carried: nonEmptyString.optional(),
});

export type LegionClaimTaskRequestBody = z.output<typeof LegionClaimTaskRequest>;

export const LegionClaimTaskResponse = z
  .object({
    task: z.string(),
    deliveryId: nonEmptyString.optional(),
  })
  .refine((body) => body.deliveryId === undefined || body.task !== "", {
    message:
      "deliveryId names the pending delivery a task is, so it never stands beside an empty task",
  });

export type LegionClaimTask = z.output<typeof LegionClaimTaskResponse>;

const legionRuntimeHandleEvidence = z.object({
  start_commit: nonEmptyString.nullable(),
  end_commit: nonEmptyString.nullable(),
  link: nonEmptyString.nullable(),
  pull_requests: z.array(
    z.object({ repo: nonEmptyString, number: z.number().int().positive(), head: nonEmptyString })
  ),
});

export const LegionRuntimeHandleResponse = z.object({
  runtime_handle: nonEmptyString,
  issue_key: issueKey,
  request_id: nonEmptyString,
  run_epoch: z.number().int().positive(),
  mode_epoch: z.number().int().positive(),
  task_id: nonEmptyString,
  role: nonEmptyString,
  model: nonEmptyString.nullable(),
  work_label: z.string(),
  agent_key: nonEmptyString.nullable(),
  brief: z.string(),
  checkout: z.object({
    repo: nonEmptyString,
    ref: nonEmptyString,
    commit: nonEmptyString.nullable(),
    base: nonEmptyString.nullable(),
  }),
  inputs: z.array(
    z.object({
      handoff_id: nonEmptyString,
      phase: nonEmptyString,
      request_id: nonEmptyString,
      attempt: nonEmptyString,
      outcome: z.enum(["pass", "fail", "done"]),
      author: nonEmptyString,
      recorded_at: LegionInstant,
      credited: z.boolean(),
      obligation_id: nonEmptyString.nullable(),
      evidence: legionRuntimeHandleEvidence,
    })
  ),
});

export type LegionRuntimeHandle = z.output<typeof LegionRuntimeHandleResponse>;

const legionReleaseRecord = z.object({
  id: z.number().int().positive(),
  issue: issueKey,
  generation: z.number().int().nonnegative().optional(),
  roles: z.array(nonEmptyString),
  at: timestamp,
  bundleBytes: z.number().int().nonnegative().optional(),
});

const legionResumeRecord = z.object({
  id: z.number().int().positive().optional(),
  release: z.number().int().nonnegative(),
  issue: issueKey,
  role: nonEmptyString.optional(),
  kind: nonEmptyString,
  at: timestamp,
  podReadyAt: timestamp.optional(),
  firstTurnAt: timestamp.optional(),
  stuck: z.boolean().optional(),
  pause: z.number().int().positive().optional(),
});

const legionHoldRecord = z.object({
  id: z.number().int().positive().optional(),
  issue: issueKey.optional(),
  reason: nonEmptyString,
  detail: nonEmptyString.optional(),
  firstAt: timestamp.optional(),
  at: timestamp.optional(),
  passes: z.number().int().positive().optional(),
});

export const LegionReleaseRecordsRequest = z.strictObject({
  claimToken: nonEmptyString,
  secret: nonEmptyString,
  since: LegionInstant,
});

export type LegionReleaseRecordsRequestBody = z.output<typeof LegionReleaseRecordsRequest>;

export const LegionReleaseRecordsResponse = z.object({
  releases: z.array(legionReleaseRecord),
  resumes: z.array(legionResumeRecord),
  holds: z.array(legionHoldRecord),
});

export type LegionReleaseRecords = z.output<typeof LegionReleaseRecordsResponse>;

const legionWatchedWorkflow = z.object({
  owner: nonEmptyString,
  repo: nonEmptyString,
  workflow: nonEmptyString,
  events: z.array(nonEmptyString).min(1),
});

const legionRepositorySkillFile = z.object({
  path: nonEmptyString,
  content: z.string(),
  executable: z.boolean().optional(),
});

export const LegionControllerRegisterResponse = z.object({
  claimToken: nonEmptyString,
  role: z.literal("controller").optional(),
  generation: z.number().int().positive(),
  secret: nonEmptyString,
  replaces: nonEmptyString.optional(),
  watchedWorkflows: z.array(legionWatchedWorkflow.partial()).optional(),
  repositorySkills: z.array(legionRepositorySkillFile).optional(),
});

export type LegionControllerRegistration = z.output<typeof LegionControllerRegisterResponse>;

export const LegionControllerSecretResponse = z.object({
  secret: nonEmptyString,
  roleProfile: z.enum(["legacy", "rebuilt"]).optional(),
  repositoryRole: z.string().optional(),
  repositorySkills: z.array(legionRepositorySkillFile).optional(),
  designGateSteps: z.array(legionDesignStep),
  watchedWorkflows: z.array(legionWatchedWorkflow),
});

export const LegionControllerCredentialResponse = z.object({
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
});

export const LegionErrorResponse = z.object({
  error: nonEmptyString,
  code: nonEmptyString.optional(),
});

const legionDeliveryView = z.object({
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
});

const legionSuspendedBy = z.enum([
  "unknown",
  "operator",
  "controller",
  "daemon",
  "exit",
  "released",
  "project_release",
]);

export const LegionAgentActionResponse = z.object({
  state: z.enum(LEGION_CLAIM_STATES).optional(),
  claim: nonEmptyString.optional(),
  suspendedBy: legionSuspendedBy.optional(),
  suspensionHeld: z.literal(true).optional(),
  suspensionHeldBy: legionSuspendedBy.optional(),
  phaseNotRestarted: z.string().optional(),
});

export const LegionPodUpdateRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
});

export const LegionPodUpdateResponse = z.object({
  round: nonEmptyString.optional(),
  reasons: z.string().optional(),
  opened: z.boolean().optional(),
});

export const LEGION_POD_RELEASE_WARNING_HEADER = "Legion-Pod-Release-Warning";

export const LegionControllerNoticeRequest = z.strictObject({
  grantId: nonEmptyString,
  key: nonEmptyString,
});

export const LegionControllerNoticeResponse = z.object({
  issue: nonEmptyString,
  notice: z.record(z.string(), z.unknown()),
});

export const LegionPodReleaseConfirmationRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  podUid: nonEmptyString,
  reason: nonEmptyString,
  confirmedBy: nonEmptyString,
  source: nonEmptyString,
});

export const LegionPodReleaseRecordsResponse = legionPodReleaseRecords;

export const LegionOperatorClaimResponse = z.object({
  token: nonEmptyString,
  tree: nonEmptyString,
  issue: nonEmptyString,
  role: stepRole,
  generation: z.number().int().nonnegative(),
  state: z.enum(LEGION_CLAIM_STATES),
  session: z.string(),
  sessionFile: z.string(),
  forgottenSession: nonEmptyString.optional(),
  forgottenSessionFile: nonEmptyString.optional(),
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
  suspendedBy: legionSuspendedBy.optional(),
  suspensionHeld: z.literal(true).optional(),
  suspensionHeldBy: legionSuspendedBy.optional(),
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
});

export type LegionOperatorClaim = z.output<typeof LegionOperatorClaimResponse>;

const legionPodUpdateRounds = z.object({
  swept: z.boolean(),
  max_open_rounds: z.number().int().nullable(),
  rounds_per_minute: z.number().int().nullable(),
  in_round: z.array(nonEmptyString),
  waiting_on_max_open_rounds: z.array(nonEmptyString),
  waiting_on_rounds_per_minute: z.array(nonEmptyString),
});

export const LegionOperatorClaimsResponse = z.object({
  claims: z.array(LegionOperatorClaimResponse),
  pod_update_rounds: legionPodUpdateRounds,
  next: nonEmptyString.optional(),
});

export const LegionGrantResponse = z.object({
  grantId: nonEmptyString,
  expiresAt: timestamp.optional(),
});
export type LegionGrant = z.output<typeof LegionGrantResponse>;

export const LegionEmptyResponse = z.object({});
export const LegionHandoffCompleteResponse = z.object({});
export const LegionWaveReleaseResponse = z.object({
  released: z.array(nonEmptyString).optional(),
  started: z.array(issueKey).optional(),
  held: z.array(legionBlockedIssue).optional(),
});

const legionAnsweredPause = z.object({
  id: z.number().int().positive().optional(),
  since: timestamp.optional(),
  by: legionPauseActor.optional(),
  reason: nonEmptyString.optional(),
  endedAt: timestamp.optional(),
  endedBy: legionPauseActor.optional(),
});

export const LegionPlanRegisterResponse = z.object({
  plan: z
    .object({
      version: z.number().int().positive().optional(),
      added: z.array(nonEmptyString).optional(),
      tasks: z
        .array(
          z.object({
            id: nonEmptyString.optional(),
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
});
export const LegionProjectPauseResponse = z.object({
  pause: legionAnsweredPause.optional(),
});

export const LegionProjectResumeResponse = z.object({
  pause: legionAnsweredPause.optional(),
  released: z.number().int().nonnegative().optional(),
});

export const LegionP0BoundResponse = legionP0Bound;

const legionPauseHeldPod = z.object({
  issue: issueKey,
  pause: z.number().int().positive(),
  heldAt: timestamp,
  claims: z.array(nonEmptyString),
});

export const LegionPauseFailureResponse = z.object({
  code: nonEmptyString,
  error: nonEmptyString,
  setting: nonEmptyString.optional(),
  pause: legionPause.optional(),
  lastPause: legionEndedPause.optional(),
  heldPods: z.array(legionPauseHeldPod).optional(),
});

const LEGION_INTAKE_REPLAY_OUTCOMES = ["applied", "already applied", "no fact", "failed"] as const;

export const LegionIntakeReplayResponse = z.object({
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
});

export type LegionIntakeReplay = z.output<typeof LegionIntakeReplayResponse>;

export const LegionIntakeDiscardResponse = z.object({
  discarded: z.array(z.number().int().positive()).optional(),
});

export type LegionIntakeDiscard = z.output<typeof LegionIntakeDiscardResponse>;

export const LegionGrantRequest = z.strictObject({
  sessionId: nonEmptyString,
  secret: nonEmptyString,
  tree: nonEmptyString,
  issue: nonEmptyString,
});

export const LegionControllerGrantRequest = z.strictObject({
  sessionId: nonEmptyString,
  secret: nonEmptyString,
});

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

const legionPlanReason = legionPlanReasonRules(z.string(), {
  blank: "planReason says why",
  long: `planReason holds at most ${LEGION_PLAN_REASON_MAX} characters`,
});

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

export const LegionHandoffCompleteRequest = z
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
    mergedPullRequest: z
      .strictObject({
        repo: nonEmptyString,
        number: z.number().int().positive(),
        mergeCommit: z.string().regex(COMMIT_ID_PATTERN),
      })
      .optional(),
  })
  .refine(
    (request) => legionPlanRatingLoneField(request.planRating, request.planReason) === undefined,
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
  .refine(
    (request) =>
      request.mergedPullRequest === undefined ||
      (request.commit !== undefined &&
        COMMIT_ID_PATTERN.test(request.commit) &&
        request.verdict === "" &&
        request.report === undefined &&
        request.checkOpenedAt === undefined &&
        request.wakeAt === undefined &&
        request.planRating === undefined &&
        request.failedTasks === undefined),
    { message: "a merge report names the pull request, its head and its merge commit alone" }
  );

export function legionReviewBodyMissing(event: string, body: string | undefined): boolean {
  return event !== "approve" && goBlankPattern.test(body ?? "");
}

export const LegionReviewSubmitRequest = z
  .strictObject({
    grantId: nonEmptyString,
    event: z.enum(LEGION_REVIEW_EVENTS),
    head: z
      .string()
      .regex(/^[0-9a-f]{40}$/)
      .optional(),
    body: z.string(),
    comments: z
      .array(
        z.strictObject({
          path: nonEmptyString,
          line: z.number().int().positive(),
          side: z.enum(["LEFT", "RIGHT"]).optional(),
          body: nonEmptyString,
        })
      )
      .optional(),
    pullRequest: z
      .strictObject({ repo: nonEmptyString, number: z.number().int().positive() })
      .optional(),
  })
  .refine((request) => !legionReviewBodyMissing(request.event, request.body), {
    message: "body is required for request_changes and comment",
  });

export const LegionReviewSubmitResponse = z.object({
  reviewId: z.number().int().positive().optional(),
  head: nonEmptyString.optional(),
});

export const LegionIssueStatusRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  status: z.enum(["todo", "backlog", "icebox"]),
  expectedSequence: z.number().int().positive(),
});

export const LegionProjectPauseRequest = z.strictObject({
  grantId: nonEmptyString,
  reason: nonEmptyString,
});

export const LegionProjectResumeRequest = z.strictObject({
  grantId: nonEmptyString,
});

export const LegionProjectP0BoundRequest = z.union([
  z.strictObject({
    grantId: nonEmptyString,
    bound: LegionP0BoundNumber,
    reason: nonEmptyString,
  }),
  z.strictObject({ grantId: nonEmptyString, unbounded: z.literal(true), reason: nonEmptyString }),
]);

export const LegionProjectP0BoundClearRequest = z.strictObject({
  grantId: nonEmptyString,
  reason: nonEmptyString,
});

const oneGiveUp = { giveUp: z.number().int().positive() };
const giveUpsThroughSeq = {
  consumer: nonEmptyString,
  throughSeq: z.number().int().positive(),
};

export const LegionIntakeReplayRequest = z.union([
  z.strictObject({ grantId: nonEmptyString, ...oneGiveUp }),
  z.strictObject({ grantId: nonEmptyString, ...giveUpsThroughSeq }),
]);

export type LegionIntakeReplayRequestBody = z.output<typeof LegionIntakeReplayRequest>;

export const LegionIntakeDiscardRequest = z.union([
  z.strictObject({ grantId: nonEmptyString, ...oneGiveUp, reason: nonEmptyString }),
  z.strictObject({ grantId: nonEmptyString, ...giveUpsThroughSeq, reason: nonEmptyString }),
]);

export type LegionIntakeDiscardRequestBody = z.output<typeof LegionIntakeDiscardRequest>;

export const LegionOperatorProjectPauseRequest = z.strictObject({
  reason: nonEmptyString,
});

export const LegionOperatorProjectP0BoundRequest = z.union([
  z.strictObject({ bound: LegionP0BoundNumber, reason: nonEmptyString }),
  z.strictObject({ unbounded: z.literal(true), reason: nonEmptyString }),
]);
export const LegionOperatorProjectP0BoundClearRequest = z.strictObject({
  reason: nonEmptyString,
});

export const LegionOperatorPodReleaseConfirmationRequest = z.strictObject({
  issue: nonEmptyString,
  podUid: nonEmptyString,
  reason: nonEmptyString,
  confirmedBy: nonEmptyString.optional(),
  source: nonEmptyString.optional(),
});

export const LegionGateRegisterRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  artifactId: z.uuid(),
  version: z.number().int().positive(),
  step: legionDesignStep.optional(),
  basisArtifactId: z.uuid().optional(),
  basisVersion: z.number().int().positive().optional(),
  reason: nonEmptyString.optional(),
});

export const LegionWaveReleaseRequest = z.strictObject({
  grantId: nonEmptyString,
  issues: z.array(nonEmptyString),
});

export const LegionPhaseBackwardRequest = z.strictObject({
  grantId: nonEmptyString,
  to: z.enum(LEGION_PHASE_BACKWARD_TARGETS),
  reason: nonEmptyString,
  issue: nonEmptyString.optional(),
  returnTo: z.number().int().positive().optional(),
  task: nonEmptyString.optional(),
});

export const LegionEscalateRequest = z.strictObject({
  grantId: nonEmptyString,
  requestId: z.uuid(),
  reason: nonEmptyString,
});

export const LegionStallStoppedRequest = z.strictObject({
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
});

export const LegionSignOffRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  task: nonEmptyString.optional(),
});

export const LegionRootCloseRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  reason: nonEmptyString,
});

export const LegionChildRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
});

export const LegionReviewAssignRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  repo: nonEmptyString,
  pullRequest: z.number().int().positive(),
  head: z.string().regex(/^[0-9a-f]{40}$/),
});

export const LegionPlanRegisterRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  artifactId: z.uuid(),
  version: z.number().int().positive(),
});

export const LegionTaskStopRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  task: nonEmptyString,
});

export const LegionDefectReportRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  defect: nonEmptyString,
  head: nonEmptyString,
  check: nonEmptyString.optional(),
});

export const LegionDefectReportResponse = z.object({
  defect: nonEmptyString.optional(),
  state: nonEmptyString.optional(),
  nextChange: z.number().int().positive().optional(),
});

export const LegionDefectWithdrawRequest = z.strictObject({
  grantId: nonEmptyString,
  issue: nonEmptyString,
  defect: nonEmptyString,
  reason: nonEmptyString,
});

export const LegionDefectWithdrawResponse = z.object({
  defect: nonEmptyString.optional(),
  state: nonEmptyString.optional(),
});
const ISSUE_RECORD_READS = [
  "phase",
  "completionPhase",
  "completionRetroReport",
  "waits[].id",
  "tasks",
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
  LegionErrorResponse: ["error", "code"],
  LegionReleaseRecordsResponse: [
    "releases",
    "releases[].id",
    "releases[].issue",
    "releases[].roles",
    "releases[].at",
    "resumes",
    "resumes[].release",
    "resumes[].issue",
    "resumes[].at",
    "resumes[].kind",
    "resumes[].firstTurnAt",
    "resumes[].pause",
    "holds",
    "holds[].reason",
  ],
  LegionWaveReleaseResponse: ["held[].issue"],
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
  LegionOwedResponse: ["owes", "work", "architect", "wait", "wait.id", "wait.wakeAt"],
  LegionClaimTaskResponse: ["task", "deliveryId"],
  LegionWaitResponse: ["wait", "wait.id", "wait.wakeAt"],
  LegionWaitNewsResponse: ["ended", "updateAsk"],
};
