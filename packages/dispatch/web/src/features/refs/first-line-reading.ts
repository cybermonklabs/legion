import type { DispatchReadingSurface } from "@legion/contracts";
import { type ReactNode, useMemo } from "react";

import type { DisplayTree } from "../../api/types";
import { drawnLine, firstLineOf } from "./first-line";
import { useLoadedEngine } from "./parsed-references";
import { usePlainHeadline } from "./plain-text";
import { EMPTY_CUT } from "./task-comments";
import { firstWordedBlock } from "./tree-fragment";

export type FirstLineReading =
  | { readonly key?: string; readonly tree: DisplayTree }
  | { readonly markdown: string }
  | { readonly none: true };

export function firstLineReading(text: string, tree: DisplayTree | undefined): FirstLineReading {
  if (tree === undefined) return { markdown: text };
  const block = firstWordedBlock(tree);
  return block === undefined ? { none: true } : { tree: block };
}

export function useFirstLine(
  reading: FirstLineReading,
  { issue, surface }: { issue: string | undefined; surface: DispatchReadingSurface }
): { line: string | undefined; reads: ReactNode } {
  const markdown = "markdown" in reading ? reading.markdown : undefined;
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
    { firstLine: markdown !== undefined, issue, surface, taskComments: EMPTY_CUT }
  );
  const words = "none" in reading ? "" : text?.text;
  const key = "key" in reading ? reading.key : undefined;
  return {
    line: words === undefined ? undefined : drawnLine(firstLineOf(words, key)),
    reads,
  };
}
