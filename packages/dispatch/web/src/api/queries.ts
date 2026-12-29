import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";

import {
  hashKey,
  infiniteQueryOptions,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  type QueryState,
  queryOptions,
  replaceEqualDeep,
  skipToken,
} from "@tanstack/react-query";

import { beginInboxFetch, finishInboxFetch } from "../features/inbox/ask-thread-freshness";
import type { AdvancesListing, IssueListing } from "../features/project/issues-table-data";
import { compareTimestamps, isTimestamp } from "../lib/timestamps";

import {
  ApiError,
  api,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
} from "./client";
import { ISSUE_PAGE_ROWS } from "./issue-pages";
import { liveSocketFor } from "./live-socket";
import { anyPendingMutation, subscribeToPendingMutations } from "./pending-writes";
import { queryRetry } from "./query-client";
import type {
  ArtifactV2,
  DeliveryLiveView,
  InboxRow,
  IssueCheckResults,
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

export const goingCapabilityQuery = () =>
  queryOptions({
    queryKey: ["going-capability"],
    queryFn: () => api.getGoingCapability(),
    staleTime: 60_000,
  });

const inboxAnswerTimes = new WeakMap<InboxRow[], number>();
const inboxRowTimes = new WeakMap<InboxRow, number>();

export function inboxRowSnapshotAt(row: InboxRow): number | undefined {
  return inboxRowTimes.get(row);
}

function shareInboxRows(previous: InboxRow[] | undefined, incoming: InboxRow[]): InboxRow[] {
  const answeredAt = inboxAnswerTimes.get(incoming);
  if (previous === undefined) {
    if (answeredAt !== undefined) {
      for (const row of incoming) {
        if (!inboxRowTimes.has(row)) inboxRowTimes.set(row, answeredAt);
      }
    }
    return incoming;
  }
  if (previous === incoming) return incoming;
  let byId: Map<string, InboxRow> | undefined;
  let unchanged = previous.length === incoming.length;
  const rows = incoming.map((row, index) => {
    const atIndex = previous[index];
    let before: InboxRow | undefined = atIndex;
    if (atIndex?.id !== row.id) {
      byId ??= new Map(previous.map((item) => [item.id, item]));
      before = byId.get(row.id);
    }
    const shared = replaceEqualDeep(before, row);
    if (shared !== before) {
      const time = answeredAt ?? (before === undefined ? undefined : inboxRowTimes.get(before));
      if (time !== undefined) inboxRowTimes.set(shared, time);
    }
    unchanged &&= shared === atIndex;
    return shared;
  });
  return unchanged ? previous : rows;
}

export const inboxQuery = () =>
  queryOptions({
    queryKey: ["inbox"],
    queryFn: async ({ client }) => {
      const fetch = beginInboxFetch(client);
      let asks: InboxRow[] | undefined;
      try {
        asks = await api.getInbox();
        inboxAnswerTimes.set(asks, Date.now());
        return asks;
      } finally {
        finishInboxFetch(client, fetch, asks);
      }
    },
    refetchOnWindowFocus: false,
    meta: { refreshAfterSettle: true },
    structuralSharing: (previous, incoming) =>
      shareInboxRows(previous as InboxRow[] | undefined, incoming as InboxRow[]),
  });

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

export const issueQuery = (key: string | undefined, full = false) =>
  queryOptions({
    queryKey: full ? ["issue", key, "full"] : ["issue", key],
    queryFn: (): Promise<IssueDetails> => {
      if (key === undefined) throw new Error("An issue read needs the issue's key.");
      return api.getIssue(key, {
        ...(full ? {} : { artifacts: "documents", versions: "latest" }),
        referenced_by_count: "none",
      });
    },
    structuralSharing: (cached: unknown, next: unknown) =>
      olderIssue(next, cached) ? cached : replaceEqualDeep(cached, next),
  });

export const issueArtifactsQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["artifacts", key],
    queryFn: () => {
      if (key === undefined) throw new Error("An artifact list needs the issue's key.");
      return api.listArtifacts(key, { versions: "latest" });
    },
  });

export const issueCoverageQuery = (key: string, trees = true) =>
  queryOptions({
    queryKey: trees ? ["issue", key, "coverage"] : ["issue", key, "coverage", "plain"],
    queryFn: () => (trees ? api.getIssueCoverage(key) : api.getIssueCoverage(key, false)),
  });

const UNREAD_CI_FIRST_WAIT_MS = 30_000;
const UNREAD_CI_LONGEST_WAIT_MS = 5 * 60_000;

interface UnreadCIWait {
  readonly ms: number;
  readonly query: object;
  readonly reads: number;
  readonly since: number;
}

const unreadCIWaits = new WeakMap<object, UnreadCIWait>();

function rereadWhileCIUnread(query: {
  readonly observers: readonly object[];
  readonly state: Pick<
    QueryState<IssueCheckResults>,
    "data" | "dataUpdateCount" | "errorUpdateCount"
  >;
}): number | false {
  const { data, dataUpdateCount, errorUpdateCount } = query.state;
  const firstView = query.observers[0];
  if (firstView === undefined) return false;
  if (!(data?.checks ?? []).some(({ ci_unread }) => ci_unread)) {
    unreadCIWaits.delete(firstView);
    return false;
  }
  const reads = dataUpdateCount + errorUpdateCount;
  const held = unreadCIWaits.get(firstView);
  const last = held?.query === query ? held : undefined;
  if (last?.reads === reads) return last.ms;
  const since = Date.now();
  let ms = last?.ms ?? UNREAD_CI_FIRST_WAIT_MS;
  if (last !== undefined && since - last.since >= last.ms) {
    ms = Math.min(2 * last.ms, UNREAD_CI_LONGEST_WAIT_MS);
  }
  unreadCIWaits.set(firstView, { ms, query, reads, since });
  return ms;
}

export const issueResultsQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "results"],
    queryFn: () => api.getIssueResults(key),
    refetchInterval: rereadWhileCIUnread,
  });

export const standingResultsQuery = (key: string, trees: boolean) =>
  queryOptions({
    queryKey: ["issue", key, "results", "standing", trees],
    queryFn: () =>
      api.getIssueResults(
        key,
        trees ? { results: "standing" } : { results: "standing", comparisons: "none" },
        trees
      ),
    refetchInterval: rereadWhileCIUnread,
  });

export const checkHistoryQuery = (key: string, check: string) =>
  queryOptions({
    queryKey: ["issue", key, "results", "check", check],
    queryFn: () => api.getIssueResults(key, { check }),
    refetchInterval: rereadWhileCIUnread,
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

export const issueCommentsKey = (key: string) => ["comments", key] as const;

export const issueAsksQuery = (key: string) =>
  queryOptions({
    queryKey: ["asks", key],
    queryFn: () => api.listIssueAsks(key, "all"),
  });

export const issueOpenAsksQuery = (key: string) => ({
  queryKey: ["asks", key, "open"],
  queryFn: () => api.listIssueAsks(key, "open"),
});

export const issueDocumentAsksQuery = (key: string, document: string) => ({
  queryKey: ["asks", key, "document", document, "include-open"],
  queryFn: () => api.listIssueAsks(key, "all", document, true),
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

export const myRepliesCountQuery = () =>
  queryOptions({
    queryKey: [...myRepliesKey, "count"],
    queryFn: async () => (await api.listMyReplies({ kind: INBOX_THREAD_KINDS, limit: 1 })).total,
  });

export const myAsksKey = ["me", "asks"] as const;

export const asksWaitingCountQuery = () =>
  queryOptions({
    queryKey: [...myAsksKey, "waiting-count"],
    queryFn: async () => (await api.getAsksWaitingCount()).count,
  });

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
    queryFn: () => api.listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }),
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

export const agentMessageThreadQuery = (sessionId: string, messageId: string | undefined) =>
  queryOptions({
    enabled: messageId !== undefined,
    queryKey: [...agentMessagesQuery(sessionId).queryKey, "message", messageId],
    queryFn: () => api.getMessageThread(messageId ?? ""),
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

export const projectAccessQuery = (project: string) =>
  queryOptions({
    queryKey: ["project-access", project],
    queryFn: () => api.getProjectAccess(project),
  });

export const membersQuery = (limit: number, offset = 0) =>
  queryOptions({
    queryKey: ["members", limit, offset],
    queryFn: () => api.listMembers({ limit, offset }),
    retry: (count, error) =>
      !(error instanceof ApiError && error.status === 403) && queryRetry(count, error),
  });

export const meQuery = () =>
  queryOptions({
    queryKey: ["me"],
    queryFn: () => api.getMe(),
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

export const projectDefaultAssigneesQuery = () =>
  queryOptions({
    queryKey: ["project-default-assignees"],
    queryFn: () => api.listProjectDefaultAssignees(),
  });

export const projectLabelsQuery = (project: string) =>
  queryOptions({
    queryKey: ["project-labels", project] as const,
    queryFn: async () => (await api.getProjectLabels(project)).labels,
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

export function boardMovesSettled(context: QueryFunctionContext, project: string): Promise<void> {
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
  refetchOnReconnect: false,
} as const;

const GITHUB_REVALIDATION_HEADERS = { "Cache-Control": "no-cache" } as const;
const MAX_PENDING_GITHUB_CHECKS = 1_024;

interface PendingGitHubChecks {
  requested: number;
  answered: number;
}

const pendingGitHubChecks = new WeakMap<QueryClient, Map<string, PendingGitHubChecks>>();

/** Records the event and tells its batch whether a successful read has answered it. */
export function markGitHubChecksForRevalidation(
  client: QueryClient,
  queryKey: QueryKey
): () => boolean {
  let pending = pendingGitHubChecks.get(client);
  if (pending === undefined) {
    pending = new Map();
    pendingGitHubChecks.set(client, pending);
  }
  // Keep the mark even if the checks query has no observer and leaves the cache.
  const key = hashKey(queryKey);
  const mark = pending.get(key) ?? { requested: 0, answered: 0 };
  const requested = ++mark.requested;
  pending.delete(key);
  pending.set(key, mark);
  if (pending.size > MAX_PENDING_GITHUB_CHECKS) {
    const oldest = pending.keys().next();
    if (!oldest.done) pending.delete(oldest.value);
  }
  return () => mark.answered < requested;
}

export async function withGitHubChecksRevalidation<T>(
  context: QueryFunctionContext,
  read: (headers?: Readonly<Record<string, string>>) => Promise<T>
): Promise<T> {
  const pending = pendingGitHubChecks.get(context.client);
  if (pending === undefined) return read();
  const key = hashKey(context.queryKey);
  const mark = pending.get(key);
  if (mark === undefined) return read();

  const requested = mark.requested;
  const answer = await read(GITHUB_REVALIDATION_HEADERS);
  if (!context.signal.aborted) {
    mark.answered = Math.max(mark.answered, requested);
    // A newer event can arrive while the lists are being read. Leave its mark in place.
    if (mark.requested === requested && pending.get(key) === mark) pending.delete(key);
  }
  return answer;
}

export function githubQueryNeedsRevalidation({ client, queryKey }: QueryFunctionContext): boolean {
  return client.getQueryState(queryKey)?.isInvalidated === true;
}

export function readGitHubQuery(
  context: QueryFunctionContext,
  path: string,
  headers?: Readonly<Record<string, string>>
): Promise<Response> {
  if (githubQueryNeedsRevalidation(context)) {
    return api.githubRest(path, { headers: { ...headers, ...GITHUB_REVALIDATION_HEADERS } });
  }
  return headers === undefined ? api.githubRest(path) : api.githubRest(path, { headers });
}

interface DeliveryLiveBodies {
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

export async function listAllProjectDocuments(
  project: string,
  includeDeleted = false
): Promise<ArtifactV2[]> {
  const documents: ArtifactV2[] = [];
  let offset = 0;
  for (;;) {
    const page = await api.listProjectArtifacts(project, {
      issue: "none",
      ...(includeDeleted ? { include_deleted: true } : {}),
      limit: 200,
      offset,
    });
    const rows = page.items ?? [];
    documents.push(...rows);
    const next = nextOffsetPage({ offset: page.offset, rows, total: page.total });
    if (next === undefined || rows.length === 0) return documents;
    offset = next;
  }
}

export const projectDocumentsQuery = (project: string) =>
  queryOptions({
    queryKey: ["project", project, "artifacts"],
    queryFn: () => listAllProjectDocuments(project),
  });

export const legionDaemonQuery = (project: string) =>
  queryOptions({
    queryKey: ["legion-daemon", project],
    queryFn: () => api.getLegionDaemon(project),
  });
