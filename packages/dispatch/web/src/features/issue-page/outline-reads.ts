import { useMemo } from "react";

import type { IssueDetails } from "../../api/types";
import type { PublishedReferences } from "../refs/reference-names";
import type { IssueTreeReads, TreeNode } from "./issue-tree";
import { useIssueTreeReads } from "./issue-tree-reads";
import { OUTLINE_STATE_LINES } from "./node-words";
import { type FailedRead, NO_FAILED_READS } from "./tree-read-state";
import type { IssueTreeView, NamesFailure } from "./useIssueTree";

/** What the outline's reads give (`useOutlineReads`). Each field is one value for as long as the
 *  reads say the same; the object holding them is new on every render. */
export interface OutlineReads {
  /** The line of each read the tree's rows come from that stands failed (`standsFailed`), and
   *  the names' line while it stands (`IssueTreeView.namesFailure`), in the order the reads are
   *  given: the six reads (`reads`), each document's blocks (`treeDocumentIds`), and the names
   *  last, as the tree reads them last (`useIssueTree`). Empty while no line stands. */
  readonly failed: readonly FailedRead[];
  /** The names' line alone while it stands (`IssueTreeView.namesFailure`), the last of `failed`:
   *  one line in the outline's words with its Retry, which a view the stage draws in the
   *  outline's place draws over its own lines, and the one empty list (`NO_FAILED_READS`) while
   *  none stands. */
  readonly names: readonly FailedRead[];
  /** Whether the names the tree is built from are held (`IssueTreeView.namesHeld`): a plan
   *  task's or a callout's words come from them alone, so what a words filter matches waits on
   *  them, as well as on the reads the nodes come from (`readsHeld`). */
  readonly namesHeld: boolean;
  /** What the page publishes of its batched names read (`IssueTreeView.published`), which the
   *  outline hands its rows in the render that draws them (`IssueTree`'s `published`). */
  readonly published: PublishedReferences;
  /** The conversation answers and whether all six source reads hold their answers. */
  readonly reads: IssueTreeView["reads"];
  /** Whether every read the tree's nodes come from holds its answer: `reads.held`, and every
   *  document the tree reads holding its blocks (`IssueTreeView.blocksHeld`). */
  readonly readsHeld: boolean;
  /** Whether every read the tree's rows come from has answered, with its data or with its
   *  failure (`IssueTreeView.readsSettled`). It is what the page's first focus waits on, since
   *  until then a read still out can draw rows above the row it would land on, and a failed read
   *  answers too, where `readsHeld` would wait for ever. */
  readonly readsSettled: boolean;
  /** The whole tree (`useIssueTree`). */
  readonly root: TreeNode;
}

/** The names' line while it stands (`IssueTreeView.namesFailure`), in the outline's words: the
 *  outline's and a view's, both through `useOutlineReads`, drawn by one rule. One value for
 *  as long as the names' failure says the same, and the one empty list while none stands. */
function useNamesLine(namesFailure: NamesFailure | undefined): readonly FailedRead[] {
  return useMemo(
    (): readonly FailedRead[] =>
      namesFailure === undefined
        ? NO_FAILED_READS
        : [
            {
              ...namesFailure,
              bringsQuestions: false,
              key: "names",
              message: OUTLINE_STATE_LINES.names_unreadable,
              placesRows: false,
            },
          ],
    [namesFailure]
  );
}

/**
 * The issue's tree, the reads the outline waits on, and the line of each that stands failed.
 * The lines are `useIssueTreeReads`' lines of the reads its rows come from, then the names'
 * line, drawn in the outline's words while `IssueTreeView.namesFailure` stands. `readsHeld` is
 * whether the six source reads and every document's blocks hold their answers.
 *
 * With no model callback, the tree is the canonical early selection. Mounted callers pass
 * `buildIssueTree` to add feature facts, gaps and rendering metadata from the same named reads.
 *
 * A source read that stands failed holds nothing (`standsFailed`), so the outline says that it
 * failed. A failed refresh holds the answer its rows are drawn from and says nothing. The
 * names' line stands from a failure without an answer under its set until every names read
 * holds one under its set, including while a new set loads. Its Retry asks only the names reads
 * without an answer under their sets. The conversation answers also tell a turn the outline
 * leaves out (`useAddressFallback`).
 */
export function useOutlineReads(
  issue: IssueDetails,
  model?: (reads: IssueTreeReads) => TreeNode
): OutlineReads {
  const {
    blocksHeld,
    failed: sourceFailed,
    namesFailure,
    namesHeld,
    published,
    reads,
    readsSettled,
    root: selection,
    treeReads,
  } = useIssueTreeReads(issue);
  const root = useMemo(
    () => (model === undefined ? selection : model(treeReads)),
    [model, selection, treeReads]
  );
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
