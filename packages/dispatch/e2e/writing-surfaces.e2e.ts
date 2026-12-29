/** @stack real it walks every covered writing box, the document's live editor and the agent live
 *  conversation among them, but the ones whose answer goes by the bus (`BUS_BOXES`), which
 *  answer-parties.bus.e2e.ts walks, and each delivering box's row is read back from the write the
 *  server stored and the frame the fake Envoy listener took */
import { test } from "./test";
import { BUS_BOXES, coveredBoxes } from "./writing-boxes";
import { driveWritingBox } from "./writing-drivers";

test.setTimeout(120_000);

for (const box of coveredBoxes().filter((covered) => !BUS_BOXES.includes(covered))) {
  // SLOW(>=2s): each row seeds a world, opens its writing box, and drives the picker and any send.
  test(`${box}: each trigger offers its own kinds and writes the pick at the caret`, async ({
    browser,
  }) => {
    await driveWritingBox(browser, box);
  });
}
