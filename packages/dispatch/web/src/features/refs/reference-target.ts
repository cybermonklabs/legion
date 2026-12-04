import {
  type QueryClient,
  type QueryKey,
  QueryObserver,
  type QueryObserverOptions,
  type QueryObserverResult,
  type QueryStatus,
  queryOptions,
  type UseQueryOptions,
  type UseQueryResult,
  useQueries,
  useQuery,
} from "@tanstack/react-query";
import { useContext, useRef } from "react";

import { ApiError, api, artifactVersionPath, isArtifactDeleted, isRefusal } from "../../api/client";
import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import {
  issueCollaboratorsQuery,
  issueQuery,
  type ReferenceTargetsAnswer,
  referenceTargetQuery,
  usersQuery,
} from "../../api/queries";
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
import { actorLabelText, useAgentText } from "./AgentName";
import {
  agentsQuery,
  EMPTY_AGENTS,
  registeredAgent,
  registeredTitle,
  useRegistryPolling,
} from "./agent-registry";
import { itemOfBlock } from "./block-reference";
import { knownSessionQuery } from "./known-sessions";
import { type ReferenceNaming, useMarkdownHeadline } from "./markdown-engine";
import type { IssueRoute } from "./page-routes";
import { type AskPartType, type CitedPost, citedPostName, citesPost } from "./post-citation";
import { deletedLineText, editedName, type PostDeletion, postDeletion } from "./post-marks";
import { linkTitleMax } from "./reference-names";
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
 * (`blockQuery`), which carries the block's text. A page can link a hundred of them, so a healthy
 * summary or block read is fetched again only by an event that can change it (`staleTime:
 * Infinity`); the event refresh rules name these keys. Only a read in error is fetched again on
 * window focus (`refetchFailedOnFocus`). An ask, comment or message reference reads its own
 * record alone.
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

/**
 * Whether a read a picture rests on holds back its bytes: it was stale when the picture began to
 * observe it (`staleAtMount`) and has not been fetched since. A summary or names read is never
 * stale by age (`EVENT_FRESH`), so only an event's refresh marks it (`refreshQueries`), an
 * `artifact.removed` among them; one that no reference observes stays marked until a reference
 * mounts it, and then hands that old answer to the reference's first renders while it reads it
 * again. A picture drawn from such an answer would set `src` to the bytes of a version deleted
 * since, which the browser kept (R5, D10), so it waits on that read until it answers
 * (`ReferenceData.pictureReadHeldStale`). A read an event marks stale after the mount holds
 * nothing back: the picture already drawn stays until the refetch lands, and an answer then that
 * the image is deleted takes it down, as any other event's does.
 */
function heldStale(
  staleAtMount: boolean,
  read: Pick<QueryObserverResult, "isFetchedAfterMount"> | undefined
): boolean {
  return staleAtMount && read !== undefined && !read.isFetchedAfterMount;
}

/**
 * Whether `read` was stale when this reference began to observe it under `key` (`heldStale`): its
 * `isStale` at the first render that observes it under that key, which a later key observes
 * afresh, as the read's own observer under it does (`useReferenceQuery`). False while there is no
 * read.
 */
function useStaleAtMount(
  read: Pick<QueryObserverResult, "isStale"> | undefined,
  key: string | undefined
): boolean {
  const observed = useRef<{ readonly key: string; readonly stale: boolean } | undefined>(undefined);
  if (read === undefined || key === undefined) {
    return false;
  }
  if (observed.current?.key !== key) {
    observed.current = { key, stale: read.isStale };
  }
  return observed.current.stale;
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
  /** The deletion of the comment or the issue message a reference names, or whose block it
   *  names, or the mark of the delete of the document, file or image it names, or of the one
   *  version of a file or image it pins (`artifactDeletion`), once read; null for every other
   *  target and for one nobody deleted. A deleted post's body is cleared, and no read answers a
   *  deleted document's text, so a card that drew `description` alone would say nothing at all. */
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
const TITLE_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

/** Whether a read stands on anything but Dispatch's answer that its target does not exist: what
 *  a mount asks again (`REFERENCE_READ`). */
function notAnsweredMissing(query: { readonly state: { readonly error: unknown } }): boolean {
  return !answeredNotFound(query.state.error);
}

/**
 * What every read a drawn reference observes is held to when its read failed, which is two
 * cases. A target Dispatch answered
 * does not exist (a 404) is an answer: the reference is drawn as the words its writer wrote by
 * design (R8), and the read is not asked again because another reference to the same target
 * mounts, or the same one mounts again. TanStack's default asks such a read again on every
 * mount, each time with the tries `queryRetry` allows - by `retryOnMount` where the read holds
 * no data, and by `refetchOnMount` where it does, since a failed fetch marks the data it keeps
 * stale - so a page naming one missing target in several places asked for it over and over.
 * A failure that can pass - a 5xx, a dropped connection - is asked again when a reference to
 * that target next mounts, within the retry rule, so a target the page could not read a moment
 * ago comes to be named. A read that stands answered is held as it is: it is never stale by age
 * (`staleTime`), and only an event's invalidation makes it so. An invalidation still asks
 * either again, and so does a focus where the read asks for that (`refetchFailedOnFocus`, and
 * TanStack's default for every other read). It is an observer's option, never a query's: a page
 * of its own that observes the same key - an ask's, a document's - keeps TanStack's default.
 */
export const REFERENCE_READ = {
  refetchOnMount: notAnsweredMissing,
  retryOnMount: notAnsweredMissing,
} as const;

/**
 * One read a drawn reference makes, or none: `options` while the reference has what the read
 * needs, undefined until then. TanStack reads `retryOnMount` only where an observer subscribes
 * with its read enabled; an observer whose read is enabled later, or whose key changes - a
 * reference whose short id resolves after it mounts, a document whose id arrives with its
 * issue, a question map once a `#id` is typed - asks a failed read again whatever
 * `REFERENCE_READ` says (`shouldFetchOptionally`). So the read is a list of zero or one read
 * (`useQueries`): a read that arrives later is a new observer, which subscribes enabled and
 * holds to `REFERENCE_READ` as a read made at mount does. A read that says otherwise for itself
 * keeps what it says - the registry, which the shell's poller refreshes, is never read again on
 * mount. Undefined while there is no read.
 */
export function useReferenceQuery<
  TQueryFnData,
  TData = TQueryFnData,
  TQueryKey extends QueryKey = QueryKey,
>(
  options: UseQueryOptions<TQueryFnData, Error, TData, TQueryKey> | undefined
): UseQueryResult<TData, Error> | undefined {
  const queries: UseQueryOptions<TQueryFnData, Error, TData, TQueryKey>[] =
    options === undefined ? [] : [{ ...REFERENCE_READ, ...options }];
  const [result] = useQueries({ queries });
  return result as UseQueryResult<TData, Error> | undefined;
}

/** What a reference to an issue, or to one of its documents, shows: the issue's title and status
 *  and each document's name, kind, latest version and whether it is the spec
 *  (`GET /issues/{key}/summary`). Fetched again only by an event that can change it, or on focus
 *  after it failed. */
export const issueSummaryQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["issue-summary", key],
    queryFn: () => api.getIssueSummary(key ?? ""),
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
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

/** One issue message and its replies, as the Conversation's landing, a reference and the hover
 *  card read it. Outside the `["issue"]` prefix, so a refresh of issue details leaves it alone. */
export const messageQuery = (key: string | undefined, id: string | undefined) =>
  queryOptions({
    queryKey: ["issue-message", key, id],
    queryFn: () => api.getMessage(key ?? "", id ?? ""),
  });

/** An artifact of an agent's conversation, by its session and slug. */
export const agentArtifactQuery = (session: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["agent-artifacts", session, slug],
    queryFn: () => api.getAgentArtifact(session ?? "", slug ?? ""),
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
  });

/** One comment with its replies. */
export const commentQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: ["comment", id],
    queryFn: () => api.getComment(id ?? ""),
  });

/** A project's architecture, which is where a component's own title is: the one read behind a
 *  component reference, keyed as the picker's own read of the same tree is
 *  (`features/refs/useRefPicker.ts`), so a box that has listed a project's components and a
 *  body that names one of them share the answer. */
export const architectureQuery = (project: string | undefined) =>
  queryOptions({
    queryKey: ["architecture", project],
    queryFn: () => api.getArchitecture(project ?? ""),
  });

/** `GET /api/v1/references?to=<reference>`: the node a reference names and the edges pointing at
 *  it, read by the Referenced by panel and, for a block, by the reference's title and card. */
export const referencesQuery = (reference: string | undefined) =>
  queryOptions({
    queryKey: ["references", "to", reference] as const,
    queryFn: () => api.getReferences(reference ?? ""),
  });

/** A block reference's graph read, under the Referenced by panel's key: its node carries the
 *  block's whole text and, for a pinned reference, its pin. A link to a block reads it as a link
 *  to an issue reads its summary, fetched again only by an event that can change it (a version of
 *  the block's document, a citation of the block added or removed, an edit of the comment whose
 *  block it is, or a reply that names the block), or on focus after it failed. A read that answers
 *  that the block is gone shows none of the text it held before (`useReferenceData`). */
export const blockQuery = (reference: string | undefined) =>
  queryOptions({
    ...referencesQuery(reference),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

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
    retry: false,
    ...EVENT_FRESH,
  });

/**
 * The question map a `#id` in `source`'s text resolves against, read while `enabled` (the text
 * writes a `#id`); undefined until it answers, and for a text that names no source or belongs to
 * no document. The read of the source (`questionsQuery`) names the document its text belongs to.
 * A text of a document is that document's read itself; any other text then reads the document
 * named as a source of its own, under the key a text of the document reads it by, so every text
 * bound to the document shares that one read, and an event that changes the map costs one read
 * for the document rather than one for each source (`questionMapTargets` in
 * `api/event-refresh.ts`). It answers the document's map once that read has answered, and the
 * source's until then. Both are reads a drawn reference makes (`useReferenceQuery`).
 */
export function useQuestionMap(
  source: TextSource | undefined,
  enabled: boolean
): ReferenceQuestions | undefined {
  const sourceRead = useReferenceQuery(
    enabled && source !== undefined ? questionsQuery(source) : undefined
  );
  const document = source?.kind === "artifact" ? undefined : sourceRead?.data?.document;
  const documentRead = useReferenceQuery(
    document === undefined
      ? undefined
      : questionsQuery({ id: document, issue: undefined, kind: "artifact" })
  );
  return documentRead?.data ?? sourceRead?.data;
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
   *  reference answered 404 (a project with no architecture among them), a block's read answered
   *  410 because a delete marked its document, or the read that lists it came back without it -
   *  an issue's artifacts with neither the slug nor, for a document, the name an artifact
   *  reference writes (`artifactAtAddress`), missing while the names read is out,
   *  after it fails and when it answers the address gone, and not missing only once it answers the
   *  document, file or image with the mark of a delete (`artifactDeletion`), a project's
   *  architecture without the component, Dispatch's record of sessions without the session (one
   *  the registry lists, and one that ended, are both known), the registry without a session that
   *  holds the role and the record's issue's collaborators without it. False while loading and for
   *  any other failure, so a reference that names a real target never loses its link to a slow or
   *  dropped read. The document editor reads the same answer (`document-references.tsx`, through
   *  `useReferenceTarget`), so a comment and the editor cannot disagree. */
  readonly missing: boolean;
  /** The deletion of the comment or message a block reference's block belongs to: its graph
   *  node's mark, or - where the read answers that the block is gone, which leaves no node -
   *  the post's own read's, once read. Null for a block of a post that stands, of an ask or of a
   *  document, and for every other target. */
  readonly blockDeletion: PostDeletion | null;
  /** The mark of the delete the names read answers for the artifact a document, file or image
   *  reference names (`ReferenceTarget.deleted_at`, `deleted_by`): the delete of the whole
   *  document, file or image, read where the summary that lists it leaves it out (an issue's) or
   *  answers `410 ARTIFACT_DELETED` (a project's), since neither carries a deleted artifact; or the
   *  delete of the one version of a live file or image a reference pins (`@vN`), which no summary
   *  marks. Null for an artifact and a version that stand, while that read loads, and for every
   *  other target. */
  readonly artifactDeletion: PostDeletion | null;
  /** Whether a pinned file or image reference has had its version checked through
   *  `reference-targets` and confirmed live (not deleted, not gone). True for every unpinned
   *  reference, every document reference, and every conversation artifact. */
  readonly pinnedVersionChecked: boolean;
  /** Whether a read a picture of the reference rests on was stale when this reference began to
   *  observe it and has not been fetched since (`heldStale`): the summary that names the file or
   *  image (the issue's, or the project document's) or the names read of its address. Until that
   *  read answers again no picture is offered (`ReferenceTarget.picture`). A read an event marks
   *  stale after the mount holds nothing back. False where neither read was stale at the mount,
   *  and for a conversation's artifact, whose read no delete marks. */
  readonly pictureReadHeldStale: boolean;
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
 * the query builders above. */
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
      void queryClient.prefetchQuery(messageQuery(route.key, route.id));
      return;
    case "ask":
      void queryClient.prefetchQuery(askQuery(route.id));
      return;
    case "comment":
      void queryClient.prefetchQuery(commentQuery(route.id));
      return;
    case "document": {
      if (route.item?.kind === "ask") {
        void queryClient.prefetchQuery(askQuery(route.item.id));
        return;
      }
      if (route.item?.kind === "comment") {
        void queryClient.prefetchQuery(commentQuery(route.item.id));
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
 * `REFERENCE_READ`, and a page of its own leaves TanStack's defaults.
 */
export function useWholeRouteRead(
  route: DispatchReferenceRoute | undefined,
  observer: Partial<typeof REFERENCE_READ> = {}
): WholeRouteRead {
  const prefix = route === undefined ? undefined : prefixReference(route);
  const resolution = useQuery({
    ...referencesQuery(prefix),
    ...observer,
    enabled: prefix !== undefined,
  });
  return {
    prefix,
    resolution,
    route:
      route === undefined || prefix === undefined
        ? route
        : routeWithWholeIds(route, resolvedPrefixItems(resolution.data)),
  };
}

/** Whether a read failed because Dispatch answered that its record does not exist. */
function answeredNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

/** Every read behind one drawn reference, each made through `useReferenceQuery`, since each
 *  waits on something the reference may not have at mount: a short id's whole id, a document's
 *  id, the registry's answer. */
export function useReferenceData(
  given: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceData {
  const whole = useWholeRouteRead(given, REFERENCE_READ);
  const route = whole.route;
  const blockReference = blockReferenceOf(route);
  const blockItem = route === undefined ? undefined : itemOfBlock(route);
  // A block of a comment or message is read from its graph node alone, which carries its text:
  // no issue, document, ask, comment or message read behind it, save the post's own read where
  // the block read answers that the block is gone (below).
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
  const agentArtifact = route?.kind === "agent-artifact" ? route : undefined;
  const block = useReferenceQuery(
    blockReference === undefined ? undefined : blockQuery(blockReference)
  );
  // The answers that the block is gone: 404 `NOT_FOUND`, the code of every missing block, whatever
  // took it, and 410 `ARTIFACT_DELETED`, the answer for every block of a document a delete
  // marked, pinned or not.
  const blockNotFound =
    block?.error instanceof ApiError &&
    block.error.status === 404 &&
    block.error.code === "NOT_FOUND";
  const blockOfDeletedDocument = isArtifactDeleted(block?.error);
  const blockGone = blockNotFound || blockOfDeletedDocument;
  // A delete clears every block its post held, so a block of a deleted comment or message is gone
  // and its read carries no mark. The post's own read carries it (`deleted_at`, `deleted_by`), and
  // that mark, not the refusal, says whether the post is deleted: a post that stands, or one that
  // cannot be read, leaves the block merely gone. The post is read only on that 404, so a block
  // whose read answers still reads its node alone, and never for a part of an ask, which no
  // delete marks, nor for a block of a deleted document, whose 410 no post's mark decides.
  const goneBlockPost =
    blockNotFound && blockItem !== undefined && blockItem.kind !== "ask" ? blockItem : undefined;
  const message =
    record?.kind === "message"
      ? record
      : goneBlockPost?.kind === "message" && route?.kind === "message"
        ? route
        : undefined;
  const version =
    route?.kind === "artifact" || route?.kind === "document" || route?.kind === "agent-artifact"
      ? route.version
      : undefined;
  const askId =
    record?.kind === "ask"
      ? record.id
      : record?.kind === "document" && record.item?.kind === "ask"
        ? record.item.id
        : undefined;
  const commentId =
    record?.kind === "comment"
      ? record.id
      : record?.kind === "document" && record.item?.kind === "comment"
        ? record.item.id
        : goneBlockPost?.kind === "comment"
          ? goneBlockPost.id
          : undefined;
  const issue = useReferenceQuery(
    summaryKey === undefined ? undefined : issueSummaryQuery(summaryKey)
  );
  const messageQueryResult = useReferenceQuery(
    message === undefined ? undefined : messageQuery(message.key, message.id)
  );
  const projectDocument = useReferenceQuery(
    document === undefined ? undefined : documentSummaryQuery(document.project, document.slug)
  );
  const sessionArtifact = useReferenceQuery(
    agentArtifact === undefined
      ? undefined
      : {
          ...agentArtifactQuery(agentArtifact.session, agentArtifact.slug),
          select: agentReferenceArtifact,
        }
  );
  const artifact: ReferenceArtifact | undefined =
    document !== undefined
      ? projectDocument?.data
      : agentArtifact !== undefined
        ? sessionArtifact?.data
        : route?.kind === "artifact"
          ? artifactAtAddress(issue?.data?.documents, route.slug)
          : undefined;
  // A whole document or file its issue's summary leaves out, or whose project summary answers
  // `410 ARTIFACT_DELETED`, may be one a delete marked, which keeps its address and every link to
  // it: neither summary carries a deleted artifact, and the names read answers its mark
  // (`ReferenceTarget.deleted_at`, `deleted_by`). That read is of the address unpinned, since the
  // mark is the artifact's whatever version a link pins. A reference pinned to a version of a live
  // file or image (`@vN`) may also name a deleted version while the file itself is live; the names
  // read answers that version's mark (`gone: true` with `deleted_at` and `deleted_by`) when asked
  // with the version kept. It is read once the summary names a live file or image: an artifact the
  // summary leaves out is read unpinned as above. A picture pinned to a version reads that
  // version's names read alone, before any summary (`usePinnedPicture`).
  // Kept fresh by events as the summaries are (`EVENT_FRESH`): `artifact.removed` and
  // `artifact.restored` refresh it.
  const absentArtifact =
    route?.kind === "artifact" && issue?.data !== undefined && artifact === undefined
      ? route
      : document !== undefined && isArtifactDeleted(projectDocument?.error)
        ? document
        : undefined;
  const pinnedRoute =
    version !== undefined && (route?.kind === "artifact" || document !== undefined)
      ? (document ?? route)
      : undefined;
  const pinnedLiveFile =
    artifact === undefined || artifact.kind === "doc" ? undefined : pinnedRoute;
  const markReference =
    absentArtifact !== undefined
      ? buildDispatchReference({ ...absentArtifact, version: undefined })
      : pinnedLiveFile === undefined
        ? undefined
        : buildDispatchReference(pinnedLiveFile);
  const names = useReferenceQuery(
    markReference === undefined
      ? undefined
      : { ...referenceTargetQuery(markReference), ...EVENT_FRESH }
  );
  // Whether the summary that names the file or image, and its names read, were stale when this
  // reference began to observe them, which holds back a picture's bytes (`pictureReadHeldStale`).
  const pictureSummary = route?.kind === "artifact" ? issue : projectDocument;
  const summaryStaleAtMount = useStaleAtMount(
    pictureSummary,
    route?.kind === "artifact"
      ? summaryKey
      : document === undefined
        ? undefined
        : `${document.project}/${document.slug}`
  );
  const namesStaleAtMount = useStaleAtMount(names, markReference);
  const namedArtifact = names?.data?.targets[0];
  // A deleted document is not gone (`!namedArtifact.gone`) and carries `deleted_at`; a deleted
  // file or a pinned deleted version of a live file is `gone: true` and carries `deleted_at` and
  // `deleted_by` (D10). Both read their mark through `postDeletion`.
  const artifactDeletion = namedArtifact?.kind === "artifact" ? postDeletion(namedArtifact) : null;
  const text = useReferenceQuery(
    options.text && artifact?.kind === "doc" ? artifactTextQuery(artifact.id, version) : undefined
  );
  const ask = useReferenceQuery(askId === undefined ? undefined : askQuery(askId));
  const comment = useReferenceQuery(commentId === undefined ? undefined : commentQuery(commentId));
  // TanStack keeps a query's last data through a failed refetch, so a link or card open when an
  // edit deletes its block, or a delete marks its document, would go on showing text its document
  // or item no longer holds. The read answers 404 `NOT_FOUND` for the one block and 410
  // `ARTIFACT_DELETED` for every block of the deleted document (`blockGone`), and the link and card
  // then read as a freshly loaded page reads the same link. A pinned reference to a removed block
  // answers 200 with the pin's `removed` state and keeps its pinned text; any other failure (a
  // dropped connection, a 5xx) leaves the last data shown.
  const blockData = blockGone ? undefined : block?.data;
  const componentRoute = route?.kind === "component" ? route : undefined;
  const architecture = useReferenceQuery(
    componentRoute === undefined ? undefined : architectureQuery(componentRoute.project)
  );
  const component = (architecture?.data?.components ?? []).find(
    (candidate) => candidate.id === componentRoute?.id
  );
  // A session is a target while Dispatch holds any record of it: listed in the registry, which
  // the page already reads, or, for one the registry does not list, answered by the one batched
  // read of the page's unlisted sessions. An ended session keeps its conversation, so it stays a
  // link; an id no agent ever held does not (R8). While a session reference is drawn it keeps the
  // shell's one registry poll running, so a session renamed since the page loaded reads as it is
  // called now (R4) - in a draft's pill as in the record. A role reference reads the same
  // registry, by the one rule of what a known role is (`role-holders.ts`), which the picker's
  // role rows follow too, and keeps the same poll running, so a role a session takes up while
  // the page is open comes to be named.
  const sessionRoute = route?.kind === "agent-session" ? route : undefined;
  const roleRoute = route?.kind === "role" ? route : undefined;
  const readsRegistry = sessionRoute !== undefined || roleRoute !== undefined;
  useRegistryPolling(readsRegistry);
  const registry = useReferenceQuery(
    readsRegistry ? { ...agentsQuery(), refetchOnMount: false } : undefined
  );
  const listed =
    sessionRoute === undefined ? undefined : registeredAgent(registry?.data, sessionRoute.session);
  // The registry answered and does not list the session: only then is Dispatch's record of it
  // read, and only then can that record's answer make the reference missing.
  const unlisted =
    sessionRoute !== undefined && registry?.data !== undefined && listed === undefined;
  const recorded = useReferenceQuery(
    unlisted ? knownSessionQuery(sessionRoute.session) : undefined
  );
  const listedTitle =
    sessionRoute === undefined ? undefined : registeredTitle(registry?.data, sessionRoute.session);
  // A role is known while a session the registry lists holds it, or while the collaborators of
  // the issue the record is on record it: the issue's stopped roles, which the picker offers
  // under "Not running". Those collaborators are read only for a role the registry answered no
  // holder for, on a record of an issue, from the one entry the picker and the Collaborators tab
  // read. A role neither answer knows is no target: it reads as the words its writer wrote,
  // with no link. A collaborators answer made while the Legion registry did not answer holds no
  // role of anyone, so it is no answer about this one.
  const recordIssue = useContext(RecordIssue);
  const roleHeld =
    roleRoute !== undefined && roleHolders(registry?.data ?? EMPTY_AGENTS).has(roleRoute.role);
  const roleUnheld = roleRoute !== undefined && registry?.isSuccess === true && !roleHeld;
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
  // A person is named by their login, which their address holds, once Dispatch knows the login:
  // the one read of everyone who has signed in, shared with every other person reference and
  // with the pickers that list them, and made only for a person reference.
  const personRoute = route?.kind === "person" ? route : undefined;
  const people = useReferenceQuery(personRoute === undefined ? undefined : usersQuery());
  const personKnown =
    personRoute !== undefined &&
    (people?.data ?? []).some((person) => person.login === personRoute.login);
  const textRead = text?.data;
  const post =
    goneBlockPost === undefined
      ? undefined
      : goneBlockPost.kind === "comment"
        ? comment?.data?.comment
        : messageQueryResult?.data?.message;
  const blockDeletion =
    goneBlockPost === undefined ? postDeletion(blockData?.node) : postDeletion(post);
  // A block a delete took with its comment or message is no missing target: the post stands,
  // marked deleted, so the link stays and its card says the post was deleted (deleted-post R3).
  // A gone block of a post is missing only once the post's own read has answered with no delete
  // - until then it is not yet known missing - and any other gone block, a block of a deleted
  // document among them, is missing at once.
  const blockMissing =
    blockOfDeletedDocument ||
    (answeredNotFound(block?.error) &&
      (goneBlockPost === undefined || (post !== undefined && blockDeletion === null)));
  return {
    issue: issue?.data,
    artifact,
    markdown: textRead !== undefined && "markdown" in textRead ? textRead.markdown : undefined,
    markdownTree:
      textRead !== undefined && "markdown_tree" in textRead ? textRead.markdown_tree : undefined,
    ask: ask?.data,
    comment: comment?.data,
    message: messageQueryResult?.data,
    component,
    sessionTitle: listedTitle ?? recorded?.data?.title,
    sessionKnown: listed !== undefined || recorded?.data?.known === true,
    personKnown,
    roleKnown,
    missing:
      (unlisted && recorded?.data?.known === false) ||
      roleUnknown ||
      blockMissing ||
      [
        issue,
        messageQueryResult,
        projectDocument,
        sessionArtifact,
        ask,
        comment,
        architecture,
      ].some((read) => answeredNotFound(read?.error)) ||
      (componentRoute !== undefined &&
        architecture?.data !== undefined &&
        component === undefined) ||
      (route?.kind === "artifact" &&
        issue?.data !== undefined &&
        artifact === undefined &&
        artifactDeletion === null),
    block: blockData,
    blockDeletion,
    artifactDeletion,
    pinnedVersionChecked:
      pinnedLiveFile === undefined ||
      (names?.data !== undefined && artifactDeletion === null && namedArtifact?.gone !== true),
    pictureReadHeldStale:
      heldStale(summaryStaleAtMount, pictureSummary) || heldStale(namesStaleAtMount, names),
    refused:
      (whole.prefix !== undefined && isRefusal(whole.resolution.error)) ||
      [block, ask, comment, messageQueryResult].some((read) => isRefusal(read?.error)),
  };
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
  const {
    artifact,
    ask,
    block,
    blockDeletion,
    comment,
    artifactDeletion,
    component,
    issue,
    markdown,
    markdownTree,
    message,
    missing,
    personKnown,
    pictureReadHeldStale,
    pinnedVersionChecked,
    refused,
    roleKnown,
    sessionKnown,
    sessionTitle,
  } = useReferenceData(route, options);
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  let authored: string | undefined;
  let authoredTree: DisplayTree | undefined;
  switch (kind) {
    case "ask":
      authored = ask?.ask.question;
      authoredTree = ask?.ask.question_tree;
      break;
    case "comment":
      authored = comment?.comment.body;
      authoredTree = comment?.comment.body_tree;
      break;
    case "block":
      authored = block === undefined ? undefined : blockText(block.node);
      authoredTree = block === undefined ? undefined : blockTextTree(block.node);
      break;
    case "message":
      authored = message?.message.body;
      authoredTree = message?.message.body_tree;
      break;
  }
  // The tree is the reading Go made of this text, and where there is one nothing here parses
  // markdown. An answer that carries none still has a title: a server that has not rolled yet,
  // or any caller that did not ask for trees, answers the markdown alone, and a deploy serving
  // two builds has a dashboard reading both at once. `useMarkdownHeadline` reads the fallback
  // only where `tree` is undefined, so a stored text that came with its tree is still parsed
  // nowhere (`e2e/parse-count.e2e.ts`). The title reads none of the references in it, so each
  // `dispatch://` one reads as its short form with either reading (`TITLE_NAMING`).
  const headline = useMarkdownHeadline(authoredTree, linkTitleMax(route), authored, TITLE_NAMING);
  const post =
    kind === "comment" ? comment?.comment : kind === "message" ? message?.message : undefined;
  const deleted =
    kind === "block" ? blockDeletion : kind === "document" ? artifactDeletion : postDeletion(post);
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
    // own page draws it (`ComponentDetails`).
    shown = {
      title: component?.title,
      description: component?.prose,
      descriptionTree: component?.prose_tree,
      picture: undefined,
    };
  } else if (kind === "ask" || kind === "comment" || kind === "block") {
    shown = {
      title: headline?.text,
      description: headline?.cut === true ? authored : undefined,
      descriptionTree: headline?.cut === true ? authoredTree : undefined,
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
    // For a pinned file/image reference, wait until the names read has answered live (no deletion)
    // before offering its bytes path, so a browser never serves a cached deleted version before
    // learning that the version was deleted (D10); and for any, wait while a read it rests on
    // holds an answer an event marked stale, which may be from before a delete
    // (`pictureReadHeldStale`).
    shown = {
      title: issueOrDocumentTitle(route, issue, artifact),
      description: text ?? (artifact === undefined ? issue?.status : undefined),
      descriptionTree: text === undefined ? undefined : markdownTree,
      picture:
        named === undefined ||
        artifactDeletion !== null ||
        !pinnedVersionChecked ||
        pictureReadHeldStale
          ? undefined
          : picturePath(named, artifact),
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
 * (`askQuery`, `askPartType`); for an item of a project document, a part or a block of one
 * included, the document's name, from its summary (`documentSummaryQuery`). Neither read is made
 * for any other route. A part of an ask names no maker while its type is unread, where it reads
 * as a question: the maker of an answer part is the person who answered, who asked nothing.
 */
function useCitedPost(
  route: DispatchReferenceRoute | undefined,
  cited: Pick<CitedPost, "author"> | undefined
): CitedPost {
  const item = route === undefined ? undefined : itemOfBlock(route);
  const part =
    route !== undefined && "block" in route && route.block !== undefined && item?.kind === "ask"
      ? { ask: item.id, id: route.block.id }
      : undefined;
  const owner = route?.kind === "document" && route.item !== undefined ? route : undefined;
  const ask = useReferenceQuery(part === undefined ? undefined : askQuery(part.ask));
  const summary = useReferenceQuery(
    owner === undefined ? undefined : documentSummaryQuery(owner.project, owner.slug)
  );
  const askPart = part === undefined ? undefined : askPartType(ask?.data, part.id);
  const author = part !== undefined && askPart === undefined ? undefined : cited?.author;
  const documentName = summary?.data?.name;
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
function askPartType(ask: AskRead | undefined, part: string): AskPartType | undefined {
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
 * - a whole document a delete marked reads as the deleted line's words (`deletedLineText`), as a
 *   deleted post does, since no read answers its text while it is deleted;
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
  const agentText = useAgentText();
  const cites = address && citesPost(route);
  // Read under the route with its short ids written whole, the read `useReferenceData` keys it
  // by, so no read is made, or cached, under a prefix, and the label adds no request. A
  // reference that reads no citation makes none of its reads.
  const cited = useCitedPost(
    useWholeRouteRead(cites ? route : undefined, REFERENCE_READ).route,
    target.cited
  );
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  if (route !== undefined && cites) {
    if (target.missing || target.refused || (target.deleted !== null && kind === "block")) {
      return { deleted: false, text: undefined };
    }
    return {
      deleted: target.deleted !== null,
      text: citedPostName(route, cited, agentText, {
        deleted: target.deleted,
        edited: target.edited !== null,
      }),
    };
  }
  if (target.deleted !== null) {
    return kind === "comment" || kind === "message" || kind === "document"
      ? { deleted: true, text: deletedLineText(target.deleted, agentText) }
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

/**
 * The bytes route a picture pinned to a version (`@vN`) draws (`DispatchPicture`): that
 * version's, once the names read of its address with the version kept (`referenceTargetQuery`,
 * the read a link to it shares) answers it standing. The browser keeps a version's bytes for a
 * year (the server's `versionCacheControl`), so this read is what keeps a deleted version's cached
 * bytes off the page (D10): undefined while it is unread or failed, where it answers the version
 * gone or carrying a delete's mark, and while it holds an answer that was stale when the picture
 * began to observe it and has not been fetched since (`heldStale`), which may be from before a
 * delete. It reads no summary: the version's bytes are drawn whatever the artifact's kind, and
 * bytes the browser cannot draw fail to load, which the picture reads as its reference. A version
 * of a conversation's artifact, which no delete marks, is drawn at once with no read. Undefined
 * for a route that pins no version of an artifact.
 */
export function usePinnedPicture(route: DispatchReferenceRoute | undefined): string | undefined {
  const named = route === undefined ? undefined : referencedArtifact(route);
  const checked =
    route !== undefined && named?.version !== undefined && route.kind !== "agent-artifact"
      ? buildDispatchReference(route)
      : undefined;
  const names = useReferenceQuery(
    checked === undefined ? undefined : { ...referenceTargetQuery(checked), ...EVENT_FRESH }
  );
  const staleAtMount = useStaleAtMount(names, checked);
  if (named?.version === undefined) {
    return undefined;
  }
  if (checked !== undefined) {
    const target = names?.data?.targets[0];
    if (
      names?.data === undefined ||
      target?.gone === true ||
      (target?.kind === "artifact" && postDeletion(target) !== null) ||
      heldStale(staleAtMount, names)
    ) {
      return undefined;
    }
  }
  return artifactVersionPath(named.owner, named.slug, named.version);
}

/** What `watchPicturePath` reports to an editor's picture node view (`doc/picture-view.ts`):
 *  the bytes route to draw (`src`, undefined while unread, unreadable or deleted) and, when the
 *  target artifact or pinned version was deleted, its deletion mark (`deleted`) so the fallback
 *  link shows `Deleted by <actor>` as `RefLink` does. */
export interface WatchedPicture {
  readonly src: string | undefined;
  readonly deleted: PostDeletion | null;
  readonly label?: string;
}

/** Calls `onPicture` with the picture state a summary and (when needed) a reference-targets check
 *  give, now and whenever either query changes (an event refreshes it, a failed read recovers),
 *  until the returned function unsubscribes. For a pinned picture (`@vN`), waits for the
 *  reference-targets read before reporting `src`, so a browser cache cannot draw a deleted version
 *  (D10). For a deleted image or deleted pinned version, reports `src: undefined` and `deleted`. */
function observePictureState<TData, TKey extends QueryKey>(
  queryClient: QueryClient,
  options: QueryObserverOptions<TData, Error, TData, TData, TKey>,
  artifactOf: (data: TData) => ReferenceArtifact | undefined,
  named: ReferencedArtifact,
  route: DispatchReferenceRoute,
  onPicture: (state: WatchedPicture) => void
): () => void {
  const summaryObserver = new QueryObserver(queryClient, { ...options, ...REFERENCE_READ });
  // Whether each read was stale when this watch began to observe it (`heldStale`).
  const summaryStaleAtStart = summaryObserver.getCurrentResult().isStale;
  let targetStaleAtStart = false;
  const reference = buildDispatchReference(route);
  let targetObserver: QueryObserver<
    ReferenceTargetsAnswer,
    Error,
    ReferenceTargetsAnswer,
    ReferenceTargetsAnswer,
    (string | string[])[]
  > | null = null;
  let unsubscribeTarget = () => {};
  let lastState: WatchedPicture | undefined;

  const emit = (state: WatchedPicture) => {
    if (
      lastState !== undefined &&
      lastState.src === state.src &&
      lastState.deleted?.at === state.deleted?.at &&
      lastState.deleted?.by?.id === state.deleted?.by?.id &&
      lastState.label === state.label
    ) {
      return;
    }
    lastState = state;
    onPicture(state);
  };

  const ensureTargetObserver = () => {
    if (targetObserver !== null) return targetObserver;
    const observer = new QueryObserver(queryClient, {
      ...referenceTargetQuery(reference),
      ...EVENT_FRESH,
      ...REFERENCE_READ,
    });
    targetObserver = observer;
    targetStaleAtStart = observer.getCurrentResult().isStale;
    unsubscribeTarget = observer.subscribe(() => evaluate());
    return observer;
  };

  const evaluate = () => {
    const summaryResult = summaryObserver.getCurrentResult();
    const artifact = summaryResult.data === undefined ? undefined : artifactOf(summaryResult.data);
    const summaryDeleted =
      isArtifactDeleted(summaryResult.error) ||
      (route.kind === "artifact" && summaryResult.data !== undefined && artifact === undefined);
    const needsTargetCheck =
      route.kind !== "agent-artifact" && (named.version !== undefined || summaryDeleted);
    const targetResult = needsTargetCheck ? ensureTargetObserver().getCurrentResult() : undefined;
    const target = targetResult?.data?.targets[0];
    const deleted = target?.kind === "artifact" ? postDeletion(target) : null;
    if (deleted !== null) {
      const label = deletedLineText(deleted, { label: actorLabelText });
      emit({ deleted, label, src: undefined });
      return;
    }
    // A read that was stale when this watch began to observe it, whose answer may be from before
    // a delete, sets no `src` until it answers again (`heldStale`); a conversation's artifact no
    // delete marks.
    const readHeldStale =
      route.kind !== "agent-artifact" &&
      (heldStale(summaryStaleAtStart, summaryResult) ||
        heldStale(targetStaleAtStart, targetResult));
    if (named.version !== undefined && route.kind !== "agent-artifact") {
      // Wait for reference-targets to answer live before setting `src` on a pinned version.
      if (targetResult?.data === undefined || target?.gone || readHeldStale) {
        emit({ deleted: null, src: undefined });
        return;
      }
      // Reference-targets confirmed the pinned version is live; draw from its bytes route.
      if (artifact === undefined) {
        emit({
          deleted: null,
          src: artifactVersionPath(named.owner, named.slug, named.version),
        });
        return;
      }
    }
    const src = artifact === undefined || readHeldStale ? undefined : picturePath(named, artifact);
    const label = artifact?.name;
    emit({ deleted: null, label, src });
  };

  const unsubscribeSummary = summaryObserver.subscribe(() => evaluate());
  evaluate();
  return () => {
    unsubscribeSummary();
    unsubscribeTarget();
  };
}

/** `useReferenceTarget`'s `picture`, for a caller outside React (the document editors' picture
 *  node view): it observes the same summary and reference-targets queries through `queryClient`,
 *  so every picture of one issue shares one summary read with the links and cards on the page,
 *  checks pinned versions against reference-targets before drawing (D10), and follows events as
 *  they arrive - a new version uploaded, a delete, a failed read recovered. Calls `onPicture` at
 *  once and on every change; the returned function stops. */
export function watchPicturePath(
  queryClient: QueryClient,
  route: DispatchReferenceRoute,
  onPicture: (state: WatchedPicture) => void
): () => void {
  const named = referencedArtifact(route);
  if (named !== undefined && route.kind === "document") {
    return observePictureState(
      queryClient,
      documentSummaryQuery(route.project, route.slug),
      (summary) => summary,
      named,
      route,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "agent-artifact") {
    return observePictureState(
      queryClient,
      agentArtifactQuery(route.session, route.slug),
      agentReferenceArtifact,
      named,
      route,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "artifact") {
    return observePictureState(
      queryClient,
      issueSummaryQuery(route.key),
      (summary) => artifactAtAddress(summary.documents, route.slug),
      named,
      route,
      onPicture
    );
  }
  onPicture({ deleted: null, src: undefined });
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
 *  card already share); until it is read it is the live spec at the block. No other reference's
 *  path reads anything. */
export function useReferenceHref(route: DispatchReferenceRoute | undefined): string | undefined {
  const specKey = route !== undefined && needsSpecSlug(route) ? route.key : undefined;
  const issue = useQuery({
    ...issueSummaryQuery(specKey),
    ...REFERENCE_READ,
    enabled: specKey !== undefined,
  });
  return route === undefined ? undefined : referenceHref(route, summarySpec(issue.data)?.slug);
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
