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

/** The signed-in principal (`/auth/whoami`). One key shared by every surface that reads it; it
 *  names the person by lowercase email, the form issue assignees carry. While it answers
 *  `EVENT_HEAD_UNAVAILABLE` it is asked again for as long as that lasts (`queryRetry`), so the
 *  shell shows its skeleton, never the error page. News that who is signed in may have changed
 *  asks it again through `askSignInAgain` (`query-client.ts`), never a bare invalidation. */
export const whoAmIQuery = () =>
  queryOptions({
    queryKey: ["whoami"],
    queryFn: () => api.whoAmI(),
  });

const inboxAnswerTimes = new WeakMap<InboxRow[], number>();
const inboxRowTimes = new WeakMap<InboxRow, number>();

/** The answer time of the exact row a card draws, including a row held while another read lands. */
export function inboxRowSnapshotAt(row: InboxRow): number | undefined {
  return inboxRowTimes.get(row);
}

/** An Inbox answer is sorted by activity. Compare each row with its previous answer by id,
 *  not position, so a reply that moves one question doesn't redraw the questions it passed. */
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
      // A local patch is not a newer read of the thread. Carry the original snapshot time.
      const time = answeredAt ?? (before === undefined ? undefined : inboxRowTimes.get(before));
      if (time !== undefined) inboxRowTimes.set(shared, time);
    }
    unchanged &&= shared === atIndex;
    return shared;
  });
  return unchanged ? previous : rows;
}

/** The prefix of every read of the one Inbox read, `GET /api/v2/me/inbox`, and of its count: an
 *  event that moves an Inbox row or the reader's ask or thread counts refreshes it whole
 *  (`api/event-refresh.ts`). */
export const myInboxKey = ["me-inbox"] as const;

/** The Inbox number's parts from the one read's counts alone (`shape=counts`): the asks waiting on
 *  the reader, their unread threads, agent conversations among them, and `needs_you`, their sum,
 *  which `useInboxCount` adds the credential requests to. Each list read writes the counts it
 *  answered here as well (`readMyInbox`), so while the Inbox's list is drawn this read is never
 *  made: the number comes from the list. A mount never reads it - an event, or a list read, is
 *  what moves it - so leaving the Inbox sends no count read until one of them does; a focus reads
 *  it again once it is older than every other read's staleness (`APP_QUERY_DEFAULTS`), as the
 *  count reads it replaces were read again, since events missed while the page was hidden would
 *  otherwise leave it behind. */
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
        inboxAnswerTimes.set(asks, Date.now());
        return asks;
      } finally {
        finishInboxFetch(client, fetch, asks);
      }
    },
    // The event scheduler coalesces this list's visibility reads with event-driven reads.
    refetchOnWindowFocus: false,
    meta: { refreshAfterSettle: true, sharesInboxRead: true },
    structuralSharing: (previous, incoming) =>
      shareInboxRows(previous as InboxRow[] | undefined, incoming as InboxRow[]),
  });

/** The exact key of every read of the Inbox's asks: the reader's own list, read yet or not, and
 *  each other `waiting_on` the cache holds. A write holds back reads by exact key
 *  (`holdBackReads`), so one that moves an ask names each of them. */
export function inboxAsksKeys(client: QueryClient): QueryKey[] {
  const own = inboxQuery().queryKey;
  const keys = new Map<string, QueryKey>([[hashKey(own), own]]);
  for (const query of client.getQueryCache().findAll({ queryKey: inboxKey })) {
    keys.set(query.queryHash, query.queryKey);
  }
  return [...keys.values()];
}

/** The viewer's per-issue read/pin/dismiss state. */
export const userStateQuery = () =>
  queryOptions({
    queryKey: ["user-state"],
    queryFn: () => api.getMyState(),
  });

/** Whether `next`, an issue put in the cache, is older than `cached`, the issue there: its
 *  `updated_at` names an earlier instant. */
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

/**
 * One issue with its details (`GET /api/v1/issues/{key}`), the one query every view of an issue
 * reads. Dispatch answers a read with the issue as it was when the read reached it, so a read
 * already out when a write changed the issue - a slow GET started before a PATCH - can be answered
 * after the write's own answer was put in its place (`mergeIssue`). Such an answer is older than
 * the cached issue, and is dropped: the cache never takes an issue whose `updated_at` is earlier
 * than the one it holds, as the event log never lets a fetched page take back the events above
 * its head (`mergeEventPages`). The rule is the query's own, so it holds for every writer of the
 * key: a read from any of its views, a PATCH's answer, an optimistic pick and its rollback.
 */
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

/** What each requirement of the issue's spec lacks (`GET /api/v1/issues/{key}/coverage`), which
 *  the Spec tab draws on each requirement's own block of the live spec
 *  (`features/doc/requirement-marks.tsx`). It hangs under the issue's own key for the reader's
 *  sake, not for its invalidation: every issue target in `event-refresh` is `exact`, so the
 *  events that move it — a document version, a recorded result — name this key themselves. */
export const issueCoverageQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "coverage"],
    queryFn: () => api.getIssueCoverage(key),
  });

/** The checks of the issue's Verification document and the results recorded against them
 *  (`GET /api/v1/issues/{key}/results`), which the Verification tab draws. Under the issue's key
 *  for the same reason as the coverage. */
export const issueResultsQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "results"],
    queryFn: () => api.getIssueResults(key),
  });

/** Everyone who worked one issue, running or not (`GET /api/v1/issues/{key}/collaborators`).
 *  The Collaborators tab and the composer's "Not running" options read this one entry, so a tab
 *  read within the shell's `staleTime` opens the picker with no request of its own, and what
 *  refreshes one refreshes both. The event feed refreshes `["issue", key]` exactly, not as a
 *  prefix, so this key has a rule of its own there (`changesCollaborators`); the write paths that
 *  do invalidate the whole `["issue", key]` prefix reach it as well. The key takes `undefined`
 *  for the composer, whose own `enabled` holds the read until the picker opens on an issue
 *  owner. */
export const issueCollaboratorsQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["issue", key, "collaborators"],
    queryFn: () => {
      if (key === undefined) throw new Error("A collaborators read needs the issue's key.");
      return api.getIssueCollaborators(key);
    },
  });

/** The step records Legion wrote of one issue (`GET /api/v1/issues/{key}/steps`), which the Steps
 *  tab draws. A step write appends no event of its own, so the event feed refreshes this key on
 *  the issue's events that come with a phase moving (`changesSteps` in `event-refresh.ts`), each
 *  naming it exactly as it names every issue target. The tab reads it through its catch-up,
 *  which every refresh that reaches the key starts, and through Retry
 *  (`features/steps/StepsTab.tsx`). */
export const issueStepsQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue", key, "steps"],
    queryFn: () => api.listSteps(key),
  });

/** The issue's asks as the issue page's tree reads them (`features/issue-page/useIssueTree.ts`):
 *  every ask, open or closed (`listIssueAsks` with `all`), under the key the margin, a document's
 *  ask blocks and the feed's ask rules read and refresh (`["asks", key]`). One definition, so a
 *  view that observes the same read takes the key from here and cannot drift from it; such a
 *  view, like the tree, adds how it is kept fresh (`EVENT_FRESH`). */
export const issueAsksQuery = (key: string) =>
  queryOptions({
    queryKey: ["asks", key],
    queryFn: () => api.listIssueAsks(key, "all"),
  });

/** Each version of each phase handoff of one issue, without its body
 *  (`GET /api/v1/issues/{key}/handoffs`): the Conversation's handoff cards and Dashboard's phase
 *  track read the one key, which a handoff's event refreshes (`api/event-refresh.ts`). A card
 *  reads a handoff's body when expanded. */
export const handoffsQuery = (key: string) =>
  queryOptions({
    queryKey: ["handoffs", key],
    queryFn: () => api.listHandoffs(key),
  });

/** The live blocks of one document (`GET /api/v1/artifacts/{id}/blocks`): the document's own
 *  reference panel and the Plan tab's task list read the same key, so a tab opened after the
 *  document finds it answered. */
export const artifactBlocksQuery = (id: string) =>
  queryOptions({
    queryKey: ["artifact", id, "blocks"],
    queryFn: () => api.getArtifactBlocks(id),
  });

/** One document's text with its blocks (`GET /api/v1/artifacts/{id}/text?blocks=true`): a
 *  decision's question with its writer's marks (`useBlockQuestion`) and a retired document's
 *  current text in the Inbox (`RetiredContext`) read the same key, so a page that draws both
 *  sends the request once. */
export const artifactTextWithBlocksQuery = (id: string) =>
  queryOptions({
    queryKey: ["artifact", id, "text-with-blocks"],
    queryFn: () => api.getArtifactTextWithBlocks(id),
  });

/** The batches `referenceTargetsQuery` reads `named` in, in its order: each at most
 *  `REFERENCE_TARGETS_MAX` references and at most `REFERENCE_TARGETS_MAX_QUERY_CHARS` characters
 *  of query string, written as the client writes it - `ref=<encoded>` for each reference, joined
 *  by `&` - except a batch of one address longer than that budget, which goes alone and passes
 *  it. Every reference is in exactly one batch. */
function referenceTargetBatches(named: readonly string[]): string[][] {
  const batches: string[][] = [];
  let batch: string[] = [];
  let written = 0;
  for (const ref of named) {
    // What this address writes into the query string: `ref=<encoded>`, after the `&` that
    // separates it from the address before it when the batch already holds one. Only such a
    // batch can be full, so the check below counts that `&`.
    const length = new URLSearchParams({ ref }).toString().length;
    const full =
      batch.length === REFERENCE_TARGETS_MAX ||
      written + 1 + length > REFERENCE_TARGETS_MAX_QUERY_CHARS;
    // An address longer than the whole budget still goes out, alone: a batch of none names
    // nothing at all, which is what this read is here to avoid.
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

/** What a names read (`referenceTargetsQuery`) holds: one member per address it names. */
export interface ReferenceTargetsAnswer {
  readonly targets: readonly ReferenceTarget[];
}

/** What the `dispatch://` references a page names point at (`GET /api/v1/reference-targets`): a
 *  page that names many references reads their names with this query, in as few requests as
 *  both bounds of one request allow. The key holds the references themselves, sorted, so two
 *  surfaces naming the same set share one answer and a set that grows by one is a read of its
 *  own rather than a stale hit. An empty set is never read: `enabled` is off, because a read of
 *  nothing still costs a request.
 *
 *  A set past either bound of one request is read in batches (`referenceTargetBatches`), every
 *  address named in exactly one of them, so a page naming more references than one request
 *  carries draws every row with its words. The bounds are the server's cap
 *  (`REFERENCE_TARGETS_MAX`, which it refuses with `400 CAP_EXCEEDED`) and the client's budget
 *  for the request line (`REFERENCE_TARGETS_MAX_QUERY_CHARS`), which a full batch of comment or
 *  message addresses passes. A set inside both bounds is one request. The batches are built
 *  when the query runs, not when its options are made.
 */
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

/** The viewer's per-agent conversation state: each session's Clear, read mark, count of unread
 *  replies to the viewer's direct messages, and `pinned_at` where the viewer pinned it
 *  (`features/agents/pins.ts`). The navigation, the Agents page, and the live view all read this
 *  one key, and `user_agent_state.updated` refreshes it, so a pin or a read mark another browser
 *  of the same person made shows here without a reload. A session the viewer has only pinned is
 *  in the answer too. */
export const userAgentStateQuery = () =>
  queryOptions({
    queryKey: ["user-agent-state"],
    queryFn: () => api.getMyAgentState(),
  });

/** The prefix every thread query shares: the Inbox's own rows, the unread count, and each
 *  owner's unread set. One invalidation of it refreshes them all. */
export const myRepliesKey = ["me", "replies"] as const;

/** One Inbox thread's ask, with its replies and its answer: the row's body in the list and in
 *  the reading pane read the one copy under this key. It never goes stale on its own - an event
 *  refresh is what moves it (`api/event-refresh.ts`). */
export const askThreadQuery = (threadId: string) =>
  queryOptions({
    queryKey: ["ask-thread", threadId],
    queryFn: () => api.getAsk(threadId),
    staleTime: Number.POSITIVE_INFINITY,
  });

/** The prefix the reader's ask counts share: the asks waiting on them over one project, and each
 *  session's counts. They hold no row for a refresh rule to test, so `api/event-refresh.ts`
 *  refreshes this one prefix (`ASK_COUNTS`) on each event that can move one of them. */
export const myAsksKey = ["me", "asks"] as const;

/** How many open asks of one project wait on the reader
 *  (`GET /api/v1/projects/{key}/asks/waiting-count`), which the project page's Blocked on you
 *  draws. Asked only for a person. */
export const projectAsksWaitingCountQuery = (project: string) =>
  queryOptions({
    queryKey: [...myAsksKey, "waiting-count", project],
    queryFn: async () => (await api.getProjectAsksWaitingCount(project)).count,
  });

/** Each session's counts of the asks it wrote that the Inbox lists (`GET
 *  /api/v1/me/asks/by-session`): those waiting on the reader, those whose turn is the agent's,
 *  and the keys of their issues, which the Agents page and a machine page draw per session.
 *  Asked only for a person, as the two above. */
export const sessionAskCountsQuery = () =>
  queryOptions({
    queryKey: [...myAsksKey, "by-session"],
    queryFn: async () => (await api.getSessionAskCounts()).sessions ?? [],
  });

/** The prefix both of the Inbox's thread reads share - its own list and what the reader has
 *  dismissed out of it: what a refresh rule tests the listed rows under, whichever view the page
 *  is on (`api/event-refresh.ts`). */
export const inboxThreadsKey = [...myRepliesKey, "inbox"] as const;

/** Every thread row in the reader's Inbox, from the one read (`readMyInbox`): the Reply and Agent
 *  rows of the list, read or not, less what they have dismissed with Dismiss or by their own
 *  answer, review or decline of an ask. Reading a thread, or replying in it, does not take it
 *  away. The Inbox page and its drawer read this and nothing else does - a surface that wants one
 *  owner's unread set reads `myRepliesOwnerQuery` below. */
export const inboxThreadsQuery = () =>
  queryOptions({
    queryKey: [...inboxThreadsKey, "inbox"],
    queryFn: async ({ client }) => inboxThreadsOf(await readMyInbox(client)),
    refetchOnWindowFocus: false,
    meta: { sharesInboxRead: true },
  });

/** What the reader has dismissed out of their Inbox, newest dismissal first, Done's first read:
 *  `INBOX_DISMISSED_PAGE` rows a page, each next page read from the last one's `next_cursor` by
 *  Done's own **Show more**. */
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

/** One owner's unread threads, which every thread mounted on that owner's page reads to learn
 *  whether it is unread: one request however many threads the page shows. */
export const myRepliesOwnerQuery = (
  owner: { readonly issue: string } | { readonly artifact: string }
) =>
  queryOptions({
    queryKey: [...myRepliesKey, owner],
    queryFn: () => api.listMyReplies({ ...owner, limit: 200 }),
  });

/** One session's stored conversations: the direct messages and issue messages sent to it, with
 *  their replies. The Agents page row and the live view read this one key. */
export const agentMessagesQuery = (sessionId: string) =>
  queryOptions({
    queryKey: ["agents", sessionId, "messages"],
    queryFn: () => api.listAgentMessages(sessionId),
  });

/** The prefix of every read of one of `sessionId`'s conversations by its root. It sits under the
 *  session's list key, so a refresh of that list reaches each of them; a withdrawal refreshes the
 *  list key exactly and names this prefix itself (`api/event-refresh.ts`). */
export const agentConversationsKey = (sessionId: string) =>
  ["agents", sessionId, "messages", "root"] as const;

/** The conversation rooted at `rootId`, read as the session's list reads it for this reader
 *  (`?root=`), whether or not the list's newest-50-plus-unread window holds it: the Inbox's Agent
 *  thread refreshes it after its reply read mark lands, and while its answer is newer than the
 *  list answer holding that root. */
export const agentConversationQuery = (sessionId: string, rootId: string) =>
  queryOptions({
    queryKey: [...agentConversationsKey(sessionId), rootId],
    queryFn: ({ signal }) => api.listAgentMessages(sessionId, undefined, rootId, signal),
  });

/** A broadcast with each recipient's message, its delivery attempts and the replies, for where each
 *  of it got to. Keyed under ["broadcast"], the prefix every issue-less message event refreshes
 *  (`event-refresh`), so a recipient's delivery receipt or reply lands without a poll. The
 *  broadcast's page, the Agents page's sent broadcast and the compose dialog read this one key. */
export const broadcastQuery = (id: string) =>
  queryOptions({
    queryKey: ["broadcast", id],
    queryFn: () => api.getBroadcast(id),
  });

/** Every native project, shared by the shell, project routes, and settings. */
export const projectsQuery = () =>
  queryOptions({
    queryKey: ["projects"],
    queryFn: () => api.listProjects(),
  });

/** The two settings the bar reads before it offers a person's typed words as a new issue: the
 *  label that issue carries and the session it is routed to. The deployment can change them
 *  while Dispatch is running. */
export const newIssueSettingsQuery = () =>
  queryOptions({
    queryKey: ["new-issue-settings"],
    queryFn: () => api.getNewIssueSettings(),
  });

/** Everyone who has signed in (`GET /api/v1/users`), sorted by email and kept for the session:
 *  the issue header's assignee picker and the Inbox's assignee filter choose from this one list.
 *  Each call site keeps its own `enabled` - the list is read only once a reader reaches for a
 *  control that needs it - so no page fetches `/api/v1/users` just by rendering. */
export const usersQuery = () =>
  queryOptions({
    queryKey: ["users"],
    queryFn: () => api.listUsers(),
    staleTime: Number.POSITIVE_INFINITY,
  });

/** Every configured architecture source, shared by its settings table and invalidations. */
export const architectureSourcesQuery = () =>
  queryOptions({
    queryKey: ["architecture-sources"],
    queryFn: () => api.listArchitectureSources(),
  });

/** One project's architecture sources (`[]` when it has none), read by the project page's
 *  open-on rule and the issue components line, which shares it. Its key sits under
 *  `architectureSourcesQuery`'s, so refreshing that list refreshes every project's too. */
export const projectArchitectureSourcesQuery = (project: string) =>
  queryOptions({
    queryKey: ["architecture-sources", project],
    queryFn: () => api.listProjectArchitectureSources(project),
  });

/** How often a shown project Delivery or Pipeline tab reads its numbers again. They come from
 *  telemetry views that no Dispatch event announces, so the tab asks on this interval, which
 *  TanStack runs only while the page is visible. */
const PROJECT_FLOW_POLL_MS = 60_000;

const DAY_MS = 24 * 60 * 60 * 1000;

/** One project's Delivery numbers over `window` (`GET /api/v2/projects/{key}/delivery`), as the
 *  project page's Delivery tab draws them. A preset is keyed by its days and sent as the window
 *  ending at the moment of each read, so every interval read covers the latest days; a custom
 *  range is sent as it is. The key's first part is no `"project"`, so a project's issue events
 *  leave it alone (`api/event-refresh.ts`): the interval keeps it current. */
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

/** One project's Pipeline numbers for the seven UTC days ending today
 *  (`GET /api/v2/projects/{key}/pipeline`), as the project page's Pipeline tab draws them. Kept
 *  current by the interval, as `projectDeliveryQuery` is. */
export const projectPipelineQuery = (project: string) =>
  queryOptions({
    queryKey: ["project-flow", project, "pipeline"],
    queryFn: () => api.getProjectPipeline(project),
    refetchInterval: PROJECT_FLOW_POLL_MS,
  });

/** Every project with the person it defaults to, one row per project: every project names one,
 *  and this read is the one place the page learns who, since the project list carries no default.
 *  Read by the Settings page's Projects table, and refreshed by the event a default write appends
 *  and by a project's creation. A project absent from the answer is one created since the read. */
export const projectDefaultAssigneesQuery = () =>
  queryOptions({
    queryKey: ["project-default-assignees"],
    queryFn: () => api.listProjectDefaultAssignees(),
  });

/** The mutation key every board move on `project` carries; `projectIssuesQuery` waits on it. */
export const boardMoveMutationKey = (project: string): readonly unknown[] => [
  "board-move",
  project,
];

/** The one query key for a project's issue list: the plain list, or the server-filtered list
 *  when labels are active. List and Board build their keys here, so one set of labels is one
 *  key in both; `api/queries.ts` then forks on `open`, so the open-only read of a view that
 *  hides closed issues is a key of its own under the same prefix. */
export function projectIssuesQueryKey(
  project: string,
  labels: readonly string[]
): readonly unknown[] {
  return labels.length === 0
    ? ["issues", "project", project]
    : ["issues", "project", project, "labels", labels];
}

/**
 * A project's issue list - plain, or server-filtered by labels - shared by the Board, the List
 * and the issue header's label picker. Every observer sets the query's function, so each one
 * takes it from here. A fetch that starts while a board move on the project is unanswered waits
 * for the answer: until then the server may not have applied the move, and its list would put
 * the card back where it came from.
 */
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

/** Resolves once no board move on `project` is pending; rejects if the fetch is cancelled first. */
function boardMovesSettled(context: QueryFunctionContext, project: string): Promise<void> {
  const { client } = context;
  const filters = { mutationKey: boardMoveMutationKey(project) };
  if (!anyPendingMutation(client, filters)) {
    return Promise.resolve();
  }
  // Read only here: once a fetch reads its signal, query-core cancels it when the last observer
  // unmounts, which a fetch that is not waiting has no reason to invite.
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
  // Told of each change of a board move on the project alone, which is every change that can
  // leave none of them pending.
  const unsubscribe = subscribeToPendingMutations(client, filters, () => {
    if (!anyPendingMutation(client, filters)) {
      stop();
      settled.resolve();
    }
  });
  signal.addEventListener("abort", abort);
  return settled.promise;
}

/** What `GET /api/v1/issues` is asked for one advances listing: the issues advancing it, only
 *  those whose own row names it where it asks for that (`own`), in the statuses it names, with
 *  their move into backlog or icebox where it asks for that. `open` leaves the closed issues
 *  out, as the project listing's own flag does. */
export const advancesIssuesParams = (listing: AdvancesListing, open = false) => ({
  advances: [listing.advances],
  ...(listing.own ? { own: true } : {}),
  ...(listing.statuses === undefined ? {} : { status: [...listing.statuses] }),
  ...(listing.moved ? { moved: true } : {}),
  ...(open ? { open: true } : {}),
});

/** Every issue an advances listing holds, as the server narrows the listing itself
 *  (`GET /api/v1/issues?advances=<id>`, `none` or `any`). A priority belongs to no project, so
 *  the read names none: the work under it is the whole deployment's. No board move gates it - a
 *  move is one project's, and this listing is of no project. Every key sits under
 *  `["issues", "advances"]`, the prefix the event feed refreshes when an `advances`, a status
 *  or a parent moves; a deleted priority refreshes the listing under it and the work under none,
 *  and every listing whose rows advance it (`priorityWriteTargets`, `api/event-refresh.ts`). */
export const advancesIssuesQuery = (listing: AdvancesListing, open = false) =>
  queryOptions({
    // Typed as widely as the project listing's key (`projectIssuesQueryKey`), so the table that
    // reads one or the other sees one options type rather than two that differ by their key.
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

/** The first page of an advances listing, its first `ISSUE_PAGE_ROWS` issues
 *  (`GET /api/v1/issues?advances=<id>&limit=…&offset=0`), which a table read in pages draws while
 *  its whole read is out (`listingFirstPageQuery`). The production probe's fixture of this request
 *  is held equal to what it sends (`issue-pages.test.ts`), so the probe sends the request this page
 *  sends, and the lab's check c-paged-page sends it beside `listAll`, as the page sends its first
 *  page beside its whole read (`listall_spans` in `packages/dispatch/e2e/acceptance/lib.sh`). */
export const advancesIssuePage = (listing: AdvancesListing, open: boolean) =>
  api.listIssuePage({ ...advancesIssuesParams(listing, open), limit: ISSUE_PAGE_ROWS, offset: 0 });

/** Every issue of an advances listing, closed ones included, in one whole read
 *  (`GET /api/v1/issues?advances=<id>`): what an issues table action checks itself against
 *  (`listAll`, `issues-table-actions.ts`). The lab's check c-paged-page imports it to time it
 *  where the app calls it, and holds that it sends exactly that one request (`listall_spans` and
 *  `listall_check` in `e2e/acceptance/lib.sh`). */
export const everyAdvancesIssue = (listing: AdvancesListing) =>
  api.listIssues(advancesIssuesParams(listing));

/** The whole read of a table's listing (`IssueListing`), its open issues alone (`open`) or every
 *  issue: a project's (`projectIssuesQuery`) or an advances listing's (`advancesIssuesQuery`). */
export const issueListingQuery = (listing: IssueListing, open = false) =>
  "project" in listing
    ? projectIssuesQuery(listing.project, [], open)
    : advancesIssuesQuery(listing, open);

/** The first page of a table's listing (`advancesIssuePage`), which a table read in pages
 *  (`readsInPages`) draws while its whole read (`issueListingQuery`) has not answered. It is an
 *  infinite read of that one page, so the list caches' pick and refresh handling of paged lists
 *  (`isPages`) applies to it. Its key sits under the whole read's, so one refresh of the listing
 *  reaches both while both are read. A project's listing is read whole: its first page has no
 *  read (`skipToken`). */
export const listingFirstPageQuery = (listing: IssueListing, open = false) =>
  infiniteQueryOptions({
    queryKey: [...issueListingQuery(listing, open).queryKey, "pages"],
    queryFn: "project" in listing ? skipToken : () => advancesIssuePage(listing, open),
    initialPageParam: 0,
    getNextPageParam: (): number | undefined => undefined,
  });

/** Every live priority with the work under each and the two faults beside them
 *  (`GET /api/v1/priorities`), in rank order. `projects` narrows the counts to the work of those
 *  projects and nothing else: the rows are the deployment's whichever projects are named. Its
 *  key sits under the summary's prefix, so one refresh moves both reads (`api/event-refresh.ts`). */
export const prioritiesQuery = (projects: readonly string[] = []) =>
  queryOptions({
    queryKey: ["priorities", "full", ...projects],
    queryFn: () => api.listPriorities(projects.length ? { project: [...projects] } : {}),
  });

/** The two fault counts alone (`GET /api/v1/priorities?summary=true`): the work under no
 *  priority and the work parked under one, which the navigation rail shows without reading a
 *  row or an issue of either list. */
export const prioritySummaryQuery = (projects: readonly string[] = []) =>
  queryOptions({
    queryKey: ["priorities", "summary", ...projects],
    queryFn: () =>
      api.listPriorities({ summary: true, ...(projects.length ? { project: [...projects] } : {}) }),
  });

/** One priority's own history, newest first (`GET /api/v1/priorities/{id}/history`): each write
 *  of its title, description, owner and order, and each `advances` relation an issue asserted or
 *  retracted on it, which the priority page's margin lists. Its key sits under the same
 *  `priorities` prefix as the rows, so the one refresh rule for `advances`, `status` and
 *  `parent`, and the one for `priority.updated`, read it again with them (`api/event-refresh.ts`). */
export const priorityHistoryQuery = (id: string) =>
  queryOptions({
    queryKey: ["priorities", "history", id],
    queryFn: () => api.getPriorityHistory(id),
  });

/** What every live-owned delivery query shares (LEGION-690): its first load subscribes its view
 *  over the page's one live socket (`api/live-socket.ts`), which writes the snapshot and every
 *  later change into the cache, so nothing here reads again. `meta.live` keeps the event feed's
 *  refresh paths away from it (`api/query-refresh.ts`); `gcTime` 0 drops the subscription with the
 *  last observer; the page keeps the previous answer on screen while a new view's snapshot is out,
 *  as a filter change in the prototype it ports never blanks it. */
const LIVE = {
  gcTime: 0,
  meta: { live: true },
  refetchOnReconnect: false,
  refetchOnWindowFocus: false,
  staleTime: Number.POSITIVE_INFINITY,
} as const;

/** What every GitHub read shares: the issue header's pull request links and their checks
 *  (`features/issue/GitHubLink.tsx`) and a reference's GitHub card (`features/refs/Unfurl.tsx`).
 *  No Dispatch event changes GitHub's answer, so `meta.github` keeps the event feed's whole-cache
 *  refresh away from it (`api/query-refresh.ts`), and a shown read asks again on its own
 *  interval instead, which TanStack runs only while the page is visible. The page's `staleTime`
 *  (`APP_QUERY_DEFAULTS`), 30 s like the interval, keeps a remount inside it from asking again.
 *  If the App is not installed on the repository or the deployment has no App key,
 *  `isFinalGitHubProxyError` stops interval reads and the shared retry rule stops retries:
 *  another read cannot change either answer. */
const GITHUB = {
  meta: { github: true },
  refetchInterval: (query: { readonly state: { readonly error: unknown } }) =>
    isFinalGitHubProxyError(query.state.error) ? false : 30_000,
} as const;

/** The body each delivery view's kind is answered with: the GET route's it mirrors. */
interface DeliveryLiveBodies {
  readonly timeline: DeliveryTimelineWithMeasures;
  /** One issue's Legion state, `GET /api/v1/issues/{key}/legion`'s body: not a delivery view,
   *  but served by the same hub, so `api/legion-issue.ts` subscribes it through `subscribeLive`. */
  readonly legion_issue: LegionIssueResponse;
}

/** The live view's answer, which is the body of the GET route its kind mirrors. Only the views
 *  the app subscribes — the timeline and an issue's Legion state — are keyed here; the socket
 *  serves other kinds the app does not read. */
function subscribeLive<K extends keyof DeliveryLiveBodies>(
  context: QueryFunctionContext,
  view: DeliveryLiveView & { readonly kind: K }
): Promise<DeliveryLiveBodies[K]> {
  // The socket answers each view with its own route's body (packages/contracts DeliveryLiveView);
  // the frame carries the union, and the view's kind names the member.
  return liveSocketFor(context.client).subscribe(context.queryKey, view) as Promise<
    DeliveryLiveBodies[K]
  >;
}

/** `api/legion-issue.ts` builds its live query of an issue's Legion state from these two; the
 *  GitHub reads take `GITHUB`. */
export { GITHUB, LIVE, subscribeLive };

/** The delivery timeline, live: the window, the search and every facet, applied by Dispatch
 *  (LEGION-567's plan, "API"), keyed by the view so a filter change subscribes its own entry. */
export const deliveryTimelineQuery = (view: DeliveryLiveView & { kind: "timeline" }) =>
  queryOptions({
    ...LIVE,
    placeholderData: keepPreviousData,
    queryKey: ["delivery", "timeline", view],
    queryFn: (context) => subscribeLive(context, view),
  });

/** One deploy-repository run with every job it ran, read by GET. A live delta that changes the
 *  run invalidates this key, so an open drill-down reads it again. */
export const deliveryRunQuery = (id: number) =>
  queryOptions({
    queryKey: ["delivery", "run", id],
    queryFn: () => api.getDeliveryRun(id),
  });

/** The delivery timeline's configuration record, or `null` until someone sets it: the Settings
 *  section's form reads it, while the Delivery page's setup form starts from the `null` the
 *  timeline's `DELIVERY_NOT_CONFIGURED` already implies and reads nothing. */
export const deliverySettingsQuery = () =>
  queryOptions({
    queryKey: ["delivery-settings"],
    queryFn: () => api.getDeliverySettings(),
  });

/** Where the next page of an offset-paged list starts, for an infinite query's
 *  `getNextPageParam`: after the rows this page answered, and nowhere once those reach the
 *  total the answer carries. `GET /api/v1/me/answers` and `GET /api/v1/people/{login}/nodes`
 *  both answer that shape (api.myAnswersQuery), so both pages read their next page from here. */
export const nextOffsetPage = (last: {
  offset: number;
  rows?: readonly unknown[] | null;
  total: number;
}): number | undefined => {
  const read = last.offset + (last.rows ?? []).length;
  return read < last.total ? read : undefined;
};

/** The pages of the answers read (`GET /api/v1/me/answers`), newest first, 50 a page: Done's
 *  second set, every ask the reader answered or replied to, and the record of each. The answer
 *  and reply events refresh it (`api/event-refresh.ts`), and so does a change of answer
 *  (`useAskAnswerForm`). */
export const MY_ANSWERS_PAGE = 50;
export const myAnswersQuery = () =>
  infiniteQueryOptions({
    getNextPageParam: nextOffsetPage,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => api.listMyAnswers({ limit: MY_ANSWERS_PAGE, offset: pageParam }),
    queryKey: ["me", "answers"],
  });

/** The prefix of every read of the reader's own Agree marks, which an Agree press refreshes. */
export const myAgreementsKey = ["me", "agreements"] as const;

/** The reader's Agree marks on the asks `askIds` names (`GET /api/v1/me/agreements`), newest
 *  first, as one answer holding every one of them. Done reads the marks of the asks one page of
 *  the answers read holds, 50 at most, and the route takes 200 ids. It pages the marks, not the
 *  asks: an ask holds every mark the reader set on each answer it took, the ones on replaced
 *  answers included, so one page of the route's largest (`MY_AGREEMENTS_PAGE`) can stop short of
 *  a mark the rows draw. The read follows the offset until it has every mark the route counts
 *  (`total`), and answers them as one page from offset 0. */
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
        // A page that answers no row moves the offset nowhere: the marks it counted went while
        // the read walked them, and what it holds is every mark there is.
        if (next === undefined || pageRows.length === 0) {
          return { limit: MY_AGREEMENTS_PAGE, offset: 0, rows, total: rows.length };
        }
        page = await api.listMyAgreements({ ask, limit: MY_AGREEMENTS_PAGE, offset: next });
      }
    },
  });

/** One project's Legion daemon, or `null` for a project that names none — not a failure. Each
 *  project is its own entry: the Settings page's Legion section reads one entry per project
 *  (`useLegionDaemons`), since no route lists them. */
export const legionDaemonQuery = (project: string) =>
  queryOptions({
    queryKey: ["legion-daemon", project],
    queryFn: () => api.getLegionDaemon(project),
  });
