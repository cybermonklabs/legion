import { expect, test } from "bun:test";
import {
  DISPATCH_EVENT_TYPES,
  DISPATCH_STOP_CAUSES,
  type DispatchEvent,
  IssueStoppedEventPayloadSchema,
  isEventType,
} from "./dispatch-api";

// The Go payload type (envoy internal/dispatch/model IssueStoppedEventPayload) holds exactly these three fields, and
// internal/contracts DispatchStopCauses names the causes.
const written = { by: "ACME-1", cause: "backlog", by_seq: 14 };

test("an issue.stopped payload reads as the Go writer writes it, for each cause", () => {
  expect([...DISPATCH_STOP_CAUSES]).toEqual(["backlog", "label_removed", "cancelled"]);
  for (const cause of DISPATCH_STOP_CAUSES) {
    const payload = { ...written, cause };
    expect(IssueStoppedEventPayloadSchema.parse(payload)).toEqual(payload);
  }
});

test("an issue.stopped payload may leave out the stopped issue with its sequence", () => {
  expect(IssueStoppedEventPayloadSchema.parse({ cause: "cancelled" })).toEqual({
    cause: "cancelled",
  });
});

test("an issue.stopped payload with an unknown cause, half of the stop or an extra field is refused", () => {
  for (const payload of [
    { ...written, cause: "ancestor" },
    { by: "ACME-1", cause: "backlog" },
    { by_seq: 14, cause: "backlog" },
    { ...written, by_seq: 0 },
    { ...written, status: "backlog" },
  ]) {
    expect(IssueStoppedEventPayloadSchema.safeParse(payload).success).toBe(false);
  }
});

test("issue.stopped is a DispatchEvent type, listed in DISPATCH_EVENT_TYPES", () => {
  const stopped = {
    type: "issue.stopped",
    payload: IssueStoppedEventPayloadSchema.parse(written),
  } satisfies Pick<DispatchEvent, "type" | "payload">;
  expect(isEventType(stopped.type)).toBe(true);
  expect(DISPATCH_EVENT_TYPES).toContain("issue.stopped");
  expect(isEventType("issue.halted")).toBe(false);
});
