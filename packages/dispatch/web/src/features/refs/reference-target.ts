import {
  type FetchStatus,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  type QueryMeta,
  QueryObserver,
  type QueryObserverOptions,
  type QueryObserverResult,
  type QueryStatus,
  queryOptions,
  type UseQueryOptions,
  type UseQueryResult,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useContext } from "react";

import {
  ApiError,
  api,
  artifactVersionPath,
  isArtifactDeleted,
  isNoRoute,
  isNotOfferedYet,
  isRefusal,
} from "../../api/client";
import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { routeUrl } from "../../api/paths";
import {
  issueCollaboratorsQuery,
  issueQuery,
  type ReferenceTargetsAnswer,
  referenceTargetsQuery,
  usersQuery,
} from "../../api/queries";
import { owesRefresh } from "../../api/query-refresh";
import type {
  ArchitectureComponentRead,
  Artifact,
  ArtifactText,
  ArtifactVersionContent,
  AskRead,
  CommentRead,
  DisplayTree,
  GraphReferences,
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
  MessageRead,
  ReferenceQuestions,
} from "../../api/types";
import { useMarginDrawer } from "../issue-page/margin-slot";
import { type AgentText, useAgentText } from "./AgentName";
import { EMPTY_AGENTS, registeredAgent, registeredTitle, useAgentRegistry } from "./agent-registry";
import { isDocumentBlock, itemOfBlock } from "./block-reference";
import { knownSessionQuery } from "./known-sessions";
import {
  type MarkdownHeadline,
  type ReferenceNaming,
  useMarkdownHeadline,
} from "./markdown-engine";
import type { IssueRoute } from "./page-routes";
import { type AskPartType, type CitedPost, citedPostName, citesPost } from "./post-citation";
import { deletedLineText, editedName, type PostDeletion, postDeletion } from "./post-marks";
import { linkTitleMax } from "./reference-names";
import { ReferenceReadsHeld } from "./reference-reads-held";
import {
  type ReadsTogether,
  useHoldReadsTogether,
  useReadsTogether,
} from "./reference-reads-together";
import { RecordIssue, recordedRoles, roleHolders } from "./role-holders";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  issueOrDocumentTitle,
  type ReferencedArtifact,
  referencedArtifact,
  referenceHref,
} from "./routes";
import { referenceTargetKind } from "./target-id";
import { WHOLE_TEXT } from "./task-comments";
import { prefixReference, routeWithWholeIds, type TextSource } from "./text-references";

/**
 * The queries behind a `dispatch://` reference's target, shared by every surface that resolves
 * one: the inline `RefLink` inside a rendered body, the `Unfurl` card under a bare-reference
 * body, and the `RefPreview` hover card. One module, so they all draw from one fetch path and
 * one cache key per record.
 *
 * A reference to an issue or a document reads what it shows through a summary read, never the
 * full issue: an issue and its documents share `issueSummaryQuery`, a project document has
 * `documentSummaryQuery`. A reference to a block of a document reads the block's graph read
 * (`blockQuery`), which carries the block's text. An ask, comment or message reference reads its
 * own record alone (`askReferenceQuery`, `commentReferenceQuery`, `messageReferenceQuery`). A
 * page can link a hundred of them, so a healthy read of any of these is fetched again only by an
 * event that can change it (`EVENT_FRESH`); the event refresh rules name these keys. Only a read
 * in error is fetched again on window focus (`refetchFailedOnFocus`). Under the app's defaults a
 * tab shown again more than 30 s after its reads answered would read every record it links once
 * more, though no event changed any of them.
 *
 * Each of these reads names the single read it makes (`singleRead`), so a page that draws many
 * references at once - a document view (`ReadTogether`) - sends them inside reads of several
 * records, each member the single read's own answer, under the same keys
 * (`reference-reads-together.ts`), and every read it sends that way is fetched again only as
 * `EVENT_FRESH` says, save one whose record no event announces, which keeps its own staleness
 * (`readTogetherOptions`). Every surface elsewhere sends each read alone.
 */

/**
 * Window focus fetches a summary or block read again only while it is in error, so a read that
 * failed (a 503 past its retries) recovers on the open page while a healthy one stays quiet. It
 * is fetched even over the data it holds, which an event's refetch that failed leaves fresh by
 * age (`staleTime: Infinity`).
 */
const refetchFailedOnFocus = (query: { readonly state: { readonly status: QueryStatus } }) =>
  query.state.status === "error" ? "always" : false;

export { refetchFailedOnFocus };

/**
 * The options of a read that events keep fresh, spread into its query: window focus fetches it
 * again only while it is in error (`refetchFailedOnFocus`), and it is never stale by its age, so
 * no mount reads it again while it holds an answer. What reads it again is an event whose refresh
 * rule names its key (`api/event-refresh.ts`), a gap in the feed, which refreshes every read the
 * app holds (`refreshQueries`), or a write that invalidates its key. Staleness is per observer,
 * so a view that observes such a read takes these options too: under the app's defaults
 * (`main.tsx`: a 30 s `staleTime`, and a window focus fetches a stale read) a focus more than
 * 30 s after the load would read it again for that view alone.
 */
export const EVENT_FRESH = {
  refetchOnWindowFocus: refetchFailedOnFocus,
  staleTime: Number.POSITIVE_INFINITY,
} as const;

/**
 * `EVENT_FRESH` while the shell shows the new issue page, and `undefined` on every other page,
 * spread into a read's query: there the read is kept fresh by events, and elsewhere it keeps the
 * app's defaults. The shell hands its margin the Details drawer for as long as the new page is
 * open, and on no other page (`app.tsx`), so the drawer's presence (`useMarginDrawer`) is that
 * page's. There the outline reads the issue's asks, comments and decisions under the margin's
 * keys and keeps them fresh by events (`useIssueTree.ts`), and the event refresh rules name what
 * references a record (`api/event-refresh.ts`), so a window focus 30 s after the read, the app's
 * staleness, would read it again for nothing. The drawer is the whole shell's, so the rule holds
 * for every view drawn while the new page is open, Details or not: an ask card's Referenced by in
 * the inbox drawer takes it too.
 */
export function useNewIssuePageFreshness(): typeof EVENT_FRESH | undefined {
  return useMarginDrawer() === undefined ? undefined : EVENT_FRESH;
}

/**
 * Whether a read stands failed, by its state (TanStack Query's; a read's observer gives the same
 * fields): it holds no answer, and a fetch of it has failed (`errorUpdateCount`). That count goes
 * back to 0 only when the read is reset or made afresh, never with an answer. A read loses its
 * answer only then, the same moment its count goes back to 0, so a failure it counts while it holds
 * no answer came after it last held one.
 *
 * The read's status is not the rule, for two reasons. A read that holds an answer and whose
 * refresh failed reads `error`, though its rows are still drawn from that answer: it is not
 * failed, and draws no line, which would stand over rows that are all drawn and take the page's
 * opening. And TanStack sets a read that holds no answer back to `pending`, its error cleared,
 * the moment it fetches again: a failed read goes on standing failed while it runs again - its
 * Retry, or window focus - so its line stays, with the focus its Retry holds, until the read
 * answers.
 */
export function standsFailed(state: {
  readonly data: unknown;
  readonly errorUpdateCount: number;
}): boolean {
  return state.data === undefined && state.errorUpdateCount > 0;
}

export interface ReferenceTarget {
  /** What the target is called: its title, or for an ask, a comment, a message or a block the
   *  head of its own text, cut (`linkTitleMax`), which a card heads it with (`Unfurl`), and a
   *  `#id` reads an ask by. A link that writes a post's address names it by its citation instead
   *  (`useReferenceLabel`). */
  readonly title: string | undefined;
  /** An issue's status, for a reference to the issue itself - its own address or a tab of its
   *  page (`issueOfRoute`) - from the same summary read its title comes from
   *  (`issueSummaryQuery`), which an event moving the title or the status reads again: what its
   *  status mark draws. Undefined while loading and for every other target, a document of the
   *  issue among them. */
  readonly status: string | undefined;
  /** What the read answered of the post the reference cites, a comment, an ask, a part of an
   *  ask, a message or a block of a comment or a message (`citesPost`), which its citation names
   *  it by (`postCitation`): its maker, absent until its read answers. The type of a part of an
   *  ask and the name of a project document an item is on are the label's own reads
   *  (`useReferenceLabel`), which no card makes. Undefined for every other target. */
  readonly cited: Pick<CitedPost, "author"> | undefined;
  /** What the target says, as its author wrote it (Markdown): a message's body, a document's
   *  text. `undefined` while loading or for a target with nothing to say. */
  readonly description: string | undefined;
  /** The deletion of the document, comment or issue message a reference names, whether it names
   *  the whole record or a block of it. Null for other targets and for one nobody deleted. */
  readonly deleted: PostDeletion | null;
  /** When the author of that comment or issue message last replaced its body, once read; null
   *  for every other target and for a post nobody edited. */
  readonly edited: string | null;
  /** The reading Go made of `description`, which a card draws (`MarkdownPreview`); absent for a
   *  description Dispatch does not store, a GitHub body among them. */
  readonly descriptionTree: DisplayTree | undefined;
  /** The bytes route of the picture a reference to an image artifact names - the version it pins,
   *  else the latest - for a thumbnail beside the title; undefined for anything else. */
  readonly picture: string | undefined;
  /** Whether Dispatch answered that the target does not exist (`ReferenceData.missing`): such a
   *  reference reads as the words its writer wrote, with no link (R8). */
  readonly missing: boolean;
  /** Whether Dispatch refused a read of the post the reference names (`ReferenceData.refused`):
   *  such a reference reads as the words its writer wrote, never as a citation. */
  readonly refused: boolean;
  /** Whether Dispatch answered that a target with no title of its own exists: a session it holds
   *  a record of that the registry does not name. A comment links such a reference in the words
   *  its writer wrote, and the document editor draws it the same way (`document-references.tsx`),
   *  so the two surfaces give one answer. False for every other target, whose title says it. */
  readonly known: boolean;
}

/** What a target shows of itself, which each kind reads its own way, without what the read
 *  answered of a post, the post's marks, `missing`, `known`, `refused` and `status`, which are
 *  answered once for every kind at the return (`useReferenceTarget`). */
type ShownTarget = Omit<
  ReferenceTarget,
  "cited" | "deleted" | "edited" | "missing" | "known" | "refused" | "status"
>;

/** How a title reads the references in the text it is cut from: it reads none of them, so a
 *  `dispatch://` one reads as its short form for good (`ReferenceNaming.readsNone`), never as a
 *  name. R8 is the rule for a stored record drawn on a surface; a title cut from a target's own
 *  text is that target's name, and inside it an address reads as its short form. A name inside
 *  a name resolves nothing, would put another node's whole title inside this one's, and would
 *  change the title's words when a background read lands. One shared value, so the projection
 *  keeps one identity across renders. */
export const TITLE_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

/** Whether Dispatch answered that a read's target does not exist: a 404 of the route that read
 *  it. A build that serves no such route (`isNoRoute`, and `isNotOfferedYet` once the client's
 *  own tries of it are spent) said nothing of the target, and a later try may reach one that
 *  does, so that 404 stays a failure that can pass. */
function answeredMissing(error: unknown): boolean {
  return answeredNotFound(error) && !isNoRoute(error) && !isNotOfferedYet(error);
}

/** Whether a read stands on anything but Dispatch's answer that its target does not exist: what
 *  a mount asks again (`REFERENCE_READ`). */
function notAnsweredMissing(query: { readonly state: { readonly error: unknown } }): boolean {
  return !answeredMissing(query.state.error);
}

/** A query client's own retry rule: `queryRetry` on the page (`APP_QUERY_DEFAULTS`), whatever a
 *  test's client sets. */
type ClientRetry = NonNullable<ReturnType<QueryClient["getDefaultOptions"]>["queries"]>["retry"];

/** The retry rule of a drawn reference's read under a client whose own rule is `own`: that rule,
 *  except that a target Dispatch answered does not exist (`answeredMissing`) is no failure to try
 *  again at once. */
function referenceRetry(own: NonNullable<ClientRetry>): (count: number, error: Error) => boolean {
  return (failureCount, error) => {
    if (answeredMissing(error)) return false;
    if (typeof own === "function") return own(failureCount, error);
    return typeof own === "number" ? failureCount < own : own;
  };
}

/** The window-focus rule of a drawn reference's read whose own rule is `own` (its read's, else
 *  its client's, TanStack's `true` where neither says): that rule, except that a read Dispatch
 *  answered with its target's absence (`answeredMissing`) is not read again on focus. Other
 *  pages' reads of the same summary or block keep `refetchFailedOnFocus` as it is. */
function referenceFocus(
  own: unknown
): (query: { readonly state: { readonly error: unknown } }) => boolean | "always" {
  return (query) => {
    if (answeredMissing(query.state.error)) return false;
    if (typeof own === "function") return (own as (query: unknown) => boolean | "always")(query);
    return own === undefined ? true : (own as boolean | "always");
  };
}

/**
 * What every read a drawn reference observes is held to when its read failed, which is two
 * cases. A target Dispatch answered does not exist (a 404 of the route that read it,
 * `answeredMissing`) is an answer: the reference is drawn as the words its writer wrote by design
 * (R8), and the read is not asked again - not by its own retries (`useReferenceQuery` gives every
 * drawn read the client's retry rule with that answer taken out of it, `referenceRetry`), not by
 * a window focus (its focus rule with that answer taken out of it, `referenceFocus`, which a
 * page's read of several records keeps too), and not because another reference to the same target
 * mounts, or the same one mounts again. TanStack's default asks such a read again on every mount,
 * by `retryOnMount` where the read holds no data and by `refetchOnMount` where it does, since a
 * failed fetch marks the data it keeps stale, so a page naming one missing target in several
 * places would ask for it over and over. A failure that can pass - a 5xx, a dropped connection,
 * a build that serves no such route - is retried as the client's rule says, asked again when a
 * reference to that target next mounts, and on a window focus, so a target the page could not
 * read a moment ago comes to be named. A read that stands answered is held as it is: it is never
 * stale by age (`staleTime`), and only an event's invalidation makes it so. An invalidation still
 * asks either again. It is an observer's option, never a query's: a page of its own that
 * observes the same key - an ask's, a document's - keeps TanStack's default.
 */
export const REFERENCE_READ = {
  refetchOnMount: notAnsweredMissing,
  retryOnMount: notAnsweredMissing,
} as const;

/** What a query builder says of its single read (`singleRead`) beyond where it is sent: each mark
 *  is set or left out. */
interface SingleReadMarks {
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
 *  values are not all known yet names none, as its single read would address no record. */
function singleRead(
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

/**
 * `options` with its read sent through `together`, the reads of the page the query is drawn on,
 * where that page gathers them and the query names its single read (`singleRead`): the query keeps
 * its key and every option but how it fetches and, for a read an event announces, when it is
 * fetched again, so the record lands where its single read lands, and the hover card, the
 * Conversation and the event refresh rules share it. A fetch this reader starts whose first attempt
 * runs at once goes through the page's reads, and so does every retry of it
 * (`firstAttemptFunction`), so none of them is a request of its own. A read an event announces is
 * fetched again only by the event refresh rules (`EVENT_FRESH`, with a read Dispatch answered with
 * its target's absence not read again on focus, `referenceFocus`), whatever its builder gives other
 * surfaces - a project's architecture among them - so a tab shown again sends the page no read of
 * several records for a link nothing changed. A read whose record no event announces
 * (`SingleReadMarks.unannounced`) keeps its own staleness and focus rule, those `options` give it,
 * since no event would read it again: a focus once it is stale reads it again, through the page's
 * reads where this reader is the first observer of the key that refetches on focus
 * (`Query.onFocus`). A fetch of a query that already holds data - an event's refresh, a focus read,
 * the refresh after a gap - is a refresh (`ReadsTogether.read`): it goes at the page's next flush,
 * and no reader's hold keeps it back. A query's very first fetch - no data, no error, no failed
 * attempt, never fetched and not marked stale - takes, with no request, the answer another query
 * holds of the same single read where that query says its answer may stand for its siblings'
 * (`referenceReadAnswersSiblings`: every event that refreshes them refreshes it), so two keys of
 * one read make one member. It takes none with a fetch out, since the scheduler forgives an event's
 * refresh as it starts that fetch, and none whose event refresh is still owed (`owesRefresh`), none
 * an event marked stale and none whose last read failed. Every later fetch reads, whatever drives
 * it - a retry, a caller asking again, an event, which can refetch a query before it marks that
 * query's siblings. Elsewhere, `options` as they are.
 */
export function readTogetherOptions<TOptions extends { meta?: QueryMeta | undefined }>(
  options: TOptions,
  together: ReadsTogether | undefined
): TOptions {
  const read = options.meta?.referenceRead;
  if (together === undefined || typeof read !== "string") return options;
  const enables = options.meta?.referenceReadEnables === true;
  const freshness =
    options.meta?.referenceReadUnannounced === true
      ? {}
      : { ...EVENT_FRESH, refetchOnWindowFocus: referenceFocus(EVENT_FRESH.refetchOnWindowFocus) };
  return {
    ...options,
    ...freshness,
    queryFn: (context: QueryFunctionContext) => {
      const own = context.client.getQueryState(context.queryKey);
      const refresh = own?.data !== undefined;
      const firstFetch =
        own !== undefined &&
        !refresh &&
        own.dataUpdateCount === 0 &&
        own.errorUpdateCount === 0 &&
        own.fetchFailureCount === 0 &&
        !own.isInvalidated;
      if (firstFetch) {
        const sibling = context.client
          .getQueryCache()
          .getAll()
          .find(
            (query) =>
              query.meta?.referenceRead === read &&
              query.meta?.referenceReadAnswersSiblings === true &&
              query.state.status === "success" &&
              query.state.fetchStatus === "idle" &&
              !query.state.isInvalidated &&
              !owesRefresh(context.client, query) &&
              query.state.data !== undefined
          );
        if (sibling !== undefined) return sibling.state.data;
      }
      // The member is the single read's own body, the data the query's own function answers: the
      // route answers it by that read's handler (`GET /api/v1/reference-reads`).
      return together.read(read, enables, refresh);
    },
  } as TOptions;
}

/**
 * One read a drawn reference makes, or none: `options` while the reference has what the read
 * needs, undefined until then. TanStack reads `retryOnMount` only where an observer subscribes
 * with its read enabled; an observer whose read is enabled later, or whose key changes - a
 * reference whose short id resolves after it mounts, a document whose id arrives with its
 * issue, a question map once a `#id` is typed - asks a failed read again whatever
 * `REFERENCE_READ` says (`shouldFetchOptionally`). So the read is a list of zero or one read
 * (`useQueries`): a read that arrives later is a new observer, which subscribes enabled and
 * holds to `REFERENCE_READ` as a read made at mount does. A read that says otherwise for itself
 * keeps what it says. Under a hold (`ReferenceReadsHeld`) the observer stays unsubscribed, and
 * subscribes when the hold ends, under the same rule. On a page that gathers its reads
 * (`ReadTogether`), the read goes with the page's others (`readTogetherOptions`). Its retries
 * and its window focus are its own rules, else the client's, with a target Dispatch answered
 * does not exist taken out (`referenceRetry`, `referenceFocus`). Undefined while there is no read.
 */
export function useReferenceQuery<
  TQueryFnData,
  TData = TQueryFnData,
  TQueryKey extends QueryKey = QueryKey,
>(
  options: UseQueryOptions<TQueryFnData, Error, TData, TQueryKey> | undefined
): UseQueryResult<TData, Error> | undefined {
  const held = useContext(ReferenceReadsHeld);
  const together = useReadsTogether();
  const defaults = useQueryClient().getDefaultOptions().queries;
  const queries: UseQueryOptions<TQueryFnData, Error, TData, TQueryKey>[] =
    options === undefined
      ? []
      : [
          readTogetherOptions(
            {
              ...REFERENCE_READ,
              ...options,
              retry: referenceRetry(options.retry ?? defaults?.retry ?? 3),
              refetchOnWindowFocus: referenceFocus(
                options.refetchOnWindowFocus ?? defaults?.refetchOnWindowFocus
              ),
            },
            together
          ),
        ];
  const [result] = useQueries({ queries, subscribed: !held });
  return result as UseQueryResult<TData, Error> | undefined;
}

/** Whether `result`, a read whose answer makes more reads, is still out: asked and not yet
 *  answered. A read that failed or that is not asked is not, so no reader waits on it. A caller
 *  under a hold (`ReferenceReadsHeld`) waits on nothing, since its observer asks nothing. */
export function answerStillOut(
  result: { readonly data: unknown; readonly fetchStatus: FetchStatus } | undefined
): boolean {
  return result !== undefined && result.data === undefined && result.fetchStatus === "fetching";
}

/** What a reference to an issue, or to one of its documents, shows: the issue's title and status
 *  and each document's name, kind, latest version and whether it is the spec
 *  (`GET /issues/{key}/summary`). Fetched again only by an event that can change it, or on focus
 *  after it failed. */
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
 *  change it, or on focus after it failed. */
export const documentSummaryQuery = (project: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["doc-summary", project, slug],
    queryFn: () => api.getProjectDocumentSummary(project ?? "", slug ?? ""),
    ...singleRead("/api/v1/projects/{key}/artifacts/{slug}/summary", { key: project, slug }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

/** One issue message and its replies, as the Conversation's landing reads it, and a reference
 *  and the hover card under its own options (`messageReferenceQuery`). Outside the `["issue"]`
 *  prefix, so a refresh of issue details leaves it alone. */
export const messageQuery = (key: string | undefined, id: string | undefined) =>
  queryOptions({
    queryKey: ["issue-message", key, id],
    queryFn: () => api.getMessage(key ?? "", id ?? ""),
    ...singleRead("/api/v1/issues/{key}/messages/{id}", { id, key }),
  });

/** An artifact of an agent's conversation, by its session and slug. No event announces an upload
 *  to the conversation: only the uploader's own browser reads it again (`refreshOwnerArtifacts`),
 *  so the read keeps its own staleness on a page that gathers its reads (`unannounced`). */
export const agentArtifactQuery = (session: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["agent-artifacts", session, slug],
    queryFn: () => api.getAgentArtifact(session ?? "", slug ?? ""),
    ...singleRead(
      "/api/v1/agents/{session_id}/artifacts/{slug}",
      { session_id: session, slug },
      undefined,
      { unannounced: true }
    ),
  });

/** Every artifact of an agent's conversation, newest first: what the picker opens under the
 *  session's row. Its key is the prefix of each one's own read above, so an upload to the
 *  conversation (`refreshOwnerArtifacts`) refreshes the list and its members alike. */
export const agentArtifactsQuery = (session: string | undefined) =>
  queryOptions({
    queryKey: ["agent-artifacts", session],
    queryFn: () => api.listAgentArtifacts(session ?? ""),
  });

/** A document's live text, or one immutable version of it when the reference pins a version. */
export const artifactTextQuery = (id: string | undefined, version: number | undefined) =>
  queryOptions<ArtifactText | ArtifactVersionContent>({
    queryKey: ["artifact", id, version ?? "text"],
    queryFn: () =>
      version === undefined
        ? api.getArtifactText(id ?? "")
        : api.getArtifactVersion(id ?? "", version),
  });

/** One ask with its thread, followers, and edits. */
export const askQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: ["ask", id],
    queryFn: () => api.getAsk(id ?? ""),
    ...singleRead("/api/v1/asks/{id}", { id }),
  });

/** One comment with its replies. */
export const commentQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: ["comment", id],
    queryFn: () => api.getComment(id ?? ""),
    ...singleRead("/api/v1/comments/{id}", { id }),
  });

/** The read a drawn reference makes of an ask - its link, its cards, the hover card's warm-up and
 *  the citation of a part of it - kept fresh by events (`EVENT_FRESH`): the event refresh rules
 *  name its key (`appendAskReads`, `appendCommentReads` for a reply on the ask, and
 *  `changedReferenceTargets` for a citation the ask counts). Staleness is the observer's, so a
 *  page of its own that observes `askQuery`, a landing on the ask (`useItemLanding`) among them,
 *  keeps the app's defaults. */
const askReferenceQuery = (id: string | undefined) =>
  queryOptions({ ...askQuery(id), ...EVENT_FRESH });

/** The read a drawn reference makes of a comment, kept fresh by events as an ask's is
 *  (`askReferenceQuery`): the event refresh rules name its key (`appendCommentReads`). */
const commentReferenceQuery = (id: string | undefined) =>
  queryOptions({ ...commentQuery(id), ...EVENT_FRESH });

/** The read a drawn reference makes of an issue message, kept fresh by events as an ask's is
 *  (`askReferenceQuery`): every message event of the issue refreshes the issue's message reads,
 *  by their key's prefix. */
const messageReferenceQuery = (key: string | undefined, id: string | undefined) =>
  queryOptions({ ...messageQuery(key, id), ...EVENT_FRESH });

/** A project's architecture, which is where a component's own title is: the one read behind a
 *  component reference, keyed as the picker's own read of the same tree is
 *  (`features/refs/useRefPicker.ts`), so a box that has listed a project's components and a
 *  body that names one of them share the answer. */
export const architectureQuery = (project: string | undefined) =>
  queryOptions({
    queryKey: ["architecture", project],
    queryFn: () => api.getArchitecture(project ?? ""),
    ...singleRead("/api/v1/projects/{key}/architecture", { key: project }),
  });

/** `GET /api/v1/references?to=<reference>`: the node a reference names and the edges pointing at
 *  it, read by the Referenced by panel and, for a block, by the reference's title and card. */
export const referencesQuery = (reference: string | undefined) =>
  queryOptions({
    queryKey: ["references", "to", reference] as const,
    queryFn: () => api.getReferences(reference ?? ""),
    ...singleRead("/api/v1/references", {}, { to: reference }),
  });

/** A block reference's graph read, under the Referenced by panel's key: its node carries the
 *  block's whole text and, for a pinned reference, its pin. A link to a block reads it as a link
 *  to an issue reads its summary, fetched again only by an event that can change it (a version of
 *  the block's document, a citation of the block added or removed, an edit of the comment whose
 *  block it is, or a reply that names the block), or on focus after it failed. A read that answers
 *  that the block is gone shows none of the text it held before (`useReferenceData`). Its answer
 *  can make one more read - a gone block of a comment or a message reads that post - so a page
 *  that gathers its reads puts it first in its next request and sends it whatever holds
 *  (`singleRead`'s `enables`), and the reader of a post's block holds the page's last request
 *  until it answers. */
export const blockQuery = (reference: string | undefined) => {
  const graphRead = referencesQuery(reference);
  return queryOptions({
    ...graphRead,
    ...(graphRead.meta === undefined
      ? {}
      : { meta: { ...graphRead.meta, referenceReadEnables: true as const } }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });
};

/** `GET /api/v1/references/questions?kind=&id=` for one source: the server's own question map
 *  for that source's text (`refs.ScopeOf` for the document the text belongs to, `refs.QuestionMap`
 *  for the questions that document's latest version declares) - the one map the page and the
 *  reference graph share. Keyed by the source, so two texts of one source read it once. A text
 *  reads it to learn which document it belongs to, and draws its `#id`s from that document's own
 *  read (`useQuestionMap`). A source whose text belongs to no document answers 404, which leaves
 *  its `#id`s as plain text, so the read is not retried. While the document a text belongs to is
 *  deleted, the document's own read and the read of each of its sources answer
 *  `410 ARTIFACT_DELETED`, which names no document. Events keep it fresh (`EVENT_FRESH`,
 *  `questionMapTargets` in `api/event-refresh.ts`): a change of project access reads every source's
 *  read again; a document's delete and its restore read again its own read and each source's read
 *  that names it, and the restore each source's read that holds no answer and was refused
 *  `410 ARTIFACT_DELETED`; a document's own read, which every text bound to it draws from, is read
 *  again by a version of the document and by an ask event of its block asks or of an ask its map
 *  holds; and the whole-cache refresh after a gap in the feed reads them all. */
export const questionsQuery = (source: TextSource | undefined) =>
  queryOptions({
    queryKey: ["references", "questions", source?.kind, source?.id] as const,
    queryFn: async () => {
      // `useQuestionMap` enables the read only for a text that names its source, so an absent
      // one never reaches Dispatch.
      if (source === undefined) {
        throw new Error("the question map is read for one named source");
      }
      return await api.getReferenceQuestions(source.kind, source.id);
    },
    ...singleRead(
      "/api/v1/references/questions",
      {},
      { id: source?.id, kind: source?.kind },
      { enables: true }
    ),
    retry: false,
    ...EVENT_FRESH,
  });

/** The question map a text's `#id`s resolve against (`useQuestionMap`): its answer, and whether a
 *  read of it is still out, which a reader on a page that gathers its reads holds them for
 *  (`useHoldReadsTogether`), since the asks the map names are read once it answers. */
interface QuestionMapRead {
  readonly answer: ReferenceQuestions | undefined;
  readonly awaiting: boolean;
}

/**
 * The question map a `#id` in `source`'s text resolves against, read while `enabled` (the text
 * writes a `#id`); its answer is undefined until it answers, and for a text that names no source
 * or belongs to no document. The read of the source (`questionsQuery`) names the document its
 * text belongs to. A text of a document is that document's read itself; any other text then
 * reads the document named as a source of its own, under the key a text of the document reads it
 * by, so every text bound to the document shares that one read, and an event that changes the
 * map costs one read for the document rather than one for each source (`questionMapTargets` in
 * `api/event-refresh.ts`). It answers the document's map once that read has answered, and the
 * source's until then. A source whose document the page already holds (`TextSource.document`,
 * an ask block's document) reads that document's map alone, the read its source's answer would
 * have named, so the ask blocks of a document cost that document's one read. Both are reads a
 * drawn reference makes (`useReferenceQuery`). `awaiting` holds while either read is out.
 */
export function useQuestionMap(source: TextSource | undefined, enabled: boolean): QuestionMapRead {
  const held = useContext(ReferenceReadsHeld);
  const known = source?.kind === "artifact" ? undefined : source?.document;
  const sourceRead = useReferenceQuery(
    enabled && source !== undefined && known === undefined ? questionsQuery(source) : undefined
  );
  // A document's own text is that document's read. Any other source names its document in its
  // own read's answer, which it makes only where the page does not already hold the document.
  const named = source?.kind === "artifact" ? undefined : sourceRead?.data?.document;
  const document = enabled && known !== undefined ? known : named;
  const documentRead = useReferenceQuery(
    document === undefined
      ? undefined
      : questionsQuery({ id: document, issue: undefined, kind: "artifact" })
  );
  return {
    answer: documentRead?.data ?? sourceRead?.data,
    awaiting: !held && (answerStillOut(sourceRead) || answerStillOut(documentRead)),
  };
}

/** The question map of a read's answer: each question block id its document declares to the
 *  `dispatch://` reference of the ask settled for it, as the server writes that address. A
 *  block whose ask has no address - an ask on an agent conversation's document - is left out,
 *  since no reference names it. Undefined until the read answers. */
export function questionReferences(
  answer: ReferenceQuestions | undefined
): Readonly<Record<string, string>> | undefined {
  if (answer === undefined) {
    return undefined;
  }
  const questions: Record<string, string> = {};
  for (const question of answer.questions ?? []) {
    if (question.reference !== "") {
      questions[question.block_id] = question.reference;
    }
  }
  return questions;
}

/** The document a reference names, as much of it as a reference shows: an issue summary's
 *  document, a project document's summary, or an agent conversation's artifact cut to the same
 *  fields. `latest_version` is its greatest version number, null when it has none. */
export type ReferenceArtifact = Pick<
  IssueReferenceSummaryDocument,
  "id" | "kind" | "latest_version" | "name"
>;

/** An agent conversation's artifact as a `ReferenceArtifact`; its versions are in number order. */
function agentReferenceArtifact(artifact: Artifact): ReferenceArtifact {
  return {
    id: artifact.id,
    kind: artifact.kind,
    latest_version: (artifact.versions ?? []).at(-1)?.number ?? null,
    name: artifact.name,
  };
}

/** The issue's spec among an issue summary's documents, or undefined until the summary is read. */
export function summarySpec(
  summary: IssueReferenceSummary | undefined
): IssueReferenceSummaryDocument | undefined {
  return (summary?.documents ?? []).find((document) => document.primary);
}

/** The block a route names, as the reference its graph read is keyed by; undefined for a route
 *  that names no block. */
function blockReferenceOf(route: DispatchReferenceRoute | undefined): string | undefined {
  return route !== undefined && "block" in route && route.block !== undefined
    ? buildDispatchReference(route)
    : undefined;
}

/** The reference's target records, each present once its query resolved. `issue` is the issue
 * summary behind an issue or issue-document reference; `artifact` is the document a
 * document/artifact reference names (never the owning issue's primary spec); `markdown` is that
 * document's text at the referenced version, read only when the caller asked for it; `block` is a
 * block reference's graph read, whose node carries the block's whole text and, for a pinned
 * reference, its pin, undefined once the read answers that the block is gone. A block reference
 * reads that alone - its document's name is the hover card's own read (`useBlockDocument`) -
 * save where the read answers that a block of a comment or message is gone: that post's own
 * read is then `comment` or `message`, whose mark says whether its author deleted it. */
export interface ReferenceData {
  readonly issue: IssueReferenceSummary | undefined;
  readonly artifact: ReferenceArtifact | undefined;
  readonly markdown: string | undefined;
  /** The reading Go made of `markdown`, which a card draws. */
  readonly markdownTree: DisplayTree | undefined;
  readonly ask: AskRead | undefined;
  readonly comment: CommentRead | undefined;
  readonly message: MessageRead | undefined;
  readonly block: GraphReferences | undefined;
  /** The component a component reference names, once its project's architecture is read: the
   *  one record behind that kind, and what gives the reference the component's own title. */
  readonly component: ArchitectureComponentRead | undefined;
  /** A session reference's title: the registry's, trimmed, for a session it lists with a
   *  non-blank one (`registeredTitle`), else the one Dispatch answered for a session it holds a
   *  record of (`known-sessions.ts`); undefined otherwise. */
  readonly sessionTitle: string | undefined;
  /** Whether Dispatch holds a record of the session a session reference names. */
  readonly sessionKnown: boolean;
  /** Whether Dispatch knows the person a person reference names: their login is one of the
   *  people who have signed in, the people the reference picker lists where no issue is in hand
   *  (`useRefPicker.ts`). False while that list loads and for any other reference. */
  readonly personKnown: boolean;
  /** Whether the role a role reference names is known (`role-holders.ts`): a session the
   *  registry lists holds it, or the collaborators of the issue the record is on record it - the
   *  roles the picker offers, running and not (`party-options.ts`). False while those load and
   *  for any other reference. */
  readonly roleKnown: boolean;
  /** Whether Dispatch answered that the target does not exist: the read of the record behind the
   *  reference answered 404 (a project with no architecture among them), or the read that lists
   *  it came back without it -
   *  an issue's artifacts with neither the slug nor, for a document, the name an artifact
   *  reference writes (`artifactAtAddress`), missing while the names read is out,
   *  after it fails and when it answers the address gone, and not missing only once it answers the
   *  document with the mark of a delete (`documentDeletion`), a project's architecture without the
   *  component, Dispatch's record of sessions without the session (one the registry lists, and
   *  one that ended, are both known), the registry without a session that holds the role and the
   *  record's issue's collaborators without it. False while loading and for any other failure, so
   *  a reference that names a real target never loses its link to a slow or dropped read. The
   *  document editor reads the same answer (`document-references.tsx`, through
   *  `useReferenceTarget`), so a comment and the editor cannot disagree. */
  readonly missing: boolean;
  /** The deletion of a block's document, comment or message: from its graph node, the
   *  document's 410 refusal, or the post's own read after a 404. Null when no delete is known. */
  readonly blockDeletion: PostDeletion | null;
  /** The delete of the whole document a document reference names: the mark the names read
   *  answers for its address (`ReferenceTarget.deleted_at`, `deleted_by`), read only where the
   *  summary that lists the document leaves it out (an issue's) or answers
   *  `410 ARTIFACT_DELETED` (a project's), since neither carries a deleted document. Null for a
   *  document that stands, while that read loads, and for every other target. */
  readonly documentDeletion: PostDeletion | null;
  /** Whether Dispatch refused a read of the post the reference names: the read of an ask, a
   *  comment, a message or a block, or the read that resolves a short id, answered a 4xx - a
   *  record that does not exist, an id no record can carry, a short id that names no one item, a
   *  record the reader may not see. Such a reference names no post, so it reads as the words its
   *  author wrote, never as a citation (`useReferenceLabel`); a 5xx and a dropped connection are
   *  no refusal. */
  readonly refused: boolean;
}

export interface ReferenceReadOptions {
  /** Whether to read the named document's text into `markdown`. The Unfurl card and the hover
   *  card show it; an inline link shows only a title and reads none. */
  readonly text: boolean;
}

/** Warms every query the hover card will read for route, so a card mounted after the hover
 * delay renders populated instead of in its loading form: an issue's full read and its primary
 * spec text (the card's issue view, which no link reads); a document's summary, then its text once
 * its id is known; a block's graph read and, for a block of a document, the summary that names its
 * document, and no document text (a block of a comment or message is its graph read alone, whose
 * node carries the block's text); an ask's, comment's or message's own read. Every key comes from
 * the query builders above, and a read a link also observes is warmed under the options the link
 * observes it with, so a hover fetches no read events keep fresh again once it has answered,
 * however long ago that was. */
export function prefetchReference(queryClient: QueryClient, route: DispatchReferenceRoute): void {
  const warmText = (
    artifact: Pick<ReferenceArtifact, "id" | "kind"> | undefined,
    version: number | undefined
  ) => {
    if (artifact?.kind === "doc") {
      void queryClient.prefetchQuery(artifactTextQuery(artifact.id, version));
    }
  };
  const block = blockReferenceOf(route);
  if (block !== undefined) {
    void queryClient.prefetchQuery(blockQuery(block));
    if (itemOfBlock(route) !== undefined) {
      return;
    }
    if (route.kind === "document") {
      void queryClient.prefetchQuery(documentSummaryQuery(route.project, route.slug));
    } else if ("key" in route) {
      void queryClient.prefetchQuery(issueSummaryQuery(route.key));
    }
    return;
  }
  switch (route.kind) {
    case "agent-artifact": {
      const query = agentArtifactQuery(route.session, route.slug);
      void queryClient.prefetchQuery(query).then(() => {
        const artifact = queryClient.getQueryData(query.queryKey);
        warmText(
          artifact === undefined ? undefined : agentReferenceArtifact(artifact),
          route.version
        );
      });
      return;
    }
    case "message":
      void queryClient.prefetchQuery(messageReferenceQuery(route.key, route.id));
      return;
    case "ask":
      void queryClient.prefetchQuery(askReferenceQuery(route.id));
      return;
    case "comment":
      void queryClient.prefetchQuery(commentReferenceQuery(route.id));
      return;
    case "document": {
      if (route.item?.kind === "ask") {
        void queryClient.prefetchQuery(askReferenceQuery(route.item.id));
        return;
      }
      if (route.item?.kind === "comment") {
        void queryClient.prefetchQuery(commentReferenceQuery(route.item.id));
        return;
      }
      const query = documentSummaryQuery(route.project, route.slug);
      void queryClient
        .prefetchQuery(query)
        .then(() => warmText(queryClient.getQueryData(query.queryKey), route.version));
      return;
    }
    case "artifact": {
      const query = issueSummaryQuery(route.key);
      void queryClient.prefetchQuery(query).then(() => {
        warmText(
          artifactAtAddress(queryClient.getQueryData(query.queryKey)?.documents, route.slug),
          route.version
        );
      });
      return;
    }
    case "agent-session":
    case "role":
    case "person":
      // A party is a reader, not a record: there is no read behind one to warm.
      return;
    case "component":
      void queryClient.prefetchQuery(architectureQuery(route.project));
      return;
    default: {
      const query = issueQuery(route.key);
      void queryClient
        .prefetchQuery(query)
        .then(() => warmText(primarySpec(queryClient.getQueryData(query.queryKey)), undefined));
    }
  }
}

/** The whole id each short id of a prefix's graph read names, to the reference it is stored
 *  under: a block by its block id, every other record by its own. A read that answered nothing
 *  names nothing, and the reference stays as the text wrote it. */
export function resolvedPrefixItems(
  answer: GraphReferences | undefined
): Readonly<Record<string, string>> {
  const node = answer?.node;
  const reference = node?.ref;
  if (node === undefined || reference === undefined) {
    return {};
  }
  const id = node.block_id ?? node.id;
  return id === "" ? {} : { [id]: reference };
}

/** `route` with every id it writes short written whole by `answer`, the graph read of its
 *  `prefix` (`useWholeRouteRead`): `route` as it stands where it writes each id whole. */
export function wholeRouteOf(
  route: DispatchReferenceRoute | undefined,
  prefix: string | undefined,
  answer: GraphReferences | undefined
): DispatchReferenceRoute | undefined {
  return route === undefined || prefix === undefined
    ? route
    : routeWithWholeIds(route, resolvedPrefixItems(answer));
}

/** `useWholeRouteRead`'s answer: the route with its short ids replaced, the reference its graph
 *  read was keyed by (undefined for a route that writes every id whole, which reads nothing),
 *  and that read, for a caller that also shows what an ambiguous prefix matched. */
export interface WholeRouteRead {
  readonly prefix: string | undefined;
  readonly resolution: UseQueryResult<GraphReferences>;
  readonly route: DispatchReferenceRoute | undefined;
}

/**
 * `route` with every id it writes short replaced by the whole id it names, which one graph read
 * of the reference as written answers (`GET /api/v1/references?to=…`, which the server resolves
 * within the owner the reference names). A route that writes every id whole - every reference a
 * page or a node gave - is answered as it stands and reads nothing extra. One whose short id
 * names nothing yet, or nothing at all, is `undefined`, so the record behind it is read under
 * its whole id or not at all and nothing is ever cached under a prefix.
 *
 * The read itself is returned beside it, for the surfaces that show an ambiguous prefix's
 * matches (`ArtifactDocument`, `useItemLanding`); a caller that wants the route alone reads
 * `.route`. `observer` is the caller's own options for that read: a drawn reference passes
 * `REFERENCE_READ`, and a page of its own leaves TanStack's defaults. Under a hold
 * (`ReferenceReadsHeld`) the read's observer stays unsubscribed until the hold ends. It is a read
 * of its own on every page, a page that gathers its reads (`ReadTogether`) among them, never a
 * member of a read of several records. On such a page it holds the page's reads while it is out
 * (`useHoldReadsTogether`), so the record behind it, read under its whole id in the render the
 * answer lands in, goes in the page's last request, which it held back, however late it answers.
 */
export function useWholeRouteRead(
  route: DispatchReferenceRoute | undefined,
  observer: Partial<typeof REFERENCE_READ> = {}
): WholeRouteRead {
  const prefix = route === undefined ? undefined : prefixReference(route);
  const held = useContext(ReferenceReadsHeld);
  const resolution = useQuery({
    ...referencesQuery(prefix),
    ...observer,
    enabled: prefix !== undefined,
    subscribed: !held,
  });
  useHoldReadsTogether(!held && answerStillOut(resolution));
  return { prefix, resolution, route: wholeRouteOf(route, prefix, resolution.data) };
}

/** Whether a read failed because Dispatch answered that its record does not exist. */
export function answeredNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

/** A read behind a drawn reference as it stands: its answer and its last error, which a hook's
 *  result of the read and the query cache's state of it both hold. */
export interface ReadAnswer<T> {
  readonly data: T | undefined;
  readonly error: unknown;
}

/** The read of an agent conversation's artifact a reference to it makes, which it reads as a
 *  `ReferenceArtifact`. */
const sessionArtifactQuery = (session: string, slug: string) =>
  queryOptions({ ...agentArtifactQuery(session, slug), select: agentReferenceArtifact });

/** The reads behind one drawn reference that its route decides (`referenceReads`), each a
 *  query's options or undefined where the reference makes none, with what of the route decides
 *  the reads an answer makes later (`postReads`, `deletionRead`) and what the answers mean
 *  (`referenceData`). */
export interface ReferenceReads {
  /** The route with every id it writes whole. */
  readonly route: DispatchReferenceRoute | undefined;
  /** The record the route names, read on its own: none for a block of a comment or a message,
   *  which is read from its graph node alone. */
  readonly record: DispatchReferenceRoute | undefined;
  readonly blockItem: ReturnType<typeof itemOfBlock>;
  /** The project document a reference to the whole document names. */
  readonly document: Extract<DispatchReferenceRoute, { kind: "document" }> | undefined;
  readonly component: Extract<DispatchReferenceRoute, { kind: "component" }> | undefined;
  /** Whether the route as the reference writes it names a block of a document. */
  readonly documentBlock: boolean;
  /** Whether the route names a block of a comment or a message (`goneBlockPost`). */
  readonly postBlock: boolean;
  /** The version a reference to a document pins. */
  readonly version: number | undefined;
  readonly block: ReturnType<typeof blockQuery> | undefined;
  readonly issue: ReturnType<typeof issueSummaryQuery> | undefined;
  readonly projectDocument: ReturnType<typeof documentSummaryQuery> | undefined;
  readonly sessionArtifact: ReturnType<typeof sessionArtifactQuery> | undefined;
  readonly ask: ReturnType<typeof askReferenceQuery> | undefined;
  readonly architecture: ReturnType<typeof architectureQuery> | undefined;
  readonly people: ReturnType<typeof usersQuery> | undefined;
}

/** The reads behind a reference to `route`, every id it writes whole, that the route decides,
 *  `given` the route as the reference writes it. */
export function referenceReads(
  given: DispatchReferenceRoute | undefined,
  route: DispatchReferenceRoute | undefined
): ReferenceReads {
  const blockReference = blockReferenceOf(route);
  const blockItem = route === undefined ? undefined : itemOfBlock(route);
  // A block of a comment or message is read from its graph node alone, which carries its text:
  // no issue, document, ask, comment or message read behind it, save the post's own read where
  // the block read answers that the block is gone (`goneBlockPost`).
  const record = blockItem !== undefined ? undefined : route;
  const issueRoute =
    route === undefined || !("key" in route) || blockReference !== undefined ? undefined : route;
  // An ask, comment or message under an issue shows only its own record.
  const summaryKey =
    issueRoute === undefined ||
    issueRoute.kind === "ask" ||
    issueRoute.kind === "comment" ||
    issueRoute.kind === "message"
      ? undefined
      : issueRoute.key;
  // An ask or comment on a project document shows only its own record, and a block its own text.
  const document =
    route?.kind === "document" && route.item === undefined && blockReference === undefined
      ? route
      : undefined;
  const askId =
    record?.kind === "ask"
      ? record.id
      : record?.kind === "document" && record.item?.kind === "ask"
        ? record.item.id
        : undefined;
  const component = route?.kind === "component" ? route : undefined;
  return {
    architecture: component === undefined ? undefined : architectureQuery(component.project),
    ask: askId === undefined ? undefined : askReferenceQuery(askId),
    block: blockReference === undefined ? undefined : blockQuery(blockReference),
    blockItem,
    component,
    document,
    documentBlock: isDocumentBlock(given),
    issue: summaryKey === undefined ? undefined : issueSummaryQuery(summaryKey),
    // A person is named by their login, which their address holds, once Dispatch knows the login:
    // the one read of everyone who has signed in, shared with every other person reference and
    // with the pickers that list them, and made only for a person reference.
    people: route?.kind === "person" ? usersQuery() : undefined,
    postBlock: blockItem !== undefined && blockItem.kind !== "ask",
    projectDocument:
      document === undefined ? undefined : documentSummaryQuery(document.project, document.slug),
    record,
    route,
    sessionArtifact:
      route?.kind === "agent-artifact"
        ? sessionArtifactQuery(route.session, route.slug)
        : undefined,
    version:
      route?.kind === "artifact" || route?.kind === "document" || route?.kind === "agent-artifact"
        ? route.version
        : undefined,
  };
}

/** Whether a block's read answered that the block is gone, rather than its document deleted. */
function blockGone(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.code === "NOT_FOUND";
}

/**
 * The comment or message whose block a reference names, where the block's read answered that
 * the block is gone. A delete clears every block its post held, so a block of a deleted comment
 * or message is gone and its read carries no mark. The post's own read carries it (`deleted_at`,
 * `deleted_by`), and that mark, not the refusal, says whether the post is deleted: a post that
 * stands, or one that cannot be read, leaves the block merely gone. The post is read only on that
 * 404, so a block whose read answers still reads its node alone, and never for a part of an ask,
 * which no delete marks, nor for a block of a deleted document, whose 410 no post's mark decides.
 */
export function goneBlockPost(
  reads: ReferenceReads,
  block: ReadAnswer<GraphReferences> | undefined
): ReferenceReads["blockItem"] {
  return reads.postBlock && blockGone(block?.error) ? reads.blockItem : undefined;
}

/** The read of the message and the comment a reference names, or of the post whose block is gone
 *  (`goneBlockPost`), each a query's options or undefined where it makes none. */
export function postReads(
  reads: ReferenceReads,
  gone: ReferenceReads["blockItem"]
): {
  readonly comment: ReturnType<typeof commentReferenceQuery> | undefined;
  readonly message: ReturnType<typeof messageReferenceQuery> | undefined;
} {
  const { record, route } = reads;
  const message =
    record?.kind === "message"
      ? record
      : gone?.kind === "message" && route?.kind === "message"
        ? route
        : undefined;
  const commentId =
    record?.kind === "comment"
      ? record.id
      : record?.kind === "document" && record.item?.kind === "comment"
        ? record.item.id
        : gone?.kind === "comment"
          ? gone.id
          : undefined;
  return {
    comment: commentId === undefined ? undefined : commentReferenceQuery(commentId),
    message: message === undefined ? undefined : messageReferenceQuery(message.key, message.id),
  };
}

/** The document a reference to a whole document names, from the read that lists it: a project
 *  document's summary, an agent conversation's artifact, or an issue's summary's document at the
 *  address. */
export function referencedDocumentOf(
  reads: ReferenceReads,
  issue: ReadAnswer<IssueReferenceSummary> | undefined,
  projectDocument: ReadAnswer<ReferenceArtifact> | undefined,
  sessionArtifact: ReadAnswer<ReferenceArtifact> | undefined
): ReferenceArtifact | undefined {
  const { route } = reads;
  if (reads.document !== undefined) return projectDocument?.data;
  if (reads.sessionArtifact !== undefined) return sessionArtifact?.data;
  return route?.kind === "artifact"
    ? artifactAtAddress(issue?.data?.documents, route.slug)
    : undefined;
}

/**
 * The names read of a whole document the read that lists it leaves out, or undefined. A whole
 * document its issue's summary leaves out, or whose project summary answers
 * `410 ARTIFACT_DELETED`, may be one a delete marked, which keeps its address and every link to
 * it: neither summary carries a deleted document, and the names read answers its mark
 * (`ReferenceTarget.deleted_at`, `deleted_by`). It is read only then, for that one address,
 * unpinned, since the mark is the document's whatever version a link pins, and kept fresh by
 * events as the summaries are (`EVENT_FRESH`): `artifact.removed` and `artifact.restored`
 * refresh it. The issue's summary that leaves the document out is the answer that it does not
 * exist, so the link reads missing while this read is out, after it fails and when it answers
 * the address gone; only its answer naming the document with a delete's mark makes the link a
 * deleted document's (`ReferenceData.missing`).
 */
export function deletionRead(
  reads: ReferenceReads,
  issue: ReadAnswer<IssueReferenceSummary> | undefined,
  projectDocument: ReadAnswer<ReferenceArtifact> | undefined,
  artifact: ReferenceArtifact | undefined
) {
  const { document, route } = reads;
  const absent =
    route?.kind === "artifact" && issue?.data !== undefined && artifact === undefined
      ? route
      : document !== undefined && isArtifactDeleted(projectDocument?.error)
        ? document
        : undefined;
  if (absent === undefined) return undefined;
  const address = buildDispatchReference({ ...absent, version: undefined });
  return queryOptions({
    ...referenceTargetsQuery([address]),
    ...singleRead("/api/v1/reference-targets", {}, { ref: address }),
    ...EVENT_FRESH,
  });
}

/** What the agent registry and Dispatch's record of sessions say of a session or a role
 *  reference (`useReferenceData`): its title and whether it is known (`ReferenceData`), and
 *  whether that says it does not exist. */
export interface PartyFacts {
  readonly missing: boolean;
  readonly roleKnown: boolean;
  readonly sessionKnown: boolean;
  readonly sessionTitle: string | undefined;
}

/** The answers of the reads behind one reference, each undefined where it makes none: those its
 *  route decides (`referenceReads`), the posts' (`postReads`), the names read
 *  (`deletionRead`) and the document's text, and `prefix`, the graph read that writes the
 *  route's short ids whole, undefined for a route that writes each whole. */
export interface ReferenceAnswers {
  readonly prefix: ReadAnswer<GraphReferences> | undefined;
  readonly block: ReadAnswer<GraphReferences> | undefined;
  readonly issue: ReadAnswer<IssueReferenceSummary> | undefined;
  readonly message: ReadAnswer<MessageRead> | undefined;
  readonly projectDocument: ReadAnswer<ReferenceArtifact> | undefined;
  readonly sessionArtifact: ReadAnswer<ReferenceArtifact> | undefined;
  readonly names: ReadAnswer<ReferenceTargetsAnswer> | undefined;
  readonly text: ReadAnswer<ArtifactText | ArtifactVersionContent> | undefined;
  readonly ask: ReadAnswer<AskRead> | undefined;
  readonly comment: ReadAnswer<CommentRead> | undefined;
  readonly architecture:
    | ReadAnswer<{ readonly components: readonly ArchitectureComponentRead[] | null }>
    | undefined;
  readonly people: ReadAnswer<readonly { readonly login: string }[]> | undefined;
}

/** What the reads behind a reference say of its target (`ReferenceData`), from their answers and
 *  what the registry says of a party (`parties`). */
export function referenceData(
  reads: ReferenceReads,
  answers: ReferenceAnswers,
  parties: PartyFacts
): ReferenceData {
  const { ask, architecture, block, comment, issue, message, names, people, text } = answers;
  const { route } = reads;
  // A 404 or a document-delete refusal replaces any cached block text. If the address was
  // short, its graph read can refuse the deleted document before giving back the whole id.
  const prefixError = answers.prefix?.error;
  const blockError =
    reads.documentBlock && isArtifactDeleted(prefixError) ? prefixError : block?.error;
  const blockOfDeletedDocument = isArtifactDeleted(blockError);
  const documentBlockDeletion =
    reads.documentBlock && blockOfDeletedDocument && blockError instanceof ApiError
      ? postDeletion({ deleted_at: blockError.deletedAt, deleted_by: blockError.deletedBy })
      : null;
  const gone = goneBlockPost(reads, block);
  const artifact = referencedDocumentOf(
    reads,
    issue,
    answers.projectDocument,
    answers.sessionArtifact
  );
  const namedDocument = names?.data?.targets[0];
  const documentDeletion =
    namedDocument?.kind === "artifact" && !namedDocument.gone ? postDeletion(namedDocument) : null;
  // TanStack keeps a query's last data through a failed refetch, so a link or card open when an
  // edit deletes its block, or a delete marks its document, would go on showing text its document
  // or item no longer holds. The read answers 404 `NOT_FOUND` for the one block and 410
  // `ARTIFACT_DELETED` for every block of the deleted document, and the link and card
  // then read as a freshly loaded page reads the same link. A pinned reference to a removed block
  // answers 200 with the pin's `removed` state and keeps its pinned text; any other failure (a
  // dropped connection, a 5xx) leaves the last data shown.
  const blockData = blockGone(block?.error) || blockOfDeletedDocument ? undefined : block?.data;
  const component = (architecture?.data?.components ?? []).find(
    (candidate) => candidate.id === reads.component?.id
  );
  const personKnown =
    route?.kind === "person" && (people?.data ?? []).some((person) => person.login === route.login);
  const textRead = text?.data;
  const post =
    gone === undefined
      ? undefined
      : gone.kind === "comment"
        ? comment?.data?.comment
        : message?.data?.message;
  const blockDeletion =
    documentBlockDeletion ??
    (gone === undefined ? postDeletion(blockData?.node) : postDeletion(post));
  // A block of a deleted document is not missing. A gone block of a post is missing only
  // when the post's own read says the post stands; a missing document block still answers 404.
  const blockMissing =
    (blockOfDeletedDocument && documentBlockDeletion === null) ||
    (answeredNotFound(block?.error) &&
      (gone === undefined || (post !== undefined && blockDeletion === null)));
  return {
    issue: issue?.data,
    artifact,
    markdown: textRead !== undefined && "markdown" in textRead ? textRead.markdown : undefined,
    markdownTree:
      textRead !== undefined && "markdown_tree" in textRead ? textRead.markdown_tree : undefined,
    ask: ask?.data,
    comment: comment?.data,
    message: message?.data,
    component,
    sessionTitle: parties.sessionTitle,
    sessionKnown: parties.sessionKnown,
    personKnown,
    roleKnown: parties.roleKnown,
    missing:
      parties.missing ||
      blockMissing ||
      [
        issue,
        message,
        answers.projectDocument,
        answers.sessionArtifact,
        ask,
        comment,
        architecture,
      ].some((read) => answeredNotFound(read?.error)) ||
      (reads.component !== undefined &&
        architecture?.data !== undefined &&
        component === undefined) ||
      (route?.kind === "artifact" &&
        issue?.data !== undefined &&
        artifact === undefined &&
        documentDeletion === null),
    block: blockData,
    blockDeletion,
    documentDeletion,
    refused:
      isRefusal(answers.prefix?.error) ||
      [block, ask, comment, message].some((read) => isRefusal(read?.error)),
  };
}

/** Every read behind one drawn reference, each made through `useReferenceQuery`, since each
 *  waits on something the reference may not have at mount: a short id's whole id, a document's
 *  id, the registry's answer. */
export function useReferenceData(
  given: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceData {
  const whole = useWholeRouteRead(given, REFERENCE_READ);
  const reads = referenceReads(given, whole.route);
  const route = reads.route;
  const block = useReferenceQuery(reads.block);
  // On a page that gathers its reads, the post read of a gone block is one the block read's
  // answer makes, so the reader of a block of a comment or a message holds the page's last request
  // while its block read is out, and the post read, made in the render the 404 lands in, joins the
  // request the hold kept back (`useHoldReadsTogether`). A block read that answers releases it
  // with no post read at all.
  const held = useContext(ReferenceReadsHeld);
  useHoldReadsTogether(!held && reads.postBlock && answerStillOut(block));
  const posts = postReads(reads, goneBlockPost(reads, block));
  const issue = useReferenceQuery(reads.issue);
  const message = useReferenceQuery(posts.message);
  const projectDocument = useReferenceQuery(reads.projectDocument);
  const sessionArtifact = useReferenceQuery(reads.sessionArtifact);
  const artifact = referencedDocumentOf(reads, issue, projectDocument, sessionArtifact);
  // On a page that gathers its reads, the names read is one a summary's answer makes, so the
  // reader of an issue's document holds the page's last request while the issue's summary is out,
  // and the reader of a project document while the document's summary is, and the names read,
  // made in the render that answer lands in, joins the request the hold kept back. The hold names
  // that summary as the read it waits on, which then leads the request it goes in rather than
  // wait in the one held for it. A summary that lists the document, or that fails other than with
  // the delete's 410, releases it with no names read.
  const awaitedSummary = (route?.kind === "artifact" ? reads.issue : reads.projectDocument)?.meta
    ?.referenceRead;
  useHoldReadsTogether(
    !held &&
      ((route?.kind === "artifact" && answerStillOut(issue)) || answerStillOut(projectDocument)),
    typeof awaitedSummary === "string" ? awaitedSummary : undefined
  );
  const names = useReferenceQuery(deletionRead(reads, issue, projectDocument, artifact));
  const text = useReferenceQuery(
    options.text && artifact?.kind === "doc"
      ? artifactTextQuery(artifact.id, reads.version)
      : undefined
  );
  const ask = useReferenceQuery(reads.ask);
  const comment = useReferenceQuery(posts.comment);
  const architecture = useReferenceQuery(reads.architecture);
  // A session is a target while Dispatch holds any record of it: listed by the registry's read of
  // its state, or, for one no registry row lists, answered by the one batched read of the page's
  // unlisted sessions. An ended session keeps its conversation, so it stays a link; an id no agent
  // ever held does not (R8). While a session reference is drawn it names its session in the page's
  // set, so the shell's one registry poll reads its state and a session renamed since the page
  // loaded reads as it is called now (R4) - in a draft's pill as in the record - without reading
  // the full roster. A role reference names its role the same way and reads its holders by the
  // one rule of what a known role is (`role-holders.ts`), which the picker's role rows follow too,
  // so a role a session takes up while the page is open comes to be named. A reference that holds
  // its reads (`ReferenceReadsHeld`) names neither and keeps no poll running until the hold ends
  // (`useAgentRegistry`).
  const sessionRoute = route?.kind === "agent-session" ? route : undefined;
  const roleRoute = route?.kind === "role" ? route : undefined;
  const registry = useAgentRegistry(
    { roles: [roleRoute?.role], sessions: [sessionRoute?.session] },
    sessionRoute !== undefined || roleRoute !== undefined
  );
  const listed =
    sessionRoute === undefined ? undefined : registeredAgent(registry.rows, sessionRoute.session);
  // The registry answered and does not list the session: only then is Dispatch's record of it
  // read, and only then can that record's answer make the reference missing.
  const unlisted =
    sessionRoute !== undefined && registry.rows !== undefined && listed === undefined;
  const recorded = useReferenceQuery(
    unlisted ? knownSessionQuery(sessionRoute.session) : undefined
  );
  const listedTitle =
    sessionRoute === undefined ? undefined : registeredTitle(registry.rows, sessionRoute.session);
  // A role is known while a session the registry lists holds it, or while the collaborators of
  // the issue the record is on record it: the issue's stopped roles, which the picker offers
  // under "Not running". Those collaborators are read only for a role the registry answered no
  // holder for, on a record of an issue, from the one entry the picker and the Collaborators tab
  // read. A role neither answer knows is no target: it reads as the words its writer wrote,
  // with no link. A collaborators answer made while the Legion registry did not answer holds no
  // role of anyone, so it is no answer about this one.
  const recordIssue = useContext(RecordIssue);
  const roleHeld =
    roleRoute !== undefined && roleHolders(registry.rows ?? EMPTY_AGENTS).has(roleRoute.role);
  const roleUnheld = roleRoute !== undefined && registry.known && !roleHeld;
  const collaborators = useReferenceQuery(
    roleUnheld && recordIssue !== undefined ? issueCollaboratorsQuery(recordIssue) : undefined
  );
  const roleKnown =
    roleHeld ||
    (roleRoute !== undefined && recordedRoles(collaborators?.data?.agents).has(roleRoute.role));
  const roleUnknown =
    roleUnheld &&
    !roleKnown &&
    (collaborators === undefined ||
      collaborators.data?.legion_registry === "ok" ||
      answeredNotFound(collaborators.error));
  const people = useReferenceQuery(reads.people);
  return referenceData(
    reads,
    {
      architecture,
      ask,
      block,
      comment,
      issue,
      message,
      names,
      people,
      prefix: whole.prefix === undefined ? undefined : whole.resolution,
      projectDocument,
      sessionArtifact,
      text,
    },
    {
      missing: (unlisted && recorded?.data?.known === false) || roleUnknown,
      roleKnown,
      sessionKnown: listed !== undefined || recorded?.data?.known === true,
      sessionTitle: listedTitle ?? recorded?.data?.title,
    }
  );
}

/** The document a block reference names, as the hover card shows it: the spec or the issue
 *  document from the issue's summary, or the project document's summary. Undefined until read, and
 *  for a route that names no block of a document: a block of a comment or message names its item,
 *  never a document, so it reads no summary. */
export function useBlockDocument(
  route: DispatchReferenceRoute | undefined
): ReferenceArtifact | undefined {
  const named =
    route === undefined || blockReferenceOf(route) === undefined || itemOfBlock(route) !== undefined
      ? undefined
      : route;
  const project = named?.kind === "document" ? named : undefined;
  const issueKey =
    named !== undefined && named.kind !== "document" && "key" in named ? named.key : undefined;
  const issue = useQuery({
    ...issueSummaryQuery(issueKey),
    ...REFERENCE_READ,
    enabled: issueKey !== undefined,
  });
  const projectDocument = useQuery({
    ...documentSummaryQuery(project?.project, project?.slug),
    ...REFERENCE_READ,
    enabled: project !== undefined,
  });
  switch (named?.kind) {
    case "document":
      return projectDocument.data;
    case "spec":
      return summarySpec(issue.data);
    case "artifact":
      return artifactAtAddress(issue.data?.documents, named.slug);
    default:
      return undefined;
  }
}

/** The text a block reference shows: the text the pinned version held for a pinned reference, the
 *  block's current text otherwise. */
export function blockText(node: GraphReferences["node"]): string | undefined {
  return node.pin === undefined ? node.text : node.pin.text;
}

/** The reading Go made of the text `blockText` answers, which a reference's title and card draw
 *  rather than parsing the block's markdown again. */
export function blockTextTree(node: GraphReferences["node"]): DisplayTree | undefined {
  return node.pin === undefined ? node.text_tree : node.pin.text_tree;
}

/**
 * Every query behind a resolved reference title, shared by the Unfurl card and the inline
 * `RefLink` markdown/document rendering so both draw from one fetch path. An ask, a comment or
 * an issue message (whether issue-scoped or nested under a project document's `item`) resolves
 * to its own text rather than the owning issue's title or document; everything else falls back
 * to the artifact name (a document reference) or the issue title. A title drawn from text its
 * author wrote (the question, the comment, the message's body) is that Markdown projected to
 * plain words and cut (`useMarkdownHeadline`): a link's text can hold no formatting, so a
 * `**Blocking:**` question titles its link `Blocking: …`, never `**Blocking:** …`. The
 * description is the target's own
 * Markdown, for the caller to render formatted: a message's body, a document's text (read only
 * with `options.text`), and an ask's or comment's text where the title had to cut it (a title
 * that holds the whole text needs no second copy under it); an issue with no document falls back
 * to its status. An ask or comment never borrows its issue's status or its document's text, while
 * it loads or after. A block of a document resolves to the headline of its own text, as an ask or
 * comment does: the text the pinned version held for a pinned reference, its current text
 * otherwise. A component resolves to its own title from its project's architecture, the one
 * record behind that kind. A session resolves to its title, a role to its token while it is
 * known (a session the registry lists holds it, or the record's issue's collaborators record it),
 * and a person to their login once Dispatch knows it (R5). A reference to an image artifact, of
 * an issue, a project or an agent's conversation, also answers its picture: the bytes route of
 * the version it pins, else of the latest. A comment, an issue message and a block of either
 * also answer the post's marks: its deletion and the time its author last edited it. A post - a
 * comment, an ask, a part of an ask, a message, or a block of a comment or a message - also
 * answers its maker, whom its citation names (`cited`): from its own read or, for a block or a
 * part, from the block's graph node (`made_by`, the maker its hover card names).
 */
export function useReferenceTarget(
  route: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceTarget {
  const data = useReferenceData(route, options);
  const own = authoredText(route, data);
  // The tree is the reading Go made of this text, and where there is one nothing here parses
  // markdown. An answer that carries none still has a title: a server that has not rolled yet,
  // or any caller that did not ask for trees, answers the markdown alone, and a deploy serving
  // two builds has a dashboard reading both at once. `useMarkdownHeadline` reads the fallback
  // only where `tree` is undefined, so a stored text that came with its tree is still parsed
  // nowhere (`e2e/parse-count.e2e.ts`). The title reads none of the references in it, so each
  // `dispatch://` one reads as its short form with either reading (`TITLE_NAMING`).
  const headline = useMarkdownHeadline(
    own.tree,
    linkTitleMax(route),
    WHOLE_TEXT,
    own.text,
    TITLE_NAMING
  );
  return referenceTarget(route, data, own, headline);
}

/** A target's own text, as its author wrote it (Markdown), and the reading Go made of it. */
export interface AuthoredText {
  readonly text: string | undefined;
  readonly tree: DisplayTree | undefined;
}

const NO_AUTHORED_TEXT: AuthoredText = { text: undefined, tree: undefined };

/** The text the target of a reference to `route` is named by the head of, as `data` reads it:
 *  an ask's question, a comment's or a message's body, a block's text (`blockText`); none for
 *  any other target. */
export function authoredText(
  route: DispatchReferenceRoute | undefined,
  { ask, block, comment, message }: ReferenceData
): AuthoredText {
  switch (route === undefined ? undefined : referenceTargetKind(route)) {
    case "ask":
      return { text: ask?.ask.question, tree: ask?.ask.question_tree };
    case "comment":
      return { text: comment?.comment.body, tree: comment?.comment.body_tree };
    case "block":
      return block === undefined
        ? NO_AUTHORED_TEXT
        : { text: blockText(block.node), tree: blockTextTree(block.node) };
    case "message":
      return { text: message?.message.body, tree: message?.message.body_tree };
    default:
      return NO_AUTHORED_TEXT;
  }
}

/** What the target of a reference to `route` shows of itself (`useReferenceTarget`), from what
 *  its reads say (`referenceData`), its own text (`authoredText`) and the headline cut from that
 *  text, undefined until it is cut. */
export function referenceTarget(
  route: DispatchReferenceRoute | undefined,
  data: ReferenceData,
  own: AuthoredText,
  headline: MarkdownHeadline | undefined
): ReferenceTarget {
  const {
    artifact,
    ask,
    block,
    blockDeletion,
    comment,
    documentDeletion,
    component,
    issue,
    markdown,
    markdownTree,
    message,
    missing,
    personKnown,
    refused,
    roleKnown,
    sessionKnown,
    sessionTitle,
  } = data;
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  const post =
    kind === "comment" ? comment?.comment : kind === "message" ? message?.message : undefined;
  const deleted =
    kind === "block" ? blockDeletion : kind === "document" ? documentDeletion : postDeletion(post);
  const edited = (kind === "block" ? block?.node.edited_at : post?.edited_at) ?? null;
  const author =
    kind === "ask" ? ask?.ask.author : kind === "block" ? block?.node.made_by?.[0] : post?.author;
  const cited =
    route === undefined || !citesPost(route) ? undefined : author === undefined ? {} : { author };

  let shown: ShownTarget;
  if (kind === "message") {
    // A message reads as the head of what it says, the way a comment does; its own body is the
    // description, which the cards under a message reference render formatted.
    shown = {
      title: headline?.text,
      description: message?.message.body,
      descriptionTree: message?.message.body_tree,
      picture: undefined,
    };
  } else if (kind === "session") {
    // A session reads as its title, and links while Dispatch holds a record of it.
    shown = {
      title: sessionTitle,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else if (kind === "component") {
    // A component is named by its architecture row, and says what it is in its own prose, which
    // the architecture read answers with Go's reading of it (`prose_tree`), as the component's
    // own page draws it (`ComponentDetails`). A component with no prose, or only blank prose,
    // has no description, so its card draws nothing under its title.
    const prose =
      component !== undefined && component.prose.trim() !== "" ? component.prose : undefined;
    shown = {
      title: component?.title,
      description: prose,
      descriptionTree: prose === undefined ? undefined : component?.prose_tree,
      picture: undefined,
    };
  } else if (kind === "ask" || kind === "comment" || kind === "block") {
    shown = {
      title: headline?.text,
      description: headline?.cut === true ? own.text : undefined,
      descriptionTree: headline?.cut === true ? own.tree : undefined,
      picture: undefined,
    };
  } else if (route?.kind === "role") {
    // A role is named by its token, which its address holds, while it is known (R5): a session
    // the registry lists holds it, or the collaborators of the record's issue record it. The page
    // it opens is the role's own. A role neither knows has no name, and reads as the words its
    // writer wrote.
    shown = {
      title: roleKnown ? route.role : undefined,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else if (route?.kind === "person") {
    // A person is named by their login, once Dispatch knows it (R5); a login it does not know
    // has no name, and reads as the words its writer wrote.
    shown = {
      title: personKnown ? route.login : undefined,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else {
    const text = markdown !== undefined && markdown.trim() !== "" ? markdown : undefined;
    const named = route === undefined ? undefined : referencedArtifact(route);
    shown = {
      title: issueOrDocumentTitle(route, issue, artifact),
      description: text ?? (artifact === undefined ? issue?.status : undefined),
      descriptionTree: text === undefined ? undefined : markdownTree,
      picture: named === undefined ? undefined : picturePath(named, artifact),
    };
  }
  // Only a session can exist with no title of its own: every other target's title says it does.
  // Only the issue itself, by its own address or a tab of its page, has a status of its own.
  return {
    ...shown,
    cited,
    deleted,
    edited,
    missing,
    refused,
    known: kind === "session" && sessionKnown && sessionTitle === undefined,
    status: route !== undefined && issueOfRoute(route) !== undefined ? issue?.status : undefined,
  };
}

/**
 * What a post's citation names it by (`CitedPost`): its maker, from the target's own read
 * (`cited`), beside what is read for the label alone, so the peek and a card read nothing for
 * it: for a part of an ask, its type, from the ask's own read, the one the page shares
 * (`askReferenceQuery`, `askPartType`); for an item of a project document, a part or a block of
 * one included, the document's name, from its summary (`documentSummaryQuery`). Neither read is
 * made for any other route. A part of an ask names no maker while its type is unread, where it
 * reads as a question: the maker of an answer part is the person who answered, who asked nothing.
 */
function useCitedPost(
  route: DispatchReferenceRoute | undefined,
  cited: Pick<CitedPost, "author"> | undefined
): CitedPost {
  const reads = citedPostReads(route);
  const ask = useReferenceQuery(reads.ask);
  const summary = useReferenceQuery(reads.summary);
  return citedPost(route, cited, ask?.data, summary?.data);
}

/** The part of an ask `route` cites, by the ask's id and the part's block id. */
function citedAskPart(
  route: DispatchReferenceRoute | undefined
): { readonly ask: string; readonly id: string } | undefined {
  const item = route === undefined ? undefined : itemOfBlock(route);
  return route !== undefined &&
    "block" in route &&
    route.block !== undefined &&
    item?.kind === "ask"
    ? { ask: item.id, id: route.block.id }
    : undefined;
}

/** The reads a citation of the post `route` makes beside the post's own (`useCitedPost`): the
 *  ask's, for a part of an ask, and the summary of the project document an item is on. */
export function citedPostReads(route: DispatchReferenceRoute | undefined): {
  readonly ask: ReturnType<typeof askReferenceQuery> | undefined;
  readonly summary: ReturnType<typeof documentSummaryQuery> | undefined;
} {
  const part = citedAskPart(route);
  const owner = route?.kind === "document" && route.item !== undefined ? route : undefined;
  return {
    ask: part === undefined ? undefined : askReferenceQuery(part.ask),
    summary: owner === undefined ? undefined : documentSummaryQuery(owner.project, owner.slug),
  };
}

/** What a citation names the post `route` by (`useCitedPost`), from its maker as the post's own
 *  read gives it (`cited`) and the answers of the citation's own reads (`citedPostReads`). */
export function citedPost(
  route: DispatchReferenceRoute | undefined,
  cited: Pick<CitedPost, "author"> | undefined,
  ask: AskRead | undefined,
  summary: Pick<ReferenceArtifact, "name"> | undefined
): CitedPost {
  const part = citedAskPart(route);
  const askPart = part === undefined ? undefined : askPartType(ask, part.id);
  const author = part !== undefined && askPart === undefined ? undefined : cited?.author;
  const documentName = summary?.name;
  return {
    ...(author === undefined ? {} : { author }),
    ...(askPart === undefined ? {} : { askPart }),
    ...(documentName === undefined ? {} : { documentName }),
  };
}

/**
 * The type of the part `part` (its block id) of the ask `ask` reads, by the ids the ask's read
 * names for its options and its current answer (`AskOption.id`, `AskAnswer.id`, which the server
 * reads from the ask's parts): the answer's id is its answer part, an option's its option part,
 * and any other its question part, whose id no read names. Undefined until the ask is read, when
 * the part reads as a question (`postCitation`).
 */
export function askPartType(ask: AskRead | undefined, part: string): AskPartType | undefined {
  if (ask === undefined) return undefined;
  if (ask.ask.answer?.id === part) return "answer";
  return (ask.ask.options ?? []).some((option) => option.id === part) ? "option" : "question";
}

/** What a link to a reference says in place of the words its author wrote, once the target is
 *  read (`useReferenceLabel`). */
export interface ReferenceLabel {
  /** The words, or undefined where the written words stand: while a target other than a post
   *  written as its address loads, for a target that never resolves or that Dispatch answered
   *  does not exist, and for a block of a deleted post that its author named in words of their
   *  own. An issue's text is its title alone, which each surface prefixes with the key in its own
   *  way. */
  readonly text: string | undefined;
  /** Whether `text` ends on the deleted line, which a link drawn as markup writes, its citation
   *  with it, in the deleted line's italic (`DeletedBody`). */
  readonly deleted: boolean;
}

/**
 * The one rule for a reference link's words, which every link to a `dispatch://` reference reads
 * its text through (`RefLink`, the document editor's titles, the Plan tab's pointers, a plain
 * line's own read), so a link names a post as a citation and prints a corrected post the way the
 * post's own page does. `address` says whether the text wrote the reference as an address of its
 * target - a `dispatch://` address, or a dashboard URL that is its own words - rather than
 * pointing at it by other words: a bare key, or a `#id`, which is a `#` and a question block's
 * id and names the ask settled for it. Only an address reads as a citation.
 *
 * - a post written as its address - a comment, an ask, a part of an ask, a message, or a block of
 *   a comment or a message - reads as its citation (`postCitation`): its issue's key, or its
 *   project document's name, its kind, and its author, named as `AgentName` names them on the
 *   surface (`AgentText.author`), never its own first characters, which its peek shows. While it
 *   loads, and where its read failed for any reason but that it does not exist, it reads as the
 *   key and the kind; a post Dispatch answered does not exist, or refused (an id no post can
 *   carry, a short id that names no one post, a post the reader may not see: `refused`), has no
 *   words, so the written words stand (R8). One its author deleted reads as its citation, then
 *   the deleted line's words (`deletedLineText`), never as the headline of its emptied body, and
 *   one its author edited as its citation then ` · edited`, as the post's byline writes it
 *   (`EditedMark`);
 * - a deleted document or a block of it reads as the deleted line's words (`deletedLineText`):
 *   no read answers its text while it is deleted;
 * - a block of a deleted post keeps the words its author wrote - a bare address its own address -
 *   and never reads as the deleted line, which is the post's own link's text: the block is gone
 *   with the post's text, and the hover card says the post is deleted;
 * - every other reference reads by its target's title: a comment or an issue message its author
 *   deleted as the deleted line's words; a comment, a message or a block of either that its
 *   author edited as its title then ` · edited`, the title cut first (`linkTitleMax`), then
 *   marked (`editedName`), so no cut takes the mark; and anything else as its title, where an
 *   empty title is no title: the written words stand, so a link never renders with no text. A
 *   `#id` reads so as the question of the ask it names.
 */
export function useReferenceLabel(
  route: DispatchReferenceRoute | undefined,
  target: Pick<ReferenceTarget, "cited" | "deleted" | "edited" | "missing" | "refused" | "title">,
  address: boolean
): ReferenceLabel {
  const cites = address && citesPost(route);
  // Read under the route with its short ids written whole, the read `useReferenceData` keys it
  // by, so no read is made, or cached, under a prefix, and the label adds no request. A
  // reference that reads no citation makes none of its reads.
  const cited = useCitedPost(
    useWholeRouteRead(cites ? route : undefined, REFERENCE_READ).route,
    target.cited
  );
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  const agentText = useAgentText(
    cited.author,
    target.deleted?.by,
    target.missing,
    target.refused,
    cites,
    kind
  );
  return referenceLabel(route, target, cited, agentText, address);
}

/** What a link to a reference to `route` says (`useReferenceLabel`), from its target, its
 *  citation (`citedPost`) and the words `text` names an actor by. */
export function referenceLabel(
  route: DispatchReferenceRoute | undefined,
  target: Pick<ReferenceTarget, "deleted" | "edited" | "missing" | "refused" | "title">,
  cited: CitedPost,
  text: Pick<AgentText, "author" | "label">,
  address: boolean
): ReferenceLabel {
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  if (route !== undefined && address && citesPost(route)) {
    if (target.missing || target.refused || (target.deleted !== null && kind === "block")) {
      return { deleted: false, text: undefined };
    }
    return {
      deleted: target.deleted !== null,
      text: citedPostName(route, cited, text, {
        deleted: target.deleted,
        edited: target.edited !== null,
      }),
    };
  }
  if (target.deleted !== null) {
    return kind === "comment" || kind === "message" || kind === "document" || isDocumentBlock(route)
      ? { deleted: true, text: deletedLineText(target.deleted, text) }
      : { deleted: false, text: undefined };
  }
  const title = target.title === "" ? undefined : target.title;
  return {
    deleted: false,
    text: title === undefined ? undefined : editedName(title, target.edited !== null),
  };
}

/** The bytes route of the picture `named` shows: the version it pins, else `artifact`'s latest.
 *  Undefined unless `artifact` (the document the reference names, once read) is an image with a
 *  version, since a document or another file is no picture the browser can draw. */
function picturePath(
  named: ReferencedArtifact,
  artifact: Pick<ReferenceArtifact, "kind" | "latest_version"> | undefined
): string | undefined {
  const version = named.version ?? artifact?.latest_version;
  return artifact?.kind !== "image" || !version
    ? undefined
    : artifactVersionPath(named.owner, named.slug, version);
}

/** Calls `onPicture` with the picture path a summary's data gives, now and whenever the summary
 *  query changes (an event refreshes it, a failed read recovers), until the returned function
 *  unsubscribes. Undefined while the summary is unread or unreadable. The picture is a drawn
 *  reference, so its read is observed as one (`REFERENCE_READ`). */
function observePicturePath<TData, TKey extends QueryKey>(
  queryClient: QueryClient,
  options: QueryObserverOptions<TData, Error, TData, TData, TKey>,
  artifactOf: (data: TData) => ReferenceArtifact | undefined,
  named: ReferencedArtifact,
  onPicture: (path: string | undefined) => void
): () => void {
  const observer = new QueryObserver(queryClient, { ...options, ...REFERENCE_READ });
  const report = (result: QueryObserverResult<TData, Error>) =>
    onPicture(result.data === undefined ? undefined : picturePath(named, artifactOf(result.data)));
  const unsubscribe = observer.subscribe(report);
  report(observer.getCurrentResult());
  return unsubscribe;
}

/** `useReferenceTarget`'s `picture`, for a caller outside React (the document editors' picture
 *  node view): it observes the same summary queries through `queryClient`, so every picture of
 *  one issue shares one summary read with the links and cards on the page, and follows the
 *  summary as an event refreshes it - a new version uploaded, a failed read recovered. Calls
 *  `onPicture` at once and on every change, with undefined for a reference to anything but an
 *  image artifact or while its summary is unread or unreadable; the returned function stops. */
export function watchPicturePath(
  queryClient: QueryClient,
  route: DispatchReferenceRoute,
  onPicture: (path: string | undefined) => void
): () => void {
  const named = referencedArtifact(route);
  if (named !== undefined && route.kind === "document") {
    return observePicturePath(
      queryClient,
      documentSummaryQuery(route.project, route.slug),
      (summary) => summary,
      named,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "agent-artifact") {
    return observePicturePath(
      queryClient,
      agentArtifactQuery(route.session, route.slug),
      agentReferenceArtifact,
      named,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "artifact") {
    return observePicturePath(
      queryClient,
      issueSummaryQuery(route.key),
      (summary) => artifactAtAddress(summary.documents, route.slug),
      named,
      onPicture
    );
  }
  onPicture(undefined);
  return () => {};
}

/** Whether a reference's path waits on its issue: a block of an issue's spec pinned to a version
 *  opens that version under the spec's own slug, which only the issue names. */
export function needsSpecSlug(
  route: DispatchReferenceRoute
): route is Extract<IssueRoute, { kind: "spec" }> & { block: { id: string; pin: string } } {
  return route.kind === "spec" && route.block?.pin !== undefined;
}

/** The `href` a reference opens inside this dashboard (`referenceHref`), or undefined for one
 *  that opens no page of it - a person, whom nothing shows (R5), and any path the gate refuses.
 *  A block of an issue's spec pinned to a version opens that version under the spec's own slug,
 *  so its path reads the issue's summary (the query an issue reference's title and the block's
 *  card already share), through the page's gathered reads where it has them; until it is read,
 *  and while a reference that holds its reads (`ReferenceReadsHeld`) finds no summary in the
 *  cache, it is the live spec at the block. No other reference's path reads anything. */
export function useReferenceHref(route: DispatchReferenceRoute | undefined): string | undefined {
  const specKey = route !== undefined && needsSpecSlug(route) ? route.key : undefined;
  const issue = useReferenceQuery(specKey === undefined ? undefined : issueSummaryQuery(specKey));
  return route === undefined ? undefined : referenceHref(route, summarySpec(issue?.data)?.slug);
}

/** `useReferenceHref`'s answer for a click outside a render: it waits for the issue summary a
 *  pinned block of a spec needs, and opens the live spec at the block when the summary cannot be
 *  read, as the hook's href does before it is. */
export async function fetchReferenceHref(
  queryClient: QueryClient,
  route: DispatchReferenceRoute
): Promise<string | undefined> {
  if (!needsSpecSlug(route)) {
    return referenceHref(route);
  }
  const issue = await queryClient.fetchQuery(issueSummaryQuery(route.key)).catch(() => undefined);
  return referenceHref(route, summarySpec(issue)?.slug);
}
