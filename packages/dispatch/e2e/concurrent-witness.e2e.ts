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
import { witnessTitle } from "./witness/expectations";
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

for (const control of witnessMode ? witnessControls : oneShapeControls) {
  // SLOW(>=2s): fresh producer trials, a live single-writer edit, settlement, re-check and reloads.
  test(witnessTitle(control, "alone", 1), async ({ browser }, testInfo) => {
    test.setTimeout(witnessTimeout);
    test.skip(harnessProcessCount !== 1, "this file measures one Dispatch process");
    await witnessRow({ browser, testInfo }, control, "alone", 1);
  });
}

for (const witnessCase of witnessCases) {
  for (const order of ordersOf(witnessCase, 1)) {
    // SLOW(>=2s): two live writer contexts, ordered held frames, settlement, re-check and reloads.
    test(witnessTitle(witnessCase, order, 1), async ({ browser }, testInfo) => {
      test.setTimeout(witnessTimeout);
      test.skip(harnessProcessCount !== 1, "this file measures one Dispatch process");
      test.fixme(
        !witnessMode && knownLoss.has(witnessCase.id),
        knownLoss.get(witnessCase.id) ?? ""
      );
      await witnessRow({ browser, testInfo }, witnessCase, order, 1);
    });
  }
}
