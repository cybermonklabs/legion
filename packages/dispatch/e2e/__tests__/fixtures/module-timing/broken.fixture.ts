/** Job: the planted spec the module-timing fixture project selects under MODULE_TIMING_BROKEN=1:
 *  its import throws in the worker, so the module-timing tests can hold what the collector
 *  records for a test file whose evaluation is rejected. */
import { test } from "@playwright/test";

if (process.env.TEST_WORKER_INDEX !== undefined)
  throw new Error("deliberate fixture import failure");
test("the worker fails while importing this file", () => {});
