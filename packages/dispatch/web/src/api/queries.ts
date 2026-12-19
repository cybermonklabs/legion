import {
  INBOX_THREAD_KINDS,
  REFERENCE_EXCERPT_RUNES,
} from "@legion/contracts/dispatch-api-constants";

import {
  type Query as CacheEntry,
  hashKey,
  infiniteQueryOptions,
  keepPreviousData,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  type QueryStatus,
  queryOptions,
  replaceEqualDeep,
  skipToken,
} from "@tanstack/react-query";

import type { ComposerOwner } from "../features/conversation/composer-model";
import { credentialPendingQuery } from "../features/credentials/pending";
import { beginInboxFetch, finishInboxFetch } from "../features/inbox/ask-thread-freshness";
import { type FoldStore, storedFoldsByLogin } from "../features/inbox/folded-groups";
import { parseInboxSearch } from "../features/inbox/inbox-route";
import { inboxWords } from "../features/inbox/inbox-search";
import { seedPaneLanding } from "../features/inbox/pane-landing";
import { EVERYONE_FILTER_VALUE } from "../features/inbox/sections";
import { withEntries } from "../features/issue/decision-entries";
import type { AdvancesListing, IssueListing } from "../features/project/issues-table-data";
import {
  INBOX_FILTER_FIELDS,
  issueTabForRoute,
  parseIssuePath,
  parseProjectPath,
  routeIsInbox,
} from "../features/refs/page-routes";
import { buildDispatchReference, documentRoute, parseNodeReference } from "../features/refs/routes";
import { READING_PANE_QUERY } from "../features/shell/useDialog";
import { writesOf } from "../features/writes/write-store";
import type { NamedPress } from "../lib/browser-timings";
import { compareTimestamps, isTimestamp } from "../lib/timestamps";

import {
  api,
  isEventHeadReadFailed,
  isEventHeadUnavailable,
  isFinalGitHubProxyError,
  isUnauthorized,
  landingOpenedComments,
  REFERENCE_TARGETS_MAX,
  REFERENCE_TARGETS_MAX_QUERY_CHARS,
} from "./client";
import { ISSUE_PAGE_ROWS } from "./issue-pages";
import { liveSocketFor } from "./live-socket";
import { setDispatchOrigins } from "./origins";
import { type Query, routeUrl } from "./paths";
import type {
  Artifact,
  ArtifactBlock,
  ArtifactText,
  AskWithTrees,
  AuthenticatedUser,
  CommentWithTrees,
  DecisionEntry,
  DeliveryLiveView,
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DeliveryTimelineWithMeasures,
  DocumentReferenceSummary,
  InboxRow,
  IssueAskRow,
  IssueAskThreadRow,
  IssueDecisions,
  IssueDetails,
  IssueReferenceSummary,
  LandingBoardPage,
  LandingCited,
  LandingDocumentPage,
  LandingInboxOpenedReads,
  LandingInboxPage,
  LandingIssueDocument,
  LandingIssuePage,
  LandingResponse,
  LandingShell,
  LegionIssueResponse,
  MyAgreementRow,
  MyAgreementsResponse,
  MyRepliesResponse,
  ReferenceTarget,
} from "./types";

/** The signed-in principal, which every surface reads under this one key; it names the person by
 *  lowercase email, the form issue assignees carry. While it answers `EVENT_HEAD_UNAVAILABLE` it
 *  is asked again for as long as that lasts (`queryRetry`), so the shell shows its skeleton,
 *  never the error page.
 *
 *  The COLD read is the landing (at the end of this file): one request that answers the viewer,
 *  the shell and the page the browser is loading, and seeds each part under the key its own
 *  route already uses. `AuthGate` holds the tree behind this one pending query, so that read is
 *  the page's first wave and whatever the answer does not carry is its second. A Dispatch older
 *  than that route answers 404, and the read falls back to `/auth/whoami` and seeds nothing,
 *  which leaves every page reading as it read before.
 *
 *  A WARM read of this key is `/auth/whoami` and nothing more. This key is not only the cold
 *  read: `AuthGate` keeps an observer on it for the whole session, under `refetchOnWindowFocus`
 *  and a 30,000 ms `staleTime` (`main.tsx`), and it is the "am I still signed in?" probe. News
 *  that who is signed in may have changed asks it again through `askSignInAgain`
 *  (`query-client.ts`), never a bare invalidation: `api/live-socket.ts` calls it on a refused or
 *  closed socket, `features/writes/write-store.ts` twice - awaited inline in a write's 401 path,
 *  and on a `409 LOGIN_CHANGED` refusal - and `app.tsx` twice, on a cross-tab sign-in change and
 *  when the read of a gone holder's sign-in (`heldWritesOfGoneHolder`) names someone else. Each
 *  of those cancels a check still out, whose answer it never reads, and costs one
 *  `GET /auth/whoami`. A landing in their place would be about twenty server-side reads and a
 *  re-seed of some twenty cache keys to answer a question the viewer's own route answers in one.
 *  The landing is the read a cold page makes, which is what the route's own head calls it, so it
 *  is made where the client holds no viewer yet and nowhere else.
 *
 *  What makes a read cold is this key holding no viewer, which is exactly the state a page load
 *  starts in and the state a sign-out leaves behind: the sign-out's `resetQueries` on this key
 *  drops its data and refetches at once (`app.tsx`), so the next person to sign in here lands on
 *  a cold read and gets their own page seeded. A refetch of a key that still holds a viewer
 *  keeps that data while it runs (TanStack Query leaves `data` in place during a refetch), so
 *  the two cases cannot be confused. */
export const whoAmIQuery = () =>
  queryOptions({
    queryKey: ["whoami"],
    queryFn: (context) => {
      const { client, queryKey } = context;
      if (client.getQueryData<AuthenticatedUser>(queryKey) !== undefined) return api.whoAmI();
      // Read on the cold branch alone: `api.whoAmI` takes no signal, and query-core cancels a
      // fetch that read its signal when the last observer unmounts (`boardMovesSettled`).
      return readLanding(client, window.location.pathname, window.location.search, context.signal);
    },
  });

/** Every ask the viewer can see, as the Inbox lists them. The Inbox page and its drawer read it,
 *  and nothing else does: a surface that counts asks reads a count read under `myAsksKey`. */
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

/** The issues the reader pinned (`GET /api/v1/issues`, asked for the pinned ones), which the
 *  navigation rail lists (`features/sidebar/Sidebar.tsx`). A pin or an unpin in the issue header
 *  refreshes this exact key however its write settled (`features/issue/IssueHeader.tsx`). */
export const pinnedIssuesQuery = () =>
  queryOptions({
    queryKey: ["issues", "pinned"],
    queryFn: () => api.listIssues({ pinned: true }),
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

/** The issue's message threads (`GET /api/v1/issues/{key}/messages` with no page), under the key
 *  the feed's rules refresh (`["issue-messages", key]`): the outline, the Conversation, the
 *  history and the composer each read this one list. */
export const issueMessagesQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-messages", key],
    queryFn: () => api.listIssueMessages(key),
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

/**
 * The structural sharing of the decisions read, by each entry's address (`ref`) rather than by
 * its place. An answer can hold an entry at another place than the answer before it did, as when
 * an edit of one decision moves that decision after the others, and TanStack's own sharing, which
 * matches the old answer to the new one place by place, would then hand each entry that moved a
 * new object: a card drawn from it makes the readings of its heading and its text again and
 * paints them again, which replaces the nodes a reader has scrolled, selected or focused in.
 * Here each entry whose new value is deep-equal to the one the read held under its address keeps
 * that object, and one that changed keeps the parts the two hold alike (`replaceEqualDeep`). The
 * new answer alone says which entries there are and in what order, so an entry it no longer holds
 * is gone. Every other member of the read is shared as TanStack shares it, and so is an answer
 * where either side holds no list of entries.
 */
function shareEntriesByRef(previous: unknown, next: unknown): unknown {
  const before = previous as IssueDecisions | undefined;
  const after = next as IssueDecisions | undefined;
  const held = before?.entries;
  const fresh = after?.entries;
  if (after === undefined || !Array.isArray(held) || !Array.isArray(fresh)) {
    return replaceEqualDeep(previous, next);
  }
  const byRef = new Map<string, DecisionEntry>();
  for (const entry of held) byRef.set(entry.ref, entry);
  const entries = fresh.map((entry) => {
    const old = byRef.get(entry.ref);
    return old === undefined ? entry : replaceEqualDeep(old, entry);
  });
  // The held entries stand in for the new ones, so the rest of the read is shared without
  // matching the entries place by place.
  const rest = replaceEqualDeep(previous, { ...after, entries: held });
  return entries.length === held.length && entries.every((entry, index) => entry === held[index])
    ? rest
    : { ...rest, entries };
}

/** The issue's decisions view (`GET /api/v1/issues/{key}/decisions`) with its `entries`,
 *  whichever release's server answered it (`withEntries`). Every reader of an issue's decisions
 *  reads this one entry: the Decisions tab (`features/issue/DecisionsPanel.tsx`) and the spec's
 *  stale-block marks (`features/doc/spec-marks.ts`) of today's issue page, the margin's decision
 *  cards (`features/margin/useMarginItems.ts`), Dashboard (`features/dashboard/`), and the new
 *  issue page's outline (`useIssueTree.ts`, `outline-reads.ts`), decision actions
 *  (`DecisionActions.tsx`), Spec view (`spec-filter/SpecFilterBody.tsx`) and Decisions view
 *  (`decisions-filter/decisions-entries.ts`), under `features/issue-page/`. The stale-block marks
 *  and the margin's cards hold it with their own `enabled` until they show what it answers. Each
 *  entry is shared with the answer before by its address (`shareEntriesByRef`). */
export const issueDecisionsQuery = (key: string) =>
  queryOptions({
    queryKey: ["decisions", key],
    queryFn: async (): Promise<IssueDecisions> =>
      // kept for one release: compat-objects
      withEntries(await api.getIssueDecisions(key), key),
    structuralSharing: shareEntriesByRef,
  });

/** Whose list a read names, where an issue and a project document each keep one of their own -
 *  their comments, their asks, their subscribers, their unread threads: the issue by its key,
 *  or the document by its artifact's id. */
export type ListOwner = { readonly issue: string } | { readonly artifact: string };

/** The list owner of a composer that writes on an issue or in a project document: the issue by
 *  its key, or the document by its artifact's id. */
export function listOwnerOf(owner: Exclude<ComposerOwner, { kind: "session" }>): ListOwner {
  return owner.kind === "issue" ? { issue: owner.issueKey } : { artifact: owner.artifactId };
}

/** The owner's whole comment list: the issue's (`GET /api/v1/issues/{key}/comments`), or a
 *  project document's own (`GET /api/v1/artifacts/{id}/comments`). The margin
 *  (`features/margin/useMarginItems.ts`), the issue's Conversation
 *  (`features/conversation/ConversationTab.tsx`), an Inbox thread on one of the comments
 *  (`features/inbox/ThreadBody.tsx`) and the comment a project document's address names
 *  (`features/artifacts/ArtifactDocument.tsx`) read one owner's list under one entry, so the
 *  list is read once for all of them. An issue's document has a narrower list under
 *  `["comments", key, artifact]` - the comments anchored in that one document - which is a read
 *  of its own. The owner takes `undefined` for the margin, whose own `enabled` holds the read
 *  until it has one.
 *
 *  One factory for both owners, and not one for each, because most of its readers draw either
 *  owner's list and choose between them by the owner they were given. With one factory for each
 *  owner every such reader would make that choice again, and `useQuery` does not compile over
 *  it: the two keys differ in type, and for the asks below the two answers do too. */
export const ownerCommentsQuery = (owner: ListOwner | undefined) =>
  queryOptions({
    queryKey:
      owner === undefined || "issue" in owner
        ? ["comments", owner?.issue]
        : ["artifact", owner.artifact, "comments"],
    queryFn: readOwnerComments(owner),
  });

/** The read of `owner`'s whole comment list (`ownerCommentsQuery`): the list an Inbox landing
 *  wrote after the rest of its answer where its entry still holds it (`takeLaterComments`), and
 *  else the owner's route, timed for `press` where an Inbox open times it (`ThreadBody`). Every
 *  reader of the key reads through it, so whichever reader's fetch comes first takes the list
 *  from the landing. Where the entry holds no list it answers with the route's own promise, so
 *  the read settles as soon as the route does. Typed by the cache's general key, so the entry
 *  `deferComments` builds before the list's first read carries this read too. */
export function readOwnerComments(owner: ListOwner | undefined, press?: NamedPress) {
  return ({ client, queryKey }: QueryFunctionContext) => {
    if (owner === undefined) throw new Error("A comments read needs its issue or document.");
    const route = () =>
      "issue" in owner
        ? api.listComments(owner.issue, undefined, press)
        : api.listArtifactComments(owner.artifact, press);
    const later = takeLaterComments(client, queryKey);
    // A list that did not come whole from the landing's body is the route's to answer.
    return later === undefined
      ? route()
      : later().then((list) => list as CommentWithTrees[], route);
  };
}

/** The comment lists an Inbox landing wrote after the rest of its answer
 *  (`landingOpenedComments`), each held for the entry of its key until that entry's first read
 *  takes it, so a list costs the page no parse before its column asks for it. */
const laterComments = new WeakMap<CacheEntry, () => Promise<unknown>>();

/** Holds `read` for the first read of `owner`'s comments. The entry is made now, so an event that
 *  invalidates the key before that read marks it, and the read then reads the route rather than a
 *  list older than the event. It is built with the list's own read, so a refresh of the entry
 *  before that first read reads the route. */
function deferComments(client: QueryClient, owner: ListOwner, read: () => Promise<unknown>) {
  const entry = client.getQueryCache().build<unknown, Error, unknown, QueryKey>(client, {
    queryFn: readOwnerComments(owner),
    queryKey: ownerCommentsQuery(owner).queryKey,
  });
  laterComments.set(entry, read);
}

function takeLaterComments(
  client: QueryClient,
  queryKey: QueryKey
): (() => Promise<unknown>) | undefined {
  const entry = client.getQueryCache().find({ exact: true, queryKey });
  if (entry === undefined) return undefined;
  const read = laterComments.get(entry);
  laterComments.delete(entry);
  return entry.state.isInvalidated ? undefined : read;
}

/** Every ask of the owner in every state: the issue's, each with its newest reply and without
 *  its thread (`GET /api/v1/issues/{key}/asks?state=all`), or a project document's own
 *  (`GET /api/v1/artifacts/{id}/asks?state=all`). A document that belongs to an issue keeps its
 *  asks on the issue. The document's decision blocks (`features/doc/ProofDocument.tsx`) and the
 *  Inbox's reading column (`features/inbox/ReadingPane.tsx`) read who asked from these, and the
 *  server's read of a block's ask (`servedAskOfBlock`). The margin
 *  (`features/margin/useAnsweredAsks.ts`), the issue page's outline
 *  (`features/issue-page/useIssueTree.ts`, with its failed-read lines in `issue-tree-reads.ts` and
 *  its writer in `outline-writer.tsx`) and its pins (`features/issue-page/IssuePins.tsx`) draw
 *  them. The issue's list is unpaged, so only a reader that draws the threads asks for them: the
 *  Conversation does, under a key of its own beneath the issue's (`issueAskThreadsQuery`), so a
 *  refresh of the issue's key reaches that read too. The owner takes `undefined` for the margin,
 *  whose own `enabled` holds the read until it has one. One factory for both owners, for the
 *  reason `ownerCommentsQuery` gives. */
export const ownerAsksQuery = (owner: ListOwner | undefined) =>
  queryOptions({
    queryKey:
      owner === undefined || "issue" in owner
        ? ["asks", owner?.issue]
        : ["artifact", owner.artifact, "asks"],
    // The issue's rows carry more fields than the document's, and AskWithTrees declares the
    // optional write_recipients of a write's answer, so neither list type is the other's subtype
    // and the read's answer is named here as the type both lists are assignable to.
    queryFn: (): Promise<AskWithTrees[]> => {
      if (owner === undefined) throw new Error("An asks read needs its issue or document.");
      return "issue" in owner
        ? api.listIssueAsks(owner.issue, "all")
        : api.listArtifactAsks(owner.artifact, "all");
    },
  });

/** The issue's open asks, each with its newest reply and without its thread
 *  (`GET /api/v1/issues/{key}/asks?state=open`), under a key beneath the issue's asks, so an ask
 *  event's refresh of the prefix `["asks", key]` (`api/event-refresh.ts`) reaches it. Dashboard's
 *  list, the new issue page's header count and its Details read it
 *  (`features/dashboard/useWaitingItems.ts`). */
export const openAsksQuery = (key: string) =>
  queryOptions({
    queryKey: ["asks", key, "open"],
    queryFn: () => api.listIssueAsks(key, "open"),
  });

/** The issue's asks in every state, each with its newest reply and its thread
 *  (`GET /api/v1/issues/{key}/asks?state=all&thread=1`), under a key beneath the issue's asks, so
 *  an ask event's refresh of the prefix `["asks", key]` (`api/event-refresh.ts`) reaches it. The
 *  Conversation draws each ask's card whole from it (`features/conversation/ConversationTab.tsx`),
 *  and the new issue page's Details reads a focused question's thread from it without a read of
 *  its own (`features/issue-page/FocusedNodeFacts.tsx`). A landing at the Conversation seeds it
 *  (`seedIssuePage`). */
export const issueAskThreadsQuery = (key: string) =>
  queryOptions({
    queryKey: ["asks", key, "thread"],
    queryFn: () => api.listIssueAskThreads(key, "all"),
  });

/** The comments of one document `artifact` a decision of the issue stands in, which hold the
 *  Changes asked of it: one document's comments, never the issue's whole list, read through the
 *  issue's route (`GET /api/v1/issues/{key}/comments?artifact=<id>`), since the document's own
 *  refuses an issue's document (`400 ARTIFACT_LINKED`). A comment event's refresh of the prefix
 *  `["comments", key]` reaches it. Dashboard's list and the new issue page's header count read
 *  it for each document `changeDocumentIds` names (`features/dashboard/useWaitingItems.ts`). */
export const decisionChangesQuery = (key: string, artifact: string) =>
  queryOptions({
    queryKey: ["comments", key, { artifact }],
    queryFn: () => api.listComments(key, artifact),
  });

/** Who follows the owner (`GET /api/v1/issues/{key}/subscribers`,
 *  `GET /api/v1/artifacts/{id}/subscribers`), under one `["subscribers"]` prefix by the issue's
 *  key or the document's id. The issue header (`features/issue/IssueHeader.tsx`), the project
 *  document page (`features/document/DocumentPage.tsx`) and an Inbox card's recipients
 *  (`features/inbox/AskRecipients.tsx`) read one owner's list under one entry, so a removal from
 *  any of them refreshes the others, and the event feed refreshes the same key on a
 *  `subscription.removed` (`api/event-refresh.ts`). The owner takes `undefined` for a reader
 *  that does not know it yet, whose own `enabled` holds the read until it does. */
export const ownerSubscribersQuery = (owner: ListOwner | undefined) =>
  queryOptions({
    queryKey: [
      "subscribers",
      owner === undefined ? undefined : "issue" in owner ? owner.issue : owner.artifact,
    ],
    queryFn: () => {
      if (owner === undefined) throw new Error("A subscribers read needs its issue or document.");
      return "issue" in owner
        ? api.getIssueSubscribers(owner.issue)
        : api.getArtifactSubscribers(owner.artifact);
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
 *  reads a handoff's body when expanded. A landing at the Conversation seeds it
 *  (`seedIssuePage`). */
export const handoffsQuery = (key: string) =>
  queryOptions({
    queryKey: ["handoffs", key],
    queryFn: () => api.listHandoffs(key),
  });

/** The first event of one issue's log after `lastReadSeq`, the reader's read mark
 *  (`GET /api/v1/issues/{key}/events?after=&limit=1`): the moment the reader's unread starts,
 *  which the Conversation marks its unread conversations from
 *  (`features/conversation/ConversationTab.tsx`). The issue's history
 *  (`features/issue-page/IssueHistory.tsx`) reads the same key, so the cache is shared: its time
 *  tells whether a thread is new, since the history's filtered log leaves out the events that
 *  write a post, and so the event of every thread's first turn. */
export const issueUnreadBoundaryQuery = (key: string, lastReadSeq: number) =>
  queryOptions({
    queryKey: ["events", key, "unread-boundary", lastReadSeq],
    queryFn: () => api.getIssueEvents(key, { after: lastReadSeq, limit: 1 }),
  });

/** The newest event of one issue's log (`GET /api/v1/issues/{key}/events?limit=1&order=desc`):
 *  the issue's head, which a dwell on the end of the conversation marks the issue read through -
 *  today's Conversation (`features/conversation/ConversationTab.tsx`) and the new page's end of
 *  the outline (`features/issue-page/IssueReadMark.tsx`) read the one key. */
export const issueHeadEventQuery = (key: string) =>
  queryOptions({
    queryKey: ["events", key, "head"],
    queryFn: () => api.getIssueEvents(key, { limit: 1, order: "desc" }),
  });

/** The live blocks of one document (`GET /api/v1/artifacts/{id}/blocks`): the document's own
 *  reference panel, the Plan tab's task list and the Spec tab's marks of what changed since the
 *  reader's last visit (`features/doc/spec-marks.ts`) read the same key, so a tab opened after
 *  the document finds it answered. */
export const artifactBlocksQuery = (id: string) =>
  queryOptions({
    queryKey: ["artifact", id, "blocks"],
    queryFn: () => api.getArtifactBlocks(id),
  });

/** One document with its versions (`GET /api/v1/artifacts/{id}`): the live document
 *  (`features/doc/ProofDocument.tsx`) and the Inbox's reading column
 *  (`features/inbox/PaneDocument.tsx`, `features/inbox/ReadingPane.tsx`) read this one entry,
 *  and a version named on the page is written into it. It is declared here, beside the landing
 *  that seeds it, and not in a reader's module: the entry imports this file, and a factory it
 *  imported from a reader's module would bring that whole module into the entry. */
export const artifactQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: ["artifact", artifactId],
    queryFn: () => api.getArtifact(artifactId),
  });

/** The live document's text as the server reads it now (`GET /api/v1/artifacts/{id}/text`), with
 *  `asks`, each ask block's state and answer as the server reads them (`Dispatch-Asks: 1`). A
 *  read of it decides whether the editor may connect: the server answers `409 DOC_SCHEMA` for a
 *  stored tree outside the Proof schema. The live document (`features/doc/ProofDocument.tsx`),
 *  the Inbox's reading column (`features/inbox/PaneDocument.tsx`, and `ReadingPane.tsx` for the
 *  server's read of a version's ask blocks) and a reference's hover card (`artifactTextQuery` in
 *  `features/refs/reference-target.ts`) read it under this one key. It is declared here, beside
 *  the landing that seeds it, and not in `ProofDocument`: the entry imports this file, and
 *  importing the factory from there would bring the whole document module into the entry. */
export const liveTextQueryOptions = (artifactId: string) =>
  queryOptions({
    queryKey: ["artifact", artifactId, "text"],
    queryFn: () => api.getArtifactText(artifactId),
  });

/** An admission read of a live document's text started before the editor's own code arrived
 *  (`startAdmissionRead`), and what decides whether the editor's admission may still take it. */
interface EarlyAdmission {
  /** The address the read was started at. */
  readonly pathname: string;
  /** The cache entry the read writes. */
  readonly query: CacheEntry | undefined;
  readonly read: Promise<ArtifactText>;
}

/** The admission reads started ahead of their editor, by document, each until an admission
 *  takes it (`admissionTextRead`). */
const earlyAdmissions = new Map<string, EarlyAdmission>();

/** One fresh read of the document's live text, whatever the key holds (`staleTime: 0`); a read
 *  already out under the key is that same read, and no second one is sent. */
function freshLiveText(client: QueryClient, artifactId: string): Promise<ArtifactText> {
  return client.fetchQuery({ ...liveTextQueryOptions(artifactId), staleTime: 0 });
}

/** The cache entry of the document's live text, found by its key's hash, as the cache files it
 *  (the app sets no `queryKeyHashFn`), and not by a scan of the whole cache. */
function liveTextEntry(client: QueryClient, artifactId: string): CacheEntry | undefined {
  return client.getQueryCache().get(hashKey(liveTextQueryOptions(artifactId).queryKey));
}

/** Whether the editor's admission of `artifactId` may take `early` as its own read: at the
 *  address the read was started at, while the cache still holds the entry that read wrote - the
 *  entry a change of sign-in empties, and that nobody reading the text for the cache's whole
 *  `gcTime` drops - and no event has invalidated it since. */
function takesEarlyAdmission(
  client: QueryClient,
  artifactId: string,
  early: EarlyAdmission
): boolean {
  const entry = liveTextEntry(client, artifactId);
  return (
    early.pathname === window.location.pathname &&
    entry !== undefined &&
    entry === early.query &&
    !entry.state.isInvalidated
  );
}

/**
 * Starts the live editor's admission read of `artifactId`'s text (`admissionTextRead`) before the
 * editor's own code has arrived, so a late chunk delays the editor and adds no wave of reads. It is
 * that admission's own read, made fresh after the landing has answered, never the text the landing
 * carried: the editor's admission takes it, in flight or answered, in place of a read of its own.
 * Called by what draws a page's reads while its code is on its way
 * (`features/shell/PageReads.tsx`), for exactly the document the page admits as it mounts. A read
 * already started that the admission may still take is not started again.
 */
export function startAdmissionRead(client: QueryClient, artifactId: string): void {
  const started = earlyAdmissions.get(artifactId);
  if (started !== undefined && takesEarlyAdmission(client, artifactId, started)) return;
  const read = freshLiveText(client, artifactId);
  // The admission reads a refusal as its own answer; until one takes the read, nothing does.
  read.catch(() => undefined);
  // A read whose cache entry is gone - emptied at a change of sign-in, or dropped once nobody has
  // read the text for the cache's `gcTime` - can never be taken (`takesEarlyAdmission`), so it is
  // let go here rather than holding its text and that entry for the rest of the session. One at
  // another address, or invalidated since, keeps its entry, and may be taken again.
  for (const [id, early] of earlyAdmissions) {
    if (liveTextEntry(client, id) !== early.query) earlyAdmissions.delete(id);
  }
  earlyAdmissions.set(artifactId, {
    pathname: window.location.pathname,
    query: liveTextEntry(client, artifactId),
    read,
  });
}

/**
 * The live editor's admission read of `artifactId`'s text (`features/doc/ProofDocument.tsx`,
 * `admit`): a fresh read, whatever the key holds, whose answer alone decides whether the editor
 * connects. The first admission takes the read `startAdmissionRead` started for the document,
 * still out or answered, where it may (`takesEarlyAdmission`); every other admission - a later
 * one, a socket refused as outside the schema, a blocked one admitted again - reads afresh.
 */
export function admissionTextRead(client: QueryClient, artifactId: string): Promise<ArtifactText> {
  const early = earlyAdmissions.get(artifactId);
  earlyAdmissions.delete(artifactId);
  return early !== undefined && takesEarlyAdmission(client, artifactId, early)
    ? early.read
    : freshLiveText(client, artifactId);
}

/** Which version of a document the reader last read (`GET /api/v1/me/documents/{id}/read`),
 *  which is what marks the blocks that changed since; the visit's own record of what it showed
 *  is written back under this key when it lands (`features/doc/spec-marks.ts`). */
export const documentReadQuery = (id: string) =>
  queryOptions({
    queryKey: ["document-read", id],
    queryFn: () => api.getDocumentRead(id),
  });

/** A project document by the `project/slug` its address names
 *  (`GET /api/v1/projects/{key}/artifacts/{slug}`): the read the document page holds everything
 *  else behind until it names the document's id (`features/document/useProjectArtifact.ts`).
 *  The event feed refreshes the `["artifact-ref"]` prefix when a document changes, by the id
 *  this read answers, since the event names no slug (`api/event-refresh.ts`). The route takes
 *  `undefined` for an address that names no document, whose own `enabled` holds the read. */
export const projectArtifactQuery = (
  route: { readonly project: string; readonly slug: string } | undefined
) =>
  queryOptions({
    queryKey: ["artifact-ref", `${route?.project}/${route?.slug}`],
    queryFn: () => {
      if (route === undefined) throw new Error("A project document read needs its address.");
      return api.getProjectArtifact(route.project, route.slug);
    },
  });

/** What a query builder says of its single read (`singleRead`) beyond where it is sent: each mark
 *  is set or left out. */
export interface SingleReadMarks {
  /** The read's answer can make more reads - a question map, whose answer names the asks its
   *  `#id`s read, and a block's graph read, whose 404 for a block of a post reads that post -
   *  which its readers hold the page's reads for, so a page that gathers its reads sends it
   *  whatever holds. */
  readonly enables?: true;
  /** No event announces a change of the read's record - an agent conversation's file, whose
   *  upload only the uploader's own browser refreshes (`refreshOwnerArtifacts`) - so a page that
   *  gathers its reads keeps the staleness and the focus rule the query is given, where
   *  `EVENT_FRESH` would never read it again (`readTogetherOptions`). */
  readonly unannounced?: true;
}

/** The single read a query of a drawn reference makes, as the path and query its client sends it
 *  at (`routeUrl`, the one writer of the client's own request URLs), under the query's `meta`: a
 *  page that gathers its reads (`ReadsTogether`) sends that read inside a read of several records
 *  (`readTogetherOptions`), whose member is what the single read answers. The marks its builder
 *  gives (`SingleReadMarks`) say how such a page sends the read and reads it again. A query whose
 *  values are not all known yet names none, as its single read would address no record. It is
 *  declared here, beside the reference reads the landing seeds, which name theirs with it, for
 *  the import cycle `referencesQuery` says. */
export function singleRead(
  pattern: string,
  params: Readonly<Record<string, string | undefined>>,
  query?: Readonly<Record<string, string | undefined>>,
  { enables, unannounced }: SingleReadMarks = {}
): {
  meta?: {
    readonly referenceRead: string;
    readonly referenceReadEnables?: true;
    readonly referenceReadUnannounced?: true;
  };
} {
  const values = [...Object.values(params), ...Object.values(query ?? {})];
  if (values.some((value) => value === undefined || value === "")) return {};
  return {
    meta: {
      referenceRead: routeUrl(pattern, params, query),
      ...(enables === undefined ? {} : { referenceReadEnables: enables }),
      ...(unannounced === undefined ? {} : { referenceReadUnannounced: unannounced }),
    },
  };
}

/** `GET /api/v1/references?to=<reference>`: the node a reference names and the edges pointing at
 *  it, read by the Referenced by panel and, for a block, by the reference's title and card. It is
 *  declared here, beside the landing that seeds a document page's panel, and not in
 *  `features/refs/reference-target.ts`: that module imports this file, so this file importing it
 *  back would be an import cycle. */
export const referencesQuery = (reference: string | undefined) =>
  queryOptions({
    queryKey: ["references", "to", reference] as const,
    queryFn: () => api.getReferences(reference ?? ""),
    ...singleRead("/api/v1/references", {}, { to: reference }),
  });

/**
 * Window focus fetches a summary or block read again only while it is in error, so a read that
 * failed (a 503 past its retries) recovers on the open page while a healthy one stays quiet. It
 * is fetched even over the data it holds, which an event's refetch that failed leaves fresh by
 * age (`staleTime: Infinity`).
 */
export const refetchFailedOnFocus = (query: {
  readonly state: { readonly status: QueryStatus };
}) => (query.state.status === "error" ? "always" : false);

/** What a reference to an issue, or to one of its documents, shows: the issue's title and status
 *  and each document's name, kind, latest version and whether it is the spec
 *  (`GET /issues/{key}/summary`). Fetched again only by an event that can change it, or on focus
 *  after it failed. A landing seeds it for each issue its page's texts cite (`seedCited`). */
export const issueSummaryQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["issue-summary", key],
    queryFn: () => api.getIssueSummary(key ?? ""),
    ...singleRead("/api/v1/issues/{key}/summary", { key }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

/** What a reference to a project document shows: its name, kind and latest version
 *  (`GET /projects/{key}/artifacts/{slug}/summary`). Fetched again only by an event that can
 *  change it, or on focus after it failed. A landing seeds it for each project document its
 *  page's texts cite (`seedCited`). */
export const documentSummaryQuery = (project: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["doc-summary", project, slug],
    queryFn: () => api.getProjectDocumentSummary(project ?? "", slug ?? ""),
    ...singleRead("/api/v1/projects/{key}/artifacts/{slug}/summary", { key: project, slug }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

/** One issue message and its replies, as the Conversation's landing and Dashboard's thread read
 *  it (`GET /issues/{key}/messages/{id}`), and a reference and the hover card under their own
 *  options (`messageReferenceQuery`). The issue page's landing seeds it for each thread of the
 *  issue's messages, the entry that route answers for the thread's root. Outside the `["issue"]`
 *  prefix, so a refresh of issue details leaves it alone. */
export const messageQuery = (key: string | undefined, id: string | undefined) =>
  queryOptions({
    queryKey: ["issue-message", key, id],
    queryFn: () => api.getMessage(key ?? "", id ?? ""),
    ...singleRead("/api/v1/issues/{key}/messages/{id}", { id, key }),
  });

/** One comment with its replies (`GET /comments/{id}`), which a reference and Dashboard's thread
 *  read it by; the issue page's landing seeds it for each unread comment thread of the issue. */
export const commentQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: ["comment", id],
    queryFn: () => api.getComment(id ?? ""),
    ...singleRead("/api/v1/comments/{id}", { id }),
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

/** What a names read (`referenceTargetsQuery`) holds: one member per address it names, and with
 *  `cites` one more for each address the words of a block among them cite. */
export interface ReferenceTargetsAnswer {
  readonly targets: readonly ReferenceTarget[];
}

/** What the cache holds under `queryKey`, unless an event has marked it for a read again
 *  (`refreshQueries`): a held answer a refresh reached is no answer of now. */
function heldData<T>(client: QueryClient, queryKey: QueryKey): T | undefined {
  const state = client.getQueryState<T>(queryKey);
  return state === undefined || state.isInvalidated ? undefined : state.data;
}

/** The one member a summary names `address` by, where its name is within the read's cut
 *  (`REFERENCE_EXCERPT_RUNES`; the server leaves a name no longer than it whole): what
 *  `GET /api/v1/reference-targets` answers for an issue - its title and its status - and for an
 *  issue's spec or document and a project document - its name. A longer name is read from the
 *  server, which cuts it where no reference crosses the cut. */
function summaryMember(
  address: string,
  kind: "artifact" | "issue",
  name: string,
  status?: string
): readonly ReferenceTarget[] | undefined {
  if ([...name].length > REFERENCE_EXCERPT_RUNES) return undefined;
  return [{ gone: false, kind, name, ref: address, ...(status === undefined ? {} : { status }) }];
}

/**
 * What the cache holds that a names read takes for `address` in place of asking for it, whatever
 * part of a landing seeded it: its member first, then, where it is that address's own `cites`
 * read, a member for each address that member's words cite. Undefined where the cache holds none,
 * or holds one an event has marked for a read again (`heldData`). `own` is the key of the read
 * asking, which takes no answer of its own as held.
 *
 * - **That address's own `cites` read**: what `GET /api/v1/reference-targets?ref=<address>&cites=1`
 *   answers, which the issue page's landing seeds for what its outline and Dashboard name
 *   (`page.issue.reference_targets`). A read of one address without `cites` is no seed of a
 *   landing's, and stands for nothing here: a page reads such a set on its own (`useIssueTree`'s
 *   one more read), and its answer of a moment ago is no answer for the read that comes to name
 *   the address in its stead.
 * - **A summary**: an issue's (`issueSummaryQuery`) for the issue, its spec or one of its
 *   documents named whole, and a project document's (`documentSummaryQuery`), which a landing
 *   seeds for what its page's texts cite (`page.<page>.cited`): the member that read answers for
 *   them is the summary's title and status, or the document's name (`summaryMember`).
 */
function heldReferenceTargets(
  client: QueryClient,
  address: string,
  own: string
): readonly ReferenceTarget[] | undefined {
  const { queryKey } = referenceTargetsQuery([address], { cites: true });
  if (hashKey(queryKey) !== own) {
    const answer = heldData<ReferenceTargetsAnswer>(client, queryKey);
    if (answer?.targets[0]?.ref === address) return answer.targets;
  }
  const route = parseNodeReference(address);
  if (route === undefined || ("block" in route && route.block !== undefined)) return undefined;
  if (route.kind === "issue" || route.kind === "spec" || route.kind === "artifact") {
    if (route.kind === "artifact" && route.version !== undefined) return undefined;
    const summary = heldData<IssueReferenceSummary>(client, issueSummaryQuery(route.key).queryKey);
    if (summary === undefined) return undefined;
    if (route.kind === "issue")
      return summaryMember(address, "issue", summary.title, summary.status);
    const document = (summary.documents ?? []).find((candidate) =>
      route.kind === "spec" ? candidate.primary : candidate.slug === route.slug
    );
    return document === undefined ? undefined : summaryMember(address, "artifact", document.name);
  }
  if (route.kind === "document" && route.item === undefined && route.version === undefined) {
    const summary = heldData<DocumentReferenceSummary>(
      client,
      documentSummaryQuery(route.project, route.slug).queryKey
    );
    return summary === undefined ? undefined : summaryMember(address, "artifact", summary.name);
  }
  return undefined;
}

/** Each requested member in key order, followed by each cited member not already requested,
 *  once: the order both the route and an answer assembled from landing seeds use. */
function referenceTargetsAnswer(
  named: readonly string[],
  members: ReadonlyMap<string, ReferenceTarget>,
  cited: readonly ReferenceTarget[]
): ReferenceTargetsAnswer {
  const answered = named.flatMap((ref) => members.get(ref) ?? []);
  const seen = new Set(named);
  for (const member of cited) {
    if (seen.has(member.ref)) continue;
    seen.add(member.ref);
    answered.push(member);
  }
  return { targets: answered };
}

/** What the `dispatch://` references a page names point at (`GET /api/v1/reference-targets`): a
 *  page that names many references reads their names with this query, in as few requests as
 *  both bounds of one request allow. The key holds the references themselves, sorted, so two
 *  surfaces naming the same set share one answer and a set that grows by one is a read of its
 *  own rather than a stale hit. An empty set is never read: `enabled` is off, because a read of
 *  nothing still costs a request.
 *
 *  It is the page's one name lookup: an address whose answer the cache already holds - its own
 *  names read, or the summary a landing seeded for it (`heldReferenceTargets`) - is answered from
 *  there, and only the rest are asked for, so a page whose landing carried every name it draws
 *  sends no names read at all. The cache is read after the code that started the read has run to
 *  its end: an event's refresh (`refreshQueries`) marks and starts each read it reaches in turn, in
 *  one synchronous loop, and the `await Promise.resolve()` at the query's start puts its read of
 *  the cache past that loop, so an answer the same event reaches after this read has started is
 *  marked already and never taken as held.
 *
 *  `initialFrom` lets a reader use that same held answer on its first render where every address
 *  is already held. The outline's early and mounted readers share this rule: a task's words
 *  carried by the landing must name their sessions in that render, not after a cache-only fetch
 *  and its observer notification. A partial set supplies no initial answer. Actual fetches keep
 *  the wait past an event's refresh loop above; a render runs only after that loop has ended.
 *
 *  A set past either bound of one request is read in batches (`referenceTargetBatches`), every
 *  address named in exactly one of them, so a page naming more references than one request
 *  carries draws every row with its words. The bounds are the server's cap
 *  (`REFERENCE_TARGETS_MAX`, which it refuses with `400 CAP_EXCEEDED`) and the client's budget
 *  for the request line (`REFERENCE_TARGETS_MAX_QUERY_CHARS`), which a full batch of comment or
 *  message addresses passes. A set inside both bounds is one request. The batches are built
 *  when the query runs, not when its options are made.
 *
 *  `cites` asks each batch for what the words of a block it names cite too (`cites=1`), after the
 *  members it names: the new issue page's outline and Dashboard draw a plan task's words from this
 *  answer, and read the names of what those words cite in the same read. Its key is the set's
 *  with `"cites"` after it, since its answer holds more, so it shares no answer with a read of
 *  the same set that does not ask. The event feed's rules read the set at the key's second place
 *  either way, and the members of a `cites` read's answer too, since no key holds the addresses
 *  of the members it adds (`api/event-refresh.ts`). The answer holds the member of each address
 *  in the set's order, then each cited member whose address the set does not name, once, as the
 *  server answers one request.
 */
export const referenceTargetsQuery = (
  refs: readonly string[],
  {
    cites = false,
    initialFrom,
  }: { readonly cites?: boolean; readonly initialFrom?: QueryClient } = {}
) => {
  const named = [...new Set(refs)].sort();
  const queryKey = cites ? ["reference-targets", named, "cites"] : ["reference-targets", named];
  return queryOptions({
    enabled: named.length > 0,
    initialData:
      initialFrom === undefined || named.length === 0
        ? undefined
        : () => {
            const own = hashKey(queryKey);
            const members = new Map<string, ReferenceTarget>();
            const cited: ReferenceTarget[] = [];
            for (const ref of named) {
              const targets = heldReferenceTargets(initialFrom, ref, own);
              if (targets === undefined) return undefined;
              const [member, ...citedByIt] = targets;
              if (member !== undefined) members.set(ref, member);
              if (cites) cited.push(...citedByIt);
            }
            return referenceTargetsAnswer(named, members, cited);
          },
    queryKey,
    queryFn: async ({ client, queryKey }): Promise<ReferenceTargetsAnswer> => {
      await Promise.resolve();
      const own = hashKey(queryKey);
      const held = new Map<string, readonly ReferenceTarget[]>();
      for (const ref of named) {
        const targets = heldReferenceTargets(client, ref, own);
        if (targets !== undefined) held.set(ref, targets);
      }
      const batches = referenceTargetBatches(named.filter((ref) => !held.has(ref)));
      const answers = await Promise.all(
        batches.map((batch) =>
          cites ? api.getReferenceTargets(batch, { cites }) : api.getReferenceTargets(batch)
        )
      );
      const members = new Map<string, ReferenceTarget>();
      const cited: ReferenceTarget[] = [];
      batches.forEach((batch, index) => {
        const targets = answers[index]?.targets ?? [];
        batch.forEach((ref, at) => {
          const member = targets[at];
          if (member !== undefined) members.set(ref, member);
        });
        cited.push(...targets.slice(batch.length));
      });
      for (const [ref, targets] of held) {
        const [member, ...citedByIt] = targets;
        if (member !== undefined) members.set(ref, member);
        if (cites) cited.push(...citedByIt);
      }
      return referenceTargetsAnswer(named, members, cited);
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

/** The viewer's count of unread threads, from the one-row page's `total`: the sidebar's and the
 *  compact header's one Inbox number counts it beside the work waiting on them. One request per
 *  page load, never the unpaged read below. */
export const myRepliesCountQuery = () =>
  queryOptions({
    queryKey: [...myRepliesKey, "count"],
    queryFn: async () => (await api.listMyReplies({ kind: INBOX_THREAD_KINDS, limit: 1 })).total,
  });

/** The prefix the reader's ask counts share: the asks waiting on them, over the whole Inbox and
 *  over one project, and each session's counts. They hold no row for a refresh rule to test, so
 *  `api/event-refresh.ts` refreshes this one prefix (`ASK_COUNTS`) on each event that can
 *  move one of them. */
export const myAsksKey = ["me", "asks"] as const;

/** How many open asks wait on the reader (`GET /api/v1/me/asks/waiting-count`), by the rule
 *  `waitingOnYou` applies to the Inbox's rows: the asks part of the sidebar's and the compact
 *  header's Inbox number (`useInboxCount`). The route needs the `person` scope, so a reader asks
 *  it only for a person (`useIsHuman`), as `myRepliesCountQuery`'s does. */
export const asksWaitingCountQuery = () =>
  queryOptions({
    queryKey: [...myAsksKey, "waiting-count"],
    queryFn: async () => (await api.getAsksWaitingCount()).count,
  });

/** The same count over one project's asks (`GET /api/v1/projects/{key}/asks/waiting-count`),
 *  which the project page's Blocked on you draws. Asked only for a person, as the one above. */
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

/** Every thread row in the reader's Inbox, in one unpaged read: the Reply and Agent rows of the
 *  list, read or not, less what they have dismissed with Dismiss or by their own answer, review or
 *  decline of an ask. Reading a thread, or replying in it, does not take it away. The Inbox page
 *  and its drawer read this and nothing else does - a surface that wants one owner's unread set
 *  reads `myRepliesOwnerQuery` below. */
export const inboxThreadsQuery = () =>
  queryOptions({
    queryKey: [...inboxThreadsKey, "inbox"],
    queryFn: () => api.listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }),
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
export const myRepliesOwnerQuery = (owner: ListOwner) =>
  queryOptions({
    queryKey: [...myRepliesKey, owner],
    queryFn: () => api.listMyReplies({ ...owner, limit: 200 }),
  });

/** The reader's unread threads of one issue, every one, with no `limit`
 *  (`GET /api/v1/me/replies?issue=<KEY>&state=unread`): what waits on the reader among the
 *  issue's threads, which Dashboard lists and reads each thread of by its own route, and which
 *  the header's count, the view row and Threads read too. Its key is its own beneath
 *  `myRepliesKey`, so each refresh of that prefix reaches it and it replaces no other reader's
 *  data (`myRepliesOwnerQuery` reads 200 under `[...myRepliesKey, {issue}]`). */
export const dashboardRepliesQuery = (key: string) =>
  queryOptions({
    queryKey: [...myRepliesKey, "dashboard", key],
    queryFn: () => api.listMyReplies({ issue: key, state: "unread" }),
  });

/** One session's stored conversations: the direct messages and issue messages sent to it, with
 *  their replies. The Agents page row, the live view and an Agent row of the Inbox
 *  (`features/inbox/ThreadBody.tsx`) read this one key, which the Inbox's landing seeds for the
 *  row its reading column opens. */
export const agentMessagesQuery = (sessionId: string) =>
  queryOptions({
    queryKey: ["agents", sessionId, "messages"],
    queryFn: () => api.listAgentMessages(sessionId),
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

// ---------------------------------------------------------------------------------------------
// The landing: the one read a cold page makes, and the seed of every key that it answers.
//
// Why every key the landing answers has one factory, and the seed with them: the seed and each
// reader of a key take it from that factory. The seed writes
// `client.setQueryData(factory(args).queryKey, part)`, and the reader mounts
// `useQuery(factory(args))`, or spreads the factory and adds its own `enabled`. So a key changed
// in its factory moves the seed and every reader of it together, and no reader types a key a
// second time for the seed to fall out of step with. `setQueryData` also holds the part to the
// type the factory's own read answers, so a part whose shape no longer matches its route's does
// not compile. Conditional waiting-count and registry queries retain the factories of their
// mounted readers and are never seeded by the landing. So does the credential query
// (`credentialPendingQuery`), with one exception: an Inbox landing carries the credential route's
// answer (`page.credential_requests`) and seeds it (`readLanding`); every other landing leaves it
// to its mounted reader's first direct read.
//
// It is a cache seed and never a second data path - each part is written under the key the
// route it stands in for already uses, and the client's default `staleTime` is 30,000 ms
// (`main.tsx`), so a component that mounts with its key seeded reads the cache and sends no
// request of its own. A part the answer leaves null is left unseeded, and its own query reads it
// from its route.
// ---------------------------------------------------------------------------------------------

/** What the landing route is asked for: the page, the names that page is about, the issue
 *  page's tab whose own reads it carries, and the Inbox's narrowing and folds. */
type LandingRead = Query<"/api/v1/landing", "get">;

/** What `landingReadOf` takes beside the address: the store the Inbox's folds are read from, and
 *  whether the Inbox shows its reading column, read from the window where not given. */
interface LandingReadOptions {
  readonly readingColumn?: boolean;
  readonly store?: FoldStore;
}

/** The issue page's tabs whose own reads the landing carries beside the page's parts (the route's
 *  `tab`): the Plan and Verification tabs' documents, and the Conversation's asks with their
 *  threads and its handoffs, without which it draws none of its list. */
const LANDING_TABS = ["plan", "verification", "conversation"] as const;

/**
 * Which page the entry asks the landing for, read from the address the browser is loading.
 *
 * The shapes are the router's own, parsed by the functions that already parse them
 * (`features/refs/page-routes.ts`), so this cannot drift from what `app.tsx` draws at that address:
 * `/issues/<key>` and every tab, document and item under it are one issue page; a project's
 * `/documents/<slug>` is a document page; every other `/projects/<key>` address - the board and
 * its Issues, Documents and Architecture tabs - is a board.
 *
 * An issue address names its tab where that tab is one of `LANDING_TABS`, by the router's own
 * reading of the tab an address opens (`issueTabForRoute`), so an ask's, a comment's, a
 * message's and a handoff's address name the Conversation, where today's page opens them. No
 * other tab is named: each reads what it draws beyond the issue page's parts from its own routes.
 * The router reads a document's address as the Spec tab or the Artifacts tab by the document it
 * names, which this address alone cannot say, and neither is a tab the landing carries, so no
 * document is passed.
 *
 * Only an actual Inbox address (`routeIsInbox`, also used by mounted routing) requests Inbox
 * rows and carries its narrowing and folds. Other addresses request the common shell alone.
 *
 * `options` holds the store the Inbox's folds are read from (`store`) and whether the Inbox
 * shows its reading column (`readingColumn`), which the window's width answers where it is not
 * given. The window is asked only for the Inbox's own address with no `?item=`, the one landing
 * whose `column` it decides.
 */
export function landingReadOf(
  pathname: string,
  search = "",
  options?: LandingReadOptions
): LandingRead {
  const issue = parseIssuePath(pathname);
  if (issue !== undefined) {
    const opened = issueTabForRoute(issue, undefined);
    const tab = LANDING_TABS.find((one) => one === opened);
    return tab === undefined
      ? { page: "issue", key: issue.key }
      : { page: "issue", key: issue.key, tab };
  }
  const project = parseProjectPath(pathname);
  if (project !== undefined) {
    return project.kind === "document"
      ? { page: "document", project: project.project, slug: project.slug }
      : { page: "board", project: project.project };
  }
  return routeIsInbox(pathname) ? inboxLandingRead(search, options) : { page: "shell" };
}

/** Whether the window is at least the Inbox reading column's width (`READING_PANE_QUERY`),
 *  guarded for environments without `window.matchMedia`. */
function windowHasReadingColumn(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia(READING_PANE_QUERY).matches
  );
}

/**
 * The Inbox's landing, asked for the narrowing its address names, the folds this browser keeps,
 * and `column=1` when the page draws a reading column or opens `?item=` in a reading view, so
 * that the answer picks the opened row (`page.inbox.opened`) and reads what the column reads of
 * it (`page.inbox.opened_reads`) only when the page will draw one.
 *
 * The narrowing is the page's own parse of its address (`parseInboxSearch`), sent under names of
 * the landing's own, none of which the other pages' `project`, `key` and `slug` can collide
 * with: `item`, `agent`, `section`, `show`, `sort` and `group` as the address names them;
 * `assignee` repeated, a login, `unassigned`, or `everyone` for the cleared filter; `word`
 * repeated, the words the search box narrows by, already split and lowercased (`inboxWords`);
 * and `filter` repeated, `<field>:<value>` for each chosen value. Nothing the address leaves at
 * its default is sent; `column=1` is sent only when `readingColumn` holds or `route.item` is
 * named, so a narrow Inbox with no `?item=` sends `page=inbox` alone and runs no pick.
 *
 * The folds are kept per login, and this read is made before the browser knows who is signed in.
 * So each login's folds of the grouping the address names are sent, `fold=<login>:<band key>`
 * for each band, and `fold=<login>:` alone where that login folded none; a login that stored
 * nothing for that grouping sends nothing and is read at the default fold. The server takes the
 * caller's.
 */
function inboxLandingRead(
  search: string,
  { readingColumn, store }: LandingReadOptions = {}
): LandingRead {
  const route = parseInboxSearch(search);
  const read: LandingRead = { page: "inbox" };
  if (route.item !== undefined) read.item = route.item;
  if (route.assignees !== undefined) {
    read.assignee = route.assignees.length === 0 ? [EVERYONE_FILTER_VALUE] : [...route.assignees];
  }
  if (route.agent !== undefined) read.agent = route.agent;
  if (route.section !== undefined) read.section = route.section;
  if (route.show !== undefined) read.show = route.show;
  const words = inboxWords(route);
  if (words.length > 0) read.word = [...words];
  if (route.sort !== undefined) read.sort = route.sort;
  if (route.group !== undefined) read.group = route.group;
  const chosen = INBOX_FILTER_FIELDS.flatMap((field) =>
    (route.filters?.[field] ?? []).map((value) => `${field}:${value}`)
  );
  if (chosen.length > 0) read.filter = chosen;
  const by = route.group ?? "priority";
  const fold: string[] = [];
  for (const [login, stored] of store === undefined ? [] : storedFoldsByLogin(store)) {
    const keys = stored[by];
    if (keys === undefined) continue;
    if (keys.length === 0) fold.push(`${login}:`);
    for (const key of keys) fold.push(`${login}:${key}`);
  }
  if (fold.length > 0) read.fold = fold;
  if (route.item !== undefined || (readingColumn ?? windowHasReadingColumn())) read.column = "1";
  return read;
}

/**
 * The refusals that are the answer itself, which no fallback may swallow: the 401 `AuthGate`
 * draws its sign-in page from, and the two 503s about the event log's head. The query client
 * asks `EVENT_HEAD_UNAVAILABLE` again by its code for as long as it lasts, since it ends on its
 * own (`queryRetry`, `api/query-client.ts`), and `EVENT_HEAD_READ_FAILED` twice, as it asks any
 * 5xx again, before the page shows its error and its Retry. A page drawn without a head has no
 * position for its event feed to resume from, so neither may be answered with a viewer read some
 * other way.
 *
 * Every other failure - the 404 of a Dispatch older than this route, which a rolling deploy puts
 * in front of a browser, a dropped connection, a 5xx - says only that this one read did not
 * happen, and the page falls back to reading as it read before.
 *
 * The route's scope refusal falls back too. The landing requires the `person` scope and refuses
 * every other credential at once, 403 `OAUTH_SCOPE_REQUIRED`, before its handler runs. The
 * dashboard does not meet it: a browser's session holds all three scopes (`Credential.Scopes` in
 * `packages/envoy/internal/dispatch/model/model.go`). Where a page does, it reads as it read
 * before - `GET /auth/whoami`, which answers only a signed-in person, and each part's own route,
 * which answers or refuses on its own scopes - so the fallback gives a credential nothing the
 * landing refused it.
 */
function refusalIsTheAnswer(error: unknown): boolean {
  return isUnauthorized(error) || isEventHeadUnavailable(error) || isEventHeadReadFailed(error);
}

/**
 * Reads the landing for the address the browser is loading, seeds every part of the answer, and
 * answers the viewer, which is what `["whoami"]` has always held.
 *
 * `pathname` and `search` are the browser's own, read before React renders anything: `AuthGate`
 * holds the whole tree - the router included - behind this one read, and the router reads the
 * same address (`BrowserRouter` in `main.tsx`). The Inbox's folds are read from this browser's
 * own store, where its preference keeps them. `signal` is the query's, so a cancel ends the
 * request.
 */
export async function readLanding(
  client: QueryClient,
  pathname: string,
  search = "",
  signal?: AbortSignal
): Promise<AuthenticatedUser> {
  const read = landingReadOf(pathname, search, { store: window.localStorage });
  let answer: LandingResponse;
  try {
    answer = await api.getLanding(read, { signal });
  } catch (error) {
    if (signal?.aborted === true || refusalIsTheAnswer(error)) throw error;
    return api.whoAmI();
  }
  // The viewer, in the shape `GET /auth/whoami` answers: this route resolves its caller as that
  // one does, and answers a person or refuses, so the kind is the kind whoami names.
  //
  // The event feed resumes from this `event_head` (`api/event-feed.ts`), and that is sound only
  // while every read of the page holds the events at or below it. The server reads the head
  // first and every part of the answer after it (`getLanding` in
  // `packages/envoy/internal/dispatch/api/landing.go` reads `eventFeedHead` before any part), so
  // the data seeded beside the head cannot be older than it. It can be newer: an event committed
  // between the head's read and a part's is already in that part. That is safe, because the feed
  // replays every event after the head, and the replay of such an event refreshes the keys it
  // moves, which reads again what the part already held.
  //
  // A read the query cancelled seeds nothing, sets no origins and reads no whoami in its place,
  // however late its answer comes. `askSignInAgain` (`query-client.ts`) cancels the check still
  // out when another tab signs in or out, and sends a new one: the old answer may be the
  // signed-out person's, or older than the head the feed resumes from, which the new check gave.
  //
  // The origins are whoami's too, and are held as `api.whoAmI` holds them (`setDispatchOrigins`):
  // a cold page reads no whoami, so a page that left them unheld would read a dashboard link at
  // the canonical, a served or a former address as an ordinary link until whoami was next read.
  signal?.throwIfAborted();
  const { origins } = answer.viewer;
  const viewer: AuthenticatedUser = {
    event_head: answer.viewer.event_head,
    kind: "user",
    login: answer.viewer.login,
    ...(origins === undefined ? {} : { origins }),
  };
  setDispatchOrigins(origins ?? []);
  seedShell(client, answer.shell);
  const { board, document, inbox, issue } = answer.page;
  if (issue !== null && read.key !== undefined) seedIssuePage(client, read.key, issue);
  if (board !== null && read.project !== undefined) seedBoardPage(client, read.project, board);
  if (inbox !== null) seedInboxPage(client, inbox, landingOpenedComments(answer));
  // Broker changes have no Dispatch event: this is the existing shared query, whose poll stays
  // responsible for freshness. Only an Inbox response may supply its initial value.
  if (read.page === "inbox" && answer.page.credential_requests != null) {
    client.setQueryData(credentialPendingQuery().queryKey, answer.page.credential_requests);
  }
  if (document !== null && read.project !== undefined && read.slug !== undefined) {
    seedDocumentPage(client, { project: read.project, slug: read.slug }, document);
  }
  // The writes this person's reload interrupted go on now, over the seeds above, before the page
  // draws from them: a page drawn in the commit that signs the person in would otherwise paint
  // the server's value under a pick the reload kept, since the take-up's writes to the caches
  // reach a mounted reader only in a later task (`write-store.ts`'s `resume`, which takes them
  // up once; `AuthenticatedApp` asks again where the viewer came another way).
  writesOf(client).resume(viewer.login);
  return viewer;
}

/** What every page draws, whatever its address. */
function seedShell(client: QueryClient, shell: LandingShell): void {
  // The reader's pinned issues, which the sidebar lists (`pinnedIssuesQuery`).
  if (shell.pinned_issues !== null) {
    client.setQueryData(pinnedIssuesQuery().queryKey, shell.pinned_issues);
  }
  if (shell.projects !== null) client.setQueryData(projectsQuery().queryKey, shell.projects);
  if (shell.agent_states !== null) {
    client.setQueryData(userAgentStateQuery().queryKey, shell.agent_states);
  }
  // The badge's count query keeps the `total` of its one-row page and throws the row away
  // (`myRepliesCountQuery`), so the number is what that key holds, and the number is what the
  // landing carries.
  if (shell.unread_replies !== null) {
    client.setQueryData(myRepliesCountQuery().queryKey, shell.unread_replies);
  }
  // The navigation rail's Priorities badge: the two fault counts over every project, which is the
  // summary the rail reads with no project named (`features/sidebar/Sidebar.tsx`), so it is
  // written under that call's own key.
  if (shell.priority_summary !== null) {
    client.setQueryData(prioritySummaryQuery().queryKey, shell.priority_summary);
  }
}

/** One issue's page, under the keys the issue page and its margin read it by. */
function seedIssuePage(client: QueryClient, key: string, page: LandingIssuePage): void {
  if (page.issue !== null) client.setQueryData(issueQuery(key).queryKey, page.issue);
  if (page.user_state !== null) client.setQueryData(userStateQuery().queryKey, page.user_state);
  // The issue's whole comment list (`ownerCommentsQuery`), which the margin reads. The
  // Conversation reads the paged comments route instead (`conversationCommentsQuery`), whose
  // pages share their comments with this list, and what reads its cards ahead of its code on a
  // landing at the tab selects them from this list (`ConversationTabReads`). The document's
  // `["comments", key, artifact]` is a narrower list - the comments anchored in that one
  // document - which this answer does not carry, so that key keeps its own read.
  if (page.comments !== null) {
    client.setQueryData(ownerCommentsQuery({ issue: key }).queryKey, page.comments);
  }
  // The issue's message threads (`issueMessagesQuery`). The outline holds its one batched read of
  // the names its nodes cite until this list has answered (`useIssueTree`), so seeded, that read
  // goes out with the page's first reads. Each thread is also what its own route answers for its
  // root (`messageQuery`), both through the server's one loader of a thread
  // (`hydrateMessageThreads`), which Dashboard reads a message thread it lists by.
  if (page.messages !== null) {
    client.setQueryData(issueMessagesQuery(key).queryKey, page.messages);
    for (const thread of page.messages) {
      client.setQueryData(messageQuery(key, thread.message.id).queryKey, thread);
    }
  }
  // The ask and comment threads of the reader's unread ones, each read through its own route
  // (`askThreadQuery`, `commentQuery`), which Dashboard draws each thread it lists from.
  for (const read of page.thread_reads?.asks ?? []) {
    client.setQueryData(askThreadQuery(read.ask.id).queryKey, read);
  }
  for (const read of page.thread_reads?.comments ?? []) {
    client.setQueryData(commentQuery(read.comment.id).queryKey, read);
  }
  seedCited(client, page.cited ?? null);
  // What each address the new page's outline and Dashboard name answers in its own `cites` names
  // read, which their batched reads take in place of asking for it (`heldReferenceTargets`).
  for (const { ref, targets } of page.reference_targets ?? []) {
    if (targets === null) continue;
    client.setQueryData(referenceTargetsQuery([ref], { cites: true }).queryKey, { targets });
  }
  // The issue's asks in every state, without their threads: the server answers this part as
  // `GET /api/v1/issues/{key}/asks?state=all` with no `thread=1`, which is exactly what the
  // reader of this key asks for (`ownerAsksQuery`, through `listIssueAsks`). The Conversation,
  // which draws each ask's thread, reads the threads under a key of its own, seeded below where
  // the landing is the Conversation's.
  if (page.asks !== null) client.setQueryData(ownerAsksQuery({ issue: key }).queryKey, page.asks);
  // The issue's open asks (`openAsksQuery`), which Dashboard, the new page's header count and
  // its Details read: seeded, Dashboard's batched read of the names its items cite goes out with
  // the page's first reads rather than once this list has answered on its own route.
  if (page.open_asks !== null) client.setQueryData(openAsksQuery(key).queryKey, page.open_asks);
  // The reader's unread threads of the issue (`dashboardRepliesQuery`), which the new page's
  // Dashboard reads each thread of by its own route as it mounts: seeded, those reads go out
  // with Dashboard's first reads rather than once this list has answered on its own route.
  if (page.threads !== null) {
    client.setQueryData(dashboardRepliesQuery(key).queryKey, page.threads);
  }
  // Who follows this issue (`ownerSubscribersQuery`).
  if (page.subscribers !== null) {
    client.setQueryData(ownerSubscribersQuery({ issue: key }).queryKey, page.subscribers);
  }
  if (page.decisions !== null) {
    client.setQueryData(issueDecisionsQuery(key).queryKey, page.decisions);
  }
  // The comments of each document a Change of one of the decisions can be anchored in
  // (`changeDocumentIds`), which hold the Changes, each under its document's key
  // (`decisionChangesQuery`): Dashboard draws a decision that waits for review only once every
  // one of them has answered, so seeded, its names read is given that decision's words at once.
  for (const changes of page.decision_changes ?? []) {
    if (changes.comments !== null) {
      client.setQueryData(
        decisionChangesQuery(key, changes.artifact_id).queryKey,
        changes.comments
      );
    }
  }
  // The checks of the Verification document with their results (`issueResultsQuery`), which the
  // new page's outline waits on before its batched names read where the issue holds that document
  // (`useIssueTree.ts`): seeded, that read goes out with the page's first reads, given what a
  // check's words and a result's cite. Null where GitHub did not answer within the landing's
  // bound, and the page then reads them from their route.
  if (page.results !== null) client.setQueryData(issueResultsQuery(key).queryKey, page.results);
  // The blocks of the plan and Verification documents (`artifactBlocksQuery`), which the new
  // page's outline waits on before its batched names read (`treeDocumentIds`), and from whose
  // checks Dashboard names the checks its tiles draw.
  for (const blocks of page.document_blocks ?? []) {
    if (blocks.blocks !== null) {
      client.setQueryData(artifactBlocksQuery(blocks.artifact_id).queryKey, blocks.blocks);
    }
  }
  // What each requirement of the spec lacks, which the Spec tab draws in each requirement's own
  // block (`SpecDocument` in `features/issue/IssuePage.tsx`).
  if (page.coverage !== null) {
    client.setQueryData(issueCoverageQuery(key).queryKey, page.coverage);
  }
  // The sources of the issue's own project, which the components line reads
  // (`features/issue/IssueComponentsLine.tsx`). The project is the one the issue carries, and
  // the landing reads the sources of that project and of no other, so an answer that carries no
  // issue carries no sources to put under a project's key either.
  if (page.issue !== null && page.architecture_sources !== null) {
    client.setQueryData(
      projectArchitectureSourcesQuery(page.issue.project).queryKey,
      page.architecture_sources
    );
  }
  // The Conversation's two reads, which a landing at that tab carries (`landingReadOf`): it draws
  // none of its list until both have answered, so seeded, the reads its cards make go out with
  // the page's first reads. Every row of the asks read with their threads carries its thread
  // (`IssueAskThreadRow`), which the part's type, the route's row, leaves optional; a part with a
  // row without one is not what that read answers, and is left for the route to read. A Dispatch
  // from before these parts leaves them out, which reads here as null.
  const askThreads = page.ask_threads;
  if (askThreads?.every(carriesThread)) {
    client.setQueryData(issueAskThreadsQuery(key).queryKey, askThreads);
  }
  const handoffs = page.handoffs ?? null;
  if (handoffs !== null) client.setQueryData(handoffsQuery(key).queryKey, handoffs);
  seedIssueDocument(client, page.document);
  // The document of the tab a Plan or Verification landing names, which that tab draws as the
  // Spec tab draws the primary one.
  seedIssueDocument(client, page.tab_document ?? null);
}

/** Whether an ask row carries its thread, as every row of the issue's asks read with their
 *  threads does (`issueAskThreadsQuery`). */
function carriesThread(row: IssueAskRow): row is IssueAskThreadRow {
  return row.thread !== undefined;
}

/** One of the issue's documents as the landing carries it - its primary document, or the
 *  document of the tab the landing names - under the keys its tab reads it by (`seedDocument`),
 *  and which version of it the reader last read, which is what marks the blocks that changed
 *  since (`documentReadQuery`). */
function seedIssueDocument(client: QueryClient, document: LandingIssueDocument | null): void {
  if (document === null || document.artifact === null) return;
  seedDocument(client, document.artifact, document.text, document.blocks);
  if (document.read !== null) {
    client.setQueryData(documentReadQuery(document.artifact.id).queryKey, document.read);
  }
}

/** A project's board and the tabs beside it. */
function seedBoardPage(client: QueryClient, project: string, page: LandingBoardPage): void {
  // The project's open issues, the read the board makes for itself (`projectIssuesQuery`, whose
  // key `projectIssuesQueryKey` builds).
  if (page.issues !== null) {
    client.setQueryData(projectIssuesQuery(project, [], true).queryKey, page.issues);
  }
  if (page.user_state !== null) client.setQueryData(userStateQuery().queryKey, page.user_state);
  // The project's architecture sources, which decide which tab the project page opens on
  // (`features/project/ProjectPage.tsx`).
  if (page.architecture_sources !== null) {
    client.setQueryData(
      projectArchitectureSourcesQuery(project).queryKey,
      page.architecture_sources
    );
  }
}

/** The Inbox page: the threads it lists, the first page of dismissed threads under `show=done`
 *  (Done), and what its reading column reads of the row it opens; `laterComments` reads
 *  the opened thread's comment list where the landing wrote it after the rest. */
function seedInboxPage(
  client: QueryClient,
  page: LandingInboxPage,
  laterComments: (() => Promise<unknown>) | undefined
): void {
  seedPaneLanding(client, page);
  if (page.inbox !== null) client.setQueryData(inboxQuery().queryKey, page.inbox);
  if (page.threads !== null) client.setQueryData(inboxThreadsQuery().queryKey, page.threads);
  // A Dispatch from before these parts leaves them out, which reads here as null.
  const dismissed = page.dismissed ?? null;
  if (dismissed !== null) {
    client.setQueryData(dismissedThreadsQuery().queryKey, {
      pageParams: [undefined],
      pages: [dismissed],
    });
  }
  // Done's answers, its first page as `myAnswersQuery` reads it (`limit=50&offset=0`), so a cold
  // Done draws its answered asks from the landing.
  const answers = page.answers ?? null;
  if (answers !== null) {
    client.setQueryData(myAnswersQuery().queryKey, { pageParams: [0], pages: [answers] });
  }
  const opened = page.opened_reads ?? null;
  if (opened !== null) seedInboxOpenedReads(client, opened, laterComments);
  seedCited(client, page.cited ?? null);
}

/**
 * What the Inbox's reading column reads of the row the Inbox opens (`page.inbox.opened`), each
 * read under the key its reader takes from that key's factory, at the issue, the document and the
 * session the part names. Seeded, the column draws the row from the landing, and what it still
 * reads - the live editor's own admission read of the document's text, which nothing seeded may
 * stand for (`seedDocument`), and the names a body cites - goes out with the page's first reads
 * rather than once these reads have answered on their own routes. Which reads a row makes is the
 * column's (`features/inbox/ReadingPane.tsx`, `PaneDocument.tsx`, `ThreadPane.tsx` and
 * `ThreadBody.tsx`); a read the row does not make is null in the part, and is not seeded.
 */
function seedInboxOpenedReads(
  client: QueryClient,
  reads: LandingInboxOpenedReads,
  laterComments: (() => Promise<unknown>) | undefined
): void {
  const { artifact_id: artifactId, issue_key: issueKey, session_id: sessionId } = reads;
  // The issue the row is on (`issueQuery`), which the document the column opens, a comment
  // thread and a message thread each read.
  if (issueKey !== null && reads.issue !== null) {
    client.setQueryData(issueQuery(issueKey).queryKey, reads.issue);
  }
  const artifact = reads.artifact;
  if (artifact !== null) {
    // The document the column opens, under the keys the live document and the column read it by.
    seedDocument(client, artifact, reads.text, reads.blocks);
    // A project document is read by its address too: a thread in one that names no anchor finds
    // the document's id that way before it reads anything under it (`useProjectArtifact`).
    const route = documentRoute(artifact);
    if (route.kind === "document") {
      client.setQueryData(
        projectArtifactQuery({ project: route.project, slug: route.slug }).queryKey,
        artifact
      );
    }
  }
  // The asks of the owner of the document the column opens (`ownerAsksQuery`), which its decision
  // blocks are drawn from: the issue's where the row is on one, else the project document's.
  if (issueKey !== null && reads.asks !== null) {
    client.setQueryData(ownerAsksQuery({ issue: issueKey }).queryKey, reads.asks);
  }
  if (artifactId !== null && reads.document_asks !== null) {
    client.setQueryData(ownerAsksQuery({ artifact: artifactId }).queryKey, reads.document_asks);
  }
  // A comment thread's owner's whole list (`ownerCommentsQuery`): the issue's where the thread is
  // on one, else its project document's. A list the landing wrote after the rest is not in
  // `reads`, and its first read takes it from the landing's body (`deferComments`).
  const owner =
    issueKey !== null ? { issue: issueKey } : artifactId !== null ? { artifact: artifactId } : null;
  if (owner !== null && laterComments !== undefined) {
    deferComments(client, owner, laterComments);
  } else if (owner !== null && reads.comments !== null) {
    client.setQueryData(ownerCommentsQuery(owner).queryKey, reads.comments);
  }
  // A message thread's issue's threads (`issueMessagesQuery`).
  if (issueKey !== null && reads.messages !== null) {
    client.setQueryData(issueMessagesQuery(issueKey).queryKey, reads.messages);
  }
  // An ask's thread, under the thread's id, which is its ask's (`askThreadQuery`).
  if (reads.ask_thread !== null) {
    client.setQueryData(askThreadQuery(reads.ask_thread.ask.id).queryKey, reads.ask_thread);
  }
  // An Agent row's session's conversations (`agentMessagesQuery`).
  if (sessionId !== null && reads.agent_messages !== null) {
    client.setQueryData(agentMessagesQuery(sessionId).queryKey, reads.agent_messages);
  }
}

/** A project's document page, named by the project and slug its own read is keyed by. */
function seedDocumentPage(
  client: QueryClient,
  route: { readonly project: string; readonly slug: string },
  page: LandingDocumentPage
): void {
  const artifact = page.artifact;
  if (artifact === null) return;
  // The read the page gates on: it holds everything else until this one names the document's id
  // (`projectArtifactQuery`).
  client.setQueryData(projectArtifactQuery(route).queryKey, artifact);
  seedDocument(client, artifact, page.text, page.blocks);
  // The document's own asks (`ownerAsksQuery`), its subscribers (`ownerSubscribersQuery`) and
  // its comments (`ownerCommentsQuery`).
  const owner = { artifact: artifact.id };
  if (page.asks !== null) client.setQueryData(ownerAsksQuery(owner).queryKey, page.asks);
  if (page.subscribers !== null) {
    client.setQueryData(ownerSubscribersQuery(owner).queryKey, page.subscribers);
  }
  if (page.comments !== null) {
    client.setQueryData(ownerCommentsQuery(owner).queryKey, page.comments);
  }
  // The page's Referenced by panel (`referencesQuery`), under the address the page writes for the
  // document it draws (`DocumentPage`). The panel's rows name what their words cite only once
  // this read has answered, so seeded, those names are read with the page's first reads.
  if (page.references !== null) {
    const reference = buildDispatchReference(documentRoute(artifact));
    client.setQueryData(referencesQuery(reference).queryKey, page.references);
  }
  seedCited(client, page.cited ?? null);
}

/** The summaries of what a page's texts cite (`page.<page>.cited`), each under the key its own
 *  route is read by: an issue's under the key its citation writes (`issueSummaryQuery`), which a
 *  reference to the issue, its spec or one of its documents reads, and a project document's under
 *  the project and slug its citation writes (`documentSummaryQuery`). A drawn reference and the
 *  page's names reads (`heldReferenceTargets`) take each from here and send no read of their own.
 *  A Dispatch from before this part leaves it out, which reads here as null. */
function seedCited(client: QueryClient, cited: LandingCited | null): void {
  if (cited === null) return;
  for (const { key, summary } of cited.issues ?? []) {
    client.setQueryData(issueSummaryQuery(key).queryKey, summary);
  }
  for (const { project, slug, summary } of cited.documents ?? []) {
    client.setQueryData(documentSummaryQuery(project, slug).queryKey, summary);
  }
}

/** One document under the three keys its readers share: the artifact itself
 *  (`artifactQueryOptions`), its live text (`liveTextQueryOptions`), which the landing reads in
 *  the form that read is served, under `Dispatch-Asks: 1` (`getLanding`), and its blocks
 *  (`artifactBlocksQuery`). The text seeded here stands for no admission of the live editor:
 *  the editor admits a document on a fresh read of its own (`admissionTextRead`), which the
 *  page starts ahead of the editor's code where that code is still on its way
 *  (`startAdmissionRead`), never on this seed (`features/doc/ProofDocument.tsx`, `admit`). */
function seedDocument(
  client: QueryClient,
  artifact: Artifact,
  text: ArtifactText | null,
  blocks: ArtifactBlock[] | null
): void {
  const id = artifact.id;
  client.setQueryData(artifactQueryOptions(id).queryKey, artifact);
  if (text !== null) client.setQueryData(liveTextQueryOptions(id).queryKey, text);
  if (blocks !== null) client.setQueryData(artifactBlocksQuery(id).queryKey, blocks);
}

// ---------------------------------------------------------------------------------------------
// Done's answers and Agree marks, which the landing neither answers nor seeds: Done reads them
// from their own routes (`features/inbox/useInboxThreadRows.ts`).
// ---------------------------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------------------------
// The Settings page's Legion section, which the landing neither answers nor seeds: that page
// reads this entry from its own route (`features/settings/useLegionDaemons.ts`).
// ---------------------------------------------------------------------------------------------

/** One project's Legion daemon, or `null` for a project that names none — not a failure. Each
 *  project is its own entry: the Settings page's Legion section reads one entry per project
 *  (`useLegionDaemons`), since no route lists them. */
export const legionDaemonQuery = (project: string) =>
  queryOptions({
    queryKey: ["legion-daemon", project],
    queryFn: () => api.getLegionDaemon(project),
  });
