import { afterAll, beforeAll, describe } from "bun:test";
import * as path from "node:path";
import { startCodexSession } from "../../../test/release-one-stack";
import { ANSWER_NOT_STORED_ROW_BUDGET_MS, tellsWhatWasNotStored } from "./answer-not-stored";
import { createStackHarness, LEGION_TEST_CODEX, running, stackEnabled } from "./stack-harness";

const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CODEX_PLUGIN: CODEX_PLUGIN } = process.env;

const harness = createStackHarness("answer-not-stored-codex");
describe.skipIf(!stackEnabled)("an answer the older build did not store, on a local stack", () => {
  const { row } = harness;

  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-answer-not-stored: Codex is told of its answers to a btw and to a typed command that the older build did not store, and the notice's command stores each once release 1 serves again",
    () =>
      tellsWhatWasNotStored(harness, "N3", "/model anthropic/opus", async (stack, cleanup) => {
        const { sid, prompt } = await startCodexSession(
          running(LEGION_TEST_CODEX, "LEGION_TEST_CODEX"),
          path.join(
            running(TEST_SRCDIR, "TEST_SRCDIR"),
            running(CODEX_PLUGIN, "BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CODEX_PLUGIN"),
            "package"
          ),
          "N3",
          stack,
          cleanup
        );
        return {
          sid,
          prompt,
          dispatch: (args) => ({ type: "tool_use", name: "mcp__envoy__dispatch", input: { args } }),
        };
      }),
    ANSWER_NOT_STORED_ROW_BUDGET_MS
  );
});
