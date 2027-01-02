import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import userEvent from "@testing-library/user-event";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { assembleTree } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { treeNode } from "../tree-fixtures";
import type { TreeViewName } from "../views/TreeView";
import { drawView, refuseReads, viewNodes, viewStep, wordsOf } from "../views/view-fixtures";
import { findingRead, lensRead, readingOf, riskRead } from "./analysis-fixtures";
import { withAnalyses } from "./analysis-nodes";
import { ANALYSIS_WORDS } from "./analysis-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = (): void => {};
beforeEach(() => {
  restore = refuseReads();
});
afterEach(() => restore());

const ANALYSIS_TEXT = ["Verdict ", "A finding on it.", "The rollout stalls.", "An agent reads it."];

function analysed(nodes: readonly ConversationNode[]): ConversationNode[] {
  const given = nodes.map((node, index) => ({
    ...node,
    lenses: [
      lensRead(index + 1, `dispatch://${node.kind}/${node.id}`, {
        findings: [findingRead(index + 1, `f${index}`, "A finding on it.")],
        risks: [riskRead(index + 1, "The rollout stalls.")],
      }),
    ],
    ...(node.answer === undefined
      ? {}
      : { readings: [readingOf(index + 1, "An agent reads it.")] }),
  }));
  return [...withAnalyses(given)];
}

const FILTERS: readonly TreeViewName[] = ["spec", "verification", "decisions", "plan"];

for (const view of FILTERS) {
  test(`${view} draws no lens, finding, risk or reading row`, () => {
    const nodes = analysed(viewNodes());
    const kinds = new Set([...assembleTree(nodes).rows.values()].map((row) => row.kind));
    for (const kind of ["lens", "finding", "risk", "reading"] as const)
      expect(kinds.has(kind)).toBe(true);
    const drawn = drawView(view, {
      nodes,
      ...(view === "plan" ? { steps: [viewStep("s1", "Roll out the canary.", [])] } : {}),
    });
    try {
      const words = wordsOf(drawn.container);
      for (const text of ANALYSIS_TEXT) expect(words).not.toContain(text);
      expect(drawn.container.querySelector('[data-tree-kind="lens"]')).toBeNull();
    } finally {
      drawn.unmount();
    }
  });
}

const CONSTRAINT = "5a0c6e1f-2b3d-4c5e-8f9a-0b1c2d3e4f5a";
const BOUND = "6b1d7f2a-3c4e-4d6f-9a0b-1c2d3e4f5a6b";

function bound(): ConversationNode[] {
  const constraint = treeNode({
    id: CONSTRAINT,
    kind: "constraint",
    rank: "z0",
    text: "Stay under 50 ms.",
  });
  const requirement = treeNode(
    { id: BOUND, kind: "requirement", state: "settled", text: "Reads come from the cache." },
    constraint
  );
  return [...viewNodes(), constraint, requirement];
}

test("Spec names the constraint that binds a statement, with a link to its row", async () => {
  const drawn = drawView("spec", { nodes: bound() });
  try {
    const row = drawn.part("data-view-requirement", rowIdOf("requirement", BOUND));
    const line = row.querySelector<HTMLElement>(
      `[data-view-constrained-by="${rowIdOf("constraint", CONSTRAINT)}"]`
    );
    expect(line?.textContent).toBe(`${ANALYSIS_WORDS.constrainedBy} Stay under 50 ms.`);
    const link = line?.querySelector<HTMLElement>("[data-view-open]");
    if (link == null) throw new Error("the line draws no link");
    await userEvent.setup().click(link);
    expect(drawn.opened).toEqual([rowIdOf("constraint", CONSTRAINT)]);
    expect(drawn.container.querySelectorAll("[data-view-constrained-by]").length).toBe(1);
  } finally {
    drawn.unmount();
  }
});
