import { expect, test } from "bun:test";

import type { SessionAnswersRead } from "../api";

// GET /api/v1/agents/{session_id}/answers answers two shapes at 200: the whole list, and what
// changed since a cursor, which only a read that names `after` is answered. listSessionAnswers
// (e2e/api.ts) names no `after`, so it is typed as the whole list, and each caller reads `items`
// and `total` without a check of its own. These rows hold the type to that: a whole list is one,
// and an answer after a cursor is none, which `tsc -b` refuses where the type widens to both.

test("a session's answers read that names no after is typed as the whole list", () => {
  const whole: SessionAnswersRead = {
    session_id: "session-a",
    since: "2026-12-17T00:00:00Z",
    total: 1,
    items: [],
    cursor: "41.1797740716079676",
  };
  const changes = {
    session_id: "session-a",
    cursor: "42.1797740716079677",
    changed: [],
    removed: [],
  };
  // @ts-expect-error an answer after a cursor, which carries changed and no items, is no whole list.
  const read: SessionAnswersRead = changes;
  expect(whole.items ?? []).toEqual([]);
  expect(whole.total).toBe(1);
  expect("changed" in read).toBe(true);
});
