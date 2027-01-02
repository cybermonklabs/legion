import { afterAll, beforeAll, describe } from "bun:test";
import { randomUUID } from "node:crypto";
import { shellStep, startClaudeSession } from "../../../test/release-one-stack";
import { shellQuote } from "../../shell-quote";
import { ANSWER_NOT_STORED_ROW_BUDGET_MS, storesWhatWaited } from "./answer-not-stored";
import { createStackHarness, LEGION_TEST_CLAUDE, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("answer-not-stored-claude");
describe.skipIf(!stackEnabled)("an answer Dispatch did not store at once, on a local stack", () => {
  const { row } = harness;

  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-answer-not-stored: Claude Code keeps its answers to a btw and to a typed command while Dispatch is away or has no route for them, and its plugin stores each once when the route serves; an answer refused for good is told once, and the notice's command stores it",
    () =>
      storesWhatWaited(harness, "N2", "/model anthropic/opus", async (stack, cleanup) => {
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
