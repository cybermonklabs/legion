/**
 * The range a shift-click takes in the Inbox's selection (`useInboxSelection`'s `markRange`): its
 * anchor, the state it takes, what a second range from the same anchor gives back, and which
 * marks set the focus return target.
 */

import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerAskSnoozes } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { markOf } from "../agents/marks-fixture";
import { replyRow } from "../threads/replies-fixture";
import { issueAsk } from "./inbox-fixture";
import { type InboxListRow, rowId } from "./list-row";
import { withSnooze } from "./snooze";
import { useInboxSelection } from "./useInboxSelection";

const UNTIL = "2026-11-20T09:00:00Z";

/** What the list holds: `listed`, every row it lists, and `drawn`, the ids of the rows it
 *  draws, in its order. A test changes either and renders again. */
interface List {
  drawn: string[];
  listed: InboxListRow[];
}

/** A list that lists and draws the threads `ids`, in that order. */
function listOf(...ids: string[]): List {
  const listed: InboxListRow[] = ids.map((id) => ({ kind: "thread", thread: replyRow(id) }));
  return { drawn: listed.map((row) => rowId(row)), listed };
}

/** The selection of `list`, under Dispatch's own client signed in as alice. */
function renderSelection(list: List) {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const hook = renderHook(
    () =>
      useInboxSelection({
        asOf: undefined,
        candidates: list.listed,
        drawnIds: new Set(list.drawn),
        filters: {},
        order: () => list.drawn,
        rows: new Map(list.listed.map((row) => [rowId(row), row])),
        showDismissed: false,
      }),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  /** The ids of the marked threads and asks, in the list's order. */
  const marked = () =>
    list.listed
      .filter((row) => hook.result.current.marked.has(rowId(row)))
      .map((row) => (row.kind === "thread" ? row.thread.thread_id : row.ask.id));
  return { hook, marked };
}

/** A thread's row id, as the selection keys it. */
const row = (threadId: string) => rowId({ kind: "thread", thread: replyRow(threadId) });

test("a mark without the shift key sets the anchor, by a mark or by an unmark", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5", "c6");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c2", "c3", "c4"]);

  // c5 marked and unmarked again: the unmark is the anchor, and the range takes the state the
  // clicked row moves to, marked.
  act(() => hook.result.current.onMark(row("c5")));
  act(() => hook.result.current.onMark(row("c5")));
  act(() => hook.result.current.markRange(row("c6"), true));
  expect(marked()).toEqual(["c2", "c3", "c4", "c5", "c6"]);
});

test("a second range from one anchor gives back the rows of the first it does not hold, and a row marked at the anchor unmarks the range", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c8")));
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.markRange(row("c6"), true));
  expect(marked()).toEqual(["c2", "c3", "c4", "c5", "c6", "c8"]);
  // c4 is marked now but was not at the anchor, so the range is marked again, and c5 and c6
  // go back to how they stood then: unmarked. c8, outside both ranges, keeps its mark.
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c2", "c3", "c4", "c8"]);
  // c8 was marked at the anchor, so the range to it is unmarked, the anchor's own row with it.
  act(() => hook.result.current.markRange(row("c8"), true));
  expect(marked()).toEqual([]);
});

test("a row that arrived after the anchor and leaves the range is unmarked", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  // n1 arrives between c3 and c4 after the anchor was set, so it was no row at the anchor.
  const arrived: InboxListRow = { kind: "thread", thread: replyRow("n1") };
  list.listed = [...list.listed.slice(0, 3), arrived, ...list.listed.slice(3)];
  list.drawn = list.listed.map((each) => rowId(each));
  hook.rerender();
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c2", "c3", "n1", "c4", "c5"]);
  act(() => hook.result.current.markRange(row("c3"), true));
  expect(marked()).toEqual(["c2", "c3"]);
});

test("contracting a range does not restore a removed row's earlier mark", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c4")));
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c2", "c3", "c4", "c5"]);

  const { listed, drawn } = list;
  const removed = row("c4");
  list.listed = listed.filter((each) => rowId(each) !== removed);
  list.drawn = drawn.filter((id) => id !== removed);
  hook.rerender();
  expect(hook.result.current.marked.has(removed)).toBe(false);
  act(() => hook.result.current.markRange(row("c3"), true));
  expect(hook.result.current.marked.has(removed)).toBe(false);

  list.listed = listed;
  list.drawn = drawn;
  hook.rerender();
  expect(marked()).toEqual(["c2", "c3"]);
  // The returned row was marked at the old anchor, but now takes a mark, not an unmark.
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c2", "c3", "c4"]);
});

test("a removed anchor is no longer the anchor when it returns", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.markRange(row("c3"), true));
  expect(marked()).toEqual(["c2", "c3"]);

  const { listed, drawn } = list;
  const removed = row("c2");
  list.listed = listed.filter((each) => rowId(each) !== removed);
  list.drawn = drawn.filter((id) => id !== removed);
  hook.rerender();
  list.listed = listed;
  list.drawn = drawn;
  hook.rerender();

  act(() => hook.result.current.markRange(row("c5"), false));
  expect(marked()).toEqual(["c3"]);
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c3", "c5"]);
});

test("contracting a range does not restore a successfully snoozed ask that stays in the candidates", async () => {
  const list = listOf("c1", "c2", "c3", "c4");
  const snoozed = issueAsk({ id: "ask-1" });
  const refused = issueAsk({ id: "ask-2" });
  list.listed.splice(3, 0, { ask: snoozed, kind: "ask" }, { ask: refused, kind: "ask" });
  list.drawn = list.listed.map(rowId);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id) => {
    if (id === refused.id) {
      throw new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until is too far" });
    }
    return markOf("ask", id, { snoozed_until: UNTIL });
  });
  const { hook, marked } = renderSelection(list);
  try {
    act(() => hook.result.current.onMark(snoozed.id));
    act(() => hook.result.current.onMark(refused.id));
    act(() => hook.result.current.onMark(row("c2")));
    act(() => hook.result.current.markRange(row("c4"), true));
    expect(marked()).toEqual(["c2", "c3", snoozed.id, refused.id, "c4"]);

    await act(() => hook.result.current.snoozePick(UNTIL));
    expect(snoozeAsk).toHaveBeenCalledWith(snoozed.id, { snoozed_until: UNTIL }, keyedAttempt);
    expect(snoozeAsk).toHaveBeenCalledWith(refused.id, { snoozed_until: UNTIL }, keyedAttempt);
    expect(marked()).toEqual(["c2", "c3", refused.id, "c4"]);

    // The row moves to Later without leaving the candidates.
    list.listed[3] = { ask: withSnooze(snoozed, UNTIL), kind: "ask" };
    list.drawn = [...list.drawn.filter((id) => id !== snoozed.id), snoozed.id];
    hook.rerender();
    act(() => hook.result.current.markRange(row("c3"), true));
    expect(marked()).toEqual(["c2", "c3", refused.id]);

    // An explicit range to the snoozed row marks it again, rather than unmarking the run.
    act(() => hook.result.current.markRange(snoozed.id, true));
    expect(marked()).toEqual(["c2", "c3", snoozed.id, refused.id, "c4"]);
  } finally {
    hook.unmount();
  }
});

test("a successfully snoozed anchor still drawn in Later cannot extend the next range", async () => {
  const list = listOf("c1", "c2", "c3", "c4");
  const anchor = issueAsk({ id: "ask-1" });
  list.listed.splice(2, 0, { ask: anchor, kind: "ask" });
  list.drawn = list.listed.map(rowId);
  answerAskSnoozes().mockResolvedValue(markOf("ask", anchor.id, { snoozed_until: UNTIL }));
  const { hook, marked } = renderSelection(list);
  try {
    act(() => hook.result.current.onMark(anchor.id));
    act(() => hook.result.current.markRange(row("c3"), true));
    expect(marked()).toEqual([anchor.id, "c3"]);

    await act(() => hook.result.current.snoozePick(UNTIL));
    list.listed[2] = { ask: withSnooze(anchor, UNTIL), kind: "ask" };
    list.drawn = [...list.drawn.filter((id) => id !== anchor.id), anchor.id];
    hook.rerender();
    expect(marked()).toEqual(["c3"]);

    act(() => hook.result.current.markRange(row("c1"), false));
    expect(marked()).toEqual(["c3"]);
    act(() => hook.result.current.markRange(row("c1"), true));
    expect(marked()).toEqual(["c1", "c3"]);
  } finally {
    hook.unmount();
  }
});

test("Select all and Clear selection leave no anchor, so the next range is its own row, which becomes the anchor", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5", "c6");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.clearSelection());
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c4"]);

  act(() => hook.result.current.selectAll());
  expect(hook.result.current.allRows).toBe(true);
  act(() => hook.result.current.markRange(row("c3"), true));
  expect(hook.result.current.allRows).toBe(false);
  expect(marked()).toEqual(["c1", "c2", "c4", "c5", "c6"]);
  // c3 is the anchor now: c5 was marked there, so the range from c3 to c5 is unmarked.
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c1", "c2", "c6"]);
});

test("a range that starts no anchor, as Shift+J and Shift+K take one, changes nothing where no anchor is drawn", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5", "c6");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.clearSelection());
  // After Clear selection there is no anchor: the range ticks no row and sets no anchor.
  act(() => hook.result.current.markRange(row("c3"), false));
  expect(marked()).toEqual([]);
  // So the next shift-click ticks its own row alone, not the run from c3 to it.
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c5"]);
  // With an anchor drawn, the same range runs from it as any other does.
  act(() => hook.result.current.markRange(row("c3"), false));
  expect(marked()).toEqual(["c3", "c4", "c5"]);
  // An anchor the list no longer draws is none either.
  list.drawn = list.drawn.filter((id) => id !== row("c5"));
  hook.rerender();
  act(() => hook.result.current.markRange(row("c1"), false));
  expect(marked()).toEqual(["c3", "c4", "c5"]);
});

test("an anchor the list no longer draws makes a range of the clicked row alone, which becomes the anchor", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  // A filter hides c2: the list still holds it, and no longer draws it.
  list.drawn = list.drawn.filter((id) => id !== row("c2"));
  hook.rerender();
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c2", "c4"]);
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c2", "c4", "c5"]);
});

test("an anchorless mark moves lastMarked but a range or an unmark does not", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  expect(hook.result.current.lastMarked()).toBe(row("c2"));
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c2", "c3", "c4", "c5"]);
  expect(hook.result.current.lastMarked()).toBe(row("c2"));
  // With no drawn anchor, the shift-click marks its own row alone.
  act(() => hook.result.current.clearSelection());
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c4"]);
  expect(hook.result.current.lastMarked()).toBe(row("c4"));
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c4", "c5"]);
  expect(hook.result.current.lastMarked()).toBe(row("c4"));
  act(() => hook.result.current.onMark(row("c5")));
  expect(marked()).toEqual(["c4"]);
  expect(hook.result.current.lastMarked()).toBe(row("c4"));
});
