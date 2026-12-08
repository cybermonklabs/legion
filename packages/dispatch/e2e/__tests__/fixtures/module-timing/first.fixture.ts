import { setTimeout } from "node:timers/promises";
import { pathToFileURL } from "node:url";
import { expect, test } from "@playwright/test";
import { shared } from "./shared";
import { witness } from "./witness";

await witness("top-level-300ms", () => setTimeout(300));
const heavyFile =
  process.env.TEST_WORKER_INDEX === undefined
    ? process.env.MODULE_TIMING_HEAVY
    : process.env.MODULE_TIMING_WORKER_HEAVY;
if (!heavyFile) throw new Error("Module timing heavy source path is required");
const heavy = await import(pathToFileURL(heavyFile).href);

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
