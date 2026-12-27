import { expect, test } from "bun:test";

import noAnswer from "../fixtures/agent-interrupt-no-answer.json";
import { AgentInterruptNoAnswerResponseSchema } from "./dispatch-api";
import { parseAgentInterruptNoAnswerResponse } from "./dispatch-api-constants";

for (const { name, valid, value } of noAnswer) {
  test(`HTTP Stop no-answer response: ${name}`, () => {
    const result = AgentInterruptNoAnswerResponseSchema.safeParse(value);
    expect(result.success).toBe(valid);
    if (result.success) expect<unknown>(result.data).toEqual(value);
  });
}

const answer = { code: "AGENT_NO_ANSWER", error: "no answer from session" };

const edges: readonly { name: string; value: unknown }[] = [
  { name: "undefined", value: undefined },
  { name: "null", value: null },
  { name: "text", value: "AGENT_NO_ANSWER" },
  { name: "a number", value: 409 },
  { name: "a boolean", value: true },
  { name: "a function with the fields", value: Object.assign(() => undefined, answer) },
  { name: "an empty array", value: [] },
  { name: "an array of an answer", value: [answer] },
  { name: "an array with the fields", value: Object.assign([], answer) },
  { name: "an empty object", value: {} },
  { name: "a field the contract does not name", value: { ...answer, retry_after: 5 } },
  { name: "an empty error", value: { ...answer, error: "" } },
  { name: "no error", value: { code: answer.code } },
  { name: "an error that is not text", value: { ...answer, error: 5 } },
  { name: "no code", value: { error: answer.error } },
  { name: "a code in another case", value: { ...answer, code: "agent_no_answer" } },
  { name: "a code that is not text", value: { ...answer, code: null } },
  { name: "an explicit undefined cause", value: { ...answer, cause: undefined } },
  { name: "an empty cause", value: { ...answer, cause: "" } },
  { name: "a cause named by an inherited property", value: { ...answer, cause: "constructor" } },
];

for (const { name, value } of [...noAnswer, ...edges]) {
  test(`the schema-free Stop no-answer reader agrees with the schema: ${name}`, () => {
    const result = AgentInterruptNoAnswerResponseSchema.safeParse(value);
    expect<unknown>(parseAgentInterruptNoAnswerResponse(value)).toEqual(result.data);
  });
}
