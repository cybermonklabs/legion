import type { DisplayTree } from "@legion/contracts";
import { type ReactNode, useMemo } from "react";
import type { DecisionEntry } from "../../api/node-list";
import { plainHeadlineText } from "../refs/markdown-engine";
import {
  type RenderedPlainHeadline,
  renderPlainHeadline,
  usePlainHeadline,
} from "../refs/plain-text";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "../refs/task-comments";
import type { TextSource } from "../refs/text-references";
import { firstWordedBlock } from "../refs/tree-fragment";
import { decisionName, ownTree } from "./decision-text";

type HeadedDecision = Pick<DecisionEntry, "question" | "text" | "text_tree">;

export function decisionHeading(decision: HeadedDecision): string {
  return decision.question ?? decisionName(decision.text_tree, decision.text);
}

export function decisionHeadingTree(decision: HeadedDecision): DisplayTree | undefined {
  if (decision.question !== null) {
    return decision.text === decision.question ? decision.text_tree : undefined;
  }
  const tree = ownTree(decision.text_tree);
  return tree === undefined || !Array.isArray(tree.content) ? undefined : firstWordedBlock(tree);
}

export function useDecisionHeadingWords(
  decision: HeadedDecision,
  source: TextSource | undefined
): {
  content: RenderedPlainHeadline;
  // biome-ignore lint/plugin/free-element-prop: this is the result of a hook and not a prop; the element draws nothing, it only mounts the name queries beside the caller's text
  reads: ReactNode;
  taskComments: TaskCommentScope;
  tree: DisplayTree | undefined;
  words: string;
} {
  const headingTree = useMemo(() => decisionHeadingTree(decision), [decision]);
  const heading = useMemo(() => decisionHeading(decision), [decision]);
  const taskComments = decision.question === null ? EMPTY_CUT : WHOLE_TEXT;
  const { reads, text } = usePlainHeadline(headingTree, heading, {
    taskComments,
    source,
    surface: "decision-heading-words",
  });
  return {
    content: renderPlainHeadline(text?.text ?? heading, text),
    reads,
    taskComments,
    tree: headingTree,
    words: plainHeadlineText(text) ?? heading,
  };
}
