import {
  focusManager,
  type Query,
  type QueryStatus,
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

interface IssueReadOptions {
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
  const base = usePage ? issuePageQuery(key, page.form) : issueQuery(key);
  return useQuery({ ...base, ...options });
}

/**
 * Subscribes the open issue page to its issue's `backlink_count` live view and reads the page's
 * active entries for that issue again at once on its frames, bypassing the event refresh
 * scheduler's once-a-second limit and cancelling any older fetch in flight. The subscription's
 * first frame carries the reader's stored count: an entry whose shown `referenced_by_count` is
 * that number is not read again, an entry that shows another is, and an entry whose read is in
 * flight is compared once that read settles. A frame whose count is `null` (none stored) or absent
 * (a notice, or a first frame from a build that sends no count) reads every active entry again.
 * While the page is hidden (`!focusManager.isFocused()`), the latest frame received is held and
 * applied when the page resumes. A refused view (denied/unknown issue, or an older build during a
 * roll) leaves the page on the event feed's refreshes.
 */
function useBacklinkCountNotice(issueKey: string | undefined): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    if (issueKey === undefined) return;
    let active = true;
    // Counts the frames applied, so a comparison waiting for a read in flight is dropped once a
    // later frame has been applied after it.
    let applied = 0;
    // Set while a frame waits for the hidden page to come back, beside the latest frame's count.
    let unfocus: (() => void) | undefined;
    let heldCount: number | null | undefined;

    const pageQueries = () =>
      queryClient.getQueryCache().findAll({
        queryKey: ["issue", issueKey, "page"],
        type: "active",
      });

    const readAgain = (query: Query) => {
      // TanStack Query's `fetch(..., { cancelRefetch: true })` skips cancellation while
      // `dataUpdatedAt === 0` (an initial GET in flight), and `await query.cancel()` waits for
      // the cancelled promise to settle. Calling `query.cancel` synchronously aborts the old
      // signal and resets `fetchStatus` to `"idle"` immediately so `query.fetch` starts a fresh
      // request at once without waiting on the stalled one.
      if (query.state.fetchStatus !== "idle") {
        void query.cancel({ revert: true, silent: true });
      }
      void query.fetch(undefined, { cancelRefetch: true }).catch(() => undefined);
    };

    const refetchNow = () => {
      for (const query of pageQueries()) readAgain(query);
    };

    const readUnlessShown = (query: Query, count: number) => {
      const shown = query.state.data as IssueDetails | undefined;
      if (shown?.referenced_by_count !== count) readAgain(query);
    };

    const apply = (count: number | null | undefined) => {
      if (!active) return;
      applied += 1;
      if (typeof count !== "number") {
        refetchNow();
        return;
      }
      const frame = applied;
      for (const query of pageQueries()) {
        const inFlight = query.state.fetchStatus === "idle" ? undefined : query.promise;
        if (inFlight === undefined) {
          readUnlessShown(query, count);
          continue;
        }
        // The read in flight writes its answer before this runs (TanStack Query's own handler of
        // the promise was added first); a read a later frame cancelled leaves it to that frame.
        const settled = () => {
          if (active && applied === frame) readUnlessShown(query, count);
        };
        void inFlight.then(settled, settled);
      }
    };

    const onNotice = (count: number | null | undefined) => {
      if (!active) return;
      if (!focusManager.isFocused()) {
        heldCount = count;
        unfocus ??= focusManager.subscribe((focused) => {
          if (!focused) return;
          unfocus?.();
          unfocus = undefined;
          apply(heldCount);
        });
        return;
      }
      unfocus?.();
      unfocus = undefined;
      apply(count);
    };

    const unsubscribe = liveSocketFor(queryClient).subscribeBacklinkCount(issueKey, {
      onNotice,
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
