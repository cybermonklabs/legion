/** @stack real concurrent edits travel through a real Dispatch room, durable Yjs storage and
 *  HTTP Markdown reads, then reloaded writers and fresh readers. The attached records measure
 *  preservation on every surface; recordings cannot relay those edits or answer their reads. */

import { harnessProcessCount } from "./harness-processes";
import { test } from "./test";
import {
  oneShapeControls,
  ordersOf,
  realStackControls,
  witnessCases,
  witnessControls,
} from "./witness/cases";
import { knownLoss } from "./witness/known-losses";
import { witnessMode, witnessRow, witnessTimeout } from "./witness/rows";
import { runStackControl } from "./witness/stack-controls";

for (const control of realStackControls) {
  // SLOW(>=2s): real authenticated room observers, two editor writes, storage and fresh readers.
  test(`witness control:${control.id}`, async ({ browser }, testInfo) => {
    test.setTimeout(witnessTimeout);
    test.skip(harnessProcessCount !== 1, "this file measures one Dispatch process");
    await runStackControl({ browser, testInfo }, control, 1);
  });
}

const controls = witnessMode ? witnessControls : oneShapeControls;

for (const witnessCase of witnessCases) {
  // A case's controls and orders run on one worker, in order, so the producers its steps qualify
  // once on that worker serve every row of the case (e2e/witness/gestures.ts, `prepareSteps`).
  test.describe(() => {
    test.describe.configure({ mode: "default" });

    for (const control of controls.filter((entry) => entry.control?.of === witnessCase.id)) {
      // SLOW(>=2s): producer trials, a live single-writer edit, settlement, re-check and reloads.
      test(`witness ${control.id}`, async ({ browser }, testInfo) => {
        test.setTimeout(witnessTimeout);
        test.skip(harnessProcessCount !== 1, "this file measures one Dispatch process");
        await witnessRow({ browser, testInfo }, control, "alone", 1);
      });
    }

    for (const order of ordersOf(witnessCase, 1)) {
      // SLOW(>=2s): two live writer contexts, ordered held frames, settlement, re-check, reloads.
      test(`witness ${witnessCase.id} ${order}`, async ({ browser }, testInfo) => {
        test.setTimeout(witnessTimeout);
        test.skip(harnessProcessCount !== 1, "this file measures one Dispatch process");
        test.fixme(
          !witnessMode && knownLoss.has(witnessCase.id),
          knownLoss.get(witnessCase.id) ?? ""
        );
        await witnessRow({ browser, testInfo }, witnessCase, order, 1);
      });
    }
  });
}
