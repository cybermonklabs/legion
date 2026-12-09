/** The row waits for the real block index to drain on a copy with documents, files, comments,
 *  questions and messages, then measures the server's API reads through the browser's session.
 *  @stack real the server indexes a mixed copy's blocks and answers the timed API reads */

import { runScaleCopy } from "./issue-page-n-scale";
import { SCALE_COPIES } from "./scale-seed";
import { test } from "./test";

// c-scale-whole (the issue at the 99th percentile): 99th-percentile mix — 22 documents of 3,409
// blocks, 26 files, 100 comments, 25 questions, 2 messages.
// SLOW(>=2s): the copy of the issue at the 99th percentile written and the block index waited
// for, seven cold loads of the page, and each distinct read of those loads sent 35 times.
test("the page keeps its load bound on the largest issues under each control of the row: the mixed copy @phone", async ({
  browser,
}) => {
  // Allow for seeding, the block index drain, and timing the reads of every control.
  test.setTimeout(480_000);
  await runScaleCopy(browser, SCALE_COPIES[2]);
});
