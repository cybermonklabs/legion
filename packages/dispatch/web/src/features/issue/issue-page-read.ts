import {
  focusManager,
  type QueryKey,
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
 *  page). Readers of that issue inside the subtree share the page's cache entry and never send a
 *  live-count read of it. */
export interface IssuePageRead {
  readonly form: IssuePageCountForm;
  readonly key: string;
}

export const IssuePageReadContext = createContext<IssuePageRead | undefined>(undefined);

export interface IssueReadOptions {
  readonly enabled?: boolean;
  readonly refetchOnWindowFocus?:
    | boolean
    | "always"
    | ((query: { readonly state: { readonly status: QueryStatus } }) => boolean | "always");
  readonly staleTime?: number;
}

/**
 * Reads `key` through the enclosing issue page's `issuePageQuery(key, form)` when
 * `IssuePageReadContext` names that same key, and falls back to the live-count `issueQuery(key)`
 * outside the two issue pages or when reading a different issue.
 */
export function useIssueRead(key: string | undefined, options?: IssueReadOptions) {
  const page = useContext(IssuePageReadContext);
  const usePage = page !== undefined && key !== undefined && page.key === key;
  const base: UseQueryOptions<IssueDetails, Error, IssueDetails, QueryKey> = usePage
    ? (issuePageQuery(key, page.form) as UseQueryOptions<
        IssueDetails,
        Error,
        IssueDetails,
        QueryKey
      >)
    : (issueQuery(key) as UseQueryOptions<IssueDetails, Error, IssueDetails, QueryKey>);
  return useQuery({ ...base, ...options });
}

/**
 * Subscribes the open issue page to its issue's `backlink_count` live view and refetches active
 * page entries for that issue at once on every frame — the subscribe-start frame included —
 * bypassing the event refresh scheduler's once-a-second limit and cancelling any older fetch in
 * flight. While the page is hidden (`!focusManager.isFocused()`), a received notice is held and
 * refetched immediately when the page resumes. A refused view (denied/unknown issue, or an older
 * build during a roll) leaves the page on the event feed's refreshes.
 */
export function useBacklinkCountNotice(issueKey: string | undefined): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    if (issueKey === undefined) return;
    let active = true;
    let pendingWhileHidden = false;
    let unfocus: (() => void) | undefined;

    const refetchNow = () => {
      if (!active) return;
      const queries = queryClient.getQueryCache().findAll({
        queryKey: ["issue", issueKey, "page"],
        type: "active",
      });
      for (const query of queries) {
        // TanStack Query's `fetch(..., { cancelRefetch: true })` skips cancellation while
        // `dataUpdatedAt === 0` (an initial GET in flight), and `await query.cancel()` waits for
        // the cancelled promise to settle. Calling `query.cancel` synchronously aborts the old
        // signal and resets `fetchStatus` to `"idle"` immediately so `query.fetch` starts a fresh
        // request at once without waiting on the stalled one.
        if (query.state.fetchStatus !== "idle") {
          void query.cancel({ revert: true, silent: true });
        }
        void query.fetch(undefined, { cancelRefetch: true }).catch(() => undefined);
      }
    };

    const onNotice = () => {
      if (!active) return;
      if (!focusManager.isFocused()) {
        pendingWhileHidden = true;
        if (unfocus === undefined) {
          unfocus = focusManager.subscribe((focused) => {
            if (!focused) return;
            unfocus?.();
            unfocus = undefined;
            if (pendingWhileHidden) {
              pendingWhileHidden = false;
              refetchNow();
            }
          });
        }
        return;
      }
      pendingWhileHidden = false;
      refetchNow();
    };

    const unsubscribe = liveSocketFor(queryClient).subscribeBacklinkCount(issueKey, {
      onNotice,
      onRefused: () => undefined,
    });

    return () => {
      active = false;
      pendingWhileHidden = false;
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
