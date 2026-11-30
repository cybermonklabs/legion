import { INBOX_THREAD_KINDS } from "@legion/contracts";

import {
  infiniteQueryOptions,
  keepPreviousData,
  type QueryFunctionContext,
  queryOptions,
  replaceEqualDeep,
} from "@tanstack/react-query";

import { beginInboxFetch, finishInboxFetch } from "../features/inbox/ask-thread-freshness";
import { projectIssuesQueryKey } from "../features/project/issue-filters";
import type { AdvancesListing } from "../features/project/issues-table-data";
import { compareTimestamps, isTimestamp } from "../lib/timestamps";

import {
  api,
  isGitHubTokenUnavailable,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
} from "./client";
import { liveSocketFor } from "./live-socket";
import type {
  DeliveryLiveView,
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DeliveryTimelineWithMeasures,
  InboxRow,
  IssueDetails,
  LegionIssueResponse,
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

/** Every ask the viewer can see, as the Inbox lists them. */
export const inboxQuery = () =>
  queryOptions({
    queryKey: ["inbox"],
    queryFn: async ({ client }) => {
      const fetch = beginInboxFetch(client);
      let asks: InboxRow[] | undefined;
      try {
        asks = await api.getInbox();
        return asks;
      } finally {
        finishInboxFetch(client, fetch, asks);
      }
    },
  });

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
 *  the Spec tab draws beside the requirement. It hangs under the issue's own key for the
 *  reader's sake, not for its invalidation: every issue target in `event-refresh` is `exact`,
 *  so the events that move it — a document version, a recorded result — name this key
 *  themselves. */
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

/** The batches a names read reads `named` in, in its order: each at most `REFERENCE_TARGETS_MAX`
 *  references and at most `REFERENCE_TARGETS_MAX_QUERY_CHARS` characters of query string, written
 *  as the client writes it - `ref=<encoded>` for each reference, joined by `&`, plus `optionChars`
 *  for any query option such as `leading_blocks=true` - except a batch of one address longer than
 *  that budget, which goes alone and passes it. Every reference is in exactly one batch. */
function referenceTargetBatches(named: readonly string[], optionChars = 0): string[][] {
  const batches: string[][] = [];
  let batch: string[] = [];
  let written = optionChars;
  for (const ref of named) {
    // What this address writes into the query string: `ref=<encoded>`, after the `&` that
    // separates it from what is already in the query string.
    const length = new URLSearchParams({ ref }).toString().length;
    const separator = written > 0 ? 1 : 0;
    const full =
      batch.length === REFERENCE_TARGETS_MAX ||
      written + separator + length > REFERENCE_TARGETS_MAX_QUERY_CHARS;
    // An address longer than the whole budget still goes out, alone: a batch of none names
    // nothing at all, which is what this read is here to avoid.
    if (full && batch.length > 0) {
      batches.push(batch);
      batch = [];
      written = optionChars;
    }
    written += (written > 0 ? 1 : 0) + length;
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

/** How long a names read waits before it sends (`referenceNameQuery`) with no label asking and no
 *  question-map read ending, and none in flight (`questionMapReads`): long enough to gather into
 *  one request the labels that mount across the data arrivals of one page draw (INFRA-6706 R2),
 *  and a `#id` label, which asks only in the frame after its text's question map answers. With
 *  150 ms, a seeded labels page sent its first read at +317 ms, started its one question-map read
 *  at +398 ms, and sent its `#q1` label in a second read at +635 ms. */
export const NAME_GATHER_QUIET_MS = 400;

/** The longest a names read waits from the first label asking before it sends, even while more
 *  labels keep asking (`referenceNameQuery`). */
export const NAME_GATHER_CAP_MS = 1_000;

/** Characters `leading_blocks=true` writes into the query string, counted in
 *  `REFERENCE_TARGETS_MAX_QUERY_CHARS` beside the `&` before the first `ref=` parameter. */
const LEADING_BLOCKS_OPTION_CHARS = new URLSearchParams({ leading_blocks: "true" }).toString()
  .length;

/** One query waiting on the names read for its reference. */
interface NameWait {
  readonly resolve: (answer: ReferenceTargetsAnswer) => void;
  readonly reject: (error: unknown) => void;
}

/** The references asked of the next names read, each with the queries waiting on it; undefined
 *  while no read is gathering. */
let gatheringNames: Map<string, NameWait[]> | undefined;
/** The quiet timer that sends the gathered names read once its quiet passes (`quietPassed`). */
let gatheringQuietTimer: ReturnType<typeof setTimeout> | undefined;
/** The cap timer that sends the gathered names read at most `NAME_GATHER_CAP_MS` after the first
 *  label asked. */
let gatheringCapTimer: ReturnType<typeof setTimeout> | undefined;

/** The question-map reads in flight (`questionsQuery` in `features/refs/reference-target.ts`),
 *  each by the token `beginQuestionMapRead` gave it. A `#id` label asks for its name only once
 *  its text's question map answers, and a text that is not its document's own reads two maps in
 *  a row (`useQuestionMap`), so the gathered names read is not sent while one is in flight, and
 *  the end of each starts its quiet again (`finishQuestionMapRead`). */
const questionMapReads = new Set<symbol>();

/** Records a question-map read as in flight until `finishQuestionMapRead` is handed the token
 *  this returns. */
export function beginQuestionMapRead(): symbol {
  const read = Symbol("question-map read");
  questionMapReads.add(read);
  return read;
}

/** Records the question-map read of `read` as ended, answered or failed, and starts the quiet of
 *  the names read being gathered again, so a `#id` label that asks in the frame after its map
 *  answers is named by the same read as the labels that asked before it. A token from before
 *  `resetNameGathering` is no longer held and changes nothing. */
export function finishQuestionMapRead(read: symbol): void {
  if (!questionMapReads.delete(read) || gatheringNames === undefined) return;
  clearTimeout(gatheringQuietTimer);
  gatheringQuietTimer = setTimeout(quietPassed, NAME_GATHER_QUIET_MS);
}

/** The end of the quiet: sends the gathered names read, unless a question-map read is in flight,
 *  when the read waits for that read's end to start the quiet again. The cap timer sends it
 *  whatever is in flight. */
function quietPassed(): void {
  if (questionMapReads.size === 0) readGatheredNames();
}

/** Calls off the names read being gathered, answering none of the queries waiting on it, and
 *  forgets the question-map reads in flight. The unit-test preload calls it around each test,
 *  since both outlive the test that started them: the read, sent inside a later test after the
 *  test that mocked it put the client back, would reach the network and fail that later test,
 *  and a map read a test left unanswered would hold every later test's names read to its cap. */
export function resetNameGathering(): void {
  endNameGathering();
  questionMapReads.clear();
}

/** Ends the names read being gathered: its two timers and the references asked of it. */
function endNameGathering(): void {
  clearTimeout(gatheringQuietTimer);
  clearTimeout(gatheringCapTimer);
  gatheringQuietTimer = undefined;
  gatheringCapTimer = undefined;
  gatheringNames = undefined;
}

/** Sends one names read for every reference gathered, in as few requests as both bounds of one
 *  request allow (`referenceTargetBatches`, counting `leading_blocks=true`), and answers each
 *  waiting query the member naming its own reference. A missing member fails that label's query;
 *  a request that fails fails every query waiting on a reference it named. */
function readGatheredNames(): void {
  const waiting = gatheringNames;
  endNameGathering();
  if (waiting === undefined) return;
  for (const batch of referenceTargetBatches(
    [...waiting.keys()].sort(),
    LEADING_BLOCKS_OPTION_CHARS
  )) {
    api.getReferenceTargets(batch, { leadingBlocks: true }).then(
      (answer) => {
        const members = new Map((answer.targets ?? []).map((member) => [member.ref, member]));
        for (const reference of batch) {
          const member = members.get(reference);
          for (const wait of waiting.get(reference) ?? []) {
            if (member === undefined) {
              wait.reject(new Error(`the names read answered no member for ${reference}`));
            } else {
              wait.resolve({ targets: [member] });
            }
          }
        }
      },
      (error: unknown) => {
        for (const reference of batch) {
          for (const wait of waiting.get(reference) ?? []) wait.reject(error);
        }
      }
    );
  }
}

/** What a label's names read (`referenceNameQuery`, `["reference-targets", [address],
 *  "leading-blocks"]`) writes after its address, and the issue page's names reads
 *  (`referenceTargetsQuery`, `["reference-targets", <sorted addresses>]`) do not: each kind has a
 *  rule of its own (`labelNamesReads`, `namesReadsNaming` in `api/event-refresh.ts`). */
export const LABEL_NAMES_READ = "leading-blocks";

/** The name of one `dispatch://` reference a label draws, read with every other reference asked
 *  until `NAME_GATHER_QUIET_MS` pass with no new address, no question-map read ending and none in
 *  flight (`quietPassed`), and at most `NAME_GATHER_CAP_MS` after the first, in one
 *  `GET /api/v1/reference-targets?leading_blocks=true` (INFRA-6706 R2): a page that draws a
 *  hundred labels sends one names read for them, not one read of each target, and a `#id` label,
 *  which asks only once its question map answers, shares the read of the labels before it. Its
 *  key is a names read of that one reference (`referenceTargetsQuery`) with `LABEL_NAMES_READ`
 *  (`"leading-blocks"`) written after the addresses, so a refresh of many labels at once gathers
 *  again into one request and no read of the same address without the option shares its answer.
 *  Events keep it fresh (`EVENT_FRESH`): an event names it again only where it changed the
 *  reference's target, together with every other label the events name, 1,000 ms after the last
 *  of them and at most 3,000 ms after the first (`labelNamesReads` in `api/event-refresh.ts`,
 *  `RefreshTarget.gather` in `api/query-refresh.ts`), and a gap in the feed names every label
 *  again. The query function reads no abort signal, so a label that unmounts before or after the
 *  read is sent leaves its address in the read and its answer lands in the cache for any label
 *  that mounts again. */
export const referenceNameQuery = (reference: string) =>
  queryOptions({
    queryKey: ["reference-targets", [reference], LABEL_NAMES_READ],
    queryFn: (): Promise<ReferenceTargetsAnswer> => {
      if (gatheringNames === undefined) {
        gatheringNames = new Map();
        gatheringCapTimer = setTimeout(readGatheredNames, NAME_GATHER_CAP_MS);
      }
      const { promise, reject, resolve } = Promise.withResolvers<ReferenceTargetsAnswer>();
      const wait: NameWait = { reject, resolve };
      const waits = gatheringNames.get(reference);
      if (waits === undefined) {
        gatheringNames.set(reference, [wait]);
      } else {
        waits.push(wait);
      }
      clearTimeout(gatheringQuietTimer);
      gatheringQuietTimer = setTimeout(quietPassed, NAME_GATHER_QUIET_MS);
      return promise;
    },
  });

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

/** The viewer's count of unread threads, from the one-row page's `total`: the sidebar's and the
 *  compact header's one Inbox number counts it beside the work waiting on them. One request per
 *  page load, never the unpaged read below. */
export const myRepliesCountQuery = () =>
  queryOptions({
    queryKey: [...myRepliesKey, "count"],
    queryFn: async () => (await api.listMyReplies({ kind: INBOX_THREAD_KINDS, limit: 1 })).total,
  });

/** The prefix both of the Inbox's thread reads share - its own list and what the reader has
 *  dismissed out of it: what a refresh rule tests the listed rows under, whichever view the page
 *  is on (`api/event-refresh.ts`). */
export const inboxThreadsKey = [...myRepliesKey, "inbox"] as const;

/** Every thread row in the reader's Inbox, in one unpaged read: the Reply and Agent rows of the
 *  list, read or not, less what they have dismissed. A thread stays here until it is dismissed,
 *  so reading one leaves its row where it is. The Inbox page and its drawer read this and
 *  nothing else does - a surface that wants one owner's unread set reads `myRepliesOwnerQuery`
 *  below. */
export const inboxThreadsQuery = () =>
  queryOptions({
    queryKey: [...inboxThreadsKey, "inbox"],
    queryFn: () => api.listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }),
  });

/** What the reader has dismissed out of their Inbox, newest dismissal first, which the View
 *  menu's **Dismissed** draws: `INBOX_DISMISSED_PAGE` rows a page, each next page read from the
 *  last one's `next_cursor` by the list's own **Show more**. */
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

/** Every native project, shared by the shell, project routes, and settings. */
export const projectsQuery = () =>
  queryOptions({
    queryKey: ["projects"],
    queryFn: () => api.listProjects(),
  });

/** The two settings the bar reads before it offers a person's typed words as a new issue: the
 *  label that issue carries and the session it is routed to. One read for the session: the
 *  deployment changes it only by restarting. */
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

/**
 * A project's issue list - plain, or server-filtered by labels - shared by the Board, the List
 * and the issue header's label picker. Every observer sets the query's function,
 * so each one takes it from here. A fetch that starts while a board move on the project is
 * unanswered waits for the answer: until then the server may not have applied the move, and its
 * list would put the card back where it came from.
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
  if (client.isMutating(filters) === 0) {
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
  const unsubscribe = client.getMutationCache().subscribe(() => {
    if (client.isMutating(filters) === 0) {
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
 *  (`APP_QUERY_DEFAULTS`), 30 s like the interval, keeps a remount inside it from asking again. A
 *  repository Dispatch holds no App installation for (`isGitHubTokenUnavailable`) is not asked
 *  again on the interval, and the shared retry rule does not retry it (`isRetryableQueryError`):
 *  no read changes it until a person installs the App, and each read costs an installation
 *  lookup on the App's own rate limit. */
const GITHUB = {
  meta: { github: true },
  refetchInterval: (query: { readonly state: { readonly error: unknown } }) =>
    isGitHubTokenUnavailable(query.state.error) ? false : 30_000,
} as const;

/** The body each delivery view's kind is answered with: the GET route's it mirrors. */
interface DeliveryLiveBodies {
  readonly timeline: DeliveryTimelineWithMeasures;
  readonly measures: DeliveryMeasuresResponse;
  readonly pipeline: DeliveryPipelineResponse;
  /** One issue's Legion state, `GET /api/v1/issues/{key}/legion`'s body: not a delivery view,
   *  but served by the same hub, so `api/legion-issue.ts` subscribes it through `subscribeLive`. */
  readonly legion_issue: LegionIssueResponse;
}

/** The live view's answer, which is the body of the GET route its kind mirrors. Only the views
 *  this page subscribes — timeline, measures and pipeline — are keyed here; the socket serves
 *  other kinds this page does not read. */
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

/** The measures panel's own read for a brushed window, live, under `["delivery"]` beside the
 *  timeline and by the same search and facets. */
export const deliveryMeasuresQuery = (view: DeliveryLiveView & { kind: "measures" }) =>
  queryOptions({
    ...LIVE,
    placeholderData: keepPreviousData,
    queryKey: ["delivery", "measures", view],
    queryFn: (context) => subscribeLive(context, view),
  });

/** One deploy-repository run with every job it ran, read by GET. A live delta that changes the
 *  run invalidates this key, so an open drill-down reads it again. */
export const deliveryRunQuery = (id: number) =>
  queryOptions({
    queryKey: ["delivery", "run", id],
    queryFn: () => api.getDeliveryRun(id),
  });

/** The Pipeline page, live, by `at` so a pinned day is its own subscription. */
export const deliveryPipelineQuery = (view: DeliveryLiveView & { kind: "pipeline" }) =>
  queryOptions({
    ...LIVE,
    queryKey: ["delivery", "pipeline", view],
    queryFn: (context) => subscribeLive(context, view),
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

/** One project's Legion daemon, or `null` for a project that names none — not a failure. Each
 *  project is its own entry: the Settings page's Legion section reads one entry per project
 *  (`useLegionDaemons`), since no route lists them. */
export const legionDaemonQuery = (project: string) =>
  queryOptions({
    queryKey: ["legion-daemon", project],
    queryFn: () => api.getLegionDaemon(project),
  });
