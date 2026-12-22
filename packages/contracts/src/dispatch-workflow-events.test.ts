import { expect, test } from "bun:test";
import plans from "../fixtures/dispatch-events/plan-recorded.json";
import steps from "../fixtures/dispatch-events/step-recorded.json";
import { isEventType } from "./dispatch-api-constants";
import {
  DispatchEventSchema,
  PlanRecordedPayloadSchema,
  StepRecordedPayloadSchema,
} from "./dispatch-api-events";

// The events are Dispatch's own, as the bus carries them on the record family
// (`notifications.dispatch.record.<PROJECT>.<KEY>.<type>`), which
// TestAStepRecordedGoesOutQuietOnItsRecordSubjectAlone in packages/envoy/internal/dispatch/outbox
// captures: a run's start and its failed end, and a default plan and the owner's version that
// replaced it. They are read as JSON, so each payload is held to its schema rather than typed by
// it.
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

test("a repair event retains its check list", () => {
  const end = stepEvents[1]?.payload;
  const repaired = {
    ...end,
    fix_check: "build",
    fix_checks: ["build", "lint"],
    changed: ["fix_checks"],
  };
  expect(StepRecordedPayloadSchema.parse(repaired)).toEqual(repaired);
});
