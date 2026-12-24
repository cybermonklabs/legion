import {
  focusManager,
  type Query,
  type QueryStatus,
  type UseQueryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  createContext,
  createElement,
  type ReactNode,
  useContext,
  useEffect,
  useMemo,
} from "react";

import type { IssuePageCountForm } from "../../api/issue-cache";
import { liveSocketFor } from "../../api/live-socket";
import { issuePageQuery, issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";

/** The issue page that currently owns the React subtree: its issue key and the
 *  `referenced_by_count` form it sends (`stored_or_live` on today's page, `stored` on the new
 *  page). Readers of that issue inside the subtree share the page's cache entry and never read it
 *  with no count form. */
export interface IssuePageRead {
  readonly form: IssuePageCountForm;
  readonly key: string;
}

export const IssuePageReadContext = createContext<IssuePageRead | undefined>(undefined);

interface IssueReadOptions<TData> {
  readonly enabled?: boolean;
  readonly refetchOnWindowFocus?:
    | boolean
    | "always"
    | ((query: { readonly state: { readonly status: QueryStatus } }) => boolean | "always");
  readonly select?: (issue: IssueDetails) => TData;
  readonly staleTime?: number;
}

type IssueReadQueryKey =
  | readonly ["issue", string | undefined]
  | readonly ["issue", string | undefined, "page", IssuePageCountForm];

type IssueReadQueryOptions = Omit<
  UseQueryOptions<IssueDetails, Error, IssueDetails, IssueReadQueryKey>,
  "select"
>;

/**
 * Reads `key` through the enclosing issue page's `issuePageQuery(key, form)` when
 * `IssuePageReadContext` names that same key, and falls back to the shared `issueQuery(key)`, which
 * sends no count form, outside the two issue pages or when reading a different issue.
 */
export function useIssueRead<TData = IssueDetails>(
  key: string | undefined,
  options?: IssueReadOptions<TData>
) {
  const page = useContext(IssuePageReadContext);
  const usePage = page !== undefined && key !== undefined && page.key === key;
  const base = (
    usePage ? issuePageQuery(key, page.form) : issueQuery(key)
  ) as IssueReadQueryOptions;
  return useQuery<IssueDetails, Error, TData, IssueReadQueryKey>({ ...base, ...options });
}

function useBacklinkCountNotice(issueKey: string | undefined): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    if (issueKey === undefined) return;
    let active = true;
    let received = 0;
    let latest: number | null | undefined;
    let applied = 0;
    const waiting = new Set<Query>();
    let unfocus: (() => void) | undefined;

    const pageQueries = () =>
      queryClient.getQueryCache().findAll({
        queryKey: ["issue", issueKey, "page"],
        type: "active",
      });

    const readAgain = (query: Query) => {
      void query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
    };

    const readUnlessShown = (query: Query, count: number) => {
      const shown = query.state.data as IssueDetails | undefined;
      if (shown?.referenced_by_count !== count) readAgain(query);
    };

    const apply = (queries: readonly Query[]) => {
      if (!active) return;
      applied = received;
      const frame = received;
      const count = latest;
      const answer =
        typeof count === "number" ? (query: Query) => readUnlessShown(query, count) : readAgain;
      for (const query of queries) {
        const inFlight = query.state.fetchStatus === "idle" ? undefined : query.promise;
        if (inFlight === undefined) {
          answer(query);
          continue;
        }
        const settled = () => {
          if (!active || received !== frame || !query.isActive()) return;
          if (focusManager.isFocused()) {
            answer(query);
            return;
          }
          waiting.add(query);
          unfocus ??= focusManager.subscribe(resume);
        };
        void inFlight.then(settled, settled);
      }
    };

    const resume = (focused: boolean) => {
      if (!focused) return;
      unfocus?.();
      unfocus = undefined;
      const queries = pageQueries();
      const due = applied === received ? queries.filter((query) => waiting.has(query)) : queries;
      waiting.clear();
      apply(due);
    };

    const onFrame = (count: number | null | undefined) => {
      if (!active) return;
      received += 1;
      latest = count;
      waiting.clear();
      if (!focusManager.isFocused()) {
        unfocus ??= focusManager.subscribe(resume);
        return;
      }
      unfocus?.();
      unfocus = undefined;
      apply(pageQueries());
    };

    const unsubscribe = liveSocketFor(queryClient).subscribeBacklinkCount(issueKey, {
      onFrame,
      onRefused: () => undefined,
    });

    return () => {
      active = false;
      unfocus?.();
      unfocus = undefined;
      unsubscribe();
    };
  }, [issueKey, queryClient]);
}

/**
 * Provides `IssuePageReadContext` for one open issue page and holds its `backlink_count` live
 * subscription for as long as the page stays mounted on `issueKey`.
 */
export function IssuePageReadProvider({
  children,
  form,
  issueKey,
}: {
  children: ReactNode;
  form: IssuePageCountForm;
  issueKey: string;
}): ReactNode {
  const value = useMemo<IssuePageRead>(() => ({ form, key: issueKey }), [form, issueKey]);
  useBacklinkCountNotice(issueKey);
  return createElement(IssuePageReadContext.Provider, { value }, children);
}
