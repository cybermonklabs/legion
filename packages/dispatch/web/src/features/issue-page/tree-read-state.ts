import type { QueryObserverResult } from "@tanstack/react-query";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import type { IssueDetails } from "../../api/types";
import { standsFailed } from "../refs/reference-target";
import { STATE_LINES } from "./page-words";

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
  /** Whether the read places rows: every source read does, but the names do not. */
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

/** The six source reads' lines, in their owner's query order (`useIssueTree`). */
export const SIX_READ_LINES = [
  {
    bringsQuestions: false,
    key: "coverage",
    message: STATE_LINES.coverage_unreadable,
  },
  {
    bringsQuestions: false,
    key: "issue-decisions",
    message: STATE_LINES.issue_decisions_unreadable,
  },
  {
    bringsQuestions: false,
    key: "results",
    message: STATE_LINES.results_unreadable,
  },
  {
    bringsQuestions: true,
    key: "asks",
    message: STATE_LINES.asks_unreadable,
  },
  {
    bringsQuestions: false,
    key: "comments",
    message: STATE_LINES.comments_unreadable,
  },
  {
    bringsQuestions: false,
    key: "messages",
    message: STATE_LINES.messages_unreadable,
  },
] as const;

/** The key the line of a read rows come from is drawn under (`FailedRead.key`). */
export type ReadKey = (typeof SIX_READ_LINES)[number]["key"] | `blocks:${string}`;

/** The key the line of the blocks read of the document `id` is drawn under. */
export const blocksKey = (id: string): ReadKey => `blocks:${id}`;

/** The line of each read that stands failed, in read order. Read the failure count only without
 *  held data (`standsFailed`), and Retry's fields only while a failure stands: eagerly reading
 *  them subscribes held content to fetching changes it never draws. Each owner's `combine`
 *  structurally shares unchanged lines, including the observer's stable `refetch`. */
export function failedLines(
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

/** Names a document's failed blocks read by the first part it plays: spec, plan, Verification.
 *  No decisions document plays a part (`treeDocumentIds`). */
export function blocksUnreadable(issue: IssueDetails, id: string): string {
  if (primarySpec(issue)?.id === id) return STATE_LINES.spec_unreadable;
  if (roleDocument(issue, "plan")?.id === id) return STATE_LINES.plan_unreadable;
  return STATE_LINES.verification_unreadable;
}
