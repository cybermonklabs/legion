import { test } from "@playwright/test";
import { event } from "./witness";

if (process.env.TEST_WORKER_INDEX !== undefined) {
  event("worker-mid-import", process.hrtime.bigint().toString());
  await Promise.resolve();
  process.kill(process.pid, "SIGKILL");
  await new Promise(() => {});
}
test("the worker cannot complete this import", () => {});
