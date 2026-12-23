import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";

import {
  hashKey,
  infiniteQueryOptions,
  keepPreviousData,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  queryOptions,
  replaceEqualDeep,
  skipToken,
} from "@tanstack/react-query";

import { beginInboxFetch, finishInboxFetch } from "../features/inbox/ask-thread-freshness";
import {
  INBOX_WAITING_ON_ME,
  inboxAsksOf,
  inboxThreadsOf,
  readsOnePerson,
  withoutAsks,
} from "../features/inbox/one-read";
import type { AdvancesListing, IssueListing } from "../features/project/issues-table-data";
import { compareTimestamps, isTimestamp } from "../lib/timestamps";

import {
  api,
  apiErrorCodeIn,
  isFinalGitHubProxyError,
  type MyInboxRead,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
} from "./client";
import { ISSUE_PAGE_ROWS } from "./issue-pages";
import { liveSocketFor } from "./live-socket";
import { anyPendingMutation, subscribeToPendingMutations } from "./pending-writes";
import { APP_QUERY_DEFAULTS } from "./query-client";
import type {
  DeliveryLiveView,
  DeliveryLiveWindow,
  DeliveryTimelineWithMeasures,
  InboxRow,
  IssueDetails,
  LegionIssueResponse,
  MyAgreementRow,
  MyAgreementsResponse,
  MyRepliesResponse,
  ReferenceTarget,
} from "./types";

export const whoAmIQuery = () =>
  queryOptions({
    queryKey: ["whoami"],
    queryFn: () => api.whoAmI(),
  });

export const myInboxKey = ["me-inbox"] as const;

export const myInboxCountQuery = () =>
  queryOptions({
    queryKey: [...myInboxKey, "count"],
    queryFn: async () => (await api.getMyInbox({ shape: "counts" })).answer.counts,
    // TanStack fetches on focus for `true` only where the query is stale, which this one never is.
    refetchOnWindowFocus: (query) =>
      query.isStaleByTime(APP_QUERY_DEFAULTS.staleTime) ? "always" : false,
    staleTime: Number.POSITIVE_INFINITY,
  });

/** The reads of the one Inbox read one turn of the event loop asks for, not sent yet: the asks'
 *  and the threads' halves of a list (`inboxQuery`, `inboxThreadsQuery`) start their fetches in
 *  the same commit, and are answered by one request. */
interface PendingInboxReads {
  readonly callers: {
    readonly waitingOn: string | undefined;
    readonly settle: (read: Promise<MyInboxRead>) => void;
  }[];
}

const pendingInboxReads = new WeakMap<QueryClient, PendingInboxReads>();

/** The refusal of a read naming a person nobody has signed in with (`readMyInbox`). */
const UNKNOWN_PERSON: ReadonlySet<string> = new Set(["ASSIGNEE_NOT_ALLOWED"]);

/**
 * One read of the one Inbox read for each `waitingOn` the reads asked for in this turn of the
 * event loop, sent once the turn ends: so the list's two halves, which fetch together, send one
 * request, and a half fetched alone - a write's refresh of its own key - sends one of its own,
 * read after that write. A threads half names no `waitingOn` (the threads and the
 * counts are always the reader's own) and takes whichever read the turn sends, the reader's own
 * where none other is asked for. A person nobody has signed in with (400
 * `ASSIGNEE_NOT_ALLOWED`: an address naming somebody the people list does not hold) waits on
 * nothing, so their read answers no asks, with the reader's own threads and counts. Each
 * answer's counts are written to the count read (`myInboxCountQuery`), so the Inbox number moves
 * with the list, unless the count read changed after the request left - a write's own optimistic
 * count, or a newer read - which is newer than what the answer knows.
 */
function readMyInbox(client: QueryClient, waitingOn?: string): Promise<MyInboxRead> {
  let pending = pendingInboxReads.get(client);
  if (pending === undefined) {
    const batch: PendingInboxReads = { callers: [] };
    pendingInboxReads.set(client, batch);
    queueMicrotask(() => {
      pendingInboxReads.delete(client);
      const reads = new Map<string, Promise<MyInboxRead>>();
      const readOf = (who: string): Promise<MyInboxRead> => {
        const started = reads.get(who);
        if (started !== undefined) return started;
        const countKey = myInboxCountQuery().queryKey;
        const sentAt = Date.now();
        const sent = api
          .getMyInbox(who === INBOX_WAITING_ON_ME ? {} : { waiting_on: who })
          .then((answered) => {
            if ((client.getQueryState(countKey)?.dataUpdatedAt ?? 0) <= sentAt) {
              client.setQueryData(countKey, answered.answer.counts);
            }
            return answered;
          });
        const read = readsOnePerson(who)
          ? sent.catch((error: unknown) => {
              if (!apiErrorCodeIn(error, UNKNOWN_PERSON)) throw error;
              return readOf(INBOX_WAITING_ON_ME).then(withoutAsks);
            })
          : sent;
        reads.set(who, read);
        return read;
      };
      // A threads half takes the first read an asks half asks for, or the reader's own.
      const anyWho = batch.callers.find(({ waitingOn: who }) => who !== undefined)?.waitingOn;
      for (const { settle, waitingOn: who } of batch.callers) {
        settle(readOf(who ?? anyWho ?? INBOX_WAITING_ON_ME));
      }
    });
    pending = batch;
  }
  const { callers } = pending;
  return new Promise((resolve, reject) => {
    callers.push({ settle: (read) => read.then(resolve, reject), waitingOn });
  });
}

/** The prefix of the Inbox's asks, one read for each `waiting_on` the page has drawn: a write
 *  that moves an ask edits every one of them, and a refresh of the prefix reads each again. The
 *  reader's own list is the prefix itself. */
export const inboxKey = ["inbox"] as const;

/** The asks the Inbox lists for `waitingOn` (`inboxWaitingOn`: `me` by default, one person, or
 *  `anyone`), each with its thread, from the one read (`readMyInbox`). The reader's own list keeps
 *  the key `["inbox"]` the Inbox's one list always had, and another `waiting_on` reads under
 *  `["inbox", waitingOn]`. The Inbox page and its drawer read it, and nothing else does: a surface
 *  that counts asks reads a count read. */
export const inboxQuery = (waitingOn: string = INBOX_WAITING_ON_ME) =>
  queryOptions({
    queryKey: waitingOn === INBOX_WAITING_ON_ME ? inboxKey : [...inboxKey, waitingOn],
    queryFn: async ({ client }) => {
      const fetch = beginInboxFetch(client);
      let asks: InboxRow[] | undefined;
      try {
        asks = inboxAsksOf((await readMyInbox(client, waitingOn)).answer);
        return asks;
      } finally {
        finishInboxFetch(client, fetch, asks);
      }
    },
    refetchOnWindowFocus: false,
    meta: { inboxListHalf: true },
  });

export function inboxAsksKeys(client: QueryClient): QueryKey[] {
  const own = inboxQuery().queryKey;
  const keys = new Map<string, QueryKey>([[hashKey(own), own]]);
  for (const query of client.getQueryCache().findAll({ queryKey: inboxKey })) {
    keys.set(query.queryHash, query.queryKey);
  }
  return [...keys.values()];
}

export const userStateQuery = () =>
  queryOptions({
    queryKey: ["user-state"],
    queryFn: () => api.getMyState(),
  });

function olderIssue(next: unknown, cached: unknown): boolean {
  const at = (issue: unknown) =>
    typeof issue === "object" && issue !== null ? Reflect.get(issue, "updated_at") : undefined;
  const nextAt = at(next);
  const cachedAt = at(cached);
  return (
    typeof nextAt === "string" &&
    typeof cachedAt === "string" &&
    isTimestamp(nextAt) &&
    isTimestamp(cachedAt) &&
    compareTimestamps(nextAt, cachedAt) < 0
  );
}

export const issueQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["issue", key],
    queryFn: (): Promise<IssueDetails> => {
      if (key === undefined) throw new Error("An issue read needs the issue's key.");
      return api.getIssue(key);
    },
    structuralSharing: (cached: unknown, next: unknown) =>
      olderIssue(next, cached) ? cached : replaceEqualDeep(cached, next),
  });

export const issueCoverageQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "coverage"],
    queryFn: () => api.getIssueCoverage(key),
  });

export const issueResultsQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "results"],
    queryFn: () => api.getIssueResults(key),
  });

export const issueCollaboratorsQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["issue", key, "collaborators"],
    queryFn: () => {
      if (key === undefined) throw new Error("A collaborators read needs the issue's key.");
      return api.getIssueCollaborators(key);
    },
  });

export const issueStepsQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "steps"],
    queryFn: () => api.listSteps(key),
  });

export const issueAsksQuery = (key: string) =>
  queryOptions({
    queryKey: ["asks", key],
    queryFn: () => api.listIssueAsks(key, "all"),
  });

export const handoffsQuery = (key: string) =>
  queryOptions({
    queryKey: ["handoffs", key],
    queryFn: () => api.listHandoffs(key),
  });

export const artifactBlocksQuery = (id: string) =>
  queryOptions({
    queryKey: ["artifact", id, "blocks"],
    queryFn: () => api.getArtifactBlocks(id),
  });

function referenceTargetBatches(named: readonly string[]): string[][] {
  const batches: string[][] = [];
  let batch: string[] = [];
  let written = 0;
  for (const ref of named) {
    const length = new URLSearchParams({ ref }).toString().length;
    const full =
      batch.length === REFERENCE_TARGETS_MAX ||
      written + 1 + length > REFERENCE_TARGETS_MAX_QUERY_CHARS;
    if (full && batch.length > 0) {
      batches.push(batch);
      batch = [];
      written = 0;
    }
    written += (batch.length > 0 ? 1 : 0) + length;
    batch.push(ref);
  }
  if (batch.length > 0) batches.push(batch);
  return batches;
}

export interface ReferenceTargetsAnswer {
  readonly targets: readonly ReferenceTarget[];
}

export const referenceTargetsQuery = (refs: readonly string[]) => {
  const named = [...new Set(refs)].sort();
  return queryOptions({
    enabled: named.length > 0,
    queryKey: ["reference-targets", named],
    queryFn: async (): Promise<ReferenceTargetsAnswer> => {
      const answers = await Promise.all(
        referenceTargetBatches(named).map((batch) => api.getReferenceTargets(batch))
      );
      return { targets: answers.flatMap((answer) => answer.targets ?? []) };
    },
  });
};

export const userAgentStateQuery = () =>
  queryOptions({
    queryKey: ["user-agent-state"],
    queryFn: () => api.getMyAgentState(),
  });

export const myRepliesKey = ["me", "replies"] as const;

export const askThreadQuery = (threadId: string) =>
  queryOptions({
    queryKey: ["ask-thread", threadId],
    queryFn: () => api.getAsk(threadId),
    staleTime: Number.POSITIVE_INFINITY,
  });

export const myAsksKey = ["me", "asks"] as const;

export const projectAsksWaitingCountQuery = (project: string) =>
  queryOptions({
    queryKey: [...myAsksKey, "waiting-count", project],
    queryFn: async () => (await api.getProjectAsksWaitingCount(project)).count,
  });

export const sessionAskCountsQuery = () =>
  queryOptions({
    queryKey: [...myAsksKey, "by-session"],
    queryFn: async () => (await api.getSessionAskCounts()).sessions ?? [],
  });

export const inboxThreadsKey = [...myRepliesKey, "inbox"] as const;

export const inboxThreadsQuery = () =>
  queryOptions({
    queryKey: [...inboxThreadsKey, "inbox"],
    queryFn: async ({ client }) => inboxThreadsOf(await readMyInbox(client)),
    refetchOnWindowFocus: false,
    meta: { inboxListHalf: true },
  });

export const dismissedThreadsQuery = () =>
  infiniteQueryOptions({
    queryKey: [...inboxThreadsKey, "dismissed"],
    queryFn: ({ pageParam }) =>
      api.listMyReplies({
        kind: INBOX_THREAD_KINDS,
        state: "dismissed",
        ...(pageParam === undefined ? {} : { cursor: pageParam }),
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last: MyRepliesResponse) => last.next_cursor,
  });

export const myRepliesOwnerQuery = (
  owner: { readonly issue: string } | { readonly artifact: string }
) =>
  queryOptions({
    queryKey: [...myRepliesKey, owner],
    queryFn: () => api.listMyReplies({ ...owner, limit: 200 }),
  });

export const agentMessagesQuery = (sessionId: string) =>
  queryOptions({
    queryKey: ["agents", sessionId, "messages"],
    queryFn: () => api.listAgentMessages(sessionId),
  });

export const broadcastQuery = (id: string) =>
  queryOptions({
    queryKey: ["broadcast", id],
    queryFn: () => api.getBroadcast(id),
  });

export const projectsQuery = () =>
  queryOptions({
    queryKey: ["projects"],
    queryFn: () => api.listProjects(),
  });

export const newIssueSettingsQuery = () =>
  queryOptions({
    queryKey: ["new-issue-settings"],
    queryFn: () => api.getNewIssueSettings(),
  });

export const usersQuery = () =>
  queryOptions({
    queryKey: ["users"],
    queryFn: () => api.listUsers(),
    staleTime: Number.POSITIVE_INFINITY,
  });

export const architectureSourcesQuery = () =>
  queryOptions({
    queryKey: ["architecture-sources"],
    queryFn: () => api.listArchitectureSources(),
  });

export const projectArchitectureSourcesQuery = (project: string) =>
  queryOptions({
    queryKey: ["architecture-sources", project],
    queryFn: () => api.listProjectArchitectureSources(project),
  });

const PROJECT_FLOW_POLL_MS = 60_000;

const DAY_MS = 24 * 60 * 60 * 1000;

export const projectDeliveryQuery = (project: string, window: DeliveryLiveWindow) =>
  queryOptions({
    queryKey: ["project-flow", project, "delivery", window],
    queryFn: () => {
      if ("from" in window) return api.getProjectDelivery(project, window);
      const to = Date.now();
      return api.getProjectDelivery(project, {
        from: new Date(to - window.preset * DAY_MS).toISOString(),
        to: new Date(to).toISOString(),
      });
    },
    refetchInterval: PROJECT_FLOW_POLL_MS,
  });

export const projectPipelineQuery = (project: string) =>
  queryOptions({
    queryKey: ["project-flow", project, "pipeline"],
    queryFn: () => api.getProjectPipeline(project),
    refetchInterval: PROJECT_FLOW_POLL_MS,
  });

export const projectDefaultAssigneesQuery = () =>
  queryOptions({
    queryKey: ["project-default-assignees"],
    queryFn: () => api.listProjectDefaultAssignees(),
  });

export const boardMoveMutationKey = (project: string): readonly unknown[] => [
  "board-move",
  project,
];

export function projectIssuesQueryKey(
  project: string,
  labels: readonly string[]
): readonly unknown[] {
  return labels.length === 0
    ? ["issues", "project", project]
    : ["issues", "project", project, "labels", labels];
}

export const projectIssuesQuery = (project: string, labels: readonly string[], open = false) =>
  queryOptions({
    queryKey: [...projectIssuesQueryKey(project, labels), ...(open ? ["open"] : [])],
    queryFn: async (context) => {
      await boardMovesSettled(context, project);
      return api.listIssues({
        project,
        ...(labels.length ? { label: [...labels] } : {}),
        ...(open ? { open: true } : {}),
      });
    },
  });

function boardMovesSettled(context: QueryFunctionContext, project: string): Promise<void> {
  const { client } = context;
  const filters = { mutationKey: boardMoveMutationKey(project) };
  if (!anyPendingMutation(client, filters)) {
    return Promise.resolve();
  }
  const { signal } = context;
  const settled = Promise.withResolvers<void>();
  const stop = () => {
    unsubscribe();
    signal.removeEventListener("abort", abort);
  };
  const abort = () => {
    stop();
    settled.reject(signal.reason);
  };
  const unsubscribe = subscribeToPendingMutations(client, filters, () => {
    if (!anyPendingMutation(client, filters)) {
      stop();
      settled.resolve();
    }
  });
  signal.addEventListener("abort", abort);
  return settled.promise;
}

const advancesIssuesParams = (listing: AdvancesListing, open = false) => ({
  advances: [listing.advances],
  ...(listing.own ? { own: true } : {}),
  ...(listing.statuses === undefined ? {} : { status: [...listing.statuses] }),
  ...(listing.moved ? { moved: true } : {}),
  ...(open ? { open: true } : {}),
});

export const advancesIssuesQuery = (listing: AdvancesListing, open = false) =>
  queryOptions({
    queryKey: [
      "issues",
      "advances",
      listing.advances,
      ...(listing.own ? ["own"] : []),
      ...(listing.statuses === undefined ? [] : ["status", ...listing.statuses]),
      ...(listing.moved ? ["moved"] : []),
      ...(open ? ["open"] : []),
    ] as unknown[],
    queryFn: () => api.listIssues(advancesIssuesParams(listing, open)),
  });

const advancesIssuePage = (listing: AdvancesListing, open: boolean) =>
  api.listIssuePage({ ...advancesIssuesParams(listing, open), limit: ISSUE_PAGE_ROWS, offset: 0 });

export const everyAdvancesIssue = (listing: AdvancesListing) =>
  api.listIssues(advancesIssuesParams(listing));

export const issueListingQuery = (listing: IssueListing, open = false) =>
  "project" in listing
    ? projectIssuesQuery(listing.project, [], open)
    : advancesIssuesQuery(listing, open);

export const listingFirstPageQuery = (listing: IssueListing, open = false) =>
  infiniteQueryOptions({
    queryKey: [...issueListingQuery(listing, open).queryKey, "pages"],
    queryFn: "project" in listing ? skipToken : () => advancesIssuePage(listing, open),
    initialPageParam: 0,
    getNextPageParam: (): number | undefined => undefined,
  });

export const prioritiesQuery = (projects: readonly string[] = []) =>
  queryOptions({
    queryKey: ["priorities", "full", ...projects],
    queryFn: () => api.listPriorities(projects.length ? { project: [...projects] } : {}),
  });

export const prioritySummaryQuery = (projects: readonly string[] = []) =>
  queryOptions({
    queryKey: ["priorities", "summary", ...projects],
    queryFn: () =>
      api.listPriorities({ summary: true, ...(projects.length ? { project: [...projects] } : {}) }),
  });

export const priorityHistoryQuery = (id: string) =>
  queryOptions({
    queryKey: ["priorities", "history", id],
    queryFn: () => api.getPriorityHistory(id),
  });

const LIVE = {
  gcTime: 0,
  meta: { live: true },
  refetchOnReconnect: false,
  refetchOnWindowFocus: false,
  staleTime: Number.POSITIVE_INFINITY,
} as const;

const GITHUB = {
  meta: { github: true },
  refetchInterval: (query: { readonly state: { readonly error: unknown } }) =>
    isFinalGitHubProxyError(query.state.error) ? false : 30_000,
} as const;

interface DeliveryLiveBodies {
  readonly timeline: DeliveryTimelineWithMeasures;
  readonly legion_issue: LegionIssueResponse;
}

function subscribeLive<K extends keyof DeliveryLiveBodies>(
  context: QueryFunctionContext,
  view: DeliveryLiveView & { readonly kind: K }
): Promise<DeliveryLiveBodies[K]> {
  return liveSocketFor(context.client).subscribe(context.queryKey, view) as Promise<
    DeliveryLiveBodies[K]
  >;
}

export { GITHUB, LIVE, subscribeLive };

export const deliveryTimelineQuery = (view: DeliveryLiveView & { kind: "timeline" }) =>
  queryOptions({
    ...LIVE,
    placeholderData: keepPreviousData,
    queryKey: ["delivery", "timeline", view],
    queryFn: (context) => subscribeLive(context, view),
  });

export const deliveryRunQuery = (id: number) =>
  queryOptions({
    queryKey: ["delivery", "run", id],
    queryFn: () => api.getDeliveryRun(id),
  });

export const deliverySettingsQuery = () =>
  queryOptions({
    queryKey: ["delivery-settings"],
    queryFn: () => api.getDeliverySettings(),
  });

export const nextOffsetPage = (last: {
  offset: number;
  rows?: readonly unknown[] | null;
  total: number;
}): number | undefined => {
  const read = last.offset + (last.rows ?? []).length;
  return read < last.total ? read : undefined;
};

const MY_ANSWERS_PAGE = 50;
export const myAnswersQuery = () =>
  infiniteQueryOptions({
    getNextPageParam: nextOffsetPage,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => api.listMyAnswers({ limit: MY_ANSWERS_PAGE, offset: pageParam }),
    queryKey: ["me", "answers"],
  });

export const myAgreementsKey = ["me", "agreements"] as const;

export const MY_AGREEMENTS_PAGE = 200;
export const myAgreementsQuery = (askIds: readonly string[]) =>
  queryOptions({
    queryKey: [...myAgreementsKey, askIds],
    queryFn: async (): Promise<MyAgreementsResponse> => {
      const ask = askIds.join(",");
      const rows: MyAgreementRow[] = [];
      let page = await api.listMyAgreements({ ask, limit: MY_AGREEMENTS_PAGE, offset: 0 });
      for (;;) {
        const pageRows = page.rows ?? [];
        rows.push(...pageRows);
        const next = nextOffsetPage(page);
        if (next === undefined || pageRows.length === 0) {
          return { limit: MY_AGREEMENTS_PAGE, offset: 0, rows, total: rows.length };
        }
        page = await api.listMyAgreements({ ask, limit: MY_AGREEMENTS_PAGE, offset: next });
      }
    },
  });

export const legionDaemonQuery = (project: string) =>
  queryOptions({
    queryKey: ["legion-daemon", project],
    queryFn: () => api.getLegionDaemon(project),
  });
