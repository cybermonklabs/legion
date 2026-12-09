import { hashKey, queryOptions, useQueries } from "@tanstack/react-query";
import { useCallback, useRef, useState } from "react";
import { api, type ListIssuesV2Page, type ListIssuesV2Query } from "../../api/client";
import { boardMovesSettled } from "../../api/queries";
import { EVENT_FRESH } from "../refs/reference-target";
import {
  ISSUE_LIST_PAGE_SIZE,
  issuesListQueryKey,
  type ListAddress,
  listParameters,
  listParameterValues,
} from "./list-declaration";
import type { ListIssue } from "./list-order";

/** Values come from the declaration, including Mine/Triage's fixed filters. The v2 document
 *  checks each parameter's type; no v1 list or unbounded read serves this feature. */
export function issueListPageQuery(address: ListAddress, offset: number) {
  const parameters = listParameters(address);
  const values = (name: string) => listParameterValues(parameters, name);
  const query: ListIssuesV2Query = {
    project: values("project"),
    status: values("status"),
    priority: values("priority"),
    label: values("label"),
    without_label: values("without_label"),
    assignee: values("assignee"),
    ...(values("pinned").length > 0 ? { pinned: true } : {}),
    ...(values("roots").length > 0 ? { roots: true } : {}),
    ...(values("parent").length > 0 ? { parent: values("parent")[0] } : {}),
    ...(values("ancestor").length > 0 ? { ancestor: values("ancestor")[0] } : {}),
    ...(values("group").length > 0 ? { group: address.group } : {}),
    sort: address.sort,
    limit: ISSUE_LIST_PAGE_SIZE,
    offset,
  };
  return queryOptions({
    ...EVENT_FRESH,
    queryKey: issuesListQueryKey(address, offset),
    queryFn: async (context): Promise<ListIssuesV2Page> => {
      await boardMovesSettled(context);
      context.signal.throwIfAborted();
      return api.listIssuesV2(query, { signal: context.signal });
    },
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchInterval: false,
  });
}

export interface IssueListPages {
  readonly items: ListIssue[];
  readonly pages: readonly (ListIssuesV2Page | undefined)[];
  readonly visibleProjects: readonly string[] | null;
  readonly hasMore: boolean;
  readonly loadNext: () => void;
  /** Retries failed observed pages only, keeping successful earlier pages on screen. */
  readonly refetch: () => Promise<void>;
  readonly state: "loading" | "empty" | "ready" | "error";
  readonly isLoadingNext: boolean;
}

/** Each loaded offset has its own observer and event-fresh query. Joining preserves the server's
 *  rows verbatim: no client filter, sort, grouping, deduplication or paging is applied to them.
 *  A changed canonical address starts with offset zero, including a return to a cached address. */
export function useIssueListPages(address: ListAddress): IssueListPages {
  const identity = hashKey(issuesListQueryKey(address, 0));
  const [held, setHeld] = useState({ count: 1, identity });
  if (held.identity !== identity) setHeld({ count: 1, identity });
  const count = held.identity === identity ? held.count : 1;
  const requested = useRef({ count, identity });
  if (requested.current.identity !== identity) requested.current = { count: 1, identity };
  const reads = useQueries({
    queries: Array.from({ length: count }, (_, page) =>
      issueListPageQuery(address, page * ISSUE_LIST_PAGE_SIZE)
    ),
  });
  const pages = reads.map((read) => read.data);
  // A failed or pending continuation leaves the earlier pages visible. No page after a gap is
  // joined: the next offset is requested only after the previous offset has answered.
  // Keep row-derived controls and table models stable when only observer state changes.
  const previous = useRef<{ pages: typeof pages; joined: ListIssue[] } | undefined>(undefined);
  const cached = previous.current;
  const joined =
    cached !== undefined &&
    cached.pages.length === pages.length &&
    pages.every((page, index) => page === cached.pages[index])
      ? cached.joined
      : pages.flatMap((page) => page?.items ?? []);
  if (cached?.joined !== joined) previous.current = { pages, joined };
  const first = pages[0];
  const last = pages[count - 1];
  const hasMore = last !== undefined && last.offset + (last.items?.length ?? 0) < last.total;
  const fetching = reads.some((read) => read.isFetching);
  const loadNext = useCallback(() => {
    if (
      !hasMore ||
      fetching ||
      requested.current.identity !== identity ||
      requested.current.count !== count
    ) {
      return;
    }
    requested.current.count = count + 1;
    setHeld({ count: count + 1, identity });
  }, [count, fetching, hasMore, identity]);
  const retry = async () => {
    await Promise.all(
      reads.filter((read) => read.isError).map((read) => read.refetch({ cancelRefetch: false }))
    );
  };
  const failed = reads.find((read) => read.isError);
  let state: IssueListPages["state"] = "ready";
  if (failed !== undefined) state = "error";
  else if (first === undefined) state = "loading";
  else if (joined.length === 0) state = "empty";
  return {
    items: joined,
    pages,
    visibleProjects: first === undefined ? [] : first.visible_projects,
    hasMore,
    loadNext,
    refetch: retry,
    state,
    isLoadingNext: count > 1 && reads[count - 1]!.isPending,
  };
}
