import type { IssueDetails } from "@legion/contracts";
import { hashKey, type QueryKey, type QueryObserverResult } from "@tanstack/react-query";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import type { RowAnswer } from "../../api/page-error";
import { standsFailed } from "../refs/reference-target";
import { STATE_LINES } from "./page-words";

export interface FailedRead {
  readonly bringsQuestions: boolean;
  readonly error?: unknown;
  readonly failure: number;
  readonly hashes: readonly string[];
  readonly key: string;
  readonly message: string;
  readonly placesRows: boolean;
  readonly retry: () => void;
  readonly retrying: boolean;
  readonly speaks: boolean;
}

export const NO_FAILED_READS: readonly FailedRead[] = [];

type ReadLine = Pick<FailedRead, "bringsQuestions" | "key" | "message">;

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

export type ReadKey = (typeof SOURCE_LINES)[keyof typeof SOURCE_LINES]["key"] | `blocks:${string}`;

export const blocksKey = (id: string): ReadKey => `blocks:${id}`;

export function failedLines(
  reads: readonly (readonly [
    RowAnswer<QueryObserverResult<unknown>>,
    ReadLine,
    { readonly queryKey: QueryKey },
  ])[]
): FailedRead[] {
  return reads.flatMap(([answer, line, { queryKey }]) => {
    if (!standsFailed(answer)) return [];
    return [
      {
        ...line,
        error: answer.error,
        failure: answer.errorUpdateCount,
        hashes: [hashKey(queryKey)],
        placesRows: true,
        retry: answer.refetch,
        retrying: answer.fetchStatus !== "idle",
        speaks: true,
      },
    ];
  });
}

export function blocksUnreadable(issue: IssueDetails, id: string): string {
  if (primarySpec(issue)?.id === id) return STATE_LINES.spec_unreadable;
  if (roleDocument(issue, "plan")?.id === id) return STATE_LINES.plan_unreadable;
  return STATE_LINES.verification_unreadable;
}
