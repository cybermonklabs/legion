import { type QueryObserverResult, useQueries, useQuery } from "@tanstack/react-query";
import { useMemo, useRef } from "react";

import {
  issueAskThreadsQuery,
  issueCoverageQuery,
  issueResultsQuery,
  TREE_FILTERS,
  whoAmIQuery,
} from "../../api/queries";
import type { IssueAskThreadRow, IssueDetails, MessageRead } from "../../api/types";
import { issueDecisionsQuery } from "../doc/spec-marks";
import type { PublishedReferences } from "../refs/reference-names";
import { EVENT_FRESH, standsFailed } from "../refs/reference-target";
import type { TreeNode } from "./issue-tree";
import { useOwnedIssueTree } from "./issue-tree-owner";
import { type Preset, STATE_LINES } from "./page-words";
import { useTreeRead, viewQuery } from "./tree-read/tree-read";
import { type IssueTreeView, issueMessagesQuery, type NamesFailure } from "./useIssueTree";

/** One line the outline draws over the tree (`FailedReadLine`), with a Retry. A read the rows
 *  come from has one while it stands failed (`standsFailed`), and its Retry asks that read alone
 *  again. The names read has one line, which stands while `IssueTreeView.namesFailure` is set:
 *  while its read under a new set of addresses is out as well, though it does not stand failed
 *  then. Its Retry asks the names read again while it holds no answer under its set, a first read
 *  of a new set included. */
export interface FailedRead {
  /** Whether the questions come from the read, as of the reads here they come from the asks':
   *  the issue's own read brings its open asks too (`tree-read/tree-nodes.ts`'s `asksOf`), so a
   *  question that waits on the reader is drawn while this read stands failed where the issue's
   *  read holds it, and the page's first focus goes to that question (`IssueTree`'s opening).
   *  Where none is drawn as the reads settle, it goes to this line's Retry before any other's,
   *  since a question the issue's read does not hold comes from this read alone. */
  readonly bringsQuestions: boolean;
  /** Which failure of the read the line says, which keys the line's alert, so a second failure
   *  is said again: a read's own `errorUpdateCount` (TanStack Query's), and for the names the
   *  count `NamesFailure.failure` gives, which is no read's own. */
  readonly failure: number;
  /** Tells the read from every other read of the outline: its line's React key. */
  readonly key: string;
  /** What the outline says of the read, in the page's words (`STATE_LINES`). */
  readonly message: string;
  /** Whether rows come from the read, as they come from every read here but the names': where
   *  no question that waits on the reader is drawn as the reads settle, the page's first focus
   *  goes to the first such line, the questions' before it (`bringsQuestions`), where one
   *  stands failed (`IssueTree`'s opening), and the names place no row. */
  readonly placesRows: boolean;
  /** Asks that read alone again; the names line's asks the names read again while it holds no
   *  answer under its set of addresses (`NamesFailure.retry`). */
  readonly retry: () => void;
  /** Whether the read runs again (TanStack Query's `isFetching`); for the names line, whether
   *  the names read runs while it holds no answer under its set, again or as a first read of a
   *  new set (`NamesFailure.retrying`). */
  readonly retrying: boolean;
  /** Whether the line says its failure; the names line's comes from `NamesFailure.speaks`. */
  readonly speaks: boolean;
}

/** What the outline's reads give (`useOutlineReads`). Each field is one value for as long as the
 *  reads say the same; the object holding them is new on every render. */
export interface OutlineReads {
  /** Each role document's blocks, from the read that holds them (`IssueTreeView.blocksOf`):
   *  under that role's own filter its view read, and else the outline read; so a view that
   *  draws from them reads them here, through the observers the outline's reads hold. */
  readonly blocksOf: IssueTreeView["blocksOf"];
  /** Whether the coverage read has neither answered nor been refused yet: until it has, each
   *  statement's row holds the line its counts will be drawn in (`TreeRows.tsx`), so the counts
   *  arriving move nothing (the plan's "The places held", row 6). A read refused before it
   *  answered holds no place again while it runs again (a Retry, an event's refresh): its row
   *  draws no counts until a read of it answers. */
  readonly coverageOut: boolean;
  /** The tree the Decisions view draws (`IssueTreeView.decisionsRoot`), which
   *  the view row's Decisions control counts, so its count is that view's list on every route. */
  readonly decisionsRoot: TreeNode;
  /** The line of each read the tree's rows come from that stands failed (`standsFailed`), and
   *  the names' line while it stands (`IssueTreeView.namesFailure`), in the order the reads are
   *  given: the five reads beside the tree read (`reads`), and the names last, as the tree reads
   *  them last (`useIssueTree`). A tree read refused before it first answered draws a line of
   *  its own (`tree-read/view-read.tsx`'s `TreeReadFailed`). Empty while no line stands. */
  readonly failed: readonly FailedRead[];
  /** The first screen's prefix of the outline's tree while the rest of it is still being built
   *  (`IssueTreeView.firstScreen`, `outline-first-screen.ts`), which the outline's body draws
   *  while the tree is pending (`slots/body.tsx`); every other reader reads `root`. */
  readonly firstScreen?: TreeNode;
  /** Whether the page's first focus can land on the first screen's prefix (`firstScreen`, which
   *  `IssueTree`'s `firstScreenSettled` reads while the rows are that prefix): its rows placed
   *  (`placesSettled`), the decisions, the asks and the messages holding their answers, and no read
   *  beside the tree read standing failed, since the focus then opens on a failed line's Retry,
   *  which the whole tree's commit draws. The coverage and the results are not waited on: they
   *  only fill places the rows hold for them from their first drawing, so neither moves the row
   *  the focus lands on, nor says which row that is. */
  readonly firstScreenSettled: boolean;
  /** The names' line alone while it stands (`IssueTreeView.namesFailure`), the last of `failed`:
   *  one line in the outline's words with its Retry, which a view the stage draws in the
   *  outline's place draws over its own lines, and the one empty list (`NO_FAILED_READS`) while
   *  none stands. */
  readonly names: readonly FailedRead[];
  /** Whether the names the tree is built from are held (`IssueTreeView.namesHeld`), which the
   *  line that nothing holds a words filter's words waits on (`slots/body.tsx`), as it waits on
   *  the reads the tree is built from (`readsHeld`). */
  readonly namesHeld: boolean;
  /** The opening filter's answer still needs to be built before the filter can draw. */
  readonly openingViewPending: boolean;
  /** Whether every read that can place a row of the tree, or say which row the page's first
   *  focus goes to, has answered, with its data or with its failure: the tree read
   *  (`TreeRead.pending`), which answers the comments too, the decisions and the asks, each of
   *  which can draw a node or move one - a decision no node holds, an ask's answer, a Change under
   *  its decision - and the reader's login, which says which open question waits on the reader
   *  (`IssueTreeReads.viewer`) and so where the page opens. The outline first draws its rows once
   *  it holds (`slots/body.tsx`), so that first drawing holds every row where it stays. The other
   *  three of the five only mark rows those reads placed, so the rows do not wait on them: the
   *  coverage a statement's counts, in a place the row holds for them from its first drawing
   *  (`coverageOut`); the results a check's state, which a check of the Verification document
   *  draws as `no-result` until they answer; and the messages what an author did to a message,
   *  since the tree read answers every message as a node (`useIssueTree`). A failed read
   *  answers too, where `readsHeld` would wait for ever. It holds for a first screen's prefix
   *  (`firstScreen`) while the rest of the tree is still built: the prefix is built from the same
   *  reads, and its rows stand where the whole tree's first rows stand. */
  readonly placesSettled: boolean;
  /** What the page publishes of its batched names read (`IssueTreeView.published`), which the
   *  outline hands its rows in the render that draws them (`IssueTree`'s `published`). */
  readonly published: PublishedReferences;
  /** The reads of the issue's conversation beside the tree read, each undefined until it has
   *  answered: the asks with their threads and the messages, which tell a turn the outline leaves
   *  out (`useAddressFallback`); and whether each of the five reads the tree is built from beside
   *  the tree read - the coverage, the decisions, the results, the asks and the messages - holds
   *  its answer (`held`). The comments are the tree read's own. */
  readonly reads: {
    readonly asks: readonly IssueAskThreadRow[] | undefined;
    readonly held: boolean;
    readonly messages: readonly MessageRead[] | undefined;
  };
  /** Whether every read the tree is built from holds its answer: `reads.held`, and the tree read
   *  holding its answer (`IssueTreeView.blocksHeld`). */
  readonly readsHeld: boolean;
  /** Whether every read the tree's rows come from has answered, with its data or with its
   *  failure: the five reads here and the tree read (`TreeRead.pending`). It is what the page's
   *  first focus waits on where no first screen's prefix stands (`IssueTree`'s
   *  `firstScreenSettled`), since until then a read still out can draw rows above the row it would
   *  land on, and a failed read answers too, where `readsHeld` would wait for ever. */
  readonly readsSettled: boolean;
  /** The lines a view tells the stage by (`slots/refused-reads.ts`'s `useTellsAddressDrawn`), by
   *  the key each is drawn under and whether rows come from its read: `failed`, and while the tree
   *  read stands refused (`TreeRead.failed`) the tree read's own line, under the key a view
   *  tells its blocks' line by (`blocksKey`). The outline draws that line itself
   *  (`TreeReadFailed`) and never among `failed`, so it is here alone. */
  readonly refused: readonly RefusedLine[];
  /** The whole tree (`useIssueTree`); the Decisions view's (`decisionsRoot`) where the caller
   *  draws that one (`draftsUnreadDecisions`). */
  readonly root: TreeNode;
  /** Whether the outline read holds its answer and the tree is built from it
   *  (`IssueTreeView.blocksHeld`): false before its first answer, and while a read nothing has
   *  sent yet stays unsent (Conversation's on Spec until a reader sends it). */
  readonly treeHeld: boolean;
  /** The outline is still being read or built. Its current root cannot yet decide absence. */
  readonly treePending: boolean;
  /** Whether this reader is a standalone slot that builds its tree in the commit that receives a
   *  read (`IssueTreeView.warm`). */
  readonly warm: boolean;
}

/** A line as a view tells the stage by it (`OutlineReads.refused`): its key, and whether rows come
 *  from its read. */
export type RefusedLine = Pick<FailedRead, "key" | "placesRows">;

/** No read stands failed: the same empty list on every render, so the tree's lines and its
 *  opening, which read it, see one value; the tree's own where the page gives it none. */
export const NO_FAILED_READS: readonly FailedRead[] = [];

/** The key of the tree read's line, the outline read's, whose refusal draws one line
 *  (`tree-read/view-read.tsx`'s `TreeReadFailed`), and the key a view tells its blocks' line by. */
const TREE_READ_LINE = "tree";

/** The key the line of a read rows come from is drawn under (`FailedRead.key`). */
export type ReadKey = ReturnType<typeof besideReads>[number]["line"] | typeof TREE_READ_LINE;

/** The key a view tells the line of the document `id`'s blocks by (`useTellsAddressDrawn`): the
 *  tree read's line for every document, whichever read holds its blocks (`TreeRead.blocksOf`). */
export const blocksKey = (_id: string): ReadKey => TREE_READ_LINE;

/** The five reads the tree is built from beside the tree read, in the order they are given, each
 *  under the key and with the freshness `useIssueTree` reads it by, so they cost no request of
 *  their own; and the key each one's line is drawn under, what it says, and whether the questions
 *  come from it (`failedLines`). The comments are the tree read's own, so they have no read and
 *  no line here. */
function besideReads(key: string) {
  return [
    {
      bringsQuestions: false,
      line: "coverage",
      message: STATE_LINES.coverage_unreadable,
      query: { ...issueCoverageQuery(key), ...EVENT_FRESH },
    },
    {
      bringsQuestions: false,
      line: "issue-decisions",
      message: STATE_LINES.issue_decisions_unreadable,
      query: { ...issueDecisionsQuery(key, true), ...EVENT_FRESH },
    },
    {
      bringsQuestions: false,
      line: "results",
      message: STATE_LINES.results_unreadable,
      query: { ...issueResultsQuery(key), ...EVENT_FRESH },
    },
    {
      bringsQuestions: true,
      line: "asks",
      message: STATE_LINES.asks_unreadable,
      query: { ...issueAskThreadsQuery(key), ...EVENT_FRESH },
    },
    {
      bringsQuestions: false,
      line: "messages",
      message: STATE_LINES.messages_unreadable,
      query: {
        ...issueMessagesQuery(key),
        ...EVENT_FRESH,
      },
    },
  ] as const;
}

/** Each of `reads`' queries, in their order: a tuple, since `useQueries` types each answer by
 *  its query's place. */
function queriesOf<T extends readonly { readonly query: object }[]>(
  reads: T
): { [K in keyof T]: T[K] extends { readonly query: infer Q } ? Q : never } {
  return reads.map((read) => read.query) as {
    [K in keyof T]: T[K] extends { readonly query: infer Q } ? Q : never;
  };
}

/** The line of each of `answers`' reads that stands failed (`standsFailed`), in their order, and
 *  none for a read that does not: while its read runs again the line stays, busy (`retrying`).
 *  The read at `index` draws its line under the key and in the words `lineOf(index)` gives, which
 *  says too whether the questions come from it, and is asked only for a read that stands failed.
 *  Its Retry is the read's own `refetch`, which asks that read alone again and is one function
 *  for as long as the read is observed, so a line that says the same is the same value. */
function failedLines(
  answers: readonly QueryObserverResult<unknown>[],
  lineOf: (index: number) => Pick<FailedRead, "bringsQuestions" | "key" | "message">
): FailedRead[] {
  return answers.flatMap((answer, index) => {
    if (!standsFailed(answer)) return [];
    return [
      {
        ...lineOf(index),
        failure: answer.errorUpdateCount,
        placesRows: true,
        retry: answer.refetch,
        retrying: answer.isFetching,
        speaks: true,
      },
    ];
  });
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
 * The issue's tree, the reads the outline waits on, and the line of each that stands failed, the
 * names' as the tree says it (`failed`): for whatever draws or lands on the outline, and for the
 * view row, which counts each view's nodes - the Decisions view's from that view's own tree
 * (`decisionsRoot`) - once every read holds its answer (`readsHeld`), and
 * under a words filter once the names are held too (`namesHeld`), and draws no line. One place
 * for those reads and how they are kept fresh, so every caller reads each of them under the one
 * key and with the one freshness, and two callers on one page cost no request more than one. A
 * caller that draws no line costs no render for them while no read stands failed: `useQueries`
 * shares what each `combine` gives structurally, and the list is the one empty list
 * (`NO_FAILED_READS`) while none does.
 *
 * Whether every read the tree is built from holds its answer (`readsHeld`): the tree read, which
 * answers every node and every comment (`blocksHeld`), and the five reads here, read under the
 * keys `useIssueTree` reads them by, so they cost no request of their own; no document's blocks
 * are read. A read that
 * stands failed holds nothing either (`standsFailed`): the page cannot say what it would have
 * held, so the outline says that the read failed (`failed`). One whose refresh failed holds the
 * answer it had, which its rows are drawn from, and says nothing. The names' line stands while
 * `IssueTreeView.namesFailure` is set: from a failure of the one names read while it holds no
 * answer under its set of addresses until it holds one, so it stays while its read under a new
 * set is out - the tree draws the names an older set's answer gave meanwhile. Its Retry asks that
 * read again, and no other read, and the line is busy while it runs (`retrying`). Whether the
 * names are held is the tree's own answer
 * (`IssueTreeView.namesHeld`). The conversation's reads are kept too, which tell a turn the
 * outline leaves out (`useAddressFallback`). `draftsUnreadDecisions` hands `root` as the
 * Decisions view's tree, which drafts each decision on a page not read yet at once.
 */
export function useOutlineReads(issue: IssueDetails, draftsUnreadDecisions = false): OutlineReads {
  // The tree is the page's one, its owner's where one stands above (`useOwnedIssueTree`). The
  // tree read's `pending` and `failed` are `useIssueTree`'s, under its key, so they cost no
  // request of their own: until it settles a node still out can draw rows above the row the page
  // would land on.
  const {
    blocksHeld,
    blocksOf,
    building,
    decisionsRoot,
    failed: treeFailed,
    firstScreen,
    namesFailure,
    namesHeld,
    openingViewPending,
    pending,
    published,
    root,
    warm,
  } = useOwnedIssueTree(issue);
  const key = issue.key;
  const beside = besideReads(key);
  const own = useQueries({
    combine: (
      answers
    ): {
      coverageOut: boolean;
      failed: readonly FailedRead[];
      opens: boolean;
      placed: boolean;
      reads: OutlineReads["reads"];
      settled: boolean;
    } => {
      const [coverage, decisions, , asks, messages] = answers;
      const lines = failedLines(answers, (index) => ({
        bringsQuestions: beside[index].bringsQuestions,
        key: beside[index].line,
        message: beside[index].message,
      }));
      return {
        coverageOut: coverage.isPending && coverage.errorUpdateCount === 0,
        failed: lines,
        opens:
          lines.length === 0 &&
          [decisions, asks, messages].every((answer) => answer.data !== undefined),
        placed: [decisions, asks].every((answer) => !answer.isPending),
        reads: {
          asks: asks.data,
          held: answers.every((answer) => answer.data !== undefined),
          messages: messages.data,
        },
        settled: answers.every((answer) => !answer.isPending),
      };
    },
    queries: queriesOf(beside),
  });
  // The reader's login, under the key and with the freshness the tree reads it by
  // (`useIssueTree`), so it costs no request of its own: it says which open question waits on the
  // reader, so the first drawing of the rows waits on it (`placesSettled`).
  const viewerOut = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).isPending;
  const names = useNamesLine(namesFailure);
  // Keep a failed line or empty coverage slot until the model built from its answer draws.
  const rowReads = useRef(own);
  if (!building) rowReads.current = own;
  const rowFailures = rowReads.current.failed;
  const failed = useMemo(
    () => (rowFailures.length + names.length === 0 ? NO_FAILED_READS : [...rowFailures, ...names]),
    [names, rowFailures]
  );
  // The tree read's line while the read stands refused, which `TreeReadFailed` draws over the
  // outline: rows come from it (`OutlineReads.refused`).
  const refused = useMemo(
    (): readonly RefusedLine[] =>
      treeFailed ? [...failed, { key: TREE_READ_LINE, placesRows: true }] : failed,
    [failed, treeFailed]
  );
  const placesSettled = own.placed && (!pending || firstScreen !== undefined) && !viewerOut;
  return {
    blocksOf,
    coverageOut: rowReads.current.coverageOut,
    decisionsRoot,
    failed,
    ...(firstScreen === undefined ? {} : { firstScreen }),
    firstScreenSettled: own.opens && placesSettled,
    names,
    namesHeld,
    openingViewPending,
    placesSettled,
    published,
    reads: own.reads,
    readsHeld: own.reads.held && blocksHeld && !openingViewPending,
    readsSettled: own.settled && !pending && !openingViewPending,
    refused,
    root: draftsUnreadDecisions ? decisionsRoot : root,
    treeHeld: blocksHeld,
    treePending: pending,
    warm,
  };
}

/**
 * Whether every read the view `preset` draws from has answered, with its data or with its
 * failure: the reads the tree's rows come from (`OutlineReads.readsSettled`), and under a filter
 * that filter's view read, which `ViewReadProvider` sends. It is what the page's stage waits on
 * for its view's first drawing where the view draws no row (`slots/stage.tsx`): the view has
 * then drawn what it draws in their place. Each read is observed under the key and with the
 * freshness the tree reads it by, and the view read is watched and never sent, so this costs no
 * request and builds no tree.
 */
export function useReadsSettled(issue: IssueDetails, preset: Preset): boolean {
  const { pending } = useTreeRead(issue);
  const filter = TREE_FILTERS.find((one) => one === preset);
  const view = useQuery({ ...viewQuery(issue.key, filter ?? TREE_FILTERS[0]), enabled: false });
  const settled = useQueries({
    combine: (answers) => answers.every((answer) => !answer.isPending),
    queries: queriesOf(besideReads(issue.key)),
  });
  return settled && !pending && (filter === undefined || !view.isPending);
}
