import { test } from "bun:test";
test("reports config preloads", () => {
  console.log(JSON.stringify({ top: process.env.RATCHET_TOP_PRELOAD ?? null, test: process.env.RATCHET_TEST_PRELOAD ?? null }));
});
