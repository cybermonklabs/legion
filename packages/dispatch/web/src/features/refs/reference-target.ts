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

import { api, isArtifactDeleted, isNoRoute, isNotOfferedYet } from "../../api/client";
import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { routeUrl } from "../../api/paths";
import {
  issueCollaboratorsQuery,
  issueQuery,
  referenceTargetsQuery,
  usersQuery,
} from "../../api/queries";
import { owesRefresh } from "../../api/query-refresh";
import type {
  Artifact,
  ArtifactText,
  ArtifactVersionContent,
  DisplayTree,
  GraphReferences,
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
  ReferenceQuestions,
} from "../../api/types";
import { useMarginDrawer } from "../issue-page/margin-slot";
import { useAgentText } from "./AgentName";
import { EMPTY_AGENTS, registeredAgent, registeredTitle, useAgentRegistry } from "./agent-registry";
import { isDocumentBlock, itemOfBlock } from "./block-reference";
import { knownSessionQuery } from "./known-sessions";
import { type ReferenceNaming, useMarkdownHeadline } from "./markdown-engine";
import type { IssueRoute } from "./page-routes";
import { type CitedPost, citesPost } from "./post-citation";
import {
  answeredNotFound,
  authoredText,
  citedAskPart,
  citedPost,
  goneBlockPost,
  picturePath,
  type ReadAnswer,
  type ReferenceData as BaseReferenceData,
  type ReferenceLabel,
  type ReferenceTarget as BaseReferenceTarget,
  referenceData,
  referencedDocumentOf,
  referenceLabel,
  referenceTarget,
} from "./reference-answers";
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
  type ReferencedArtifact,
  referencedArtifact,
  referenceHref,
} from "./routes";
import { referenceTargetKind } from "./target-id";
import { WHOLE_TEXT } from "./task-comments";
import { prefixReference, routeWithWholeIds, type TextSource } from "./text-references";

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

export interface ReferenceTarget extends BaseReferenceTarget {
  readonly answered: boolean;
}

export const TITLE_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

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
      return together.read(read, enables, refresh);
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
    queryKey: ["agent-artifacts", session, slug],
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
    queryKey: ["references", "to", reference, "node"] as const,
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
  const document =
    named !== undefined
      ? (named ?? undefined)
      : source?.kind === "artifact"
        ? undefined
        : sourceRead?.data?.document;
  const documentRead = useReferenceQuery(
    enabled && document !== undefined ? documentQuestionsQuery(document) : undefined
  );
  return {
    answer: documentRead?.data ?? sourceRead?.data,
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

export interface ReferenceData extends BaseReferenceData {
  readonly answered: boolean;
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

export function wholeRouteOf(
  route: DispatchReferenceRoute | undefined,
  prefix: string | undefined,
  answer: GraphReferences | undefined
): DispatchReferenceRoute | undefined {
  return route === undefined || prefix === undefined
    ? route
    : routeWithWholeIds(route, resolvedPrefixItems(answer));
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
  useHoldReadsTogether(!held && answerStillOut(resolution));
  return { prefix, resolution, route: wholeRouteOf(route, prefix, resolution.data) };
}

const sessionArtifactQuery = (session: string, slug: string) =>
  queryOptions({ ...agentArtifactQuery(session, slug), select: agentReferenceArtifact });

export interface ReferenceReads {
  readonly route: DispatchReferenceRoute | undefined;
  readonly record: DispatchReferenceRoute | undefined;
  readonly blockItem: ReturnType<typeof itemOfBlock>;
  readonly document: Extract<DispatchReferenceRoute, { kind: "document" }> | undefined;
  readonly component: Extract<DispatchReferenceRoute, { kind: "component" }> | undefined;
  readonly documentBlock: boolean;
  readonly postBlock: boolean;
  readonly version: number | undefined;
  readonly block: ReturnType<typeof blockQuery> | undefined;
  readonly issue: ReturnType<typeof issueSummaryQuery> | undefined;
  readonly projectDocument: ReturnType<typeof documentSummaryQuery> | undefined;
  readonly sessionArtifact: ReturnType<typeof sessionArtifactQuery> | undefined;
  readonly ask: ReturnType<typeof askReferenceQuery> | undefined;
  readonly architecture: ReturnType<typeof architectureQuery> | undefined;
  readonly people: ReturnType<typeof usersQuery> | undefined;
}

export function referenceReads(
  given: DispatchReferenceRoute | undefined,
  route: DispatchReferenceRoute | undefined
): ReferenceReads {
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

export function useReferenceData(
  given: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceData {
  const whole = useWholeRouteRead(given, REFERENCE_READ);
  const reads = referenceReads(given, whole.route);
  const route = reads.route;
  const block = useReferenceQuery(reads.block);
  const held = useContext(ReferenceReadsHeld);
  useHoldReadsTogether(!held && reads.postBlock && answerStillOut(block));
  const posts = postReads(reads, goneBlockPost(reads, block));
  const issue = useReferenceQuery(reads.issue);
  const message = useReferenceQuery(posts.message);
  const projectDocument = useReferenceQuery(reads.projectDocument);
  const sessionArtifact = useReferenceQuery(reads.sessionArtifact);
  const artifact = referencedDocumentOf(reads, issue, projectDocument, sessionArtifact);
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
  const people = useReferenceQuery(reads.people);
  const data = referenceData(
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
  return {
    ...data,
    answered: [
      issue,
      message,
      projectDocument,
      sessionArtifact,
      ask,
      comment,
      architecture,
      block,
      collaborators,
      people,
    ].some((read) => read?.data !== undefined),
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
  const data = useReferenceData(route, options);
  const own = authoredText(route, data);
  const headline = useReferenceHeadline(route, own.tree, own.text);
  const wordsPending = headline === undefined && (own.tree !== undefined || !!own.text);
  return {
    ...referenceTarget(route, data, own, headline),
    answered: data.answered && !wordsPending,
  };
}

function useCitedPost(
  route: DispatchReferenceRoute | undefined,
  cited: Pick<CitedPost, "author"> | undefined
): CitedPost {
  const reads = citedPostReads(route);
  const ask = useReferenceQuery(reads.ask);
  const summary = useReferenceQuery(reads.summary);
  return citedPost(route, cited, ask?.data, summary?.data);
}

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
  return referenceLabel(route, target, cited, agentText, address);
}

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
  route: DispatchReferenceRoute
): Promise<string | undefined> {
  if (!needsSpecSlug(route)) {
    return referenceHref(route);
  }
  const issue = await queryClient.fetchQuery(issueSummaryQuery(route.key)).catch(() => undefined);
  return referenceHref(route, summarySpec(issue)?.slug);
}
