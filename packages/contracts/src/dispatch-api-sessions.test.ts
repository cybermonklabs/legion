import { expect, test } from "bun:test";

import noAnswer from "../fixtures/agent-interrupt-no-answer.json";
import {
  AgentInterruptNoAnswerResponseSchema,
  SubscriptionRemovedEventPayloadSchema,
  WrittenSubscriptionRemovedEventPayloadSchema,
} from "./dispatch-api";
import { readAgentInterruptNoAnswerCause } from "./dispatch-api-constants";

const expectedFixtureCauses: Readonly<
  Record<string, "no_responder" | "timeout" | "unreadable" | undefined>
> = {
  "no responder": "no_responder",
  timeout: "timeout",
  "unreadable answer": "unreadable",
  "older Dispatch omits the cause": undefined,
  "future cause gives no known cause": undefined,
  "cause is not text": undefined,
  "another refusal is not a Stop no-answer response": undefined,
};

for (const { name, valid, value } of noAnswer) {
  test(`HTTP Stop no-answer response: ${name}`, () => {
    const result = AgentInterruptNoAnswerResponseSchema.safeParse(value);
    expect(result.success).toBe(valid);
    if (result.success) expect<unknown>(result.data).toEqual(value);
    expect(Object.hasOwn(expectedFixtureCauses, name)).toBe(true);
    const expectedCause = expectedFixtureCauses[name];
    expect(readAgentInterruptNoAnswerCause(value)).toBe(expectedCause);
    expect(result.success ? result.data.cause : undefined).toBe(expectedCause);
  });
}

const noAnswerResponse = {
  code: "AGENT_NO_ANSWER",
  error: "no answer from session",
  cause: "no_responder",
};

const projectionCases: readonly {
  name: string;
  value: unknown;
  cause: "no_responder" | "timeout" | "unreadable" | undefined;
}[] = [
  { name: "empty error", value: { ...noAnswerResponse, error: "" }, cause: "no_responder" },
  {
    name: "extra fields",
    value: { ...noAnswerResponse, cause: "timeout", future: { kept: true } },
    cause: "timeout",
  },
  {
    name: "null prototype",
    value: Object.assign(Object.create(null), noAnswerResponse, { cause: "unreadable" }),
    cause: "unreadable",
  },
  {
    name: "missing error",
    value: { code: "AGENT_NO_ANSWER", cause: "no_responder" },
    cause: undefined,
  },
  { name: "undefined error", value: { ...noAnswerResponse, error: undefined }, cause: undefined },
  { name: "null error", value: { ...noAnswerResponse, error: null }, cause: undefined },
  { name: "numeric error", value: { ...noAnswerResponse, error: 0 }, cause: undefined },
  { name: "boolean error", value: { ...noAnswerResponse, error: false }, cause: undefined },
  { name: "object error", value: { ...noAnswerResponse, error: {} }, cause: undefined },
  { name: "array error", value: { ...noAnswerResponse, error: [] }, cause: undefined },
  {
    name: "missing code",
    value: { error: "no answer from session", cause: "no_responder" },
    cause: undefined,
  },
  { name: "undefined code", value: { ...noAnswerResponse, code: undefined }, cause: undefined },
  { name: "null code", value: { ...noAnswerResponse, code: null }, cause: undefined },
  { name: "numeric code", value: { ...noAnswerResponse, code: 503 }, cause: undefined },
  {
    name: "case-mismatched code",
    value: { ...noAnswerResponse, code: "agent_no_answer" },
    cause: undefined,
  },
  {
    name: "missing cause",
    value: { code: "AGENT_NO_ANSWER", error: "no answer from session" },
    cause: undefined,
  },
  { name: "undefined cause", value: { ...noAnswerResponse, cause: undefined }, cause: undefined },
  { name: "empty cause", value: { ...noAnswerResponse, cause: "" }, cause: undefined },
  { name: "numeric cause", value: { ...noAnswerResponse, cause: 0 }, cause: undefined },
  { name: "boolean cause", value: { ...noAnswerResponse, cause: false }, cause: undefined },
  { name: "object cause", value: { ...noAnswerResponse, cause: {} }, cause: undefined },
  {
    name: "array cause",
    value: { ...noAnswerResponse, cause: ["no_responder"] },
    cause: undefined,
  },
  { name: "null", value: null, cause: undefined },
  { name: "undefined", value: undefined, cause: undefined },
  { name: "string", value: "AGENT_NO_ANSWER", cause: undefined },
  { name: "number", value: 503, cause: undefined },
  { name: "bigint", value: 503n, cause: undefined },
  { name: "symbol", value: Symbol("AGENT_NO_ANSWER"), cause: undefined },
  { name: "function", value: () => noAnswerResponse, cause: undefined },
  { name: "boolean", value: false, cause: undefined },
  { name: "empty object", value: {}, cause: undefined },
  { name: "array", value: [], cause: undefined },
  { name: "array containing a response", value: [noAnswerResponse], cause: undefined },
  {
    name: "array with attached response fields",
    value: Object.assign([], noAnswerResponse),
    cause: undefined,
  },
];

for (const { name, value, cause } of projectionCases) {
  test(`HTTP Stop no-answer cause projection: ${name}`, () => {
    const result = AgentInterruptNoAnswerResponseSchema.safeParse(value);
    expect(readAgentInterruptNoAnswerCause(value)).toBe(cause);
    expect(result.success ? result.data.cause : undefined).toBe(cause);
  });
}

test("subscription.removed payload schemas preserve reported when present and allow its omission", () => {
  const base = {
    session_id: "ses_target",
    by: { kind: "session" as const, id: "ses_target" },
    topics: ["notifications.dispatch.issue.DSP-1.>"],
    request_event_id: 42,
  };

  const writtenReported = WrittenSubscriptionRemovedEventPayloadSchema.parse({
    ...base,
    reported: true,
  });
  expect(writtenReported.reported).toBe(true);

  const tolerantReported = SubscriptionRemovedEventPayloadSchema.parse({
    ...base,
    reported: true,
  });
  expect(tolerantReported.reported).toBe(true);

  const tolerantFalse = SubscriptionRemovedEventPayloadSchema.parse({
    ...base,
    reported: false,
  });
  expect(tolerantFalse.reported).toBe(false);
  expect(SubscriptionRemovedEventPayloadSchema.parse(base).reported).toBeUndefined();
});

test("the payload schemas of the subscription events allow an event that names no session", () => {
  const unnamed = {
    by: { kind: "user" as const, id: "alice" },
    topics: ["notifications.dispatch.issue.DSP-1.>"],
    pending: true,
  };
  expect(WrittenSubscriptionRemovedEventPayloadSchema.parse(unnamed)).toEqual(unnamed);
  expect(SubscriptionRemovedEventPayloadSchema.parse(unnamed)).toEqual(unnamed);
});
