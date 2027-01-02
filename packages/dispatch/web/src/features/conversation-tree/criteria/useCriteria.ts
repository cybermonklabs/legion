import { useCallback, useLayoutEffect, useRef } from "react";
import type { AssembledTree, TreeRow } from "../assemble";
import { ROW_ATTRIBUTE } from "../row-name";
import { type Line, nodeRowOf } from "../tree-lines";
import {
  criterionLabel,
  criterionLanding,
  type Landing,
  readerStayed,
  takesCriterion,
} from "./criteria";

export interface Criteria {
  readonly takes: (row: TreeRow) => boolean;
  readonly labelOf: (line: Line, parent: string | null) => string | undefined;
}

export function useCriteria({
  issueKey,
  lines,
  mayWrite,
  mayWriteCriteria,
  parentOf,
  show,
  tree,
}: {
  readonly issueKey: string;
  readonly lines: readonly Line[];
  readonly mayWrite: boolean;
  readonly mayWriteCriteria: boolean;
  readonly parentOf: (key: string) => string | null | undefined;
  readonly show: (row: string) => void;
  readonly tree: AssembledTree;
}): Criteria {
  const unsent = useRef(new Set<string>());
  const waiting = useRef(new Map<string, Landing>());
  useLayoutEffect(() => {
    for (const line of lines) {
      if (line.kind !== "criterion") continue;
      if (line.stored === undefined) {
        unsent.current.add(line.key);
        continue;
      }
      if (!unsent.current.delete(line.key)) continue;
      const landing = criterionLanding(line, parentOf(line.key) ?? null);
      if (landing !== undefined) waiting.current.set(line.key, landing);
    }
    for (const [key, landing] of waiting.current) {
      if (!tree.rows.has(landing.row)) continue;
      waiting.current.delete(key);
      if (readerStayed(landing.stayed, ROW_ATTRIBUTE)) show(landing.row);
    }
  });
  const takes = useCallback(
    (row: TreeRow) => takesCriterion(row, { issueKey, mayWrite, mayWriteCriteria }),
    [issueKey, mayWrite, mayWriteCriteria]
  );
  const labelOf = useCallback(
    (line: Line, parent: string | null) =>
      line.kind === "criterion"
        ? criterionLabel(parent === null ? undefined : tree.rows.get(nodeRowOf(parent)))
        : undefined,
    [tree.rows]
  );
  return { labelOf, takes };
}
