/** @stack real it walks every covered writing box, the document's live editor and the agent live
 *  conversation among them, but the ones whose answer goes by the bus (`BUS_BOXES`), which
 *  answer-parties.bus.e2e.ts walks, and each delivering box's row is read back from the write the
 *  server stored and the frame the fake Envoy listener took */
import { test } from "./test";
import { BUS_BOXES, coveredBoxes } from "./writing-boxes";
import { driveWritingBox } from "./writing-drivers";

/**
 * One test per covered writing box. The shared driver checks which kinds each trigger offers,
 * keyboard scrolling, a person outside the issue, and a pick at the caret.
 *
 * The driver also sends each delivering write through its own control and checks that the
 * listener received one frame per distinct recipient. After each box, it checks that every
 * covered write was driven.
 *
 * The ask answer goes through the outbox and needs a stack with a bus. Its box runs with the
 * same driver in `answer-parties.bus.e2e.ts`, not in this file.
 *
 * `writing-boxes.ts` holds the fixtures and checks. `writing-drivers.ts` reaches each box.
 * The document and priority editors also check the stored copy of the pick. Agent live chat
 * checks that `/` still opens commands and Enter takes the picker row instead of sending.
 */

test.setTimeout(120_000);

for (const box of coveredBoxes().filter((covered) => !BUS_BOXES.includes(covered))) {
  // SLOW(>=2s): each row seeds a world, opens its writing box, and drives the picker and any send.
  test(`${box}: each trigger offers its own kinds and writes the pick at the caret`, async ({
    browser,
  }) => {
    await driveWritingBox(browser, box);
  });
}
