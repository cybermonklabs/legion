/** `sortedIds` (e2e/inbox-view.ts): the order the Inbox rows expect puts the server's times in
 *  the order of the instants they name, as the Inbox's `sortRows` does, never in text order. */
import { expect, test } from "bun:test";

import { sortedIds, type ViewRow } from "../inbox-view";

const row = (id: string, type: string): ViewRow => ({
  assignee: "alice",
  id,
  issueKey: undefined,
  priority: "none",
  project: "none",
  type,
  urgency: "none",
});

test("newest order compares trimmed timestamp fractions as times, not text", () => {
  // The server drops a fraction's trailing zeros (Go's `time.RFC3339Nano`), so the earlier time
  // is the greater text.
  const earlier = "2026-12-07T00:00:00.12Z";
  const later = "2026-12-07T00:00:00.123456Z";
  // The later time is the reply's, so neither the order given nor the row id's tie break puts
  // the reply first: only its time does.
  const rows = [row("agent:example", "agent"), row("reply:example", "reply")];
  const at = new Map([
    ["agent:example", earlier],
    ["reply:example", later],
  ]);
  expect(sortedIds(rows, "newest", at)).toEqual(["reply:example", "agent:example"]);
  // A field both rows hold the same value of leaves the order to their times.
  expect(sortedIds(rows, "priority", at)).toEqual(["reply:example", "agent:example"]);
});
