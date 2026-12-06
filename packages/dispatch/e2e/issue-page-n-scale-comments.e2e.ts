/** The row needs the real server to index a copy with 9,252 comments written into Postgres
 *  and answer the API reads it times through the browser's session.
 *  @stack real the server indexes 9,252 comments in Postgres and answers the timed API reads */

import { runScaleCopy } from "./issue-page-n-scale";
import { SCALE_COPIES } from "./scale-seed";
import { test } from "./test";

// c-scale-whole (the issue with the most comments): 9,252 comments with 60 replies on one, 25
// documents, 6 questions.
// SLOW(>=2s): the copy of the issue with the most comments written and the block index waited
// for, seven cold loads of the page, and each distinct read of those loads sent 35 times.
test("the page keeps its load bound on the largest issues under each control of the row: the comments copy @phone", async ({
  browser,
}) => {
  // The comments seed and seven cold loads take the longest. Its slowest run in a full-lane CI
  // run of this pull request was 6.1 min (363 to 369 s), on chromium, in leg 5's log of run
  // 47460162859; the bound is at least twice that, rounded up to ten seconds.
  test.setTimeout(740_000);
  await runScaleCopy(browser, SCALE_COPIES[0]);
});
