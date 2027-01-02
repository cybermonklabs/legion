import type {
  Actor,
  Agent,
  AgentPodRow,
  AgentStateRow,
  ArtifactBlock,
  ArtifactText,
  ArtifactVersionBlob,
  ArtifactVersionContent,
  AuthenticatedUser,
  CommentRead,
  CommentWithTrees,
  CreateArtifactInput,
  DispatchEvent,
  DuplicateCandidate,
  IDCandidate,
  IssueAskRow,
  IssueAskThreadRow,
  IssueReferencesAnswer,
  KnownSession,
  NewIssueSettings,
  ParentStatusConflictIssue,
  RecordResponse,
  StatusChangeEntry,
  Subscriber,
  TargetCandidate,
  UserIssueState,
} from "@legion/contracts";
import { AGENT_STREAM_HISTORY_PROBE } from "@legion/contracts/agent-stream-constants";
import type {
  AgentInterruptNoAnswerCause,
  AskThreadPage,
  AskThreadRow,
  CommentThreadPage,
  GitHubSnippetRead,
  IdempotencyLandedCode,
  InboxThreadKind,
} from "@legion/contracts/dispatch-api";
import {
  AUTH_NO_IDENTITY,
  answerNotKept,
  DISPATCH_LOGIN_HEADER,
  ID_AMBIGUOUS,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_REPLAYED_HEADER,
  KNOWN_SESSIONS_MAX,
  NO_ROUTE_MESSAGE_PREFIX,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
  putOrDeleteReadsKey,
  REFERENCE_TARGETS_MAX,
  readAgentInterruptNoAnswerCause,
  retryNoRoute,
  type Sleep,
  sleep,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AGENT_HISTORY_PROBE_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_ASKS_HEADER,
  type DISPATCH_FILE_PICKER_UPLOAD_SOURCE,
  type DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
  DISPATCH_MESSAGE_SOURCE_HEADER,
  DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_POST_ROUTES,
  DISPATCH_UPLOAD_SOURCE_FIELD,
  DISPATCH_WEB_CAPABILITIES_HEADER,
  readGitHubSnippetMetadata,
  WEB_CAPABILITY_DOCUMENT_DELETE,
  WEB_CAPABILITY_SEND_AT_COMMIT,
  WEB_CAPABILITY_UNSUBSCRIBE_REQUEST,
} from "@legion/contracts/dispatch-api-limits";
import type {
  ArtifactReadV2,
  ArtifactV2,
  AskRewriteAnswer,
  CheckInInput,
  CommentBodyInput,
  CommentBodyV2,
  MeInbox,
} from "@legion/contracts/dispatch-api-v2";
import { everyRow, type ListPage } from "@legion/contracts/whole-list";
import {
  type BrowserRequestTiming,
  type InboxPressRoute,
  type NamedPress,
  timeInboxRead,
  timeNamedWrite,
  type WritePressRoute,
} from "../lib/browser-timings";
import { beginRead, endRead } from "../lib/read-observation";
import { commentRead, commentThreadPage } from "./comment-pages";
import type { DeleteRoute } from "./delete-routes";
import { noteDispatchTime } from "./dispatch-clock";
import { noteEndedRoute } from "./event-compatibility";
import { artifactAtAddress } from "./issue-cache";
import { everyIssue, type IssueFilters, type IssuePage, type IssuePageQuery } from "./issue-pages";
import {
  type LinkedDocument,
  type LinkedIssue,
  linkedDocument,
  linkedIssue,
} from "./linked-records";
import { setDispatchOrigins } from "./origins";
import {
  type Answer,
  type Body,
  type FormBody,
  type Json200,
  type Op,
  type PathParams,
  type PathsOf,
  type Query,
  type QueryParams,
  type RequestBody,
  repoParams,
  routeUrl,
  storedRepoParams,
} from "./paths";
import { reachable, routeOf, unreachable } from "./reachability";
import { type ReadContext, readContext, sameRead, waitForStart } from "./read-purpose";
import type { AgentCommentRow, DispatchUser, ProjectDefaultAssignee } from "./read-shapes";
import { webRequestHeaders } from "./request-context";

type IssueReferenceRoute = "/api/v1/issues/{key}/references";
export type IssueReferenceShape = Omit<Query<IssueReferenceRoute, "get">, "versions">;
export type IssueReferencePresentation =
  | IssueReferencesAnswer
  | Json200<Op<IssueReferenceRoute, "get">>;

type IssueReadV2 = Json200<Op<"/api/v2/issues/{key}", "get">>;

export type IssueCheckIn = NonNullable<IssueReadV2["check_in"]>;
export type IssueCheckInPart = { readonly check_in: IssueCheckIn | null };

const missingIssueCheckIn = "Dispatch did not send this issue's check-in. Try again.";

function checkInPart(answer: { readonly check_in?: IssueCheckIn | null }): IssueCheckInPart {
  if (answer.check_in === undefined) throw new Error(missingIssueCheckIn);
  return { check_in: answer.check_in };
}

export type FetchImplementation = (
  input: RequestInfo | URL,
  init?: RequestInit
) => Promise<Response>;

export type UploadImplementation = (
  path: string,
  init: RequestInit,
  progress: (sent?: UploadProgress) => void
) => Promise<Response>;

export interface UploadProgress {
  readonly loaded: number;
  readonly total: number;
}

const maxKeepaliveBodyBytes = 30 * 1024;
const utf8 = new TextEncoder();

let pageGoing = false;
if (typeof window !== "undefined") {
  window.addEventListener("pagehide", () => {
    pageGoing = true;
  });
  window.addEventListener("pageshow", () => {
    pageGoing = false;
  });
}

export function resetPageGoing(): void {
  pageGoing = false;
}

export type ErrorCandidate = IDCandidate | DuplicateCandidate | TargetCandidate;

interface ErrorPayload {
  code?: string;
  error?: string;
  cause?: unknown;
  state?: UserIssueState;
  candidates?: readonly ErrorCandidate[];
  changes_reason?: string;
  refusal?: string;
  issues?: readonly ParentStatusConflictIssue[] | null;
  changed?: readonly StatusChangeEntry[] | null;
  deleted_at?: string;
  deleted_by?: Actor;
  limit?: number;
}

export class ApiError extends Error {
  readonly code: string | undefined;
  readonly status: number;
  readonly state: UserIssueState | undefined;
  readonly candidates: readonly ErrorCandidate[] | undefined;
  readonly issues: readonly ParentStatusConflictIssue[] | undefined;
  readonly changed: readonly StatusChangeEntry[] | undefined;
  readonly retryAfterMs: number | undefined;
  readonly changesReason: string | undefined;
  readonly refusal: string | undefined;
  readonly deletedAt: string | undefined;
  readonly deletedBy: Actor | undefined;
  readonly limit: number | undefined;
  readonly stopNoAnswerCause: AgentInterruptNoAnswerCause | undefined;

  readonly body: Record<string, unknown>;
  readonly retryAfter: string | undefined;
  readonly beforeKey: boolean;

  constructor(
    status: number,
    payload: ErrorPayload,
    retryAfterMs?: number,
    retryAfter?: string,
    beforeKey = false
  ) {
    super(
      typeof payload.error === "string" ? payload.error : `Dispatch request failed (${status})`
    );
    this.name = "ApiError";
    this.code = payload.code;
    this.status = status;
    this.state = payload.state;
    this.candidates = payload.candidates;
    this.issues = payload.issues ?? undefined;
    this.changed = payload.changed ?? undefined;
    this.retryAfterMs = retryAfterMs;
    this.body = payload as Record<string, unknown>;
    this.retryAfter = retryAfter;
    this.beforeKey = beforeKey;
    this.changesReason = payload.changes_reason;
    this.refusal = payload.refusal;
    this.deletedAt = payload.deleted_at;
    this.deletedBy = payload.deleted_by;
    this.limit = payload.limit;
    this.stopNoAnswerCause = readAgentInterruptNoAnswerCause(payload);
  }
}

export function ambiguousItems(error: unknown): readonly IDCandidate[] | undefined {
  if (!(error instanceof ApiError) || error.code !== ID_AMBIGUOUS) {
    return undefined;
  }
  const items = error.candidates?.filter(isIDCandidate) ?? [];
  return items.length === 0 ? undefined : items;
}

function isIDCandidate(candidate: ErrorCandidate): candidate is IDCandidate {
  return "id" in candidate && "kind" in candidate;
}

export const NETWORK_ERROR_MESSAGE = "Dispatch could not be reached";

export class NetworkError extends Error {
  readonly path: string;

  constructor(path: string, cause: unknown) {
    super(NETWORK_ERROR_MESSAGE, { cause });
    this.name = "NetworkError";
    this.path = path;
  }
}

export class UnreadableAnswerError extends Error {
  readonly status: number;

  constructor(status: number, cause: unknown) {
    super(`Dispatch answered ${status} with a body that is not JSON`, { cause });
    this.name = "UnreadableAnswerError";
    this.status = status;
  }
}

export type ReferenceSourceKind = NonNullable<
  QueryParams<Op<"/api/v1/references/questions", "get">>["kind"]
>;

export const REQUEST_DEADLINE_MS = 30_000;

const readsAsks: RequestInit = { headers: [[DISPATCH_ASKS_HEADER, "1"]] };

const probesHistory: HeadersInit = [[DISPATCH_AGENT_HISTORY_PROBE_HEADER, "true"]];

const WEB_CAPABILITIES = [
  WEB_CAPABILITY_DOCUMENT_DELETE,
  WEB_CAPABILITY_SEND_AT_COMMIT,
  WEB_CAPABILITY_UNSUBSCRIBE_REQUEST,
].join(",");

export { REFERENCE_TARGETS_MAX };

export const REFERENCE_TARGETS_MAX_QUERY_CHARS = 12_000;

export function requestTimeoutMessage(deadlineMs: number): string {
  return `Dispatch did not answer within ${deadlineMs / 1000} seconds`;
}

export class RequestTimeoutError extends Error {
  readonly path: string;

  constructor(path: string, deadlineMs: number) {
    super(requestTimeoutMessage(deadlineMs));
    this.name = "RequestTimeoutError";
    this.path = path;
  }
}

export interface RequestBounds {
  readonly deadlineMs?: number | null;
}

export const WRITE_METHODS = ["DELETE", "PATCH", "POST", "PUT"] as const;

export type WriteMethod = (typeof WRITE_METHODS)[number];

export function alwaysUnderKey(method: WriteMethod): boolean {
  return method === "POST" || method === "PATCH";
}

export function goesUnderKey({ method, path }: SentRequest): boolean {
  return alwaysUnderKey(method) || putOrDeleteReadsKey(path);
}

declare const answeredWith: unique symbol;

export type AgentMessageSource = typeof DISPATCH_LIVE_VIEW_MESSAGE_SOURCE;

export interface WriteRequest<T = unknown> {
  readonly method: WriteMethod;
  readonly path: string;
  readonly body?: unknown;
  readonly ifMatch?: string;
  readonly messageSource?: AgentMessageSource;
  readonly repeatActsAgain?: true;
  readonly [answeredWith]?: T;
}

export type SentRequest = Pick<WriteRequest, "method" | "path">;

export interface WriteBounds extends RequestBounds {
  readonly key: string;
  readonly login?: string;
  readonly sent?: (request: WriteRequest) => void;
  readonly progress?: (loaded: number, total: number) => void;
}

export class AnswerNotKeptError extends Error {
  readonly code: IdempotencyLandedCode;
  readonly status: number;

  constructor(code: IdempotencyLandedCode, status: number, message: string) {
    super(message);
    this.name = "AnswerNotKeptError";
    this.code = code;
    this.status = status;
  }
}

export function isKeyInFlight(error: unknown): error is ApiError {
  return (
    error instanceof ApiError && error.status === 409 && error.code === IDEMPOTENCY_KEY_IN_FLIGHT
  );
}

export function isKeyCommitted(error: unknown): error is ApiError {
  return (
    error instanceof ApiError && error.status === 409 && error.code === IDEMPOTENCY_KEY_COMMITTED
  );
}

export function isUnauthorized(error: unknown): boolean {
  return error instanceof ApiError && error.status === 401;
}

export function isRefusal(error: unknown): boolean {
  return error instanceof ApiError && error.status >= 400 && error.status < 500;
}

export function isEventHeadUnavailable(error: unknown): boolean {
  return (
    error instanceof ApiError && error.status === 503 && error.code === "EVENT_HEAD_UNAVAILABLE"
  );
}

export function isNoIdentity(error: unknown): boolean {
  return error instanceof ApiError && error.status === 401 && error.code === AUTH_NO_IDENTITY;
}

export function isSourceNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.code === "SOURCE_NOT_FOUND";
}

export function isArtifactNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.code === "ARTIFACT_NOT_FOUND";
}

export function isDocumentRemoved(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 404 &&
    (error.code === "ARTIFACT_TEXT_NOT_FOUND" || error.code === "ARTIFACT_NOT_FOUND")
  );
}

export function isArtifactDeleted(error: unknown): boolean {
  return error instanceof ApiError && error.status === 410 && error.code === "ARTIFACT_DELETED";
}

export function isFollowerNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.code === "FOLLOWER_NOT_FOUND";
}

export async function removedEvenIfGone(
  removal: Promise<unknown>,
  gone: (error: unknown) => boolean
): Promise<void> {
  try {
    await removal;
  } catch (error) {
    if (!gone(error)) throw error;
  }
}

export function isCredentialFeatureOff(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.code === "FEATURE_OFF";
}

export function isDocumentSchemaError(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === "DOC_SCHEMA";
}

export function isAnchorMissing(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === "ANCHOR_MISSING";
}

export function isPreconditionFailed(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 409 && error.code === "PRECONDITION_FAILED";
}

export function isCapExceeded(error: unknown): error is ApiError {
  return error instanceof ApiError && error.code === "CAP_EXCEEDED";
}

export function isSpecFormRefusal(error: unknown): error is ApiError {
  return error instanceof ApiError && error.code === "SPEC_FORM";
}

export function isReviewVersionMoved(error: unknown): error is ApiError {
  return error instanceof ApiError && error.code === "REVIEW_VERSION_MOVED";
}

export function isDecisionBlockInBody(error: unknown): error is ApiError {
  return error instanceof ApiError && error.code === "DECISION_BLOCK_IN_BODY";
}

export function isDocumentLoads(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === "DOCUMENT_LOADS";
}

export function isDocumentLive(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === "DOCUMENT_LIVE";
}

export function isDocumentUnloadable(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === "DOCUMENT_UNLOADABLE";
}

export function isReferencesTimeout(error: unknown): boolean {
  return error instanceof ApiError && error.status === 503 && error.code === "REFERENCES_TIMEOUT";
}

export function isMapTooLarge(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 422 && error.code === "MAP_TOO_LARGE";
}

export function isSearchTimeout(error: unknown): boolean {
  return error instanceof ApiError && error.status === 503 && error.code === "SEARCH_TIMEOUT";
}

export function isFinalGitHubProxyError(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    ((error.status === 404 && error.code === "GITHUB_APP_NOT_INSTALLED") ||
      (error.status === 503 && error.code === "GITHUB_TOKEN_UNAVAILABLE"))
  );
}

export function isDocumentNewerContent(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === "DOC_NEWER_CONTENT";
}

export function isNoRoute(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 404 &&
    (error.code === "NOT_FOUND" || error.code === "NO_ROUTE") &&
    error.message.startsWith(NO_ROUTE_MESSAGE_PREFIX)
  );
}

type IssuePageAnswer = Omit<IssuePage, "total"> & { readonly total: number | null };

function issuePage(answer: IssuePageAnswer | readonly unknown[]): IssuePage {
  if ("length" in answer) throw notOfferedYetError();
  const { total } = answer;
  if (total === null) throw new Error("The issue list did not report a total.");
  return { ...answer, total };
}

export function notOfferedYetError(): ApiError {
  return new ApiError(404, { code: "NOT_FOUND", error: NO_ROUTE_ROLLING_RELEASE_MESSAGE });
}

export function isNotOfferedYet(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 404 &&
    error.code === "NOT_FOUND" &&
    error.message === NO_ROUTE_ROLLING_RELEASE_MESSAGE
  );
}

type ThreadPageQuery<P extends PathsOf<"get">> = Omit<Query<P, "get">, "order">;

type AskThreadPageWithThreads = Omit<AskThreadPage, "threads"> & {
  threads: (AskThreadRow & IssueAskThreadRow)[] | null;
};

export const AGENT_LIST_REFILLING = "The agent list is refilling. Try again in a moment.";

export function isAgentListRefilling(error: unknown): boolean {
  return error instanceof ApiError && error.status === 503 && error.code === "ENVOY_REFILLING";
}

export function isListenerUnreachable(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    (error.status === 502 || (error.status === 503 && error.code === "ENVOY_UNAVAILABLE"))
  );
}

export function isAgentHistoryNoAnswer(error: unknown): boolean {
  return (
    error instanceof ApiError && error.status === 409 && error.code === "AGENT_HISTORY_NO_ANSWER"
  );
}

export function isReadRefusal(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status >= 400 &&
    error.status < 500 &&
    error.status !== 408 &&
    error.status !== 429
  );
}

export function canReadAgain(error: unknown): boolean {
  return (
    !isReadRefusal(error) ||
    isUnauthorized(error) ||
    isNotOfferedYet(error) ||
    isAgentHistoryNoAnswer(error)
  );
}

export function errorWorthRetry(errors: readonly unknown[]): unknown {
  return errors.find(canReadAgain) ?? errors[0];
}

export function isMissingOrForbidden(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 403 || error.status === 404);
}

export function isInvalidQuery(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 400 && error.code === "INVALID_QUERY";
}

export function isRetryableQueryError(error: unknown): boolean {
  return (
    !(error instanceof ApiError && error.status === 410) &&
    !isUnauthorized(error) &&
    !isSourceNotFound(error) &&
    !isCredentialFeatureOff(error) &&
    !isArtifactDeleted(error) &&
    !isDocumentSchemaError(error) &&
    !isDocumentUnloadable(error) &&
    !isReferencesTimeout(error) &&
    !isSearchTimeout(error) &&
    !isMapTooLarge(error) &&
    !isFinalGitHubProxyError(error) &&
    !isAgentHistoryNoAnswer(error)
  );
}

const BUSY_CODES: ReadonlySet<string> = new Set([
  "DATABASE_BUSY",
  "REQUEST_BODIES_BUSY",
  "REQUEST_TIMEOUT",
]);
const ENDED_ROUTE_CODES: ReadonlySet<string> = new Set(["API_V1_ENDED", "API_ROUTE_ENDED"]);

export function busyRetryAfterMs(error: unknown): number | undefined {
  if (!(error instanceof ApiError) || error.status !== 503) return undefined;
  return error.code !== undefined && BUSY_CODES.has(error.code) ? error.retryAfterMs : undefined;
}

export function apiErrorMessage(error: unknown, fallback: string): string {
  return error instanceof ApiError || error instanceof RequestTimeoutError
    ? error.message
    : fallback;
}

export function apiErrorCodeIn(error: unknown, codes: ReadonlySet<string>): error is ApiError {
  return error instanceof ApiError && error.code !== undefined && codes.has(error.code);
}

type IssueOrProject = { issue: string } | { project: string };

type ArtifactFilters = Query<"/api/v2/projects/{key}/artifacts", "get">;

export type ArtifactOwner = IssueOrProject | { session: string };

export type CreateArtifactReviewInput = Body<
  "/api/v1/artifacts/{id}/versions/{number}/reviews",
  "post"
> & { readonly version: number };

export type DeclineAskInput = Body<"/api/v1/asks/{id}/decline", "post">;

type WriteVerb = Lowercase<WriteMethod>;

type WriteRoute<M extends WriteVerb> = PathsOf<M> & ("delete" extends M ? DeleteRoute : unknown);

export function writeRequest<M extends WriteVerb, P extends WriteRoute<M>>(
  verb: M,
  pattern: P,
  params: PathParams<Op<P, M>>,
  body?: RequestBody<Op<P, M>> | FormBody<Op<P, M>>
): WriteRequest<Answer<Op<P, M>>> {
  return {
    ...(body === undefined ? {} : { body }),
    method: verb.toUpperCase() as WriteMethod,
    path: routeUrl(pattern, params),
  };
}

export function issuePatchRequest(key: string, input: Body<"/api/v1/issues/{key}", "patch">) {
  return writeRequest("patch", "/api/v1/issues/{key}", { key }, input);
}

export function priorityPatchRequest(id: string, input: Body<"/api/v2/priorities/{id}", "patch">) {
  return writeRequest("patch", "/api/v2/priorities/{id}", { id }, input);
}

export function statusChangeRequest(
  key: string,
  input: Body<"/api/v1/issues/{key}/status-change", "post">
) {
  return writeRequest("post", "/api/v1/issues/{key}/status-change", { key }, input);
}

export function directPostRequest(
  sessionID: string,
  input: Body<typeof DISPATCH_TIMING_POST_ROUTES.live, "post">,
  messageSource?: AgentMessageSource
) {
  return {
    ...writeRequest("post", DISPATCH_TIMING_POST_ROUTES.live, { session_id: sessionID }, input),
    messageSource,
  };
}

export function agentMessageRequest(
  sessionID: string,
  input: Body<"/api/v1/agents/{session_id}/messages", "post">,
  messageSource?: AgentMessageSource
) {
  return {
    ...writeRequest(
      "post",
      "/api/v1/agents/{session_id}/messages",
      { session_id: sessionID },
      input
    ),
    messageSource,
  };
}

export function issueMessageRequest(
  key: string,
  input: Body<"/api/v1/issues/{key}/messages", "post">
) {
  return writeRequest("post", "/api/v1/issues/{key}/messages", { key }, input);
}

export function isMessageRouteRequest(request: Pick<WriteRequest, "method" | "path">): boolean {
  return (
    request.method === "POST" && /^\/api\/v1\/(agents|issues)\/[^/]+\/messages$/.test(request.path)
  );
}
export function interruptRequest(
  sessionID: string,
  input: Body<"/api/v2/agents/{session_id}/interrupts", "post">
) {
  return writeRequest(
    "post",
    "/api/v2/agents/{session_id}/interrupts",
    { session_id: sessionID },
    input
  );
}

export function answerAskRequest(id: string, input: Body<"/api/v1/asks/{id}/answer", "post">) {
  return writeRequest("post", "/api/v1/asks/{id}/answer", { id }, input);
}

export function declineAskRequest(id: string, input: DeclineAskInput) {
  return writeRequest("post", "/api/v1/asks/{id}/decline", { id }, input);
}

export function createArtifactReviewRequest(
  id: string,
  { version, ...input }: CreateArtifactReviewInput
) {
  const path = "/api/v1/artifacts/{id}/versions/{number}/reviews";
  return writeRequest("post", path, { id, number: String(version) }, input);
}

export function createCommentRequest(
  key: string,
  input: Body<"/api/v1/issues/{key}/comments", "post">
) {
  return writeRequest("post", "/api/v1/issues/{key}/comments", { key }, input);
}

export function createArtifactCommentRequest(
  id: string,
  input: Body<"/api/v1/artifacts/{id}/comments", "post">
) {
  return writeRequest("post", "/api/v1/artifacts/{id}/comments", { id }, input);
}

export function askHandOnRequest(id: string, askedOf: string) {
  return {
    ...writeRequest("put", "/api/v1/asks/{id}/asked-of", { id }, { asked_of: askedOf }),
    repeatActsAgain: true as const,
  };
}

export function claimReleaseRequest(key: string) {
  return {
    ...writeRequest("delete", "/api/v1/issues/{key}/claim", { key }),
    repeatActsAgain: true as const,
  };
}

export function projectAccessRequest(
  key: string,
  input: Body<"/api/v2/projects/{key}/access", "put">
) {
  return writeRequest("put", "/api/v2/projects/{key}/access", { key }, input);
}

export function projectAccessPersonRequest(key: string, email: string, listed: boolean) {
  const path = "/api/v2/projects/{key}/access/persons/{email}";
  return writeRequest(listed ? "put" : "delete", path, { key, email });
}

const marksPrefix = "/api/v2/me/marks/";

export function threadMuteRequest(threadId: string, version: number) {
  return writeRequest(
    "patch",
    `${marksPrefix}{kind}/{id}`,
    { id: threadId, kind: "thread" },
    { muted: true, version }
  );
}

export function isThreadMute(request: { readonly body?: unknown; readonly path: string }): boolean {
  const { body } = request;
  return (
    request.path.startsWith(`${marksPrefix}thread/`) &&
    typeof body === "object" &&
    body !== null &&
    "muted" in body &&
    body.muted === true
  );
}

export function askSnoozeRequest(id: string, snoozedUntil: string | null) {
  return writeRequest(
    "patch",
    `${marksPrefix}{kind}/{id}`,
    { id, kind: "ask" },
    { snoozed_until: snoozedUntil }
  );
}

export function agreementRequest(askId: string, input: Body<"/api/v1/asks/{id}/agreement", "put">) {
  return writeRequest("put", "/api/v1/asks/{id}/agreement", { id: askId }, input);
}

export function unsubscribeIssueRequest(key: string, sessionId: string): WriteRequest<void> {
  return writeRequest("delete", "/api/v2/issues/{key}/subscribers/{session_id}", {
    key,
    session_id: sessionId,
  });
}

export function unsubscribeArtifactRequest(id: string, sessionId: string): WriteRequest<void> {
  return writeRequest("delete", "/api/v2/artifacts/{id}/subscribers/{session_id}", {
    id,
    session_id: sessionId,
  });
}

export function revokeMachineLoginRequest(credentialId: string): WriteRequest<void> {
  return writeRequest("delete", "/api/v2/machine-logins/{id}", {
    id: credentialId,
  }) as WriteRequest<void>;
}

export function revokeSignInRequest(signInId: string): WriteRequest<void> {
  return writeRequest("delete", "/api/v2/me/signins/{id}", {
    id: signInId,
  }) as WriteRequest<void>;
}

export function revokeCredentialGrantRequest(grantId: string): WriteRequest<void> {
  return writeRequest("delete", "/api/v2/credential-grants/{id}", {
    id: grantId,
  }) as WriteRequest<void>;
}

function credentialRequestStateRequest(
  recordId: string,
  body: Body<"/api/v2/credential-requests/{id}/state", "put">
) {
  return writeRequest("put", "/api/v2/credential-requests/{id}/state", { id: recordId }, body);
}

export function credentialDenialRequest(
  recordId: string,
  { code }: { readonly code: string }
): WriteRequest<RecordResponse> {
  return credentialRequestStateRequest(recordId, {
    code,
    state: "denied",
  }) as WriteRequest<RecordResponse>;
}

export function credentialDismissalRequest(recordId: string): WriteRequest<void> {
  return credentialRequestStateRequest(recordId, { state: "dismissed" }) as WriteRequest<void>;
}

export function askFollowerRequest(id: string, sessionId: string): WriteRequest<void> {
  return writeRequest("delete", "/api/v2/asks/{id}/followers/{session_id}", {
    id,
    session_id: sessionId,
  }) as WriteRequest<void>;
}

export function deleteCommentRequest(id: string) {
  return writeRequest("delete", "/api/v2/comments/{id}", { id }, {});
}

export function threadReadRequest(threadId: string, readThrough: string) {
  return writeRequest(
    "put",
    "/api/v1/me/threads/{id}/read",
    { id: threadId },
    { read_through: readThrough }
  );
}

export function markInboxReadRequest(body: Body<"/api/v1/me/inbox/read", "post">) {
  return writeRequest("post", "/api/v1/me/inbox/read", {}, body);
}

export function inboxDismissRequest(body: Body<"/api/v1/me/inbox/dismiss", "post">) {
  return writeRequest("post", "/api/v1/me/inbox/dismiss", {}, body);
}

export function markInboxReadByTypeRequest(body: Body<"/api/v1/me/inbox/read-by-type", "post">) {
  return writeRequest("post", "/api/v1/me/inbox/read-by-type", {}, body);
}

export function inboxDismissByTypeRequest(body: Body<"/api/v1/me/inbox/dismiss-by-type", "post">) {
  return writeRequest("post", "/api/v1/me/inbox/dismiss-by-type", {}, body);
}

export function documentReadRequest(id: string, version: number) {
  return writeRequest("put", "/api/v1/me/documents/{id}/read", { id }, { version });
}

export function issueStateRequest(
  key: string,
  input: Body<"/api/v1/me/issues/{key}/state", "put">
) {
  return writeRequest("put", "/api/v1/me/issues/{key}/state", { key }, input);
}

export function agentStateRequest(
  sessionID: string,
  input: Body<"/api/v1/me/agents/{session_id}/state", "put">
) {
  return writeRequest(
    "put",
    "/api/v1/me/agents/{session_id}/state",
    { session_id: sessionID },
    input
  );
}

export function commentBodyRequest(
  id: string,
  input: CommentBodyInput,
  etag: string
): WriteRequest<CommentBodyV2> {
  return {
    body: input,
    ifMatch: etag,
    method: "PUT",
    path: routeUrl("/api/v2/comments/{id}/body", { id }),
  };
}

function isWholeBlock(block: NonNullable<ArtifactV2["blocks"]>[number]): block is ArtifactBlock {
  return block.id !== undefined && block.token !== undefined && block.references !== undefined;
}

function blocksOf({ blocks }: ArtifactV2): ArtifactBlock[] {
  if (blocks === undefined) throw new Error("the document answered no blocks");
  if (!blocks.every(isWholeBlock)) {
    throw new Error("the document answered a block without its id, token or references");
  }
  return blocks;
}

function textOf(document: ArtifactV2): ArtifactText {
  const { asks, delete_count, markdown, markdown_tree, token, unsettled, version } = document;
  if (markdown === undefined || token === undefined || unsettled === null) {
    throw new Error("the document answered no text");
  }
  return {
    asks,
    delete_count,
    markdown,
    markdown_tree,
    token,
    unsettled,
    version: version ?? null,
  };
}

function textWithBlocks(document: ArtifactV2): ArtifactText {
  return { ...textOf(document), blocks: blocksOf(document) };
}

function documentAt(
  rows: readonly ArtifactV2[],
  address: string,
  owner: IssueOrProject
): ArtifactV2 {
  const document = artifactAtAddress(rows, address);
  if (document === undefined) {
    const key = "issue" in owner ? owner.issue : owner.project;
    const named = rows.map(({ name, slug }) => `${slug} (${name})`).join(", ");
    throw rows.length === 0
      ? new ApiError(404, {
          code: "ARTIFACT_NOT_FOUND",
          error: `No document ${address} on ${key}.`,
        })
      : new ApiError(400, {
          code: "ARTIFACT_REFERENCE_AMBIGUOUS",
          error: `"${address}" names ${rows.length} documents on ${key}; use a slug: ${named}`,
        });
  }
  const { deleted_at, deleted_by, name } = document;
  if (deleted_at !== undefined) {
    throw new ApiError(410, {
      code: "ARTIFACT_DELETED",
      deleted_at,
      deleted_by,
      error: `${name} was deleted.`,
    });
  }
  return document;
}

function versionContent(document: ArtifactReadV2): ArtifactVersionContent {
  const { markdown, markdown_tree, selected_version: version } = document;
  if (version === undefined) throw new Error("the document answered no selected version");
  return markdown === undefined ? version : { ...version, markdown, markdown_tree };
}

async function versionBytes(response: Response, version: number): Promise<ArtifactVersionBlob> {
  const mime = response.headers.get("Content-Type") ?? "application/octet-stream";
  return { blob: await response.blob(), mime, version };
}

type BrowserArtifactUploadInput = CreateArtifactInput &
  (
    | { readonly file: Blob; readonly uploadSource?: typeof DISPATCH_FILE_PICKER_UPLOAD_SOURCE }
    | { readonly file?: undefined; readonly uploadSource?: never }
  );

function artifactUploadBody(
  input: BrowserArtifactUploadInput
): Body<"/api/v1/issues/{key}/artifacts", "post"> | FormData {
  if (input.file === undefined) {
    return {
      actor: input.actor,
      content: input.content,
      delete_count: input.delete_count,
      name: input.name,
      precondition: input.precondition,
      summary: input.summary,
    };
  }
  const form = new FormData();
  form.set("name", input.name);
  if (input.summary !== undefined) {
    form.set("summary", input.summary);
  }
  if (input.precondition !== undefined) {
    form.set("precondition", JSON.stringify(input.precondition));
  }
  if (input.delete_count !== undefined) {
    form.set("delete_count", String(input.delete_count));
  }
  if (input.actor !== undefined) {
    form.set("actor", JSON.stringify(input.actor));
  }
  if (input.uploadSource !== undefined) {
    form.set(DISPATCH_UPLOAD_SOURCE_FIELD, input.uploadSource);
  }
  form.set("file", input.file);
  return form;
}

export function retryAfterDelayMs(value: string | null | undefined): number | undefined {
  const retryAfter = value?.trim();
  return retryAfter !== undefined && /^\d+$/.test(retryAfter)
    ? Number(retryAfter) * 1_000
    : undefined;
}

type ReferenceReadsPage = Json200<Op<"/api/v2/reference-reads", "get">>;

type ReferenceReadMember = NonNullable<ReferenceReadsPage["items"]>[number];

function retryAfterMs(response: Response): number | undefined {
  return retryAfterDelayMs(response.headers.get("Retry-After"));
}

async function errorFrom(response: Response): Promise<ApiError> {
  const payload = (await response.json().catch(() => ({}))) as ErrorPayload;
  const retryAfter = response.headers.get("Retry-After")?.trim();
  return new ApiError(
    response.status,
    payload,
    retryAfterMs(response),
    retryAfter === "" ? undefined : retryAfter,
    !response.headers.has(IDEMPOTENCY_KEY_HEADER)
  );
}

export const LIST_KEPT_CHANGING = "This list kept changing while it was read. Try again.";

const REFERENCE_READS_IN_FLIGHT = 6;

const AGENT_CONVERSATION_PAGE = 200;

const NULL_BODY_STATUSES: ReadonlySet<number> = new Set([101, 204, 205, 304]);

function headersOf(xhr: XMLHttpRequest): Headers {
  const headers = new Headers();
  for (const line of xhr
    .getAllResponseHeaders()
    .trim()
    .split(/[\r\n]+/u)) {
    const colon = line.indexOf(":");
    if (colon > 0) headers.append(line.slice(0, colon).trim(), line.slice(colon + 1).trim());
  }
  return headers;
}

export function xhrUpload(
  makeXhr: () => XMLHttpRequest = () => new XMLHttpRequest()
): UploadImplementation {
  return (path, init, progress) => {
    const { promise, reject, resolve } = Promise.withResolvers<Response>();
    const xhr = makeXhr();
    const signal = init.signal ?? undefined;
    const aborted = () => xhr.abort();
    xhr.open(init.method ?? "POST", path);
    xhr.withCredentials = init.credentials === "include";
    for (const [name, value] of new Headers(init.headers)) xhr.setRequestHeader(name, value);
    xhr.upload.onprogress = (event) =>
      progress(
        event?.lengthComputable === true ? { loaded: event.loaded, total: event.total } : undefined
      );
    xhr.onprogress = () => progress();
    xhr.onreadystatechange = () => {
      if (xhr.readyState === xhr.HEADERS_RECEIVED) progress();
    };
    xhr.onload = () => {
      signal?.removeEventListener("abort", aborted);
      resolve(
        new Response(NULL_BODY_STATUSES.has(xhr.status) ? null : xhr.responseText, {
          headers: headersOf(xhr),
          status: xhr.status,
          statusText: xhr.statusText,
        })
      );
    };
    xhr.onerror = () => {
      signal?.removeEventListener("abort", aborted);
      reject(new TypeError("Failed to upload"));
    };
    xhr.onabort = () => reject(signal?.reason ?? new DOMException("Aborted", "AbortError"));
    if (signal?.aborted === true) {
      reject(signal.reason);
      return promise;
    }
    signal?.addEventListener("abort", aborted, { once: true });
    xhr.send(init.body as XMLHttpRequestBodyInit | null | undefined);
    return promise;
  };
}

function uploadFor(
  init: RequestInit,
  upload: UploadImplementation | undefined
): UploadImplementation | undefined {
  return init.body instanceof FormData ? upload : undefined;
}

const BODY_BYTES_PER_TASK = 512 * 1024;

function yieldBodyTask(page: Document | undefined): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  const timer = window.setTimeout(resume, 0);
  function resume() {
    window.clearTimeout(timer);
    page?.removeEventListener("visibilitychange", onVisibility);
    resolve();
  }
  function onVisibility() {
    if (page?.visibilityState === "hidden") resume();
  }
  page?.addEventListener("visibilitychange", onVisibility);
  return promise;
}

function watchBody(
  response: Response,
  ended: (bytes: number) => void,
  arrived?: () => void,
  quiet?: () => void,
  signal?: AbortSignal | null
): Response {
  const body = response.body;
  if (body === null || NULL_BODY_STATUSES.has(response.status)) {
    ended(0);
    return response;
  }
  const pieces = body.getReader();
  let cancelled = false;
  let bytes = 0;
  let bytesThisTask = 0;
  let remaining: Uint8Array | undefined;
  const watched = new ReadableStream<Uint8Array>(
    {
      async pull(toReader) {
        try {
          signal?.throwIfAborted();
          const page = globalThis.document;
          if (bytesThisTask >= BODY_BYTES_PER_TASK) {
            if (page?.visibilityState !== "hidden") {
              await yieldBodyTask(page);
              if (cancelled) return;
              signal?.throwIfAborted();
            }
            bytesThisTask = 0;
          }
          let value = remaining;
          if (value === undefined) {
            if (quiet !== undefined) arrived?.();
            const piece = await pieces.read();
            if (cancelled) return;
            if (piece.done) {
              ended(bytes);
              toReader.close();
              return;
            }
            value = piece.value;
            bytes += value.byteLength;
            if (quiet === undefined) arrived?.();
          }
          const canPaint = page?.visibilityState !== "hidden";
          const room = canPaint ? BODY_BYTES_PER_TASK - bytesThisTask : Number.POSITIVE_INFINITY;
          if (value.byteLength > room) {
            remaining = value.subarray(room);
            value = value.subarray(0, room);
          } else {
            remaining = undefined;
          }
          bytesThisTask = canPaint ? bytesThisTask + value.byteLength : 0;
          toReader.enqueue(value);
        } catch (error) {
          remaining = undefined;
          ended(bytes);
          throw error;
        } finally {
          quiet?.();
        }
      },
      cancel(reason) {
        cancelled = true;
        remaining = undefined;
        ended(bytes);
        quiet?.();
        return pieces.cancel(reason);
      },
    },
    quiet === undefined ? undefined : { highWaterMark: 0 }
  );
  return new Response(watched, {
    headers: response.headers,
    status: response.status,
    statusText: response.statusText,
  });
}

export function statesOfList(
  agents: readonly Agent[],
  sessions: readonly string[],
  roles: readonly string[]
): AgentStateRow[] {
  const ids = new Set(sessions);
  const named = new Set(roles);
  return agents
    .filter(
      (agent) => ids.has(agent.session_id) || (agent.roles ?? []).some((role) => named.has(role))
    )
    .sort((left, right) =>
      left.session_id < right.session_id ? -1 : left.session_id > right.session_id ? 1 : 0
    )
    .map((agent) => {
      const unresponsive = agent.state === "unresponsive";
      return {
        capabilities: agent.capabilities,
        dir: agent.dir,
        ...(agent.from_record === undefined ? {} : { from_record: agent.from_record }),
        ...(agent.held_messages === undefined ? {} : { held_messages: agent.held_messages }),
        host: agent.host,
        last_seen: unresponsive ? agent.last_seen : null,
        machine_id: agent.machine_id,
        ...(agent.machine_label === undefined ? {} : { machine_label: agent.machine_label }),
        roles: agent.roles,
        session_id: agent.session_id,
        state: unresponsive ? "unresponsive" : "live",
        title: agent.title,
      };
    });
}

export interface MyInboxRead {
  readonly answer: MeInbox;
  readonly asOf: string;
}

function everyListRow<Row>(
  readPage: (page: { limit: number; offset: number }) => Promise<ListPage<Row>>,
  keyOf: (row: Row) => string
): Promise<Row[]> {
  const same = sameRead();
  return everyRow((page) => same(() => readPage(page)), keyOf, LIST_KEPT_CHANGING);
}

const COUNTED_AHEAD_BYTES = 1024 * 1024;

const UNMEASURED_BYTES_PER_MS = (64 * 1024) / 1_000;

const LAST_PART_WAIT_MAX_MS = 4 * 60_000;

function lastPartWaitMs(bytes: number, handedOverInMs: number): number {
  const bytesPerMs =
    bytes < 2 * COUNTED_AHEAD_BYTES
      ? UNMEASURED_BYTES_PER_MS
      : (bytes - COUNTED_AHEAD_BYTES) / handedOverInMs;
  const twice = (2 * Math.min(bytes, COUNTED_AHEAD_BYTES)) / bytesPerMs;
  return Math.ceil(twice / 1_000) * 1_000;
}

function uploadSilence(limit: number, waitedBefore: number | undefined) {
  let sentFrom = performance.now();
  let lastPartWait: number | undefined;
  let heardAt: number | undefined;
  return {
    moved(part: UploadProgress | undefined): boolean {
      const now = performance.now();
      if (part === undefined) sentFrom = now;
      if (part === undefined || part.loaded < part.total) {
        lastPartWait = undefined;
        heardAt = undefined;
        return true;
      }
      if (lastPartWait !== undefined) return false;
      lastPartWait = Math.min(
        Math.max(limit, lastPartWaitMs(part.total, now - sentFrom), 2 * (waitedBefore ?? 0)),
        LAST_PART_WAIT_MAX_MS
      );
      return true;
    },
    heard() {
      if (lastPartWait !== undefined) heardAt ??= performance.now();
    },
    lastPartWait: () => lastPartWait,
    endsAt(movedAt: number): number {
      if (lastPartWait === undefined) return movedAt + limit;
      if (heardAt === undefined) return movedAt + lastPartWait;
      return Math.max(movedAt, heardAt) + limit;
    },
  };
}

export interface SubscriberList {
  readonly rows: readonly Subscriber[];
}

const NO_SUBSCRIBERS: readonly Subscriber[] = [];

export function subscribersIn(list: SubscriberList | undefined): readonly Subscriber[] {
  return list?.rows ?? NO_SUBSCRIBERS;
}

async function everySubscriber(
  readPage: (query: {
    limit: number;
    offset: number;
    sort: "session_id";
  }) => Promise<ListPage<Subscriber>>
): Promise<SubscriberList> {
  const rows = await everyListRow(
    (page) => readPage({ ...page, sort: "session_id" }),
    (row) => row.session_id
  );
  return {
    rows: rows.sort(
      (left, right) =>
        right.last_seen - left.last_seen || (left.session_id < right.session_id ? -1 : 1)
    ),
  };
}

export class DispatchApiClient {
  constructor(
    private readonly fetchImpl: FetchImplementation,
    private readonly upload?: UploadImplementation,
    private readonly wait: Sleep = sleep
  ) {}

  #statesRouteAbsent = false;

  readonly #lastPartWaits = new Map<string, number>();

  private async exchange<T>(
    path: string,
    init: RequestInit,
    deadlineMs: number | null | undefined,
    read: (response: Response) => Promise<T>,
    timing?: BrowserRequestTiming,
    uploaded?: (loaded: number, total: number) => void,
    bodyRead: "exchange" | "caller" = "exchange",
    trees = true
  ): Promise<T> {
    const reads = (init.method ?? "GET").toUpperCase() === "GET";
    const context = reads ? readContext() : undefined;
    const limit = deadlineMs !== undefined ? deadlineMs : reads ? REQUEST_DEADLINE_MS : null;
    const readAnswer =
      timing === undefined
        ? read
        : async (response: Response) => {
            const result = await read(response);
            timing.answered(response, result);
            return result;
          };
    if (limit === null) {
      try {
        return await readAnswer(
          await this.answered(path, init, context, undefined, timing, uploaded, undefined, trees)
        );
      } catch (error) {
        timing?.failed();
        throw error;
      }
    }
    const key =
      uploadFor(init, this.upload) === undefined
        ? null
        : new Headers(init.headers).get(IDEMPOTENCY_KEY_HEADER);
    const silence = key === null ? undefined : uploadSilence(limit, this.#lastPartWaits.get(key));
    const deadline = new AbortController();
    let timer = setTimeout(() => deadline.abort(), limit);
    const caller = init.signal ?? undefined;
    const quiet = () => clearTimeout(timer);
    let movedAt = performance.now();
    const endsAt = () => silence?.endsAt(movedAt) ?? movedAt + limit;
    const watch = () => {
      quiet();
      if (!deadline.signal.aborted && caller?.aborted !== true) {
        timer = setTimeout(() => deadline.abort(), Math.max(0, endsAt() - performance.now()));
      }
    };
    const moved = (at = performance.now()) => {
      if (at < movedAt) return;
      movedAt = at;
      watch();
    };
    const signal =
      caller === undefined ? deadline.signal : AbortSignal.any([caller, deadline.signal]);
    const asking =
      key === null
        ? undefined
        : this.askReceived(
            key,
            limit,
            signal,
            () => movedAt,
            moved,
            () => {
              silence?.heard();
              watch();
            }
          );
    try {
      const result = await readAnswer(
        await this.answered(
          path,
          { ...init, signal },
          context,
          {
            moved: (part) => {
              if (silence === undefined || silence.moved(part)) moved();
            },
            quiet,
          },
          timing,
          uploaded,
          bodyRead === "caller" ? quiet : undefined,
          trees
        )
      );
      if (key !== null) this.#lastPartWaits.delete(key);
      return result;
    } catch (error) {
      timing?.failed();
      if (deadline.signal.aborted && !(error instanceof ApiError) && caller?.aborted !== true) {
        unreachable(routeOf(init.method, path));
        const lastPartWait = silence?.lastPartWait();
        if (key !== null && lastPartWait !== undefined) this.#lastPartWaits.set(key, lastPartWait);
        throw new RequestTimeoutError(
          path,
          lastPartWait === undefined ? limit : Math.round((endsAt() - movedAt) / 1_000) * 1_000
        );
      }
      throw error;
    } finally {
      quiet();
      asking?.abort();
    }
  }

  private askReceived(
    key: string,
    limit: number,
    request: AbortSignal,
    movedAt: () => number,
    moved: (at: number) => void,
    heard: () => void
  ): AbortController {
    const stop = new AbortController();
    const asking = AbortSignal.any([request, stop.signal]);
    const everyMs = limit / 4;
    const path = routeUrl("/api/v2/request-keys/{key}/received", { key });
    void (async () => {
      let earlier: { readonly received: number; readonly at: number } | undefined;
      let nextAt = performance.now() + everyMs;
      for (;;) {
        try {
          await sleep(Math.max(0, nextAt - performance.now()), asking);
        } catch {
          return;
        }
        nextAt = Math.max(nextAt, movedAt() + everyMs);
        const at = performance.now();
        if (at < nextAt) continue;
        nextAt = at + everyMs;
        let received: number | undefined;
        let answered = false;
        try {
          const response = await this.fetchImpl(path, {
            credentials: "same-origin",
            headers: { Accept: "application/json", ...webRequestHeaders("write") },
            signal: AbortSignal.any([asking, AbortSignal.timeout(everyMs)]),
          });
          answered = true;
          if (response.ok) {
            const answer: Json200<Op<"/api/v2/request-keys/{key}/received", "get">> =
              await response.json();
            received = answer.received;
          }
        } catch {
          received = undefined;
        }
        if (asking.aborted) return;
        if (answered) heard();
        if (received === undefined) continue;
        if (earlier !== undefined && received > earlier.received) moved(earlier.at);
        earlier = { received, at };
      }
    })();
    return stop;
  }

  private answered(
    path: string,
    init: RequestInit,
    context: ReadContext | undefined,
    deadline?: {
      readonly moved: (part?: UploadProgress) => void;
      readonly quiet: () => void;
    },
    timing?: BrowserRequestTiming,
    uploaded?: (loaded: number, total: number) => void,
    quiet?: () => void,
    trees = true
  ): Promise<Response> {
    const sent = {
      credentials: "same-origin",
      ...init,
      headers: [
        ...new Headers(init.headers),
        ...(trees ? [["Dispatch-Trees", "1"] as [string, string]] : []),
        [DISPATCH_WEB_CAPABILITIES_HEADER, WEB_CAPABILITIES],
      ] as [string, string][],
    } satisfies RequestInit;
    const arrived = deadline?.moved;
    const progress = (part?: UploadProgress) => {
      arrived?.(part);
      if (part !== undefined) uploaded?.(part.loaded, part.total);
    };
    const attempt = async (): Promise<Response> => {
      const start = context === undefined ? undefined : waitForStart(context, init.signal);
      if (start !== undefined) {
        deadline?.quiet();
        await start;
        deadline?.moved();
      }
      let answer: Response;
      const observed = beginRead(path);
      try {
        const header = timing?.attempt();
        const page = Object.entries(webRequestHeaders(context?.purpose ?? "write"));
        const outgoing: RequestInit = {
          ...sent,
          headers: [...sent.headers, ...page, ...(header === undefined ? [] : [header])],
        };
        const upload = uploadFor(outgoing, this.upload);
        // arch: sends id=web-dispatch-frontdoor in="Dispatch web page" to="Other outside services" via="HTTP or HTTPS, and ws or wss" crosses="Browser page requests, API requests, and socket upgrades" direction="two-way" when="listener or publicOrigin"
        answer =
          upload === undefined
            ? await this.fetchImpl(path, outgoing)
            : await upload(path, outgoing, progress);
      } catch (error) {
        endRead(observed, 0);
        if (init.signal?.aborted === true) throw error;
        unreachable(routeOf(init.method, path));
        throw new NetworkError(path, error);
      }
      timing?.received(answer);
      if (answer.status < 500) reachable("answer", routeOf(init.method, path));
      arrived?.();
      const response = watchBody(
        answer,
        (bytes) => endRead(observed, bytes),
        arrived,
        answer.ok ? quiet : undefined,
        init.signal
      );
      if (!response.ok) {
        const refusal = await errorFrom(response);
        if (refusal.status === 410 && apiErrorCodeIn(refusal, ENDED_ROUTE_CODES)) noteEndedRoute();
        throw refusal;
      }
      return response;
    };
    return retryNoRoute(attempt, isNoRoute, {
      exhausted: notOfferedYetError,
      signal: init.signal,
      sleep: this.wait,
    });
  }

  private response(
    path: string,
    init: RequestInit = {},
    deadlineMs?: number | null
  ): Promise<Response> {
    return this.exchange(
      path,
      init,
      deadlineMs,
      async (response) => response,
      undefined,
      undefined,
      "caller"
    );
  }

  eventStream(
    path: string,
    signal: AbortSignal | undefined,
    lastEventId?: string
  ): Promise<Response> {
    // arch: sends id=web-going in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS, with server-sent events" crosses="Questions about Dispatch work and streamed answers from Going" direction="two-way" when="DISPATCH_COMMAND_BAR_MODEL_KIND"
    return this.response(
      path,
      {
        cache: "no-store",
        headers: {
          Accept: "text/event-stream",
          ...(lastEventId === undefined ? {} : { "Last-Event-ID": lastEventId }),
        },
        ...(signal === undefined ? {} : { signal }),
      },
      null
    );
  }

  private json<T>(path: string, init: RequestInit = {}, deadlineMs?: number | null): Promise<T> {
    return this.exchange(path, init, deadlineMs, (response) => response.json() as Promise<T>);
  }

  send<T>(
    request: WriteRequest<T>,
    { deadlineMs, key, login, progress, sent }: WriteBounds,
    timingRoute?: WritePressRoute
  ): Promise<T> {
    const { body, method, path } = request;
    const keyed = goesUnderKey(request);
    const form = body instanceof FormData ? body : undefined;
    const json = body === undefined || form !== undefined ? undefined : JSON.stringify(body);
    const checkInPatch =
      method === "PATCH" &&
      /^\/api\/v2\/issues\/[^/?#]+$/u.test(path) &&
      typeof body === "object" &&
      body !== null &&
      Object.hasOwn(body, "check_in");
    const keepalive =
      (method === "DELETE" ||
        method === "PUT" ||
        checkInPatch ||
        path.startsWith(marksPrefix) ||
        pageGoing) &&
      (json === undefined || utf8.encode(json).byteLength < maxKeepaliveBodyBytes);
    const init: RequestInit = {
      ...(form !== undefined ? { body: form } : json !== undefined ? { body: json } : {}),
      headers: {
        ...(keyed ? { [IDEMPOTENCY_KEY_HEADER]: key } : {}),
        ...(login === undefined ? {} : { [DISPATCH_LOGIN_HEADER]: login }),
        ...(json === undefined ? {} : { "Content-Type": "application/json" }),
        ...(request.ifMatch === undefined ? {} : { "If-Match": request.ifMatch }),
        ...(request.messageSource === undefined
          ? {}
          : { [DISPATCH_MESSAGE_SOURCE_HEADER]: request.messageSource }),
      },
      ...(keepalive ? { keepalive: true } : {}),
      method,
    };
    sent?.(request);
    const read = async (response: Response): Promise<T> => {
      let text: string;
      try {
        text = await response.text();
      } catch (error) {
        throw new NetworkError(path, error);
      }
      let answer: unknown;
      try {
        answer = text === "" ? undefined : JSON.parse(text);
      } catch (error) {
        throw new UnreadableAnswerError(response.status, error);
      }
      const replayed = response.headers.has(IDEMPOTENCY_REPLAYED_HEADER);
      if (answerNotKept(response.status, replayed, answer)) {
        const reason = Reflect.get(answer as object, "error");
        throw new AnswerNotKeptError(
          IDEMPOTENCY_ANSWER_NOT_KEPT,
          response.status,
          typeof reason === "string" ? reason : "Dispatch did not keep this write's answer"
        );
      }
      return answer as T;
    };
    const timing = timingRoute === undefined ? undefined : timeNamedWrite(key, timingRoute);
    return this.exchange(path, init, deadlineMs, read, timing, progress);
  }

  private async read<P extends PathsOf<"get">>(
    pattern: P,
    params: PathParams<Op<P, "get">>,
    query?: QueryParams<Op<P, "get">>,
    init: RequestInit = {},
    deadlineMs?: number | null
  ): Promise<Json200<Op<P, "get">>> {
    return this.json<Json200<Op<P, "get">>>(routeUrl(pattern, params, query), init, deadlineMs);
  }

  get<P extends PathsOf<"get">>(
    pattern: P,
    params: PathParams<Op<P, "get">>,
    query?: QueryParams<Op<P, "get">>,
    options?: { signal?: AbortSignal; trees?: boolean }
  ): Promise<Json200<Op<P, "get">>> {
    return this.exchange(
      routeUrl(pattern, params, query),
      options?.signal === undefined ? {} : { signal: options.signal },
      undefined,
      (response) => response.json() as Promise<Json200<Op<P, "get">>>,
      undefined,
      undefined,
      "exchange",
      options?.trees ?? true
    );
  }

  #inboxRead<P extends InboxPressRoute>(
    pattern: P,
    params: PathParams<Op<P, "get">>,
    query: QueryParams<Op<P, "get">> | undefined,
    press: NamedPress | undefined,
    {
      answered,
      signal,
    }: { readonly answered?: (response: Response) => void; readonly signal?: AbortSignal } = {}
  ): Promise<Json200<Op<P, "get">>> {
    const timing = timeInboxRead(pattern, press);
    if (timing === undefined && answered === undefined) {
      return this.read(pattern, params, query, { signal });
    }
    return this.exchange(
      routeUrl(pattern, params, query),
      { signal },
      undefined,
      (response) => {
        answered?.(response);
        return response.json() as Promise<Json200<Op<P, "get">>>;
      },
      timing
    );
  }

  private async post<P extends PathsOf<"post">>(
    pattern: P,
    params: PathParams<Op<P, "post">>,
    body: RequestBody<Op<P, "post">> | FormBody<Op<P, "post">>,
    bounds: WriteBounds
  ): Promise<Answer<Op<P, "post">>> {
    return this.send<Answer<Op<P, "post">>>(writeRequest("post", pattern, params, body), bounds);
  }

  private async put<P extends PathsOf<"put">>(
    pattern: P,
    params: PathParams<Op<P, "put">>,
    body: RequestBody<Op<P, "put">>,
    bounds: WriteBounds
  ): Promise<Answer<Op<P, "put">>> {
    return this.send<Answer<Op<P, "put">>>(writeRequest("put", pattern, params, body), bounds);
  }

  private async patch<P extends PathsOf<"patch">>(
    pattern: P,
    params: PathParams<Op<P, "patch">>,
    body: RequestBody<Op<P, "patch">>,
    bounds: WriteBounds
  ): Promise<Answer<Op<P, "patch">>> {
    return this.send<Answer<Op<P, "patch">>>(writeRequest("patch", pattern, params, body), bounds);
  }

  private async remove<P extends DeleteRoute>(
    pattern: P,
    params: PathParams<Op<P, "delete">>,
    bounds: WriteBounds
  ): Promise<Answer<Op<P, "delete">>> {
    return this.send<Answer<Op<P, "delete">>>(writeRequest("delete", pattern, params), bounds);
  }

  listProjects() {
    // arch: sends id=web-projects in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Projects, work lists, priorities, and issue edits" direction="two-way"
    return this.read("/api/v1/projects", {});
  }

  getProjectAccess(project: string) {
    // arch: sends id=web-settings in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Project membership, access, and daemon settings" direction="two-way"
    return this.read("/api/v2/projects/{key}/access", { key: project });
  }

  listMembers(query: Query<"/api/v2/members", "get"> = {}) {
    return this.read("/api/v2/members", {}, query);
  }

  putMember(email: string, input: Body<"/api/v2/members/{email}", "put">, bounds: WriteBounds) {
    return this.put("/api/v2/members/{email}", { email }, input, bounds);
  }

  createProject(input: Body<"/api/v1/projects", "post">, bounds: WriteBounds) {
    return this.post("/api/v1/projects", {}, input, bounds);
  }

  async listProjectDefaultAssignees(): Promise<ProjectDefaultAssignee[]> {
    const projects = await everyListRow(
      (page) => this.read("/api/v2/projects", {}, { include: ["default_assignee"], ...page }),
      (project) => project.key
    );
    return projects.flatMap(({ default_assignee: assignee, key }) =>
      assignee === undefined ? [] : [{ assignee, project: key }]
    );
  }

  patchProject(
    project: string,
    input: Body<"/api/v2/projects/{key}", "patch">,
    bounds: WriteBounds
  ) {
    return this.patch("/api/v2/projects/{key}", { key: project }, input, bounds);
  }

  listProjectArchitectureSources(project: string) {
    return this.read("/api/v1/projects/{key}/architecture-sources", { key: project });
  }

  async putArchitectureSource(
    project: string,
    repo: string,
    input: Body<"/api/v2/projects/{key}/architecture-sources/{owner}/{repo}", "put">,
    bounds: WriteBounds
  ) {
    return this.put(
      "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
      { key: project, ...repoParams(repo) },
      input,
      bounds
    );
  }

  async syncArchitectureSource(project: string, repo: string, bounds: WriteBounds) {
    const stored = storedRepoParams(repo);
    return this.post(
      "/api/v2/projects/{key}/architecture-syncs",
      { key: project },
      { repos: [`${stored.owner}/${stored.repo}`] },
      bounds
    );
  }

  async deleteArchitectureSource(
    project: string,
    repo: string,
    bounds: WriteBounds
  ): Promise<void> {
    await this.remove(
      "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
      { key: project, ...storedRepoParams(repo) },
      bounds
    );
  }

  getArchitecture(project: string) {
    // arch: sends id=web-architecture in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Project component maps, repository sources, and sync requests" direction="two-way"
    return this.read("/api/v2/projects/{key}/architecture", { key: project });
  }

  listAgentTokens() {
    return everyListRow(
      (page) => this.read("/api/v2/me/agent-tokens", {}, page),
      (token) => token.id
    );
  }

  createAgentToken(input: Body<"/api/v2/me/agent-tokens", "post">, bounds: WriteBounds) {
    // arch: sends id=web-credentials in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Agent tokens, machine logins, sign-ins, credential requests, and grant decisions" direction="two-way"
    return this.post("/api/v2/me/agent-tokens", {}, input, bounds);
  }

  setAgentTokenScopes(
    id: string,
    scopes: NonNullable<Body<"/api/v2/me/agent-tokens/{id}", "patch">>["scopes"],
    bounds: WriteBounds
  ) {
    return this.patch("/api/v2/me/agent-tokens/{id}", { id }, { scopes }, bounds);
  }

  async revokeAgentToken(id: string, bounds: WriteBounds): Promise<void> {
    await this.remove("/api/v2/tokens/{id}", { id }, bounds);
  }

  listUsers(): Promise<DispatchUser[]> {
    return everyListRow(
      (page) => this.read("/api/v2/users", {}, page),
      (user) => user.login
    );
  }

  listIssues(
    query: IssueFilters = {},
    options: { partsAfter?: Promise<void>; signal?: AbortSignal } = {}
  ) {
    return everyIssue(
      {
        first: (page, ends) => this.listIssuePage(page, { signal: ends }),
        next: (address, ends) => this.nextIssuePage(address, { signal: ends }),
      },
      query,
      options
    );
  }

  async listIssuePage(
    query: IssuePageQuery,
    { signal }: { signal?: AbortSignal } = {}
  ): Promise<IssuePage> {
    return issuePage(await this.get("/api/v2/issues", {}, query, { signal, trees: false }));
  }

  async nextIssuePage(
    address: string,
    { signal }: { signal?: AbortSignal } = {}
  ): Promise<IssuePage> {
    const answer = await this.exchange(
      address,
      { signal },
      undefined,
      (response) => response.json() as Promise<IssuePageAnswer>,
      undefined,
      undefined,
      "exchange",
      false
    );
    return issuePage(answer);
  }

  search(
    query: string,
    options: Omit<Query<"/api/v2/search-results", "get">, "q"> = {},
    init: { signal?: AbortSignal } = {}
  ) {
    // arch: sends id=web-search in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Search terms, filters, matches, and resolved references" direction="two-way"
    return this.read("/api/v2/search-results", {}, { q: query, ...options }, init);
  }

  reportOpenedHit(
    searchId: string,
    input: Body<"/api/internal/search-records/{id}", "patch">,
    bounds: WriteBounds
  ) {
    return this.patch("/api/internal/search-records/{id}", { id: searchId }, input, bounds);
  }

  getGoingCapability() {
    return this.read("/api/v1/going/capability", {});
  }

  createGoingRequest(input: Body<"/api/v2/going-requests", "post">, bounds: WriteBounds) {
    // arch: sends id=web-going in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS, with server-sent events" crosses="Questions about Dispatch work and streamed answers from Going" direction="two-way" when="DISPATCH_COMMAND_BAR_MODEL_KIND"
    return this.post("/api/v2/going-requests", {}, input, bounds);
  }

  cancelGoingRequest(id: string, reason: "stopped" | "superseded", bounds: WriteBounds) {
    return this.put("/api/v2/going-requests/{id}/cancellation", { id }, { reason }, bounds);
  }

  relatedItems(project: string, title: string, options: { signal?: AbortSignal } = {}) {
    const pattern = "/api/v2/projects/{key}/related-searches";
    const body: Body<typeof pattern, "post"> = { title };
    return this.json<Answer<Op<typeof pattern, "post">>>(
      routeUrl(pattern, { key: project }),
      {
        body: JSON.stringify(body),
        headers: { "Content-Type": "application/json" },
        method: "POST",
        signal: options.signal,
      },
      REQUEST_DEADLINE_MS
    );
  }

  createIssue(input: Body<"/api/v2/issues", "post">, bounds: WriteBounds) {
    return this.post("/api/v2/issues", {}, input, bounds);
  }

  getIssue(key: string, query?: Query<"/api/v1/issues/{key}", "get">) {
    // arch: sends id=web-issue in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Issue details, conversation, links, activity, and verification results" direction="two-way"
    return this.read("/api/v1/issues/{key}", { key }, query);
  }

  getIssueMap(key: string) {
    return this.read("/api/internal/issues/{key}/map", { key });
  }

  async getLinkedIssues(keys: readonly string[]): Promise<ReadonlyMap<string, LinkedIssue>> {
    const query = { key: [...keys], limit: keys.length };
    const { items } = await this.get("/api/v2/issues", {}, query, { trees: false });
    return new Map((items ?? []).map((issue) => [issue.key, linkedIssue(issue)]));
  }

  async getLinkedDocument(key: string, slug: string): Promise<LinkedDocument | null> {
    const rows = await everyListRow(
      (page) => this.read("/api/v2/issues/{key}/artifacts", { key }, { slug, ...page }),
      (row) => row.id
    );
    return linkedDocument(rows, slug);
  }

  async patchIssue(key: string, input: Body<"/api/v1/issues/{key}", "patch">, bounds: WriteBounds) {
    return this.send(issuePatchRequest(key, input), bounds);
  }

  releaseIssueClaim(key: string, bounds: WriteBounds) {
    return this.send(claimReleaseRequest(key), bounds);
  }

  async getIssueEvents(
    key: string,
    query: Query<"/api/v1/issues/{key}/events", "get"> = {},
    signal?: AbortSignal
  ): Promise<DispatchEvent[]> {
    return this.json<DispatchEvent[]>(routeUrl("/api/v1/issues/{key}/events", { key }, query), {
      signal,
    });
  }

  getIssueResults(key: string, query?: Query<"/api/v1/issues/{key}/results", "get">, trees = true) {
    return this.get("/api/v1/issues/{key}/results", { key }, query, { trees });
  }

  getIssueCoverage(key: string, trees = true) {
    return this.get("/api/v1/issues/{key}/coverage", { key }, undefined, { trees });
  }

  listPriorities(query: Query<"/api/v2/priorities", "get">) {
    return this.read("/api/v2/priorities", {}, query);
  }

  createPriority(input: Body<"/api/v2/priorities", "post">, bounds: WriteBounds) {
    return this.post("/api/v2/priorities", {}, input, bounds);
  }

  listPriorityActs(id: string, query: Query<"/api/v2/priorities/{id}/acts", "get">) {
    return this.read("/api/v2/priorities/{id}/acts", { id }, query);
  }

  getInbox(signal?: AbortSignal) {
    return this.read("/api/v1/inbox", {}, undefined, { signal });
  }

  getMyInbox(
    query: {
      readonly check_ins?: boolean;
      readonly issue?: string;
      readonly waiting_on?: string;
      readonly shape?: "counts" | "list";
    } = {}
  ): Promise<MyInboxRead> {
    // arch: sends id=web-inbox in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Inbox sections, unread counts, dismissals, and read state" direction="two-way"
    return this.exchange(
      routeUrl("/api/v2/me/inbox", {}, query),
      {},
      undefined,
      async (response) => {
        const asOf = response.headers.get(DISPATCH_AS_OF_HEADER);
        if (asOf === null) {
          throw new Error(
            `GET /api/v2/me/inbox answered without its ${DISPATCH_AS_OF_HEADER} header`
          );
        }
        return { answer: (await response.json()) as MeInbox, asOf };
      }
    );
  }

  async getIssueCheckIn(key: string): Promise<IssueCheckInPart> {
    const answer = await this.read(
      "/api/v2/issues/{key}",
      { key },
      {
        include: ["check_in"],
        exclude: ["artifacts"],
      }
    );
    return checkInPart(answer);
  }

  async getIssueCheckInReminders(key: string) {
    const answer = await this.read(
      "/api/v2/issues/{key}",
      { key },
      {
        include: ["check_in_reminders"],
        exclude: ["artifacts"],
      }
    );
    if (answer.check_in_reminders === undefined) {
      throw new Error("Dispatch omitted the issue's check-in reminders part");
    }
    return { reminders: answer.check_in_reminders };
  }

  putIssueCheckIn(key: string, input: CheckInInput, bounds: WriteBounds) {
    return this.patchIssueCheckIn(key, input, bounds);
  }

  removeIssueCheckIn(key: string, bounds: WriteBounds) {
    return this.patchIssueCheckIn(key, null, bounds);
  }

  private async patchIssueCheckIn(
    key: string,
    input: CheckInInput | null,
    bounds: WriteBounds
  ): Promise<IssueCheckInPart> {
    const answer = await this.patch("/api/v2/issues/{key}", { key }, { check_in: input }, bounds);
    if (!("check_in" in answer)) throw new Error(missingIssueCheckIn);
    return checkInPart(answer);
  }

  getProjectAsksWaitingCount(key: string) {
    return this.read("/api/v1/projects/{key}/asks/waiting-count", { key });
  }

  getProjectLabels(key: string) {
    return this.read("/api/v2/projects/{key}/labels", { key });
  }

  getSessionAskCounts() {
    return this.read("/api/v2/me/asks/by-session", {});
  }

  handAskTo(id: string, askedOf: string, bounds: WriteBounds) {
    return this.send(askHandOnRequest(id, askedOf), bounds);
  }

  listAgents() {
    // arch: sends id=web-agents in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Agent presence, pod status, stream history, and interrupts" direction="two-way"
    return this.read("/api/v1/agents", {});
  }

  async listAgentStates(
    sessions: readonly string[],
    roles: readonly string[]
  ): Promise<AgentStateRow[]> {
    const same = sameRead();
    if (!this.#statesRouteAbsent) {
      try {
        const page = await this.read(
          "/api/v2/agents/states",
          {},
          { id: [...sessions], role: [...roles] }
        );
        return page.items ?? [];
      } catch (error) {
        if (!isNotOfferedYet(error)) throw error;
        this.#statesRouteAbsent = true;
      }
    }
    return statesOfList(await same(() => this.listAgents()), sessions, roles);
  }

  async listAgentPods(sessions: readonly string[]): Promise<AgentPodRow[]> {
    const same = sameRead();
    const rows: AgentPodRow[] = [];
    for (let start = 0; start < sessions.length; start += KNOWN_SESSIONS_MAX) {
      const id = sessions.slice(start, start + KNOWN_SESSIONS_MAX);
      const page = await same(() => this.read("/api/v2/agents/pods", {}, { id }));
      rows.push(...(page.items ?? []));
    }
    return rows;
  }

  async getKnownSessions(sessions: readonly string[]): Promise<KnownSession[]> {
    const page = await this.read("/api/v2/known-sessions", {}, { id: [...sessions] });
    return page.items ?? [];
  }

  createAsk(key: string, input: Body<"/api/v1/issues/{key}/asks", "post">, bounds: WriteBounds) {
    // arch: sends id=web-conversations in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Questions, answers, approvals, comments, and messages" direction="two-way"
    return this.post("/api/v1/issues/{key}/asks", { key }, input, bounds);
  }

  async listIssueAsks(
    key: string,
    state: "all" | "open" | "answered" = "all",
    document?: string,
    withOpen = false
  ): Promise<IssueAskRow[]> {
    const answer = await this.read(
      "/api/v1/issues/{key}/asks",
      { key },
      {
        state,
        document,
        include_issue_open: withOpen ? "1" : undefined,
      }
    );
    return Array.isArray(answer) ? answer : (answer.threads ?? []);
  }

  async listIssueAskThreads(
    key: string,
    state: "all" | "open" | "answered" = "all"
  ): Promise<IssueAskThreadRow[]> {
    return this.json<IssueAskThreadRow[]>(
      routeUrl("/api/v1/issues/{key}/asks", { key }, { state, thread: "1" })
    );
  }

  listAskThreads(
    key: string,
    query: ThreadPageQuery<"/api/v1/issues/{key}/asks"> & { thread: "1" }
  ): Promise<AskThreadPageWithThreads>;
  listAskThreads(
    key: string,
    query?: ThreadPageQuery<"/api/v1/issues/{key}/asks">
  ): Promise<AskThreadPage>;
  async listAskThreads(
    key: string,
    query: ThreadPageQuery<"/api/v1/issues/{key}/asks"> = {}
  ): Promise<AskThreadPage> {
    const answer = await this.read(
      "/api/v1/issues/{key}/asks",
      { key },
      { ...query, order: "activity" }
    );
    if (Array.isArray(answer)) throw notOfferedYetError();
    return answer;
  }

  answerAsk(id: string, input: Body<"/api/v1/asks/{id}/answer", "post">, bounds: WriteBounds) {
    return this.send(answerAskRequest(id, input), bounds, DISPATCH_TIMING_POST_ROUTES.askAnswer);
  }

  declineAsk(id: string, input: DeclineAskInput, bounds: WriteBounds) {
    return this.send(declineAskRequest(id, input), bounds);
  }

  rewriteAsk(id: string, bounds: WriteBounds, instructions?: string): Promise<AskRewriteAnswer> {
    const { body, method, path } = writeRequest(
      "put",
      "/api/v2/asks/{id}/rewrite",
      { id },
      instructions === undefined ? undefined : { instructions }
    );
    // arch: sends id=web-writing in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS, with server-sent events" crosses="Rewrite instructions, definition requests, and streamed text" direction="two-way" when="DISPATCH_REWRITE_DEFINE_MODEL_KIND"
    return this.send<AskRewriteAnswer>({ body, method, path }, bounds);
  }

  defineWords(input: Body<"/api/v2/definitions", "post">, bounds: WriteBounds) {
    return this.post("/api/v2/definitions", {}, input, bounds);
  }

  getDefinition(id: string, signal?: AbortSignal) {
    return this.read(
      "/api/v2/definitions/{id}",
      { id },
      undefined,
      signal ? { signal } : undefined
    );
  }

  getAsk(id: string, press?: NamedPress) {
    return this.#inboxRead(DISPATCH_TIMING_GET_ROUTES.ask, { id }, undefined, press);
  }

  listMyAnswers(page: Query<"/api/v1/me/answers", "get">, signal?: AbortSignal) {
    return this.read("/api/v1/me/answers", {}, page, { signal });
  }

  listMyAgreements(query: Query<"/api/v1/me/agreements", "get">) {
    return this.read("/api/v1/me/agreements", {}, query);
  }

  listPersonNodes(person: string, page: { limit: number; offset: number }, signal?: AbortSignal) {
    return this.read("/api/v2/nodes", {}, { person, ...page }, { signal });
  }

  listMyReplies(
    page: Omit<Query<"/api/v1/me/replies", "get">, "kind"> & {
      kind?: readonly InboxThreadKind[];
    },
    signal?: AbortSignal
  ) {
    return this.read("/api/v1/me/replies", {}, { ...page, kind: page.kind?.join(",") }, { signal });
  }

  getThreadMark(threadId: string, signal: AbortSignal) {
    return this.get(`${marksPrefix}{kind}/{id}`, { id: threadId, kind: "thread" }, undefined, {
      signal,
    });
  }

  async markThreadRead(threadId: string, readThrough: string, bounds: WriteBounds): Promise<void> {
    await this.send(threadReadRequest(threadId, readThrough), bounds);
  }

  async removeAskFollower(id: string, sessionId: string, bounds: WriteBounds): Promise<void> {
    await this.send(askFollowerRequest(id, sessionId), bounds);
  }

  async listComments(
    key: string,
    artifact?: string,
    press?: NamedPress
  ): Promise<CommentWithTrees[]> {
    const answer = await this.#inboxRead(
      DISPATCH_TIMING_GET_ROUTES.issueComments,
      { key },
      { artifact },
      press
    );
    return Array.isArray(answer)
      ? answer
      : (answer.threads ?? []).flatMap(({ comment, replies }) => [comment, ...(replies ?? [])]);
  }

  async listCommentThreads(
    key: string,
    query: QueryParams<Op<"/api/v2/issues/{key}/comment-threads", "get">> = {},
    signal?: AbortSignal
  ): Promise<CommentThreadPage> {
    return commentThreadPage(
      await this.read("/api/v2/issues/{key}/comment-threads", { key }, query, { signal })
    );
  }

  createComment(
    key: string,
    input: Body<"/api/v1/issues/{key}/comments", "post">,
    bounds: WriteBounds
  ) {
    return this.send(
      createCommentRequest(key, input),
      bounds,
      DISPATCH_TIMING_POST_ROUTES.issueComments
    );
  }

  async getComment(id: string, press?: NamedPress, signal?: AbortSignal): Promise<CommentRead> {
    return commentRead(
      await this.#inboxRead(DISPATCH_TIMING_GET_ROUTES.comment, { id }, undefined, press, {
        signal,
      })
    );
  }

  resolveComment(id: string, bounds: WriteBounds) {
    return this.post("/api/v1/comments/{id}/resolve", { id }, {}, bounds);
  }

  reopenComment(id: string, bounds: WriteBounds) {
    return this.post("/api/v1/comments/{id}/reopen", { id }, undefined, bounds);
  }

  async getCommentBody(
    id: string
  ): Promise<{ readonly answer: CommentBodyV2; readonly etag: string }> {
    const path = routeUrl("/api/v2/comments/{id}/body", { id });
    return this.exchange(path, {}, undefined, async (response) => {
      const answer = (await response.json()) as CommentBodyV2;
      const etag = response.headers.get("ETag")?.trim() ?? "";
      if (etag === "" || etag.startsWith("W/")) {
        throw new Error("Dispatch answered this comment's body with no ETag to save an edit over.");
      }
      return { answer, etag };
    });
  }

  saveCommentBody(request: WriteRequest, bounds: WriteBounds): Promise<unknown> {
    return this.send(request, bounds);
  }

  acceptComment(id: string, bounds: WriteBounds) {
    return this.post("/api/v1/comments/{id}/accept", { id }, {}, bounds);
  }

  rejectComment(id: string, bounds: WriteBounds) {
    return this.post("/api/v1/comments/{id}/reject", { id }, {}, bounds);
  }

  createCommentDelivery(
    id: string,
    target: string | undefined,
    delivery: "btw" | "aside" | "steer",
    bounds: WriteBounds
  ) {
    return this.post(
      "/api/v1/comments/{id}/deliveries",
      { id },
      { delivery, ...(target === undefined ? {} : { target }) },
      bounds
    );
  }

  async createDirectPost(
    sessionID: string,
    input: Body<typeof DISPATCH_TIMING_POST_ROUTES.live, "post">,
    bounds: WriteBounds,
    messageSource?: AgentMessageSource
  ): Promise<CommentWithTrees> {
    return this.send(
      directPostRequest(sessionID, input, messageSource),
      bounds,
      DISPATCH_TIMING_POST_ROUTES.live
    );
  }

  interruptAgent(
    sessionID: string,
    input: Body<"/api/v2/agents/{session_id}/interrupts", "post">,
    bounds: WriteBounds
  ) {
    return this.send(interruptRequest(sessionID, input), bounds);
  }

  async listAgentComments(sessionID: string, press?: NamedPress): Promise<AgentCommentRow[]> {
    const same = sameRead();
    const page = await this.#inboxRead(
      DISPATCH_TIMING_GET_ROUTES.live,
      { session_id: sessionID },
      undefined,
      press,
      {
        answered: (response) => {
          const date = Date.parse(response.headers.get("Date") ?? "");
          if (Number.isFinite(date)) noteDispatchTime(date);
        },
      }
    );
    const latest = page.items ?? [];
    const listed = new Set(latest.map((row) => row.id));
    const unread =
      page.total > latest.length ? await same(() => this.#unreadAgentComments(sessionID)) : [];
    return [...latest, ...unread.filter((row) => !listed.has(row.id))];
  }

  async #unreadAgentComments(sessionID: string): Promise<AgentCommentRow[]> {
    const same = sameRead();
    const rows: AgentCommentRow[] = [];
    for (;;) {
      const page = await same(() =>
        this.read(
          "/api/v2/agents/{session_id}/comments",
          { session_id: sessionID },
          { limit: AGENT_CONVERSATION_PAGE, offset: rows.length, unread: true }
        )
      );
      const items = page.items ?? [];
      rows.push(...items);
      if (items.length === 0 || rows.length >= page.total) return rows;
    }
  }

  getAgentStreamHistory(sessionID: string, before: string, signal: AbortSignal) {
    return this.read(
      "/api/v2/agents/{session_id}/stream/history",
      { session_id: sessionID },
      { before },
      { signal, ...(before === AGENT_STREAM_HISTORY_PROBE && { headers: probesHistory }) }
    );
  }

  createBroadcast(input: Body<"/api/v2/broadcasts", "post">, bounds: WriteBounds) {
    return this.post("/api/v2/broadcasts", {}, input, bounds);
  }

  async listBroadcasts() {
    return (await this.read("/api/v2/broadcasts", {})).items ?? [];
  }

  getBroadcast(id: string) {
    return this.read("/api/v2/broadcasts/{id}", { id });
  }

  listHandoffs(key: string) {
    return this.read("/api/v1/issues/{key}/handoffs", { key });
  }

  listSteps(key: string) {
    return this.read("/api/v1/issues/{key}/steps", { key });
  }

  async getIssueTimeline(key: string) {
    const { timeline } = await this.read(
      "/api/v2/issues/{key}",
      { key },
      { exclude: ["artifacts"], include: ["timeline"] }
    );
    if (timeline === undefined) throw notOfferedYetError();
    return timeline;
  }

  async getIssueMilestones(key: string) {
    const { milestones } = await this.read(
      "/api/v2/issues/{key}",
      { key },
      { exclude: ["artifacts"], include: ["milestones"] }
    );
    if (milestones === undefined) throw notOfferedYetError();
    return milestones;
  }

  getHandoff(id: string) {
    return this.read("/api/v1/handoffs/{id}", { id });
  }

  getHandoffBodies(key: string, ids: readonly string[]) {
    return this.read("/api/v1/issues/{key}/handoffs/bodies", { key }, { ids: [...ids].join(",") });
  }

  listArtifacts(key: string, query?: Query<"/api/v1/issues/{key}/artifacts", "get">) {
    return this.read("/api/v1/issues/{key}/artifacts", { key }, query);
  }

  /** The one place that knows the address of the list that holds an owner's documents. */
  #artifactsOf(owner: IssueOrProject, filters: ArtifactFilters) {
    return "issue" in owner
      ? this.read("/api/v2/issues/{key}/artifacts", { key: owner.issue }, filters)
      : this.read(
          "/api/v2/projects/{key}/artifacts",
          { key: owner.project },
          { issue: "none", ...filters }
        );
  }

  /** The row alone. The list answers each document that the name can mean, and with texts asked
   *  for, one of them outside the schema refuses the whole answer. */
  async #documentAt(owner: IssueOrProject, address: string): Promise<ArtifactV2> {
    const { items } = await this.#artifactsOf(owner, { include_deleted: true, slug: address });
    return documentAt(items ?? [], address, owner);
  }

  async getIssueArtifact(key: string, slug: string) {
    const same = sameRead();
    const { id } = await this.#documentAt({ issue: key }, slug);
    return same(() => this.getArtifactWithVersions(id));
  }

  listArtifactVersions(id: string, offset: number, signal?: AbortSignal) {
    return this.read(
      "/api/v2/artifacts/{id}/versions",
      { id },
      { limit: 50, offset, sort: "-number" },
      { signal }
    );
  }

  listProjectArtifacts(key: string, query: ArtifactFilters) {
    return this.#artifactsOf({ project: key }, query);
  }

  uploadArtifact(owner: ArtifactOwner, input: BrowserArtifactUploadInput, bounds: WriteBounds) {
    const body = artifactUploadBody(input);
    if ("issue" in owner) {
      return this.post("/api/v1/issues/{key}/artifacts", { key: owner.issue }, body, bounds);
    }
    if ("project" in owner) {
      return this.post("/api/v1/projects/{key}/artifacts", { key: owner.project }, body, bounds);
    }
    return this.post(
      "/api/v1/agents/{session_id}/artifacts",
      { session_id: owner.session },
      body,
      bounds
    );
  }

  renameArtifact(id: string, input: Body<"/api/v2/artifacts/{id}", "patch">, bounds: WriteBounds) {
    return this.patch("/api/v2/artifacts/{id}", { id }, input, bounds);
  }

  async deleteArtifact(id: string, bounds: WriteBounds): Promise<void> {
    await this.remove("/api/v2/artifacts/{id}", { id }, bounds);
  }

  getArtifact(id: string) {
    return this.read("/api/v2/artifacts/{id}", { id });
  }

  getArtifactWithVersions(id: string) {
    return this.read("/api/v1/artifacts/{id}", { id });
  }

  getProjectArtifact(key: string, slug: string): Promise<ArtifactV2> {
    return this.#documentAt({ project: key }, slug);
  }

  getProjectDocumentSummary(key: string, slug: string) {
    return this.read("/api/v1/projects/{key}/artifacts/{slug}/summary", { key, slug });
  }

  getAgentArtifact(sessionId: string, slug: string) {
    return this.read("/api/v1/agents/{session_id}/artifacts/{slug}", {
      session_id: sessionId,
      slug,
    });
  }

  listAgentArtifacts(sessionId: string) {
    return this.read("/api/v1/agents/{session_id}/artifacts", { session_id: sessionId });
  }

  getArtifactText(id: string) {
    // arch: sends id=web-documents in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Specifications, plans, document versions, reviews, and uploaded files" direction="two-way"
    return this.read("/api/v1/artifacts/{id}/text", { id }, undefined, readsAsks);
  }

  async getIssueArtifactTextWithBlocks(key: string, slug: string): Promise<ArtifactText> {
    const same = sameRead();
    const { id } = await this.#documentAt({ issue: key }, slug);
    return same(() => this.getArtifactTextWithBlocks(id));
  }

  async getArtifactTextWithBlocks(id: string): Promise<ArtifactText> {
    return textWithBlocks(
      await this.read("/api/v2/artifacts/{id}", { id }, { include: ["text", "blocks"] })
    );
  }

  async ownerArtifactText(owner: IssueOrProject, slug: string): Promise<ArtifactText> {
    const same = sameRead();
    const { id, kind } = await this.#documentAt(owner, slug);
    if (kind !== "doc") {
      throw new ApiError(400, { code: "NOT_DOCUMENT", error: "artifact is not a document" });
    }
    return textOf(
      await same(() =>
        this.read("/api/v2/artifacts/{id}", { id }, { include: ["text"] }, readsAsks)
      )
    );
  }

  rebuildArtifact(
    id: string,
    source: { readonly markdown: string; readonly deleteCount: number | undefined } | undefined,
    bounds: WriteBounds
  ) {
    return this.post(
      "/api/v2/artifacts/{id}/rebuilds",
      { id },
      source === undefined ? {} : { delete_count: source.deleteCount, markdown: source.markdown },
      bounds
    );
  }

  async getArtifactBlocks(id: string): Promise<ArtifactBlock[]> {
    return blocksOf(await this.read("/api/v2/artifacts/{id}", { id }, { include: ["blocks"] }));
  }

  getIssueDecisions(key: string, view?: "spec-marks") {
    return this.read("/api/v1/issues/{key}/decisions", { key }, { view });
  }

  keepDecision(id: string, blockId: string, textSha256: string, bounds: WriteBounds) {
    return this.post(
      "/api/v1/artifacts/{id}/blocks/{block_id}/keep",
      { block_id: blockId, id },
      { text_sha256: textSha256 },
      bounds
    );
  }

  getDocumentRead(id: string) {
    return this.read("/api/v1/me/documents/{id}/read", { id });
  }

  async putDocumentRead(id: string, version: number, bounds: WriteBounds) {
    return this.send(documentReadRequest(id, version), bounds);
  }

  async getArtifactVersion(id: string, version: number): Promise<ArtifactVersionContent> {
    return versionContent(
      await this.read("/api/v2/artifacts/{id}", { id }, { include: ["text"], version }, {}, null)
    );
  }

  async getArtifactVersionBytes(
    id: string,
    version: number,
    options: { cache?: "no-store" } = {}
  ): Promise<ArtifactVersionBlob> {
    const response = await this.response(
      routeUrl("/api/v2/artifacts/{id}/versions/{number}", { id, number: String(version) }),
      options,
      null
    );
    return versionBytes(response, version);
  }

  createArtifactVersion(
    id: string,
    input: Body<"/api/v2/artifacts/{id}/versions", "post">,
    bounds: WriteBounds
  ) {
    return this.post("/api/v2/artifacts/{id}/versions", { id }, input, bounds);
  }

  listArtifactReviews(id: string) {
    return this.read("/api/v1/artifacts/{id}/reviews", { id });
  }

  createArtifactReview(id: string, input: CreateArtifactReviewInput, bounds: WriteBounds) {
    return this.send(createArtifactReviewRequest(id, input), bounds);
  }

  listArtifactAsks(id: string, state: "all" | "open" | "answered" = "all") {
    return this.read("/api/v1/artifacts/{id}/asks", { id }, { state });
  }

  createArtifactAsk(
    id: string,
    input: Body<"/api/v1/artifacts/{id}/asks", "post">,
    bounds: WriteBounds
  ) {
    return this.post("/api/v1/artifacts/{id}/asks", { id }, input, bounds);
  }

  listArtifactComments(id: string, press?: NamedPress) {
    return this.#inboxRead(DISPATCH_TIMING_GET_ROUTES.artifactComments, { id }, undefined, press);
  }

  createArtifactComment(
    id: string,
    input: Body<"/api/v1/artifacts/{id}/comments", "post">,
    bounds: WriteBounds
  ) {
    return this.send(createArtifactCommentRequest(id, input), bounds);
  }

  getArtifactSubscribers(id: string) {
    return everySubscriber((query) =>
      this.read("/api/v2/artifacts/{id}/subscribers", { id }, query)
    );
  }

  async unsubscribeArtifactSession(
    id: string,
    sessionId: string,
    bounds: WriteBounds
  ): Promise<void> {
    await this.send(unsubscribeArtifactRequest(id, sessionId), bounds);
  }

  getIssueReferences(
    key: string,
    shape?: IssueReferenceShape,
    signal?: AbortSignal
  ): Promise<IssueReferencePresentation> {
    return this.read(
      "/api/v1/issues/{key}/references",
      { key },
      { ...shape, versions: "latest" },
      { signal }
    );
  }

  getIssueCollaborators(key: string) {
    return this.read("/api/v1/issues/{key}/collaborators", { key });
  }

  getReferenceTargets(refs: readonly string[]) {
    return this.read("/api/v1/reference-targets", {}, { ref: [...refs] });
  }

  #referenceReadsRouteAbsent = false;

  #referenceReadsOut = 0;
  readonly #referenceReadsWaiting: (() => void)[] = [];

  async getReferenceReads(reads: readonly string[]): Promise<ReferenceReadsPage> {
    const same = sameRead();
    if (!this.#referenceReadsRouteAbsent) {
      try {
        return await this.read("/api/v2/reference-reads", {}, { read: [...reads] });
      } catch (error) {
        if (!isNotOfferedYet(error)) throw error;
        this.#referenceReadsRouteAbsent = true;
      }
    }
    const settled = await Promise.allSettled(
      reads.map((read) => this.#queuedReferenceRead(() => same(() => this.oneReferenceRead(read))))
    );
    const items = settled.map((result) => {
      if (result.status === "rejected") throw result.reason;
      return result.value;
    });
    return { items, limit: items.length, offset: 0, total: items.length };
  }

  async #queuedReferenceRead(
    read: () => Promise<ReferenceReadMember>
  ): Promise<ReferenceReadMember> {
    if (this.#referenceReadsOut < REFERENCE_READS_IN_FLIGHT) {
      this.#referenceReadsOut += 1;
    } else {
      const place = Promise.withResolvers<void>();
      this.#referenceReadsWaiting.push(place.resolve);
      await place.promise;
    }
    try {
      return await read();
    } finally {
      const next = this.#referenceReadsWaiting.shift();
      if (next === undefined) this.#referenceReadsOut -= 1;
      else next();
    }
  }

  private async oneReferenceRead(read: string): Promise<ReferenceReadMember> {
    try {
      return { body: (await this.json<Record<string, unknown>>(read)) ?? {}, read, status: 200 };
    } catch (error) {
      if (!(error instanceof ApiError)) throw error;
      return {
        body: error.body,
        read,
        status: error.status,
        ...(error.retryAfter === undefined ? {} : { retry_after: error.retryAfter }),
      };
    }
  }

  getReferences(reference: string, options: { kind?: string; view?: "node" } = {}) {
    return this.read(
      "/api/v1/references",
      {},
      { kind: options.kind, to: reference, view: options.view }
    );
  }

  getReferencedByPage(
    query: Query<"/api/v2/reference-rows", "get">,
    options: { signal?: AbortSignal } = {}
  ) {
    return this.read("/api/v2/reference-rows", {}, query, options);
  }

  getReferencedByCount(query: Query<"/api/v2/reference-row-count", "get">) {
    return this.read("/api/v2/reference-row-count", {}, query);
  }
  getGitHubSnippet(query: Query<"/api/v2/snippets", "get">): Promise<GitHubSnippetRead> {
    const startedAt = Date.now();
    return this.exchange(
      routeUrl("/api/v2/snippets", {}, query),
      {},
      undefined,
      async (response) => {
        const answer = (await response.json()) as Json200<Op<"/api/v2/snippets", "get">>;
        return { ...answer, metadata: readGitHubSnippetMetadata(response.headers, startedAt) };
      }
    );
  }

  getGitHubAccount() {
    return this.read("/api/v1/me/github-account", {});
  }

  disconnectGitHubAccount(bounds: WriteBounds) {
    return this.remove("/api/v2/me/github-account", {}, bounds);
  }

  getReferenceQuestions(kind: ReferenceSourceKind, id: string) {
    return this.read("/api/v1/references/questions", {}, { id, kind });
  }

  getLegionDaemon(project: string) {
    return this.read("/api/v1/projects/{key}/legion/daemon", { key: project });
  }

  putLegionDaemon(project: string, stateUrl: string, bounds: WriteBounds) {
    return this.put(
      "/api/v1/projects/{key}/legion/daemon",
      { key: project },
      { state_url: stateUrl },
      bounds
    );
  }

  async deleteLegionDaemon(project: string, bounds: WriteBounds): Promise<void> {
    await this.remove("/api/v1/projects/{key}/legion/daemon", { key: project }, bounds);
  }

  getIssueSubscribers(key: string) {
    return everySubscriber((query) =>
      this.read("/api/v2/issues/{key}/subscribers", { key }, query)
    );
  }

  async unsubscribeIssueSession(
    key: string,
    sessionId: string,
    bounds: WriteBounds
  ): Promise<void> {
    await this.send(unsubscribeIssueRequest(key, sessionId), bounds);
  }

  getMyState() {
    return this.read("/api/v1/me/state", {});
  }

  async putIssueState(
    key: string,
    input: Body<"/api/v1/me/issues/{key}/state", "put">,
    bounds: WriteBounds
  ) {
    return this.send(issueStateRequest(key, input), bounds);
  }

  getMyAgentState() {
    return this.read("/api/v1/me/agents/state", {});
  }

  async putAgentState(
    sessionID: string,
    input: Body<"/api/v1/me/agents/{session_id}/state", "put">,
    bounds: WriteBounds
  ) {
    return this.send(agentStateRequest(sessionID, input), bounds);
  }

  async whoAmI(signal?: AbortSignal): Promise<AuthenticatedUser> {
    // arch: sends id=web-session in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Sign-in session and caller identity" direction="two-way"
    const user = await this.json<AuthenticatedUser>("/auth/whoami", { signal });
    setDispatchOrigins(user.origins ?? []);
    return user;
  }

  getMe() {
    return this.read("/api/v2/me", {});
  }

  getPushPublicKey() {
    return this.read("/api/v2/me/push", {});
  }

  postPushSubscription(input: Body<"/api/v2/me/push-subscriptions", "post">, bounds: WriteBounds) {
    // arch: sends id=web-push-subscription in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS" crosses="Browser-created push subscription endpoint and keys submitted to Dispatch" direction="two-way" when="DISPATCH_PUSH_VAPID_KEY or DISPATCH_PUSH_VAPID_KEY_FILE"
    return this.post("/api/v2/me/push-subscriptions", {}, input, bounds);
  }

  deletePushSubscription(id: string, bounds: WriteBounds) {
    return this.remove("/api/v2/me/push-subscriptions/{id}", { id }, bounds);
  }

  logout({ sent }: Pick<WriteBounds, "sent"> = {}): Promise<{ ok: true }> {
    sent?.({ method: "POST", path: "/auth/logout" });
    return this.json<{ ok: true }>("/auth/logout", { method: "POST" });
  }

  githubRest(
    path: string,
    init: {
      readonly headers?: Readonly<Record<string, string>>;
      readonly signal?: AbortSignal;
    } = {}
  ): Promise<Response> {
    return this.response(`/api/github/rest/${path.replace(/^\/+/, "")}`, init);
  }

  readStream(path: string, signal: AbortSignal, lastEventId?: string): Promise<Response> {
    const headers: [string, string][] = [["Accept", "text/event-stream"]];
    if (lastEventId !== undefined) headers.push(["Last-Event-ID", lastEventId]);
    // arch: sends id=web-writing in="Dispatch web page" to="Dispatch server" via="HTTP or HTTPS, with server-sent events" crosses="Rewrite instructions, definition requests, and streamed text" direction="two-way" when="DISPATCH_REWRITE_DEFINE_MODEL_KIND"
    return this.response(path, { cache: "no-store", headers, signal }, null);
  }

  getCredentialPending() {
    return this.read("/api/v1/credential-requests", {}, { approver: "me" });
  }

  approveCredentialRecord(
    recordId: string,
    body: Body<"/api/v1/credential-requests/{id}/approve", "post">,
    bounds: WriteBounds
  ) {
    return this.post("/api/v1/credential-requests/{id}/approve", { id: recordId }, body, bounds);
  }

  denyCredentialRecord(
    recordId: string,
    typed: { readonly code: string },
    bounds: WriteBounds
  ): Promise<RecordResponse> {
    return this.send(credentialDenialRequest(recordId, typed), bounds);
  }

  lookupMachineCredential(code: string, bounds: WriteBounds) {
    return this.post("/api/v2/machine-login-lookups", {}, { code }, bounds);
  }

  getCredentialGrants() {
    return everyListRow(
      (page) => this.read("/api/v2/credential-grants", {}, page),
      (grant) => grant.grant_id
    );
  }

  async revokeCredentialGrant(grantId: string, bounds: WriteBounds): Promise<void> {
    await this.send(revokeCredentialGrantRequest(grantId), bounds);
  }

  async dismissCredentialRequest(recordId: string, bounds: WriteBounds): Promise<void> {
    await this.send(credentialDismissalRequest(recordId), bounds);
  }

  getMachineLogins() {
    return everyListRow(
      (page) => this.read("/api/v2/machine-logins", {}, page),
      (login) => login.credential_id
    );
  }

  async revokeMachineLogin(credentialId: string, bounds: WriteBounds): Promise<void> {
    await this.send(revokeMachineLoginRequest(credentialId), bounds);
  }

  getSignIns() {
    return everyListRow(
      (page) => this.read("/api/v2/me/signins", {}, page),
      (signIn) => signIn.signin_id
    );
  }

  async revokeSignIn(signInId: string, bounds: WriteBounds): Promise<void> {
    await this.send(revokeSignInRequest(signInId), bounds);
  }

  getCredentialCapabilities() {
    return this.read("/api/v2/settings/credential-broker", {});
  }

  getNewIssueSettings(): Promise<NewIssueSettings> {
    return this.read("/api/v2/settings/new-issue", {});
  }
}

export function createApiClient(
  fetchImpl?: FetchImplementation,
  upload?: UploadImplementation,
  wait: Sleep = sleep
): DispatchApiClient {
  return fetchImpl === undefined
    ? new DispatchApiClient(
        (...args) => Promise.resolve().then(() => fetch(...args)),
        upload ?? xhrUpload(),
        wait
      )
    : new DispatchApiClient(fetchImpl, upload, wait);
}

export const api = createApiClient();
