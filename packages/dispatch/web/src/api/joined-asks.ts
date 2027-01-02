import type { IssueAskRow } from "@legion/contracts";

import { compareTimestamps } from "../lib/timestamps";

interface JoinedAsks {
  readonly asks: readonly IssueAskRow[];
  readonly final: boolean;
}

function changedAt(ask: IssueAskRow): string {
  return [
    ask.edited_at,
    ask.asked_of_at,
    ask.last_reply?.created_at,
    ask.answer?.at,
    ask.resolution?.at,
  ].reduce<string>(
    (latest, at) => (at != null && compareTimestamps(at, latest) > 0 ? at : latest),
    ask.created_at
  );
}

function oldestFirst(left: IssueAskRow, right: IssueAskRow): number {
  return compareTimestamps(left.created_at, right.created_at) || (left.id < right.id ? -1 : 1);
}

export function joinedAsks(
  ofDocument: readonly IssueAskRow[] | undefined,
  openOnIssue: readonly IssueAskRow[] | undefined
): JoinedAsks {
  const asks = new Map<string, IssueAskRow>();
  for (const ask of [...(openOnIssue ?? []), ...(ofDocument ?? [])]) {
    const held = asks.get(ask.id);
    if (held === undefined || compareTimestamps(changedAt(ask), changedAt(held)) > 0) {
      asks.set(ask.id, ask);
    }
  }
  return {
    asks: [...asks.values()].sort(oldestFirst),
    final: ofDocument !== undefined && openOnIssue !== undefined,
  };
}
