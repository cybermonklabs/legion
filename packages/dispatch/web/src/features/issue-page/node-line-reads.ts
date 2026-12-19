import { type ReactNode, useMemo } from "react";

import type { DisplayTree } from "../../api/types";
import { useLoadedEngine } from "../refs/parsed-references";
import { usePlainHeadline } from "../refs/plain-text";
import { EMPTY_CUT } from "../refs/task-comments";
import { drawnLine, firstLineOf } from "./first-line";
import type { TreeNode } from "./issue-tree";
import { lineReading } from "./outline-core";

/**
 * A node's one line (R1), as every place that draws one draws it - a folded branch's line
 * (`FirstLine`), a parent's line under a filter (`NodeParentLine`), a crumb above a zoom
 * (`IssueTree.tsx`'s `CrumbName`), a pin in Details (`IssuePins.tsx`'s `PinLine`) and a task's
 * line in the Plan view (`plan-filter/PlanFilterBody.tsx`'s `useTaskLine`): its node's first
 * line, projected from its words by the shared plain-text projection (`lineReading`) and cut by
 * R1's first-line rule (`firstLineOf`), with an ellipsis only where the cut ended inside a
 * sentence (`drawnLine`), so a heading never runs into the paragraph after it. A reference in it
 * reads as the same reference in the node's row does (`RowText.tsx`): as its target's current
 * name once it resolves, and as the words its author wrote until then (R8, issue page decision
 * 350); and a numbered step keeps its number (decisions 66 and 88). The issue's own line is its
 * key and then its projected title, the key handed to R1's rule apart from the title, which reads
 * a label after it (`LineReading.key`). Each role is read by the issue the node's record is on.
 * `line` is `undefined` until the projection has answered, which is one pre-paint commit on a
 * page whose engine is loaded, and `""` for a node whose words hold none. `reads` draws nothing
 * and the caller mounts it where it draws the line.
 */
export function useNodeLine(
  node: Pick<TreeNode, "id" | "source" | "text" | "tree" | "type">,
  {
    surface,
  }: {
    readonly surface:
      | "issue-pin"
      | "issue-page-history-block"
      | "node-row-first-line"
      | "node-row-parent-line"
      | "outline-crumb"
      | "plan-task-line";
  }
): { line: string | undefined; reads: ReactNode } {
  const { id, source, text: stored, tree, type } = node;
  const reading = useMemo(
    () => lineReading({ id, text: stored, tree, type }),
    [id, stored, tree, type]
  );
  const markdown = "markdown" in reading ? reading.markdown : undefined;
  // A stored text with no reading is parsed here, once for as long as the line draws it, as the
  // row's own words are (`RowText`), and its parse is drawn as a reading is:
  // the projection runs again on every name the page publishes, and handed the text alone it
  // would parse it again each time. The parse keeps soft breaks as line breaks, as the
  // projection's parse of a first line does, and the text goes beside it, so the line names only
  // what the text cites. Until the engine loads, and for a text it refuses, the line is
  // `undefined`, as the projection answers for either.
  const { engine } = useLoadedEngine();
  const parsed = useMemo(
    () =>
      markdown === undefined || engine === undefined
        ? undefined
        : (engine.parse(markdown, "line")?.toJSON() as DisplayTree | undefined),
    [engine, markdown]
  );
  const { reads, text } = usePlainHeadline(
    "tree" in reading ? reading.tree : parsed,
    parsed === undefined ? undefined : markdown,
    { firstLine: markdown !== undefined, issue: source?.issue, surface, taskComments: EMPTY_CUT }
  );
  const words = "none" in reading ? "" : text?.text;
  const key = "key" in reading ? reading.key : undefined;
  return {
    line: words === undefined ? undefined : drawnLine(firstLineOf(words, key)),
    reads,
  };
}
