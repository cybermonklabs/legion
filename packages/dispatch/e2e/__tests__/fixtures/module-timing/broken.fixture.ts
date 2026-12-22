import { test } from "@playwright/test";

if (process.env.TEST_WORKER_INDEX !== undefined)
  throw new Error("deliberate fixture import failure");
test("the worker fails while importing this file", () => {});
