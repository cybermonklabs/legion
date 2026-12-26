import { expect, test } from "bun:test";

import noAnswer from "../fixtures/agent-interrupt-no-answer.json";
import { AgentInterruptNoAnswerResponseSchema } from "./dispatch-api";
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
    const expected = expectedFixtureCauses[name];
    expect(readAgentInterruptNoAnswerCause(value)).toBe(expected);
    expect(result.success ? result.data.cause : undefined).toBe(expected);
  });
}

for (const [name, value, expected] of [
  ["empty error", { code: "AGENT_NO_ANSWER", error: "", cause: "no_responder" }, "no_responder"],
  [
    "extra fields",
    {
      code: "AGENT_NO_ANSWER",
      error: "no answer",
      cause: "timeout",
      status: 200,
      extra: { field: true },
    },
    "timeout",
  ],
  ["missing error", { code: "AGENT_NO_ANSWER", cause: "no_responder" }, undefined],
  [
    "undefined error",
    { code: "AGENT_NO_ANSWER", error: undefined, cause: "no_responder" },
    undefined,
  ],
  ["null error", { code: "AGENT_NO_ANSWER", error: null, cause: "no_responder" }, undefined],
  ["numeric error", { code: "AGENT_NO_ANSWER", error: 1, cause: "no_responder" }, undefined],
  ["boolean error", { code: "AGENT_NO_ANSWER", error: false, cause: "no_responder" }, undefined],
  ["object error", { code: "AGENT_NO_ANSWER", error: {}, cause: "no_responder" }, undefined],
  ["array error", { code: "AGENT_NO_ANSWER", error: [], cause: "no_responder" }, undefined],
  ["missing code", { error: "no answer", cause: "no_responder" }, undefined],
  ["non-text code", { code: 409, error: "no answer", cause: "no_responder" }, undefined],
  [
    "case-mismatched code",
    { code: "agent_no_answer", error: "no answer", cause: "no_responder" },
    undefined,
  ],
  ["undefined cause", { code: "AGENT_NO_ANSWER", error: "no answer", cause: undefined }, undefined],
  ["empty cause", { code: "AGENT_NO_ANSWER", error: "no answer", cause: "" }, undefined],
  ["numeric cause", { code: "AGENT_NO_ANSWER", error: "no answer", cause: 1 }, undefined],
  ["boolean cause", { code: "AGENT_NO_ANSWER", error: "no answer", cause: false }, undefined],
  ["object cause", { code: "AGENT_NO_ANSWER", error: "no answer", cause: {} }, undefined],
  ["array cause", { code: "AGENT_NO_ANSWER", error: "no answer", cause: ["timeout"] }, undefined],
  ["empty object", {}, undefined],
  ["array", [], undefined],
  [
    "array containing a response",
    [{ code: "AGENT_NO_ANSWER", error: "no answer", cause: "unreadable" }],
    undefined,
  ],
  [
    "array with response fields",
    Object.assign([], { code: "AGENT_NO_ANSWER", error: "no answer", cause: "no_responder" }),
    undefined,
  ],
  ["null", null, undefined],
  ["undefined", undefined, undefined],
  ["string", "AGENT_NO_ANSWER", undefined],
  ["number", 409, undefined],
  ["boolean", true, undefined],
  ["bigint", 1n, undefined],
  ["symbol", Symbol("AGENT_NO_ANSWER"), undefined],
] as const) {
  test(`HTTP Stop no-answer cause projection: ${name}`, () => {
    const result = AgentInterruptNoAnswerResponseSchema.safeParse(value);
    expect(readAgentInterruptNoAnswerCause(value)).toBe(expected);
    expect(result.success ? result.data.cause : undefined).toBe(expected);
  });
}
