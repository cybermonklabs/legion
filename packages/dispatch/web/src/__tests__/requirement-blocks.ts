import type { RequirementCoverage } from "@legion/contracts";
import { type NodeView, type ProseMirrorNode, Schema } from "@legion/proof-editor/testing";
import { act } from "@testing-library/react";
import type { FakeEditor } from "./document-runtime";

export const requirementSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    requirement: {
      attrs: { blockId: { default: null } },
      content: "paragraph+",
      group: "block",
    },
  },
});

export function coverageRow(
  blockId: string,
  words: string,
  gaps: readonly string[]
): RequirementCoverage {
  return {
    block_id: blockId,
    checks: gaps.includes("has no check") ? 0 : 1,
    gaps: [...gaps],
    plan_tasks: gaps.includes("has no plan task") ? 0 : 1,
    ref: `dispatch://CORE-1/spec#b-${blockId}`,
    text: words,
  };
}

export async function drawRequirement(
  editor: FakeEditor,
  blockId: string,
  words: string,
  before?: NodeView
): Promise<NodeView> {
  const nodeViews = editor.viewProps.nodeViews as Record<
    string,
    ((node: ProseMirrorNode) => NodeView) | undefined
  >;
  const construct = nodeViews.requirement;
  if (construct === undefined) throw new Error("the editor installed no requirement node view");
  let view: NodeView | undefined;
  await act(async () => {
    view = construct(
      requirementSchema.node("requirement", { blockId }, [
        requirementSchema.node("paragraph", null, [requirementSchema.text(words)]),
      ])
    );
    const paragraph = document.createElement("p");
    paragraph.textContent = words;
    view.contentDOM?.append(paragraph);
    if (before === undefined) editor.root.append(view.dom);
    else before.dom.before(view.dom);
  });
  return view as NodeView;
}
