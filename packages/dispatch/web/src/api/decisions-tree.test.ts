import { expect, test } from "bun:test";

import type { IssueTreeNode } from "@legion/contracts";

import { decisionsFromTree } from "./decisions-tree";

// Two questions one edit wrote are two asks one index pass opened, made at one time, which the
// Decisions query's read answers in the tree's order: the first block's ask first, whatever their
// ids (refs.CompareSiblings). The tab keeps that order for a tie of time and does not reorder the
// two by id. The first block's ask has the larger id in one case and the smaller id in the other,
// so an order by id, either way, fails one of them.

const madeAt = "2026-11-30T16:18:43.814961Z";
const largerId = "f1a00000-0000-4000-8000-000000000001";
const smallerId = "0b200000-0000-4000-8000-000000000002";

function openAsk(id: string, question: string): IssueTreeNode {
  return {
    ask: { multiple: false, options: [], urgency: "med" },
    attributes: {},
    author: [],
    id,
    kind: "ask",
    made_at: madeAt,
    parent: null,
    rank: null,
    role: "query",
    state: "live",
    supertag: "ask",
    text: question,
    visibility: "project",
  };
}

test("two open asks made at one time keep the order the read answered them in, not the order of their ids", () => {
  for (const [firstAsk, secondAsk] of [
    [largerId, smallerId],
    [smallerId, largerId],
  ] as const) {
    const decisions = decisionsFromTree(
      "CORE-1",
      [
        openAsk(firstAsk, "Which store holds the queue?"),
        openAsk(secondAsk, "Which clock dates a write?"),
      ],
      []
    );
    const order = (decisions.entries ?? []).map((entry) => entry.node.id);
    if (order.join(" ") !== `${firstAsk} ${secondAsk}`) {
      throw new Error(
        `decisionsFromTree answers the open asks in the order ${order.join(", ")}, both made at ${madeAt}: want the ask ${firstAsk} of the first block before the ask ${secondAsk} of the second block, in the order the read answered them, not by their ids`
      );
    }
    expect(order).toEqual([firstAsk, secondAsk]);
  }
});
