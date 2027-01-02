import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { type AssembledTree, assembleTree, hereOf, visibleRows } from "./assemble";
import { rowIdOf } from "./row-id";
import { IDS, READER, treeNode } from "./tree-fixtures";
import { pointLook, useTreePoint } from "./tree-point";

const POST = rowIdOf("comment", IDS.post);
const REPLY = rowIdOf("comment", IDS.reply1);
const ASK = rowIdOf("ask", IDS.q1);
const LATER = rowIdOf("comment", IDS.reply2);

function tree(): AssembledTree {
  const post = treeNode({ id: IDS.post, kind: "comment", text: "A store that keeps its order." });
  const reply = treeNode({ id: IDS.reply1, kind: "comment", text: "Which order?" }, post);
  return assembleTree([
    post,
    reply,
    treeNode({ id: IDS.q1, kind: "ask", text: "Which store?" }, reply),
    treeNode({ id: IDS.reply2, kind: "comment", text: "Another thought." }),
  ]);
}

function pointWith(folded: readonly string[], live: string | null = null) {
  const held = tree();
  const items = new Map(
    visibleRows(held, new Set(folded)).map((id) => [
      id,
      { id, parent: held.rows.get(id)?.parent ?? null },
    ])
  );
  items.set("line:1", { id: "line:1", parent: LATER });
  items.set("line:2", { id: "line:2", parent: null });
  const { result, unmount } = renderHook(() => useTreePoint(held, items, live, READER.id));
  const { here, marks } = result.current;
  unmount();
  return { here, marks: Object.fromEntries(marks) };
}

test("the point is one row, and each drawn row above it carries its mark only while the point is folded away", () => {
  expect(hereOf(tree(), READER.id)).toBe(ASK);
  expect(pointWith([])).toEqual({ here: ASK, marks: { [ASK]: "here" } });
  expect(pointWith([REPLY])).toEqual({ here: ASK, marks: { [POST]: "path", [REPLY]: "path" } });
  expect(pointWith([POST])).toEqual({ here: ASK, marks: { [POST]: "path" } });
});

test("the point passes a question asked back when the tree opened, comes back to it once it waits on the reader again, and does not leave a question that is asked back later", () => {
  const nodes = [IDS.q1, IDS.q2].map((id) => treeNode({ id, kind: "ask", text: "Which store?" }));
  const held = assembleTree(nodes);
  const second = rowIdOf("ask", IDS.q2);
  const items = new Map(held.order.map((id) => [id, { id, parent: null }]));
  const none: ReadonlySet<string> = new Set();
  const back: ReadonlySet<string> = new Set([IDS.q1]);
  const { rerender, result, unmount } = renderHook(
    ({ atOpening, now }) => useTreePoint(held, items, null, READER.id, now, atOpening).here,
    { initialProps: { atOpening: back, now: back } }
  );
  expect(result.current).toBe(second);
  rerender({ atOpening: back, now: none });
  expect(result.current).toBe(ASK);
  rerender({ atOpening: none, now: back });
  expect(result.current).toBe(ASK);
  unmount();
});

test("while the reader writes, the point is the row the line stands under, or the line at the top", () => {
  expect(pointWith([], "line:1")).toEqual({ here: LATER, marks: { [LATER]: "here" } });
  expect(pointWith([], "line:2")).toEqual({ here: "line:2", marks: { "line:2": "here" } });
});

test("only the point itself is named to a screen reader", () => {
  const named = (mark: "here" | "path" | undefined) =>
    Object.hasOwn(pointLook(mark).row, "aria-current");
  expect([named("here"), named("path"), named(undefined)]).toEqual([true, false, false]);
});
