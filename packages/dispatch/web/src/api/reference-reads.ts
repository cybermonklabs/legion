import { graphNodeKey } from "@legion/contracts/dispatch-api-graph";
import type { ReferenceDirectionV2 } from "@legion/contracts/dispatch-api-v2";
import { infiniteQueryOptions, queryOptions, skipToken } from "@tanstack/react-query";

import { api } from "./client";
import { ListMoved } from "./whole-list";

export type ReferenceDirection = "out" | "in";
export type MentionsPage = ReferenceDirectionV2["mentions"];

export const REFERENCE_ROWS = 50;

interface MentionsPlace {
  readonly offset: number;
  readonly after?: { readonly key: string; readonly total: number };
}

export const FIRST_MENTIONS: MentionsPlace = { offset: 0 };

export const issueReferenceSummaryQuery = (issueKey: string | undefined) =>
  queryOptions({
    queryKey: ["issue", issueKey, "references"],
    queryFn: issueKey === undefined ? skipToken : () => api.getIssueReferenceSummary(issueKey),
  });

/** The first page is the summary's own; each later one shares one row with the page before it. */
export const issueMentionsQuery = (issueKey: string, direction: ReferenceDirection) =>
  infiniteQueryOptions({
    queryKey: ["issue", issueKey, "references", direction],
    initialPageParam: FIRST_MENTIONS,
    queryFn: async ({ client, pageParam: { after, offset } }): Promise<MentionsPage> => {
      if (after === undefined) {
        const summary = await client.fetchQuery({
          ...issueReferenceSummaryQuery(issueKey),
          staleTime: 0,
        });
        return (direction === "out" ? summary.links : summary.linked_from).mentions;
      }
      const page = await api.getIssueMentions(
        issueKey,
        direction === "out" ? "mentions_out" : "mentions_in",
        { limit: REFERENCE_ROWS + 1, offset }
      );
      const shared = page.items?.[0];
      if (
        page.total !== after.total ||
        shared === undefined ||
        graphNodeKey(shared.node) !== after.key
      ) {
        throw new ListMoved();
      }
      return page;
    },
    getNextPageParam: ({ items, offset, total }): MentionsPlace | undefined => {
      const last = items?.at(-1);
      const read = offset + (items?.length ?? 0);
      return last === undefined || read >= total
        ? undefined
        : { after: { key: graphNodeKey(last.node), total }, offset: read - 1 };
    },
  });
