import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { projectDefaultAssigneesQuery } from "../../api/queries";
import type { InboxRow } from "../../api/types";
import { issueAsk } from "../inbox/inbox-fixture";
import {
  answeredLooks,
  fieldLook,
  inboxKey,
  pickLook,
  type Showing,
  shownOn,
} from "./issue-field-looks";

// dispatch://INFRA-7682/spec#b-ask-source while an assignee pick is out: a pick of CORE-1's
// assignee moves the person of each of its Inbox rows that nobody stored a person on, and the step
// that gave that person (`waiting_on_source`) with it, so the card and the row never pair the new
// person with the old step. One row each of the plan's table of the two browser writers.

const ISSUE = "CORE-1";
const HANDED_AT = "2026-11-19T08:00:00Z";

/** CORE-1's asks as Dispatch answers them while `assignee` holds the issue: one that follows the
 *  issue, one bob handed back to the issue's assignee, and one alice handed on to erin. */
function rowsOf(assignee: string | null): InboxRow[] {
  const issue = { assignee, key: ISSUE, title: "Fix the thing" };
  return [
    issueAsk({ id: "follows", issue }),
    issueAsk({ asked_of_at: HANDED_AT, asked_of_by: "bob", id: "handed-back", issue }),
    issueAsk({
      asked_of: "erin",
      asked_of_at: HANDED_AT,
      asked_of_by: "alice",
      id: "asked-of",
      issue,
    }),
  ];
}

/** Whom each row waits on and by which step, by the row's id. */
function reached(rows: unknown): [string, string | undefined, string | undefined][] {
  return (rows as InboxRow[]).map((row) => [row.id, row.waiting_on_person, row.waiting_on_source]);
}

/** A pick of CORE-1's assignee as it shows while it is out. */
function picked(value: string | null): Showing {
  return {
    field: "assignee",
    issueKey: ISSUE,
    look: pickLook({ field: "assignee", issueKey: ISSUE, value }),
  };
}

/** A client holding the defaults read with CORE's default assignee `dave`, or no defaults read. */
function client(defaults: boolean): QueryClient {
  const made = new QueryClient();
  if (defaults) {
    made.setQueryData(projectDefaultAssigneesQuery().queryKey, [
      { assignee: "dave", project: "CORE" },
    ]);
  }
  return made;
}

test("an assignee set on an issue makes each ask with no asked_of reached as the issue's assignee", () => {
  const nobodys = rowsOf(null);
  expect(reached(nobodys)).toEqual([
    ["follows", "carol", "default_assignee"],
    ["handed-back", "carol", "default_assignee"],
    ["asked-of", "erin", "asked_of"],
  ]);
  const shown = shownOn(client(true), inboxKey, nobodys, [picked("bob")]);
  expect(reached(shown)).toEqual([
    ["follows", "bob", "assignee"],
    ["handed-back", "bob", "assignee"],
    ["asked-of", "erin", "asked_of"],
  ]);
  // Dispatch's answer of the Inbox read, with the pick still out: its person and step stand.
  expect(reached(shownOn(client(true), inboxKey, rowsOf("bob"), [picked("bob")]))).toEqual([
    ["follows", "bob", "assignee"],
    ["handed-back", "bob", "assignee"],
    ["asked-of", "erin", "asked_of"],
  ]);
});

test("an assignee cleared with the project's default known makes them reached as the project's default", () => {
  const shown = shownOn(client(true), inboxKey, rowsOf("alice"), [picked(null)]);
  expect(reached(shown)).toEqual([
    ["follows", "dave", "default_assignee"],
    ["handed-back", "dave", "default_assignee"],
    ["asked-of", "erin", "asked_of"],
  ]);
});

test("an assignee cleared with no default known keeps each row's last person and source together until the answer replaces both", () => {
  const shown = shownOn(client(false), inboxKey, rowsOf("alice"), [picked(null)]);
  // The issue shows unassigned, and each row keeps the person and the step Dispatch last
  // answered: never alice as the project's default.
  expect((shown as InboxRow[]).map((row) => row.issue?.assignee)).toEqual([null, null, null]);
  expect(reached(shown)).toEqual([
    ["follows", "alice", "assignee"],
    ["handed-back", "alice", "assignee"],
    ["asked-of", "erin", "asked_of"],
  ]);
  // Dispatch's answer of the Inbox read names the default, carol, for both.
  expect(reached(shownOn(client(false), inboxKey, rowsOf(null), [picked(null)]))).toEqual([
    ["follows", "carol", "default_assignee"],
    ["handed-back", "carol", "default_assignee"],
    ["asked-of", "erin", "asked_of"],
  ]);
});

test("an ask with an asked_of keeps its source", () => {
  for (const [defaults, value] of [
    [true, "bob"],
    [true, null],
    [false, null],
  ] as const) {
    const [, , askedOf] = reached(
      shownOn(client(defaults), inboxKey, rowsOf("alice"), [picked(value)])
    );
    expect(askedOf, `CORE-1 assigned to ${value}`).toEqual(["asked-of", "erin", "asked_of"]);
  }
});

test("a refused assignee change restores each source", () => {
  const answered = rowsOf(null);
  // How the assignee shows as Dispatch last answered it: the Inbox's answer, with the person and
  // the step of each row (`answeredLooks`), which a refusal puts back.
  const look = answeredLooks(inboxKey, answered).get(ISSUE);
  const confirmed = look === undefined ? undefined : fieldLook(look, "assignee");
  if (confirmed === undefined) throw new Error("the Inbox's answer gives no look of CORE-1");
  const pending = shownOn(client(true), inboxKey, answered, [picked("bob")]);
  expect(reached(pending)).toEqual([
    ["follows", "bob", "assignee"],
    ["handed-back", "bob", "assignee"],
    ["asked-of", "erin", "asked_of"],
  ]);
  const putBack: Showing = { field: "assignee", issueKey: ISSUE, look: confirmed };
  expect(reached(shownOn(client(true), inboxKey, pending, [putBack]))).toEqual(
    reached(answered)
  );
});
