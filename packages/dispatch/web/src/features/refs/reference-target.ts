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
  isReadRefusal,
} from "../../api/client";
import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { knownReadRefusal, useReadState, useRefusedReads } from "../../api/page-error";
import { routeUrl } from "../../api/paths";
import {
  issueCollaboratorsQuery,
  issueQuery,
  referenceTargetsQuery,
  usersQuery,
} from "../../api/queries";
import { deferReadStart, failedRead, readRefusalRevision } from "../../api/query-client";
import { owesRefresh } from "../../api/query-refresh";
import type {
  ArchitectureComponentRead,
  Artifact,
  ArtifactText,
  ArtifactVersionContent,
  ArtifactWithTrees,
  AskRead,
  CommentRead,
  DisplayTree,
  DocumentReferenceSummary,
  GraphReferences,
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
  MessageRead,
  ReferenceQuestions,
} from "../../api/types";
import { useMarginDrawer } from "../issue-page/margin-slot";
import { useAgentText } from "./AgentName";
import { EMPTY_AGENTS, registeredAgent, registeredTitle, useAgentRegistry } from "./agent-registry";
import { isDocumentBlock, itemOfBlock } from "./block-reference";
import { knownSessionQuery } from "./known-sessions";
import { type ReferenceNaming, useMarkdownHeadline } from "./markdown-engine";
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
import {
  agentArtifactReadKey,
  referenceNodeReadKey,
  referenceOwnerReadKeys,
  referenceReadKeys,
  referenceTargetKind,
} from "./target-id";
import { WHOLE_TEXT } from "./task-comments";
import { prefixReference, routeWithWholeIds, type TextSource } from "./text-references";
import { useTreeRowWords } from "./tree-row-words";

const refetchFailedOnFocus = (query: { readonly state: { readonly status: QueryStatus } }) =>
  query.state.status === "error" ? "always" : false;

export const EVENT_FRESH = {
  refetchOnWindowFocus: refetchFailedOnFocus,
  staleTime: Number.POSITIVE_INFINITY,
} as const;

export function useNewIssuePageFreshness(): typeof EVENT_FRESH | undefined {
  return useMarginDrawer() === undefined ? undefined : EVENT_FRESH;
}

export function standsFailed(state: {
  readonly data: unknown;
  readonly errorUpdateCount: number;
}): boolean {
  return state.data === undefined && state.errorUpdateCount > 0;
}

export interface ReferenceTarget {
  readonly title: string | undefined;
  readonly status: string | undefined;
  readonly cited: Pick<CitedPost, "author"> | undefined;
  readonly description: string | undefined;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly descriptionTree: DisplayTree | undefined;
  readonly questionDocument: string | null | undefined;
  readonly picture: string | undefined;
  readonly answered: boolean;
  readonly missing: boolean;
  readonly refused: boolean;
  readonly known: boolean;
}

type ShownTarget = Omit<
  ReferenceTarget,
  | "answered"
  | "cited"
  | "deleted"
  | "edited"
  | "missing"
  | "known"
  | "questionDocument"
  | "refused"
  | "status"
>;

const TITLE_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

function answeredMissing(error: unknown): boolean {
  return answeredNotFound(error) && !isNoRoute(error) && !isNotOfferedYet(error);
}

function notAnsweredMissing(query: { readonly state: { readonly error: unknown } }): boolean {
  return !answeredMissing(query.state.error);
}

type ClientRetry = NonNullable<ReturnType<QueryClient["getDefaultOptions"]>["queries"]>["retry"];

function referenceRetry(own: NonNullable<ClientRetry>): (count: number, error: Error) => boolean {
  return (failureCount, error) => {
    if (answeredMissing(error)) return false;
    if (typeof own === "function") return own(failureCount, error);
    return typeof own === "number" ? failureCount < own : own;
  };
}

function referenceFocus(
  own: unknown
): (query: { readonly state: { readonly error: unknown } }) => boolean | "always" {
  return (query) => {
    if (answeredMissing(query.state.error)) return false;
    if (typeof own === "function") return (own as (query: unknown) => boolean | "always")(query);
    return own === undefined ? true : (own as boolean | "always");
  };
}

export const REFERENCE_READ = {
  refetchOnMount: notAnsweredMissing,
  retryOnMount: notAnsweredMissing,
} as const;

interface SingleReadMarks {
  readonly enables?: true;
  readonly unannounced?: true;
}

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
      const whenSent = deferReadStart(context.client, context.queryKey);
      const own = context.client.getQueryState(context.queryKey);
      const refresh = own?.data !== undefined;
      const firstFetch =
        own !== undefined &&
        !refresh &&
        own.dataUpdateCount === 0 &&
        own.errorUpdateCount === 0 &&
        own.fetchFailureCount === 0 &&
        !own.isInvalidated;
      if (firstFetch && failedRead(context.client, context.queryKey)?.refused !== true) {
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
              failedRead(context.client, query.queryKey)?.refused !== true &&
              query.state.data !== undefined
          );
        if (sibling !== undefined) return sibling.state.data;
      }
      return together.read(read, enables, refresh, whenSent);
    },
  } as TOptions;
}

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
  const read = useReadState(options?.queryKey);
  if (result !== undefined && read.kind === "refused" && !isNotOfferedYet(read.error)) {
    return {
      ...result,
      data: undefined,
      error: read.error instanceof Error ? read.error : result.error,
    } as UseQueryResult<TData, Error>;
  }
  if (result !== undefined && read.kind !== "refused" && isReadRefusal(result.error)) {
    return { ...result, error: null } as UseQueryResult<TData, Error>;
  }
  return result as UseQueryResult<TData, Error> | undefined;
}

export function answerStillOut(
  result:
    | {
        readonly data: unknown;
        readonly fetchStatus: FetchStatus;
        readonly isLoading: boolean;
        readonly status: QueryStatus;
      }
    | undefined
): boolean {
  if (result === undefined || result.data !== undefined) return false;
  if (result.isLoading) return true;
  return result.status === "error" && result.fetchStatus === "fetching";
}

export const issueSummaryQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["issue-summary", key],
    queryFn: () => api.getIssueSummary(key ?? ""),
    ...singleRead("/api/v1/issues/{key}/summary", { key }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

export const documentSummaryQuery = (project: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["doc-summary", project, slug],
    queryFn: () => api.getProjectDocumentSummary(project ?? "", slug ?? ""),
    ...singleRead("/api/v1/projects/{key}/artifacts/{slug}/summary", { key: project, slug }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

export const messageQuery = (key: string | undefined, id: string | undefined) =>
  queryOptions({
    queryKey: ["issue-message", key, id],
    queryFn: () => api.getMessage(key ?? "", id ?? ""),
    ...singleRead("/api/v1/issues/{key}/messages/{id}", { id, key }),
  });

export const agentArtifactQuery = (session: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: [...agentArtifactReadKey(session, slug)],
    queryFn: () => api.getAgentArtifact(session ?? "", slug ?? ""),
    ...singleRead(
      "/api/v1/agents/{session_id}/artifacts/{slug}",
      { session_id: session, slug },
      undefined,
      { unannounced: true }
    ),
  });

export const agentArtifactsQuery = (session: string | undefined) =>
  queryOptions({
    queryKey: ["agent-artifacts", session],
    queryFn: () => api.listAgentArtifacts(session ?? ""),
  });

export const artifactTextQuery = (id: string | undefined, version: number | undefined) =>
  queryOptions<ArtifactText | ArtifactVersionContent>({
    queryKey: ["artifact", id, version ?? "text"],
    queryFn: () =>
      version === undefined
        ? api.getArtifactText(id ?? "")
        : api.getArtifactVersion(id ?? "", version),
  });

export const askQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: ["ask", id],
    queryFn: () => api.getAsk(id ?? ""),
    ...singleRead("/api/v1/asks/{id}", { id }),
  });

export const commentQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: ["comment", id],
    queryFn: () => api.getComment(id ?? ""),
    ...singleRead("/api/v1/comments/{id}", { id }),
  });

const askReferenceQuery = (id: string | undefined) =>
  queryOptions({ ...askQuery(id), ...EVENT_FRESH });

const commentReferenceQuery = (id: string | undefined) =>
  queryOptions({ ...commentQuery(id), ...EVENT_FRESH });

const messageReferenceQuery = (key: string | undefined, id: string | undefined) =>
  queryOptions({ ...messageQuery(key, id), ...EVENT_FRESH });

export const architectureQuery = (project: string | undefined) =>
  queryOptions({
    queryKey: ["architecture", project],
    queryFn: () => api.getArchitecture(project ?? ""),
    ...singleRead("/api/v1/projects/{key}/architecture", { key: project }),
  });

export const referencesQuery = (reference: string | undefined) =>
  queryOptions({
    queryKey: ["references", "to", reference] as const,
    queryFn: () => api.getReferences(reference ?? ""),
    ...singleRead("/api/v1/references", {}, { to: reference }),
  });

export const referenceNodeQuery = (reference: string | undefined) =>
  queryOptions({
    queryKey: referenceNodeReadKey(reference),
    queryFn: () => api.getReferences(reference ?? "", { view: "node" }),
    ...singleRead("/api/v1/references", {}, { to: reference, view: "node" }),
  });

export const blockQuery = (reference: string | undefined) => {
  const graphRead = referenceNodeQuery(reference);
  return queryOptions({
    ...graphRead,
    ...(graphRead.meta === undefined
      ? {}
      : { meta: { ...graphRead.meta, referenceReadEnables: true as const } }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });
};

const SOURCE_BINDING = { sourceBinding: true } as const;

export const questionsQuery = (source: Pick<TextSource, "id" | "kind">) =>
  queryOptions({
    queryKey: ["references", "questions", source.kind, source.id] as const,
    queryFn: async () => await api.getReferenceQuestions(source.kind, source.id),
    retry: false,
    ...EVENT_FRESH,
    meta: {
      ...singleRead(
        "/api/v1/references/questions",
        {},
        { id: source.id, kind: source.kind },
        { enables: true }
      ).meta,
      ...(source.kind === "artifact" ? {} : SOURCE_BINDING),
    },
  });

function documentQuestionsQuery(document: string) {
  return questionsQuery({ id: document, kind: "artifact" });
}

interface QuestionMapRead {
  readonly answer: ReferenceQuestions | undefined;
  readonly awaiting: boolean;
}

export function useQuestionMap(source: TextSource | undefined, enabled: boolean): QuestionMapRead {
  const held = useContext(ReferenceReadsHeld);
  const named = source?.document;
  const sourceRead = useReferenceQuery(
    enabled && source !== undefined && named === undefined ? questionsQuery(source) : undefined
  );
  const sourceAnswer = answeredMissing(sourceRead?.error) ? undefined : sourceRead?.data;
  const document =
    named !== undefined
      ? (named ?? undefined)
      : source?.kind === "artifact"
        ? undefined
        : sourceAnswer?.document;
  const documentRead = useReferenceQuery(
    enabled && document !== undefined ? documentQuestionsQuery(document) : undefined
  );
  return {
    answer: documentRead?.data ?? sourceAnswer,
    awaiting: !held && (answerStillOut(sourceRead) || answerStillOut(documentRead)),
  };
}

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

export type ReferenceArtifact = Pick<
  IssueReferenceSummaryDocument,
  "id" | "kind" | "latest_version" | "name"
>;

function agentReferenceArtifact(artifact: Artifact): ReferenceArtifact {
  return {
    id: artifact.id,
    kind: artifact.kind,
    latest_version: (artifact.versions ?? []).at(-1)?.number ?? null,
    name: artifact.name,
  };
}

type FourSlotQueryKey = (string | undefined)[];

type FourSlotQueryTypes = {
  issue: {
    raw: IssueReferenceSummary;
    data: IssueReferenceSummary;
    key: FourSlotQueryKey;
  };
  messageQueryResult: {
    raw: MessageRead;
    data: MessageRead;
    key: FourSlotQueryKey;
  };
  projectDocument: {
    raw: DocumentReferenceSummary;
    data: DocumentReferenceSummary;
    key: FourSlotQueryKey;
  };
  sessionArtifact: {
    raw: ArtifactWithTrees;
    data: ReferenceArtifact;
    key: FourSlotQueryKey;
  };
};

type FourSlotQuerySlot = keyof FourSlotQueryTypes;

type FourSlotQuerySelection<TSlot extends FourSlotQuerySlot = FourSlotQuerySlot> = {
  [TSelected in TSlot]: {
    slot: TSelected;
    options: UseQueryOptions<
      FourSlotQueryTypes[TSelected]["raw"],
      Error,
      FourSlotQueryTypes[TSelected]["data"],
      FourSlotQueryTypes[TSelected]["key"]
    >;
  };
}[TSlot];

type FourSlotQueryAnswer<TSlot extends FourSlotQuerySlot = FourSlotQuerySlot> = {
  [TSelected in TSlot]: {
    slot: TSelected;
    result: UseQueryResult<FourSlotQueryTypes[TSelected]["data"], Error> | undefined;
  };
}[TSlot];

function useFourSlotReferenceQuery<TSlot extends FourSlotQuerySlot>(
  selection: FourSlotQuerySelection<TSlot> | undefined
): FourSlotQueryAnswer<TSlot> | undefined {
  const result = useReferenceQuery<
    FourSlotQueryTypes[TSlot]["raw"],
    FourSlotQueryTypes[TSlot]["data"],
    FourSlotQueryTypes[TSlot]["key"]
  >(selection?.options);
  return selection === undefined ? undefined : { slot: selection.slot, result };
}

export function summarySpec(
  summary: IssueReferenceSummary | undefined
): IssueReferenceSummaryDocument | undefined {
  return (summary?.documents ?? []).find((document) => document.primary);
}

function blockReferenceOf(route: DispatchReferenceRoute | undefined): string | undefined {
  return route !== undefined && "block" in route && route.block !== undefined
    ? buildDispatchReference(route)
    : undefined;
}

export interface ReferenceData {
  readonly issue: IssueReferenceSummary | undefined;
  readonly artifact: ReferenceArtifact | undefined;
  readonly markdown: string | undefined;
  readonly markdownTree: DisplayTree | undefined;
  readonly ask: AskRead | undefined;
  readonly comment: CommentRead | undefined;
  readonly message: MessageRead | undefined;
  readonly block: GraphReferences | undefined;
  readonly component: ArchitectureComponentRead | undefined;
  readonly sessionTitle: string | undefined;
  readonly sessionKnown: boolean;
  readonly personKnown: boolean;
  readonly roleKnown: boolean;
  readonly answered: boolean;
  readonly missing: boolean;
  readonly blockDeletion: PostDeletion | null;
  readonly documentDeletion: PostDeletion | null;
  readonly refused: boolean;
}

export interface ReferenceReadOptions {
  readonly text: boolean;
}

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
      return;
    case "component":
      void queryClient.prefetchQuery(architectureQuery(route.project));
      return;
    case "requirement":
    case "check":
      return;
    default: {
      const query = issueQuery(route.key);
      void queryClient
        .prefetchQuery(query)
        .then(() => warmText(primarySpec(queryClient.getQueryData(query.queryKey)), undefined));
    }
  }
}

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

export interface WholeRouteRead {
  readonly prefix: string | undefined;
  readonly resolution: UseQueryResult<GraphReferences>;
  readonly route: DispatchReferenceRoute | undefined;
}

export function useWholeRouteRead(
  route: DispatchReferenceRoute | undefined,
  observer: Partial<typeof REFERENCE_READ> = {}
): WholeRouteRead {
  const prefix = route === undefined ? undefined : prefixReference(route);
  const held = useContext(ReferenceReadsHeld);
  const resolution = useQuery({
    ...referenceNodeQuery(prefix),
    ...observer,
    enabled: prefix !== undefined,
    subscribed: !held,
  });
  const prefixRead = useReadState(referenceNodeQuery(prefix).queryKey);
  useHoldReadsTogether(!held && answerStillOut(resolution));
  return {
    prefix,
    resolution,
    route:
      route === undefined || prefix === undefined
        ? route
        : routeWithWholeIds(
            route,
            resolvedPrefixItems(prefixRead.kind === "refused" ? undefined : resolution.data)
          ),
  };
}

function answeredNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

export function useReferenceData(
  given: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceData {
  const whole = useWholeRouteRead(given, REFERENCE_READ);
  const route = whole.route;
  const refusedReads = useRefusedReads();
  const blockReference = blockReferenceOf(route);
  const blockItem = route === undefined ? undefined : itemOfBlock(route);
  const record = blockItem !== undefined ? undefined : route;
  const issueRoute =
    route === undefined || !("key" in route) || blockReference !== undefined ? undefined : route;
  const summaryKey =
    issueRoute === undefined ||
    issueRoute.kind === "ask" ||
    issueRoute.kind === "comment" ||
    issueRoute.kind === "message"
      ? undefined
      : issueRoute.key;
  const document =
    route?.kind === "document" && route.item === undefined && blockReference === undefined
      ? route
      : undefined;
  const agentArtifact = route?.kind === "agent-artifact" ? route : undefined;
  const block = useReferenceQuery(
    blockReference === undefined ? undefined : blockQuery(blockReference)
  );
  const blockNotFound =
    block?.error instanceof ApiError &&
    block.error.status === 404 &&
    block.error.code === "NOT_FOUND";
  const documentBlock = isDocumentBlock(given);
  const prefixError = whole.resolution.error;
  const blockError = documentBlock && isArtifactDeleted(prefixError) ? prefixError : block?.error;
  const blockOfDeletedDocument = isArtifactDeleted(blockError);
  const documentBlockDeletion =
    documentBlock && blockOfDeletedDocument && blockError instanceof ApiError
      ? postDeletion({ deleted_at: blockError.deletedAt, deleted_by: blockError.deletedBy })
      : null;
  const postBlock = blockItem !== undefined && blockItem.kind !== "ask";
  const goneBlockPost = blockNotFound && postBlock ? blockItem : undefined;
  const held = useContext(ReferenceReadsHeld);
  useHoldReadsTogether(!held && postBlock && answerStillOut(block));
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
  const issueSummary = summaryKey === undefined ? undefined : issueSummaryQuery(summaryKey);
  const documentSummary =
    document === undefined ? undefined : documentSummaryQuery(document.project, document.slug);
  const selection: FourSlotQuerySelection | undefined =
    issueSummary !== undefined
      ? { slot: "issue", options: issueSummary }
      : message !== undefined
        ? {
            slot: "messageQueryResult",
            options: messageReferenceQuery(message.key, message.id),
          }
        : documentSummary !== undefined
          ? { slot: "projectDocument", options: documentSummary }
          : agentArtifact !== undefined
            ? {
                slot: "sessionArtifact",
                options: {
                  ...agentArtifactQuery(agentArtifact.session, agentArtifact.slug),
                  select: agentReferenceArtifact,
                },
              }
            : undefined;
  const selected = useFourSlotReferenceQuery(selection);
  const issue = selected?.slot === "issue" ? selected.result : undefined;
  const messageQueryResult = selected?.slot === "messageQueryResult" ? selected.result : undefined;
  const projectDocument = selected?.slot === "projectDocument" ? selected.result : undefined;
  const sessionArtifact = selected?.slot === "sessionArtifact" ? selected.result : undefined;
  const foundArtifact: ReferenceArtifact | undefined =
    document !== undefined
      ? projectDocument?.data
      : agentArtifact !== undefined
        ? sessionArtifact?.data
        : route?.kind === "artifact"
          ? artifactAtAddress(issue?.data?.documents, route.slug)
          : undefined;
  const ownerRefused = refusedReads([
    ...referenceOwnerReadKeys(route),
    ...(foundArtifact === undefined ? [] : [["artifact", foundArtifact.id]]),
  ]);
  const artifact = ownerRefused ? undefined : foundArtifact;
  const absentDocument =
    route?.kind === "artifact" && issue?.data !== undefined && artifact === undefined
      ? route
      : document !== undefined && isArtifactDeleted(projectDocument?.error)
        ? document
        : undefined;
  const awaitedSummary = (route?.kind === "artifact" ? issueSummary : documentSummary)?.meta
    ?.referenceRead;
  useHoldReadsTogether(
    !held &&
      ((route?.kind === "artifact" && answerStillOut(issue)) || answerStillOut(projectDocument)),
    typeof awaitedSummary === "string" ? awaitedSummary : undefined
  );
  const absentAddress =
    absentDocument === undefined
      ? undefined
      : buildDispatchReference({ ...absentDocument, version: undefined });
  const names = useReferenceQuery(
    absentAddress === undefined
      ? undefined
      : {
          ...referenceTargetsQuery([absentAddress]),
          ...singleRead("/api/v1/reference-targets", {}, { ref: absentAddress }),
          ...EVENT_FRESH,
        }
  );
  const namedDocument = names?.data?.targets[0];
  const documentDeletion =
    namedDocument?.kind === "artifact" && !namedDocument.gone ? postDeletion(namedDocument) : null;
  const text = useReferenceQuery(
    options.text && artifact?.kind === "doc" ? artifactTextQuery(artifact.id, version) : undefined
  );
  const ask = useReferenceQuery(askId === undefined ? undefined : askReferenceQuery(askId));
  const comment = useReferenceQuery(
    commentId === undefined ? undefined : commentReferenceQuery(commentId)
  );
  const blockData = blockNotFound || blockOfDeletedDocument ? undefined : block?.data;
  const componentRoute = route?.kind === "component" ? route : undefined;
  const architecture = useReferenceQuery(
    componentRoute === undefined ? undefined : architectureQuery(componentRoute.project)
  );
  const component = (architecture?.data?.components ?? []).find(
    (candidate) => candidate.id === componentRoute?.id
  );
  const sessionRoute = route?.kind === "agent-session" ? route : undefined;
  const roleRoute = route?.kind === "role" ? route : undefined;
  const registry = useAgentRegistry(
    { roles: [roleRoute?.role], sessions: [sessionRoute?.session] },
    sessionRoute !== undefined || roleRoute !== undefined
  );
  const listed =
    sessionRoute === undefined ? undefined : registeredAgent(registry.rows, sessionRoute.session);
  const unlisted =
    sessionRoute !== undefined && registry.rows !== undefined && listed === undefined;
  const recorded = useReferenceQuery(
    unlisted ? knownSessionQuery(sessionRoute.session) : undefined
  );
  const listedTitle =
    sessionRoute === undefined ? undefined : registeredTitle(registry.rows, sessionRoute.session);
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
  const personRoute = route?.kind === "person" ? route : undefined;
  const people = useReferenceQuery(personRoute === undefined ? undefined : usersQuery());
  const personKnown =
    personRoute !== undefined &&
    (people?.data ?? []).some((person) => person.login === personRoute.login);
  const versionRefused =
    artifact !== undefined &&
    version !== undefined &&
    refusedReads(artifactVersionReadKeys(artifact.id, version));
  const textRead = versionRefused ? undefined : text?.data;
  const post =
    goneBlockPost === undefined
      ? undefined
      : goneBlockPost.kind === "comment"
        ? comment?.data?.comment
        : messageQueryResult?.data?.message;
  const blockDeletion =
    documentBlockDeletion ??
    (goneBlockPost === undefined ? postDeletion(blockData?.node) : postDeletion(post));
  const blockMissing =
    (blockOfDeletedDocument && documentBlockDeletion === null) ||
    (answeredNotFound(block?.error) &&
      (goneBlockPost === undefined || (post !== undefined && blockDeletion === null)));
  const recordReads = [
    issue,
    messageQueryResult,
    projectDocument,
    sessionArtifact,
    ask,
    comment,
    architecture,
  ];
  return {
    issue: ownerRefused ? undefined : issue?.data,
    artifact,
    markdown: textRead !== undefined && "markdown" in textRead ? textRead.markdown : undefined,
    markdownTree:
      textRead !== undefined && "markdown_tree" in textRead ? textRead.markdown_tree : undefined,
    ask: ownerRefused ? undefined : ask?.data,
    comment: ownerRefused ? undefined : comment?.data,
    message: ownerRefused ? undefined : messageQueryResult?.data,
    component: ownerRefused ? undefined : component,
    sessionTitle: listedTitle ?? recorded?.data?.title,
    sessionKnown: listed !== undefined || recorded?.data?.known === true,
    personKnown,
    roleKnown,
    answered:
      !ownerRefused &&
      [...recordReads, block, collaborators, people].some((read) => read?.data !== undefined),
    missing:
      (unlisted && recorded?.data?.known === false) ||
      roleUnknown ||
      blockMissing ||
      recordReads.some((read) => answeredNotFound(read?.error)) ||
      (componentRoute !== undefined &&
        architecture?.data !== undefined &&
        component === undefined) ||
      (route?.kind === "artifact" &&
        issue?.data !== undefined &&
        artifact === undefined &&
        documentDeletion === null),
    block: ownerRefused ? undefined : blockData,
    blockDeletion: ownerRefused ? null : blockDeletion,
    documentDeletion: ownerRefused ? null : documentDeletion,
    refused:
      (ownerRefused && !answeredNotFound(projectDocument?.error)) ||
      [
        ...(whole.prefix === undefined ? [] : [whole.resolution.error]),
        ...[block, ask, comment, messageQueryResult].map((read) => read?.error),
      ].some((error) => isReadRefusal(error) && !isNotOfferedYet(error)),
  };
}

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
  const refused = useRefusedReads();
  const artifact =
    named?.kind === "document"
      ? projectDocument.data
      : named?.kind === "spec"
        ? summarySpec(issue.data)
        : named?.kind === "artifact"
          ? artifactAtAddress(issue.data?.documents, named.slug)
          : undefined;
  return refused([
    ...referenceOwnerReadKeys(named),
    ...(artifact === undefined ? [] : [["artifact", artifact.id]]),
  ])
    ? undefined
    : artifact;
}

export function blockText(node: GraphReferences["node"]): string | undefined {
  return node.pin === undefined ? node.text : node.pin.text;
}

export function blockTextTree(node: GraphReferences["node"]): DisplayTree | undefined {
  return node.pin === undefined ? node.text_tree : node.pin.text_tree;
}

export function useReferenceHeadline(
  route: DispatchReferenceRoute | undefined,
  tree: DisplayTree | undefined,
  markdown: string | undefined
) {
  return useMarkdownHeadline(tree, linkTitleMax(route), WHOLE_TEXT, markdown, TITLE_NAMING);
}

export function useReferenceTarget(
  route: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceTarget {
  const {
    answered,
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
  } = useReferenceData(route, options);
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  const treeWords = useTreeRowWords(
    route === undefined || (route.kind !== "requirement" && route.kind !== "check")
      ? undefined
      : buildDispatchReference(route)
  );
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
  const headline = useReferenceHeadline(route, authoredTree, authored);
  const wordsPending = headline === undefined && (authoredTree !== undefined || !!authored);
  const post =
    kind === "comment" ? comment?.comment : kind === "message" ? message?.message : undefined;
  const deleted =
    kind === "block" ? blockDeletion : kind === "document" ? documentDeletion : postDeletion(post);
  const edited = (kind === "block" ? block?.node.edited_at : post?.edited_at) ?? null;
  const author =
    kind === "ask" ? ask?.ask.author : kind === "block" ? block?.node.made_by?.[0] : post?.author;
  const cited =
    route === undefined || !citesPost(route) ? undefined : author === undefined ? {} : { author };
  const questionDocument =
    kind === "ask"
      ? ask?.ask.question_document
      : kind === "block"
        ? block?.node.parent?.question_document
        : post?.question_document;

  let shown: ShownTarget;
  if (kind === "message") {
    shown = {
      title: headline?.text,
      description: message?.message.body,
      descriptionTree: message?.message.body_tree,
      picture: undefined,
    };
  } else if (kind === "session") {
    shown = {
      title: sessionTitle,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else if (kind === "component") {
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
      description: headline?.cut === true ? authored : undefined,
      descriptionTree: headline?.cut === true ? authoredTree : undefined,
      picture: undefined,
    };
  } else if (kind === "requirement" || kind === "check") {
    shown = {
      title: treeWords,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else if (route?.kind === "role") {
    shown = {
      title: roleKnown ? route.role : undefined,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else if (route?.kind === "person") {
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
  return {
    ...shown,
    answered: answered && !wordsPending,
    cited,
    deleted,
    edited,
    missing,
    questionDocument,
    refused,
    known: kind === "session" && sessionKnown && sessionTitle === undefined,
    status: route !== undefined && issueOfRoute(route) !== undefined ? issue?.status : undefined,
  };
}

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
  const ask = useReferenceQuery(part === undefined ? undefined : askReferenceQuery(part.ask));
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

function askPartType(ask: AskRead | undefined, part: string): AskPartType | undefined {
  if (ask === undefined) return undefined;
  if (ask.ask.answer?.id === part) return "answer";
  return (ask.ask.options ?? []).some((option) => option.id === part) ? "option" : "question";
}

export interface ReferenceLabel {
  readonly text: string | undefined;
  readonly deleted: boolean;
}

export function useReferenceLabel(
  route: DispatchReferenceRoute | undefined,
  target: Pick<ReferenceTarget, "cited" | "deleted" | "edited" | "missing" | "refused" | "title">,
  address: boolean
): ReferenceLabel {
  const cites = address && citesPost(route);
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
    return kind === "comment" || kind === "message" || kind === "document" || isDocumentBlock(route)
      ? { deleted: true, text: deletedLineText(target.deleted, agentText) }
      : { deleted: false, text: undefined };
  }
  const title = target.title === "" ? undefined : target.title;
  return {
    deleted: false,
    text: title === undefined ? undefined : editedName(title, target.edited !== null),
  };
}

function artifactVersionReadKeys(id: string, version: number): readonly QueryKey[] {
  return [
    ["artifact", id, version],
    ["artifact", id, "version", version],
    ["artifact", id, "version", version, "bytes"],
  ];
}

export function pictureReadKeys(
  client: QueryClient,
  route: DispatchReferenceRoute
): readonly QueryKey[] {
  const keys = referenceReadKeys(route);
  const read = referencedArtifact(route);
  if (read === undefined) return keys;
  let artifact: ReferenceArtifact | undefined;
  if (route.kind === "artifact") {
    const saved = client.getQueryData<Artifact>(["artifacts", route.key, route.slug]);
    artifact =
      saved === undefined
        ? artifactAtAddress(
            client.getQueryData(issueSummaryQuery(route.key).queryKey)?.documents,
            route.slug
          )
        : agentReferenceArtifact(saved);
  } else if (route.kind === "document") {
    const saved = client.getQueryData<Artifact>(["artifact-ref", `${route.project}/${route.slug}`]);
    artifact =
      saved === undefined
        ? client.getQueryData(documentSummaryQuery(route.project, route.slug).queryKey)
        : agentReferenceArtifact(saved);
  } else if (route.kind === "agent-artifact") {
    const saved = client.getQueryData(agentArtifactQuery(route.session, route.slug).queryKey);
    if (saved !== undefined) artifact = agentReferenceArtifact(saved);
  }
  if (artifact === undefined) return keys;
  keys.push(["artifact", artifact.id]);
  const version = read.version ?? artifact.latest_version;
  if (version != null) keys.push(...artifactVersionReadKeys(artifact.id, version));
  return keys;
}

function picturePath(
  named: ReferencedArtifact,
  artifact: Pick<ReferenceArtifact, "kind" | "latest_version"> | undefined
): string | undefined {
  const version = named.version ?? artifact?.latest_version;
  return artifact?.kind !== "image" || !version
    ? undefined
    : artifactVersionPath(named.owner, named.slug, version);
}

function observePicturePath<TData, TKey extends QueryKey>(
  queryClient: QueryClient,
  options: QueryObserverOptions<TData, Error, TData, TData, TKey>,
  artifactOf: (data: TData) => ReferenceArtifact | undefined,
  route: DispatchReferenceRoute,
  named: ReferencedArtifact,
  onPicture: (path: string | undefined) => void
): () => void {
  const observer = new QueryObserver(queryClient, {
    ...options,
    ...REFERENCE_READ,
    enabled: named.version === undefined,
  });
  const report = (result: QueryObserverResult<TData, Error>) => {
    if (pictureReadKeys(queryClient, route).some((key) => knownReadRefusal(queryClient, key))) {
      onPicture(undefined);
    } else if (named.version !== undefined) {
      onPicture(artifactVersionPath(named.owner, named.slug, named.version));
    } else {
      onPicture(
        result.data === undefined ? undefined : picturePath(named, artifactOf(result.data))
      );
    }
  };
  const unsubscribe = observer.subscribe(report);
  let revision = readRefusalRevision(queryClient);
  const unwatch = queryClient.getQueryCache().subscribe(() => {
    const current = readRefusalRevision(queryClient);
    if (current === revision) return;
    revision = current;
    report(observer.getCurrentResult());
  });
  report(observer.getCurrentResult());
  return () => {
    unwatch();
    unsubscribe();
  };
}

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
      route,
      named,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "agent-artifact") {
    return observePicturePath(
      queryClient,
      agentArtifactQuery(route.session, route.slug),
      agentReferenceArtifact,
      route,
      named,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "artifact") {
    return observePicturePath(
      queryClient,
      issueSummaryQuery(route.key),
      (summary) => artifactAtAddress(summary.documents, route.slug),
      route,
      named,
      onPicture
    );
  }
  onPicture(undefined);
  return () => {};
}

export function needsSpecSlug(
  route: DispatchReferenceRoute
): route is Extract<IssueRoute, { kind: "spec" }> & { block: { id: string; pin: string } } {
  return route.kind === "spec" && route.block?.pin !== undefined;
}

export function useReferenceHref(route: DispatchReferenceRoute | undefined): string | undefined {
  const specKey = route !== undefined && needsSpecSlug(route) ? route.key : undefined;
  const issue = useReferenceQuery(specKey === undefined ? undefined : issueSummaryQuery(specKey));
  return route === undefined ? undefined : referenceHref(route, summarySpec(issue?.data)?.slug);
}

export async function fetchReferenceHref(
  queryClient: QueryClient,
  route: DispatchReferenceRoute,
  { strictPin = false } = {}
): Promise<string | undefined> {
  if (!needsSpecSlug(route)) {
    return referenceHref(route);
  }
  const issue = await queryClient.fetchQuery(issueSummaryQuery(route.key)).catch(() => undefined);
  const slug = summarySpec(issue)?.slug;
  return strictPin && slug === undefined ? undefined : referenceHref(route, slug);
}
