import {
  type Query,
  type QueryClient,
  queryOptions,
  type UseQueryResult,
  useQueries,
} from "@tanstack/react-query";
import { z } from "zod";

import { api, type ListIssuesV2Page } from "../../api/client";
import { type RefreshTarget, refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import { isTimestamp } from "../../lib/timestamps";
import { issuesListRankQueryKey, rankWords } from "./list-declaration";
import type { ListPage } from "./list-pages";

/** Hand-declared delivery-rank contract: blocked-by inheritance and dated stack lending.
 *  The route and inheritance fields come from public PR #7693. Replace these with the
 *  generated contracts types once #7693 merges. No client rank or relation is computed. */
export interface RankLink {
  readonly issue: string;
  readonly blocked_by: string;
}

export interface OrderEntry {
  readonly issue: string;
  readonly inherits: boolean;
  readonly rank_source?: string;
  readonly rank_chain: readonly RankLink[];
  readonly rank_inputs: readonly string[];
  readonly done_boundary: readonly string[];
}

export interface StackLending {
  readonly issue: string;
  readonly pull_request: { readonly repository: string; readonly number: number };
  readonly lender: string;
  readonly lender_pull_request: { readonly repository: string; readonly number: number };
  readonly stack: { readonly repository: string; readonly number: number; readonly trunk: string };
  readonly pass_at: string;
}

export type DeliveryRankAnswer = { readonly read_at: string } & (
  | { readonly order: readonly OrderEntry[]; readonly stack_lending: readonly StackLending[] }
  | {
      readonly unread: {
        readonly code: "RANK_BOUND" | "RANK_INPUT_MISSING";
        readonly reason: string;
      };
    }
);

/** The server answer with the answered page's ranks at send time. Kept on the data, rather
 *  than its object identity, so query structural sharing preserves the event inclusion check. */
type DeliveryRankRead = DeliveryRankAnswer & {
  readonly pageRanks?: Readonly<Record<string, string>>;
};

type RankPage = ListIssuesV2Page & Pick<ListPage, "rankPlacement">;

const timestamp = z.string().refine(isTimestamp);
const pullRequest = z.object({ repository: z.string(), number: z.number().int().positive() });
const entrySchema = z.object({
  issue: z.string(),
  rank_inputs: z.array(z.string()),
  done_boundary: z.array(z.string()),
});
const answerSchema: z.ZodType<DeliveryRankAnswer> = z.union([
  z.object({
    order: z.array(
      z.discriminatedUnion("inherits", [
        entrySchema.extend({
          inherits: z.literal(false),
          rank_source: z.undefined().optional(),
          rank_chain: z.array(z.never()).length(0),
        }),
        entrySchema.extend({
          inherits: z.literal(true),
          rank_source: z.string(),
          rank_chain: z.array(z.object({ issue: z.string(), blocked_by: z.string() })),
        }),
      ])
    ),
    stack_lending: z.array(
      z.object({
        issue: z.string(),
        pull_request: pullRequest,
        lender: z.string(),
        lender_pull_request: pullRequest,
        stack: pullRequest.extend({ trunk: z.string() }),
        pass_at: timestamp,
      })
    ),
    read_at: timestamp,
  }),
  z.object({
    unread: z.object({
      code: z.enum(["RANK_BOUND", "RANK_INPUT_MISSING"]),
      reason: z.string(),
    }),
    read_at: timestamp,
  }),
]);

/** Each page's ordered keys identify its read, independently of the list address or its row
 *  objects. A retitle therefore keeps the answer; changed page keys read only that page anew.
 *  The list overrides the app's automatic retry: a failed read draws "Rank not read" with Retry,
 *  and each press sends one request (`RankMark`). */
export function issueListRankQuery(issues: readonly string[]) {
  return queryOptions({
    staleTime: Number.POSITIVE_INFINITY,
    queryKey: issuesListRankQueryKey(issues),
    queryFn: async ({ client, queryKey, signal }): Promise<DeliveryRankRead> => {
      const page = client
        .getQueryCache()
        .findAll({ queryKey: ["issues-list"], type: "active" })
        .find(
          (page) =>
            (page.state.data as RankPage | undefined)?.rankPlacement !== true &&
            pageHasRankKeys(page, { queryKey })
        )?.state.data as RankPage | undefined;
      const pageRanks =
        page === undefined
          ? undefined
          : Object.fromEntries((page.items ?? []).map((issue) => [issue.key, issue.rank]));
      const parsed = answerSchema.safeParse(await api.readDeliveryRank(issues, signal));
      if (!parsed.success) throw new Error(rankWords.invalidAnswer, { cause: parsed.error });
      return pageRanks === undefined ? parsed.data : { ...parsed.data, pageRanks };
    },
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    refetchInterval: false,
    retry: false,
  });
}

export interface IssueListRankMark {
  readonly read: UseQueryResult<DeliveryRankRead, Error>;
  readonly entry: OrderEntry | undefined;
  readonly lending: readonly StackLending[];
}

/** The across table observes each loaded, nonempty page once, not each mounted/virtual row.
 *  Locally placed rows wait for their page's server answer before sending the new keys' read.
 *  The returned map projects answers onto the page's keys; it never uses rank order as row order. */
export function useIssueListRanks(
  pages: readonly (RankPage | undefined)[]
): ReadonlyMap<string, IssueListRankMark> {
  const rankedPages = pages.flatMap((page) =>
    page?.items?.length ? [{ page, issues: page.items.map((issue) => issue.key) }] : []
  );
  const reads = useQueries({
    queries: rankedPages.map(({ page, issues }) => ({
      ...issueListRankQuery(issues),
      enabled: page.rankPlacement !== true,
    })),
  });
  const marks = new Map<string, IssueListRankMark>();
  for (const [at, { issues }] of rankedPages.entries()) {
    const read = reads[at]!;
    const answer = read.data;
    const entries = new Map(
      answer !== undefined && "order" in answer
        ? answer.order.map((entry) => [entry.issue, entry] as const)
        : []
    );
    const lending = new Map<string, StackLending[]>();
    if (answer !== undefined && "stack_lending" in answer) {
      for (const lent of answer.stack_lending) {
        const held = lending.get(lent.issue);
        if (held === undefined) lending.set(lent.issue, [lent]);
        else held.push(lent);
      }
    }
    for (const issue of issues) {
      marks.set(issue, { read, entry: entries.get(issue), lending: lending.get(issue) ?? [] });
    }
  }
  return marks;
}

const waitingForPages = new WeakSet<Query>();

function pageHasRankKeys(page: Query, rank: Pick<Query, "queryKey">): boolean {
  const items = (page.state.data as ListIssuesV2Page | undefined)?.items;
  return (
    items != null &&
    items.length === rank.queryKey.length - 1 &&
    items.every((issue, at) => issue.key === rank.queryKey[at + 1])
  );
}

/** A rank-changing event may also reread its list page. Wait until the shared scheduler's
 *  page debt settles: changed keys mount their own rank read, unchanged keys still owe this
 *  one. The microtask lets refreshQueries judge every check before marking any query.
 *  Repeated events share the wait; no clock or fetch is owned here. */
function deferRankRefresh(rank: Query, client: QueryClient | undefined): boolean {
  if (client === undefined || !rank.isActive()) return false;
  if (waitingForPages.has(rank)) return true;
  const cache = client.getQueryCache();
  const activePages = cache.findAll({ queryKey: ["issues-list"], type: "active" });
  if (activePages.length === 0) return false;
  const pages = activePages
    .filter((page) => pageHasRankKeys(page, rank))
    .map((query) => ({ query, errors: query.state.errorUpdateCount }));
  waitingForPages.add(rank);
  let queued = false;
  const check = () => {
    queued = false;
    const present = cache.get(rank.queryHash) === rank;
    if (present) {
      const held = pages.filter(
        ({ query }) => cache.get(query.queryHash) === query && query.isActive()
      );
      if (
        held.some(
          ({ query, errors }) =>
            query.state.fetchStatus !== "idle" ||
            (query.state.isInvalidated && query.state.errorUpdateCount === errors)
        )
      )
        return;
      // React may not have detached the old-key observer yet. Keep that answer stale
      // without starting a read of keys the page no longer holds.
      if (!held.some(({ query }) => pageHasRankKeys(query, rank)) && rank.isActive()) return;
    }
    stop();
    waitingForPages.delete(rank);
    if (present)
      refreshQueries(client, [
        {
          exact: true,
          queryKey: issuesListRankQueryKey(rank.queryKey.slice(1) as string[]),
        },
      ]);
  };
  const schedule = () => {
    if (queued) return;
    queued = true;
    queueMicrotask(check);
  };
  const stop = cache.subscribe(schedule);
  schedule();
  return true;
}

/** Only the server's rank inputs and done boundary widen a page's event scope. Timing,
 *  hidden-tab debt and inactive-query invalidation belong to refreshQueries, not this rule.
 *  Stack lending is a dated reading (pass_at), renewed by these rank reads, not a live pass
 *  subscription. No pass event, timer or poll is needed. An initial in-flight answer uses the
 *  scheduler's deferred check; an idle unanswered query is not marked. */
export function issuesListRankRefreshTargets(
  event: DispatchEvent,
  changes: ReadonlySet<string> | undefined,
  blockers: readonly string[] | undefined
): RefreshTarget[] {
  const access = event.type === "project.access_changed";
  const write =
    event.type === "issue.updated" ||
    event.type === "issue.created" ||
    event.type === "issue.closed";
  if (!access && (!write || event.issue_key === null)) return [];
  const moved = (field: string) => changes === undefined || changes.has(field);
  return [
    {
      queryKey: ["issues-list-rank"],
      when: (data, query, client) => {
        if (data === undefined) return false;
        if (access) return !deferRankRefresh(query, client);
        const key = event.issue_key;
        if (key === null) return false;
        const answer = data as DeliveryRankRead;
        const scope = new Set(query.queryKey.slice(1));
        const done = new Set<string>();
        if ("order" in answer) {
          for (const entry of answer.order) {
            for (const input of entry.rank_inputs) scope.add(input);
            for (const boundary of entry.done_boundary) {
              scope.add(boundary);
              done.add(boundary);
            }
          }
        }
        if (moved("blocked_by") && blockers?.some((key) => scope.has(key)))
          return !deferRankRefresh(query, client);
        if (!scope.has(key)) return false;
        // A rank update cannot change a read that already holds it, unless other rank inputs moved.
        if (
          event.type === "issue.updated" &&
          changes?.has("rank") &&
          !changes.has("blocked_by") &&
          !changes.has("closed_at") &&
          !changes.has("status") &&
          typeof event.payload.rank === "string" &&
          answer.pageRanks?.[key] === event.payload.rank
        )
          return false;
        return (
          (moved("rank") ||
            moved("blocked_by") ||
            moved("closed_at") ||
            event.type === "issue.closed" ||
            (moved("status") &&
              (("status" in event.payload && event.payload.status === "done") || done.has(key)))) &&
          !deferRankRefresh(query, client)
        );
      },
    },
  ];
}
