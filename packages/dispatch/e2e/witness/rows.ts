/** What both witness specs drive from the same table. Producer qualification runs before the
 *  concurrent run, whose seed and contexts are fresh. The only assertion is preservation; a
 *  measured loss is never an expected-failure assertion. */

import { type Browser, expect, type TestInfo } from "../test";
import type { OrderId, WitnessCase } from "./cases";
import { prepareSteps } from "./gestures";
import { runWitness, topologyOf } from "./run";

export const witnessMode = process.env.DISPATCH_E2E_WITNESS === "1";

/** Producer trials, two live writers, ordered appends, settlement, the schema re-check, reloads
 *  and fresh readers all share this bound. The harness reserves its last 20 s to attach evidence.
 */
export const witnessTimeout = 180_000;

export async function witnessRow(
  fixtures: { readonly browser: Browser; readonly testInfo: TestInfo },
  witnessCase: WitnessCase,
  order: OrderId,
  processes: 1 | 2
): Promise<void> {
  const rowStartedAt = Date.now();
  const steps = await prepareSteps(fixtures, witnessCase, topologyOf(witnessCase, processes));
  // The whole-table control can select an API producer instead of a page gesture. Record that
  // actual writer and its topology rather than pretending the API write came from page A.
  const actual = { ...witnessCase, steps: steps.map((prepared) => prepared.step) };
  const record = await runWitness(
    { ...fixtures, rowStartedAt },
    { case: actual, order, steps, topology: topologyOf(actual, processes) }
  );
  expect(record.judgement, "the attached record has no judgement").not.toBeNull();
  expect(record.judgement?.verdict, JSON.stringify(record.judgement, null, 2)).toBe("no loss");
}
