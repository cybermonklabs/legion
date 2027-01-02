import { expect, test } from "bun:test";
import type { InboxRow } from "@legion/contracts";

import { inboxAskOfIssue, waitingOnYou } from "./waiting-on-you";

const KEY = "CORE-1";
const READER = "lead@example.test";

function ask(extra: Partial<InboxRow>): InboxRow {
  return {
    id: "q1",
    issue_key: KEY,
    question: "Which tool?",
    snoozed_until: null,
    state: "open",
    waiting_on: "human",
    waiting_on_person: READER,
    ...extra,
  } as InboxRow;
}

test("the report's From you alone says Waiting on you, with no ask to open; an item that says nothing does not", () => {
  expect(waitingOnYou(undefined, undefined, ["Approve the spec.", "Nothing."])).toEqual({
    ask: undefined,
  });
  expect(waitingOnYou(undefined, undefined, ["Nothing.", "none", " "])).toBeUndefined();
  expect(waitingOnYou(undefined, undefined, [])).toBeUndefined();
  expect(waitingOnYou(undefined, undefined, undefined)).toBeUndefined();
});

test("an ask says Waiting on you and is the one the chip opens, a milestone's before the Inbox's", () => {
  const milestone = { id: "m-ask", title: "Set the price?" };
  const inbox = { id: "q1", title: "Which tool?" };
  expect(waitingOnYou(milestone, inbox, ["Approve the spec."])).toEqual({ ask: milestone });
  expect(waitingOnYou(undefined, inbox, [])).toEqual({ ask: inbox });
});

test("an open ask of the issue that the reader's Inbox holds for them counts; one of another issue, another person, not open or snoozed does not", () => {
  expect(inboxAskOfIssue([ask({})], KEY, READER)).toEqual({ id: "q1", title: "Which tool?" });
  expect(
    inboxAskOfIssue(
      [ask({ issue: { assignee: null, key: KEY, title: "" }, issue_key: null })],
      KEY,
      READER
    )
  ).toEqual({ id: "q1", title: "Which tool?" });
  expect(inboxAskOfIssue([ask({ issue_key: "CORE-2" })], KEY, READER)).toBeUndefined();
  expect(
    inboxAskOfIssue([ask({ waiting_on_person: "other@example.test" })], KEY, READER)
  ).toBeUndefined();
  expect(inboxAskOfIssue([ask({ state: "answered" })], KEY, READER)).toBeUndefined();
  expect(inboxAskOfIssue([ask({ waiting_on: "agent" })], KEY, READER)).toBeUndefined();
  expect(
    inboxAskOfIssue([ask({ snoozed_until: "2999-01-01T00:00:00Z" })], KEY, READER)
  ).toBeUndefined();
  expect(inboxAskOfIssue([ask({})], KEY, undefined)).toBeUndefined();
  expect(inboxAskOfIssue(undefined, KEY, READER)).toBeUndefined();
});
