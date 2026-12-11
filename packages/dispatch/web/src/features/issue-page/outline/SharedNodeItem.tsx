import type { ReactNode } from "react";
import { AskBody, type AskBodyProps } from "../../ask-body/AskBody";
import { DecisionCard, type DecisionCardProps } from "../../decision-card/DecisionCard";
import { NodeGlyph } from "../NodeGlyph";
import { SharedNodeRow, type SharedNodeRowProps } from "../NodeRow";
import { authorText } from "../page-structure";
import {
  type NodeDispositionContext,
  nodeRenderers,
  type OutlineKind,
  type RowRendererFamily,
  resolveNodeDisposition,
} from "./node-kind-tables";
import { neutralKindMark, resolveNodeMarks } from "./node-marks";
import type { OutlineNode } from "./outline-source";
import { foldPreview, heldChildrenSummary, type ReaderFolds, readerFoldKey } from "./reader-fold";

/** Hosts pass the existing components' real read/write adapters, never replacement card bodies. */
export type SharedNodeContent =
  | { readonly kind: "ask"; readonly body: AskBodyProps }
  | { readonly kind: "decision"; readonly card: Omit<DecisionCardProps, "authorLine" | "kindMark"> }
  | { readonly kind: "text"; readonly renderText: (text: string) => ReactNode };

export function sharedNodeRenderer(
  kind: OutlineKind,
  content: SharedNodeContent
): RowRendererFamily {
  const renderer = nodeRenderers[kind];
  if (renderer.family === "ask-card") {
    if (content.kind !== "ask") throw new Error("A question requires the shared AskBody adapter.");
  } else if (renderer.family === "decision-card") {
    if (content.kind !== "decision")
      throw new Error("A decision requires its recorded decision maker.");
    if (content.card.decision.kind === "person") return "node-row";
  } else if (content.kind !== "text") {
    throw new Error("A text row requires its whole-text renderer.");
  }
  return renderer.family;
}

export interface SharedNodeItemProps
  extends Omit<SharedNodeRowProps, "nodeId" | "kind" | "marks" | "words" | "fold"> {
  readonly node: OutlineNode;
  readonly content: SharedNodeContent;
  readonly disposition: NodeDispositionContext;
  readonly folds: ReaderFolds;
  /** Held total from the read, not the number of loaded child rows. */
  readonly heldChildren: number;
  readonly onFoldsChange: (folds: ReaderFolds) => void;
}

/** One stored identity and one row frame for cards, person decisions, and typed text rows. */
export function SharedNodeItem({
  node,
  content,
  disposition,
  folds,
  heldChildren,
  onFoldsChange,
  ...row
}: SharedNodeItemProps): ReactNode {
  const resolved = resolveNodeDisposition(node, disposition);
  if (resolved.surface !== "row") return null;
  const family = sharedNodeRenderer(resolved.kind, content);
  const kind = neutralKindMark(resolved.kind);
  const marks = resolveNodeMarks(node.state, node.visibility).filter((mark) =>
    resolved.marks.includes(mark.word)
  );
  const folded = folds.has(node.id);
  let words: ReactNode;
  if (folded) {
    words = (
      <p data-node-fold-preview="" {...authorText}>
        {foldPreview(node.text)}
      </p>
    );
  } else if (content.kind === "ask") {
    words = <AskBody {...content.body} frame="card" />;
  } else if (content.kind === "decision" && family === "decision-card") {
    words = (
      <DecisionCard
        {...content.card}
        authorLine
        kindMark={{ word: kind.word, shape: <NodeGlyph token={kind.glyph} /> }}
      />
    );
  } else if (content.kind === "decision") {
    words = content.card.renderText({ markdown: node.text, tree: content.card.decision.text_tree });
  } else {
    words = content.renderText(node.text);
  }
  return (
    <div
      className="min-w-0"
      data-comment-target={resolved.comment ? "" : undefined}
      data-graph-menu={resolved.menu}
      data-lens-target={resolved.lens ? "" : undefined}
      data-node-renderer={family}
    >
      <SharedNodeRow
        {...row}
        fold={
          heldChildren > 0
            ? {
                folded,
                summary: heldChildrenSummary(heldChildren),
                onToggle: () => onFoldsChange(readerFoldKey(folds, node.id, "o")),
              }
            : undefined
        }
        kind={kind}
        marks={marks}
        nodeId={node.id}
        words={words}
      />
    </div>
  );
}
