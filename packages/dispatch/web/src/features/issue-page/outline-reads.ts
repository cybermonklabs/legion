import { useQueries } from "@tanstack/react-query";
import { useMemo } from "react";

import { issueCheckResultsQuery } from "../../api/queries";
import type { PublishedReferences } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import { useActReads } from "./act-reads";
import type { TreeNode } from "./issue-tree";
import { STATE_LINES } from "./page-words";
import type { PageIssue } from "./slot-props";
import {
  CHECK_RESULTS_LINE,
  type FailedRead,
  failedLines,
  NO_FAILED_READS,
} from "./tree-read-state";
import {
  type IssueTreeView,
  type NamesFailure,
  useIssueTree,
  useTreeReadsSettled,
} from "./useIssueTree";
import { type ReadsAddress, useViewReads, type ViewReads } from "./view-reads";

/** What the outline's reads give (`useOutlineReads`). Each field is one value for as long as the
 *  reads say the same; the object holding them is new on every render. */
export interface OutlineReads {
  /** The line of each read the tree's rows come from that stands failed (`standsFailed`), and
   *  the names' line while it stands (`IssueTreeView.namesFailure`), in the order the reads are
   *  given: the six reads (`reads`), each document's blocks (`treeDocumentIds`), the names, as
   *  the tree reads them after those (`useIssueTree`), and last each check's own results read
   *  an act of the reader's sent (`CHECK_RESULTS_LINE`). Empty while no line stands. */
  readonly failed: readonly FailedRead[];
  /** The names' line alone while it stands (`IssueTreeView.namesFailure`), the last of `failed`
   *  but the acts' lines: one line in the outline's words with its Retry, which a view the stage
   *  draws in the outline's place draws over its own lines, and the one empty list
   *  (`NO_FAILED_READS`) while none stands. */
  readonly names: readonly FailedRead[];
  /** Whether the names the tree is built from are held (`IssueTreeView.namesHeld`): a plan
   *  task's or a callout's words come from them alone, so what a words filter matches waits on
   *  them, as well as on the reads the nodes come from (`readsHeld`). */
  readonly namesHeld: boolean;
  /** What the page publishes of its batched names read (`IssueTreeView.published`), which the
   *  outline hands its rows in the render that draws them (`IssueTree`'s `published`). */
  readonly published: PublishedReferences;
  /** The reads of the issue's conversation the tree's turns come from, as the tree took them in
   *  (`IssueTreeView.reads`), each undefined until it has answered, and whether each of the six
   *  reads the tree's other nodes come from that the view sends - the coverage, the decisions,
   *  the results, the asks, the comments and the messages - holds its answer, and what the
   *  address names beside them has answered (`held`). */
  readonly reads: IssueTreeView["reads"];
  /** Whether every read the tree's nodes come from holds its answer: `reads.held`, and every
   *  document the tree reads holding its blocks (`IssueTreeView.blocksHeld`). */
  readonly readsHeld: boolean;
  /** Whether every read the tree's rows come from has answered, with its data or with its
   *  failure (`IssueTreeView.readsSettled`): the six reads that the view sends, what the address
   *  names beside them, and every document's blocks. It is what the page's first focus waits on,
   *  since until then a read still out can draw rows above the row it would land on, and a
   *  failed read answers too, where `readsHeld` would wait for ever. A read the view does not
   *  send is no part of it. */
  readonly readsSettled: boolean;
  /** The whole tree (`useIssueTree`). */
  readonly root: TreeNode;
  /** The reads of the view the address opens (`view-reads.ts`), under the keys the tree reads
   *  them by: what a view's own body observes beside the tree, so it sends no read the view
   *  does not. */
  readonly view: ViewReads;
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
              message: STATE_LINES.names_unreadable,
              placesRows: false,
            },
          ],
    [namesFailure]
  );
}

/**
 * Whether every read the tree of `address`'s view is built from has answered, with its data or
 * with its failure (`OutlineReads.readsSettled`): read off the states of those reads and of what
 * the address names beside them (`useTreeReadsSettled`), and never off the tree, which this builds
 * none of. The view row reads it of the view a press turned on, in the press's own render, so
 * the pressed control draws its busy mark there while that view's tree is built only in a later
 * render (`slots/view-row.tsx`).
 */
export function useReadsSettled(issue: PageIssue, address: ReadsAddress): boolean {
  const view = useViewReads(issue, address);
  return useTreeReadsSettled(issue, view);
}

/**
 * The issue's tree as the view `address` opens reads it, the reads the outline waits on, and the
 * line of each that stands failed. The lines are `useIssueTree`'s lines of the reads its rows
 * come from that the view sends, then the names' line, drawn in the outline's words while
 * `IssueTreeView.namesFailure` stands, then the line of each check's own results read an act of
 * the reader's sent. Every caller reads each read under the one key its view reads it by
 * (`view-reads.ts`) and with the one freshness, so two callers on one page cost no request more
 * than one. `readsHeld` is whether the six source reads the view sends, what the address names
 * beside them, and every document's blocks hold their answers; a read the view does not send is
 * waited on by nothing and draws no line, so no count waits for ever on a read its view never
 * makes.
 *
 * A source read that stands failed holds nothing (`standsFailed`), so the outline says that it
 * failed. A failed refresh holds the answer its rows are drawn from and says nothing. The
 * names' line stands from a failure without an answer under its set until every names read
 * holds one under its set, including while a new set loads. Its Retry asks only the names reads
 * without an answer under their sets. The conversation answers also tell a turn the outline
 * leaves out (`useAddressFallback`).
 */
export function useOutlineReads(issue: PageIssue, address: ReadsAddress): OutlineReads {
  const view = useViewReads(issue, address);
  const {
    blocksHeld,
    failed: sourceFailed,
    namesFailure,
    namesHeld,
    published,
    reads,
    readsSettled,
    root,
  } = useIssueTree(issue, view);
  const key = issue.key;
  // The line of each check's own results read an act of the reader's sent (`act-reads.tsx`) that
  // stands failed, last: under the key and with the freshness `useIssueTree` reads it by, so it
  // costs no request of its own. It places no row the page opens on (`placesRows`): the read
  // answers an act, and the outline gives that line's Retry the focus itself (`IssueTree.tsx`).
  const actChecks = useActReads().checks;
  const acted = useQueries({
    combine: (answers): readonly FailedRead[] => {
      const lines = answers.map((answer, index) => {
        const line = {
          bringsQuestions: false,
          key: `${CHECK_RESULTS_LINE}${actChecks[index] ?? ""}`,
          message: STATE_LINES.results_unreadable,
        };
        return [answer, line] as const;
      });
      return failedLines(lines).map((line) => ({ ...line, placesRows: false }));
    },
    queries: actChecks.map((check) => ({
      ...issueCheckResultsQuery(key, { check }),
      ...EVENT_FRESH,
      enabled: false,
    })),
  });
  const names = useNamesLine(namesFailure);
  const failed = useMemo(
    () =>
      names.length + acted.length === 0 ? sourceFailed : [...sourceFailed, ...names, ...acted],
    [acted, names, sourceFailed]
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
    view,
  };
}
