import { expect, test } from "bun:test";

import type { RumForward } from "../round-robin-proxy";
import { type FlushRead, flushFailures } from "../witness/report-evidence";
import { pageBatches } from "../witness/report-rows";

test("a tracked page whose only batch from the step to its reload is one the proxy forwarded with the page's own session flushed, and with another page's session did not", () => {
  const exit: RumForward = { at: 19, sessions: ["session-b"] };
  const read = (forwards: readonly RumForward[]): FlushRead => ({
    batches: pageBatches(
      [
        { answer: 204, at: 5 },
        { answer: 204, at: 21 },
      ],
      "session-b",
      forwards
    ),
    delivered: 10,
    reloads: [1, 20],
    tracked: true,
    writer: "B",
  });
  expect(flushFailures(read([exit]))).toEqual([]);
  expect(flushFailures(read([{ ...exit, sessions: ["session-a"] }]))).toEqual([
    "page B's SDK posted no batch from the other writer's step to the page's reload",
  ]);
});
