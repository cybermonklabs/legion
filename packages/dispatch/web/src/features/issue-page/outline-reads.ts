import { type QueryObserverResult, useQueries } from "@tanstack/react-query";
import { useMemo } from "react";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery, issueCheckResultsQuery } from "../../api/queries";
import { issueDecisionsOutlineQuery } from "../doc/spec-marks";
import type { PublishedReferences } from "../refs/reference-names";
import { EVENT_FRESH, standsFailed } from "../refs/reference-target";
import { useActReads } from "./act-reads";
import type { IssueTreeReads, TreeNode } from "./issue-tree";
import { STATE_LINES } from "./page-words";
import type { PageIssue } from "./slot-props";
import {
  type NamesFailure,
  sends,
  treeDocumentIds,
  useAddressedItems,
  useIssueTree,
} from "./useIssueTree";
import { type ReadsAddress, useViewReads, type ViewReads } from "./view-reads";

/** One line the outline draws over the tree (`FailedReadLine`), with a Retry. A read the rows
 *  come from has one while it stands failed (`standsFailed`), and its Retry asks that read alone
 *  again. The names reads have one line between them, which stands while
 *  `IssueTreeView.namesFailure` is set: while a read under a new set of addresses is out as
 *  well, though no names read stands failed then. Its Retry asks again every names read that
 *  holds no answer under its set, a first read of a new set included. */
export interface FailedRead {
  /** Whether the questions come from the read, as of the reads here they come from the asks':
   *  the issue's own read brings its open asks too (`tree-drafts.ts`'s `addAsks`), so a question
   *  that waits on the reader is drawn while this read stands failed where the issue's read holds
   *  it, and the page's first focus goes to that question (`IssueTree`'s opening). Where none is
   *  drawn as the reads settle, it goes to this line's Retry before any other's, since a question
   *  the issue's read does not hold comes from this read alone. */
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
  /** Asks that read alone again; the names line's asks again every names read that holds no
   *  answer under its set of addresses (`NamesFailure.retry`). */
  readonly retry: () => void;
  /** Whether the read runs again (TanStack Query's `isFetching`); for the names line, whether
   *  one of the names reads that hold no answer under their set runs, again or as a first read
   *  of a new set (`NamesFailure.retrying`). */
  readonly retrying: boolean;
  /** Whether the line says its failure; the names line's comes from `NamesFailure.speaks`. */
  readonly speaks: boolean;
}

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
   *  (`IssueTreeView.conversation`), each undefined until it has answered, and whether each of
   *  the six reads the tree's other nodes come from that the view sends - the coverage, the
   *  decisions, the results, the asks, the comments and the messages - holds its answer, and
   *  what the address names beside them has answered (`held`). */
  readonly reads: {
    readonly asks: IssueTreeReads["asks"];
    readonly comments: IssueTreeReads["comments"];
    readonly held: boolean;
    readonly messages: IssueTreeReads["messages"];
  };
  /** Whether every read the tree's nodes come from holds its answer: `reads.held`, and every
   *  document the tree reads holding its blocks (`IssueTreeView.blocksHeld`). */
  readonly readsHeld: boolean;
  /** Whether every read the tree's rows come from has answered, with its data or with its
   *  failure: the six reads here that the view sends, what the address names beside them, and
   *  every document's blocks. It is what the page's first focus waits on, since until then a
   *  read still out can draw rows above the row it would land on, and a failed read answers too,
   *  where `readsHeld` would wait for ever. A read the view does not send is no part of it. */
  readonly readsSettled: boolean;
  /** The whole tree (`useIssueTree`). */
  readonly root: TreeNode;
  /** The reads of the view the address opens (`view-reads.ts`), under the keys the tree reads
   *  them by: what a view's own body observes beside the tree, so it sends no read the view
   *  does not. */
  readonly view: ViewReads;
}

/** No read stands failed: the same empty list on every render, so the tree's lines and its
 *  opening, which read it, see one value; the tree's own where the page gives it none. */
export const NO_FAILED_READS: readonly FailedRead[] = [];

/** One of the six reads (`sixReads`): its query, the key its line is drawn under (`line`), what
 *  the line says, whether the questions come from the read, and whether the view sends it
 *  (`sent`). */
interface SixRead<Line extends string> {
  readonly bringsQuestions: boolean;
  readonly line: Line;
  readonly message: string;
  readonly query: object;
  readonly sent: boolean;
}

/** The six reads, in the order `sixReads` gives them, each by its line's key; `sixReads` is held
 *  to it place by place. `ReadKey` reads the keys from here, not from `sixReads`' own type: that
 *  type names a file inside TanStack Query's core, which this package does not depend on, so a
 *  declaration that read it could not be written (TS2742). */
type SixReads = readonly [
  SixRead<"coverage">,
  SixRead<"issue-decisions">,
  SixRead<"results">,
  SixRead<"asks">,
  SixRead<"comments">,
  SixRead<"messages">,
];

/** The key the line of a read rows come from is drawn under (`FailedRead.key`). */
export type ReadKey =
  | SixReads[number]["line"]
  | `blocks:${string}`
  | `${typeof CHECK_RESULTS_LINE}${string}`;

/** The key the line of the blocks read of the document `id` is drawn under. */
export const blocksKey = (id: string): ReadKey => `blocks:${id}`;

/** What the key of the line of a check's own results read begins with, which an act of the
 *  reader's sent (`act-reads.tsx`): the check's block id follows it. */
export const CHECK_RESULTS_LINE = "results:";

/** The six reads the tree's nodes other than the issue's children and the documents' blocks come
 *  from, in the order they are given, each under the key and with the freshness `useIssueTree`
 *  reads it by for the view of `reads` (`ViewReads`), so they cost no request of their own; the
 *  key each one's line is drawn under, what it says, whether the questions come from it
 *  (`failedLines`), and whether the view sends it (`sends`). */
function sixReads(key: string, reads: ViewReads) {
  return [
    {
      bringsQuestions: false,
      line: "coverage",
      message: STATE_LINES.coverage_unreadable,
      query: { ...reads.coverage, ...EVENT_FRESH },
      sent: sends(reads.coverage),
    },
    {
      bringsQuestions: false,
      line: "issue-decisions",
      message: STATE_LINES.issue_decisions_unreadable,
      query: { ...issueDecisionsOutlineQuery(key, true), ...EVENT_FRESH },
      sent: true,
    },
    {
      bringsQuestions: false,
      line: "results",
      message: STATE_LINES.results_unreadable,
      query: { ...reads.results, ...EVENT_FRESH },
      sent: sends(reads.results),
    },
    {
      bringsQuestions: true,
      line: "asks",
      message: STATE_LINES.asks_unreadable,
      query: { ...reads.asks, ...EVENT_FRESH },
      sent: sends(reads.asks),
    },
    {
      bringsQuestions: false,
      line: "comments",
      message: STATE_LINES.comments_unreadable,
      query: { ...reads.comments, ...EVENT_FRESH },
      sent: sends(reads.comments),
    },
    {
      bringsQuestions: false,
      line: "messages",
      message: STATE_LINES.messages_unreadable,
      query: { ...reads.messages, ...EVENT_FRESH },
      sent: sends(reads.messages),
    },
  ] as const satisfies SixReads;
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
 *  says too whether the questions come from it, and is asked only for a read that stands failed;
 *  it gives none for a read the view does not send, which draws no line whatever the cache holds
 *  under its key. Its Retry is the read's own `refetch`, which asks that read alone again and is
 *  one function for as long as the read is observed, so a line that says the same is the same
 *  value. */
function failedLines(
  answers: readonly QueryObserverResult<unknown>[],
  lineOf: (index: number) => Pick<FailedRead, "bringsQuestions" | "key" | "message"> | undefined
): FailedRead[] {
  return answers.flatMap((answer, index) => {
    if (!standsFailed(answer)) return [];
    const line = lineOf(index);
    if (line === undefined) return [];
    return [
      {
        ...line,
        failure: answer.errorUpdateCount,
        placesRows: true,
        retry: answer.refetch,
        retrying: answer.isFetching,
        speaks: true,
      },
    ];
  });
}

/** What the outline says where the blocks of the document `id` could not be read: the document
 *  named by the part the tree reads it for (`treeDocumentIds`) - the spec, the plan or
 *  Verification - the first of them where one document plays two. No decisions document plays a
 *  part: a decision is a `decision` block of a document of the issue. */
function blocksUnreadable(issue: PageIssue, id: string): string {
  if (primarySpec(issue)?.id === id) return STATE_LINES.spec_unreadable;
  if (roleDocument(issue, "plan")?.id === id) return STATE_LINES.plan_unreadable;
  return STATE_LINES.verification_unreadable;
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
 * The states of the reads the tree of `view` is built from that the outline waits on, read off
 * those reads alone and never off the tree: each document's blocks (`treeDocumentIds`) and the six
 * reads (`sixReads`), each under the key and with the freshness `useIssueTree` reads it by, so
 * they cost no request of their own. For each, the line of each read that stands failed
 * (`failedLines`) and whether each has answered, with its data or its failure (`settled`); for
 * the six, whether each the view sends holds its answer (`held`).
 */
function useReadStates(issue: PageIssue, view: ViewReads) {
  const documentIds = treeDocumentIds(issue);
  const documents = useQueries({
    combine: (answers): { failed: readonly FailedRead[]; settled: boolean } => ({
      failed: failedLines(answers, (index) => {
        const id = documentIds[index] ?? "";
        return {
          bringsQuestions: false,
          key: blocksKey(id),
          message: blocksUnreadable(issue, id),
        };
      }),
      settled: answers.every((answer) => !answer.isPending),
    }),
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), ...EVENT_FRESH })),
  });
  const six = sixReads(issue.key, view);
  const own = useQueries({
    combine: (answers): { failed: readonly FailedRead[]; held: boolean; settled: boolean } => ({
      failed: failedLines(answers, (index) =>
        six[index].sent
          ? {
              bringsQuestions: six[index].bringsQuestions,
              key: six[index].line,
              message: six[index].message,
            }
          : undefined
      ),
      held: answers.every((answer, index) => !six[index].sent || answer.data !== undefined),
      settled: answers.every((answer, index) => !six[index].sent || !answer.isPending),
    }),
    queries: queriesOf(six),
  });
  return { documents, own };
}

/**
 * Whether every read the tree of `address`'s view is built from has answered, with its data or
 * with its failure (`OutlineReads.readsSettled`): read off the states of those reads and of what
 * the address names beside them (`useAddressedItems`), and never off the tree, which this builds
 * none of. The view row reads it of the view a press turned on, in the press's own render, so
 * the pressed control draws its busy mark there while that view's tree is built only in a later
 * render (`slots/view-row.tsx`).
 */
export function useReadsSettled(issue: PageIssue, address: ReadsAddress): boolean {
  const view = useViewReads(issue, address);
  const { documents, own } = useReadStates(issue, view);
  const items = useAddressedItems(issue.key, view.items);
  return own.settled && !items.pending && documents.settled;
}

/**
 * The issue's tree as the view `address` opens reads it, the reads the outline waits on, and the
 * line of each that stands failed, the names' as the tree says it (`failed`): for whatever draws
 * or lands on the outline, and for the view row, which counts each view's nodes once every read
 * holds its answer (`readsHeld`), and under a words filter once the names are held too
 * (`namesHeld`), and draws no line. One place for those reads and how they are kept fresh, so
 * every caller reads each of them under the one key its view reads it by (`view-reads.ts`) and
 * with the one freshness, and two callers on one page cost no request more than one. A caller
 * that draws no line costs no render for them while no read stands failed: `useQueries` shares
 * what each `combine` gives structurally, and the list is the one empty list
 * (`NO_FAILED_READS`) while none does.
 *
 * Whether every read the tree's nodes come from holds its answer (`readsHeld`): the issue's
 * children come with the issue, the documents' blocks are `blocksHeld`, and every other node
 * comes from one of the six reads here that the view sends, read under the keys `useIssueTree`
 * reads them by, so they cost no request of their own, or from what the address names beside
 * them, held once its read has answered (`IssueTreeView.itemsSettled`). A read the view does not
 * send is waited on by nothing and draws no line, so no count waits for ever on a read its view
 * never makes. A read that stands failed holds nothing either (`standsFailed`): the page cannot
 * say what it would have held, so the outline says that the read failed (`failed`). One whose
 * refresh failed holds the answer it had, which its rows are drawn from, and says nothing. The
 * names' line stands while `IssueTreeView.namesFailure` is set: from a failure of a names read
 * that holds no answer under its set of addresses until every one of them holds one, so it
 * stays while a read under a new set is out, though no names read stands failed then - the tree
 * draws the names an older set's read gave meanwhile. Its Retry asks again every names read that
 * holds no answer under its set, a first read of a new set included, and no other read, and the
 * line is busy while one of those runs (`retrying`). Whether the names are held is the tree's
 * own answer (`IssueTreeView.namesHeld`). The conversation's reads are kept too, which tell a
 * turn the outline leaves out (`useAddressFallback`).
 */
export function useOutlineReads(issue: PageIssue, address: ReadsAddress): OutlineReads {
  const view = useViewReads(issue, address);
  const { blocksHeld, conversation, itemsSettled, namesFailure, namesHeld, published, root } =
    useIssueTree(issue, view);
  const key = issue.key;
  const { documents, own } = useReadStates(issue, view);
  // The line of each check's own results read an act of the reader's sent (`act-reads.tsx`) that
  // stands failed, last: under the key and with the freshness `useIssueTree` reads it by, so it
  // costs no request of its own. It places no row the page opens on (`placesRows`): the read
  // answers an act, and the outline gives that line's Retry the focus itself (`IssueTree.tsx`).
  const actChecks = useActReads().checks;
  const acted = useQueries({
    combine: (answers): readonly FailedRead[] =>
      failedLines(answers, (index) => ({
        bringsQuestions: false,
        key: `${CHECK_RESULTS_LINE}${actChecks[index] ?? ""}`,
        message: STATE_LINES.results_unreadable,
      })).map((line) => ({ ...line, placesRows: false })),
    queries: actChecks.map((check) => ({
      ...issueCheckResultsQuery(key, { check }),
      ...EVENT_FRESH,
      enabled: false,
    })),
  });
  const names = useNamesLine(namesFailure);
  const failed = useMemo(
    () =>
      own.failed.length + documents.failed.length + names.length + acted.length === 0
        ? NO_FAILED_READS
        : [...own.failed, ...documents.failed, ...names, ...acted],
    [acted, documents.failed, names, own.failed]
  );
  const held = own.held && itemsSettled;
  const reads = useMemo(() => ({ ...conversation, held }), [conversation, held]);
  return {
    failed,
    names,
    namesHeld,
    published,
    reads,
    readsHeld: held && blocksHeld,
    readsSettled: own.settled && itemsSettled && documents.settled,
    root,
    view,
  };
}
