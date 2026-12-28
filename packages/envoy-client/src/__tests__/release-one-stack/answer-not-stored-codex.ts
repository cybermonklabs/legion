import { afterAll, beforeAll, describe } from "bun:test";
import * as path from "node:path";
import { startCodexSession } from "../../../test/release-one-stack";
import {
  ANSWER_NOT_STORED_ROW_BUDGET_MS,
  tellsWhatWasNotStored,
  type UnstoredPost,
} from "./answer-not-stored";
import { createStackHarness, LEGION_TEST_CODEX, running, stackEnabled } from "./stack-harness";

const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CODEX_PLUGIN: CODEX_PLUGIN } = process.env;

/** Declares the row of one post in Codex, on a stack of its own. */
export function codexIsTold(post: UnstoredPost, title: string): void {
  const harness = createStackHarness(`answer-not-stored-codex-${post}`);
  describe.skipIf(!stackEnabled)(
    "an answer the older build did not store, on a local stack",
    () => {
      const { row } = harness;

      beforeAll(() => harness.start());
      afterAll(() => harness.stop(), 5_000);

      row(
        title,
        () =>
          tellsWhatWasNotStored(
            harness,
            "N3",
            "/model anthropic/opus",
            async (stack, cleanup) => {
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
                dispatch: (args) => ({
                  type: "tool_use",
                  name: "mcp__envoy__dispatch",
                  input: { args },
                }),
              };
            },
            [post]
          ),
        ANSWER_NOT_STORED_ROW_BUDGET_MS
      );
    }
  );
}
