/** @stack real page A and page B edit through separate pinned Dispatch processes sharing
 *  Postgres. Raw room observers and the document lock prove the order; stored trees, HTTP reads,
 *  reloaded writers and fresh readers measure what survived on each process. The deliberate-delete
 *  report rows (`witness c-report:<name>`) also read the real RUM SDK's actions from the proxy's
 *  receiver. The file runs only in a run that names it, `DISPATCH_E2E_TWO_PROCESS_WITNESS=1` or
 *  witness mode (e2e/playwright.config.ts), which CI's multiprocess-witness job does. Where b
 *  serves the previous release (`crossBuildRun`), it registers only the case rows that put a
 *  typing page's socket on b (`typist-on-b`), the replacing page's (`replacer-on-b`) or the API
 *  (`api-b`, for a case whose API writes are neither a list-type replace nor a move), and the
 *  rollback rows, which run every writer on this release and let the previous release's server
 *  read what they stored: no page of the previous release runs. */

import { baseUrl } from "./api";
import { harnessProcessCount } from "./harness-processes";
import { expect, test } from "./test";
import {
  type CaseOrder,
  ordersOf,
  realStackControls,
  reportCiRuns,
  reportRuns,
  twoProcessCiCases,
  twoProcessCiControls,
  witnessCases,
  witnessControls,
} from "./witness/cases";
import { crossBuildRun, witnessTitle } from "./witness/expectations";
import { knownLoss } from "./witness/known-losses";
import {
  quietRow,
  reportRestriction,
  reportRow,
  reportTrackings,
  type Tracking,
  trackingTitles,
} from "./witness/report-rows";
import { witnessMode, witnessRow, witnessTimeout } from "./witness/rows";
import { rollsBack, topologiesOf } from "./witness/run-plan";
import { runStackControl } from "./witness/stack-controls";

// The database reset is the automatic test fixture. The proxy's socket log is not in that
// database, so reset it separately, as cross-build.multiprocess.e2e.ts does.
test.beforeEach(async () => {
  if (harnessProcessCount !== 2) return;
  const answer = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(answer.status).toBe(204);
});

for (const control of crossBuildRun ? [] : realStackControls) {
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

const controls = witnessMode ? witnessControls : twoProcessCiControls;
for (const control of crossBuildRun ? [] : controls) {
  // SLOW(>=2s): fresh producer trials and a real write, re-check and reloads on two processes.
  test(witnessTitle(control, "alone", 2), async ({ browser }, testInfo) => {
    test.setTimeout(witnessTimeout);
    test.skip(harnessProcessCount !== 2, "requires DISPATCH_E2E_PROCESSES=2");
    await witnessRow({ browser, testInfo }, control, "alone", 2);
  });
}

for (const { case: witnessCase, order } of caseRuns) {
  const variants = witnessMode
    ? topologiesOf(witnessCase, 2, crossBuildRun)
    : crossBuildRun
      ? []
      : (["default"] as const);
  for (const variant of variants) {
    // SLOW(>=2s): pinned writers, proven append order, storage lock, schema re-check and reloads.
    test(witnessTitle(witnessCase, order, 2, variant), async ({ browser }, testInfo) => {
      test.setTimeout(witnessTimeout);
      test.skip(harnessProcessCount !== 2, "requires DISPATCH_E2E_PROCESSES=2");
      test.fixme(
        !witnessMode && knownLoss.has(witnessCase.id),
        knownLoss.get(witnessCase.id) ?? ""
      );
      await witnessRow({ browser, testInfo }, witnessCase, order, 2, variant);
    });
  }
  if (witnessMode && crossBuildRun && rollsBack(witnessCase, order)) {
    // SLOW(>=2s): run on this release alone, stop a, start the previous release on b, read it.
    test(witnessTitle(witnessCase, order, 2, "rollback"), async ({ browser }, testInfo) => {
      test.setTimeout(witnessTimeout + 60_000);
      await witnessRow({ browser, testInfo }, witnessCase, order, 2, "rollback");
    });
  }
}

// The deliberate-delete report check (e2e/witness/report-rows.ts). Outside witness mode this file
// runs two of its rows with tracking on (`reportCiRuns`); witness mode runs every run, and each
// that reports twice more with tracking off: with the SDK's consent taken away, and with no
// signed-in user (`reportTrackings`). A run whose page keeps the fresh character sends nothing with
// tracking on, so it runs with tracking on alone. A run the harness serves no RUM fixture to skips
// each row, naming why (`reportRestriction`).
const runs = witnessMode ? reportRuns : reportCiRuns;
for (const run of crossBuildRun ? [] : runs) {
  const trackings: readonly Tracking[] =
    witnessMode && run.report !== undefined && run.report.kept !== true ? reportTrackings : ["on"];
  for (const tracking of trackings) {
    const title = `witness c-report:${run.name}${trackingTitles[tracking]}`;
    // SLOW(>=2s): a witness run on two processes, then the receiver read once the proxy is quiet.
    test(title, async ({ browser }, testInfo) => {
      test.setTimeout(witnessTimeout + 60_000);
      test.skip(reportRestriction !== undefined, reportRestriction ?? "");
      if (run.report === undefined) await quietRow({ browser, testInfo }, run);
      else await reportRow({ browser, testInfo }, run, tracking);
    });
  }
}
