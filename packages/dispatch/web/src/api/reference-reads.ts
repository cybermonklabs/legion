import { issueReferenceSections } from "@legion/contracts/dispatch-api-graph";
import { infiniteQueryOptions, queryOptions, skipToken } from "@tanstack/react-query";

import { ApiError, api, type IssueReferencePresentation, type IssueReferenceShape } from "./client";
import { sameRead } from "./read-purpose";

export type ReferenceDirection = "out" | "in";

const PAGE_SIZE = 50;

async function readReferenceShape(
  issueKey: string,
  shape: IssueReferenceShape,
  ...signal: [AbortSignal?]
) {
  const same = sameRead();
  try {
    return await api.getIssueReferences(issueKey, shape, ...signal);
  } catch (error) {
    if (
      !(error instanceof ApiError) ||
      error.status !== 400 ||
      error.code !== "INVALID_QUERY" ||
      !/\b(?:unknown|unexpected|unsupported)\b[^\n]*\b(?:counts|direction|limit|offset)\b/iu.test(
        error.message
      )
    ) {
      throw error;
    }
    return same(() => api.getIssueReferences(issueKey, undefined, ...signal));
  }
}

export const issueReferenceCountsQuery = (issueKey: string | undefined) =>
  queryOptions({
    queryKey: ["issue", issueKey, "references"],
    queryFn:
      issueKey === undefined
        ? skipToken
        : async () => {
            const answer = await readReferenceShape(issueKey, { counts: "only" });
            if ("items" in answer) throw new Error("Expected reference counts, not a page.");
            return answer;
          },
  });

export type ReferenceCountsRead = Extract<IssueReferencePresentation, { references_count: number }>;
export type ReferenceDisclosureItem = NonNullable<ReferenceDisclosurePage["items"]>[number];
export type ReferenceDisclosurePage = Extract<IssueReferencePresentation, { items: unknown }>;

export const issueReferencesPageQuery = (issueKey: string, direction: ReferenceDirection) =>
  infiniteQueryOptions({
    queryKey: ["issue", issueKey, "references", direction],
    initialPageParam: 0,
    queryFn: async ({ pageParam, signal }): Promise<ReferenceDisclosurePage> => {
      const answer = await readReferenceShape(
        issueKey,
        { direction, limit: PAGE_SIZE, offset: pageParam },
        signal
      );
      if ("items" in answer) return answer;
      if ("references_count" in answer) throw new Error("Expected reference rows, not counts.");
      const sections = issueReferenceSections(answer);
      const rows =
        direction === "out"
          ? sections.references.map(({ row, alsoReferences }) => ({
              row,
              also_references: alsoReferences,
            }))
          : sections.referencedBy.map((row) => ({ row, also_references: false }));
      return {
        items: rows.slice(pageParam),
        total: rows.length,
        offset: pageParam,
        limit: PAGE_SIZE,
      };
    },
    getNextPageParam: (last) => {
      const length = last.items?.length ?? 0;
      const next = last.offset + length;
      return length > 0 && next < last.total ? next : undefined;
    },
  });
