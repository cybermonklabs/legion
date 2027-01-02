import { queryOptions } from "@tanstack/react-query";
import type { IssueListQuery } from "../features/refs/routes";
import { ApiError, api, NetworkError, RequestTimeoutError } from "./client";
import { everyIssue } from "./issue-pages";

export const issueQueryListKey = ["issues", "query"] as const;

export const issuesAcrossKey = ["issues-across"] as const;
export const issuesAcrossRowsKey = ["issues-across-row"] as const;

export function documentIssueQuery({ projects, labels, statuses, priorities }: IssueListQuery) {
  const filters = {
    ...(projects.length === 0 ? {} : { project: [...projects] }),
    ...(labels.length === 0 ? {} : { label: [...labels] }),
    ...(statuses.length === 0 ? {} : { status: [...new Set(statuses)].sort() }),
    ...(priorities.length === 0
      ? {}
      : {
          priority: [
            ...new Set(
              priorities.map((priority) => (priority === "none" ? "none" : priority.slice(1)))
            ),
          ].sort(),
        }),
  };
  return queryOptions({
    queryKey: [...issueQueryListKey, filters] as const,
    queryFn: async ({ signal }) => {
      const pages = new AbortController();
      const pageSignal = AbortSignal.any([signal, pages.signal]);
      try {
        return await everyIssue(async (window) => {
          pageSignal.throwIfAborted();
          const page = await api.get(
            "/api/v2/issues",
            {},
            { ...filters, ...window },
            { signal: pageSignal, trees: false }
          );
          if (page.total === null) throw new Error("The issue list did not report a total.");
          return {
            total: page.total,
            issues: page.items ?? [],
            limit: page.limit,
            offset: page.offset,
          };
        });
      } catch (error) {
        pages.abort();
        throw error;
      }
    },
    retry: (failures, error) =>
      failures < 2 &&
      (error instanceof NetworkError ||
        error instanceof RequestTimeoutError ||
        (error instanceof ApiError &&
          (error.status === 408 || error.status === 429 || error.status >= 500))),
  });
}
