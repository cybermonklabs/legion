import { expect, test } from "bun:test";
import { UNASSIGNED_FILTER_VALUE } from "../../api/inbox-one-read";
import { replyRow } from "../threads/replies-fixture";
import { answerEntry, answeredAsk } from "./done-fixture";
import { filterCounts } from "./grouping";
import { issueAsk } from "./inbox-fixture";
import type { InboxListRow } from "./list-row";
import { inAssigneeFilter, isMine, sectionOf } from "./sections";

const VIEWER = "alice";

function answeredWaitingOn(id: string, person: string | undefined): InboxListRow {
  return {
    answered: answeredAsk([answerEntry({ ask_id: id, waiting_on_person: person })]),
    kind: "answered",
  };
}

const onBob = answeredWaitingOn("ask-bob", "bob");
const onNobody = answeredWaitingOn("ask-nobody", undefined);
const thread: InboxListRow = { kind: "thread", thread: replyRow("c1") };
const openOnBob: InboxListRow = { ask: issueAsk({ asked_of: "bob", id: "ask-open" }), kind: "ask" };

function kept(selection: readonly string[]): string[] {
  return [onBob, onNobody, thread, openOnBob]
    .filter((row) => inAssigneeFilter(row, selection, VIEWER))
    .map((row) =>
      row.kind === "answered"
        ? row.answered.id
        : row.kind === "ask"
          ? row.ask.id
          : row.thread.thread_id
    );
}

test("under You an answered ask is the reader's own, whoever it waits on now", () => {
  expect(kept([VIEWER])).toEqual(["ask-bob", "ask-nobody", "c1"]);
});

test("with only bob picked, an answered ask waiting on bob is kept, as his open ask is", () => {
  expect(kept(["bob"])).toEqual(["ask-bob", "ask-open"]);
});

test("with only carol picked, an answered ask waiting on bob is hidden", () => {
  expect(kept(["carol"])).toEqual([]);
});

test("the cleared filter keeps every row, and Unassigned keeps the answered ask that waits on nobody", () => {
  expect(kept([])).toEqual(["ask-bob", "ask-nobody", "c1", "ask-open"]);
  expect(kept([UNASSIGNED_FILTER_VALUE])).toEqual(["ask-nobody"]);
  expect(kept(["carol", "bob", VIEWER])).toEqual(["ask-bob", "ask-nobody", "c1", "ask-open"]);
});

test("an answered ask is the reader's row, waits on them in Waiting on, and is never in Snoozed", () => {
  expect(isMine(onBob, VIEWER)).toBe(true);
  expect(isMine(openOnBob, VIEWER)).toBe(false);
  expect(sectionOf(onBob, Date.now())).toBe("human");
});

test("an answered ask counts under the reader and under the person it waits on now", () => {
  const onAlice = answeredWaitingOn("ask-alice", VIEWER);
  const counts = filterCounts([onBob, onNobody, onAlice, thread], "assignee", () => true, VIEWER);
  expect(Object.fromEntries(counts)).toEqual({
    [UNASSIGNED_FILTER_VALUE]: 1,
    [VIEWER]: 4,
    bob: 1,
  });
});
