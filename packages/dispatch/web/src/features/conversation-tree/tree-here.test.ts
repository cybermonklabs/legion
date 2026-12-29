import { expect, test } from "bun:test";

import type { Artifact } from "../../api/types";
import { conversationPage, IDS, sampleNodes, treeNode } from "./tree-fixtures";
import { holdsRequirement, holdsSpecDocument, treeViewsDrawn } from "./tree-here";

const pages = (nodes: ReturnType<typeof sampleNodes>) => ({
  pageParams: [null],
  pages: [conversationPage(nodes)],
});

const specOf = (...sizes: (number | undefined)[]) =>
  ({
    versions: sizes.map((size, index) => ({
      authors: null,
      created_at: "2026-12-20T10:00:00Z",
      named: false,
      number: index + 1,
      size,
      summary: null,
    })),
  }) as unknown as Artifact;

test("a spec document holds words when its newest version is not empty, or does not give its size", () => {
  expect([
    holdsSpecDocument(undefined),
    holdsSpecDocument(specOf()),
    holdsSpecDocument(specOf(0)),
    holdsSpecDocument(specOf(12)),
    holdsSpecDocument(specOf(12, 0)),
    holdsSpecDocument(specOf(0, 12)),
    holdsSpecDocument(specOf(undefined)),
  ]).toEqual([false, false, false, true, false, true, true]);
});

test("the tree holds a requirement only when one of its nodes is a requirement", () => {
  const post = treeNode({ id: IDS.post, kind: "comment", text: "An invented post." });
  expect([
    holdsRequirement(pages([])),
    holdsRequirement(pages([post])),
    holdsRequirement(pages(sampleNodes())),
  ]).toEqual([false, false, true]);
});

test("with the switch on, the views draw the tree's view where the tree holds a requirement or the issue has no spec document, and today's panel otherwise", () => {
  expect([
    treeViewsDrawn(true, true, false, false),
    treeViewsDrawn(true, true, true, false),
    treeViewsDrawn(true, false, false, false),
    treeViewsDrawn(true, false, undefined, false),
    treeViewsDrawn(true, false, undefined, true),
  ]).toEqual(["today", "tree", "tree", "tree", "tree"]);
});

test("on an issue with a spec document, the views draw nothing while the read is out, and today's panel when it fails", () => {
  expect([
    treeViewsDrawn(true, true, undefined, false),
    treeViewsDrawn(true, true, undefined, true),
  ]).toEqual(["wait", "today"]);
});

test("with the switch off, the views draw today's panel", () => {
  expect([
    treeViewsDrawn(false, false, true, false),
    treeViewsDrawn(false, true, undefined, false),
  ]).toEqual(["today", "today"]);
});
