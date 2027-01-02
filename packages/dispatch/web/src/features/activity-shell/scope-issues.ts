import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";
import { sameRead } from "../../api/read-purpose";
import { type ActivityWindow, recentWindow } from "./activity-address";

function startOf(window: ActivityWindow | null, readFrom: string | undefined): string | null {
  if (readFrom !== undefined) return new Date(readFrom).toISOString();
  if (window === null || Date.parse(window.from) > Date.now()) return null;
  return new Date(window.from).toISOString();
}

export function scopeIssuesQuery(
  project: string,
  window: ActivityWindow | null,
  readFrom?: string
) {
  const start = startOf(window, readFrom);
  return queryOptions({
    enabled: project !== "",
    queryFn: async () => {
      const same = sameRead();
      const since = start ?? recentWindow(Date.now()).from;
      const [open, closed] = await Promise.all([
        same(() => api.listIssues({ open: true, project })),
        same(() => api.listIssues({ closed_since: since, project, status: ["done"] })),
      ]);
      const keys = new Set(open.map((issue) => issue.key));
      return [...open, ...closed.filter((issue) => !keys.has(issue.key))];
    },
    queryKey: ["activity", "scope-issues", project, start ?? "recent"] as const,
  });
}
