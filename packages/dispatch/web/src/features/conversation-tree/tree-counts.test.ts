import { afterEach, expect, test } from "bun:test";
import { cleanup } from "@testing-library/react";

import type { ConversationNode } from "./conversation-wire";
import { treeCounts, treeCountsOf } from "./tree-counts";
import { conversationPage } from "./tree-fixtures";
import { drawView, viewNodes } from "./views/view-fixtures";

afterEach(cleanup);

const DRAWN = {
  decisions: "data-view-decision",
  spec: "data-view-requirement",
  verification: "data-view-check",
} as const;

function drawnCount(view: keyof typeof DRAWN, nodes: ConversationNode[]): number {
  const drawn = drawView(view, { nodes });
  try {
    return new Set(drawn.ids(DRAWN[view])).size;
  } finally {
    drawn.unmount();
  }
}

test("each count is the number of entries its view draws: requirements on Spec, checks on Verification once each, decisions on Decisions", () => {
  const nodes = viewNodes();
  const counts = treeCounts(nodes);
  expect(counts).toEqual({
    decisions: drawnCount("decisions", nodes),
    spec: drawnCount("spec", nodes),
    verification: drawnCount("verification", nodes),
  });
  expect(counts.spec, "the fixture draws no requirement").toBeGreaterThan(0);
  expect(counts.verification, "the fixture draws no check").toBeGreaterThan(0);
  expect(counts.decisions, "the fixture draws no decision").toBeGreaterThan(0);
});

test("a check that serves two requirements counts once on Verification", () => {
  const nodes = viewNodes();
  const drawn = drawView("verification", { nodes });
  try {
    const ids = drawn.ids(DRAWN.verification);
    expect(ids.length, "no check is drawn under two requirements").toBeGreaterThan(
      new Set(ids).size
    );
    expect(treeCounts(nodes).verification).toBe(new Set(ids).size);
  } finally {
    drawn.unmount();
  }
});

test("a read of every page counts the nodes of all pages, and an empty read counts nothing", () => {
  const nodes = viewNodes();
  const half = Math.ceil(nodes.length / 2);
  expect(
    treeCountsOf({
      pageParams: [null, "next"],
      pages: [conversationPage(nodes.slice(0, half)), conversationPage(nodes.slice(half))],
    })
  ).toEqual(treeCounts(nodes));
  expect(treeCountsOf({ pageParams: [null], pages: [conversationPage([])] })).toEqual({
    decisions: 0,
    spec: 0,
    verification: 0,
  });
});
