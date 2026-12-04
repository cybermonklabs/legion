import { expect, test } from "bun:test";

import { replyRow } from "../threads/replies-fixture";
import { issueAsk } from "./inbox-fixture";
import { type InboxListRow, rowId } from "./list-row";
import { FALLBACK_FILTER_VALUE, inAssigneeFilter } from "./sections";

// dispatch://INFRA-7682/spec#b-ask-source: the Assignee filter's value for the asks a fallback
// reached (`fallback`) holds an ask exactly when its `asked_of` is empty now - its person is the
// issue's assignee or the project's default, or nobody - and never a thread row.

const viewer = "alice";
const HANDED_AT = "2026-12-01T09:30:00Z";

/** CORE-1's asks, one of each way its person is reached, which alice holds, and a thread of the
 *  reader's own. */
const rows: readonly InboxListRow[] = [
  { ask: issueAsk({ asked_of: "dave", id: "named" }), kind: "ask" },
  {
    ask: issueAsk({
      asked_of: "bob",
      asked_of_at: HANDED_AT,
      asked_of_by: "alice",
      id: "handed-on",
    }),
    kind: "ask",
  },
  {
    ask: issueAsk({ asked_of_at: HANDED_AT, asked_of_by: "bob", id: "handed-back" }),
    kind: "ask",
  },
  { ask: issueAsk({ id: "assignee" }), kind: "ask" },
  {
    ask: issueAsk({
      id: "default",
      issue: { assignee: null, key: "CORE-1", title: "Fix the thing" },
    }),
    kind: "ask",
  },
  {
    // A server older than every project naming a default resolved nobody.
    ask: issueAsk(
      { id: "nobody", issue: { assignee: null, key: "CORE-1", title: "Fix the thing" } },
      null
    ),
    kind: "ask",
  },
  { kind: "thread", thread: replyRow("thread-1") },
];

/** The ids of the rows `selection` keeps. */
function kept(selection: readonly string[]): string[] {
  return rows.filter((row) => inAssigneeFilter(row, selection, viewer)).map(rowId);
}

test("the fallback value holds exactly the asks with no asked_of, a hand-back among them, and no thread", () => {
  expect(kept([FALLBACK_FILTER_VALUE])).toEqual(["handed-back", "assignee", "default", "nobody"]);
});

test("the fallback value joins a person by the union", () => {
  // bob: the ask handed on to him, beside every ask a fallback reached.
  expect(kept([FALLBACK_FILTER_VALUE, "bob"])).toEqual([
    "handed-on",
    "handed-back",
    "assignee",
    "default",
    "nobody",
  ]);
  // The reader: their thread too, and each ask once, though alice is the person of two of them.
  expect(kept([viewer, FALLBACK_FILTER_VALUE])).toEqual([
    "handed-back",
    "assignee",
    "default",
    "nobody",
    "reply:thread-1",
  ]);
  expect(kept(["dave"])).toEqual(["named"]);
});
