/** Job: the planted spec the module-timing fixture project selects under MODULE_TIMING_KILL=1:
 *  its worker writes a witness and kills itself with SIGKILL in the middle of this import, so the
 *  tests can hold that a killed worker's unfinished import never reads as complete or empty. */
import { test } from "@playwright/test";
import { event } from "./witness";

if (process.env.TEST_WORKER_INDEX !== undefined) {
  event("worker-mid-import", process.hrtime.bigint().toString());
  await Promise.resolve();
  process.kill(process.pid, "SIGKILL");
  await new Promise(() => {});
}
test("the worker cannot complete this import", () => {});
