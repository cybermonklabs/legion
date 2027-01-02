import type { IssueDetails } from "@legion/contracts";
import { useMemo } from "react";
import type { PublishedReferences } from "../refs/reference-names";
import type { TreeNode } from "./issue-tree";
import { STATE_LINES } from "./page-words";
import { type FailedRead, NO_FAILED_READS, type ReadKey } from "./tree-read-state";
import { type IssueTreeView, type NamesFailure, useIssueTree } from "./useIssueTree";

export interface OutlineReads {
  readonly failed: readonly FailedRead[];
  readonly names: readonly FailedRead[];
  readonly namesHeld: boolean;
  readonly published: PublishedReferences;
  readonly reads: IssueTreeView["reads"];
  readonly readsHeld: boolean;
  readonly readsSettled: boolean;
  readonly root: TreeNode;
}

function useNamesLine(namesFailure: NamesFailure | undefined): readonly FailedRead[] {
  return useMemo(
    (): readonly FailedRead[] =>
      namesFailure === undefined
        ? NO_FAILED_READS
        : [
            {
              ...namesFailure,
              bringsQuestions: false,
              hashes: [],
              key: "names",
              message: STATE_LINES.names_unreadable,
              placesRows: false,
            },
          ],
    [namesFailure]
  );
}

export function useOutlineReads(issue: IssueDetails, rowReads?: readonly ReadKey[]): OutlineReads {
  const {
    blocksHeld,
    failed: sourceFailed,
    namesFailure,
    namesHeld,
    published,
    reads,
    readsSettled,
    root,
  } = useIssueTree(issue, rowReads);
  const names = useNamesLine(namesFailure);
  const failed = useMemo(
    () => (names.length === 0 ? sourceFailed : [...sourceFailed, ...names]),
    [names, sourceFailed]
  );
  return {
    failed,
    names,
    namesHeld,
    published,
    reads,
    readsHeld: reads.held && blocksHeld,
    readsSettled,
    root,
  };
}
