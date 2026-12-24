import { beforeAll, expect, test } from "bun:test";
import { Schema } from "@legion/proof-editor/display";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { blockPlacements, composerKindFor, markPlacements } from "./marks";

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

test("composerKindFor maps every selection-bar composer action", () => {
  expect(composerKindFor("comment")).toBe("comment");
  expect(composerKindFor("suggest")).toBe("suggestion");
  expect(composerKindFor("ask")).toBe("ask");
});
