import { expect, test } from "bun:test";
import { SESSION_LIVE_WINDOW_MS, THIRD_REFRESH_DONE_MS } from "./envoy-session";

test("a session's third refresh completes inside its live window", () => {
  expect(THIRD_REFRESH_DONE_MS).toBeLessThan(SESSION_LIVE_WINDOW_MS);
});
