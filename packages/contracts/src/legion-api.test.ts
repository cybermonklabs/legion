import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { EnvelopeSchema } from "./envelope";
import * as legionApi from "./legion-api";
import {
  LEGION_FAILURE_CAUSES,
  LEGION_PROJECT_RELEASE_ENDERS,
  LEGION_RELEASE_OUTCOMES,
  LEGION_RELEASED_CLAIM_ENDS,
  LegionAgentActionResponse,
  LegionClaimRequest,
  LegionCompactResponse,
  LegionControllerCredentialResponse,
  LegionControllerGrantRequest,
  LegionControllerNoticeRequest,
  LegionControllerNoticeResponse,
  LegionControllerRegisterResponse,
  LegionControllerSecretResponse,
  LegionErrorResponse,
  LegionFreshSessionResponse,
  LegionGrantResponse,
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
  LegionOperatorProjectP0BoundRequest,
  LegionOperatorProjectPauseRequest,
  LegionP0BoundResponse,
  LegionPauseFailureResponse,
  LegionPlanRegisterRequest,
  LegionPlanRegisterResponse,
  LegionPodUpdateRequest,
  LegionPodUpdateResponse,
  LegionProjectP0BoundRequest,
  LegionProjectPauseRequest,
  LegionProjectPauseResponse,
  LegionProjectReleaseResponse,
  LegionProjectResumeRequest,
  LegionProjectResumeResponse,
  LegionRegisterResponse,
  LegionStateResponse,
  legionStateMessage,
  legionWorkerMessage,
} from "./legion-api";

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

const stateProjectionHistoryRow = z.strictObject({
  commit: z.number().int().nonnegative(),
  issue: z.string(),
  at: LegionInstant,
});

const stateProjectionGolden = z.strictObject({
  initial: z.strictObject({ at: LegionInstant, state: LegionObservedStateResponse }),
  commits: z
    .array(
      z.strictObject({
        name: z.string().min(1),
        at: LegionInstant,
        messages: z.array(EnvelopeSchema).min(1),
        state: LegionObservedStateResponse,
      })
    )
    .min(1),
  final: LegionObservedStateResponse,
  history: z
    .array(
      z.union([
        stateProjectionHistoryRow.extend({
          field: z.literal("admission"),
          value: LegionObservedStateResponse.shape.admission,
        }),
        stateProjectionHistoryRow.extend({
          field: z.literal("settings"),
          value: LegionObservedStateResponse.shape.settings,
        }),
        stateProjectionHistoryRow.extend({
          field: z
            .string()
            .min(1)
            .refine((field) => field !== "admission" && field !== "settings"),
          value: legionStateMessage.shape.events.element.options[0].shape.changes.element.shape.new,
        }),
      ])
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
});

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
  "state-projection.json": stateProjectionGolden,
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
  "register-controller.json": LegionControllerRegisterResponse,
  "controller-notice.json": LegionControllerNoticeResponse,
  "controller-secret.json": LegionControllerSecretResponse,
  "controller-github-credential.json": LegionControllerCredentialResponse,
  "error.json": LegionErrorResponse,
  "operator-claim.json": LegionOperatorClaimResponse,
  "operator-failed-claim.json": LegionOperatorClaimResponse,
  "operator-claims.json": LegionOperatorClaimsResponse,
  "project-release.json": LegionProjectReleaseResponse,
  "operator-claims-page.json": LegionOperatorClaimsResponse,
  "grant.json": LegionGrantResponse,
  "fresh-session.json": LegionFreshSessionResponse,
  "compact.json": LegionCompactResponse,
  "agent-stop.json": LegionAgentActionResponse,
  "agent-retry.json": LegionAgentActionResponse,
  "issue-pod-update.json": LegionPodUpdateResponse,
  "plan-register.json": LegionPlanRegisterResponse,
  "plan-register-cancellations-request.json": legionApi.LegionPlanRegisterRequest,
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
  "claim-first-turn-bound.json": z.strictObject({
    claimFirstTurnBoundMs: z.number().int().nonnegative(),
  }),
  "failure-causes.json": z.strictObject({ causes: z.array(z.enum(LEGION_FAILURE_CAUSES)) }),
  "project-release-words.json": z.strictObject({
    outcomes: z.array(z.enum(LEGION_RELEASE_OUTCOMES)),
    endedBy: z.array(z.enum(LEGION_PROJECT_RELEASE_ENDERS)),
    ended: z.array(z.enum(LEGION_RELEASED_CLAIM_ENDS)),
  }),
};

const messageSchemas: Record<string, z.ZodType> = {
  "state-events.json": legionStateMessage,
};

function fixture(name: string): unknown {
  return JSON.parse(readFileSync(path.join(fixtureDir, name), "utf8"));
}

function isJsonObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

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
    const file = fixture(name);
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

const CENSUS_LEAF_KINDS: Record<string, true> = {
  boolean: true,
  enum: true,
  literal: true,
  never: true,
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
test("register_plan answers what its version added and each task with its steps, its needs and the act it runs", () => {
  expect(LegionPlanRegisterResponse.parse(fixture("plan-register.json"))).toEqual({
    plan: {
      version: 4,
      added: ["a"],
      tasks: [
        {
          id: "a",
          steps: ["implementer", "reviewer"],
          needs: [],
          running: [{ kind: "step", place: 1, role: "implementer" }],
        },
      ],
    },
  });
  const none = { plan: { version: 1, tasks: [{ id: "a", steps: [] }] } };
  expect(LegionPlanRegisterResponse.parse(none)).toEqual(none);
  const typedTask = {
    plan: {
      version: 1,
      tasks: [{ id: "a", role: "implementer", agent: "deep", model: "opus", steps: [], needs: [] }],
    },
  };
  expect(LegionPlanRegisterResponse.parse(typedTask)).toEqual(typedTask);
  const several = {
    plan: {
      version: 2,
      added: ["b"],
      tasks: [
        { id: "a", steps: ["implementer"], needs: [] },
        { id: "b", steps: ["implementer", "reviewer"], needs: ["a"] },
      ],
    },
  };
  expect(LegionPlanRegisterResponse.parse(several)).toEqual(several);
  const addsNone = { plan: { version: 3, added: [], tasks: several.plan.tasks } };
  expect(LegionPlanRegisterResponse.parse(addsNone)).toEqual(addsNone);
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
  const requests: ReadonlyArray<readonly [string, z.ZodType, Record<string, unknown>]> = [
    [
      "controller grant",
      LegionControllerGrantRequest,
      { sessionId: "ses_controller", secret: "s" },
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
      "register plan",
      LegionPlanRegisterRequest,
      {
        grantId: "grant-208",
        issue: "LEGION-209",
        artifactId: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
        version: 4,
      },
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

test("the state goldens carry the pause that stands and the last pause, and both keys may be absent", () => {
  const paused = LegionStateResponse.parse(fixture("state-paused.json"));
  const asked = "2126-09-22T09:18:00Z";
  expect(paused.paused).toEqual({
    id: 1,
    since: asked,
    by: { kind: "controller", session: "ses_controller" },
    reason: "the model provider is refusing every turn",
    waitsOn: [],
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

test("an admission event names no issue, and drops a member it does not name", () => {
  const { admission } = fixture("state.json") as { admission: unknown };
  const admissionMessage = (event: Record<string, unknown>) => ({
    ...stateMessage(),
    firstSeq: 42,
    seq: 42,
    events: [event],
  });
  const event = { seq: 42, kind: "admission", admission };
  const accepted = admissionMessage(event);
  expect(legionStateMessage.safeParse(accepted).error?.issues ?? []).toEqual([]);
  expect<unknown>(legionStateMessage.parse(accepted)).toEqual(accepted);

  const later = legionStateMessage.safeParse(admissionMessage({ ...event, laterMember: 1 }));
  expect(later.error?.issues ?? []).toEqual([]);
  expect<unknown>(later.data).toEqual(accepted);

  for (const issue of ["INFRA", "INFRA-12", "", null]) {
    const refused = legionStateMessage.safeParse(admissionMessage({ ...event, issue }));
    expect(
      refused.error?.issues.map(({ code, path }) => ({ code, path })),
      JSON.stringify(issue)
    ).toEqual([{ code: "invalid_type", path: ["events", 0, "issue"] }]);
  }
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
