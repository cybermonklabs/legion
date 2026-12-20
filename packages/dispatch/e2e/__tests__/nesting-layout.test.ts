import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import {
  boxDifferences,
  shapeDifferences,
  shapeOf,
  treeSignature,
  typedAtDeepest,
} from "../nesting-layout";

const paragraph = (text: string): DocumentJSON => ({
  content: [{ text, type: "text" }],
  type: "paragraph",
});

const heading = (level: number): DocumentJSON => ({
  content: [{ attrs: { level }, content: [{ text: "title", type: "text" }], type: "heading" }],
  type: "doc",
});

const siblings: DocumentJSON = {
  content: [
    {
      content: [
        { content: [paragraph("first")], type: "list_item" },
        { content: [paragraph("last")], type: "list_item" },
      ],
      type: "bullet_list",
    },
    paragraph("outside"),
  ],
  type: "doc",
};

const merged: DocumentJSON = {
  content: [
    {
      content: [{ content: [paragraph("first"), paragraph("last")], type: "list_item" }],
      type: "bullet_list",
    },
    paragraph("outside"),
  ],
  type: "doc",
};

test("a heading at another level parts the shapes and the tree signatures", () => {
  const first = heading(1);
  const second = heading(2);
  expect(shapeDifferences("drawn", shapeOf(first), shapeOf(first))).toEqual([]);
  expect(shapeDifferences("drawn", shapeOf(first), shapeOf(second))).not.toEqual([]);
  expect(treeSignature(first)).not.toEqual(treeSignature(second));
});

test("a heading the server stores without its default level is the editor's level-1 heading", () => {
  const stored: DocumentJSON = {
    content: [{ content: [{ text: "title", type: "text" }], type: "heading" }],
    type: "doc",
  };
  expect(shapeDifferences("stored", shapeOf(heading(1)), shapeOf(stored))).toEqual([]);
  expect(treeSignature(stored)).toEqual(treeSignature(heading(1)));
  expect(shapeDifferences("stored", shapeOf(heading(2)), shapeOf(stored))).not.toEqual([]);
  expect(treeSignature(stored)).not.toEqual(treeSignature(heading(2)));
});

test("two sibling items merged into one part the shapes by their structure alone", () => {
  expect(shapeOf(merged).blocks).toEqual(shapeOf(siblings).blocks);
  expect(shapeDifferences("drawn", shapeOf(siblings), shapeOf(merged))).not.toEqual([]);
});

test("typing at the deepest level changes that last block alone", () => {
  const original = shapeOf(siblings);
  const typed = typedAtDeepest(original, "zz");
  expect(typed.structure).toEqual(original.structure);
  expect(typed.blocks.map(({ text }) => text)).toEqual(["first", "lastzz", "outside"]);
  expect(original.blocks.map(({ text }) => text)).toEqual(["first", "last", "outside"]);
  expect(typed.deepest).toBe(1);
  expect(shapeDifferences("drawn", typed, original)).not.toEqual([]);
});

test("a drawn block becoming undrawn differs even when both element boxes are zero", () => {
  const drawn = [["paragraph", 0, 0, 0, 0, true]] as const;
  const undrawn = [["paragraph", 0, 0, 0, 0, false]] as const;
  expect(boxDifferences(drawn, drawn)).toEqual([]);
  expect(boxDifferences(undrawn, undrawn)).toEqual([]);
  expect(boxDifferences(undrawn, drawn)).not.toEqual([]);
  expect(boxDifferences([], drawn)).not.toEqual([]);
});
