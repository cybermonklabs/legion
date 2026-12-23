import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerAskSnoozes } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { replyRow } from "../threads/replies-fixture";
import { issueAsk } from "./inbox-fixture";
import { type InboxListRow, rowId } from "./list-row";
import { useInboxSelection } from "./useInboxSelection";

const UNTIL = "2026-11-20T09:00:00Z";

interface List {
  drawn: string[];
  listed: InboxListRow[];
}

function listOf(...ids: string[]): List {
  const listed: InboxListRow[] = ids.map((id) => ({ kind: "thread", thread: replyRow(id) }));
  return { drawn: listed.map((row) => rowId(row)), listed };
}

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
  const marked = () =>
    list.listed
      .filter((row) => hook.result.current.marked.has(rowId(row)))
      .map((row) =>
        row.kind === "thread"
          ? row.thread.thread_id
          : row.kind === "ask"
            ? row.ask.id
            : row.answered.id
      );
  return { hook, marked };
}

const row = (threadId: string) => rowId({ kind: "thread", thread: replyRow(threadId) });

test("a mark without the shift key sets the anchor, by a mark or by an unmark", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5", "c6");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c2", "c3", "c4"]);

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
  act(() => hook.result.current.markRange(row("c4"), true));
  expect(marked()).toEqual(["c2", "c3", "c4", "c8"]);
  act(() => hook.result.current.markRange(row("c8"), true));
  expect(marked()).toEqual([]);
});

test("a row that arrived after the anchor and leaves the range is unmarked", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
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
    return { snoozed_until: UNTIL };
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

    list.listed[3] = { ask: { ...snoozed, snoozed_until: UNTIL }, kind: "ask" };
    list.drawn = [...list.drawn.filter((id) => id !== snoozed.id), snoozed.id];
    hook.rerender();
    act(() => hook.result.current.markRange(row("c3"), true));
    expect(marked()).toEqual(["c2", "c3", refused.id]);

    act(() => hook.result.current.markRange(snoozed.id, true));
    expect(marked()).toEqual(["c2", "c3", snoozed.id, refused.id, "c4"]);
  } finally {
    hook.unmount();
  }
});

test("a successfully snoozed anchor still drawn in Snoozed cannot extend the next range", async () => {
  const list = listOf("c1", "c2", "c3", "c4");
  const anchor = issueAsk({ id: "ask-1" });
  list.listed.splice(2, 0, { ask: anchor, kind: "ask" });
  list.drawn = list.listed.map(rowId);
  answerAskSnoozes().mockResolvedValue({ snoozed_until: UNTIL });
  const { hook, marked } = renderSelection(list);
  try {
    act(() => hook.result.current.onMark(anchor.id));
    act(() => hook.result.current.markRange(row("c3"), true));
    expect(marked()).toEqual([anchor.id, "c3"]);

    await act(() => hook.result.current.snoozePick(UNTIL));
    list.listed[2] = { ask: { ...anchor, snoozed_until: UNTIL }, kind: "ask" };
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
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c1", "c2", "c6"]);
});

test("a range that starts no anchor, as Shift+J and Shift+K take one, changes nothing where no anchor is drawn", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5", "c6");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
  act(() => hook.result.current.clearSelection());
  act(() => hook.result.current.markRange(row("c3"), false));
  expect(marked()).toEqual([]);
  act(() => hook.result.current.markRange(row("c5"), true));
  expect(marked()).toEqual(["c5"]);
  act(() => hook.result.current.markRange(row("c3"), false));
  expect(marked()).toEqual(["c3", "c4", "c5"]);
  list.drawn = list.drawn.filter((id) => id !== row("c5"));
  hook.rerender();
  act(() => hook.result.current.markRange(row("c1"), false));
  expect(marked()).toEqual(["c3", "c4", "c5"]);
});

test("an anchor the list no longer draws makes a range of the clicked row alone, which becomes the anchor", () => {
  const list = listOf("c1", "c2", "c3", "c4", "c5");
  const { hook, marked } = renderSelection(list);
  act(() => hook.result.current.onMark(row("c2")));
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
