import type {
  ArtifactText,
  ArtifactVersionContent,
  CommentRead,
  GraphReferences,
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
  ReferenceQuestions,
} from "@legion/contracts";
import type { ArtifactV2, PageOfArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import {
  type FetchStatus,
  type QueryClient,
  type QueryFunctionContext,
  type QueryKey,
  type QueryMeta,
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
  type ArtifactFilters,
  type ArtifactOwner,
  api,
  artifactListRead,
  documentAt,
  isNoRoute,
  isNotOfferedYet,
} from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import { routeUrl } from "../../api/paths";
import { owesRefresh } from "../../api/query-refresh";
import { isDocumentBlock, itemOfBlock } from "./block-reference";
import { ReferenceReadsHeld } from "./reference-reads-held";
import {
  type ReadsTogether,
  useHoldReadsTogether,
  useReadsTogether,
} from "./reference-reads-together";
import { buildDispatchReference, type DispatchReferenceRoute } from "./routes";
import { prefixReference, routeWithWholeIds, type TextSource } from "./text-references";

const refetchFailedOnFocus = (query: { readonly state: { readonly status: QueryStatus } }) =>
  query.state.status === "error" ? "always" : false;

export const EVENT_FRESH = {
  refetchOnWindowFocus: refetchFailedOnFocus,
  staleTime: Number.POSITIVE_INFINITY,
} as const;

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
  readonly row?: (list: unknown) => unknown;
  readonly unannounced?: true;
}

export function singleRead(
  pattern: string,
  params: object,
  query?: object,
  { enables, row, unannounced }: SingleReadMarks = {}
): {
  meta?: {
    readonly referenceRead: string;
    readonly referenceReadEnables?: true;
    readonly referenceReadRow?: (list: unknown) => unknown;
    readonly referenceReadUnannounced?: true;
  };
} {
  const values = [...Object.values(params), ...Object.values(query ?? {})];
  if (values.some((value) => value === undefined || value === "")) return {};
  return {
    meta: {
      referenceRead: routeUrl(pattern, params, query),
      ...(enables === undefined ? {} : { referenceReadEnables: enables }),
      ...(row === undefined ? {} : { referenceReadRow: row }),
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
  const row = options.meta?.referenceReadRow as SingleReadMarks["row"];
  const freshness =
    options.meta?.referenceReadUnannounced === true
      ? {}
      : { ...EVENT_FRESH, refetchOnWindowFocus: referenceFocus(EVENT_FRESH.refetchOnWindowFocus) };
  return {
    ...options,
    ...freshness,
    meta: { ...options.meta, readsTogether: true },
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
      const body = together.read(read, enables, refresh);
      return row === undefined ? body : body.then(row);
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

function listedDocumentRead<Owner extends ArtifactOwner>(
  owner: Owner,
  filters: ArtifactFilters<Owner> & { readonly slug: string },
  marks?: Pick<SingleReadMarks, "unannounced">
) {
  const { params, pattern, query } = artifactListRead(owner, filters);
  const [name = ""] = Object.values(owner);
  const row = (list: unknown): ArtifactV2 =>
    documentAt((list as PageOfArtifactV2).items ?? [], filters.slug, name);
  return singleRead(pattern, params, query, { ...marks, row });
}

export const documentSummaryQuery = (project: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["doc-summary", project, slug],
    queryFn: () => api.getProjectArtifact(project ?? "", slug ?? ""),
    ...listedDocumentRead({ project: project ?? "" }, { include_deleted: true, slug: slug ?? "" }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

export const agentArtifactQuery = (session: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["agent-artifacts", session, slug],
    queryFn: () => api.getAgentArtifact(session ?? "", slug ?? ""),
    ...listedDocumentRead({ session: session ?? "" }, { slug: slug ?? "" }, { unannounced: true }),
  });

const AGENT_FILES_LISTED = 100;

export const agentArtifactsQuery = (session: string | undefined) =>
  queryOptions({
    queryKey: ["agent-artifacts", session],
    queryFn: async () => {
      const { items } = await api.listArtifacts(
        { session: session ?? "" },
        { limit: AGENT_FILES_LISTED, sort: "-created_at" }
      );
      return items ?? [];
    },
  });

export const artifactTextQuery = (id: string | undefined, version: number | undefined) =>
  queryOptions<ArtifactText | ArtifactVersionContent>({
    queryKey: ["artifact", id, version ?? "text"],
    queryFn: () =>
      version === undefined
        ? api.getArtifactText(id ?? "")
        : api.getArtifactVersion(id ?? "", version),
  });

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

export const referencesOfKindQuery = (
  reference: string | undefined,
  kind: "blocked_by" | "part_of"
) =>
  queryOptions({
    queryKey: ["references", "to", reference, kind] as const,
    queryFn: () => api.getReferences(reference ?? "", { kind }),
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

type FourSlotQueryKey = (string | undefined)[];

type FourSlotQueryTypes = {
  issue: {
    raw: IssueReferenceSummary;
    data: IssueReferenceSummary;
    key: FourSlotQueryKey;
  };
  messageQueryResult: {
    raw: CommentRead;
    data: CommentRead;
    key: FourSlotQueryKey;
  };
  projectDocument: {
    raw: ArtifactV2;
    data: ArtifactV2;
    key: FourSlotQueryKey;
  };
  sessionArtifact: {
    raw: ArtifactV2;
    data: ArtifactV2;
    key: FourSlotQueryKey;
  };
};

type FourSlotQuerySlot = keyof FourSlotQueryTypes;

export type FourSlotQuerySelection<TSlot extends FourSlotQuerySlot = FourSlotQuerySlot> = {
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

export function useFourSlotReferenceQuery<TSlot extends FourSlotQuerySlot>(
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

export function blockReferenceOf(route: DispatchReferenceRoute | undefined): string | undefined {
  return route !== undefined && "block" in route && route.block !== undefined
    ? buildDispatchReference(route)
    : undefined;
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
  useHoldReadsTogether(!held && answerStillOut(resolution));
  return {
    prefix,
    resolution,
    route:
      route === undefined || prefix === undefined
        ? route
        : routeWithWholeIds(route, resolvedPrefixItems(resolution.data)),
  };
}

export function answeredNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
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

// A saved version is there to open also where the read of its block finds none.
export function useOpensVersion(route: DispatchReferenceRoute | undefined): boolean {
  const pin =
    route !== undefined && "block" in route && isDocumentBlock(route)
      ? route.block?.pin
      : undefined;
  const document = useBlockDocument(pin === undefined ? undefined : route);
  return pin !== undefined && Number(pin) <= (document?.latest_version ?? 0);
}
