import { test } from "bun:test";

// INFRA-9347 probe, never merged: each case sleeps past the 60 s case limit.
test("slow probe unlisted", async () => {
  await Bun.sleep(61_000);
}, 120_000);

test("slow probe listed", async () => {
  await Bun.sleep(61_000);
}, 120_000);
