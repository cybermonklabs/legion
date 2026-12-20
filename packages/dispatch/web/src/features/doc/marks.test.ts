import { beforeAll, expect, mock, test } from "bun:test";
import { Schema } from "@legion/proof-editor/display";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { blockOffsets, blockPlacements, composerKindFor, markPlacements } from "./marks";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const schema = new Schema({
  marks: {
    dispatchAsk: { attrs: { by: {}, id: {} } },
    proofComment: { attrs: { by: {}, id: {} } },
  },
  nodes: {
    doc: { content: "paragraph+" },
    paragraph: { attrs: { blockId: { default: null } }, content: "inline*", group: "block" },
    text: { group: "inline" },
  },
});

test("markPlacements reports the first position of every record-bearing mark", () => {
  const comment = schema.marks.proofComment.create({ by: "alice", id: "c-1" });
  const ask = schema.marks.dispatchAsk.create({ by: "bob", id: "a-1" });
  const doc = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [
      schema.text("The "),
      schema.text("quick", [comment]),
      schema.text(" brown "),
      schema.text("fox", [ask]),
      schema.text(" and "),
      schema.text("quick", [comment]),
    ]),
  ]);

  expect([
    ...markPlacements(
      doc,
      new Map([
        ["c-1", 40],
        ["a-1", 72],
      ])
    ),
  ]).toEqual([
    ["c-1", { pos: 5, top: 40 }],
    ["a-1", { pos: 17, top: 72 }],
  ]);
});

test("markPlacements reports the first position and matching vertical offset of every mark", () => {
  const comment = schema.marks.proofComment.create({ by: "alice", id: "c-1" });
  const ask = schema.marks.dispatchAsk.create({ by: "bob", id: "a-1" });
  const doc = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [
      schema.text("The "),
      schema.text("quick", [comment]),
      schema.text(" brown "),
      schema.text("fox", [ask]),
    ]),
  ]);

  expect([
    ...markPlacements(
      doc,
      new Map([
        ["c-1", 40],
        ["a-1", 72],
      ])
    ),
  ]).toEqual([
    ["c-1", { pos: 5, top: 40 }],
    ["a-1", { pos: 17, top: 72 }],
  ]);
});

// A mark's placement names the document-level blocks its text stands in, in document order: what
// a reject of its suggestion is held to. A mark across a block with no id names none, since its
// list would leave that block out. Control: markPlacements without its `blocks` recording answers
// `{ pos, top }` alone for c-1, and the row fails at its toEqual.
test("markPlacements names the blocks each mark's text stands in, and none across a block with no id", () => {
  const comment = schema.marks.proofComment.create({ by: "alice", id: "c-1" });
  const ask = schema.marks.dispatchAsk.create({ by: "bob", id: "a-1" });
  const doc = schema.node("doc", undefined, [
    schema.node("paragraph", { blockId: "block-1" }, [
      schema.text("Hello"),
      schema.text("QQ", [comment]),
    ]),
    schema.node("paragraph", { blockId: "block-2" }, [
      schema.text("ZZ", [comment, ask]),
      schema.text(" world."),
    ]),
    schema.node("paragraph", undefined, [schema.text("fox", [ask])]),
  ]);

  expect([
    ...markPlacements(
      doc,
      new Map([
        ["c-1", 40],
        ["a-1", 72],
      ])
    ),
  ]).toEqual([
    ["c-1", { blocks: ["block-1", "block-2"], pos: 6, top: 40 }],
    ["a-1", { pos: 10, top: 72 }],
  ]);
});

// A mark whose runs sit on either side of an empty paragraph - "QQ", Enter, Enter, "ZZ" - runs
// across that paragraph in the browser, and Dispatch requires a reject of it to be held to all
// three blocks: its placement names every top-level block from the first holding its text to the
// last. Control: markPlacements naming only the blocks that hold its text answers block-1 and
// block-3 alone, and the row fails at its toEqual.
test("markPlacements names every block from a mark's first to its last, an empty paragraph between them too", () => {
  const comment = schema.marks.proofComment.create({ by: "alice", id: "c-1" });
  const doc = schema.node("doc", undefined, [
    schema.node("paragraph", { blockId: "block-1" }, [
      schema.text("Hello"),
      schema.text("QQ", [comment]),
    ]),
    schema.node("paragraph", { blockId: "block-2" }),
    schema.node("paragraph", { blockId: "block-3" }, [
      schema.text("ZZ", [comment]),
      schema.text(" world."),
    ]),
  ]);

  expect([...markPlacements(doc, new Map([["c-1", 40]]))]).toEqual([
    ["c-1", { blocks: ["block-1", "block-2", "block-3"], pos: 6, top: 40 }],
  ]);
});

test("blockPlacements reports each stable block's position and offset", () => {
  const doc = schema.node("doc", undefined, [
    schema.node("paragraph", { blockId: "block-1" }, schema.text("First")),
    schema.node("paragraph", { blockId: "block-2" }, schema.text("Second")),
  ]);

  expect([
    ...blockPlacements(
      doc,
      new Map([
        ["block-1", 40],
        ["block-2", 72],
      ])
    ),
  ]).toEqual([
    ["block-1", { pos: 0, top: 40 }],
    ["block-2", { pos: 7, top: 72 }],
  ]);
});

// happy-dom lays nothing out, so each box is the one stated, every top a different one.
test("blockOffsets gives each block inside a fold its hidden block's top, reading that box once and not its own", () => {
  const root = document.createElement("div");
  root.getBoundingClientRect = () => ({ top: 100 }) as DOMRect;
  const visible = document.createElement("p");
  visible.setAttribute("data-block-id", "visible");
  visible.getBoundingClientRect = () => ({ top: 140 }) as DOMRect;
  const hidden = document.createElement("ul");
  hidden.setAttribute("data-block-id", "hidden");
  hidden.setAttribute(OUTLINE_HIDDEN_ATTR, "");
  hidden.setAttribute("hidden", "until-found");
  const hiddenBox = mock(() => ({ top: 172 }) as DOMRect);
  hidden.getBoundingClientRect = hiddenBox;
  const inside = document.createElement("li");
  inside.setAttribute("data-block-id", "inside");
  const insideBox = mock(() => ({ top: 900 }) as DOMRect);
  inside.getBoundingClientRect = insideBox;
  const alsoInside = document.createElement("li");
  alsoInside.setAttribute("data-block-id", "also-inside");
  const alsoInsideBox = mock(() => ({ top: 932 }) as DOMRect);
  alsoInside.getBoundingClientRect = alsoInsideBox;
  hidden.append(inside, alsoInside);
  root.append(visible, hidden);

  expect([...blockOffsets(root)]).toEqual([
    ["visible", 40],
    ["hidden", 72],
    ["inside", 72],
    ["also-inside", 72],
  ]);
  expect(insideBox).not.toHaveBeenCalled();
  expect(alsoInsideBox).not.toHaveBeenCalled();
  expect(hiddenBox).toHaveBeenCalledTimes(1);
});

test("composerKindFor maps every selection-bar composer action", () => {
  expect(composerKindFor("comment")).toBe("comment");
  expect(composerKindFor("suggest")).toBe("suggestion");
  expect(composerKindFor("ask")).toBe("ask");
});
