import type { DisplayTree } from "../../api/types";
import { storedReading } from "../decision-card/stored-reading";
import { firstBlockWordsRaw } from "./issue-tree";
import type { NodeType } from "./page-words";
import { titleReading } from "./statement-rules";

/**
 * The words a node's one line is cut from (R1's first-line rule, `firstLineOf`) for a caller
 * that names each reference in them itself, a bare address as written: a Contents entry
 * (`IssueContents.tsx`) and a person's quote and a decision's line (`spec-decided-by.ts`). The
 * words its reading opens with (`firstBlockWordsRaw`), and where the node has no reading the same
 * of its stored text's reading (`storedReading`), in the shape of the server's reading, its white
 * space collapsed: a stored text is markdown, and its marks are no word of it, so a plan task
 * stored as `**1\. Stand the harness up.** Run it.` reads `1. Stand the harness up. Run it.`. A
 * title - the issue's and a child issue's - is no markdown and is read as one text run
 * (`titleReading`), as its one line is projected (`lineReading`). A `TreeNode` passes as it is,
 * and a decision as `{ text, tree: text_tree }`. The node holds its stored text's reading, so it
 * is remembered while the node lives.
 *
 * It stands apart from `outline-core.ts` because it parses: the shared placement and selection
 * run in the app's entry chunk for the reads started by `OutlineFrontierReads` before the page's
 * chunk arrives. The stored-text parse comes with the page that draws a Contents entry or a quote.
 */
export function lineWordsRaw(node: {
  readonly text: string;
  readonly tree?: DisplayTree;
  readonly type?: NodeType;
}): string {
  if (node.type === "issue" || node.type === "child_issue") {
    return firstBlockWordsRaw(titleReading(node.text)).replace(/\s+/gu, " ").trim();
  }
  if (node.tree !== undefined) return firstBlockWordsRaw(node.tree);
  return firstBlockWordsRaw(storedReading(node.text, node)).replace(/\s+/gu, " ").trim();
}
