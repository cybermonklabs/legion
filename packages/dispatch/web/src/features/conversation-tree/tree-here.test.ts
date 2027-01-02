import { expect, test } from "bun:test";

import type { Artifact } from "@legion/contracts";
import { conversationPage, IDS, sampleNodes, treeNode } from "./tree-fixtures";
import {
  conversationAsked,
  conversationTreeAnswered,
  conversationTreeDrawn,
  conversationViewsDrawn,
  holdsRequirement,
  holdsSpecDocument,
  holdsWork,
  type TreeIssue,
  threadsShown,
  treeViewsDrawn,
  worksInTree,
} from "./tree-here";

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

test("a document is written once one of its versions holds words, also when a person took every word out and the read gives its newest version alone", () => {
  const emptied = specOf(12, 0);
  expect([
    holdsSpecDocument(undefined),
    holdsSpecDocument(specOf()),
    holdsSpecDocument(specOf(0)),
    holdsSpecDocument(specOf(12)),
    holdsSpecDocument(emptied),
    holdsSpecDocument({ ...emptied, versions: (emptied.versions ?? []).slice(1) }),
    holdsSpecDocument(specOf(0, 12)),
    holdsSpecDocument(specOf(undefined)),
  ]).toEqual([false, false, false, true, true, true, true, true]);
});

test("a document whose row tells its newest version in place of a list is written by the same rule", () => {
  const rowOf = (latest_version: number | null, latest_version_size: number | null) =>
    ({ latest_version, latest_version_size, versions: null }) as unknown as Artifact;
  expect([
    holdsSpecDocument(rowOf(null, null)),
    holdsSpecDocument(rowOf(1, 0)),
    holdsSpecDocument(rowOf(1, 12)),
    holdsSpecDocument(rowOf(2, 0)),
    holdsSpecDocument(rowOf(1, null)),
  ]).toEqual([false, false, true, true, true]);
});

test("the tree holds a requirement only when one of its nodes is a requirement", () => {
  const post = treeNode({ id: IDS.post, kind: "comment", text: "An invented post." });
  expect([
    holdsRequirement(pages([])),
    holdsRequirement(pages([post])),
    holdsRequirement(pages(sampleNodes())),
  ]).toEqual([false, false, true]);
});

test("with the switch on, the views draw the tree's view where the issue has no spec document, the document below it where the tree holds a requirement too, and today's panel otherwise", () => {
  expect([
    treeViewsDrawn(true, true, false, false),
    treeViewsDrawn(true, true, true, false),
    treeViewsDrawn(true, false, false, false),
    treeViewsDrawn(true, false, undefined, false),
    treeViewsDrawn(true, false, undefined, true),
  ]).toEqual(["today", "both", "tree", "tree", "tree"]);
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

const TOP: TreeIssue = { closed_at: null, parent: null };
const DONE: TreeIssue = { closed_at: "2026-12-20T10:00:00Z", parent: null };
const CHILD: TreeIssue = { closed_at: null, parent: "CORE-1" };

test("the address asks for the tree or today's page; with neither, the stored choice asks", () => {
  expect([
    conversationAsked("?conversation=tree", "today"),
    conversationAsked("?conversation=today", undefined),
    conversationAsked("", "today"),
    conversationAsked("?conversation=other", "today"),
    conversationAsked("?conversation=other", undefined),
    conversationAsked("", undefined),
  ]).toEqual(["tree", "today", "today", "today", undefined, undefined]);
});

test("a tree holds work where one of its nodes is a requirement or a check", () => {
  const post = treeNode({ id: IDS.post, kind: "comment", text: "An invented post." });
  const check = treeNode({ id: IDS.c1, kind: "check", text: "An invented check." });
  expect([
    holdsWork(pages([])),
    holdsWork(pages([post])),
    holdsWork(pages([post, check])),
    holdsWork(pages(sampleNodes())),
  ]).toEqual([false, false, true, true]);
});

test("an issue works in its tree where its read says so, or a tree read on the page shows work", () => {
  expect([
    worksInTree(undefined, undefined),
    worksInTree(CHILD, undefined),
    worksInTree({ ...CHILD, conversation_nodes: false }, false),
    worksInTree({ ...CHILD, conversation_nodes: true }, undefined),
    worksInTree(CHILD, true),
  ]).toEqual([false, false, false, true, true]);
});

test("asked for neither, the Conversation tab draws the tree where the issue works in it, or has no parent and is not done", () => {
  expect([
    conversationTreeDrawn(undefined, TOP, false, undefined),
    conversationTreeDrawn(undefined, DONE, false, undefined),
    conversationTreeDrawn(undefined, CHILD, false, true),
    conversationTreeDrawn(undefined, CHILD, true, undefined),
    conversationTreeDrawn(undefined, DONE, true, undefined),
    conversationTreeDrawn(undefined, undefined, false, undefined),
  ]).toEqual([true, false, false, true, true, true]);
});

test("?conversation=today draws today's page anywhere, and ?conversation=tree keeps the switch's child rule", () => {
  expect([
    conversationTreeDrawn("today", TOP, true, true),
    conversationTreeDrawn("today", CHILD, true, true),
    conversationTreeDrawn("tree", DONE, false, undefined),
    conversationTreeDrawn("tree", CHILD, false, undefined),
    conversationTreeDrawn("tree", CHILD, false, false),
    conversationTreeDrawn("tree", CHILD, false, true),
    conversationTreeDrawn("tree", CHILD, true, undefined),
  ]).toEqual([false, false, true, false, false, true, true]);
});

test("asked for the tree, a child that holds no work waits on its tree read, and a read that failed answers today's page", () => {
  expect([
    conversationTreeAnswered("tree", CHILD, false, undefined, false),
    conversationTreeAnswered("tree", CHILD, false, undefined, true),
    conversationTreeAnswered("tree", CHILD, false, false, false),
    conversationTreeAnswered("tree", CHILD, false, true, false),
    conversationTreeAnswered("tree", CHILD, true, undefined, false),
    conversationTreeAnswered("tree", TOP, false, undefined, false),
    conversationTreeAnswered("today", CHILD, false, undefined, false),
    conversationTreeAnswered(undefined, CHILD, false, undefined, false),
  ]).toEqual([undefined, false, false, true, true, true, false, false]);
});

test("asked for neither, the views draw today's panel at once where the issue does not work in its tree, also with no spec document", () => {
  expect([
    conversationViewsDrawn(undefined, false, false, false, undefined, false),
    conversationViewsDrawn(undefined, false, false, true, undefined, false),
    conversationViewsDrawn(undefined, true, false, true, undefined, false),
    conversationViewsDrawn(undefined, true, true, false, undefined, false),
    conversationViewsDrawn(undefined, true, true, true, undefined, false),
    conversationViewsDrawn(undefined, true, true, true, false, false),
  ]).toEqual(["today", "today", "today", "tree", "wait", "today"]);
});

test("the views of an issue with no written document read the tree wherever Conversation draws it, also before the first requirement", () => {
  expect(conversationViewsDrawn(undefined, true, false, false, undefined, false)).toBe("tree");
});

test("a requirement in the tree and a written document are both drawn, and a tree that could not be read leaves the document", () => {
  expect([
    conversationViewsDrawn(undefined, true, true, true, true, false),
    conversationViewsDrawn("tree", true, true, true, true, false),
    conversationViewsDrawn(undefined, true, true, true, undefined, true),
  ]).toEqual(["both", "both", "today"]);
});

test("?conversation=today draws today's views, and ?conversation=tree decides them as the switch did", () => {
  expect([
    conversationViewsDrawn("today", false, true, false, true, false),
    conversationViewsDrawn("tree", undefined, false, false, undefined, false),
    conversationViewsDrawn("tree", true, false, false, undefined, false),
    conversationViewsDrawn("tree", true, false, true, undefined, false),
  ]).toEqual(["today", "wait", "tree", "wait"]);
});

test("the Threads tab shows where the tree is drawn, and with ?threads=1 alone", () => {
  expect([
    threadsShown("", true),
    threadsShown("", false),
    threadsShown("?threads=1", false),
    threadsShown("?conversation=today&threads=1", false),
    threadsShown("?conversation=today", false),
  ]).toEqual([true, false, true, true, false]);
});
