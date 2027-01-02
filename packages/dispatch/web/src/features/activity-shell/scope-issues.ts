import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { sameRead } from "../../api/read-purpose";
import { type ActivityWindow, windowReadAt } from "./activity-address";

export function scopeIssuesQuery(
  project: string,
  window: ActivityWindow | null,
  readFrom?: string
) {
  return queryOptions({
    enabled: project !== "",
    queryFn: async () => {
      const same = sameRead();
      const since = readFrom ?? windowReadAt(window, Date.now()).from;
      const [open, closed] = await Promise.all([
        same(() => api.listIssues({ open: true, project })),
        same(() => api.listIssues({ closed_since: since, project, status: ["done"] })),
      ]);
      const keys = new Set(open.map((issue) => issue.key));
      return [...open, ...closed.filter((issue) => !keys.has(issue.key))];
    },
    queryKey: [
      "activity",
      "scope-issues",
      project,
      readFrom === undefined ? "address" : "page",
      readFrom ?? window?.from ?? "recent",
    ] as const,
  });
}
