/** `readThrough` and `readAskThrough` (e2e/threads-order.ts): a thread is marked read through
 *  its `through`th reply in the order of the instants the server's times name, never in text
 *  order. */
import { expect, spyOn, test } from "bun:test";

import * as api from "../api";
import { readAskThrough, readThrough } from "../threads-order";

// Six replies inside one second. The server drops a fraction's trailing zeros (Go's
// `time.RFC3339Nano`), so the fourth reply's time is greater text than the fifth's.
const times = [
  "2026-12-07T00:00:00.01Z",
  "2026-12-07T00:00:00.02Z",
  "2026-12-07T00:00:00.03Z",
  "2026-12-07T00:00:00.12Z",
  "2026-12-07T00:00:00.123456Z",
  "2026-12-07T00:00:00.13Z",
];
// Listed newest first, so the helper's sort, not the order given, puts the fourth reply fourth.
const replies = times
  .map((created_at, index) => ({ created_at, id: `reply-${index + 1}`, reply_to: "root" }))
  .reverse();

for (const [name, read] of [
  ["readThrough", readThrough],
  ["readAskThrough", readAskThrough],
] as const) {
  test(`${name} marks through the fourth reply by time, not by text`, async () => {
    const listComments = spyOn(api, "listComments").mockResolvedValue(replies as never);
    const markThreadRead = spyOn(api, "markThreadRead").mockResolvedValue(undefined as never);
    try {
      await read("CORE-1", "root", 4);
      expect(markThreadRead.mock.calls).toEqual([["root", "2026-12-07T00:00:00.12Z"]]);
    } finally {
      listComments.mockRestore();
      markThreadRead.mockRestore();
    }
  });
}
