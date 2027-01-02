import { afterAll, beforeAll, describe } from "bun:test";
import { shellStep, startOmpSession } from "../../../test/release-one-stack";
import { shellQuote } from "../../shell-quote";
import { ANSWER_NOT_STORED_ROW_BUDGET_MS, storesWhatWaited } from "./answer-not-stored";
import { createStackHarness, LEGION_TEST_OMP, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("answer-not-stored-omp");
describe.skipIf(!stackEnabled)("an answer Dispatch did not store at once, on a local stack", () => {
  const { row } = harness;

  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-answer-not-stored: Oh My Pi keeps its answers to a btw and to a typed command while Dispatch is away or has no route for them, and its plugin stores each once when the route serves; an answer refused for good is told once, and the notice's command stores it",
    () =>
      storesWhatWaited(harness, "N1", "/model standin/standin-model", async (stack, cleanup) => {
        const session = await startOmpSession(
          running(LEGION_TEST_OMP, "LEGION_TEST_OMP"),
          "N1",
          stack,
          cleanup
        );
        return {
          sid: session.sid,
          prompt: (text) => session.prompt(text),
          dispatch: (args) => shellStep("omp", ["dispatch", ...args].map(shellQuote).join(" ")),
        };
      }),
    ANSWER_NOT_STORED_ROW_BUDGET_MS
  );
});
