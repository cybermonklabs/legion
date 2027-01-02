import type {
  AuthenticatedUser,
  DeliveryLiveView,
  InboxRow,
  IssueCheckResults,
  IssueDetails,
  LegionIssueResponse,
  MyAgreementRow,
  MyAgreementsResponse,
  MyAnswerRow,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
  ReferenceTarget,
} from "@legion/contracts";
import { INBOX_DISMISSED_PAGE, INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type {
  ArtifactV2,
  MyThreadsV2,
  PageOfArtifactV2,
  PageOfMyAnswerRow,
  PrioritiesV2,
  PriorityAct,
  PriorityRow,
} from "@legion/contracts/dispatch-api-v2";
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
import type { AdvancesListing, IssueListing } from "../features/project/issues-table-data";
import { compareTimestamps, isTimestamp } from "../lib/timestamps";
import { beginInboxFetch, finishInboxFetch } from "./ask-thread-freshness";
import {
  ApiError,
  api,
  apiErrorCodeIn,
  isFinalGitHubProxyError,
  isReadRefusal,
  type MyInboxRead,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
} from "./client";
import { noteDispatchTime } from "./dispatch-clock";
import {
  INBOX_WAITING_ON_ME,
  inboxAsksOf,
  inboxThreadsOf,
  readsOnePerson,
  withoutAsks,
} from "./inbox-one-read";
import { everyIssue, ISSUE_PAGE_ROWS } from "./issue-pages";
import { ASK_THREAD_KEY } from "./item-refusals";
import { liveSocketFor } from "./live-socket";
import { anyPendingMutation, subscribeToPendingMutations } from "./pending-writes";
import { APP_QUERY_DEFAULTS, queryRetry } from "./query-client";
import { type ReadContext, readContext, readingAs, sameRead, sharedRead } from "./read-purpose";
import type { ShownArtifact } from "./read-shapes";
import { WALKS, wholeList } from "./whole-list";

/** The signed-in person: whoami's answer without the event head, which moves with every event. */
export type SignedInUser = Omit<AuthenticatedUser, "event_head">;

// One function for every observer, so a refetch that moves only the event head selects the same
// person and redraws no observer.
function signedInUser({ event_head: _eventHead, ...user }: AuthenticatedUser): SignedInUser {
  return user;
}

export const whoAmIQuery = () =>
  queryOptions({
    queryKey: ["whoami"],
    queryFn: ({ signal }) => api.whoAmI(signal),
    select: signedInUser,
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

export const myInboxKey = ["me-inbox"] as const;

export function hasActiveInboxList(client: QueryClient): boolean {
  return client
    .getQueryCache()
    .getAll()
    .some((query) => query.meta?.inboxListHalf === true && query.isActive());
}

export const myInboxCountQuery = (client?: QueryClient) =>
  queryOptions({
    queryKey: [...myInboxKey, "count"],
    queryFn: async () => (await api.getMyInbox({ shape: "counts" })).answer.counts,
    refetchOnWindowFocus: (query) =>
      (client === undefined || !hasActiveInboxList(client)) &&
      query.isStaleByTime(APP_QUERY_DEFAULTS.staleTime)
        ? "always"
        : false,
    staleTime: Number.POSITIVE_INFINITY,
  });

interface PendingInboxReads {
  readonly callers: {
    readonly context: ReadContext;
    readonly waitingOn: string | undefined;
    readonly settle: (read: Promise<MyInboxRead>) => void;
  }[];
}

const pendingInboxReads = new WeakMap<QueryClient, PendingInboxReads>();

const UNKNOWN_PERSON: ReadonlySet<string> = new Set(["ASSIGNEE_NOT_ALLOWED"]);

function readMyInbox(client: QueryClient, waitingOn?: string): Promise<MyInboxRead> {
  let pending = pendingInboxReads.get(client);
  if (pending === undefined) {
    const batch: PendingInboxReads = { callers: [] };
    pendingInboxReads.set(client, batch);
    queueMicrotask(() => {
      pendingInboxReads.delete(client);
      const anyWho = batch.callers.find(({ waitingOn }) => waitingOn !== undefined)?.waitingOn;
      const whoOf = (caller: { readonly waitingOn: string | undefined }) =>
        caller.waitingOn ?? anyWho ?? INBOX_WAITING_ON_ME;
      const reads = new Map<string, Promise<MyInboxRead>>();
      const readOf = (who: string, instead?: ReadContext): Promise<MyInboxRead> => {
        const started = reads.get(who);
        if (started !== undefined) return started;
        const asking = batch.callers.filter((caller) => whoOf(caller) === who);
        const context = instead ?? sharedRead(asking.map((caller) => caller.context));
        const countKey = myInboxCountQuery().queryKey;
        const sentAt = Date.now();
        const sent = readingAs(context, () =>
          api.getMyInbox(who === INBOX_WAITING_ON_ME ? {} : { waiting_on: who })
        ).then((answered) => {
          if ((client.getQueryState(countKey)?.dataUpdatedAt ?? 0) <= sentAt) {
            client.setQueryData(countKey, answered.answer.counts);
          }
          return answered;
        });
        const read = readsOnePerson(who)
          ? sent.catch((error: unknown) => {
              if (!apiErrorCodeIn(error, UNKNOWN_PERSON)) throw error;
              return readOf(INBOX_WAITING_ON_ME, context).then(withoutAsks);
            })
          : sent;
        reads.set(who, read);
        return read;
      };
      for (const caller of batch.callers) caller.settle(readOf(whoOf(caller)));
    });
    pending = batch;
  }
  const { callers } = pending;
  const context = readContext();
  return new Promise((resolve, reject) => {
    callers.push({ context, settle: (read) => read.then(resolve, reject), waitingOn });
  });
}

export const inboxKey = ["inbox"] as const;

export const inboxQuery = (waitingOn: string = INBOX_WAITING_ON_ME) =>
  queryOptions({
    queryKey: waitingOn === INBOX_WAITING_ON_ME ? inboxKey : [...inboxKey, waitingOn],
    queryFn: async ({ client }) => {
      const fetch = beginInboxFetch(client);
      let asks: InboxRow[] | undefined;
      try {
        asks = inboxAsksOf((await readMyInbox(client, waitingOn)).answer);
        inboxAnswerTimes.set(asks, Date.now());
        return asks;
      } finally {
        finishInboxFetch(client, fetch, asks);
      }
    },
    refetchOnWindowFocus: false,
    meta: { inboxListHalf: true, refreshAfterSettle: true },
    structuralSharing: (previous, incoming) =>
      shareInboxRows(previous as InboxRow[] | undefined, incoming as InboxRow[]),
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

function refusedJustNow({
  state,
}: {
  readonly state: Pick<QueryState, "error" | "errorUpdatedAt">;
}): boolean {
  return (
    isReadRefusal(state.error) && Date.now() - state.errorUpdatedAt < APP_QUERY_DEFAULTS.staleTime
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
    // A refusal is the server's answer: the issue page leaves the issue at the first one
    // (`hasNothingToShow` in features/issue/IssuePage.tsx). A retry of a background read waits for
    // a start from the background budget, behind the retries of every other refused read, so after
    // a loss of access it would keep the issue on screen for many seconds.
    retry: (count, error) => !isReadRefusal(error) && queryRetry(count, error),
    retryOnMount: (query) => !refusedJustNow(query),
  });

export function heldIssueQuery(client: QueryClient, key: string | undefined) {
  if (key === undefined) return issueQuery(key);
  const whole = client.getQueryState<IssueDetails>(issueQuery(key, true).queryKey);
  const narrow = client.getQueryState<IssueDetails>(issueQuery(key).queryKey);
  if (whole?.data === undefined) return issueQuery(key);
  if (narrow?.data === undefined) return issueQuery(key, true);
  const told =
    isTimestamp(whole.data.updated_at) && isTimestamp(narrow.data.updated_at)
      ? compareTimestamps(whole.data.updated_at, narrow.data.updated_at)
      : 0;
  if (told !== 0) return issueQuery(key, told > 0);
  return issueQuery(key, whole.dataUpdatedAt >= narrow.dataUpdatedAt);
}

export function issueQueryToFetch(client: QueryClient, key: string | undefined) {
  const pending = [issueQuery(key, true), issueQuery(key)].find(({ queryKey }) => {
    const status = client.getQueryState(queryKey)?.fetchStatus;
    return status === "fetching" || status === "paused";
  });
  return pending ?? heldIssueQuery(client, key);
}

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
    meta: { discardOnAccessRefusal: true },
  });

export const issueTimelineQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "timeline"],
    queryFn: async () => {
      const read = await api.getIssueTimeline(key);
      const asOf = Date.parse(read.as_of);
      if (Number.isFinite(asOf)) noteDispatchTime(asOf);
      return read;
    },
    meta: { discardOnAccessRefusal: true },
  });

export const issueMilestonesQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "milestones"],
    queryFn: () => api.getIssueMilestones(key),
    meta: { discardOnAccessRefusal: true },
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

export const handoffQuery = (id: string) =>
  queryOptions({
    queryKey: ["handoff", id],
    queryFn: () => api.getHandoff(id),
    staleTime: Number.POSITIVE_INFINITY,
  });

export const artifactBlocksQuery = (id: string) =>
  queryOptions({
    queryKey: ["artifact", id, "blocks"],
    queryFn: () => api.getArtifactBlocks(id),
  });

export const artifactReviewsQuery = (id: string) =>
  queryOptions({
    queryKey: ["artifact-reviews", id],
    queryFn: () => api.listArtifactReviews(id),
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

export const artifactQueryOptions = (artifactId: string) =>
  queryOptions({
    queryFn: () => api.getArtifactWithVersions(artifactId),
    queryKey: ["artifact", artifactId],
  });

export const artifactRowQuery = (artifactId: string) =>
  queryOptions({
    queryFn: (): Promise<ShownArtifact> => api.getArtifact(artifactId),
    queryKey: ["artifact", artifactId, "row"],
  });

export const askThreadQuery = (threadId: string) =>
  queryOptions({
    queryKey: [ASK_THREAD_KEY, threadId],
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

const doneLabelKey = (labels: readonly string[]) =>
  labels.length === 0 ? [] : [{ label: labels }];

export function dismissedPageOf(page: MyThreadsV2): MyRepliesResponse {
  const rows: MyReplyRow[] = page.items ?? [];
  const last = rows.at(-1);
  const full =
    last !== undefined && rows.length === page.limit && typeof last.dismissed_at === "string";
  return {
    as_of: page.as_of,
    limit: page.limit,
    offset: page.offset,
    rows,
    total: page.total ?? rows.length,
    ...(full ? { next_cursor: `${last.dismissed_at},${last.thread_id}` } : {}),
  };
}

export const dismissedThreadsQuery = (labels: readonly string[] = []) =>
  infiniteQueryOptions({
    queryKey: [...inboxThreadsKey, "dismissed", ...doneLabelKey(labels)],
    queryFn: async ({ pageParam, signal }) =>
      dismissedPageOf(
        await api.listMyThreadsV2(
          {
            kind: [...INBOX_THREAD_KINDS],
            limit: INBOX_DISMISSED_PAGE,
            state: "dismissed",
            ...(labels.length === 0 ? {} : { label: [...labels] }),
            ...(pageParam === undefined ? {} : { before: pageParam }),
          },
          signal
        )
      ),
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
      const same = sameRead();
      await boardMovesSettled(context, project);
      return same(() =>
        api.listIssues({
          project,
          ...(labels.length ? { label: [...labels] } : {}),
          ...(open ? { open: true } : {}),
        })
      );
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

export function everyAdvancesIssue(listing: AdvancesListing, open = false) {
  const params = advancesIssuesParams(listing, open);
  if (
    listing.advances === "none" ||
    listing.advances === "any" ||
    listing.own ||
    listing.statuses?.length ||
    listing.moved
  ) {
    return api.listIssues(params);
  }
  return everyIssue((page) => api.listIssuePage({ ...params, ...page }));
}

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
    queryFn: () => everyAdvancesIssue(listing, open),
  });

const advancesIssuePage = (listing: AdvancesListing, open: boolean) =>
  api.listIssuePage({ ...advancesIssuesParams(listing, open), limit: ISSUE_PAGE_ROWS, offset: 0 });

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

const LARGEST_PAGE = 200;

const wholePriorityList = wholeList<PrioritiesV2, PriorityRow>({
  keptChanging: "The priorities kept changing while they were read. Try again.",
  keyOf: ({ id }) => id,
  limit: LARGEST_PAGE,
  rowsMoveUp: true,
  rowsOf: ({ items }) => items,
});

export const prioritiesQuery = (projects: readonly string[] = []) =>
  queryOptions({
    queryKey: ["priorities", "full", ...projects],
    queryFn: async (): Promise<PrioritiesV2> => {
      const { first, rows } = await wholePriorityList((page) =>
        api.listPriorities({ project: [...projects], ...page })
      );
      return { ...first, items: rows };
    },
  });

export const prioritySummaryQuery = (projects: readonly string[] = []) =>
  queryOptions({
    queryKey: ["priorities", "summary", ...projects],
    queryFn: () => api.listPriorities({ project: [...projects], limit: 0 }),
  });

async function everyPriorityAct(id: string): Promise<PriorityAct[]> {
  const same = sameRead();
  for (let walk = 0; walk < WALKS; walk += 1) {
    const acts: PriorityAct[] = [];
    for (;;) {
      const last = acts.at(-1);
      const { items, total } = await same(() =>
        api.listPriorityActs(id, {
          limit: LARGEST_PAGE,
          offset: last === undefined ? 0 : acts.length - 1,
          sort: "at",
        })
      );
      const read = items ?? [];
      if (last !== undefined && JSON.stringify(read[0]) !== JSON.stringify(last)) break;
      const next = last === undefined ? read : read.slice(1);
      acts.push(...next);
      if (next.length === 0 || acts.length >= total) return acts;
    }
  }
  throw new Error("The history kept changing while it was read. Try again.");
}

export const priorityHistoryQuery = (id: string) =>
  queryOptions({
    queryKey: ["priorities", "history", id],
    queryFn: async () => (await everyPriorityAct(id)).reverse(),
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

export const nextOffsetPage = (last: {
  offset: number;
  rows?: readonly unknown[] | null;
  total: number;
}): number | undefined => {
  const read = last.offset + (last.rows ?? []).length;
  return read < last.total ? read : undefined;
};

interface SentAnswerRow
  extends Omit<MyAnswerRow, "event_id" | "through_token" | "waiting_on_person"> {
  readonly answer_event_id?: number;
  readonly event_id?: number;
  readonly through_token?: MyAnswerRow["through_token"] | null;
  readonly waiting_on_person?: string | null;
}

function answerRowOf({
  answer_event_id,
  event_id = answer_event_id,
  through_token,
  waiting_on_person,
  ...row
}: SentAnswerRow): MyAnswerRow {
  return {
    ...row,
    ...(event_id === undefined ? {} : { event_id }),
    ...(through_token == null ? {} : { through_token }),
    ...(waiting_on_person == null ? {} : { waiting_on_person }),
  };
}

export function answersPageOf(page: PageOfMyAnswerRow): MyAnswersResponse {
  return {
    limit: page.limit,
    offset: page.offset,
    rows: (page.items ?? []).map(answerRowOf),
    total: page.total,
  };
}

const MY_ANSWERS_PAGE = 50;
export const myAnswersQuery = (labels: readonly string[] = []) =>
  infiniteQueryOptions({
    getNextPageParam: nextOffsetPage,
    initialPageParam: 0,
    queryFn: async ({ pageParam, signal }) =>
      answersPageOf(
        await api.listMyAnswersV2(
          {
            limit: MY_ANSWERS_PAGE,
            offset: pageParam,
            ...(labels.length === 0 ? {} : { label: [...labels] }),
          },
          signal
        )
      ),
    queryKey: ["me", "answers", ...doneLabelKey(labels)],
  });

export const myAgreementsKey = ["me", "agreements"] as const;

export const MY_AGREEMENTS_PAGE = 200;
export const myAgreementsQuery = (askIds: readonly string[]) =>
  queryOptions({
    queryKey: [...myAgreementsKey, askIds],
    queryFn: async (): Promise<MyAgreementsResponse> => {
      const same = sameRead();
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
        page = await same(() =>
          api.listMyAgreements({ ask, limit: MY_AGREEMENTS_PAGE, offset: next })
        );
      }
    },
  });

const wholeProjectDocumentList = wholeList<PageOfArtifactV2, ArtifactV2>({
  keyOf: ({ id }) => id,
  limit: LARGEST_PAGE,
  rowsJoinAtEnd: true,
  rowsOf: ({ items }) => items,
});

export async function listAllProjectDocuments(
  project: string,
  includeDeleted = false
): Promise<ArtifactV2[]> {
  const { rows } = await wholeProjectDocumentList((page) =>
    api.listProjectArtifacts(project, {
      issue: "none",
      ...(includeDeleted ? { include_deleted: true } : {}),
      ...page,
    })
  );
  return rows;
}

export const legionDaemonQuery = (project: string) =>
  queryOptions({
    queryKey: ["legion-daemon", project],
    queryFn: () => api.getLegionDaemon(project),
  });
