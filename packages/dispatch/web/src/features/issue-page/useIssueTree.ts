import { useMemo } from "react";

import type { IssueDetails } from "../../api/types";
import type { PublishedReferences } from "../refs/reference-names";
import { buildIssueTree, type IssueTreeReads, type TreeNode } from "./issue-tree";
import { useIssueTreeReads } from "./issue-tree-reads";
import type { FailedRead } from "./tree-read-state";

/** The issue's tree, and how far the reads it is built from have got. */
export interface IssueTreeView {
  /** The lines of the source reads that stand failed: the six reads in query order, then each
   *  document's blocks. The names' line is separate (`namesFailure`). */
  readonly failed: readonly FailedRead[];
  /** The conversation answers and whether all six source reads hold an answer. */
  readonly reads: {
    readonly asks: IssueTreeReads["asks"];
    readonly comments: IssueTreeReads["comments"];
    readonly held: boolean;
    readonly messages: IssueTreeReads["messages"];
  };
  /** Every source read, including each document's blocks, has answered with data or failure.
   *  Neither the reader's login nor the names place rows, so neither holds this back. */
  readonly readsSettled: boolean;
  /** Whether every document the tree reads (`treeDocumentIds`) holds blocks, which `root` is
   *  built from: what a view that draws from the blocks it holds waits on. A refetch that fails
   *  over blocks already read keeps them held - TanStack keeps a query's data through a failed
   *  refetch, and `root` is still built from it - so the view keeps the text it drew, which
   *  waiting on `blocksRead` would blank, since that failure turns it false. That is the one
   *  case where the two differ: both are false before a document's first answer and after a
   *  first read that fails. */
  readonly blocksHeld: boolean;
  /** Whether every blocks read of the tree's documents (`treeDocumentIds`) has answered with
   *  success. A read that fails, a first one or a refetch, turns it false, even where a first
   *  read's blocks are still held. It is what a view reads that must tell "not read yet" from
   *  "holds none": until it is true a typed block - the spec's summary among them - may be
   *  missing from `root` because it has not arrived rather than because its document holds
   *  none. A view that draws from the blocks it holds reads `blocksHeld` instead. */
  readonly blocksRead: boolean;
  /** The names line's state while the names stand failed (`useLineRefusals`), and none while
   *  they do not: what a view reads to draw the page's line that the names failed. The names
   *  reads are the batched one and the one more that names what a typed block's words cite
   *  (`useIssueTree`); the names stand failed from a failure of one that holds no answer under
   *  its set of addresses until every one of them asked for holds an answer under its set. The
   *  names in hand still stand meanwhile - the tree and what the page publishes are built from
   *  the last answer each read gave - so a view keeps every row's words and every chip's name
   *  beside that line. A first read that fails holds none; a read under a new set of addresses
   *  that fails stands failed while the tree keeps the last names. The line stays while a read
   *  that failed runs again; while another read the tree is built from runs again after it
   *  failed, which holds the batched read back - it keeps the set it was last given meanwhile
   *  (`useIssueTree`); while a names read is out under a new set of addresses, whichever read
   *  failed - that other read answered with words that cite an address the tree did not hold,
   *  say, or a comment brought the address the one more read failed on into the batched read's
   *  set; and while one read answers and another does not. It says a failure again only for a
   *  new one (`NamesFailure.failure`). A refresh that fails over an answer a read holds counts
   *  nothing (`standsFailed`). */
  readonly namesFailure: NamesFailure | undefined;
  /** Whether the names the tree is built from are held: the batched names read has answered
   *  (`useIssueTree`). That read is always made: the root's words write the issue's own key
   *  (`outline-core.ts`'s `assembleOutline`), and a key written bare is an address the read names
   *  (`row-references.ts`'s `citedReferences`). It alone gives a plan task's and a callout's
   *  words, as what it answers for the block's own address, which it is given (`outline-core.ts`'s
   *  `addDocumentBlocks`): until it answers such a node has none, and a view that reads the
   *  nodes' words - a words filter's count, or its line that nothing holds the words - waits on
   *  it. The one more read is no part of this: it names only what a block's words cite that the
   *  batched read was not given, which is no node's own address, so it gives no node its words.
   *  The batched read's last answer stands while its read of a new set of addresses is out or
   *  has failed (`namesFailure`), so the names stay held then; where its very first read fails
   *  it holds none, and this is false until it answers. */
  readonly namesHeld: boolean;
  /** What the page publishes of its batched read (`usePublishReferenceNames`), which the view
   *  that draws the tree's rows hands them as well, in the render that draws them
   *  (`PublishedReferenceNames`), so no row reads a reference the page is asking for. */
  readonly published: PublishedReferences;
  readonly root: TreeNode;
}

/** The names line's state while the tree's names stand failed (`IssueTreeView.namesFailure`). */
export interface NamesFailure {
  /** How many failures of the names reads the line has counted while the tree's slot lives,
   *  each once under its set of addresses (`useLineRefusals`): one for each failure of a read that
   *  holds no answer under its set, as TanStack Query's `errorUpdateCount` rises under that set.
   *  A read back on a set the line has counted adds only a failure new to that set, and
   *  one read answering while another does not takes none away, so the count changes only with
   *  a new failure, and the line draws its alert again only then. It is no read's own
   *  `errorUpdateCount`. */
  readonly failure: number;
  /** Asks again each names read that holds no answer under its set of addresses (its own
   *  `refetch`), and no other read. */
  readonly retry: () => void;
  /** Whether one of those reads runs, again or under a new set of addresses (TanStack Query's
   *  `isFetching`). */
  readonly retrying: boolean;
  /** Whether the line speaks: not where it stands again for a failure it already said. */
  readonly speaks: boolean;
}

/** The mounted model over the shared query adapter's retained, named inputs. */
export function useIssueTree(issue: IssueDetails): IssueTreeView {
  const view = useIssueTreeReads(issue);
  const root = useMemo(() => buildIssueTree(view.treeReads), [view.treeReads]);
  return useMemo(
    () => ({
      blocksHeld: view.blocksHeld,
      blocksRead: view.blocksRead,
      failed: view.failed,
      namesFailure: view.namesFailure,
      namesHeld: view.namesHeld,
      published: view.published,
      root,
      reads: view.reads,
      readsSettled: view.readsSettled,
    }),
    [
      root,
      view.blocksHeld,
      view.blocksRead,
      view.failed,
      view.namesFailure,
      view.namesHeld,
      view.published,
      view.reads,
      view.readsSettled,
    ]
  );
}
