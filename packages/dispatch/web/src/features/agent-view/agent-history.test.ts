import { expect, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";

import {
  acceptHistoryPage,
  acceptHistoryReplay,
  beginHistoryPage,
  EMPTY_HISTORY,
  finishHistoryProbe,
  pauseHistory,
  rejectHistoryPage,
} from "./agent-history";
import { EMPTY_CONVERSATION } from "./conversation";

function turn(at: number, id = `t${at}`): Extract<AgentStreamFrame, { kind: "message" }> {
  return {
    kind: "message",
    message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
    seq: at,
    v: 1,
  };
}

const empty = { conversation: EMPTY_CONVERSATION, history: EMPTY_HISTORY };

test.each([
  { boundary: undefined, earlier: undefined, frames: [], ids: ["t1"], name: "empty" },
  {
    boundary: undefined,
    earlier: undefined,
    frames: [turn(4), turn(5, "t1")],
    ids: ["t4", "t1"],
    name: "overlapping by ID even if the turn sorts later",
  },
  {
    boundary: undefined,
    earlier: null,
    frames: [turn(4)],
    ids: ["t1", "t4"],
    name: "at the start",
  },
  {
    boundary: 3,
    earlier: undefined,
    frames: [turn(4)],
    ids: ["t4"],
    name: "from a replacement chain",
  },
])("a replay $name leaves no false gap", ({ frames, earlier, boundary, ids }) => {
  const initial = acceptHistoryReplay(empty, [turn(1)], null, 1, true, undefined);
  const paused = { ...initial, history: pauseHistory(initial) };
  const next = acceptHistoryReplay(paused, frames, earlier, 2, true, boundary);
  expect(next.history.gaps).toEqual([]);
  expect<readonly string[]>(next.conversation.messages.map(({ id }) => id)).toEqual(ids);
});

test("a cursorless replay leaves an earlier pageable gap's cursor intact", () => {
  const initial = acceptHistoryReplay(empty, [turn(1)], "top", 1, true, undefined);
  const split = acceptHistoryReplay(initial, [turn(4)], "bridge", 2, true, undefined);
  const firstGap = split.history.gaps[0];
  if (firstGap?.kind !== "gap") throw new Error("expected a pageable gap");
  const read = { cursor: firstGap, kind: "gap" } as const;
  const paging = { ...split, history: beginHistoryPage(split.history, read) };
  const next = acceptHistoryReplay(
    { ...paging, history: pauseHistory(paging) },
    [turn(8)],
    undefined,
    3,
    true,
    undefined
  );
  expect(next.history.loadingGap).toBeUndefined();
  expect(next.history.top).toEqual({ before: "top", kind: "page", replay: 1 });
  expect(next.history.gaps[0]).toBe(firstGap);
  expect(next.history.gaps[1]).toMatchObject({
    kind: "unavailable",
    newer: { id: "t8" },
    older: { id: "t4" },
  });

  const resumed = { ...next, history: beginHistoryPage(next.history, read) };
  const partial = acceptHistoryPage(resumed, read, [turn(3)], "next bridge page", 3);
  expect(partial.history.gaps[0]).toMatchObject({
    before: "next bridge page",
    newer: { id: "t3" },
  });
  expect(partial.history.gaps[1]).toBe(next.history.gaps[1]);
  expect(partial.history.pages).toBe(1);
  expect(partial.conversation.messages.map(({ id }) => id)).toEqual(["t1", "t3", "t4", "t8"]);
});

test("a gap no-answer can resubscribe on retry without borrowing its cursor for the top", () => {
  const initial = acceptHistoryReplay(empty, [turn(1)], null, 1, true, undefined);
  const split = acceptHistoryReplay(initial, [turn(7)], "bridge", 2, true, undefined);
  const gap = split.history.gaps[0];
  if (gap?.kind !== "gap") throw new Error("expected a pageable gap");
  const failure = rejectHistoryPage(split.history, { cursor: gap, kind: "gap" }, true, 2);
  expect(failure.resubscribe).toBe(false);
  expect(failure.history.top).toBe(split.history.top);
  const retry = failure.history.gaps[0];
  if (retry?.kind !== "gap") throw new Error("expected a retryable gap");
  expect(retry.error).toBe(true);
  const expired = rejectHistoryPage(failure.history, { cursor: retry, kind: "gap" }, true, 2);
  expect(expired.resubscribe).toBe(true);
  const replayed = acceptHistoryReplay(
    { ...split, history: expired.history },
    [turn(7)],
    "fresh bridge",
    3,
    true,
    undefined
  );
  expect(replayed.history.replayEarlier).toBeUndefined();
  expect(replayed.history.gaps[0]).toMatchObject({ before: "fresh bridge", error: false });
  expect(replayed.history.top).toBe(split.history.top);
});

test("the top distinguishes unsupported, probing, retrying, loading and the start", () => {
  const replayed = acceptHistoryReplay(empty, [], undefined, 1, true, undefined);
  expect(replayed.history.top).toEqual({ kind: "probe", previous: "unknown" });
  const unsupported = finishHistoryProbe(replayed.history, false);
  expect(unsupported.top).toEqual({ kind: "unsupported" });
  const available = acceptHistoryReplay(
    { ...replayed, history: unsupported },
    [turn(2)],
    "before t2",
    2,
    true,
    undefined
  );
  const { top } = available.history;
  if (top.kind !== "page") throw new Error("expected a pageable top");
  const read = { cursor: top, kind: "top" } as const;
  const paging = { ...available, history: beginHistoryPage(available.history, read) };
  expect(paging.history.top).toEqual({ kind: "loading", page: top });
  expect(pauseHistory(paging).top).toBe(top);

  const failure = rejectHistoryPage(available.history, read, false, 2);
  expect(failure.resubscribe).toBe(false);
  expect(failure.history.top).toEqual({ before: "before t2", kind: "error", replay: 2 });
  const next = acceptHistoryPage(paging, read, [turn(1)], undefined, 2);
  expect(next.history.top).toEqual({ kind: "start" });
  expect(next.conversation.historyMessages).toEqual(new Set(["t1"]));
});
