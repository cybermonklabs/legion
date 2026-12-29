import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";

export function historyLogKey(issueKey: string): readonly ["events", string, "history"] {
  return ["events", issueKey, "history"];
}

export function issueUnreadBoundaryQuery(issueKey: string, lastReadSeq: number) {
  return queryOptions({
    queryKey: ["events", issueKey, "unread-boundary", lastReadSeq] as const,
    queryFn: () => api.getIssueEvents(issueKey, { after: lastReadSeq, limit: 1 }),
  });
}
