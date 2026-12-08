import { setTimeout } from "node:timers/promises";
import { expect, test } from "@playwright/test";
import { shared } from "./shared";
import { heavySourceURL, witness } from "./witness";

await witness("top-level-300ms", async () => {
  if (process.env.MODULE_TIMING_SLEEPS === "1") await setTimeout(300);
});
const heavy = await import(heavySourceURL());
if (process.env.MODULE_TIMING_ORDER_SOURCE) await import(process.env.MODULE_TIMING_ORDER_SOURCE);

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
