import { expect, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";

import {
  acceptHistoryPage,
  acceptHistoryReplay,
  beginHistoryPage,
  EMPTY_HISTORY,
  finishHistoryProbe,
  gapNewerTurn,
  pauseHistory,
  rejectHistoryPage,
} from "./agent-history";
import { applyFrame, EMPTY_CONVERSATION } from "./conversation";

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
  { boundary: undefined, earlier: null, frames: [], ids: ["t1"], name: "empty at the start" },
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

test.each([
  { frames: [], name: "no frames" },
  { frames: [{ commands: [], kind: "commands", seq: 3, v: 1 }], name: "only metadata" },
])("a cursorless replay with $name marks the gap before the next live turn", ({ frames }) => {
  const initial = acceptHistoryReplay(empty, [turn(1), turn(2)], null, 1, true, undefined);
  const paused = { ...initial, history: pauseHistory(initial) };
  const next = acceptHistoryReplay(paused, frames, undefined, 2, true, undefined);
  const repeated = acceptHistoryReplay(
    { ...next, history: pauseHistory(next) },
    frames,
    undefined,
    3,
    true,
    undefined
  );
  const [gap] = repeated.history.gaps;
  expect(repeated.history.gaps).toHaveLength(1);
  if (gap === undefined) throw new Error("expected an unavailable gap");
  expect(gap).toMatchObject({ kind: "unavailable", newer: undefined, older: { id: "t2" } });
  expect(repeated.conversation.messages.map(({ id }) => id)).toEqual(["t1", "t2"]);
  expect(gapNewerTurn(gap, repeated.conversation.messages)).toBeUndefined();

  const update = applyFrame(repeated.conversation, turn(4, "t2"));
  expect(gapNewerTurn(gap, update.messages)).toBeUndefined();
  const live = applyFrame(update, turn(5));
  expect(live.messages.map(({ id }) => id)).toEqual(["t1", "t2", "t5"]);
  expect(gapNewerTurn(gap, live.messages)?.id).toBe("t5");
});

test("a later replay repairs an empty replay's gap without moving an earlier pageable gap", () => {
  const initial = acceptHistoryReplay(empty, [turn(1)], "top", 1, true, undefined);
  const split = acceptHistoryReplay(initial, [turn(4)], "bridge", 2, true, undefined);
  const pageable = split.history.gaps[0];
  const next = acceptHistoryReplay(
    { ...split, history: pauseHistory(split) },
    [],
    undefined,
    3,
    true,
    undefined
  );
  expect(next.history.gaps[0]).toBe(pageable);
  expect(next.history.gaps[1]).toMatchObject({ kind: "unavailable", older: { id: "t4" } });

  const live = { ...next, conversation: applyFrame(next.conversation, turn(8)) };
  const repaired = acceptHistoryReplay(live, [turn(7), turn(8)], "before t7", 4, true, undefined);
  expect(repaired.history.gaps).toHaveLength(2);
  expect(repaired.history.gaps[0]).toBe(pageable);
  expect(repaired.history.gaps[1]).toMatchObject({
    before: "before t7",
    kind: "gap",
    newer: { id: "t7" },
    older: { id: "t4" },
  });
  expect(repaired.history.replayEarlier).toBeUndefined();

  const closed = acceptHistoryReplay(
    repaired,
    [turn(4), turn(6), turn(7), turn(8)],
    null,
    5,
    true,
    undefined
  );
  expect(closed.history.gaps).toEqual([pageable]);
  expect(closed.conversation.messages.map(({ id }) => id)).toEqual(["t1", "t4", "t6", "t7", "t8"]);
});

test("an overlapping replay closes the gap left by an empty replay before any live turn", () => {
  const initial = acceptHistoryReplay(empty, [turn(1)], null, 1, true, undefined);
  const next = acceptHistoryReplay(
    { ...initial, history: pauseHistory(initial) },
    [],
    undefined,
    2,
    true,
    undefined
  );
  const closed = acceptHistoryReplay(next, [turn(4), turn(5, "t1")], null, 3, true, undefined);
  expect(closed.history.gaps).toEqual([]);
  expect(closed.conversation.messages.map(({ id }) => id)).toEqual(["t4", "t1"]);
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

test("an interrupted top retry returns to a plain page and a new failure shows an error", () => {
  const initial = acceptHistoryReplay(empty, [turn(2)], "before t2", 1, true, undefined);
  const { top } = initial.history;
  if (top.kind !== "page") throw new Error("expected a pageable top");
  const failure = rejectHistoryPage(initial.history, { cursor: top, kind: "top" }, false, 1);
  const failed = failure.history.top;
  if (failed.kind !== "error") throw new Error("expected a top page error");
  const retry = {
    ...initial,
    history: beginHistoryPage(failure.history, { cursor: failed, kind: "top" }),
  };
  const paused = pauseHistory(retry);
  expect(paused.top).toEqual(top);
  const replayed = acceptHistoryReplay(
    { ...retry, history: paused },
    [turn(2)],
    "before t2",
    2,
    true,
    undefined
  );
  expect(replayed.history.top).toEqual(top);
  const rejected = rejectHistoryPage(replayed.history, { cursor: top, kind: "top" }, false, 2);
  expect(rejected.history.top).toEqual({ before: "before t2", kind: "error", replay: 2 });
});
