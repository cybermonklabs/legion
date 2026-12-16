/** @stack real page A and page B edit through separate pinned Dispatch processes sharing
 *  Postgres. Raw room observers and the document lock prove the order; stored trees, HTTP reads,
 *  reloaded writers and fresh readers measure what survived on each process. The file runs only
 *  in a run that names it, `DISPATCH_E2E_TWO_PROCESS_WITNESS=1` or witness mode
 *  (e2e/playwright.config.ts), which CI's //packages/dispatch:e2e_multiprocess_witness does. */

import { baseUrl } from "./api";
import { harnessProcessCount } from "./harness-processes";
import { expect, test } from "./test";
import {
  type CaseOrder,
  ordersOf,
  realStackControls,
  twoProcessCiCases,
  twoProcessCiControls,
  witnessCases,
  witnessControls,
} from "./witness/cases";
import { knownLoss } from "./witness/known-losses";
import { witnessMode, witnessRow, witnessTimeout } from "./witness/rows";
import { runStackControl } from "./witness/stack-controls";

// The database reset is the automatic test fixture. The proxy's socket log is not in that
// database, so reset it separately, as cross-build.multiprocess.e2e.ts does.
test.beforeEach(async () => {
  if (harnessProcessCount !== 2) return;
  const answer = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(answer.status).toBe(204);
});

for (const control of realStackControls) {
  // SLOW(>=2s): observers and editor writes on two processes, held storage and fresh readers.
  test(`witness control:${control.id}`, async ({ browser }, testInfo) => {
    test.setTimeout(witnessTimeout);
    test.skip(harnessProcessCount !== 2, "requires DISPATCH_E2E_PROCESSES=2");
    await runStackControl({ browser, testInfo }, control, 2);
  });
}

// Outside witness mode this file runs a few controls and cases of each class
// (`twoProcessCiControls`, `twoProcessCiCases`); witness mode runs every control, and every case
// in every order.
const caseRuns: readonly CaseOrder[] = witnessMode
  ? witnessCases.flatMap((witnessCase) =>
      ordersOf(witnessCase, 2).map((order) => ({ case: witnessCase, order }))
    )
  : twoProcessCiCases;

for (const control of witnessMode ? witnessControls : twoProcessCiControls) {
  // SLOW(>=2s): fresh producer trials and a real write, re-check and reloads on two processes.
  test(`witness ${control.id}`, async ({ browser }, testInfo) => {
    test.setTimeout(witnessTimeout);
    test.skip(harnessProcessCount !== 2, "requires DISPATCH_E2E_PROCESSES=2");
    await witnessRow({ browser, testInfo }, control, "alone", 2);
  });
}

for (const { case: witnessCase, order } of caseRuns) {
  // SLOW(>=2s): pinned writers, proven append order, storage lock, schema re-check and reloads.
  test(`witness ${witnessCase.id} ${order}`, async ({ browser }, testInfo) => {
    test.setTimeout(witnessTimeout);
    test.skip(harnessProcessCount !== 2, "requires DISPATCH_E2E_PROCESSES=2");
    test.fixme(!witnessMode && knownLoss.has(witnessCase.id), knownLoss.get(witnessCase.id) ?? "");
    await witnessRow({ browser, testInfo }, witnessCase, order, 2);
  });
}
