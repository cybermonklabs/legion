import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { z } from "zod";
import {
  type ContractRecords,
  composeEntries,
  type DaemonApiRecords,
  daemonApiRecords,
  entryFixtures,
} from "./daemon-api-records";
import { DISPATCH_HANDOFF_BODY_MAX } from "./dispatch-tools";
import { EnvelopeSchema } from "./envelope";
import * as legionApi from "./legion-api";
import {
  LEGION_FAILURE_CAUSES,
  LEGION_PROJECT_RELEASE_ENDERS,
  LEGION_RELEASE_OUTCOMES,
  LEGION_RELEASED_CLAIM_ENDS,
  LegionActivityRequest,
  LegionAgentActionResponse,
  LegionCapabilityReport,
  LegionCheckRescheduleResponse,
  LegionClaimRequest,
  LegionClaimTaskRequest,
  LegionClaimTaskResponse,
  LegionCompactResponse,
  LegionControllerCredentialResponse,
  LegionControllerGrantRequest,
  LegionControllerNoticeRequest,
  LegionControllerNoticeResponse,
  LegionControllerRegisterResponse,
  LegionControllerSecretResponse,
  LegionDefectReportRequest,
  LegionDefectReportResponse,
  LegionDefectWithdrawRequest,
  LegionDefectWithdrawResponse,
  LegionEmptyResponse,
  LegionErrorResponse,
  LegionEscalateRequest,
  LegionFreshSessionResponse,
  LegionGateRegisterRequest,
  LegionGrantRequest,
  LegionGrantResponse,
  LegionHandoffCompleteRequest,
  LegionHandoffCompleteResponse,
  LegionHealthResponse,
  LegionInstant,
  LegionIntakeDiscardRequest,
  LegionIntakeDiscardResponse,
  LegionIntakeReplayRequest,
  LegionIntakeReplayResponse,
  LegionIssueRecordResponse,
  LegionObservedStateResponse,
  LegionOperatorClaimResponse,
  LegionOperatorClaimsResponse,
  LegionOperatorPodReleaseConfirmationRequest,
  LegionOperatorProjectP0BoundRequest,
  LegionOperatorProjectPauseRequest,
  LegionOwedRequest,
  LegionOwedResponse,
  LegionP0BoundResponse,
  LegionPauseFailureResponse,
  LegionPhaseBackwardRequest,
  LegionPlanRegisterRequest,
  LegionPlanRegisterResponse,
  LegionPodReleaseConfirmationRequest,
  LegionPodReleaseRecordsResponse,
  LegionPodUpdateRequest,
  LegionPodUpdateResponse,
  LegionProjectP0BoundRequest,
  LegionProjectPauseRequest,
  LegionProjectPauseResponse,
  LegionProjectReleaseResponse,
  LegionProjectResumeRequest,
  LegionProjectResumeResponse,
  LegionReadyForUpdateRequest,
  LegionReadyRequest,
  LegionRegisterResponse,
  LegionRepositoryVisibilityResponse,
  LegionReviewAssignRequest,
  LegionReviewSubmitRequest,
  LegionReviewSubmitResponse,
  LegionRootCloseRequest,
  LegionSessionActivity,
  LegionSignOffRequest,
  LegionStallStoppedRequest,
  LegionStateResponse,
  LegionTaskStopRequest,
  LegionTaskTakeResponse,
  LegionTurnOutcomeResponse,
  LegionWaitNewsResponse,
  LegionWaitResponse,
  legionStateMessage,
  legionWorkerMessage,
} from "./legion-api";
import { LEGION_ROLES } from "./legion-roles";
import { PlanRatingCases } from "./plan-rating-cases";

test("the daemon contract exports no schemas for Dispatch status writes", () => {
  expect(legionApi).toHaveProperty("LegionPodUpdateRequest");
  const retired = [
    "LegionIssueStatusRequest",
    "LegionChildRequest",
    "LegionWaveReleaseRequest",
    "LegionWaveReleaseResponse",
  ];
  expect(retired.filter((name) => Object.hasOwn(legionApi, name))).toEqual([]);
});

test("a look's report names its check and carries no step's record or commit", () => {
  const report = {
    grantId: "grant",
    summary: "looked",
    verdict: "pending",
    checkOpenedAt: "2026-10-19T06:00:00.123456Z",
    wakeAt: "2026-10-19T09:00:00Z",
  };
  expect(LegionHandoffCompleteRequest.parse(report)).toEqual(report);
  for (const fields of [{ commit: "c0ffee" }, { report: '{"head":"c0ffee"}' }]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...report, ...fields }).success).toBeFalse();
  }
});

test("a look's report gives its look id, and only a report naming its check gives one", () => {
  const report = {
    grantId: "grant",
    summary: "looked",
    verdict: "pass",
    checkOpenedAt: "2026-10-19T06:00:00.123456Z",
    lookId: "AW4FVNJMOMMYLHJQ7XVPHX5RIA",
  };
  expect(LegionHandoffCompleteRequest.parse(report)).toEqual(report);
  const { lookId: _, ...withoutLookId } = report;
  expect(LegionHandoffCompleteRequest.parse(withoutLookId)).toEqual(withoutLookId);
  expect(LegionHandoffCompleteRequest.safeParse({ ...report, lookId: "" }).success).toBeFalse();
  const { checkOpenedAt: __, ...completion } = report;
  const refused = LegionHandoffCompleteRequest.safeParse(completion);
  expect(refused.error?.issues.map((issue) => issue.message)).toEqual([
    "lookId is carried only by a report naming checkOpenedAt",
  ]);
});

test("a completion carries its handoff report as the text of one JSON object within the cap, and names no record", () => {
  const head = "a".repeat(40);
  const completion = {
    grantId: "grant",
    summary: "Done.",
    verdict: "",
    commit: head,
    report: JSON.stringify({ head, note: "The next role reads this." }),
  };
  expect(LegionHandoffCompleteRequest.parse(completion)).toEqual(completion);
  for (const fields of [{ handoffId: "6f1d2c3b" }, { handoffVersion: 2 }]) {
    expect(
      LegionHandoffCompleteRequest.safeParse({ ...completion, ...fields }).success
    ).toBeFalse();
  }
  for (const report of ["", "[1]", '"text"', "null", "{not json", "{} {}"]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...completion, report }).success).toBeFalse();
  }
  const filler = "é".repeat((DISPATCH_HANDOFF_BODY_MAX - '{"a":""}'.length) / 2);
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, report: `{"a":"${filler}"}` }).success
  ).toBeTrue();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, report: `{"a":"${filler}x"}` }).success
  ).toBeFalse();
});

test("a review submission names its event, a body for every event but approve, its inline comments and the pull request it is of", () => {
  const approve = { grantId: "grant", event: "approve", body: "" } as const;
  expect(LegionReviewSubmitRequest.parse(approve)).toEqual(approve);
  const changes = {
    grantId: "grant",
    event: "request_changes" as const,
    body: "The test misses the empty case.",
    head: "b".repeat(40),
    comments: [
      { path: "src/a.ts", line: 3, side: "RIGHT" as const, body: "This branch never runs." },
      { path: "src/b.ts", line: 1, body: "Name the case." },
    ],
    pullRequest: { repo: "acme/widgets", number: 1247 },
  };
  expect(LegionReviewSubmitRequest.parse(changes)).toEqual(changes);
  const sha256 = { ...changes, head: "b".repeat(64) };
  expect(LegionReviewSubmitRequest.parse(sha256)).toEqual(sha256);
  const refused = [
    { ...approve, event: "dismiss" },
    { ...changes, body: " \t\n" },
    { ...changes, event: "comment", body: "" },
    { ...changes, comments: [{ path: "src/a.ts", line: 0, body: "x" }] },
    { ...changes, comments: [{ path: "src/a.ts", line: 3, side: "MIDDLE", body: "x" }] },
    { ...changes, comments: [{ line: 3, body: "x" }] },
    { ...changes, comments: [{ path: "src/a.ts", line: 3, body: "x", position: 4 }] },
    { ...changes, pullRequest: { repo: "acme/widgets" } },
    { ...changes, pullRequest: { repo: "acme/widgets", number: 0 } },
    { ...changes, head: "b".repeat(63) },
    { ...changes, head: "B".repeat(64) },
    { ...approve, footer: "<!-- legion: {} -->" },
  ];
  for (const body of refused) {
    expect(LegionReviewSubmitRequest.safeParse(body).success, JSON.stringify(body)).toBeFalse();
  }
  const answer = { reviewId: 3021984, head: "b".repeat(40) };
  expect(LegionReviewSubmitResponse.parse(answer)).toEqual(answer);
});

const fixtureDir = path.join(import.meta.dir, "..", "fixtures", "daemon-api");

const stateEventsGolden = z.strictObject({
  steps: z
    .array(
      z.strictObject({
        name: z.string().min(1),
        messages: z.array(EnvelopeSchema).min(1),
        state: LegionStateResponse,
      })
    )
    .min(1),
});

const nonEmptyAt152 = z.string().min(1);
const timestampAt152 = z.iso.datetime({ offset: true });
const cacheViewAt152 = z.object({
  repo: nonEmptyAt152,
  sandbox: nonEmptyAt152,
  state: z.enum(["starting", "cloning", "ready", "failing", "refused"]),
  reason: nonEmptyAt152.optional(),
  ready: z.boolean(),
  address: nonEmptyAt152.optional(),
  head: nonEmptyAt152.optional(),
  lastFetchAt: timestampAt152.optional(),
  bytes: z.number().int().positive().optional(),
  healthError: nonEmptyAt152.optional(),
  retainedUntil: timestampAt152.optional(),
});
const appInstallationsAt152 = z.object({ implement: z.boolean(), review: z.boolean() });
const repositoriesAt152 = z.object({
  owners: z.array(nonEmptyAt152),
  mapped: z.array(
    z.object({
      repo: nonEmptyAt152,
      default: z.boolean(),
      apps: appInstallationsAt152.optional(),
      cache: cacheViewAt152.optional(),
    })
  ),
  refused: z.array(
    z.object({
      repo: nonEmptyAt152,
      reason: nonEmptyAt152,
      apps: appInstallationsAt152.optional(),
    })
  ),
  withoutWebhookApp: z.array(z.object({ repo: nonEmptyAt152, reason: nonEmptyAt152 })),
  caches: z.array(cacheViewAt152),
});

const stateWithRepositoriesAt152 = LegionStateResponse.extend({
  repositories: repositoriesAt152,
  strandedClaims: z.tuple([]),
});

const CLAIM_SECRET = fixtureSecret("claim");

const schemas: Record<string, z.ZodType> = {
  "worker-events.json": legionWorkerMessage,
  "state.json": LegionStateResponse,
  "state-tasks.json": LegionStateResponse,
  "state-stage3.json": LegionStateResponse,
  "state-operator-claim.json": LegionStateResponse,
  "state-paused.json": LegionStateResponse,
  "state-last-pause.json": LegionStateResponse,
  "state-controller-claim.json": LegionStateResponse,
  "state-events.json": stateEventsGolden,
  "state-narrowed-repositories.json": stateWithRepositoriesAt152,
  "issue-record.json": LegionIssueRecordResponse,
  "issue-task-record.json": LegionIssueRecordResponse,
  "task-dirs.json": z.object({
    cases: z.array(
      z.object({
        name: z.string(),
        workspace: z.string(),
        branch: z.string(),
        dir: z.string().optional(),
        refused: z.boolean().optional(),
      })
    ),
  }),
  "health.json": LegionHealthResponse,
  "observed-state.json": LegionObservedStateResponse,
  "register.json": LegionRegisterResponse,
  "ready.json": LegionReadyRequest,
  "ready-for-update.json": LegionReadyForUpdateRequest,
  "turn-outcome.json": LegionTurnOutcomeResponse,
  "owed.json": LegionOwedResponse,
  "owed-work-id.json": LegionOwedResponse,
  "claim-task.json": LegionClaimTaskResponse,
  "wait.json": LegionWaitResponse,
  "wait-news.json": LegionWaitNewsResponse,
  "repository-visibility.json": LegionRepositoryVisibilityResponse,
  "register-controller.json": LegionControllerRegisterResponse,
  "controller-notice.json": LegionControllerNoticeResponse,
  "controller-secret.json": LegionControllerSecretResponse,
  "controller-github-credential.json": LegionControllerCredentialResponse,
  "error.json": LegionErrorResponse,
  "stale-plugin-refusals.json": z.strictObject({
    stale: LegionErrorResponse,
    unrecorded: LegionErrorResponse,
  }),
  "operator-claim.json": LegionOperatorClaimResponse,
  "operator-failed-claim.json": LegionOperatorClaimResponse,
  "operator-claims.json": LegionOperatorClaimsResponse,
  "project-release.json": LegionProjectReleaseResponse,
  "operator-claims-page.json": LegionOperatorClaimsResponse,
  "grant.json": LegionGrantResponse,
  "handoff-complete.json": LegionHandoffCompleteResponse,
  "review-submit.json": LegionReviewSubmitResponse,
  "fresh-session.json": LegionFreshSessionResponse,
  "compact.json": LegionCompactResponse,
  "agent-stop.json": LegionAgentActionResponse,
  "agent-retry.json": LegionAgentActionResponse,
  "issue-pod-update.json": LegionPodUpdateResponse,
  "gate-register.json": LegionEmptyResponse,
  "phase-backward.json": LegionEmptyResponse,
  "signoff.json": LegionEmptyResponse,
  "root-close.json": LegionEmptyResponse,
  "review-assign.json": LegionEmptyResponse,
  "plan-register.json": LegionPlanRegisterResponse,
  "plan-register-cancellations-request.json": legionApi.LegionPlanRegisterRequest,
  "task-stop.json": LegionEmptyResponse,
  "project-pause.json": LegionProjectPauseResponse,
  "project-resume.json": LegionProjectResumeResponse,
  "project-pause-reason-required.json": LegionErrorResponse,
  "project-pause-no-workflow.json": LegionPauseFailureResponse,
  "project-pause-refused.json": LegionPauseFailureResponse,
  "project-paused.json": LegionPauseFailureResponse,
  "project-resume-refused.json": LegionPauseFailureResponse,
  "project-pause-releasing.json": LegionPauseFailureResponse,
  "project-release-paused.json": LegionPauseFailureResponse,
  "p0-bound.json": LegionP0BoundResponse,
  "p0-bound-none.json": LegionP0BoundResponse,
  "p0-bound-clear.json": LegionP0BoundResponse,
  "intake-replay.json": LegionIntakeReplayResponse,
  "intake-discard.json": LegionIntakeDiscardResponse,
  "defect-report.json": LegionDefectReportResponse,
  "defect-withdraw.json": LegionDefectWithdrawResponse,
  "pod-release-confirmation.json": LegionPodReleaseRecordsResponse,
  "released-contracts.json": z.array(z.number().int().positive()).min(1),
  "stall-defaults.json": z.strictObject({
    callGraceMs: z.number().int().positive(),
    callBoundMs: z.number().int().positive(),
    stepMs: z.number().int().positive(),
    declaredDeadlineMostMs: z.number().int().positive(),
    callBoundMsByRole: z.record(
      z.enum([...LEGION_ROLES, "controller"]),
      z.number().int().nonnegative()
    ),
  }),
  "claim-first-turn-bound.json": z.strictObject({
    claimFirstTurnBoundMs: z.number().int().nonnegative(),
  }),
  "answers.json": z.array(
    z.strictObject({
      id: z.string().min(1),
      routes: z.array(z.string().min(1)),
      since: z.number().int().positive(),
      noBody: z.boolean(),
      typedSettings: z
        .array(
          z.strictObject({
            key: z.string().min(1),
            since: z.number().int().positive(),
            until: z.number().int().positive().optional(),
          })
        )
        .optional(),
    })
  ),
  "enumerated-fields.json": z.array(
    z.strictObject({
      answer: z.string().min(1),
      keyPath: z.string().min(1),
      values: z.array(
        z.strictObject({ value: z.string().min(1), since: z.number().int().positive() })
      ),
      openFrom: z.number().int().positive().optional(),
    })
  ),
  "contract-shapes.json": z.array(
    z.strictObject({
      contract: z.number().int().positive(),
      answer: z.string().min(1),
      noBody: z.boolean(),
      keyPaths: z.array(z.string().min(1)),
      domains: z.record(z.string().min(1), z.array(z.string().min(1))),
    })
  ),
  "request-shapes.json": z.array(
    z.strictObject({
      contract: z.number().int().positive(),
      route: z.string().min(1),
      fieldPaths: z.array(z.string().min(1)),
    })
  ),
  "failure-causes.json": z.strictObject({ causes: z.array(z.enum(LEGION_FAILURE_CAUSES)) }),
  "project-release-words.json": z.strictObject({
    outcomes: z.array(z.enum(LEGION_RELEASE_OUTCOMES)),
    endedBy: z.array(z.enum(LEGION_PROJECT_RELEASE_ENDERS)),
    ended: z.array(z.enum(LEGION_RELEASED_CLAIM_ENDS)),
  }),
  "handoff-complete-request-rated.json": LegionHandoffCompleteRequest,
  "plan-rating-cases.json": PlanRatingCases,
};

const messageSchemas: Record<string, z.ZodType> = {
  "state-events.json": legionStateMessage,
};

function fixture(name: string): unknown {
  return JSON.parse(readFileSync(path.join(fixtureDir, name), "utf8"));
}

let contractShapes: unknown;
function readContractFixture(name: string): unknown {
  if (name !== "contract-shapes.json") return fixture(name);
  if (contractShapes === undefined) contractShapes = fixture(name);
  return contractShapes;
}

let daemonRecords: DaemonApiRecords | undefined;
function readDaemonRecords(): DaemonApiRecords {
  daemonRecords ??= daemonApiRecords(fixtureDir, readContractFixture);
  return daemonRecords;
}

function isJsonObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

test("state rejects malformed optional workflow fields", () => {
  const negativeCap = fixture("state.json") as { admission: Record<string, unknown> };
  negativeCap.admission.cap = -1;
  expect(LegionStateResponse.safeParse(negativeCap).success).toBeFalse();

  const malformedAdmittedAt = fixture("state.json") as {
    issues: Record<string, { slot?: Record<string, unknown> }>;
  };
  const malformedIssue = malformedAdmittedAt.issues["LEGION-208"];
  if (malformedIssue === undefined || malformedIssue.slot === undefined) {
    throw new Error("state fixture lacks LEGION-208 or its slot");
  }
  malformedIssue.slot.admittedAt = "not a time";
  expect(LegionStateResponse.safeParse(malformedAdmittedAt).success).toBeFalse();
});

test("a register response without its secret is refused", () => {
  const mutated = fixture("register.json") as Record<string, unknown>;
  delete mutated.secret;

  expect(LegionRegisterResponse.safeParse(mutated).success).toBeFalse();
});

function fixtureBody(name: string): Record<string, unknown> {
  const body = fixture(name);
  if (!isJsonObject(body)) {
    throw new Error(`${name} is not a JSON object`);
  }
  return body;
}

function firstDroppedKey(file: unknown, parsed: unknown, path = ""): string | undefined {
  if (Array.isArray(file) && Array.isArray(parsed)) {
    for (const [index, element] of file.entries()) {
      const dropped = firstDroppedKey(element, parsed[index], `${path}[${index}]`);
      if (dropped !== undefined) {
        return dropped;
      }
    }
    return undefined;
  }
  if (!isJsonObject(file) || !isJsonObject(parsed)) {
    return undefined;
  }
  for (const [key, value] of Object.entries(file)) {
    const keyPath = path === "" ? key : `${path}.${key}`;
    if (!(key in parsed)) {
      return keyPath;
    }
    const dropped = firstDroppedKey(value, parsed[key], keyPath);
    if (dropped !== undefined) {
      return dropped;
    }
  }
  return undefined;
}

function droppedFromState(state: unknown): string | undefined {
  return firstDroppedKey(state, LegionStateResponse.parse(state));
}

const goWrittenFixtures = readdirSync(fixtureDir).filter((name) => name.endsWith(".json"));

for (const name of goWrittenFixtures) {
  test(`every Go-written fixture parses to a value equal to the file: ${name}`, () => {
    const schema = schemas[name];
    expect(schema, `${name} has no schema in legion-api.test.ts`).toBeDefined();
    const file = readContractFixture(name);
    const parsed = schema?.safeParse(file);
    expect(parsed?.error?.issues ?? [], `${name} failed the schema`).toEqual([]);
    const dropped = firstDroppedKey(file, parsed?.data);
    expect(dropped, `${name}: the Go field ${dropped} has no line in its schema`).toBeUndefined();
    expect(parsed?.data, `${name} parses to a value the file does not equal`).toEqual(file);
  });
}

test("a served issue whose starts are bare roles still parses", () => {
  const state = fixture("state.json") as { issues: Record<string, Record<string, unknown>> };
  const waiting = state.issues["LEGION-220"];
  if (!Array.isArray(waiting?.startWaitsForPod)) {
    throw new Error("state fixture lacks LEGION-220's startWaitsForPod");
  }
  waiting.startWaitsForPod = ["checker"];
  expect(droppedFromState(state)).toBeUndefined();
  expect(LegionStateResponse.parse(state).issues["LEGION-220"]?.startWaitsForPod).toEqual([
    "checker",
  ]);
});

test("every message of a Go-written run parses to a value equal to its payload, and every state to the state", () => {
  let messages = 0;
  for (const [name, schema] of Object.entries(messageSchemas)) {
    const run = fixture(name) as {
      steps: {
        name: string;
        messages: { payload_summary: string; payload: string }[];
        state: unknown;
      }[];
    };
    expect(run.steps.length, `${name} holds no step`).toBeGreaterThan(0);
    for (const step of run.steps) {
      for (const envelope of step.messages) {
        const where = `${name}, ${step.name}, ${envelope.payload_summary}`;
        const payload: unknown = JSON.parse(envelope.payload);
        const parsed = schema.safeParse(payload);
        expect(parsed.error?.issues ?? [], `${where} failed the schema`).toEqual([]);
        const dropped = firstDroppedKey(payload, parsed.data);
        expect(
          dropped,
          `${where}: the Go field ${dropped} has no line in its schema`
        ).toBeUndefined();
        expect(parsed.data, `${where} parses to a value the payload does not equal`).toEqual(
          payload
        );
        messages += 1;
      }
      const where = `${name}, ${step.name}`;
      const state = LegionStateResponse.safeParse(step.state);
      expect(state.error?.issues ?? [], `${where}: the state failed the schema`).toEqual([]);
      const dropped = firstDroppedKey(step.state, state.data);
      expect(
        dropped,
        `${where}: the Go field ${dropped} has no line in its schema`
      ).toBeUndefined();
      expect<unknown>(
        state.data,
        `${where}: the state parses to a value it does not equal`
      ).toEqual(step.state);
    }
  }
  expect(messages).toBeGreaterThan(0);
});

const ANSWER_SCHEMAS: Record<string, z.ZodType> = {
  state: LegionStateResponse,
  "issue-record": LegionIssueRecordResponse,
  register: LegionRegisterResponse,
  "intake-replay": LegionIntakeReplayResponse,
  "agent-action": LegionAgentActionResponse,
};

const RECORD_SCHEMAS: Record<string, readonly z.ZodType[]> = {
  ...Object.fromEntries(Object.entries(ANSWER_SCHEMAS).map(([id, schema]) => [id, [schema]])),
  health: [LegionHealthResponse],
  "register-controller": [LegionControllerRegisterResponse],
  "controller-notice": [LegionControllerNoticeResponse],
  grant: [LegionGrantResponse],
  "handoff-complete": [LegionHandoffCompleteResponse],
  "review-submit": [LegionReviewSubmitResponse],
  "empty-object": [LegionEmptyResponse],
  "fresh-session": [LegionFreshSessionResponse],
  compact: [LegionCompactResponse],
  "turn-outcome": [LegionTurnOutcomeResponse],
  refusal: [LegionErrorResponse, LegionPauseFailureResponse],
  "project-pause": [LegionProjectPauseResponse],
  "project-resume": [LegionProjectResumeResponse],
  "plan-register": [LegionPlanRegisterResponse],
  "intake-discard": [LegionIntakeDiscardResponse],
  "p0-bound": [LegionP0BoundResponse],
  "check-reschedule": [LegionCheckRescheduleResponse],
  "pod-update": [LegionPodUpdateResponse],
  "defect-report": [LegionDefectReportResponse],
  "defect-withdraw": [LegionDefectWithdrawResponse],
  "pod-release-records": [LegionPodReleaseRecordsResponse],
  owed: [LegionOwedResponse],
  "claim-task": [LegionClaimTaskResponse],
  "task-take": [LegionTaskTakeResponse],
  wait: [LegionWaitResponse],
  "wait-news": [LegionWaitNewsResponse],
};

const PLAN_REASONS_STRIPPED =
  "a refused plan's `error` holds every reason in order, and the `legion` tool hands the refusal to its agent whole, so `LegionErrorResponse` strips the list by design (`LegionPlanRegisterResponse` says so)";

const UNNAMED_KEY_PATHS: Record<string, string> = {
  "refusal reasons": PLAN_REASONS_STRIPPED,
  "refusal reasons.*": PLAN_REASONS_STRIPPED,
  "refusal reasons.*.reason": PLAN_REASONS_STRIPPED,
  "refusal reasons.*.task": PLAN_REASONS_STRIPPED,
};

type SchemaStep =
  | { readonly kind: "key"; readonly key: string }
  | { readonly kind: "element" }
  | { readonly kind: "value" }
  | { readonly kind: "option"; readonly index: number };

function censusPath(steps: readonly SchemaStep[]): string {
  return steps
    .map((step) => {
      if (step.kind === "key") return `.${step.key}`;
      if (step.kind === "option") return `|${step.index}`;
      return step.kind === "element" ? "[]" : "{}";
    })
    .join("");
}

function recordKeyPath(steps: readonly SchemaStep[]): string {
  return steps
    .flatMap((step) => {
      if (step.kind === "key") return [step.key];
      return step.kind === "option" ? [] : ["*"];
    })
    .join(".");
}

const CENSUS_LEAF_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  number: true,
  string: true,
  unknown: true,
};

function walkSchema(
  root: string,
  node: z.core.$ZodType,
  visit: (node: z.core.$ZodType, steps: readonly SchemaStep[]) => void,
  steps: readonly SchemaStep[] = []
): void {
  if (node instanceof z.ZodOptional || node instanceof z.ZodNullable) {
    walkSchema(root, node.def.innerType, visit, steps);
    return;
  }
  visit(node, steps);
  if (node instanceof z.ZodObject) {
    for (const [key, value] of Object.entries(node.def.shape)) {
      walkSchema(root, value, visit, [...steps, { kind: "key", key }]);
    }
    return;
  }
  if (node instanceof z.ZodArray) {
    walkSchema(root, node.def.element, visit, [...steps, { kind: "element" }]);
    return;
  }
  if (node instanceof z.ZodRecord) {
    walkSchema(root, node.def.valueType, visit, [...steps, { kind: "value" }]);
    return;
  }
  if (node instanceof z.ZodUnion) {
    for (const [index, option] of node.def.options.entries()) {
      walkSchema(root, option, visit, [...steps, { kind: "option", index }]);
    }
    return;
  }
  const kind = node._zod.def.type;
  if (CENSUS_LEAF_KINDS[kind] !== true) {
    throw new Error(
      `the census reached a ${kind} node it does not walk, at ${root}${censusPath(steps)}`
    );
  }
}

function enumeratedFields(roots: Record<string, z.ZodType>): {
  readonly members: ReadonlyMap<string, readonly string[]>;
  readonly problems: readonly string[];
} {
  const members = new Map<string, readonly string[]>();
  const others = new Map<string, string>();
  const problems: string[] = [];
  for (const [answer, schema] of Object.entries(roots)) {
    walkSchema(answer, schema, (node, steps) => {
      const field = `${answer} ${recordKeyPath(steps)}`;
      if (!(node instanceof z.ZodEnum)) {
        if (!(node instanceof z.ZodUnion) && !(node instanceof z.ZodObject)) {
          others.set(field, node._zod.def.type);
        }
        return;
      }
      const words = node.options.filter((member): member is string => typeof member === "string");
      if (words.length !== node.options.length) {
        problems.push(`${field} is a z.enum whose members are not all strings`);
        return;
      }
      const before = members.get(field);
      const sorted = [...words].sort().join(", ");
      if (before !== undefined && [...before].sort().join(", ") !== sorted) {
        problems.push(
          `${field} is read with two enumerations: ${[...before].sort().join(", ")} and ${sorted}`
        );
        return;
      }
      members.set(field, words);
    });
  }
  for (const [field, kind] of others) {
    if (members.has(field))
      problems.push(`${field} is a z.enum in one place and a ${kind} in another`);
  }
  return { members, problems };
}

// If this test fails because it is brittle, delete it.
test("every enumerated field the daemon declares holds this build's own values", () => {
  const build = readDaemonRecords();
  const rows = build.enumeratedFields;
  expect(rows.length).toBeGreaterThan(0);
  const { members, problems } = enumeratedFields(ANSWER_SCHEMAS);
  expect(problems).toEqual([]);
  expect(members.size).toBeGreaterThan(0);
  const ownPaths = new Set<string>();
  const earlierPaths = new Set<string>();
  for (const record of build.records) {
    const paths = record.contract === build.contract ? ownPaths : earlierPaths;
    for (const keyPath of record.keyPaths) {
      paths.add(`${record.answer} ${keyPath}`);
    }
  }

  for (const row of rows) {
    const field = `${row.answer} ${row.keyPath}`;
    if (!ownPaths.has(field) && earlierPaths.has(field)) {
      continue;
    }
    expect(
      ANSWER_SCHEMAS[row.answer],
      `the daemon declares \`${row.keyPath}\` of the ${row.answer} answer enumerated and ANSWER_SCHEMAS names no schema for that answer`
    ).toBeDefined();
    const read = members.get(field);
    if (row.openFrom !== undefined && row.openFrom <= build.contract) {
      expect(
        read,
        `the daemon opens \`${row.keyPath}\` of the ${row.answer} answer at ${row.openFrom}, at or below this build's contract ${build.contract}, and this module still reads it with a z.enum`
      ).toBeUndefined();
      continue;
    }
    expect(
      read,
      `the daemon declares \`${row.keyPath}\` of the ${row.answer} answer enumerated and this module reads it with no z.enum`
    ).toBeDefined();
    if (read === undefined) {
      continue;
    }
    expect(
      row.values.map((value) => value.value).sort(),
      `the daemon's \`${row.keyPath}\` of the ${row.answer} answer and this build's enumeration name different values`
    ).toEqual([...read].sort());
  }

  const declared = new Set(rows.map((row) => `${row.answer} ${row.keyPath}`));
  const undeclared = [...members.keys()].filter((field) => !declared.has(field)).sort();
  expect(
    undeclared,
    `this module reads these fields with a z.enum and the daemon's table declares none of them: ${undeclared.join(", ")}`
  ).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("every key path the daemon serves this build's contract is one its schema names", () => {
  const build = readDaemonRecords();
  const newest = build.records.filter((record) => record.contract === build.contract);
  expect(newest.length).toBeGreaterThan(0);
  const unnamed: string[] = [];
  const held = new Set<string>();
  const named = new Set<string>();
  for (const record of newest) {
    if (record.noBody) {
      continue;
    }
    const schemas = RECORD_SCHEMAS[record.answer];
    expect(schemas, `the ${record.answer} answer has no schema in RECORD_SCHEMAS`).toBeDefined();
    for (const schema of schemas ?? []) {
      walkSchema(record.answer, schema, (_node, steps) => {
        named.add(`${record.answer} ${recordKeyPath(steps)}`);
      });
    }
    for (const keyPath of record.keyPaths) {
      const field = `${record.answer} ${keyPath}`;
      held.add(field);
      if (!named.has(field) && UNNAMED_KEY_PATHS[field] === undefined) {
        unnamed.push(field);
      }
    }
  }
  expect(
    unnamed,
    `the daemon serves these key paths at contract ${build.contract} and this module's schema of their answer names none of them: ${unnamed.join(", ")}`
  ).toEqual([]);
  for (const field of Object.keys(UNNAMED_KEY_PATHS).sort()) {
    expect(held.has(field), `UNNAMED_KEY_PATHS names ${field}, which no record holds`).toBeTrue();
    expect(named.has(field), `UNNAMED_KEY_PATHS names ${field}, which a schema names`).toBeFalse();
  }
});

test("the example entry fixtures compose the one record expected of them", () => {
  const examples = path.join(import.meta.dir, "..", "testdata", "entry-fixture-examples");
  const read = (name: string): ContractRecords =>
    JSON.parse(readFileSync(path.join(examples, name), "utf8"));
  const base = read("base.json");
  const files = entryFixtures(examples, false);
  expect(files.length).toBeGreaterThan(1);
  const numbered = (order: typeof files) =>
    order.map((file, rank) => ({
      name: file.name,
      number: base.contract + rank + 1,
      fixture: file.fixture,
    }));
  expect(composeEntries(base, numbered(files)).at(-1)).toEqual(read("expected.json"));

  const reversed = numbered([...files].reverse());
  expect(() => composeEntries(base, reversed)).toThrow(
    `entry ${reversed[0]?.name} (contract ${base.contract + 1}) removes the note answer, and the record before it holds no such answer`
  );
});

test("an entry row that adds one enumerated value twice is refused, naming the entry", () => {
  const examples = path.join(import.meta.dir, "..", "testdata", "entry-fixture-examples");
  const base: ContractRecords = JSON.parse(readFileSync(path.join(examples, "base.json"), "utf8"));
  expect(base.enumeratedFields.map((row) => row.keyPath)).toEqual([
    "issues.*.phase",
    "issues.*.role",
  ]);
  for (const keyPath of ["issues.*.phase", "issues.*.kind"]) {
    const entry = {
      name: "20261126000000_twice",
      number: base.contract + 1,
      fixture: {
        answers: [],
        routes: [],
        answerRows: [],
        enumeratedRows: [{ answer: "state", keyPath, values: ["merging", "merging"] }],
      },
    };
    expect(() => composeEntries(base, [entry])).toThrow(
      `entry 20261126000000_twice (contract ${base.contract + 1}) adds \`merging\` to \`${keyPath}\` of the state answer in enumerated-fields.json, and that row holds it already`
    );
  }
});

test("the build's table serves no answer on a route an entry removed", () => {
  const removed = ["POST /legion/v1/agents/resume", "POST /legion/v1/agents/suspend"];
  const build = daemonApiRecords(fixtureDir);
  const served = build.answers.find((row) => row.id === "agent-action")?.routes;
  expect(served).toEqual(["POST /legion/v1/agents/stop", "POST /legion/v1/agents/retry"]);
  for (const route of removed) {
    expect(
      build.requests
        .filter((request) => request.contract === build.contract)
        .map((request) => request.route)
    ).not.toContain(route);
  }
  const base: ContractRecords = {
    contract: build.last,
    records: build.records.filter((record) => record.contract === build.last),
    requests: build.requests.filter((request) => request.contract === build.last),
    answers: JSON.parse(readFileSync(path.join(fixtureDir, "answers.json"), "utf8")),
    enumeratedFields: JSON.parse(
      readFileSync(path.join(fixtureDir, "enumerated-fields.json"), "utf8")
    ),
  };
  const entries = entryFixtures(path.join(fixtureDir, "contracts"), true).map((file, rank) => ({
    name: file.name,
    number: build.last + rank + 1,
    fixture: file.fixture,
  }));
  const composedRow = composeEntries(base, entries)
    .at(-1)
    ?.answers.find((row) => row.id === "agent-action");
  for (const route of removed) {
    expect(composedRow?.routes).toContain(route);
  }
});

test("an entry row that opens no row, or an open one, is refused, naming the entry", () => {
  const examples = path.join(import.meta.dir, "..", "testdata", "entry-fixture-examples");
  const base: ContractRecords = JSON.parse(readFileSync(path.join(examples, "base.json"), "utf8"));
  const opening = (name: string, number: number, keyPath: string) => ({
    name,
    number,
    fixture: {
      answers: [],
      routes: [],
      answerRows: [],
      enumeratedRows: [{ answer: "state", keyPath, values: [], open: true as const }],
    },
  });
  const first = opening("20261126000000_open", base.contract + 1, "issues.*.role");
  const opened = composeEntries(base, [first]).at(-1)?.enumeratedFields;
  expect(opened?.find((row) => row.keyPath === "issues.*.role")?.openFrom).toBe(base.contract + 1);
  expect(opened?.find((row) => row.keyPath === "issues.*.phase")?.openFrom).toBeUndefined();

  expect(() =>
    composeEntries(base, [opening("20261126000000_open", base.contract + 1, "issues.*.kind")])
  ).toThrow(
    `entry 20261126000000_open (contract ${base.contract + 1}) opens \`issues.*.kind\` of the state answer in enumerated-fields.json, and the rows before it hold no such row`
  );
  const again = opening("20261126000001_again", base.contract + 2, "issues.*.role");
  expect(() => composeEntries(base, [first, again])).toThrow(
    `entry 20261126000001_again (contract ${base.contract + 2}) opens \`issues.*.role\` of the state answer in enumerated-fields.json, and that row is open from ${base.contract + 1} already`
  );
});

test("state preserves new settings and workflow-owned status write fields", () => {
  for (const [name, schema] of [
    ["state.json", LegionStateResponse],
    ["observed-state.json", LegionObservedStateResponse],
  ] as const) {
    const state = fixture(name) as { settings: Record<string, unknown> };
    state.settings.a_later_legion_yaml_key = "ridden loosely";
    expect<unknown>(schema.parse(state).settings, name).toEqual(state.settings);
  }

  const state = fixture("state-stage3.json") as {
    pendingStatusWrites: { payload: Record<string, unknown> }[];
  };
  const write = state.pendingStatusWrites[0];
  if (write === undefined) {
    throw new Error("state-stage3 fixture lacks its pending status write");
  }
  write.payload.somethingNew = "the workflow owns this shape";
  expect(LegionStateResponse.parse(state).pendingStatusWrites?.[0]?.payload).toEqual(write.payload);
});

test("a worker role this build does not know leaves the rest of the state readable", () => {
  const state = fixture("state.json") as {
    issues: Record<string, { workers: Record<string, unknown> }>;
  };
  const workers = state.issues["LEGION-208"]?.workers;
  if (workers?.planner === undefined || workers.implementer === undefined) {
    throw new Error("state fixture lacks LEGION-208's planner and implementer");
  }
  workers.auditor = workers.planner;

  const parsed = LegionStateResponse.parse(state).issues["LEGION-208"]?.workers;
  expect<unknown>(parsed?.planner).toEqual(workers.planner);
  expect<unknown>(parsed?.implementer).toEqual(workers.implementer);
  expect<unknown>(parsed?.auditor).toEqual(workers.planner);
});

function isSchema(value: unknown): value is z.ZodType {
  return (
    typeof value === "object" &&
    value !== null &&
    "def" in value &&
    "safeParse" in value &&
    typeof value.safeParse === "function"
  );
}

function exportedSchemas(side: "answer" | "message" | "request"): Record<string, z.ZodType> {
  const roster: Record<string, z.ZodType> = {};
  for (const [name, value] of Object.entries(legionApi)) {
    const sideOfName = name.endsWith("Response")
      ? "answer"
      : name.endsWith("Message")
        ? "message"
        : "request";
    if (isSchema(value) && sideOfName === side) {
      roster[name] = value;
    }
  }
  return roster;
}

type ObjectMark = "strips" | "refuses" | "loose";

function objectMark(node: z.ZodObject): ObjectMark {
  const catchall = node.def.catchall?._zod.def.type;
  if (catchall === undefined) {
    return "strips";
  }
  return catchall === "never" ? "refuses" : "loose";
}

function objectCensus(roots: Record<string, z.ZodType>): Record<ObjectMark, string[]> {
  const found: Record<ObjectMark, string[]> = { strips: [], refuses: [], loose: [] };
  // A node is known by its internals (`_zod`), which a lazy schema (`./lazy-schema`) and the
  // schema it builds share: one root can reach the lazy schema and another the schema it built,
  // and the two are one node.
  const seen = new Set<z.core.$ZodTypeInternals>();
  for (const [name, schema] of Object.entries(roots)) {
    walkSchema(name, schema, (node, steps) => {
      if (!(node instanceof z.ZodObject) || seen.has(node._zod)) {
        return;
      }
      seen.add(node._zod);
      found[objectMark(node)].push(`${name}${censusPath(steps)}`);
    });
  }
  for (const paths of Object.values(found)) {
    paths.sort();
  }
  return found;
}

// If this test fails because it is brittle, delete it.
test("every answer-side object strips a key it does not name", () => {
  expect({
    strict: objectMark(z.strictObject({})),
    stripping: objectMark(z.object({})),
    loose: objectMark(z.looseObject({})),
  }).toEqual({ strict: "refuses", stripping: "strips", loose: "loose" });

  const roster = { ...exportedSchemas("answer"), ...exportedSchemas("message") };
  const found = objectCensus(roster);
  const names = Object.keys(roster).sort();
  const nodes = found.strips.length + found.loose.length + found.refuses.length;
  console.log(
    `answer roster (${names.length} schemas, ${nodes} object nodes): ${names.join(", ")}`
  );

  expect(names.length).toBeGreaterThan(0);
  expect(found.refuses).toEqual([]);
  expect(found.loose).toEqual(["LegionObservedStateResponse.settings"]);
  expect(found.strips.length).toBeGreaterThan(0);
});

test("state accepts and drops a field a later daemon adds", () => {
  const current = LegionStateResponse.safeParse(fixture("state.json"));
  expect(current.success).toBeTrue();

  const later = fixture("state.json") as {
    admission: Record<string, unknown>;
    issues: Record<string, { phase: string; slot?: Record<string, unknown> }>;
  };
  const laterIssue = later.issues["LEGION-208"];
  if (laterIssue === undefined || laterIssue.slot === undefined) {
    throw new Error("state fixture lacks LEGION-208 or its slot");
  }
  later.admission.laterField = 1;
  laterIssue.slot.laterField = "LEGION-209";

  const parsed = LegionStateResponse.safeParse(later);
  expect(parsed.success).toBeTrue();
  expect(parsed.data).toEqual(current.data);

  laterIssue.phase = "integrating";
  expect(LegionStateResponse.safeParse(later).success).toBeTrue();
});

// If this test fails because it is brittle, delete it.
test("the state golden carries what an awaiting_person root waits on", () => {
  const state = fixture("state.json") as {
    issues: Record<string, { phase: string; waitingOn?: Record<string, unknown> }>;
  };
  const waiting = state.issues["LEGION-212"];
  if (waiting === undefined || waiting.waitingOn === undefined) {
    throw new Error("state fixture lacks LEGION-212 or its waitingOn");
  }
  expect(waiting.phase).toBe("awaiting_person");
  expect(waiting.waitingOn).toEqual({
    kind: "ask",
    ask: "9a8fd348-55d5-4d72-a793-3cd037f75f13",
    since: "2126-09-22T08:05:00Z",
    answeredAt: "2126-09-22T09:12:00Z",
    answeredBy: "ask",
  });

  const parses = (waitingOn: Record<string, unknown>) => {
    waiting.waitingOn = waitingOn;
    return LegionStateResponse.safeParse(state).success;
  };
  expect(parses({ kind: "ask", ask: "ask-7" })).toBeTrue();
  expect(parses({ kind: "gate", gateVersion: 3, artifactId: "spec-doc" })).toBeTrue();
  expect(
    parses({
      kind: "gate",
      gateVersion: 3,
      artifactId: "spec-doc",
      answeredAt: "2026-09-22T09:21:00Z",
      answeredBy: "approved",
    })
  ).toBeTrue();
  expect(parses({ kind: "ask", ask: "ask-7", answeredAt: "2026-09-22T09:21:00Z" })).toBeFalse();
  expect(parses({ kind: "ask", ask: "ask-7", answeredBy: "ask" })).toBeFalse();
  expect(
    parses({ kind: "ask", ask: "ask-7", answeredAt: "2026-09-22T09:21:00Z", answeredBy: "guess" })
  ).toBeFalse();
  expect(parses({ kind: "gate", gateVersion: 3 })).toBeTrue();
  expect(parses({ kind: "other", ask: "ask-7" })).toBeFalse();
});

// If this test fails because it is brittle, delete it.
test("the state golden carries the experiments each issue was drawn for", () => {
  const state = fixture("state.json") as {
    issues: Record<string, Record<string, unknown>>;
  };
  const issueOf = (key: string) => {
    const issue = state.issues[key];
    if (issue === undefined) {
      throw new Error(`state fixture lacks ${key}`);
    }
    return issue;
  };
  const drawn = issueOf("LEGION-208");
  expect(drawn.assignments).toEqual([
    {
      experiment: "memory",
      variant: "memory",
      mode: "random",
      drawnAt: "2126-09-20T11:04:05Z",
    },
    {
      experiment: "plan-length",
      variant: "short",
      mode: "random",
      drawnAt: "2126-09-21T18:42:11Z",
    },
  ]);
  expect((issueOf("LEGION-209").assignments as Record<string, unknown>[])[1]?.variant).toBe("long");
  expect(issueOf("LEGION-210").assignments).toEqual([
    { experiment: "plan-length", variant: "", mode: "" },
  ]);
  expect(issueOf("LEGION-211").assignments).toBeUndefined();
  const planned = LegionStateResponse.parse(state).issues["LEGION-209"]?.assignments?.find(
    (row) => row.experiment === "planning"
  );
  expect(planned?.plan).toBe("default");
  const child = issueOf("LEGION-209");
  const childDraws = child.assignments;
  const selectedDraws = [
    { experiment: "planning", variant: "baseline", plan: "default", ownerPlanSelected: true },
  ];
  child.assignments = selectedDraws;
  expect(LegionStateResponse.parse(state).issues["LEGION-209"]?.assignments).toEqual(selectedDraws);
  child.assignments = childDraws;

  const parses = () => LegionStateResponse.safeParse(state).success;
  expect(parses()).toBeTrue();

  const held = drawn.assignments;
  delete drawn.assignments;
  expect(parses()).toBeTrue();
  drawn.assignments = held;
  expect(parses()).toBeTrue();

  drawn.assignments = [{ experiment: "", variant: "memory", mode: "random" }];
  expect(parses()).toBeFalse();
  drawn.assignments = [{ experiment: "memory", variant: 1, mode: "random" }];
  expect(parses()).toBeFalse();
  drawn.assignments = [
    { experiment: "memory", variant: "memory", mode: "random", drawnAt: "the morning" },
  ];
  expect(parses()).toBeFalse();
  drawn.assignments = [{ experiment: "memory", mode: "random" }];
  expect(parses()).toBeTrue();
  drawn.assignments = [{ experiment: "memory", variant: "memory" }];
  expect(parses()).toBeTrue();
  drawn.assignments = [{ experiment: "planning", variant: "b", mode: "random", plan: 1 }];
  expect(parses()).toBeFalse();
  drawn.assignments = [{ experiment: "planning", variant: "b", mode: "random", plan: "" }];
  expect(parses()).toBeFalse();
  drawn.assignments = held;
  expect(parses()).toBeTrue();
});

// If this test fails because it is brittle, delete it.
test("the state golden carries a held pod's standing hold", () => {
  const state = fixture("state.json") as {
    issues: Record<string, Record<string, unknown>>;
  };
  const kept = state.issues["LEGION-219"];
  if (kept === undefined) {
    throw new Error("state fixture lacks LEGION-219");
  }
  expect(kept.podHold).toEqual({
    reason: "background_work",
    firstAt: "2126-09-21T22:04:00Z",
    at: "2126-09-22T09:17:00Z",
    detail: "async-job",
  });
  expect(state.issues["LEGION-208"]?.podHold).toBeUndefined();

  const parses = () => LegionStateResponse.safeParse(state).success;
  expect(parses()).toBeTrue();

  const held = kept.podHold;
  delete kept.podHold;
  expect(parses()).toBeTrue();
  kept.podHold = {
    reason: "a_later_hold",
    firstAt: "2026-09-21T22:04:00Z",
    at: "2026-09-22T09:17:00Z",
  };
  expect(parses()).toBeTrue();
  kept.podHold = { reason: "", firstAt: "2026-09-21T22:04:00Z", at: "2026-09-22T09:17:00Z" };
  expect(parses()).toBeFalse();
  kept.podHold = { reason: 7, firstAt: "2026-09-21T22:04:00Z", at: "2026-09-22T09:17:00Z" };
  expect(parses()).toBeFalse();
  kept.podHold = { reason: "image", firstAt: "the evening", at: "2026-09-22T09:17:00Z" };
  expect(parses()).toBeFalse();
  kept.podHold = held;
  expect(parses()).toBeTrue();
});

test("a check report is a completion without a commit", () => {
  const report = { grantId: "grant-207", summary: "Driven in production." };
  for (const verdict of ["pass", "pending", "fail"]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...report, verdict }).success).toBeTrue();
  }
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...report, verdict: "pass", commit: "" }).success
  ).toBeFalse();
  expect(
    LegionHandoffCompleteRequest.safeParse({
      ...report,
      verdict: "pending",
      wakeAt: "2026-10-19T09:00:00Z",
    }).success
  ).toBeTrue();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...report, verdict: "pending", wakeAt: "tomorrow" })
      .success
  ).toBeFalse();
  expect(
    LegionHandoffCompleteRequest.safeParse({
      ...report,
      verdict: "pending",
      wake_at: "2026-10-19T09:00:00Z",
    }).success
  ).toBeFalse();
});

test("wakeAt refuses a time with no seconds, as the daemon's decode does", () => {
  const report = {
    grantId: "grant-207",
    summary: "Driven in production.",
    verdict: "pending",
  };
  const refused = LegionHandoffCompleteRequest.safeParse({
    ...report,
    wakeAt: "2026-11-06T10:00Z",
  });
  expect(refused.success).toBeFalse();
  expect(refused.error?.issues.map((issue) => issue.path.join("."))).toEqual(["wakeAt"]);
  expect(LegionInstant.safeParse("2026-11-06T10:00Z").success).toBeFalse();
  for (const wakeAt of [
    "2026-11-06T10:00:00Z",
    "2026-11-06T10:00:00.5Z",
    "2026-11-06T10:00:00+02:00",
  ]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...report, wakeAt }).success).toBeTrue();
  }
});

test("the retro's completion rates the plan from 1 to 5 with a reason", () => {
  const completion = { grantId: "g", summary: "s", verdict: "" };
  const retro = { ...completion, planRating: 4, planReason: "r" };
  expect(LegionHandoffCompleteRequest.parse(retro)).toEqual(retro);
  expect(LegionHandoffCompleteRequest.safeParse(completion).success).toBeTrue();
  for (const planRating of [1, 5]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...retro, planRating }).success).toBeTrue();
  }
  for (const planRating of [0, 6, -1, 4.5]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...retro, planRating }).success).toBeFalse();
  }
  for (const planReason of ["", " \t\n", "a".repeat(2001)]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...retro, planReason }).success).toBeFalse();
  }
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...retro, planReason: "😀".repeat(2000) }).success
  ).toBeTrue();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, planRating: 4 }).success
  ).toBeFalse();
  expect(
    LegionHandoffCompleteRequest.safeParse({ ...completion, planReason: "r" }).success
  ).toBeFalse();
});

test("the request schema takes exactly the ratings the daemon takes", () => {
  const { cases } = PlanRatingCases.parse(fixture("plan-rating-cases.json"));
  const parted = cases
    .filter((c) => {
      const { name: _name, verdict, ...rating } = c;
      const taken = LegionHandoffCompleteRequest.safeParse({
        grantId: "g",
        summary: "s",
        verdict: "",
        ...rating,
      }).success;
      return taken !== (verdict === "accepted");
    })
    .map((c) => `${c.name}: the daemon answers ${c.verdict}`);
  expect(parted).toEqual([]);
});

test("a failed step's completion names the step its task returns to", () => {
  const failed = { grantId: "g", summary: "s", verdict: "fail", returnTo: 2 };
  expect(LegionHandoffCompleteRequest.parse(failed)).toEqual(failed);
  expect(LegionHandoffCompleteRequest.safeParse({ ...failed, returnTo: 1 }).success).toBeTrue();
  for (const returnTo of [0, -1, 1.5]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...failed, returnTo }).success).toBeFalse();
  }
  for (const verdict of ["pass", "pending", ""]) {
    expect(LegionHandoffCompleteRequest.safeParse({ ...failed, verdict }).success).toBeFalse();
    const { returnTo: _, ...without } = { ...failed, verdict };
    expect(LegionHandoffCompleteRequest.safeParse(without).success).toBeTrue();
  }
});

test("register_plan keeps exact cancellation names and reasons and permits legacy requests", () => {
  const request = fixtureBody("plan-register-cancellations-request.json");
  const { cancellations, ...legacy } = request;
  const parsedCancellations: unknown =
    legionApi.LegionPlanRegisterRequest.parse(request).cancellations;
  expect(parsedCancellations).toEqual(cancellations);
  const parsedLegacy: unknown = legionApi.LegionPlanRegisterRequest.parse(legacy);
  expect(parsedLegacy).toEqual(legacy);
  for (const invalid of [{ task: "drop" }, { reason: "duplicate" }, { task: "drop", reason: "" }]) {
    expect(
      legionApi.LegionPlanRegisterRequest.safeParse({ ...legacy, cancellations: [invalid] }).success
    ).toBeFalse();
  }
});

// If this test fails because it is brittle, delete it.
test("register_plan answers what its version added and each task with its role, agent, model and needs", () => {
  expect(LegionPlanRegisterResponse.parse(fixture("plan-register.json"))).toEqual({
    plan: {
      version: 4,
      added: ["a"],
      tasks: [{ id: "a", role: "implementer", agent: "builder", model: "model-a", needs: [] }],
    },
  });
  const none = { plan: { version: 1, tasks: [{ id: "a", role: "implementer" }] } };
  expect(LegionPlanRegisterResponse.parse(none)).toEqual(none);
  const typedTask = {
    plan: {
      version: 1,
      tasks: [{ id: "a", role: "implementer", agent: "deep", model: "opus", needs: [] }],
    },
  };
  expect(LegionPlanRegisterResponse.parse(typedTask)).toEqual(typedTask);
  const several = {
    plan: {
      version: 2,
      added: ["b"],
      tasks: [
        { id: "a", role: "implementer", needs: [] },
        { id: "b", role: "reviewer", agent: "reviewer-2", model: "model-b", needs: ["a"] },
      ],
    },
  };
  expect(LegionPlanRegisterResponse.parse(several)).toEqual(several);
  const addsNone = { plan: { version: 3, added: [], tasks: several.plan.tasks } };
  expect(LegionPlanRegisterResponse.parse(addsNone)).toEqual(addsNone);
  for (const task of [
    { id: "", role: "implementer" },
    { id: "a", role: "" },
    { id: "a", role: ["implementer"] },
    { id: "a", role: "implementer", agent: "" },
    { id: "a", role: "implementer", model: "" },
    { id: "a", role: "implementer", needs: null },
    { id: "a", role: "implementer", needs: [""] },
    { id: "a", role: "implementer", needs: "a" },
  ]) {
    expect(
      LegionPlanRegisterResponse.safeParse({ plan: { version: 1, tasks: [task] } }).success
    ).toBeFalse();
  }
  for (const added of [null, [""], "a"]) {
    expect(
      LegionPlanRegisterResponse.safeParse({ plan: { version: 1, added, tasks: none.plan.tasks } })
        .success
    ).toBeFalse();
  }
  expect(
    LegionPlanRegisterResponse.safeParse({ plan: { version: 0, tasks: none.plan.tasks } }).success
  ).toBeFalse();
});

test("register_plan preserves the step-form fields of deployed daemons", () => {
  const noSteps = { plan: { version: 1, tasks: [{ id: "a", steps: [] }] } };
  expect(LegionPlanRegisterResponse.parse(noSteps)).toEqual(noSteps);
  const firstStep = {
    plan: {
      version: 2,
      tasks: [
        {
          id: "a",
          steps: ["implementer", "reviewer"],
          needs: [],
          running: [{ kind: "step", place: 1, role: "implementer" }],
        },
        { id: "b", steps: ["reviewer"], needs: ["a"] },
      ],
    },
  };
  expect(LegionPlanRegisterResponse.parse(firstStep)).toEqual(firstStep);
  const atRetro = {
    plan: {
      version: 2,
      tasks: [
        {
          id: "a",
          steps: ["implementer", "reviewer"],
          running: [{ kind: "retro", place: 0, role: "implementer" }],
        },
      ],
    },
  };
  expect(LegionPlanRegisterResponse.parse(atRetro)).toEqual(atRetro);
  const withTaskForm = {
    plan: {
      version: 1,
      tasks: [
        {
          id: "a",
          role: "implementer",
          agent: "deep",
          model: "opus",
          steps: ["implementer"],
          needs: [],
          running: [{ kind: "step", place: 1, role: "implementer" }],
        },
      ],
    },
  };
  expect(LegionPlanRegisterResponse.parse(withTaskForm)).toEqual(withTaskForm);
  for (const task of [
    { id: "a", steps: null },
    { id: "", steps: [] },
    { id: "a", steps: [], running: [{ kind: "step", place: -1, role: "implementer" }] },
    { id: "a", steps: [], running: [{ kind: "", place: 1, role: "implementer" }] },
    { id: "a", steps: [], running: { kind: "step", place: 1, role: "implementer" } },
    { id: "a", steps: [], needs: null },
    { id: "a", steps: [], needs: [""] },
    { id: "a", steps: [], needs: "a" },
  ]) {
    expect(
      LegionPlanRegisterResponse.safeParse({ plan: { version: 1, tasks: [task] } }).success
    ).toBeFalse();
  }
});

test("claim task authorizes one exact launch with its boot and delivery proof", () => {
  const proof = {
    bootToken: "worker-boot",
    generation: 2,
    deliveryId: "exact-delivery",
    taskLaunch: {
      issue: "LEGION-208",
      task: "work",
      attempt: "a588558f-d05e-494c-8a94-4e2af0de0cf7",
      launch: 3,
    },
  };
  expect(LegionClaimTaskRequest.parse(proof)).toEqual(proof);
  expect(LegionClaimTaskResponse.parse({ task: "", deliveryId: proof.deliveryId })).toEqual({
    task: "",
    deliveryId: proof.deliveryId,
  });
  expect(LegionClaimTaskRequest.safeParse({ ...proof, sessionId: "ses_208" }).success).toBeFalse();
  expect(LegionClaimTaskRequest.safeParse({ ...proof, generation: 0 }).success).toBeFalse();
  expect(LegionClaimTaskRequest.safeParse({ ...proof, taskLaunch: undefined }).success).toBeFalse();
  expect(
    LegionClaimTaskRequest.safeParse({ ...proof, taskLaunch: { ...proof.taskLaunch, launch: 0 } })
      .success
  ).toBeFalse();
});

// If this test fails because it is brittle, delete it.
test("a failed claim carries its cause", () => {
  const state = fixture("state.json") as {
    issues: Record<
      string,
      {
        holdReason?: string;
        heldFrom?: string;
        workers: Record<string, { claim: { failure?: Record<string, unknown> } }>;
      }
    >;
  };
  const issue = state.issues["LEGION-210"];
  const failed = issue?.workers.implementer?.claim;
  if (issue === undefined || failed === undefined) {
    throw new Error("state fixture lacks LEGION-210's implementer");
  }
  const record = {
    cause: "died" as const,
    detail: "launch failures ran out",
    at: "2126-09-22T08:47:03Z",
    attempts: { launchFailures: 4, deaths: 1, promptFailures: 0, promptRetires: 0 },
  };
  expect(failed.failure).toEqual(record);

  expect(
    LegionStateResponse.parse(state).issues["LEGION-210"]?.workers?.implementer?.claim?.failure
  ).toEqual(record);

  failed.failure = {
    cause: "unrecorded",
    detail: "launch failures ran out",
    attempts: { launchFailures: 4, deaths: 1, promptFailures: 0, promptRetires: 0 },
  };
  expect(LegionStateResponse.safeParse(state).error?.issues ?? []).toEqual([]);
  failed.failure = { ...failed.failure, cause: "exploded" };
  expect(LegionStateResponse.safeParse(state).success).toBeFalse();
  failed.failure = undefined;
  issue.holdReason = "escalated";
  issue.heldFrom = "implementing";
  expect(LegionStateResponse.parse(state).issues["LEGION-210"]).toMatchObject({
    holdReason: "escalated",
    heldFrom: "implementing",
  });
  issue.heldFrom = "unrecorded";
  expect(LegionStateResponse.safeParse(state).success).toBeFalse();
  issue.heldFrom = undefined;
  expect(LegionStateResponse.safeParse(state).error?.issues ?? []).toEqual([]);

  const claim = fixture("operator-failed-claim.json") as { failure?: Record<string, unknown> };
  expect(claim.failure).toEqual({
    cause: "launch_refused",
    detail: "launch failures ran out: resume the pane: the session table holds no such session",
    at: "2026-09-22T09:28:41Z",
    attempts: { launchFailures: 3, deaths: 0, promptFailures: 0, promptRetires: 0 },
  });
  claim.failure = { cause: "died", detail: "it died" };
  expect(LegionOperatorClaimResponse.parse(claim).failure).toEqual({
    cause: "died",
    detail: "it died",
  });
  claim.failure = undefined;
  expect(LegionOperatorClaimResponse.safeParse(claim).error?.issues ?? []).toEqual([]);
});

test("the cause set is the daemon's, word for word", () => {
  const written = fixture("failure-causes.json") as { causes: string[] };
  expect(written.causes).toEqual([...LEGION_FAILURE_CAUSES]);
});

const releasedClaimEndsNoLongerWritten = [
  "launch_uncertain",
  "retired",
  "unknown",
  "operator",
  "controller",
  "daemon",
  "exit",
  "released",
];

test("the project release's words are the daemon's, word for word", () => {
  const ends: readonly string[] = LEGION_RELEASED_CLAIM_ENDS;
  for (const word of releasedClaimEndsNoLongerWritten) {
    expect(ends, word).toContain(word);
  }
  expect(fixture("project-release-words.json")).toEqual({
    outcomes: [...LEGION_RELEASE_OUTCOMES],
    endedBy: [...LEGION_PROJECT_RELEASE_ENDERS],
    ended: ends.filter((word) => !releasedClaimEndsNoLongerWritten.includes(word)),
  });
});

// If this test fails because it is brittle, delete it.
test("every request-side object refuses a key it does not name", () => {
  const roster = exportedSchemas("request");
  const found = objectCensus(roster);
  const names = Object.keys(roster).sort();
  const nodes = found.strips.length + found.loose.length + found.refuses.length;
  console.log(
    `request roster (${names.length} schemas, ${nodes} object nodes): ${names.join(", ")}`
  );

  expect(names.length).toBeGreaterThan(0);
  expect(found.strips).toEqual([]);
  expect(found.loose).toEqual([]);
  expect(found.refuses.length).toBeGreaterThan(0);
});

test("every request the plugin sends parses and names its required fields", () => {
  const ready = fixtureBody("ready.json");
  const readyForUpdate = fixtureBody("ready-for-update.json");
  const report = LegionCapabilityReport.parse(ready.capabilities);
  const activity = {
    at: "2026-11-05T05:10:00Z",
    backgroundWork: { running: true, kinds: ["subagent"] },
    phase: { nextReminderAt: null },
  };
  const activityRequest = {
    claimToken: "legion-legion-legion-208-implementer",
    sessionId: "ses_implementer_208",
    secret: CLAIM_SECRET,
    activity,
  };
  const requests: ReadonlyArray<readonly [string, z.ZodType, Record<string, unknown>]> = [
    [
      "grant",
      LegionGrantRequest,
      { sessionId: "ses_208", secret: CLAIM_SECRET, tree: "LEGION-208", issue: "LEGION-209" },
    ],
    [
      "controller grant",
      LegionControllerGrantRequest,
      { sessionId: "ses_controller", secret: "s" },
    ],
    [
      "handoff complete",
      LegionHandoffCompleteRequest,
      {
        grantId: "grant-208",
        summary: "completed",
        verdict: "",
        commit: "abc123",
        report: '{"head":"abc123"}',
      },
    ],
    [
      "review submit",
      LegionReviewSubmitRequest,
      { grantId: "grant-208", event: "approve", body: "" },
    ],
    [
      "project pause",
      LegionProjectPauseRequest,
      { grantId: "controller-grant-1", reason: "the model provider is refusing every turn" },
    ],
    ["project resume", LegionProjectResumeRequest, { grantId: "controller-grant-1" }],
    [
      "replay one give-up",
      LegionIntakeReplayRequest,
      { grantId: "controller-grant-1", giveUp: 41 },
    ],
    [
      "replay a consumer's give-ups",
      LegionIntakeReplayRequest,
      { grantId: "controller-grant-1", consumer: "legion-go-LEGION-dispatch", throughSeq: 6044896 },
    ],
    [
      "discard one give-up",
      LegionIntakeDiscardRequest,
      {
        grantId: "controller-grant-1",
        giveUp: 41,
        reason: "the listener published a non-JSON body",
      },
    ],
    [
      "discard a consumer's give-ups",
      LegionIntakeDiscardRequest,
      {
        grantId: "controller-grant-1",
        consumer: "legion-go-LEGION-dispatch",
        throughSeq: 6044896,
        reason: "the listener published a non-JSON body",
      },
    ],
    [
      "operator project pause",
      LegionOperatorProjectPauseRequest,
      { reason: "the model provider is refusing every turn" },
    ],
    [
      "claim recovery",
      LegionClaimRequest,
      { grantId: "grant-208", claim: "legion-legion-legion-209-implementer" },
    ],
    ["pod update", LegionPodUpdateRequest, { grantId: "grant-208", issue: "LEGION-209" }],
    [
      "controller notice",
      LegionControllerNoticeRequest,
      { grantId: "controller-grant-1", key: "legion-outbox:41" },
    ],
    [
      "claim recovery of a role of the issue's plan",
      LegionClaimRequest,
      { grantId: "grant-208", claim: "legion-legion-legion-209-checker" },
    ],
    [
      "gate register",
      LegionGateRegisterRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
        version: 7,
      },
    ],
    [
      "phase backward",
      LegionPhaseBackwardRequest,
      { grantId: "grant-208", to: "implementing", reason: "test failed" },
    ],
    [
      "escalate",
      LegionEscalateRequest,
      {
        grantId: "grant-208",
        requestId: "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e",
        reason: "needs controller triage",
      },
    ],
    [
      "stall stopped",
      LegionStallStoppedRequest,
      { grantId: "grant-208", toolCallId: "toolu_01ABC", tool: "bash", stop: "exit-cap", exits: 3 },
    ],
    ["signoff", LegionSignOffRequest, { grantId: "grant-208", issue: "LEGION-208" }],
    [
      "root close",
      LegionRootCloseRequest,
      { grantId: "grant-208", issue: "LEGION-208", reason: "no change" },
    ],
    [
      "review assignment",
      LegionReviewAssignRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        repo: "acme/widgets",
        pullRequest: 42,
        head: "51de000000000000000000000000000000000042",
      },
    ],
    [
      "register plan",
      LegionPlanRegisterRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        artifactId: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
        version: 4,
        tasks: [{ id: "a", role: "implementer", needs: [] }],
      },
    ],
    ["stop task", LegionTaskStopRequest, { grantId: "grant-208", issue: "LEGION-209", task: "a" }],
    [
      "defect report",
      LegionDefectReportRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-208",
        defect: "The merged widget drops its last row.",
        head: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
      },
    ],
    [
      "defect withdrawal",
      LegionDefectWithdrawRequest,
      { grantId: "grant-208", issue: "LEGION-208", defect: "41", reason: "the fixture's own row" },
    ],
    ["ready", LegionReadyRequest, ready],
    ["ready for update", LegionReadyForUpdateRequest, readyForUpdate],
    ["capability report", LegionCapabilityReport, report],
    ["activity", LegionActivityRequest, activityRequest],
    ["activity report", LegionSessionActivity, activity],
    [
      "owed",
      LegionOwedRequest,
      {
        claimToken: "legion-legion-legion-208-tester",
        sessionId: "ses_tester_208",
        secret: CLAIM_SECRET,
      },
    ],
    [
      "claim task",
      LegionClaimTaskRequest,
      {
        claimToken: "legion-legion-legion-208-implementer",
        sessionId: "ses_implementer_208",
        secret: CLAIM_SECRET,
      },
    ],
    [
      "pod release confirmation",
      LegionPodReleaseConfirmationRequest,
      {
        grantId: "controller-grant-1",
        issue: "LEGION-208",
        podUid: "pod-a",
        reason: "The person answered the ask and lets the workspace go.",
        confirmedBy: "a person",
        source: "dispatch://ACME-1115/ask/7",
      },
    ],
    [
      "operator pod release confirmation",
      LegionOperatorPodReleaseConfirmationRequest,
      { issue: "LEGION-208", podUid: "pod-a", reason: "The operator lets the workspace go." },
    ],
  ];

  for (const [name, schema, request] of requests) {
    expect(schema.safeParse(request).success, `${name} accepts its route request`).toBeTrue();
    const [required] = Object.keys(request);
    const missing = { ...request };
    delete missing[required ?? ""];
    expect(
      schema.safeParse(missing).success,
      `${name} refuses a missing required field`
    ).toBeFalse();
  }
});

test("register_plan sends the plan's tasks, each with one role and its needs, and the roles the plan defines", () => {
  const request = {
    grantId: "grant-208",
    issue: "LEGION-209",
    artifactId: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
    version: 4,
    tasks: [
      { id: "spec", role: "planner", needs: [] },
      {
        id: "build",
        role: "porter",
        type: "implementation",
        agent: "porter-1",
        model: "model-a",
        needs: ["spec"],
        attests: [],
        workspace: "worktree" as const,
        merges: false,
        pullRequest: "https://github.com/acme/widgets/pull/42",
      },
    ],
    roles: [{ name: "porter", type: "implementation", model: "model-a", prompt: "Port it." }],
  };
  expect(LegionPlanRegisterRequest.parse(request)).toEqual(request);
  const { roles: _roles, ...withoutRoles } = request;
  expect(LegionPlanRegisterRequest.safeParse(withoutRoles).success).toBeTrue();
  const emptyRole = { ...request, roles: [{ name: "porter", type: "", prompt: "" }] };
  expect(LegionPlanRegisterRequest.safeParse(emptyRole).success).toBeTrue();

  const { tasks: _tasks, ...withoutTasks } = request;
  const task = { id: "a", role: "implementer", needs: [] };
  for (const refused of [
    withoutTasks,
    { ...request, tasks: [] },
    { ...request, tasks: [{ id: "a", needs: [] }] },
    { ...request, tasks: [{ ...task, role: "" }] },
    { ...request, tasks: [{ id: "a", role: "implementer" }] },
    { ...request, tasks: [{ ...task, steps: "implementer reviewer" }] },
    { ...request, tasks: [{ ...task, workspace: "cluster" }] },
    { ...request, tasks: [{ ...task, merges: "true" }] },
    { ...request, tasks: [{ ...task, agent: "" }] },
    { ...request, roles: [{ name: "porter", type: "implementation" }] },
    { ...request, roles: [{ name: "porter", type: "implementation", prompt: "", owner: "x" }] },
  ]) {
    expect(LegionPlanRegisterRequest.safeParse(refused).success).toBeFalse();
  }
});

test("a review assignment refuses an empty field, a head that is no full commit ID and no pull request", () => {
  const request = {
    grantId: "grant-208",
    issue: "LEGION-209",
    repo: "acme/widgets",
    pullRequest: 42,
    head: "51de000000000000000000000000000000000042",
  };
  expect(LegionReviewAssignRequest.safeParse(request).success).toBeTrue();
  for (const field of ["grantId", "issue", "repo", "head"] as const) {
    expect(LegionReviewAssignRequest.safeParse({ ...request, [field]: "" }).success).toBeFalse();
  }
  const sha256Head = `51de${"0".repeat(58)}46`;
  expect(LegionReviewAssignRequest.safeParse({ ...request, head: sha256Head }).success).toBeTrue();
  for (const head of [
    "51de0000",
    "51DE000000000000000000000000000000000042",
    sha256Head.slice(0, 63),
    sha256Head.toUpperCase(),
  ]) {
    expect(LegionReviewAssignRequest.safeParse({ ...request, head }).success).toBeFalse();
  }
  for (const pullRequest of [0, -1, 4.2]) {
    expect(LegionReviewAssignRequest.safeParse({ ...request, pullRequest }).success).toBeFalse();
  }
  expect(LegionReviewAssignRequest.safeParse({ ...request, reason: "why" }).success).toBeFalse();
});

test("a defect answer is read with every field optional and its state as a word", () => {
  const recorded = { defect: "41", state: "recorded", nextChange: 4 };
  for (const state of ["recorded", "same", "joined", "a_later_word"]) {
    expect(LegionDefectReportResponse.parse({ ...recorded, state })).toEqual({
      ...recorded,
      state,
    });
  }
  expect(LegionDefectReportResponse.parse({})).toEqual({});
  for (const wrong of [
    { defect: 41 },
    { defect: "" },
    { state: "" },
    { state: 7 },
    { nextChange: 0 },
    { nextChange: 1.5 },
    { nextChange: "4" },
  ]) {
    expect(
      LegionDefectReportResponse.safeParse({ ...recorded, ...wrong }).success,
      JSON.stringify(wrong)
    ).toBeFalse();
  }
  const withdrawn = { defect: "41", state: "withdrawn" };
  expect(LegionDefectWithdrawResponse.parse(withdrawn)).toEqual(withdrawn);
  expect(LegionDefectWithdrawResponse.parse({})).toEqual({});
  expect(LegionDefectWithdrawResponse.safeParse({ ...withdrawn, state: "" }).success).toBeFalse();
  expect(LegionDefectWithdrawResponse.safeParse({ ...withdrawn, defect: 41 }).success).toBeFalse();
});

test("the pod release records are read with every field optional and each word as a string", () => {
  const records = fixture("pod-release-confirmation.json") as {
    observations: Record<string, unknown>[];
    confirmations: Record<string, unknown>[];
  };
  expect(LegionPodReleaseRecordsResponse.parse(records)).toEqual(records);
  expect(LegionPodReleaseRecordsResponse.parse({})).toEqual({});
  expect(
    LegionPodReleaseRecordsResponse.parse({ observations: [{}], confirmations: [{}] })
  ).toEqual({
    observations: [{}],
    confirmations: [{}],
  });
  const later = {
    observations: [{ operation: "a_later_act", architectNotice: { outcome: "a later outcome" } }],
    confirmations: [{ caller: { kind: "a_later_caller" }, usedAct: "a_later_act" }],
  };
  expect(LegionPodReleaseRecordsResponse.parse(later)).toEqual(later);
  for (const wrong of [
    { observations: [{ podUid: "" }] },
    { observations: [{ observedAt: "not a time" }] },
    { observations: [{ lastReadAt: "not a time" }] },
    { observations: [{ lastEvidence: "one line" }] },
    { observations: [{ architectNotice: { outboxId: 0 } }] },
    { confirmations: [{ id: "3" }] },
    { confirmations: [{ confirmedBy: "" }] },
    { confirmations: [{ startedRow: -1 }] },
  ]) {
    expect(
      LegionPodReleaseRecordsResponse.safeParse(wrong).success,
      JSON.stringify(wrong)
    ).toBeFalse();
  }
});

const CLOSE_WAIT = {
  since: "2026-11-27T06:00:00Z",
  beneath: [{ key: "LEGION-209", status: "in_progress", since: "2026-11-27T06:00:00Z" }],
  openChildren: [{ key: "LEGION-210", status: "backlog", since: "2026-11-27T06:01:00Z" }],
  checks: [
    {
      id: "c-after",
      when: "after_merge",
      answer: "no",
      reason: "no_result",
      since: "2026-11-27T06:00:00Z",
    },
  ],
  production: {
    state: "open",
    generation: 3,
    merge: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
    outcome: "pending",
    nextLookAt: "2026-11-27T09:00:00Z",
    since: "2026-11-27T06:00:00Z",
  },
  defects: [
    {
      id: "41",
      kind: "defect",
      role: "merger",
      text: "The merged widget drops its last row.",
      head: "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b",
      check: "c-after",
      since: "2026-11-27T06:02:00Z",
    },
  ],
  pullRequests: [
    { repo: "acme/gadgets", number: 7, hold: "unread", since: "2026-12-05T09:00:00Z" },
    { repo: "acme/gadgets", number: 8, hold: "open", since: "2026-12-05T09:00:00Z" },
  ],
  nextChanges: 1,
  unapproved: { checks: ["c-removed"], since: "2026-11-27T06:00:00Z" },
  unread: { cause: "no_read", since: "2026-11-27T06:00:00Z" },
};

test("an issue in verifying carries what its close waits on, every member optional and no word enumerated", () => {
  const state = fixture("state.json") as { issues: Record<string, Record<string, unknown>> };
  const waiting = state.issues["LEGION-208"];
  if (waiting === undefined) {
    throw new Error("state fixture lacks LEGION-208");
  }
  waiting.phase = "verifying";
  const closeWait = {
    ...CLOSE_WAIT,
    productionChecks: [
      { ...CLOSE_WAIT.production, openedAt: "2026-11-25T08:00:00Z" },
      { generation: 3, merge: "second-merge", state: "open", openedAt: "2026-11-25T09:00:00Z" },
    ],
  };
  waiting.closeWait = structuredClone(closeWait);
  const parsed = LegionStateResponse.parse(state);
  expect(parsed.issues["LEGION-208"]?.phase).toBe("verifying");
  expect(parsed.issues["LEGION-208"]?.closeWait).toEqual(closeWait);

  const parses = () => LegionStateResponse.safeParse(state).success;
  waiting.closeWait = {};
  expect(parses()).toBeTrue();
  waiting.closeWait = {
    ...CLOSE_WAIT,
    checks: [{ ...CLOSE_WAIT.checks[0], when: "a_later_when", answer: "a_later_answer" }],
    production: { ...CLOSE_WAIT.production, state: "a_later_state", outcome: "a_later_outcome" },
    defects: [{ ...CLOSE_WAIT.defects[0], kind: "a_later_kind" }],
    unread: { ...CLOSE_WAIT.unread, cause: "a_later_cause" },
  };
  expect(parses()).toBeTrue();
  waiting.closeWait = {
    ...CLOSE_WAIT,
    beneath: [{ ...CLOSE_WAIT.beneath[0], status: "" }],
    openChildren: [{ ...CLOSE_WAIT.openChildren[0], status: "" }],
    checks: [{ ...CLOSE_WAIT.checks[0], id: "", when: "", answer: "", reason: "" }],
    production: { ...CLOSE_WAIT.production, state: "", merge: "", outcome: "" },
    defects: [
      { ...CLOSE_WAIT.defects[0], id: "", kind: "", role: "", text: "", head: "", check: "" },
    ],
    unapproved: { ...CLOSE_WAIT.unapproved, checks: [""] },
    unread: { ...CLOSE_WAIT.unread, cause: "" },
  };
  expect(parses()).toBeTrue();
  for (const wrong of [
    { since: "the evening" },
    { nextChanges: -1 },
    { nextChanges: 1.5 },
    { production: { ...CLOSE_WAIT.production, generation: "3" } },
    { productionChecks: [{ openedAt: "not a timestamp" }] },
    { beneath: [{ ...CLOSE_WAIT.beneath[0], key: "not an issue key" }] },
    { defects: [{ ...CLOSE_WAIT.defects[0], text: 7 }] },
    { pullRequests: [{ ...CLOSE_WAIT.pullRequests[0], number: "7" }] },
    { unapproved: { ...CLOSE_WAIT.unapproved, checks: "c-removed" } },
  ]) {
    waiting.closeWait = { ...CLOSE_WAIT, ...wrong };
    expect(parses(), JSON.stringify(wrong)).toBeFalse();
  }
  delete waiting.closeWait;
  expect(parses()).toBeTrue();
});

const BRANCH_REFUSED = {
  row: 121,
  write: "move",
  kind: "no-node-id",
  reason: "read the node id of acme/widgets: GitHub named none",
  at: "2026-11-27T21:30:00Z",
};

test("an issue whose branch row was refused for good carries the refusal, every member optional and no word enumerated", () => {
  const state = fixture("state.json") as { issues: Record<string, Record<string, unknown>> };
  const refused = state.issues["LEGION-208"];
  if (refused === undefined) {
    throw new Error("state fixture lacks LEGION-208");
  }
  refused.branchRefused = structuredClone(BRANCH_REFUSED);
  const parsed = LegionStateResponse.parse(state);
  expect(parsed.issues["LEGION-208"]?.branchRefused).toEqual(BRANCH_REFUSED);

  const parses = () => LegionStateResponse.safeParse(state).success;
  refused.branchRefused = {};
  expect(parses()).toBeTrue();
  refused.branchRefused = { ...BRANCH_REFUSED, write: "a_later_write", kind: "a_later_kind" };
  expect(parses()).toBeTrue();
  for (const wrong of [{ row: -1 }, { row: 1.5 }, { at: "the evening" }, { reason: 7 }]) {
    refused.branchRefused = { ...BRANCH_REFUSED, ...wrong };
    expect(parses(), JSON.stringify(wrong)).toBeFalse();
  }
  delete refused.branchRefused;
  expect(parses()).toBeTrue();
});

test("a field the plugin reads cannot be dropped, and a field it does not read can", () => {
  const unread = fixture("state.json") as { admission: Record<string, unknown> };
  delete unread.admission.waiting;
  expect(LegionStateResponse.safeParse(unread).success).toBeTrue();

  const read = fixture("state.json") as Record<string, unknown>;
  delete read.issues;
  const refused = LegionStateResponse.safeParse(read);
  expect(refused.success).toBeFalse();
  expect(refused.error?.issues[0]?.path.join(".")).toBe("issues");
});

test("what a claim owes names its work exactly when it owes some", () => {
  const owed = { owes: true, work: "the testing phase of LEGION-208" };
  expect(LegionOwedResponse.safeParse(owed).error?.issues ?? []).toEqual([]);
  expect(
    LegionOwedResponse.safeParse({ owes: true, work: "the production check of LEGION-208" }).success
  ).toBeTrue();
  expect(LegionOwedResponse.safeParse({ owes: false, work: "" }).success).toBeTrue();

  expect(LegionOwedResponse.safeParse({ owes: true, work: "" }).success).toBeFalse();
  expect(
    LegionOwedResponse.safeParse({ owes: false, work: "the testing phase of LEGION-208" }).success
  ).toBeFalse();
  expect(LegionOwedResponse.safeParse({ owes: false }).success).toBeFalse();
  expect(LegionOwedResponse.safeParse({ work: "" }).success).toBeFalse();
});

test("what a claim owes may name its work by a workId, and only owed work carries one", () => {
  const older = { owes: true, work: "the testing phase of LEGION-208" };
  const olderParsed = LegionOwedResponse.safeParse(older);
  expect(olderParsed.error?.issues ?? []).toEqual([]);
  expect(olderParsed.data).toEqual(older);
  expect(olderParsed.data?.workId).toBeUndefined();
  expect(LegionOwedResponse.safeParse({ owes: false, work: "" }).success).toBeTrue();

  const identified = { ...older, workId: "work-7c2e" };
  const parsed = LegionOwedResponse.safeParse(identified);
  expect(parsed.error?.issues ?? []).toEqual([]);
  expect(parsed.data).toEqual(identified);
  expect(parsed.data?.workId).toBe("work-7c2e");

  const unowed = LegionOwedResponse.safeParse({ owes: false, work: "", workId: "work-7c2e" });
  expect(unowed.success).toBeFalse();
  expect(unowed.error?.issues.map((issue) => issue.path.join("."))).toEqual(["workId"]);
  expect(LegionOwedResponse.safeParse({ ...older, workId: "" }).success).toBeFalse();
  expect(LegionOwedResponse.safeParse({ ...older, workId: 7 }).success).toBeFalse();
});

// If this test fails because it is brittle, delete it.
test("the state goldens carry the pause that stands and the last pause, and both keys may be absent", () => {
  const paused = LegionStateResponse.parse(fixture("state-paused.json"));
  const asked = "2126-09-22T09:18:00Z";
  const stop = (issue: string, role: "architect" | "implementer" | "reviewer") => ({
    claim: `legion-legion-${issue.toLowerCase()}-${role}`,
    issue,
    role,
    askedAt: asked,
  });
  expect(paused.paused).toEqual({
    id: 1,
    since: asked,
    by: { kind: "controller", session: "ses_controller" },
    reason: "the model provider is refusing every turn",
    waitsOn: [
      stop("LEGION-207", "implementer"),
      stop("LEGION-208", "architect"),
      stop("LEGION-208", "implementer"),
      stop("LEGION-218", "implementer"),
      stop("LEGION-218", "reviewer"),
      stop("LEGION-219", "implementer"),
      stop("LEGION-219", "reviewer"),
      stop("LEGION-220", "implementer"),
    ],
    held: [
      {
        id: 4,
        kind: "supervise",
        issue: "LEGION-208",
        claim: "legion-legion-legion-208-architect",
        waitedSeconds: 160,
      },
      { id: 5, kind: "notice", issue: "LEGION-208", waitedSeconds: 7 },
    ],
  });
  expect(paused.lastPause).toBeUndefined();
  expect(LegionStateResponse.parse(fixture("state.json")).paused).toBeUndefined();

  const running = LegionStateResponse.parse(fixture("state-last-pause.json"));
  expect(running.paused).toBeUndefined();
  expect(running.lastPause).toEqual({
    id: 1,
    since: "2026-11-15T09:00:00Z",
    by: { kind: "operator" },
    reason: "the model provider is refusing every turn",
    endedAt: "2026-11-15T09:41:30Z",
    endedBy: { kind: "controller", session: "ses_controller" },
  });

  const { paused: standing, ...neither } = fixtureBody("state-paused.json");
  const served = LegionStateResponse.safeParse(neither);
  expect(served.error?.issues ?? []).toEqual([]);

  if (!isJsonObject(standing)) {
    throw new Error("state-paused fixture lacks its pause");
  }
  const byOperator = { ...standing, by: { kind: "operator", session: "ses_operator" } };
  expect(LegionStateResponse.parse({ ...neither, paused: byOperator }).paused?.by).toEqual({
    kind: "operator",
  });
  const { waitsOn: _waitsOn, ...withoutWaitsOn } = standing;
  const { held: _held, ...withoutHeld } = standing;
  const refusedPauses = [
    { ...standing, by: { kind: "controller" } },
    { ...standing, by: { kind: "controller", session: "" } },
    { ...standing, by: { kind: "architect", session: "ses_architect" } },
    { ...standing, reason: "" },
    withoutWaitsOn,
    withoutHeld,
  ];
  for (const refused of refusedPauses) {
    expect(
      LegionStateResponse.safeParse({ ...neither, paused: refused }).success,
      JSON.stringify(refused)
    ).toBeFalse();
  }

  const { lastPause: last, ...runningWithout } = fixtureBody("state-last-pause.json");
  if (!isJsonObject(last)) {
    throw new Error("state-last-pause fixture lacks its last pause");
  }
  const { endedAt: _endedAt, ...withoutEndedAt } = last;
  const { endedBy: _endedBy, ...withoutEndedBy } = last;
  for (const refused of [withoutEndedAt, withoutEndedBy]) {
    expect(
      LegionStateResponse.safeParse({ ...runningWithout, lastPause: refused }).success,
      JSON.stringify(refused)
    ).toBeFalse();
  }
});

// If this test fails because it is brittle, delete it.
test("the pause goldens answer the pause begun and the pause ended, and each refusal names what its code names", () => {
  const pause = {
    id: 7,
    since: "2026-11-15T09:00:00Z",
    by: { kind: "operator" },
    reason: "the model provider is refusing every turn",
  };
  const ended = {
    ...pause,
    endedAt: "2026-11-15T09:41:30Z",
    endedBy: { kind: "controller", session: "ses_controller" },
  };
  expect<unknown>(LegionProjectPauseResponse.parse(fixture("project-pause.json"))).toEqual({
    pause,
  });
  expect<unknown>(LegionProjectResumeResponse.parse(fixture("project-resume.json"))).toEqual({
    pause: ended,
    released: 3,
  });
  expect(
    LegionProjectResumeResponse.safeParse({ ...fixtureBody("project-pause.json"), released: 0 })
      .success
  ).toBeTrue();
  for (const refused of [
    { pause: ended, released: -1 },
    { pause: { ...ended, endedAt: "yesterday" }, released: 3 },
    { pause: { ...ended, endedBy: { kind: "controller" } }, released: 3 },
  ]) {
    expect(
      LegionProjectResumeResponse.safeParse(refused).success,
      JSON.stringify(refused)
    ).toBeFalse();
  }

  const refusals: ReadonlyArray<readonly [string, string, Record<string, unknown>]> = [
    ["project-pause-no-workflow.json", "PAUSE_UNAVAILABLE", {}],
    ["project-pause-refused.json", "PROJECT_ALREADY_PAUSED", { pause }],
    ["project-paused.json", "PROJECT_PAUSED", { pause }],
    ["project-resume-refused.json", "PROJECT_NOT_PAUSED", { lastPause: ended }],
    ["project-pause-releasing.json", "PROJECT_RELEASING", {}],
    ["project-release-paused.json", "PROJECT_PAUSED", { pause }],
  ];
  for (const [name, code, named] of refusals) {
    const { code: refusedWith, error, ...rest } = LegionPauseFailureResponse.parse(fixture(name));
    expect(refusedWith, name).toBe(code);
    expect<unknown>(rest, name).toEqual(named);
    expect(Object.keys(rest), name).toEqual(Object.keys(named));
    expect(LegionErrorResponse.parse(fixture(name)), name).toEqual({ code, error });
  }
  expect(LegionErrorResponse.parse(fixture("project-pause-reason-required.json")).code).toBe(
    "PAUSE_REASON_REQUIRED"
  );
});

test("a set of the P0 bound takes a bound from 1 to 2147483647 and refuses one past either end", () => {
  const grantId = "controller-grant-1";
  const reason = "the P0 issues outran the gateway";
  for (const [bound, taken] of [
    [1, true],
    [2147483647, true],
    [0, false],
    [2147483648, false],
  ] as const) {
    expect(
      LegionProjectP0BoundRequest.safeParse({ grantId, bound, reason }).success,
      `${bound}`
    ).toBe(taken);
    expect(
      LegionOperatorProjectP0BoundRequest.safeParse({ bound, reason }).success,
      `${bound}`
    ).toBe(taken);
    expect(LegionP0BoundResponse.safeParse({ bound, configured: bound }).success, `${bound}`).toBe(
      taken
    );
  }
});

test("the state reader accepts the project release", () => {
  const base = fixtureBody("state.json");
  expect(LegionStateResponse.parse(base).projectRelease).toBeUndefined();
  const projectRelease = fixture("project-release.json");
  expect(LegionStateResponse.parse({ ...base, projectRelease }).projectRelease).toEqual(
    LegionProjectReleaseResponse.parse(projectRelease)
  );
});

test("a project release's asked role and stopped claim take any role of the step grammar", () => {
  const release = (asked: string, stopped: string) => ({
    result: {
      sandboxes: [
        {
          name: "legion-legion-legion-213",
          kind: "issue",
          issue: "LEGION-213",
          outcome: "waiting",
          asked: [{ token: `legion-legion-legion-213-${asked}`, role: asked }],
        },
      ],
      claims: [{ role: stopped, ended: "project_release", bootStarts: true }],
    },
  });
  for (const [asked, stopped] of [
    ["checker", "checker"],
    ["implementer", "controller"],
  ] as const) {
    expect(
      LegionProjectReleaseResponse.safeParse(release(asked, stopped)).success,
      `${asked} asked, ${stopped} stopped`
    ).toBeTrue();
  }
  for (const [asked, stopped] of [
    ["controller", "checker"],
    ["Checker", "checker"],
    ["checker", "Checker"],
  ] as const) {
    expect(
      LegionProjectReleaseResponse.safeParse(release(asked, stopped)).success,
      `${asked} asked, ${stopped} stopped`
    ).toBeFalse();
  }
});

test("a project release's asked entry takes an optional non-empty claim token", () => {
  const release = (asked: unknown[]) => ({
    result: {
      sandboxes: [
        {
          name: "legion-legion-legion-214",
          kind: "issue",
          issue: "LEGION-214",
          outcome: "waiting",
          asked,
        },
      ],
      claims: [],
    },
  });
  expect(
    LegionProjectReleaseResponse.safeParse(
      release([
        { token: "legion-legion-legion-214-implementer-1", role: "implementer" },
        { token: "legion-legion-legion-214-implementer-2", role: "implementer", bound: true },
        { role: "implementer" },
      ])
    ).success
  ).toBeTrue();
  expect(
    LegionProjectReleaseResponse.safeParse(release([{ token: "", role: "implementer" }])).success
  ).toBeFalse();
});

test("a replay or a discard names one form of selection, and a discard names its reason", () => {
  const grantId = "controller-grant-1";
  const reason = "the listener published a non-JSON body";
  const refused = [
    { grantId },
    { grantId, giveUp: 41, consumer: "legion-go-LEGION-dispatch", throughSeq: 6044896 },
    { grantId, consumer: "legion-go-LEGION-dispatch" },
    { grantId, throughSeq: 6044896 },
    { grantId, consumer: "legion-go-LEGION-dispatch", throughSeq: 0 },
    { grantId, giveUp: 0 },
  ];
  for (const selection of refused) {
    expect(
      LegionIntakeReplayRequest.safeParse(selection).success,
      JSON.stringify(selection)
    ).toBeFalse();
    expect(
      LegionIntakeDiscardRequest.safeParse({ ...selection, reason }).success,
      JSON.stringify(selection)
    ).toBeFalse();
  }
  expect(LegionIntakeDiscardRequest.safeParse({ grantId, giveUp: 41 }).success).toBeFalse();
  expect(
    LegionIntakeDiscardRequest.safeParse({ grantId, giveUp: 41, reason: "" }).success
  ).toBeFalse();
  expect(LegionIntakeReplayRequest.safeParse({ grantId, giveUp: 41, reason }).success).toBeFalse();
});

test("a locator keeps the runtime's nested shape and drops what is not in it", () => {
  const flat = fixture("operator-claim.json") as { locator: Record<string, unknown> };
  flat.locator = {
    runtime: "tmux",
    claim: "legion-legion-legion-209-implementer",
    incarnation: "40217:9551230",
    window: "@7",
    pane: "%23",
  };
  expect(LegionOperatorClaimResponse.parse(flat).locator).toEqual({
    runtime: "tmux",
    claim: "legion-legion-legion-209-implementer",
    incarnation: "40217:9551230",
  });

  const sandbox = fixture("operator-claim.json") as { locator: Record<string, unknown> };
  sandbox.locator = { ...sandbox.locator, runtime: "sandbox" };
  expect(LegionOperatorClaimResponse.parse(sandbox).locator).not.toHaveProperty("tmux");

  const unnamed = fixture("operator-claim.json") as { locator: Record<string, unknown> };
  unnamed.locator = { ...unnamed.locator, runtime: "docker" };
  expect(LegionOperatorClaimResponse.safeParse(unnamed).success).toBeFalse();
});

test("a claim carries one of the claim words and whether it is in a turn", () => {
  for (const word of ["queued", "starting", "running", "failed to start"]) {
    const operator = { ...fixtureBody("operator-claim.json"), state: word, inTurn: false };
    expect(LegionOperatorClaimResponse.safeParse(operator).error?.issues ?? [], word).toEqual([]);
  }
  const { inTurn: _inTurn, ...withoutInTurn } = fixtureBody("operator-claim.json");
  expect(LegionOperatorClaimResponse.safeParse(withoutInTurn).success).toBeFalse();
  expect(
    LegionOperatorClaimResponse.safeParse({ ...fixtureBody("operator-claim.json"), inTurn: "yes" })
      .success
  ).toBeFalse();

  const state = fixture("state.json") as {
    issues: Record<string, { architect?: Record<string, unknown> }>;
  };
  const architect = state.issues["LEGION-208"]?.architect;
  if (architect === undefined) {
    throw new Error("state fixture lacks LEGION-208's architect");
  }
  expect(architect.inTurn).toBeBoolean();
  delete architect.inTurn;
  expect(LegionStateResponse.safeParse(state).error?.issues ?? []).toEqual([]);
  architect.inTurn = 1;
  expect(LegionStateResponse.safeParse(state).success).toBeFalse();
});

test("a claim, a registration and an operator's claim take a role of the issue's plan", () => {
  const registration = { ...fixtureBody("register.json"), role: "checker" };
  expect(LegionRegisterResponse.safeParse(registration).error?.issues ?? []).toEqual([]);

  const operatorClaim = { ...fixtureBody("operator-claim.json"), role: "checker" };
  expect(LegionOperatorClaimResponse.safeParse(operatorClaim).error?.issues ?? []).toEqual([]);

  const waking = LegionStateResponse.shape.wakesWaiting.unwrap().element;
  expect(
    waking.safeParse({
      claim: "legion-legion-legion-241-checker",
      issue: "LEGION-241",
      role: "checker",
      kind: "launch",
      dueAt: "2026-11-17T12:00:00Z",
    }).success
  ).toBeTrue();
  const stop = LegionStateResponse.shape.paused.unwrap().shape.waitsOn.element;
  expect(
    stop.safeParse({
      claim: "legion-legion-legion-241-checker",
      issue: "LEGION-241",
      role: "checker",
    }).success
  ).toBeTrue();
  expect(stop.safeParse({ issue: "LEGION-241", role: "checker" }).success).toBeFalse();

  expect(
    LegionRegisterResponse.safeParse({ ...registration, role: "Checker" }).success
  ).toBeFalse();
});

function stateMessage() {
  const state = fixture("state.json") as {
    admission: unknown;
    settings: unknown;
    daemon: { schemaVersion: number; stateId: string };
  };
  return {
    project: "INFRA",
    run: "0b9f6a52-4c1e-4f0e-9a51-7d3c2b1a0e9f",
    stateId: state.daemon.stateId,
    firstSeq: 41,
    seq: 43,
    at: "2026-11-18T16:00:00.123456Z",
    events: [
      {
        seq: 41,
        kind: "change",
        issue: "INFRA-12",
        changes: [
          { field: "phase", old: "awaiting_person", new: "planning" },
          { field: "tree", old: null, new: "INFRA-12" },
          { field: "slot", old: null, new: 0 },
          {
            field: "waitingOn",
            old: { kind: "ask", ask: "ask-7", since: "2026-11-18T15:00:00Z" },
            new: null,
          },
          { field: "claim", role: "implementer", old: null, new: "launching" },
          { field: "generation", old: null, new: 1 },
          { field: "designGate", step: "spec", old: null, new: "closed" },
        ],
      },
      { seq: 42, kind: "admission", admission: state.admission },
      {
        seq: 43,
        kind: "boot",
        settings: state.settings,
        schemaVersion: state.daemon.schemaVersion,
      },
    ],
  };
}

function changeMessage(change: Record<string, unknown>) {
  return {
    ...stateMessage(),
    seq: 41,
    events: [{ seq: 41, kind: "change", issue: "INFRA-12", changes: [change] }],
  };
}

test("a state message carries a change, an admission block and a boot", () => {
  const message = stateMessage();
  expect(legionStateMessage.safeParse(message).error?.issues ?? []).toEqual([]);
  expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  for (const event of message.events) {
    const alone = { ...message, firstSeq: event.seq, seq: event.seq, events: [event] };
    expect(legionStateMessage.safeParse(alone).error?.issues ?? [], event.kind).toEqual([]);
    expect<unknown>(legionStateMessage.parse(alone)).toEqual(alone);
  }
});

test("state responses and boot events accept an optional boolean blocker_merge_ends_wait", () => {
  for (const [name, schema] of [
    ["state.json", LegionStateResponse],
    ["observed-state.json", LegionObservedStateResponse],
  ] as const) {
    const state = fixture(name) as { settings: Record<string, unknown> };
    expect(schema.parse(state).settings?.blocker_merge_ends_wait, name).toBeUndefined();
    for (const enabled of [true, false]) {
      state.settings.blocker_merge_ends_wait = enabled;
      expect(schema.parse(state).settings?.blocker_merge_ends_wait, name).toBe(enabled);
    }
    state.settings.blocker_merge_ends_wait = "true";
    expect(schema.safeParse(state).success, name).toBeFalse();
  }

  const boot = {
    seq: 1,
    kind: "boot",
    schemaVersion: 1,
    settings: { blocker_merge_ends_wait: true },
  };
  const message = { ...stateMessage(), firstSeq: 1, seq: 1, events: [boot] };
  expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  expect(
    legionStateMessage.safeParse({
      ...message,
      events: [{ ...boot, settings: { blocker_merge_ends_wait: "true" } }],
    }).success
  ).toBeFalse();
});

test("a state change names a role exactly for a claim, and a value of its own field", () => {
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "claim", old: "working", new: "idle" }))
      .success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "phase", role: "implementer", old: "planning", new: "implementing" })
    ).success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "status", old: "todo", new: "in_progress" })
    ).success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "slot", old: null, new: "implementing" }))
      .success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "phase", old: null, new: "planning" }))
      .success
  ).toBeTrue();
});

test("a state change carries the issue generation as a positive integer", () => {
  const message = changeMessage({ field: "generation", old: 1, new: 2 });
  expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  for (const value of [0, -1, 1.5, "2", "open"]) {
    expect(
      legionStateMessage.safeParse(changeMessage({ field: "generation", old: 1, new: value }))
        .success
    ).toBeFalse();
  }
});

test("a state change carries the step role and a claim of a role the issue's plan defines", () => {
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "stepRole", old: "checker", new: "linter" })
    ).success
  ).toBeTrue();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "stepRole", old: "linter", new: null }))
      .success
  ).toBeTrue();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "claim", role: "checker", old: null, new: "working" })
    ).success
  ).toBeTrue();
  expect(
    legionStateMessage.safeParse(changeMessage({ field: "stepRole", old: null, new: "Checker" }))
      .success
  ).toBeFalse();
  expect(
    legionStateMessage.safeParse(
      changeMessage({ field: "claim", role: "controller", old: null, new: "working" })
    ).success
  ).toBeFalse();
});

test("a state change carries a claim's word and whether it is in a turn, and may name no field", () => {
  const parses = (change: Record<string, unknown>) =>
    legionStateMessage.safeParse(changeMessage(change)).success;
  expect(
    parses({ field: "claim", role: "implementer", old: "starting", new: "running" })
  ).toBeTrue();
  expect(
    parses({ field: "claim", role: "implementer", old: "running", new: "failed to start" })
  ).toBeTrue();
  expect(parses({ field: "inTurn", role: "implementer", old: false, new: true })).toBeTrue();
  expect(parses({ field: "inTurn", role: "checker", old: null, new: false })).toBeTrue();
  expect(parses({ field: "inTurn", old: true, new: false })).toBeFalse();
  expect(parses({ field: "inTurn", role: "implementer", old: false, new: "running" })).toBeFalse();
  expect(parses({ field: "claim", role: "implementer", old: null, new: true })).toBeFalse();

  const none = {
    ...stateMessage(),
    seq: 41,
    events: [{ seq: 41, kind: "change", issue: "INFRA-12", changes: [] }],
  };
  expect(legionStateMessage.safeParse(none).error?.issues ?? []).toEqual([]);
  expect<unknown>(legionStateMessage.parse(none)).toEqual(none);
});

test("a state change carries one step's design-gate answer and names that step", () => {
  for (const change of [
    { field: "designGate", step: "spec", old: null, new: "closed" },
    { field: "designGate", step: "criteria", old: "closed", new: "open" },
    { field: "designGate", step: "spec", old: "open", new: null },
  ]) {
    const message = changeMessage(change);
    expect(legionStateMessage.safeParse(message).error?.issues ?? [], change.step).toEqual([]);
    expect<unknown>(legionStateMessage.parse(message)).toEqual(message);
  }
  for (const change of [
    { field: "designGate", old: "closed", new: "open" },
    { field: "designGate", step: "decisions", old: "closed", new: "open" },
    { field: "designGate", step: "spec", old: "closed", new: "approved" },
    { field: "designGate", step: "spec", role: "architect", old: "closed", new: "open" },
    { field: "phase", step: "spec", old: "planning", new: "implementing" },
  ]) {
    expect(
      legionStateMessage.safeParse(changeMessage(change)).success,
      JSON.stringify(change)
    ).toBeFalse();
  }
});

test("a state message's events run from firstSeq to seq, under a project key", () => {
  const message = stateMessage();
  expect(legionStateMessage.safeParse({ ...message, firstSeq: 44 }).success).toBeFalse();
  expect(
    legionStateMessage.safeParse({ ...message, events: [message.events[0], message.events[2]] })
      .success
  ).toBeFalse();
  expect(legionStateMessage.safeParse({ ...message, project: "infra" }).success).toBeFalse();
});

test("a state message says the transaction goes on only with more: true", () => {
  const message = stateMessage();
  const goesOn = { ...message, more: true };
  expect(legionStateMessage.safeParse(goesOn).error?.issues ?? []).toEqual([]);
  expect<unknown>(legionStateMessage.parse(goesOn)).toEqual(goesOn);
  expect(legionStateMessage.safeParse({ ...message, more: false }).success).toBeFalse();
});

test("sign_off and request_backward_move take an optional non-empty task", () => {
  const cases = [
    [
      "phase backward",
      LegionPhaseBackwardRequest,
      { grantId: "grant-208", to: "implementing", reason: "needs another pass" },
    ],
    ["signoff", LegionSignOffRequest, { grantId: "grant-208", issue: "LEGION-208" }],
  ] as const;
  for (const [name, schema, base] of cases) {
    expect(schema.safeParse(base).success, `${name} without task`).toBeTrue();
    expect(schema.parse({ ...base, task: "a" }), `${name} with task`).toMatchObject({ task: "a" });
    expect(schema.safeParse({ ...base, task: "" }).success, `${name} empty task`).toBeFalse();
    expect(schema.safeParse({ ...base, task: 7 }).success, `${name} non-string task`).toBeFalse();
  }
});

test("claim actions require a non-empty claim token and accept no other selector", () => {
  const grantId = "grant-208";
  const request = { grantId, claim: "legion-legion-legion-209-implementer-2" };
  expect(LegionClaimRequest.parse(request)).toEqual(request);
  for (const body of [
    { grantId },
    { grantId, claim: "" },
    { grantId, claim: 7 },
    { ...request, issue: "LEGION-209" },
    { ...request, role: "implementer" },
    { ...request, planTask: "b" },
  ]) {
    expect(LegionClaimRequest.safeParse(body).success).toBeFalse();
  }
});
