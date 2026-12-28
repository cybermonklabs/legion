import { afterAll, beforeAll, describe } from "bun:test";
import { randomUUID } from "node:crypto";
import { shellStep, startClaudeSession } from "../../../test/release-one-stack";
import { shellQuote } from "../../shell-quote";
import { ANSWER_NOT_STORED_ROW_BUDGET_MS, tellsWhatWasNotStored } from "./answer-not-stored";
import { createStackHarness, LEGION_TEST_CLAUDE, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("answer-not-stored-claude");
describe.skipIf(!stackEnabled)("an answer the older build did not store, on a local stack", () => {
  const { row } = harness;

  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-answer-not-stored: Claude Code is told of its answers to a btw and to a typed command that the older build did not store, and the notice's command stores each once release 1 serves again",
    () =>
      tellsWhatWasNotStored(harness, "N2", "/model anthropic/opus", async (stack, cleanup) => {
        const session = await startClaudeSession(
          running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
          harness.plugin,
          "N2",
          randomUUID(),
          stack,
          cleanup
        );
        return {
          sid: session.sid,
          prompt: (text) => session.turn(text),
          dispatch: (args) => shellStep("claude", ["dispatch", ...args].map(shellQuote).join(" ")),
        };
      }),
    ANSWER_NOT_STORED_ROW_BUDGET_MS
  );
});
