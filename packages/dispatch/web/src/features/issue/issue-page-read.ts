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

/** The key union of the two issue-detail queries `useIssueRead` chooses between, kept local to
 *  the hook boundary so `issueQuery` and `issuePageQuery` preserve their literal tuple keys. */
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
  const usePage = false && page !== undefined && key !== undefined && page.key === key;
  const base = (
    usePage ? issuePageQuery(key, page.form) : issueQuery(key)
  ) as IssueReadQueryOptions;
  return useQuery<IssueDetails, Error, TData, IssueReadQueryKey>({ ...base, ...options });
}

/**
 * Subscribes the open issue page to its issue's `backlink_count` live view and reads the page's
 * active entries for that issue again on its frames, bypassing the event refresh scheduler's
 * once-a-second limit. The subscription's first frame carries the reader's stored count: an entry
 * whose shown `referenced_by_count` is that number is not read again, and an entry that shows
 * another is. A frame whose count is `null` (none stored) or absent (a notice) reads every active
 * entry again. A frame never cancels a read in flight: an entry whose read is in flight is
 * compared or read again once that read settles, if it is still active then, and only the latest
 * of the frames that arrived meanwhile acts then, so they give that entry one read after it.
 * While the page is hidden (`!focusManager.isFocused()`), nothing is read: the latest frame
 * received is held and applied when the page resumes, and an entry whose read settles meanwhile is
 * compared or read again then, if it is still active, unless a later frame has arrived, which then
 * acts for every active entry.
 * A view refused for an issue the reader may not read leaves the page on the event feed's
 * refreshes. A view an older build refuses during a roll stays pending: the next socket sends it
 * again, and until then the page is on the event feed's refreshes as well.
 */
function useBacklinkCountNotice(issueKey: string | undefined): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    if (issueKey === undefined) return;
    let active = true;
    // Counts the frames received, so an answer still owed to one is dropped once a later one has
    // arrived, beside the latest frame's count.
    let received = 0;
    let latest: number | null | undefined;
    // The frame last applied, behind `received` while the hidden page holds a later one, and the
    // entries whose answer to it came due while the page was hidden.
    let applied = 0;
    const waiting = new Set<Query>();
    // Set while a frame or an answer waits for the hidden page to come back.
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
        // The read in flight writes its answer and leaves the entry idle before this runs
        // (TanStack Query's own handler of the promise was added first), unless a newer read
        // replaced it, which `readAgain` then joins. Of the frames received meanwhile only the
        // latest answers, for them all, and an answer due while the page is hidden waits for it.
        // An entry that lost its last observer meanwhile is no longer one of the page's, and gets
        // no answer.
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

    // The page is back: a frame received while it was hidden acts for every active entry, and
    // otherwise each entry whose answer came due meanwhile takes it now, if it is still active.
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
