import { afterAll, beforeAll, describe } from "bun:test";
import { shellStep, startOmpSession } from "../../../test/release-one-stack";
import { shellQuote } from "../../shell-quote";
import { ANSWER_NOT_STORED_ROW_BUDGET_MS, tellsWhatWasNotStored } from "./answer-not-stored";
import { createStackHarness, LEGION_TEST_OMP, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("answer-not-stored-omp");
describe.skipIf(!stackEnabled)("an answer the older build did not store, on a local stack", () => {
  const { row } = harness;

  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-answer-not-stored: Oh My Pi is told of its answers to a btw and to a typed command that the older build did not store, and the notice's command stores each once release 1 serves again",
    () =>
      tellsWhatWasNotStored(
        harness,
        "N1",
        "/model standin/standin-model",
        async (stack, cleanup) => {
          const session = await startOmpSession(
            running(LEGION_TEST_OMP, "LEGION_TEST_OMP"),
            "N1",
            stack,
            cleanup
          );
          return {
            sid: session.sid,
            prompt: async (text) => {
              await session.settled();
              session.send({ type: "prompt", message: text });
            },
            dispatch: (args) => shellStep("omp", ["dispatch", ...args].map(shellQuote).join(" ")),
          };
        }
      ),
    ANSWER_NOT_STORED_ROW_BUDGET_MS
  );
});
