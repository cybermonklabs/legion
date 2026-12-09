import { spyOn } from "bun:test";

import { api } from "../api/client";
import type { IssueCoverage, IssueDecisions, IssueDetails } from "../api/types";

/** The issue's decisions read with none of them, as a fresh answer for each read. */
export function noDecisions(): IssueDecisions {
  return { decisions: [], document: null, entries: [], open_questions: [] };
}

/** The coverage read of issue `key` with no requirement and no plan. */
export function noCoverage(key: string): IssueCoverage {
  return { gaps: [], has_plan: false, issue: key, requirements: [], spec_artifact_id: "" };
}

/** The issue's asks with their threads (`listIssueAskThreads`), each ask of `rows` with no
 *  reply. */
export function asksWithNoReplies<Row extends object>(
  rows: readonly Row[]
): (Row & { thread: { replies: never[] } })[] {
  return rows.map((row) => ({ ...row, thread: { replies: [] } }));
}

/**
 * Answers the reads an issue header makes for its count of what waits on the reader - the issue
 * itself, its asks, its decisions and its coverage
 * (`features/dashboard/useWaitingItems.ts`, the design's 11.1 row 6) - with nothing waiting, so
 * the count is 0 and the header draws none of it.
 *
 * Today's header draws that count too (step 9's review, fix 24), so a row about something else
 * on that header, or on a page that holds it, now mounts a reader of those reads. Without an
 * answer each reaches the network and the preload fails the row with it
 * (`__tests__/network.ts`). A read the row already answers for itself is left alone: the spy it
 * installed is what the row's own expectations stand on.
 *
 * `issue` is what the issue's own read answers, where the row draws one; its key is the issue
 * the coverage names. Returns what restores the spies, which the row ends with.
 */
export function answerWaitingReads(issue?: IssueDetails): () => void {
  const spies: { mockRestore: () => void }[] = [];
  if (issue !== undefined && !("mock" in api.getIssue)) {
    spies.push(spyOn(api, "getIssue").mockResolvedValue(issue));
  }
  if (!("mock" in api.listIssueAsks)) {
    spies.push(spyOn(api, "listIssueAsks").mockResolvedValue([]));
  }
  if (!("mock" in api.getIssueDecisions)) {
    spies.push(spyOn(api, "getIssueDecisions").mockResolvedValue(noDecisions()));
  }
  if (!("mock" in api.getIssueCoverage)) {
    spies.push(
      spyOn(api, "getIssueCoverage").mockResolvedValue(noCoverage(issue?.key ?? "CORE-1"))
    );
  }
  return () => {
    for (const spy of spies) spy.mockRestore();
  };
}
