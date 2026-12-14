/** Job: one of the two specs the module-timing fixture project selects by default: its witnessed
 *  top-level await, its import of `shared.ts` and its dynamic import of the heavy source are
 *  module work the collector must bill to collection, and its rows are row work it must leave
 *  out; under MODULE_TIMING_FAIL=1 its first row fails, so the tests can hold the worker that
 *  replaces the failed one. */
import { setImmediate } from "node:timers/promises";
import { expect, test } from "@playwright/test";
import { shared } from "./shared";
import { heavySourceURL, witness } from "./witness";

await witness("top-level-await", () => setImmediate());
const heavy = await import(heavySourceURL());

test("first row excludes module loading", async () => {
  await witness("first-row", () => {
    expect(shared).toBe(42);
    expect(heavy.heavy).toBe(4999);
    expect(process.env.MODULE_TIMING_FAIL).not.toBe("1");
  });
});

test("a row still runs after the failed row replaces its worker", async () => {
  await witness("later-row", () => expect(shared).toBe(42));
});
