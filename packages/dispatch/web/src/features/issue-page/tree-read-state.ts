import type { QueryObserverResult } from "@tanstack/react-query";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import { standsFailed } from "../refs/reference-target";
import { STATE_LINES } from "./page-words";
import type { PageIssue } from "./slot-props";

/** One line drawn over the tree with a Retry. A source read has one while it stands failed
 *  (`standsFailed`); the names share one while `IssueTreeView.namesFailure` stands. */
export interface FailedRead {
  /** Whether the read brings questions: the asks read does, so its Retry takes precedence
   *  when the page opens with no question waiting on the reader drawn. */
  readonly bringsQuestions: boolean;
  /** The source read's `errorUpdateCount`, or `NamesFailure.failure` for the names: the alert's
   *  key, so only a new failure says the failure again. */
  readonly failure: number;
  /** The line's React key, distinct from every other read's. */
  readonly key: string;
  /** The line's words (`STATE_LINES`). */
  readonly message: string;
  /** Whether the read places rows: every source read does, but the names and a check's own
   *  results read an act of the reader's sent (`CHECK_RESULTS_LINE`) do not. */
  readonly placesRows: boolean;
  /** Asks this source read alone again; the names line asks every names read without an answer
   *  under its current set, including a first read of a new set. */
  readonly retry: () => void;
  /** Whether that source read, or one of those names reads, runs (`isFetching`). */
  readonly retrying: boolean;
  /** Whether the line says its failure; the names use `NamesFailure.speaks`. */
  readonly speaks: boolean;
}

/** No read stands failed: the same empty list for the source and every outline consumer. */
export const NO_FAILED_READS: readonly FailedRead[] = [];

/** What a read's failure line says of the read, beside the failure: its key, its words and
 *  whether the questions come from it. */
type ReadLine = Pick<FailedRead, "bringsQuestions" | "key" | "message">;

/** Each source read's line, by the `IssueTreeReads` field that read fills. `useIssueTree` pairs
 *  each answer it names with the line of the same name, so no line depends on a query's place. */
export const SOURCE_LINES = {
  asks: {
    bringsQuestions: true,
    key: "asks",
    message: STATE_LINES.asks_unreadable,
  },
  comments: {
    bringsQuestions: false,
    key: "comments",
    message: STATE_LINES.comments_unreadable,
  },
  coverage: {
    bringsQuestions: false,
    key: "coverage",
    message: STATE_LINES.coverage_unreadable,
  },
  decisions: {
    bringsQuestions: false,
    key: "issue-decisions",
    message: STATE_LINES.issue_decisions_unreadable,
  },
  messages: {
    bringsQuestions: false,
    key: "messages",
    message: STATE_LINES.messages_unreadable,
  },
  results: {
    bringsQuestions: false,
    key: "results",
    message: STATE_LINES.results_unreadable,
  },
} as const satisfies Readonly<Record<string, ReadLine>>;

/** The key the line of a read rows come from is drawn under (`FailedRead.key`). */
export type ReadKey =
  | (typeof SOURCE_LINES)[keyof typeof SOURCE_LINES]["key"]
  | `blocks:${string}`
  | `${typeof CHECK_RESULTS_LINE}${string}`;

/** The key the line of the blocks read of the document `id` is drawn under. */
export const blocksKey = (id: string): ReadKey => `blocks:${id}`;

/** What the key of the line of a check's own results read begins with, which an act of the
 *  reader's sent (`act-reads.tsx`): the check's block id follows it. */
export const CHECK_RESULTS_LINE = "results:";

/** The line of each read that stands failed, in the order given, each with the line it is
 *  paired with. Read the failure count only without held data (`standsFailed`), and Retry's
 *  fields only while a failure stands: eagerly reading them subscribes held content to fetching
 *  changes it never draws. Each owner's `combine` structurally shares unchanged lines, including
 *  the observer's stable `refetch`. */
export function failedLines(
  reads: readonly (readonly [QueryObserverResult<unknown>, ReadLine])[]
): FailedRead[] {
  return reads.flatMap(([answer, line]) => {
    if (!standsFailed(answer)) return [];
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

/** Names a document's failed blocks read by the first part it plays: spec, plan, Verification.
 *  No decisions document plays a part (`treeDocumentIds`). */
export function blocksUnreadable(issue: PageIssue, id: string): string {
  if (primarySpec(issue)?.id === id) return STATE_LINES.spec_unreadable;
  if (roleDocument(issue, "plan")?.id === id) return STATE_LINES.plan_unreadable;
  return STATE_LINES.verification_unreadable;
}
