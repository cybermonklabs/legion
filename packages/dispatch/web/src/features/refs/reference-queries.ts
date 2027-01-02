import type {
  Artifact,
  ArtifactText,
  ArtifactVersionContent,
  ArtifactWithTrees,
  CommentRead,
  DocumentReferenceSummary,
  GraphReferences,
  ReferenceQuestions,
} from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import type { PageOfArtifactV2 } from "@legion/contracts/dispatch-api-v2";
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
import { ApiError, api, isNoRoute, isNotOfferedYet } from "../../api/client";
import { type LinkedDocument, type LinkedIssue, linkedDocument } from "../../api/linked-records";
import { type PathsOf, routeUrl } from "../../api/paths";
import { owesRefresh } from "../../api/query-refresh";
import { isDocumentBlock, itemOfBlock } from "./block-reference";
import { ReferenceReadsHeld } from "./reference-reads-held";
import {
  type ReadsTogether,
  type RowList,
  readRow,
  rowAddress,
  ungatheredReads,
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

type AnswerReader = (body: never) => unknown;

interface SingleReadMarks {
  readonly alwaysGathered?: true;
  readonly answer?: AnswerReader;
  readonly enables?: true;
  readonly unannounced?: true;
}

export function singleRead(
  pattern: PathsOf<"get">,
  params: Readonly<Record<string, string | undefined>>,
  query?: Readonly<Record<string, string | undefined>>,
  { alwaysGathered, answer, enables, unannounced }: SingleReadMarks = {}
): {
  meta?: {
    readonly referenceRead: string;
    readonly referenceReadAlwaysGathered?: true;
    readonly referenceReadAnswer?: AnswerReader;
    readonly referenceReadEnables?: true;
    readonly referenceReadUnannounced?: true;
  };
} {
  const values = [...Object.values(params), ...Object.values(query ?? {})];
  if (values.some((value) => value === undefined || value === "")) return {};
  return {
    meta: {
      referenceRead: routeUrl(pattern, params, query),
      ...(alwaysGathered === undefined ? {} : { referenceReadAlwaysGathered: alwaysGathered }),
      ...(answer === undefined ? {} : { referenceReadAnswer: answer }),
      ...(enables === undefined ? {} : { referenceReadEnables: enables }),
      ...(unannounced === undefined ? {} : { referenceReadUnannounced: unannounced }),
    },
  };
}

interface ReadRow {
  readonly id: string;
  readonly list: RowList<unknown>;
}

function singleRow(
  list: RowList<unknown>,
  id: string | undefined
): { meta?: { readonly referenceRead: string; readonly referenceReadRow: ReadRow } } {
  if (id === undefined || id === "") return {};
  return { meta: { referenceRead: rowAddress(list, id), referenceReadRow: { id, list } } };
}

export function readTogetherOptions<TOptions extends { meta?: QueryMeta | undefined }>(
  options: TOptions,
  gathering: ReadsTogether | undefined
): TOptions {
  const read = options.meta?.referenceRead;
  const row = options.meta?.referenceReadRow as ReadRow | undefined;
  const alwaysGathered = row !== undefined || options.meta?.referenceReadAlwaysGathered === true;
  const together = gathering ?? (alwaysGathered ? ungatheredReads : undefined);
  if (together === undefined || typeof read !== "string") return options;
  const enables = options.meta?.referenceReadEnables === true;
  const answer = options.meta?.referenceReadAnswer as ((body: unknown) => unknown) | undefined;
  const freshness =
    options.meta?.referenceReadUnannounced === true
      ? {}
      : { ...EVENT_FRESH, refetchOnWindowFocus: referenceFocus(EVENT_FRESH.refetchOnWindowFocus) };
  return {
    ...options,
    ...freshness,
    meta: { ...options.meta, readsTogether: row?.list.route ?? "references" },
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
      const atOnce = refresh || gathering === undefined;
      if (row !== undefined) return together.readRow(row.list, row.id, atOnce);
      const body = together.read(read, enables, atOnce);
      return answer === undefined ? body : body.then(answer);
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

const ISSUES_BY_KEY: RowList<LinkedIssue> = {
  filter: "key",
  most: MAX_ISSUE_PAGE_LIMIT,
  read: (keys) => api.getLinkedIssues(keys),
  route: "/api/v2/issues",
};

export const issueSummaryQuery = (key: string | undefined) =>
  queryOptions({
    queryKey: ["issue-summary", key],
    queryFn: () => readRow(ISSUES_BY_KEY, key ?? ""),
    ...singleRow(ISSUES_BY_KEY, key),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });

export const issueDocumentQuery = (key: string | undefined, slug: string | undefined) => {
  const readWhole = () => api.getLinkedDocument(key ?? "", slug ?? "");
  return queryOptions({
    queryKey: ["issue-document", key, slug],
    queryFn: readWhole,
    ...singleRead(
      "/api/v2/issues/{key}/artifacts",
      { key },
      { slug },
      {
        alwaysGathered: true,
        answer: ({ items, total }: PageOfArtifactV2) => {
          const rows = items ?? [];
          return rows.length < total ? readWhole() : linkedDocument(rows, slug ?? "");
        },
      }
    ),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
  });
};

export const documentSummaryQuery = (project: string | undefined, slug: string | undefined) =>
  queryOptions({
    queryKey: ["doc-summary", project, slug],
    queryFn: () => api.getProjectDocumentSummary(project ?? "", slug ?? ""),
    ...singleRead("/api/v1/projects/{key}/artifacts/{slug}/summary", { key: project, slug }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: refetchFailedOnFocus,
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

export type ReferenceArtifact = Pick<LinkedDocument, "id" | "kind" | "latest_version" | "name">;

export function agentReferenceArtifact(artifact: Artifact): ReferenceArtifact {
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
    raw: LinkedIssue;
    data: LinkedIssue;
    key: FourSlotQueryKey;
  };
  issueDocument: {
    raw: LinkedDocument | null;
    data: LinkedDocument | null;
    key: FourSlotQueryKey;
  };
  messageQueryResult: {
    raw: CommentRead;
    data: CommentRead;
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

const SPEC_SLUG = "spec";

export const issueSpecQuery = (key: string | undefined) => issueDocumentQuery(key, SPEC_SLUG);

export function specOf(document: LinkedDocument | null | undefined): LinkedDocument | undefined {
  return document?.primary === true ? document : undefined;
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
  const ofIssue = named?.kind === "spec" || named?.kind === "artifact" ? named : undefined;
  const issueDocument = useQuery({
    ...(ofIssue?.kind === "artifact"
      ? issueDocumentQuery(ofIssue.key, ofIssue.slug)
      : issueSpecQuery(ofIssue?.key)),
    ...REFERENCE_READ,
    enabled: ofIssue !== undefined,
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
      return specOf(issueDocument.data);
    case "artifact":
      return issueDocument.data ?? undefined;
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
