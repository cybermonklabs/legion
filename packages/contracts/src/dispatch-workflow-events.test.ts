import { expect, test } from "bun:test";
import plans from "../fixtures/dispatch-events/plan-recorded.json";
import steps from "../fixtures/dispatch-events/step-recorded.json";
import { isEventType } from "./dispatch-api-constants";
import {
  DispatchEventSchema,
  PlanRecordedPayloadSchema,
  StepRecordedPayloadSchema,
} from "./dispatch-api-events";
import { PullRequestFinalizedPayloadSchema } from "./dispatch-verified-close";

type Captured = readonly { readonly payload: Readonly<Record<string, unknown>> }[];
const stepEvents: Captured = steps;
const planEvents: Captured = plans;

test("the captured events are a run's start and failed end, and a plan and its replacement", () => {
  const [start, end] = stepEvents;
  expect(start?.payload.changed).toContain("started_at");
  expect(end?.payload.result).toBe("failed");
  expect(end?.payload.returned_to).toBe(1);
  const [made, replaced] = planEvents;
  expect(made?.payload.source).toBe("default");
  expect(replaced?.payload.version).toBe(2);
});

for (const [type, events, schema] of [
  ["step.recorded", stepEvents, StepRecordedPayloadSchema],
  ["plan.recorded", planEvents, PlanRecordedPayloadSchema],
] as const) {
  test(`each captured ${type} reads whole, and its schema drops a later field and refuses no changed`, () => {
    expect(isEventType(type)).toBe(true);
    expect(events).toHaveLength(2);
    for (const event of events) {
      expect(DispatchEventSchema.parse(event).type).toBe(type);
      expect(event.payload).toEqual(schema.parse(event.payload));
      expect(event.payload).toEqual(schema.parse({ ...event.payload, later_field: "x" }));
      const { changed: _changed, ...unchanged } = event.payload;
      expect(schema.safeParse(unchanged).success).toBe(false);
      expect(schema.safeParse({ ...event.payload, changed: [] }).success).toBe(false);
    }
  });
}

test("a step's result is one of its words", () => {
  const end = stepEvents[1]?.payload;
  expect(StepRecordedPayloadSchema.safeParse({ ...end, result: "done" }).success).toBe(false);
});

test("a finalized pull request reads whole or cut and rejects invalid retained fields", () => {
  const whole = {
    repository: "acme/widgets",
    number: 42,
    head: "a".repeat(40),
    merge: "b".repeat(40),
    state: "merged" as const,
    base: "main",
    protected: true,
  };
  expect(PullRequestFinalizedPayloadSchema.parse(whole)).toEqual(whole);
  for (const payload of [{}, { state: "merged" as const, protected: true }]) {
    expect(PullRequestFinalizedPayloadSchema.parse(payload)).toEqual(payload);
  }
  for (const payload of [{ number: "42" }, { state: "open" }, { protected: "true" }]) {
    expect(PullRequestFinalizedPayloadSchema.safeParse(payload).success).toBe(false);
  }
});

test.each(["pull_request.finalized", "workflow.task.github_readiness.changed"])(
  "%s accepts an empty payload and an unknown daemon member beside it",
  (type) => {
    const event = {
      issue_key: "CORE-1",
      type,
      actor: { kind: "system", id: "pull-reader" },
      payload: {},
      withheld: ["repository", "number", "head", "merge", "base"],
    };
    expect(DispatchEventSchema.parse(event).payload).toEqual({});
    expect(DispatchEventSchema.parse(event).type).toBe(type);
  }
);
