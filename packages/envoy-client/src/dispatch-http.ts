import { isFinalRefusal, TradeRetryingError } from "@legion/cipher-client/token-errors";
import type {
  AcceptedMessageDelivery,
  AcceptSuggestionResponse,
  Actor,
  Advised,
  Artifact,
  ArtifactBlock,
  ArtifactReview,
  ArtifactReviewRead,
  ArtifactText,
  ArtifactVersionText,
  AskMentionResponse,
  AskRead,
  AskVerdict,
  AskWithTrees,
  CarryCheckResultInput,
  CheckResultDryRun,
  CheckResultRecorded,
  CheckResultRetracted,
  CheckResultRetractionInput,
  ClaimedIssue,
  Comment,
  CommentRead,
  CommentReplyRead,
  CommentThreadFollower,
  CommentThreadFollowers,
  CommentWithTrees,
  CommentWriteResponse,
  ComparedAsk,
  CreateAgentMessageInput,
  CreateArtifactInput,
  CreateAskInput,
  CreateCommentInput,
  CreateIssueInput,
  CreateMessageInput,
  CreateProjectInput,
  DeliveryRankDecision,
  DeliveryRankOrder,
  DeliveryRankOrderRequest,
  DeliveryRankOrderUnread,
  DeliveryRankRequest,
  DeliveryRankUnread,
  Deploy,
  DeploysResponse,
  DirectReplyInput,
  DispatchApiMethod,
  DispatchEvent,
  DispatchServiceErrorShape,
  DocumentAdvised,
  EditArtifactInput,
  EditAskInput,
  FileRoundTripInput,
  GraphEdge,
  GraphEdgeKind,
  GraphNode,
  GraphReferences,
  Handoff,
  HandoffSummary,
  Issue,
  IssueCheckResults,
  IssueCoverage,
  IssuePriority,
  IssueRouteStatus,
  IssueSummary,
  IssueSummaryPage,
  MarkdownRoundTripInput,
  MarkdownRoundTripResponse,
  Message,
  MessageRead,
  MessageReplyInput,
  MessageReplyResult,
  OpenAsksResponse,
  PostHistoryRead,
  RecordCheckResultInput,
  RelatedCheckInput,
  RequestKeyReceived,
  SearchResponse,
  SearchResultKind,
  SessionAnswersResponse,
  SpecCheckResult,
  SpecCheckResultInput,
  SpecFormRead,
  SpecSource,
  StatusChangeAnswer,
  StatusChangeInput,
  Subscriber,
  Suggestions,
  UpdateIssueInput,
  WhoamiResponse,
  WithWriteRecipients,
  WriteValue,
} from "@legion/contracts";
import {
  answerNotKept,
  CHECK_STATES_UNSETTLED,
  DEFAULT_ISSUE_READ_EVENTS,
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_FILLED_THROUGH_HEADER,
  DISPATCH_AS_OF_HEADER,
  DISPATCH_AS_OF_NOT_SERVED,
  DISPATCH_AS_OF_SEARCH_NOT_FILLED,
  DISPATCH_AS_OF_TOKEN_NOT_SERVED,
  DISPATCH_ASKS_HEADER,
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
  DISPATCH_INVALID_AS_OF,
  everyBuildReadsSearch,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_KEY_REUSED,
  IDEMPOTENCY_LEASE_MS,
  IDEMPOTENCY_REPLAYED_HEADER,
  IDEMPOTENCY_RUN_LIMIT_MS,
  type IdempotencyLandedCode,
  isIdPrefix,
  isIssueCloseRefusal,
  jitteredDelay,
  NO_ROUTE_MESSAGE_PREFIX,
  NO_ROUTE_RETRY_DELAYS_MS,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
  parseAsOfAbsent,
  putOrDeleteReadsKey,
  retriesUnderKey,
  retryNoRoute,
  type Sleep,
  sessionMoveReservationMethod,
  sleep,
  TEXT_REFUSAL_HEADER,
  TRANSACTION_OUTCOME_UNKNOWN,
  TRANSACTION_TIMEOUT,
  WRITE_CONFLICT,
} from "@legion/contracts";
import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import type { MergeBotShadowV2 } from "@legion/contracts/dispatch-api-internal";
import {
  type AcceptedCommentDelivery,
  type AgentStateRow,
  type AnswerAskStateInput,
  type ApprovalRequestV2,
  type ArchitectureSource,
  type ArtifactUploadV2,
  type ArtifactV2,
  type AskFollower,
  type AskWriteV2,
  type CheckInReminderRecord,
  type CheckInView,
  type CommentReadV2,
  type CreatedAskV2,
  type CredentialPendingRow,
  type DeployInput,
  type DirectPostInput,
  type DispatchLimitSet,
  type EditArtifactResponseV2,
  type FinishedIssue,
  type IssueListItemV2,
  type IssueListPageV2,
  type IssueReadV2,
  type IssueTreeRead,
  type MeInbox,
  type MergeBotStagingsV2,
  type MessageThreadV2,
  type MilestoneInput,
  type MilestoneRead,
  type MilestoneWritten,
  type NodeOperationsInput,
  type NodeOperationsWritten,
  type PageOfAgentStateRow,
  type PageOfArchitectureSource,
  type PageOfArtifactReviewRead,
  type PageOfArtifactV2,
  type PageOfFinishedIssue,
  type PageOfHandoffV2,
  type PageOfReferenceRowV2,
  type PostCorrectionsV2,
  type PrioritiesV2,
  type ProjectV2,
  type paths,
  type RecordCheckInReminderInput,
  type RecordedCheckInReminder,
  type ReferenceSummaryV2,
  type ResolveAskStateInput,
  type SchemaRead,
  type SessionCheckInsView,
  type StepTask,
  type VerifiedCloseRecord,
  type VerifiedCloseRequest,
  type WorkflowRunReportInput,
  type WorkflowRunReportReceipt,
  WorkflowRunReportReceiptSchema,
  type WorkflowWait,
  type WorkflowWaitAcknowledgement,
  type WorkflowWaitRequest,
} from "@legion/contracts/dispatch-api-v2";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import { holdSecret, holdUrlUserinfo, scrubError } from "@legion/contracts/held-secrets";
import {
  isAttachment,
  mayHaveReachedServer,
  outage,
  retryAfterMs,
} from "@legion/contracts/http-status";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { errorClass, isCleanUrl, requestForText, urlForText } from "@legion/contracts/log-text";
import { canonicalRepo } from "@legion/contracts/repo";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { everyRow, type ListPage } from "@legion/contracts/whole-list";
import { z } from "zod";
import { version as envoyClientVersion } from "../package.json" with { type: "json" };
import { type ApproveRoute, credentialDeadline, type RequestCredential } from "./bearer";
import { commentOf } from "./comment-forms";
import {
  type IssueNeedsAnswer,
  rowStores,
  UNREAD_ANSWER,
  WRITE_ROWS,
  type WriteRow,
} from "./dispatch-write-rows";
import { fetchFailed, LoggableError, messageFor, reachedNothing } from "./errors";
import { bodyForText, excerpt, redirectOrigin, SentTokens } from "./excerpt";
import { pathNamesNothingPattern } from "./go-space";
import { commentReadOf, messageReadOf, namedMessage } from "./post-threads";
import { rfc3339Millis } from "./rfc3339";
import { type Ask, firstWholeAnswer, READ_SILENCE_MS } from "./second-ask";
import { normalizeUUID } from "./uuid";
import { type WriteEvent, type WriteState, writeStep } from "./write-outcome";

const legacyWorkflowMerges = /* @__PURE__ */ lazySchema("legacyWorkflowMerges", () =>
  z.object({
    issue: z.string(),
    legacy_merged_pulls: z
      .array(
        z.object({
          claim: z.string(),
          launch: z.number().int().positive(),
          repository: z.string(),
          number: z.number().int().positive(),
          branch: z.string(),
          head: z.string(),
        })
      )
      .optional(),
  })
);

const DISPATCH_URL_SETTING = "the configured Dispatch URL";

export type {
  CredentialSession,
  DispatchServiceErrorShape,
} from "@legion/contracts";

export interface PlansWindow {
  readonly from?: string | undefined;
  readonly to?: string | undefined;
}

export interface UnsubscribeRequest {
  readonly event_id: string;
  readonly topics: readonly string[];
  readonly requested_at: string;
}

export interface ArtifactFileVersion {
  readonly mime: string;
  readonly bytes: Uint8Array;
}

export type RouteAnswer =
  | { readonly status: number; readonly payload: unknown }
  | { readonly status: number; readonly body: Uint8Array; readonly type: string | undefined };

type RefusalMember = "candidates" | "changed" | "current" | "hint" | "issues" | "mismatches";

type RefusalMembers = { readonly [Member in RefusalMember]: DispatchServiceErrorShape[Member] } & {
  readonly unguardedBlocks: DispatchServiceErrorShape["unguarded_blocks"];
  readonly deleteCount: DispatchServiceErrorShape["delete_count"];
  readonly queryKey: string | undefined;
  readonly dueAt: string | undefined;
  readonly now: string | undefined;
};

export type StatusChangeOfTree = StatusChangeInput &
  ({ readonly include_children: true } | { readonly unlink_children: true });

export class DispatchServiceError extends Error {
  override readonly name = "DispatchServiceError";
  readonly fromDispatch: boolean = true;
  readonly candidates: DispatchServiceErrorShape["candidates"] | undefined;
  readonly current: DispatchServiceErrorShape["current"] | undefined;
  readonly mismatches: DispatchServiceErrorShape["mismatches"] | undefined;
  readonly issues: DispatchServiceErrorShape["issues"] | undefined;
  readonly changed: DispatchServiceErrorShape["changed"] | undefined;
  readonly unguardedBlocks: DispatchServiceErrorShape["unguarded_blocks"] | undefined;
  readonly deleteCount: DispatchServiceErrorShape["delete_count"] | undefined;
  readonly queryKey: string | undefined;
  readonly dueAt: string | undefined;
  readonly now: string | undefined;
  readonly textRefusal: boolean;
  readonly keptUnderKey: boolean;
  readonly hint: string | undefined;

  constructor(
    readonly code: string,
    readonly status: number,
    message: string,
    details: {
      readonly [Member in keyof RefusalMembers]?: RefusalMembers[Member] | undefined;
    } & {
      readonly textRefusal?: boolean | undefined;
      readonly keptUnderKey?: boolean | undefined;
    } = {},
    readonly retryAfterMs: number | null = null
  ) {
    super(message);
    this.candidates = details.candidates;
    this.current = details.current;
    this.mismatches = details.mismatches;
    this.issues = details.issues;
    this.changed = details.changed;
    this.unguardedBlocks = details.unguardedBlocks;
    this.deleteCount = details.deleteCount;
    this.queryKey = details.queryKey;
    this.dueAt = details.dueAt;
    this.now = details.now;
    this.textRefusal = details.textRefusal ?? false;
    this.keptUnderKey = details.keptUnderKey ?? false;
    this.hint = details.hint;
  }
}

export class DispatchGatewayError extends DispatchServiceError {
  override readonly fromDispatch = false;
  readonly transient: boolean;
  readonly mayHaveReachedDispatch: boolean;

  constructor(
    status: number,
    readonly answer: string,
    readonly advice: string,
    message = `${answer}, so ${advice}.`
  ) {
    super(`HTTP_${status}`, status, message);
    this.transient = gatewayClears(status);
    this.mayHaveReachedDispatch = mayHaveReachedServer(status);
  }
}

const PROXY_CODE_HEADER = "Cipher-Proxy-Code";
const PROXY_FORWARDED_HEADER = "Cipher-Proxy-Forwarded";

export class DispatchProxyRefusalError extends DispatchServiceError {
  override readonly fromDispatch = false;
}

const PROXY_CODE_FORM = /^[A-Z][A-Z0-9_]{0,63}$/;

interface ProxyOwnAnswer {
  readonly code: string;
  readonly left: boolean;
}

function proxyOwnAnswer(response: Response): ProxyOwnAnswer | undefined {
  const forwarded = response.headers.get(PROXY_FORWARDED_HEADER)?.trim().toLowerCase();
  const named = response.headers.get(PROXY_CODE_HEADER)?.trim() ?? "";
  if (forwarded !== "false" && forwarded !== "unknown" && named === "") return undefined;
  return { code: named === "" ? `HTTP_${response.status}` : named, left: forwarded !== "false" };
}

function proxyEvent(status: number, left: boolean): WriteEvent {
  if (left) return "proxy-unsettled";
  return outage(status) ? "proxy-failed" : "proxy-refused";
}

export const CREDENTIAL_ECHOED = "CREDENTIAL_ECHOED";

export class DispatchCredentialEchoError extends DispatchServiceError {
  override readonly fromDispatch = false;

  constructor(status: number) {
    super(
      CREDENTIAL_ECHOED,
      status,
      `The answer had HTTP status ${status} (2xx), so a write may have been made. The body held a credential this command presented. It is not printed. Something in Dispatch's place appears to have echoed the request. Check whether any write took effect before sending it again.`
    );
  }
}

export class DispatchWriteUnsettledError extends Error {
  override readonly name = "DispatchWriteUnsettledError";
  readonly answer: string;

  constructor(
    readonly last: Error,
    readonly attempts: number,
    readonly key: string | undefined,
    unanswered?: string,
    readonly running?: WriteRunning
  ) {
    let answer: string;
    let why =
      (last instanceof DispatchServiceError && mayHaveReachedServer(last.status)) ||
      last instanceof DispatchProxyRefusalError
        ? "an attempt of the write may have reached Dispatch"
        : "an earlier attempt of the write may have reached Dispatch";
    if (last instanceof DispatchGatewayError) {
      answer = last.answer;
      if (last.status < 300) why = "the write may have reached Dispatch behind what answered it";
    } else if (last instanceof DispatchServiceError && last.code === IDEMPOTENCY_KEY_IN_FLIGHT) {
      answer = last.code;
      why = "Dispatch was still running an earlier attempt of the write";
    } else if (last instanceof DispatchServiceError) {
      answer = `${last.code}: ${last.message}`;
      if (last.status >= 500) {
        why = "Dispatch answers a 5xx when a write fails, which can be after it committed";
      }
    } else {
      answer = unanswered ?? last.message;
      why = "an attempt of the write may have reached Dispatch";
    }
    const tried = attempts === 1 ? "its only attempt" : `the last of ${attempts} attempts`;
    const next =
      key === undefined
        ? ": check whether it did before retrying it."
        : ". Dispatch finishes an attempt it received whatever this command does, so read the " +
          "write back before you send it again: a new command sends it under a new key.";
    const bound =
      last instanceof DispatchServiceError && last.fromDispatch
        ? boundEnding(last.code, attempts, key)
        : undefined;
    super(
      bound !== undefined
        ? `${answer} (${tried}): ${bound}`
        : running === undefined
          ? `${answer} (${tried}), and ${why}, so it may or may not have taken effect${next}`
          : `${answer} (${tried}): Dispatch finishes ${finishedWriteText(running.told)} whatever ` +
            `this side does, and the same request sent again under Idempotency-Key ${key} ` +
            "returns its outcome once Dispatch's run ends.",
      { cause: last }
    );
    this.answer = answer;
  }
}

function boundEnding(code: string, attempts: number, key: string | undefined): string | undefined {
  const again =
    key === undefined
      ? "sending it again is safe"
      : `sending it again under Idempotency-Key ${key} is safe`;
  switch (code) {
    case TRANSACTION_TIMEOUT:
      return `Dispatch stopped ${attempts === 1 ? "the write" : "that attempt"} before its commit, so it wrote nothing, and ${again}.`;
    case TRANSACTION_OUTCOME_UNKNOWN:
      return `Dispatch's bound of one server transaction ended while its commit ran, so its outcome is unknown, and ${again}.`;
    case WRITE_CONFLICT:
      return `another write stopped ${attempts === 1 ? "this one" : "that attempt"} before it finished, and ${again}.`;
    default:
      return undefined;
  }
}

export interface WriteRunning {
  readonly told: boolean;
}

export function writeStillRunning(error: unknown): error is DispatchWriteUnsettledError & {
  readonly key: string;
  readonly running: WriteRunning;
} {
  return (
    error instanceof DispatchWriteUnsettledError &&
    error.key !== undefined &&
    error.running !== undefined
  );
}

export function stillRunningText(told: boolean): string {
  return told ? "is still running" : "may still be running";
}

export function finishedWriteText(told: boolean): string {
  return told ? "the write" : "an attempt of the write it received";
}

export class DispatchWriteLandedError extends Error {
  override readonly name = "DispatchWriteLandedError";
  readonly outcome: string;

  constructor(
    readonly code: DispatchLandedCode,
    readonly status: number,
    method: string,
    shownUrl: string,
    options?: ErrorOptions
  ) {
    const lost =
      code === IDEMPOTENCY_ANSWER_NOT_KEPT
        ? "Dispatch gives no copy of its answer, which was too large to keep or holds a comment " +
          "or a message that was deleted, or a document version name a delete replaced"
        : "its answer was lost on the way back";
    const outcome = `${method} ${shownUrl} was made, but ${lost} (${code}), so this command cannot print what it made`;
    super(
      `${outcome}: read it back with \`dispatch read\`, or with the matching list for something it created.`,
      options
    );
    this.outcome = outcome;
  }
}

export class DispatchAnswerNotKeptError extends Error {
  override readonly name = "DispatchAnswerNotKeptError";
  readonly code = IDEMPOTENCY_ANSWER_NOT_KEPT;

  constructor(
    readonly status: number,
    method: string,
    shownUrl: string
  ) {
    super(
      `${method} ${shownUrl} wrote nothing, and Dispatch kept no copy of its answer ` +
        `(${IDEMPOTENCY_ANSWER_NOT_KEPT}), so this command has no answer to print: run it again, ` +
        "which asks under a new key."
    );
  }
}

function asErrorShape(value: unknown): DispatchServiceErrorShape & {
  readonly key?: unknown;
  readonly due_at?: unknown;
  readonly now?: unknown;
} {
  return typeof value === "object" && value !== null ? value : {};
}

function isJson(response: Response): boolean {
  const [type = ""] = (response.headers.get("content-type") ?? "").split(";");
  const mediaType = type.trim().toLowerCase();
  return (
    mediaType === "application/json" ||
    (mediaType.length > "+json".length && mediaType.endsWith("+json"))
  );
}

function addPresentedCredentials(
  credentials: Set<string>,
  headers: Readonly<Record<string, string>>
): void {
  for (const [name, value] of Object.entries(headers)) {
    const header = name.toLowerCase();
    if (header !== "authorization" && header !== "dpop") continue;
    const credential = value.trim();
    if (credential === "") continue;
    credentials.add(credential);
    if (header === "authorization") credentials.add(credential.replace(/^\S+\s+/, ""));
  }
}

function refuseCredentialEcho(
  status: number,
  body: Buffer | string,
  credentials: Iterable<string>
): void {
  for (const credential of credentials) {
    if (body.includes(credential)) throw new DispatchCredentialEchoError(status);
  }
}

function jsonHoldsCredential(payload: unknown, credentials: Iterable<string>): boolean {
  const pending: unknown[] = [payload];
  while (pending.length > 0) {
    const value = pending.pop();
    if (typeof value === "string") {
      for (const credential of credentials) {
        if (value.includes(credential)) return true;
      }
    } else if (value !== null && typeof value === "object") {
      const members = value as Record<string, unknown>;
      for (const key in members) {
        if (!Object.hasOwn(members, key)) continue;
        for (const credential of credentials) {
          if (key.includes(credential)) return true;
        }
        pending.push(members[key]);
      }
    }
  }
  return false;
}

function saysNoRoute(status: number, code: string | undefined, error: string | undefined): boolean {
  return (
    status === 404 &&
    (code === "NOT_FOUND" || code === "NO_ROUTE") &&
    error?.startsWith(NO_ROUTE_MESSAGE_PREFIX) === true
  );
}

async function answersNoRoute(response: Response): Promise<boolean> {
  if (response.status !== 404) {
    void response.body?.cancel().catch(() => undefined);
    return false;
  }
  try {
    const { code, error } = asErrorShape(await response.json());
    return saysNoRoute(response.status, code, error);
  } catch {
    return false;
  }
}

export function isNoRoute(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError && saysNoRoute(error.status, error.code, error.message)
  );
}

export class DispatchNoRouteError extends DispatchServiceError {
  constructor() {
    super("NOT_FOUND", 404, NO_ROUTE_ROLLING_RELEASE_MESSAGE);
  }
}

export function answeredByOlderBuild(error: unknown): boolean {
  return error instanceof DispatchNoRouteError || isNoRoute(error);
}

export function queryKeyUnknown(error: unknown, key: string): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.status === 400 &&
    error.code === "QUERY_KEY_UNKNOWN" &&
    error.queryKey === key
  );
}

export function referencesTimedOut(error: unknown): boolean {
  return error instanceof DispatchServiceError && error.code === "REFERENCES_TIMEOUT";
}

export function refusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    !answeredByOlderBuild(error) &&
    error.status !== 401 &&
    !outage(error.status)
  );
}

export function signInNotAccepted(error: unknown): boolean {
  const last = error instanceof DispatchWriteUnsettledError ? error.last : error;
  if (last instanceof AirlockRefusedError || last instanceof AirlockTunnelRefusedError) {
    return last.status !== 0 && !outage(last.status);
  }
  return last instanceof DispatchServiceError
    ? last.status === 401 || !(last.fromDispatch || outage(last.status))
    : isFinalRefusal(last);
}

export class DispatchUnreachableError extends Error {
  readonly code: string | undefined;

  constructor(
    message: string,
    readonly reachedNothing: boolean,
    readonly failure: string
  ) {
    super(message);
    this.code = /^[A-Z][A-Z0-9_]*$/.test(failure) ? failure : undefined;
  }
}

const PRIORITY_PAGE = 200;

const LIST_PAGE = 200;

const LINKS_PATH = ["api", "v2", "references"];

const LIST_READINGS = 3;

export function listMoved(path: readonly string[]): string {
  return (
    `The list /${path.join("/")} changed during each of ${LIST_READINGS} readings, ` +
    "so this command did not read all of it. Run the command again."
  );
}

const PROJECT_DOCUMENT_PAGE = 200;

const ARTIFACT_REVIEW_PAGE = 200;

const PROJECT_DOCUMENT_PAGES_AT_ONCE = 4;

const PROJECT_DOCUMENT_READINGS = 3;

export class ProjectDocumentsMovedError extends Error {
  override readonly name = "ProjectDocumentsMovedError";

  constructor(project: string) {
    super(
      `The list of project ${project}'s documents changed during each of ${PROJECT_DOCUMENT_READINGS} readings, ` +
        "so this command did not read all of it. Run the command again."
    );
  }
}

async function readProjectDocumentPages(
  readPage: (offset: number, signal: AbortSignal) => Promise<PageOfArtifactV2>
): Promise<ArtifactV2[] | undefined> {
  const others = new AbortController();
  const first = await readPage(0, others.signal);
  const step = PROJECT_DOCUMENT_PAGE - 1;
  const planned = Math.ceil(first.total / step);
  const pages = [first];
  while (pages.length < planned || pages.at(-1)?.items?.length === PROJECT_DOCUMENT_PAGE) {
    const left = Math.max(planned - pages.length, 1);
    const offsets = Array.from(
      { length: Math.min(left, PROJECT_DOCUMENT_PAGES_AT_ONCE) },
      (_, ahead) => (pages.length + ahead) * step
    );
    try {
      pages.push(...(await Promise.all(offsets.map((offset) => readPage(offset, others.signal)))));
    } catch (error) {
      others.abort();
      throw error;
    }
  }
  const documents: ArtifactV2[] = [];
  for (const [index, page] of pages.entries()) {
    const items = page.items ?? [];
    const short = index < pages.length - 1 && items.length < PROJECT_DOCUMENT_PAGE;
    const apart = index > 0 && items[0]?.id !== documents.at(-1)?.id;
    if (short || apart || page.total !== first.total) return undefined;
    documents.push(...(index === 0 ? items : items.slice(1)));
  }
  return documents;
}

export interface AsOfRead {
  readonly asOf?: string | undefined;
  answeredAt?(cut: string): void;
  absent?(pointers: readonly string[]): void;
}

export interface DocumentRead extends AsOfRead {
  retired?(): void;
}

interface RequestRead extends DocumentRead {
  readonly noRouteStands?: boolean;
}

export type CutlessRead = Omit<AsOfRead, "asOf"> & { readonly asOf?: never };

export interface ArtifactListOptions {
  readonly includeDeleted?: boolean;
}

export type DocumentArtifact = Artifact | ArtifactV2;

function newestVersionsOf(read: AsOfRead): { readonly versions?: "latest" } {
  return read.asOf === undefined ? { versions: "latest" } : {};
}

export interface ProjectDocumentListOptions extends ArtifactListOptions {
  readonly reference?: string | undefined;
}

export class AnswerCut implements AsOfRead {
  #cut: string | undefined;
  #absent: readonly string[] | undefined;

  answeredAt(cut: string): void {
    this.#cut = cut;
    this.#absent = undefined;
  }

  absent(pointers: readonly string[]): void {
    this.#absent = pointers;
  }

  leftOut(pointer: string): boolean {
    return this.#absent?.includes(pointer) === true;
  }

  get cut(): string | undefined {
    return this.#cut;
  }
}

export class AsOfNotAnswered extends Error {
  override readonly name = "AsOfNotAnswered";

  constructor(
    readonly route: string,
    readonly cut: string
  ) {
    super(
      `${route} was asked as of ${cut}, and its answer has no ${DISPATCH_AS_OF_HEADER} header: ` +
        "this Dispatch server is older than as_of, so it ignored the cut and answered the " +
        "present. Nothing of that answer was used."
    );
  }
}

function asOfRefusalWords(
  refusal: DispatchServiceError,
  route: string,
  cut: string,
  filledThrough: string | null
): string | undefined {
  const said = `Dispatch said: ${refusal.message}`;
  switch (refusal.code) {
    case DISPATCH_AS_OF_NOT_SERVED:
      return `${route} gives no answer as of ${cut}: it holds no history, or it cannot read one of its parameters at a past time. ${said}`;
    case DISPATCH_INVALID_AS_OF:
      return `Dispatch cannot read ${cut} as a past time. Give one RFC 3339 time that is not later than the time on the server. ${said}`;
    case DISPATCH_AS_OF_SEARCH_NOT_FILLED:
      return filledThrough === null
        ? `Dispatch cannot search as of ${cut} yet: its table of past text reaches no time yet. Search again later. ${said}`
        : `Dispatch cannot search as of ${cut} yet: its table of past text reaches ${filledThrough} only. Search as of that time or earlier, or search again later. ${said}`;
    case DISPATCH_AS_OF_TOKEN_NOT_SERVED:
      return `This token reads Dispatch as of ${cut}, and ${route} gives no answer as of that time: this Dispatch server answers no read at a past time there. ${said}`;
    default:
      return undefined;
  }
}

function reviewNoRouteRefusal(baseUrl: string, route: string): DispatchServiceError {
  const shown = urlForText(baseUrl, DISPATCH_URL_SETTING);
  const health = isCleanUrl(baseUrl) ? `${baseUrl}/healthz` : "/healthz on that server";
  return new DispatchServiceError(
    "NOT_FOUND",
    404,
    `Dispatch at ${shown} answered no route for ${route} each time the review was sent, and an ` +
      "answer of no route records no review. This build is older than that route, and no other " +
      "review route was asked. " +
      `The no-route answer does not name the build; GET ${health} names the commit of the ` +
      "build that answers it, when that build was stamped with one."
  );
}

function resultDryRunNoRouteRefusal(baseUrl: string, route: string): DispatchServiceError {
  return new DispatchServiceError(
    "NOT_FOUND",
    404,
    `Dispatch at ${urlForText(baseUrl, DISPATCH_URL_SETTING)} answered no route for ${route} each ` +
      "time the dry run was sent: this build is older than a result's dry run, so it cannot show " +
      "the result line before the record. Nothing was recorded."
  );
}

export interface ListIssuesOptions {
  readonly order?: "rank";
  readonly project?: string;
  readonly status?: string;
  readonly parent?: string;
  readonly label?: string;
  readonly priority?: readonly (IssuePriority | "none")[];
  readonly updated_since?: string;
  readonly route_status?: IssueRouteStatus;
}

export interface IssuePageRequest {
  readonly limit: number;
  readonly offset: number;
}

export interface SearchOptions {
  readonly project?: string;
  readonly limit?: number;
  readonly offset?: number;
  readonly kind?: readonly SearchResultKind[];
}

export type GraphReferencesQuery = ({ readonly to: string } | { readonly from: string }) & {
  readonly kind?: readonly GraphEdgeKind[];
  readonly dependencyKind?: NonNullable<GraphEdge["dependency_kind"]>;
};

type IssueReadQuery = NonNullable<paths["/api/v2/issues/{key}"]["get"]["parameters"]["query"]>;

type IssueInclude = NonNullable<IssueReadQuery["include"]>[number];

export type IssuePart =
  | "artifacts"
  | Extract<IssueInclude, "children" | "conversation_nodes" | "open_asks" | "progress" | "reach">;

export type IssueWith<Part extends IssuePart = never> = Omit<
  IssueReadV2,
  IssueInclude | "artifacts" | "plan_needed_by" | "start_hold_reason" | "start_wait"
> &
  Required<Pick<IssueReadV2, Part>>;

export type PlacedLink = GraphEdge & { readonly at?: GraphNode };

interface NodeLinks {
  readonly node: GraphNode;
  readonly links: PlacedLink[];
}

interface LinkHolder {
  readonly node: GraphNode;
  readonly links:
    | readonly (Omit<PlacedLink, "direction" | "node"> & { readonly node?: GraphNode })[]
    | null;
}

interface LinksPagedByOffset {
  readonly node: GraphNode;
  readonly items: readonly PlacedLink[] | null;
  readonly total: number;
}

type HoldersPagedByNext = {
  readonly items: readonly LinkHolder[] | null;
  readonly next: string | null;
} & (
  | { readonly to: GraphNode; readonly from: null }
  | { readonly to: null; readonly from: GraphNode }
);

export interface IssueMentionsQuery {
  readonly relation: "mentions_in" | "mentions_out";
  readonly limit: number;
  readonly offset: number;
}

export interface IssueReadOptions {
  readonly events?: number | "all" | undefined;
}

export interface IssueRead<Part extends IssuePart = never> {
  readonly issue: IssueWith<Part>;
  readonly events: DispatchEvent[];
}

export const LIST_KEPT_CHANGING =
  "The list kept changing while it was read. Run the command again.";

type CheckInFields = Pick<
  CheckInView,
  "id" | "thread_id" | "state" | "interval_hours" | "prompt" | "next_due_at"
>;

export type SessionCheckIn = Readonly<
  CheckInFields & { issue_key: string; issue_open: boolean; now: string }
>;
export type SessionCheckIns = { readonly check_ins: readonly SessionCheckIn[] };

function sessionCheckIn(
  { id, thread_id, state, interval_hours, prompt, next_due_at }: CheckInFields,
  issue_key: string,
  issue_open: boolean,
  now: string
): SessionCheckIn {
  return { id, issue_key, thread_id, state, issue_open, interval_hours, prompt, next_due_at, now };
}

export type IssueCheckIn = Readonly<CheckInView & { issue_key: string }>;
export type IssueCheckInRead = { readonly check_in: IssueCheckIn | null };

export class DispatchCheckInsUnsupportedError extends Error {
  constructor() {
    super("Dispatch does not give an issue's check-in");
  }
}

export type CheckInReminder = Readonly<CheckInReminderRecord>;

export type RecordReminderResult =
  | ({ readonly kind: "recorded" } & Readonly<RecordedCheckInReminder>)
  | { readonly kind: "not_due"; readonly due_at: string; readonly now: string }
  | { readonly kind: "answer_unavailable" }
  | { readonly kind: "refused"; readonly code: string };

const CHECK_IN_NOT_DUE = "CHECK_IN_NOT_DUE";

const ISSUE_EVENTS_PAGE_MAX = 200;

export const DISPATCH_TOOL_DEADLINE_MS = 60_000;

export const DISPATCH_IN_PROCESS_DEADLINE_MS = DISPATCH_TOOL_DEADLINE_MS;

export const DISPATCH_CLIENT_USER_AGENT = `dispatch-client/${envoyClientVersion}`;

function requestHeaders(
  headers: Readonly<Record<string, string>>,
  presented: Readonly<Record<string, string>>,
  userAgent: string
): Record<string, string> {
  const sent: Record<string, string> = { ...headers };
  for (const [name, value] of Object.entries(presented)) {
    if (name.toLowerCase() !== "user-agent") sent[name] = value;
  }
  sent["User-Agent"] = userAgent;
  return sent;
}

function requestSignal(signal: AbortSignal | undefined, deadlineMs: number): AbortSignal {
  const deadline = AbortSignal.timeout(deadlineMs);
  return signal === undefined ? deadline : AbortSignal.any([signal, deadline]);
}

export interface DispatchWriteRetry {
  readonly pausesMs: readonly number[];
  readonly withinMs: number;
  readonly queueFullWithinMs: number;
  readonly silenceMs: number;
  readonly inFlightPauseMs: number;
  readonly inFlightWithinMs: number;
  readonly runPauseMs: number;
  readonly runWithinMs: number;
  readonly lastAskAt?: number;
  readonly pause?: (ms: number, signal: AbortSignal) => Promise<void>;
  readonly now?: () => number;
  readonly armSilence?: (ms: number, cut: () => void) => () => void;
}

export const DISPATCH_WRITE_RETRY: DispatchWriteRetry = {
  pausesMs: [1_000, 2_000, 4_000, 8_000],
  withinMs: 30_000,
  queueFullWithinMs: 48_000,
  silenceMs: 20_000,
  inFlightPauseMs: 3_000,
  inFlightWithinMs: 55_000,
  runPauseMs: 10_000,
  runWithinMs: IDEMPOTENCY_RUN_LIMIT_MS + IDEMPOTENCY_LEASE_MS,
};

const LAST_ASKS_PAUSE_MIN_MS = 100;

export interface DispatchRunWait {
  readonly key: string;
  readonly withinMs: number;
  readonly toldRunning: boolean;
}

function pauseFor(ms: number, signal: AbortSignal): Promise<void> {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  if (signal.aborted) {
    reject(signal.reason);
    return promise;
  }
  const stop = (): void => {
    clearTimeout(timer);
    reject(signal.reason);
  };
  const timer = setTimeout(() => {
    signal.removeEventListener("abort", stop);
    resolve();
  }, ms);
  signal.addEventListener("abort", stop, { once: true });
  return promise;
}

function armTimer(ms: number, cut: () => void): () => void {
  const timer = setTimeout(cut, ms);
  return () => clearTimeout(timer);
}

function keyEchoed(response: Response, key: string): boolean {
  return key !== "" && keyNamedBack(response) === key;
}

interface EncodedBody {
  readonly content: string | Uint8Array<ArrayBuffer>;
  readonly type: string;
}

interface ReadRepeat {
  spent: boolean;
}

interface SentRequest {
  readonly answer: Response;
  readonly presentations: readonly Readonly<Record<string, string>>[];
}

interface OneSend {
  readonly answer: Response;
  readonly presented: Readonly<Record<string, string>>;
}

const STREAMED_BODY_MIN = 1 << 20;
const STREAMED_BODY_CHUNK = 64 << 10;

function attemptBody(
  body: EncodedBody,
  headers: Record<string, string>,
  progress: () => void
): Pick<RequestInit, "body" | "headers"> {
  const bytes =
    typeof body.content === "string" ? new TextEncoder().encode(body.content) : body.content;
  if (bytes.byteLength < STREAMED_BODY_MIN) return { body: body.content, headers };
  let sent = 0;
  const stream = new ReadableStream<Uint8Array>({
    pull(controller) {
      progress();
      if (sent >= bytes.byteLength) {
        controller.close();
        return;
      }
      const end = Math.min(sent + STREAMED_BODY_CHUNK, bytes.byteLength);
      controller.enqueue(bytes.subarray(sent, end));
      sent = end;
    },
  });
  return { body: stream, headers: { ...headers, "Content-Length": String(bytes.byteLength) } };
}

class WriteAttemptSilent extends Error {
  override readonly name = "WriteAttemptSilent";

  constructor(silenceMs: number) {
    super(`made no progress for ${silenceMs / 1_000} s, so it was cut off`);
  }
}

function unansweredClause(
  event: WriteEvent,
  request: string,
  last: Error,
  running?: WriteRunning
): string {
  switch (event) {
    case "silence":
      return `${request} ${last.message}`;
    case "body-broken":
      return last.message;
    case "no-credential":
    case "no-credential-final":
      return `${request} could not present its credential for another attempt (${last.message})`;
    case "deadline":
    case "deadline-in-flight":
      return running === undefined
        ? `${request} had no definitive answer when its deadline ended it`
        : `${request} ${stillRunningText(running.told)} on Dispatch, and its deadline ended the wait for its outcome`;
    case "cancelled":
    case "cancelled-in-flight":
      return `${request} was stopped by its caller with no definitive answer`;
    default:
      return `${request} failed on its last attempt (${last.message})`;
  }
}

interface WriteProgress {
  sent: number;
  running: boolean;
  toldRunning: boolean;
}

interface WriteCall {
  readonly key: string;
  readonly row: WriteRow;
  readonly request: string;
  readonly progress: WriteProgress;
  readonly commitsStepsFirst: boolean;
  readonly refusals: readonly RefusalWording[];
  readonly prefer: string | undefined;
  readonly saysWait: boolean;
  readonly checkCredentialEcho: boolean;
}

interface ProxyTransport {
  readonly credential: RequestCredential;
  readonly init: { readonly proxy: string; readonly tls: { readonly ca: string } };
}

function originOf(url: string): string {
  const parsed = new URL(url);
  return `${parsed.protocol}//${parsed.host}`;
}

interface WriteAnswer {
  readonly response: Response;
  readonly malformed: boolean;
  readonly notJson: boolean;
  readonly text: string;
  readonly json: ParsedJson;
  readonly code: string | undefined;
  readonly error: string | undefined;
  readonly replayed: boolean;
  readonly echoed: boolean;
  readonly proxy: ProxyOwnAnswer | undefined;
}

type ParsedJson = { readonly value: unknown } | undefined;

class DuplicateJsonKeyError extends Error {
  override readonly name = "DuplicateJsonKeyError";
}

function firstDuplicateJsonKey(text: string): string | undefined {
  const objects: Set<string>[] = [];
  const member = /[ \t\r\n]*:/y;
  for (let at = 0; at < text.length; at++) {
    const token = text[at];
    if (token === "{") {
      objects.push(new Set());
    } else if (token === "}") {
      objects.pop();
    } else if (token === '"') {
      const start = at++;
      while (at < text.length && text[at] !== '"') {
        at += text[at] === "\\" ? 2 : 1;
      }
      const keys = objects.at(-1);
      member.lastIndex = at + 1;
      if (keys === undefined || !member.test(text)) continue;
      const key: string = JSON.parse(text.slice(start, at + 1));
      if (keys.has(key)) return key;
      keys.add(key);
    }
  }
  return undefined;
}

function parsedJson(
  response: Response,
  text: string,
  credentials: Iterable<string>,
  options: {
    readonly unkeyedWrite?: boolean;
    readonly checkCredentialEcho?: boolean;
    readonly ignoreContentType?: boolean;
  } = {}
): ParsedJson {
  if (text === "" || (!options.ignoreContentType && !isJson(response))) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return undefined;
  }
  if (
    options.checkCredentialEcho &&
    text.includes("\\") &&
    jsonHoldsCredential(value, credentials)
  ) {
    throw new DispatchCredentialEchoError(response.status);
  }
  const duplicate = firstDuplicateJsonKey(text);
  if (duplicate !== undefined) {
    const key = excerpt(JSON.stringify(duplicate).replaceAll("<", "\\u003c"), [...credentials]);
    const error = new DuplicateJsonKeyError(
      `Dispatch answered HTTP ${response.status} with duplicate JSON key ${key}.`
    );
    if (options.unkeyedWrite && (response.ok || mayHaveReachedServer(response.status))) {
      throw new DispatchWriteUnsettledError(error, 1, undefined);
    }
    throw error;
  }
  return { value };
}

interface DispatchRefusal extends RefusalMembers {
  readonly code: string | undefined;
  readonly error: string;
}

function refusalIn(json: ParsedJson): DispatchRefusal | undefined {
  const shape = asErrorShape(json?.value);
  if (typeof shape.error !== "string") return undefined;
  return {
    code: typeof shape.code === "string" ? shape.code : undefined,
    error: shape.error,
    candidates: shape.candidates,
    changed: shape.changed,
    current: shape.current,
    hint: typeof shape.hint === "string" ? shape.hint : undefined,
    issues: shape.issues,
    mismatches: shape.mismatches,
    unguardedBlocks: shape.unguarded_blocks,
    deleteCount: typeof shape.delete_count === "number" ? shape.delete_count : undefined,
    queryKey: typeof shape.key === "string" ? shape.key : undefined,
    dueAt: typeof shape.due_at === "string" ? shape.due_at : undefined,
    now: typeof shape.now === "string" ? shape.now : undefined,
  };
}

interface RefusalWording {
  readonly answered: {
    readonly code: string;
    readonly error?: string;
    readonly errorHolds?: string;
  };
  readonly printed: { readonly code: string; readonly error?: string };
}

const PLAN_DOCUMENT_REFUSALS: readonly RefusalWording[] = [
  { answered: { code: "RUN_REPORT_CONFLICT" }, printed: { code: "STATE_STALE" } },
  { answered: { code: "RUN_REPORT_FORBIDDEN" }, printed: { code: "ROLE_HOLDER_FORBIDDEN" } },
];

const ROUND_TRIP_REFUSALS: readonly RefusalWording[] = [
  { answered: { code: "REQUEST_TOO_LARGE" }, printed: { code: "CAP_EXCEEDED" } },
];

const DOCUMENT_SIZE_REFUSALS: readonly RefusalWording[] = [
  {
    answered: { code: "REQUEST_TOO_LARGE", errorHolds: "document too large to store" },
    printed: { code: "CAP_EXCEEDED" },
  },
];

const EDIT_REFUSALS: readonly RefusalWording[] = [
  ...PLAN_DOCUMENT_REFUSALS,
  ...DOCUMENT_SIZE_REFUSALS,
];

const UPLOAD_REFUSALS: readonly RefusalWording[] = [
  ...PLAN_DOCUMENT_REFUSALS,
  ...ROUND_TRIP_REFUSALS,
];

function missingIssueRefusal(issue: string, error: string): RefusalWording {
  return {
    answered: { code: "ISSUE_NOT_FOUND", error: `no issue ${issue}` },
    printed: { code: "NOT_FOUND", error },
  };
}

const DIRECT_THREAD_WITHOUT_SESSION =
  "a direct conversation is read as a session in it: name yours in ?session=";

function missingMessageRefusals(
  id: string,
  words: readonly string[] = ["no message has the id "]
): readonly RefusalWording[] {
  return [
    ...words.map((errorHolds) => ({
      answered: { code: "MESSAGE_NOT_FOUND", errorHolds },
      printed:
        normalizeUUID(id) === undefined
          ? {
              code: "MESSAGE_ID_INPUT",
              error: "message id must be a whole uuid or a unique prefix of 8 characters or more",
            }
          : { code: "NOT_FOUND", error: "not found" },
    })),
    { answered: { code: "MESSAGE_NOT_FOUND" }, printed: { code: "NOT_FOUND" } },
  ];
}

function missingCommentRefusals(id: string): readonly RefusalWording[] {
  return [
    {
      answered: { code: "COMMENT_NOT_FOUND", errorHolds: "no comment has the id " },
      printed:
        normalizeUUID(id) === undefined
          ? {
              code: "COMMENT_ID_INPUT",
              error: "comment id must be a whole uuid or a unique prefix of 8 characters or more",
            }
          : { code: "NOT_FOUND", error: "not found" },
    },
    { answered: { code: "COMMENT_NOT_FOUND" }, printed: { code: "NOT_FOUND" } },
  ];
}

function inWords(refusal: DispatchRefusal, words: readonly RefusalWording[]): DispatchRefusal {
  const wording = words.find(
    ({ answered }) =>
      answered.code === refusal.code &&
      (answered.error ?? refusal.error) === refusal.error &&
      refusal.error.includes(answered.errorHolds ?? "")
  );
  return { ...refusal, ...wording?.printed };
}

const WAIT_OUT_RETRIES = 2;

const WAIT_OUT_DEFAULT_MS = 1_000;

const WAIT_OUT_JITTER_MS = 250;

const WAIT_OUT_SEND_RESERVE_MS = 1_000;

function refusalError(
  response: Response,
  refusal: DispatchRefusal,
  message = refusal.error,
  keptUnderKey = false
): DispatchServiceError {
  return new DispatchServiceError(
    refusal.code ?? `HTTP_${response.status}`,
    response.status,
    message,
    { ...refusal, textRefusal: response.headers.has(TEXT_REFUSAL_HEADER), keptUnderKey },
    retryAfterMs(response.headers) || null
  );
}

function waitsOut(method: string, status: number, code: string | undefined): boolean {
  if (status === 429) return code === "OVERLOADED" || code === "EDIT_QUEUE_FULL";
  return (
    status === 503 && method === "GET" && (code === "DATABASE_BUSY" || code === "REQUEST_TIMEOUT")
  );
}

async function refusalToWaitOut(
  method: string,
  response: Response,
  unkeyedWrite: boolean,
  credentials: Iterable<string>
): Promise<DispatchRefusal | undefined> {
  const { status } = response;
  if ((status !== 429 && status !== 503) || !isJson(response)) return undefined;
  const text = await response
    .clone()
    .text()
    .catch(() => "");
  const refusal = refusalIn(parsedJson(response, text, credentials, { unkeyedWrite }));
  return refusal !== undefined && waitsOut(method, status, refusal.code) ? refusal : undefined;
}

interface WriteAttempt {
  readonly event: WriteEvent;
  readonly answer?: WriteAnswer;
  readonly failure?: unknown;
  readonly presented?: Readonly<Record<string, string>>;
  readonly credentialFailure?: unknown;
  readonly sent?: {
    readonly as: string | undefined;
    readonly with: Readonly<Record<string, string>>;
    readonly at: number;
  };
  readonly heard?: { readonly retryAfterMs: number };
}

const NULL_BODY_STATUSES: ReadonlySet<number> = new Set([101, 204, 205, 304]);

function canHoldBody(status: number): boolean {
  return status >= 200 && status <= 599 && !NULL_BODY_STATUSES.has(status);
}

async function writeAnswer(
  response: Response,
  echoed: boolean,
  credentials: Iterable<string>,
  checkCredentialEcho: boolean
): Promise<WriteAnswer> {
  if (NULL_BODY_STATUSES.has(response.status)) {
    return {
      response,
      malformed: false,
      notJson: false,
      text: "",
      json: undefined,
      code: undefined,
      error: undefined,
      replayed: response.headers.get(IDEMPOTENCY_REPLAYED_HEADER)?.trim() === "?1",
      echoed,
      proxy: proxyOwnAnswer(response),
    };
  }
  const text = await response.text();
  if (checkCredentialEcho) refuseCredentialEcho(response.status, text, credentials);
  const typed = isJson(response);
  const json = parsedJson(response, text, credentials, { checkCredentialEcho });
  const refusal = response.ok ? undefined : refusalIn(json);
  return {
    response,
    malformed: text !== "" && typed && json === undefined,
    notJson: text === "" || !typed,
    text,
    json,
    code: refusal?.code,
    error: refusal?.error,
    replayed: response.headers.get(IDEMPOTENCY_REPLAYED_HEADER)?.trim() === "?1",
    echoed,
    proxy: proxyOwnAnswer(response),
  };
}

function isStoredKeyAnswer(status: number, code: string | undefined): boolean {
  return (
    (status >= 400 && status < 500 && status !== 401 && !outage(status)) ||
    (status === 503 && code === CHECK_STATES_UNSETTLED)
  );
}

export const RUN_REPORT_PULL_IDENTITY_UNAVAILABLE = "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE";

function storedNothing(status: number, code: string | undefined): boolean {
  return (
    isStoredKeyAnswer(status, code) ||
    (status === 503 &&
      (code === TRANSACTION_TIMEOUT || code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE))
  );
}

function answerEvent(
  answer: WriteAnswer,
  canTellDeadToken: boolean,
  commitsStepsFirst: boolean
): WriteEvent {
  const { status } = answer.response;
  if (answer.proxy !== undefined) return proxyEvent(status, answer.proxy.left);
  if (status >= 200 && status < 300) {
    if (answer.notJson) return "foreign-2xx";
    if (answer.malformed) return "body-malformed";
    return answer.echoed ? "applied" : "foreign-2xx";
  }
  if (status >= 300 && status < 400) return "redirect";
  if (status === 401 && answer.code === BROKER_TOKEN_NOT_ACTIVE) {
    return canTellDeadToken ? "dead-token" : "unjudged";
  }
  if (saysNoRoute(status, answer.code, answer.error)) return "no-route";
  if (status === 401 && answer.echoed) return "uncommitted-401";
  if (tokenNotCheckedAnswer(status, answer.code)) return "try-later";
  const textRefusal =
    answer.error !== undefined && answer.response.headers.has(TEXT_REFUSAL_HEADER);
  if (!textRefusal && retriesUnderKey(status, answer.code)) {
    if (status === 409) return "in-flight";
    if (
      status === 503 &&
      !commitsStepsFirst &&
      answer.echoed &&
      answer.error !== undefined &&
      isIssueCloseRefusal(status, answer.code)
    )
      return "try-later";
    return mayHaveReachedServer(status) ? "may-have-run" : "try-later";
  }
  if (!answer.echoed) return "unjudged";
  if (answer.replayed || answer.code === IDEMPOTENCY_KEY_COMMITTED) return "judged";
  if (!isStoredKeyAnswer(status, answer.code)) return "unjudged";
  if (answer.code === IDEMPOTENCY_KEY_REUSED) return "judged";
  return answer.code === IDEMPOTENCY_KEY_IN_FLIGHT ? "unjudged" : "judged";
}

function credentialEvent(error: unknown): WriteEvent {
  return error instanceof TradeRetryingError ? "no-credential" : "no-credential-final";
}

function stoppedEvent(
  limit: AbortSignal,
  inFlight: boolean,
  error: unknown
): WriteEvent | undefined {
  const reason: unknown = limit.aborted ? limit.reason : error;
  const name = reason instanceof Error || reason instanceof DOMException ? reason.name : "";
  if (name === "TimeoutError") return inFlight ? "deadline-in-flight" : "deadline";
  if (limit.aborted || name === "AbortError") return inFlight ? "cancelled-in-flight" : "cancelled";
  return undefined;
}

function bodyInterruption(
  limit: AbortSignal,
  error: unknown,
  request: string,
  status: number
): { readonly event: WriteEvent; readonly failure: unknown } {
  const stop = stoppedEvent(limit, true, error);
  if (stop !== undefined) return { event: stop, failure: error };
  if (error instanceof DuplicateJsonKeyError) {
    return { event: "body-malformed", failure: error };
  }
  return {
    event: "body-broken",
    failure: new Error(`${request} lost the body of its ${status} answer (${errorClass(error)})`),
  };
}

const PROXY_REQUEST_NOT_ALLOWED = "REQUEST_NOT_ALLOWED";

const REVIEW_NOT_IN_APPROVE_RULE =
  ". The secrets broker's `approve` rule must hold POST /api/v2/artifacts/, and until it does, a new `dispatch review` is refused in the same way.";

const BROKER_TOKEN_NOT_ACTIVE = "BROKER_TOKEN_NOT_ACTIVE";

export async function tokenNotLive(response: Response): Promise<boolean> {
  if (response.status !== 401 || !isJson(response)) return false;
  const text = await response
    .clone()
    .text()
    .catch(() => "");
  try {
    return asErrorShape(parsedJson(response, text, [])?.value).code === BROKER_TOKEN_NOT_ACTIVE;
  } catch (error) {
    if (error instanceof DuplicateJsonKeyError) return false;
    throw error;
  }
}

function whyNotAPage(answer: unknown): string | undefined {
  let what: string;
  if (Array.isArray(answer)) {
    what =
      `a bare array of ${answer.length} entries, the unpaged listing, which means that Dispatch ` +
      "is older than sjawhar/legion#1612 or that change has regressed";
  } else if (answer === null || typeof answer !== "object") {
    what = answer === null ? "null" : `a ${typeof answer}`;
  } else {
    const fields = answer as Partial<Record<keyof IssueSummaryPage, unknown>>;
    const lacking = [
      ...(Array.isArray(fields.issues) ? [] : ["an issues array"]),
      ...(["total", "limit", "offset"] as const)
        .filter((name) => typeof fields[name] !== "number")
        .map((name) => `a numeric ${name}`),
    ];
    if (lacking.length === 0) return undefined;
    what = `an object without ${lacking.join(" or ")}`;
  }
  return (
    `${what}. Retrying will not help: the same request gets the same answer until that ` +
    "Dispatch is upgraded or fixed."
  );
}

function whyNotAnArray(answer: unknown): string {
  if (answer === null) return "null";
  if (typeof answer !== "object") return `a ${typeof answer}`;
  if ("issues" in answer && Array.isArray(answer.issues)) {
    return "a page, so this Dispatch pages a request that carries no limit and no offset";
  }
  return "an object that is not the listing";
}

const GATEWAY_PAGE = "which looks like a proxy or gateway page rather than Dispatch's own answer";

function gatewayAdvice(writes: boolean, status: number): string {
  if (!gatewayClears(status)) {
    return "a retry gets the same answer until the Dispatch URL, or whatever answers in its place, is fixed";
  }
  if (!writes || (status >= 200 && status < 300)) return "a retry may succeed";
  return mayHaveReachedServer(status)
    ? "the write may or may not have reached Dispatch: check whether it took effect before retrying it"
    : "the write did not reach Dispatch, and a retry may succeed";
}

function gatewayClears(status: number): boolean {
  return outage(status) || (status >= 200 && status < 300);
}

interface UnkeyedRequest {
  readonly method: "GET" | DispatchApiMethod;
  readonly writes: boolean;
}

const UNKEYED_REQUESTS = {
  GET: { method: "GET", writes: false },
  POST: { method: "POST", writes: true },
  PUT: { method: "PUT", writes: true },
  PATCH: { method: "PATCH", writes: true },
  DELETE: { method: "DELETE", writes: true },
  deliveryRankAcross: { method: "POST", writes: false },
  deliveryRank: { method: "POST", writes: false },
} as const satisfies Readonly<Record<string, UnkeyedRequest>>;

type JsonRequest = Exclude<keyof typeof UNKEYED_REQUESTS, "POST" | "PATCH" | "DELETE">;

type WriteMethod = DispatchApiMethod;

interface WriteOptions {
  readonly query?: object | undefined;
  readonly key?: string | undefined;
  readonly via?: ProxyTransport | undefined;
  readonly beforeSend?: (() => void) | undefined;
  readonly commitsStepsFirst?: boolean | undefined;
  readonly refusals?: readonly RefusalWording[] | undefined;
  readonly signal?: AbortSignal | undefined;
  readonly prefer?: string | undefined;
  readonly saysWait?: boolean | undefined;
  readonly checkCredentialEcho?: boolean | undefined;
}

export const DISPATCH_ANSWER_LOST = "ANSWER_LOST";

export type DispatchLandedCode = IdempotencyLandedCode | typeof DISPATCH_ANSWER_LOST;

export class DispatchAnswerMissingError extends Error {
  override readonly name = "DispatchAnswerMissingError";
  readonly code = DISPATCH_ANSWER_LOST;

  constructor(
    readonly status: number,
    method: string,
    url: string,
    options?: ErrorOptions
  ) {
    super(
      `${method} ${url} answered ${status} without the answer it asks for ` +
        `(${DISPATCH_ANSWER_LOST}); it stores nothing, so nothing was made, and asking again is safe.`,
      options
    );
  }
}

export class DispatchEmptyPathError extends Error {
  override readonly name = "DispatchEmptyPathError";

  constructor(path: readonly string[]) {
    const route = path
      .map((segment) =>
        segment === ""
          ? "{empty}"
          : pathNamesNothingPattern.test(segment)
            ? `{${JSON.stringify(segment)}}`
            : segment
      )
      .join("/");
    super(
      `/${route} holds a value that names nothing where the call names what it is about (empty, only white space, or only dots and slashes, which name no step of a path), so nothing was sent: a variable that gives it may be empty or unset`
    );
  }
}

const PROXY_TUNNEL_REFUSED = /: (\d{3}) ?(.*)$/;

export class AirlockTunnelRefusedError extends Error {
  override readonly name = "AirlockTunnelRefusedError";
  readonly code = "AIRLOCK_TUNNEL_REFUSED";

  constructor(
    readonly status: number,
    readonly reason: string,
    readonly proxyCode: string | undefined,
    options?: ErrorOptions
  ) {
    const said = status === 0 ? reason : `${status}${reason === "" ? "" : ` ${reason}`}`;
    super(
      `the airlock proxy refused the connection (${said}); nothing was sent to Dispatch`,
      options
    );
  }
}

function tunnelRefusal(error: unknown): AirlockTunnelRefusedError | undefined {
  if (!(error instanceof Error) || Reflect.get(error, "code") !== "ERR_PROXY_TUNNEL") {
    return undefined;
  }
  const headers: unknown = Reflect.get(error, "headers");
  const named = headers instanceof Headers ? (headers.get(PROXY_CODE_HEADER)?.trim() ?? "") : "";
  const proxyCode = PROXY_CODE_FORM.test(named) ? named : undefined;
  const said = PROXY_TUNNEL_REFUSED.exec(error.message);
  return said === null
    ? new AirlockTunnelRefusedError(0, error.message, proxyCode, { cause: error })
    : new AirlockTunnelRefusedError(Number(said[1]), said[2]?.trim() ?? "", proxyCode, {
        cause: error,
      });
}

function connectionBroke(error: unknown): boolean {
  if (error instanceof DispatchUnreachableError) return !error.reachedNothing;
  return fetchFailed(error) && !(error instanceof AirlockTunnelRefusedError);
}

export class AirlockRefusedError extends Error {
  override readonly name = "AirlockRefusedError";

  constructor(
    readonly status: number,
    readonly code: string,
    readonly body: string
  ) {
    super(`the airlock proxy answered ${status} ${code} itself, and sent nothing on: ${body}`);
  }
}

class AirlockOutcomeUnknownError extends Error {
  override readonly name = "AirlockOutcomeUnknownError";

  constructor(
    readonly status: number,
    readonly code: string,
    readonly body: string
  ) {
    super(
      `the airlock proxy answered ${status} ${code} itself after the write may have reached Dispatch: ${body}`
    );
  }
}

const TOKEN_NOT_CHECKED: Readonly<Partial<Record<string, number>>> = {
  BROKER_TOKEN_RATE_LIMITED: 429,
  BROKER_UNAVAILABLE: 503,
  PROOF_STORE_UNAVAILABLE: 503,
};

function tokenNotCheckedAnswer(status: number, code: string | undefined): boolean {
  return code !== undefined && TOKEN_NOT_CHECKED[code] === status;
}

export function tokenNotChecked(error: unknown): error is DispatchServiceError {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    tokenNotCheckedAnswer(error.status, error.code)
  );
}

export function writeOutcomeUnknown(error: unknown): boolean {
  if (error instanceof DispatchWriteUnsettledError) return true;
  if (error instanceof DispatchGatewayError) return error.mayHaveReachedDispatch;
  if (error instanceof DispatchProxyRefusalError) return false;
  if (error instanceof DispatchServiceError) {
    return (
      error.status >= 500 &&
      !(error.fromDispatch && storedNothing(error.status, error.code)) &&
      !tokenNotChecked(error)
    );
  }
  return false;
}

export function writeMayBeStored(error: unknown): boolean {
  return error instanceof DispatchWriteLandedError || writeOutcomeUnknown(error);
}

function keyNamedBack(response: Response): string {
  return (response.headers.get(IDEMPOTENCY_KEY_HEADER)?.trim() ?? "").replace(/^"(.*)"$/, "$1");
}

export const TOKEN_EXPIRES_HEADER = "Dispatch-Token-Expires";

export interface TokenExpiry {
  readonly text: string;
  readonly at: number;
}

export function tokenExpiryOf(answer: Response): TokenExpiry | undefined {
  const text = answer.headers.get(TOKEN_EXPIRES_HEADER)?.trim() ?? "";
  const at = rfc3339Millis(text);
  return at === undefined ? undefined : { text, at };
}

export function readingTokenExpiry(
  fetchImpl: typeof fetch,
  told: (expiry: TokenExpiry) => void
): typeof fetch {
  return Object.assign(
    async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
      const answer = await fetchImpl(input, init);
      const expiry = tokenExpiryOf(answer);
      if (expiry !== undefined) told(expiry);
      return answer;
    },
    { preconnect: fetchImpl.preconnect }
  );
}

const WRITE_RECIPIENTS_PREFERENCE = 'return=representation; include="dispatch-recipients"';
const MILESTONES_UNSUPPORTED =
  "This Dispatch server does not support milestones yet, so nothing was saved.";

export interface DispatchClientOptions {
  readonly signal?: AbortSignal | undefined;
  readonly deadlineMs?: number | undefined;
  readonly writeRetry?: DispatchWriteRetry | undefined;
  readonly sleep?: Sleep | undefined;
  readonly retryNoRoute?: boolean | undefined;
  readonly userAgent?: string | undefined;
  readonly onRunWait?: ((wait: DispatchRunWait) => void) | undefined;
}

export type IssueNeedsMember = "needs_add" | "needs_remove";

export type AskOwner =
  | { readonly kind: "issue"; readonly issue: string }
  | { readonly kind: "document"; readonly id: string };

export type HeldReason = "record_unsaved";

export class DispatchClient {
  readonly #baseUrl: string;
  readonly #resolvedIssues = new Map<string, Promise<string>>();
  readonly #olderServerDocuments = new Map<string, readonly Artifact[]>();
  #referenceRefused = false;
  #signal: AbortSignal;
  readonly #stop: AbortSignal | undefined;
  #extendable: boolean;
  readonly #onRunWait: ((wait: DispatchRunWait) => void) | undefined;
  readonly #credential: RequestCredential;
  readonly #sent = new SentTokens();
  readonly #sleep: Sleep;
  readonly #retryNoRoute: boolean;
  readonly #userAgent: string;
  readonly writeRetry: DispatchWriteRetry;
  #madeAt: number;
  #deadlineAt: number;
  readonly #fetch: typeof fetch;

  constructor(
    baseUrl: string,
    credential: RequestCredential,
    readonly fetchImpl: typeof fetch = fetch,
    options: DispatchClientOptions = {}
  ) {
    this.#credential = credential;
    this.#baseUrl = holdUrlUserinfo(withoutTrailingSlashes(baseUrl));
    const shown = urlForText(this.#baseUrl, DISPATCH_URL_SETTING);
    this.#fetch = Object.assign(
      async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
        try {
          return await fetchImpl(input, { ...init, redirect: "manual", keepalive: false });
        } catch (error) {
          const tunnel = tunnelRefusal(error);
          if (tunnel !== undefined) throw tunnel;
          if (init?.signal?.aborted === true) throw error;
          if (fetchFailed(error)) {
            throw new DispatchUnreachableError(
              `Dispatch at ${shown} is unreachable: ${errorClass(error)}. If the Dispatch URL changed, restart this agent process so it picks up the new configuration.`,
              reachedNothing(error),
              errorClass(error)
            );
          }
          throw error;
        }
      },
      { preconnect: fetchImpl.preconnect }
    );
    const deadlineMs = options.deadlineMs ?? DISPATCH_TOOL_DEADLINE_MS;
    this.#signal = requestSignal(options.signal, deadlineMs);
    this.#extendable = options.deadlineMs === undefined;
    this.#stop = options.signal;
    this.#onRunWait = options.onRunWait;
    this.#deadlineAt = performance.now() + deadlineMs;
    this.writeRetry = options.writeRetry ?? DISPATCH_WRITE_RETRY;
    this.#sleep = options.sleep ?? sleep;
    this.#retryNoRoute = options.retryNoRoute ?? true;
    this.#userAgent = options.userAgent ?? DISPATCH_CLIENT_USER_AGENT;
    this.#madeAt = this.#now();
  }

  get token(): string {
    return this.#credential.secret();
  }

  async issue(
    input: CreateIssueInput
  ): Promise<WithWriteRecipients<Advised<Issue>> & { created: boolean }> {
    const answer = await this.#writeAnswer<Advised<Issue>>(
      "POST",
      ["api", "v2", "issues"],
      WRITE_ROWS.issue,
      input
    );
    return { ...answer.payload, created: answer.status === 201 };
  }

  async resolveIssue(issueReference: string, read: AsOfRead = {}): Promise<string> {
    return this.#resolveIssue(issueReference, read);
  }

  async listIssuePage(
    options: ListIssuesOptions,
    page: IssuePageRequest,
    read: AsOfRead = {}
  ): Promise<IssueSummaryPage> {
    const path = ["api", "v1", "issues"];
    const query = { ...options, limit: page.limit, offset: page.offset };
    const answer: unknown = await this.#read(path, query, read);
    const refusal = whyNotAPage(answer);
    if (refusal === undefined) return answer as IssueSummaryPage;
    const url = requestForText(
      this.#baseUrl,
      this.#url(path, query, read.asOf),
      DISPATCH_URL_SETTING
    );
    throw new Error(
      `GET ${url} asked for a page ({issues, total, limit, offset}) and got ${refusal}`
    );
  }

  async listAllIssues(options: ListIssuesOptions, read: AsOfRead = {}): Promise<IssueSummary[]> {
    const path = ["api", "v1", "issues"];
    const query = { ...options };
    const answer: unknown = await this.#read(path, query, read);
    if (Array.isArray(answer)) return answer as IssueSummary[];
    const url = requestForText(
      this.#baseUrl,
      this.#url(path, query, read.asOf),
      DISPATCH_URL_SETTING
    );
    throw new Error(`GET ${url} asked for the unpaged listing and got ${whyNotAnArray(answer)}.`);
  }

  async listIssueArtifacts(
    issue: string,
    read: AsOfRead = {},
    { includeDeleted = false }: ArtifactListOptions = {}
  ): Promise<Artifact[]> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "artifacts"],
      { ...(includeDeleted ? { include_deleted: "true" } : {}), ...newestVersionsOf(read) },
      read
    );
  }

  async markdownRoundTrip(markdown: string, newDocument = false): Promise<string> {
    return this.#roundTrip(
      ["api", "v2", "markdown-round-trips"],
      WRITE_ROWS.markdownRoundTrip,
      { markdown },
      newDocument
    );
  }

  async fileRoundTrip(bytes: Uint8Array, newDocument = false): Promise<string> {
    const file = Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString("base64");
    return this.#roundTrip(
      ["api", "v2", "markdown-file-round-trips"],
      WRITE_ROWS.fileRoundTrip,
      { file },
      newDocument
    );
  }

  async #roundTrip(
    path: readonly string[],
    row: WriteRow,
    body: MarkdownRoundTripInput | FileRoundTripInput,
    newDocument: boolean
  ): Promise<string> {
    const answer: MarkdownRoundTripResponse = await this.#writingNothing(
      "POST",
      path,
      row,
      newDocument ? { ...body, new_document: true } : body,
      { refusals: ROUND_TRIP_REFUSALS }
    );
    return answer.markdown;
  }

  async listProjectArtifacts(
    project: string,
    unlinked = false,
    read: AsOfRead = {},
    { includeDeleted = false }: ArtifactListOptions = {}
  ): Promise<Artifact[]> {
    return this.#read(
      ["api", "v1", "projects", project, "artifacts"],
      {
        ...(unlinked ? { unlinked: "true" } : {}),
        ...(includeDeleted ? { include_deleted: "true" } : {}),
      },
      read
    );
  }

  async listProjectDocuments(
    project: string,
    { reference, includeDeleted = false }: ProjectDocumentListOptions = {}
  ): Promise<readonly DocumentArtifact[]> {
    if (reference !== undefined && !this.#referenceRefused) {
      try {
        return await this.#projectDocuments(project, includeDeleted, reference);
      } catch (error) {
        if (!queryKeyUnknown(error, "reference")) throw error;
        this.#referenceRefused = true;
      }
    }
    if (!this.#referenceRefused) return await this.#projectDocuments(project, includeDeleted);
    const list = `${project} ${includeDeleted}`;
    const documents =
      this.#olderServerDocuments.get(list) ??
      (await this.listProjectArtifacts(project, true, {}, { includeDeleted }));
    this.#olderServerDocuments.set(list, documents);
    return reference === undefined
      ? documents
      : documents.filter(({ id, slug, name }) => [id, slug, name].includes(reference));
  }

  async #projectDocuments(
    project: string,
    includeDeleted: boolean,
    reference?: string
  ): Promise<readonly ArtifactV2[]> {
    for (let reading = 1; reading <= PROJECT_DOCUMENT_READINGS; reading++) {
      const documents = await readProjectDocumentPages((offset, signal) =>
        this.#read<PageOfArtifactV2>(
          ["api", "v2", "projects", project, "artifacts"],
          {
            issue: "none",
            ...(reference === undefined ? {} : { reference }),
            ...(includeDeleted ? { include_deleted: "true" } : {}),
            limit: PROJECT_DOCUMENT_PAGE,
            offset,
          },
          {},
          signal
        )
      );
      if (documents !== undefined) return documents;
    }
    throw new ProjectDocumentsMovedError(project);
  }

  async projectIssues(project: string, status: string): Promise<readonly IssueListItemV2[]> {
    return this.#everyRow<IssueListItemV2>(
      ["api", "v2", "projects", project, "issues"],
      ({ key }) => key,
      { status }
    );
  }

  async projectArtifact(
    project: string,
    input: CreateArtifactInput,
    key?: string
  ): Promise<DocumentAdvised<ArtifactUploadV2>> {
    return this.#upload(
      ["api", "v2", "projects", project, "artifacts"],
      input,
      WRITE_ROWS.projectArtifact,
      key
    );
  }

  async getProjectArtifact(
    project: string,
    slug: string,
    read: DocumentRead = {}
  ): Promise<Artifact> {
    return this.#read(["api", "v1", "projects", project, "artifacts", slug], undefined, read);
  }

  async agentArtifact(
    sessionId: string,
    input: CreateArtifactInput
  ): Promise<Advised<ArtifactUploadV2>> {
    return this.#upload(
      ["api", "v2", "agents", sessionId, "artifacts"],
      input,
      WRITE_ROWS.agentArtifact
    );
  }

  async getAgentArtifact(sessionId: string, slug: string, read: AsOfRead = {}): Promise<Artifact> {
    return this.#read(["api", "v1", "agents", sessionId, "artifacts", slug], undefined, read);
  }

  async getIssueArtifact(issue: string, slug: string, read: DocumentRead = {}): Promise<Artifact> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "artifacts", slug],
      undefined,
      read
    );
  }

  async search(
    query: string,
    options: SearchOptions = {},
    read: AsOfRead = {}
  ): Promise<SearchResponse> {
    const request = { q: query, ...options };
    const path = everyBuildReadsSearch({ ...request, as_of: read.asOf })
      ? ["api", "v1", "search"]
      : ["api", "v1", "search", "results"];
    return this.#read(path, request, read);
  }

  async related(project: string, input: RelatedCheckInput): Promise<Suggestions> {
    return this.#writingNothing(
      "POST",
      ["api", "v2", "projects", project, "related-searches"],
      WRITE_ROWS.related,
      input,
      { query: { include: "other_projects" } }
    );
  }

  async deliveryRankAcross(
    input: DeliveryRankOrderRequest
  ): Promise<DeliveryRankOrder | DeliveryRankOrderUnread> {
    return this.#json("deliveryRankAcross", ["api", "v1", "delivery-rank"], input);
  }

  async deliveryRank(
    project: string,
    input: DeliveryRankRequest
  ): Promise<DeliveryRankDecision | DeliveryRankUnread> {
    return this.#json("deliveryRank", ["api", "v1", "projects", project, "delivery-rank"], input);
  }

  async getIssue<Part extends IssuePart>(
    issue: string,
    parts: readonly Part[],
    read: AsOfRead = {}
  ): Promise<IssueWith<Part>> {
    const include = parts.filter((part) => part !== "artifacts");
    return this.#read(
      ["api", "v2", "issues", await this.#resolveIssue(issue, read)],
      { ...(include.length < parts.length ? {} : { exclude: "artifacts" }), include },
      read
    );
  }

  async updateIssue(
    issue: string,
    input: UpdateIssueInput
  ): Promise<WithWriteRecipients<Advised<Issue>> & IssueNeedsAnswer> {
    return this.#write(
      "PATCH",
      ["api", "v2", "issues", await this.#resolveIssue(issue)],
      input.components === undefined ? WRITE_ROWS.updateIssue : WRITE_ROWS.updateIssueComponents,
      input
    );
  }

  async changeIssueStatus(
    issue: string,
    input: StatusChangeOfTree
  ): Promise<WithWriteRecipients<StatusChangeAnswer>> {
    return this.#write(
      "PATCH",
      ["api", "v2", "issues", await this.#resolveIssue(issue)],
      WRITE_ROWS.changeIssueStatus,
      input,
      { commitsStepsFirst: true }
    );
  }

  async dryRunStatusChange(issue: string, input: StatusChangeInput): Promise<void> {
    await this.#writingNothing(
      "PATCH",
      ["api", "v2", "issues", await this.#resolveIssue(issue)],
      WRITE_ROWS.dryRunStatusChange,
      { ...input, dry_run: true }
    );
  }

  async closeIssue(issue: string, input: VerifiedCloseRequest): Promise<VerifiedCloseRecord> {
    const key = encodeURIComponent(await this.#resolveIssue(issue));
    const answer = await this.#route("POST", `/api/v2/issues/${key}/close`, JSON.stringify(input));
    if ("body" in answer) {
      throw new Error(
        `Dispatch answered the close of ${issue} with ${answer.body.byteLength} bytes that are not its JSON close record`
      );
    }
    return answer.payload as VerifiedCloseRecord;
  }

  async claimIssue(
    issue: string,
    input: { readonly actor?: Actor } = {}
  ): Promise<WithWriteRecipients<ClaimedIssue>> {
    return this.#write(
      "PUT",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "claim"],
      WRITE_ROWS.claimIssue,
      input
    );
  }

  async releaseIssueClaim(
    issue: string,
    input: { readonly actor?: Actor } = {}
  ): Promise<WithWriteRecipients<ClaimedIssue>> {
    return this.#write(
      "DELETE",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "claim"],
      WRITE_ROWS.releaseIssueClaim,
      input
    );
  }

  async listMilestones(issue: string): Promise<{ milestones: MilestoneRead[] }> {
    const key = await this.#resolveIssue(issue);
    try {
      const { milestones } = await this.#json<{ milestones: MilestoneRead[] }>(
        "GET",
        ["api", "v2", "issues", key],
        undefined,
        { include: "milestones", exclude: "artifacts" }
      );
      return { milestones };
    } catch (error) {
      if (
        error instanceof DispatchServiceError &&
        error.status === 400 &&
        error.code === "INVALID_QUERY"
      ) {
        throw new Error(MILESTONES_UNSUPPORTED, { cause: error });
      }
      throw error;
    }
  }

  async putMilestone(
    issue: string,
    id: string,
    { actor, ...fields }: MilestoneInput & { actor?: Actor }
  ): Promise<WithWriteRecipients<MilestoneWritten & { created: boolean }>> {
    return this.#writeMilestone(issue, id, fields, actor);
  }

  async removeMilestone(
    issue: string,
    id: string,
    { actor }: { actor: Actor }
  ): Promise<WithWriteRecipients<MilestoneRead>> {
    return this.#writeMilestone(issue, id, null, actor);
  }

  async #writeMilestone<T extends MilestoneRead>(
    issue: string,
    id: string,
    fields: MilestoneInput | null,
    actor: Actor | undefined
  ): Promise<WithWriteRecipients<T>> {
    const key = await this.#resolveIssue(issue);
    const change = fields === null ? WRITE_ROWS.removeMilestone : WRITE_ROWS.putMilestone;
    const sameIssue = (writtenKey: string) => writtenKey.toUpperCase() === key.toUpperCase();
    const row = z.object({
      key: z.string().refine(sameIssue),
      milestones: z.array(WRITE_ROWS.removeMilestone),
      milestones_change: z.object({ [id]: change.refine((milestone) => milestone.id === id) }),
    });
    const ordinaryIssue = WRITE_ROWS.updateIssue.refine(
      (issue) => sameIssue(issue.key) && !Object.hasOwn(issue, "milestones_change")
    );
    const { milestones_change, write_recipients } = await this.#write<
      WithWriteRecipients<{ milestones_change?: Record<string, T> }>
    >(
      "PATCH",
      ["api", "v2", "issues", key],
      z.union([row, ordinaryIssue]),
      { actor, milestones: { [id]: fields } },
      { prefer: WRITE_RECIPIENTS_PREFERENCE, checkCredentialEcho: true }
    );
    if (milestones_change === undefined) throw new Error(MILESTONES_UNSUPPORTED);
    const written = milestones_change[id] as T;
    return write_recipients === undefined ? written : { ...written, write_recipients };
  }

  async getIssueEvents(
    issue: string,
    after = 0,
    limit = ISSUE_EVENTS_PAGE_MAX,
    read: AsOfRead = {}
  ): Promise<DispatchEvent[]> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "events"],
      { after, limit },
      read
    );
  }

  async read<Part extends IssuePart>(
    issueReference: string,
    parts: readonly Part[],
    options: IssueReadOptions = {},
    read: AsOfRead = {}
  ): Promise<IssueRead<Part>> {
    const issueKey = await this.#resolveIssue(issueReference, read);
    const issue = await this.getIssue(issueKey, parts, read);
    const requested = options.events;
    const count =
      requested === undefined
        ? DEFAULT_ISSUE_READ_EVENTS
        : requested === "all"
          ? issue.last_seq
          : Math.min(requested, issue.last_seq);
    const events: DispatchEvent[] = [];
    let after = Math.max(0, issue.last_seq - count);
    while (events.length < count) {
      const limit = Math.min(ISSUE_EVENTS_PAGE_MAX, count - events.length);
      const page = await this.getIssueEvents(issueKey, after, limit, read);
      events.push(...page);
      const last = page.at(-1);
      if (page.length < limit || last === undefined || events.length >= count) break;
      if (last.seq <= after) {
        throw new Error(
          `GET /api/v1/issues/${issueKey}/events?after=${after} answered no event after seq ${after}`
        );
      }
      after = last.seq;
    }
    return { issue, events };
  }

  async compareAsk(
    owner: AskOwner,
    input: CreateAskInput,
    signal: AbortSignal
  ): Promise<AskVerdict> {
    const target =
      owner.kind === "issue"
        ? ["issues", await this.#resolveIssue(owner.issue)]
        : ["artifacts", owner.id];
    const url = this.#url(["api", "v2", ...target, "asks"], { dry_run: true });
    const body = { content: JSON.stringify(input), type: "application/json" };
    const { answer } = await this.#sendOnce(
      "POST",
      url,
      body,
      "application/json",
      signal,
      undefined,
      false,
      []
    );
    return this.#response("POST", url, answer, false);
  }

  async ask(
    issue: string,
    input: CreateAskInput
  ): Promise<WithWriteRecipients<Advised<CreatedAskV2 & ComparedAsk>>> {
    return this.#write(
      "POST",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "asks"],
      WRITE_ROWS.ask,
      input
    );
  }

  async openAsks(
    sessionID: string,
    since?: string,
    read: AsOfRead = {}
  ): Promise<OpenAsksResponse> {
    return this.#read(
      ["api", "v1", "asks", "open"],
      { author_session: sessionID, ...(since === undefined ? {} : { since }) },
      read
    );
  }

  async openAsksForProject(project: string, read: AsOfRead = {}): Promise<OpenAsksResponse> {
    return this.#read(["api", "v1", "asks", "open"], { project }, read);
  }

  async priorities(projects: readonly string[] = []): Promise<PrioritiesV2> {
    const read = (offset: number) =>
      this.#json<PrioritiesV2>("GET", ["api", "v2", "priorities"], undefined, {
        project: projects,
        include: "fault_issues",
        limit: PRIORITY_PAGE,
        offset,
      });
    const first = await read(0);
    const items = [...(first.items ?? [])];
    while (items.length < first.total) {
      const { items: next } = await read(items.length);
      if (next === null || next.length === 0) break;
      items.push(...next);
    }
    return { ...first, items };
  }

  async sessionAnswers(
    sessionID: string,
    options: {
      readonly since?: string;
      readonly maxChars?: number;
      readonly commandOutcomes?: boolean;
      readonly targetedComments?: boolean;
      readonly signal?: AbortSignal;
    } = {},
    read: AsOfRead = {}
  ): Promise<
    Omit<SessionAnswersResponse, "items" | "total"> &
      Partial<Pick<SessionAnswersResponse, "items" | "total">>
  > {
    return this.#read(
      ["api", "v1", "agents", sessionID, "answers"],
      {
        ...(options.since === undefined ? {} : { since: options.since }),
        ...(options.maxChars === undefined ? {} : { max_chars: options.maxChars }),
        ...(options.commandOutcomes === undefined
          ? {}
          : { command_outcomes: options.commandOutcomes }),
        ...(options.targetedComments === undefined
          ? {}
          : { targeted_comments: options.targetedComments }),
      },
      read,
      options.signal
    );
  }

  async agentStates(sessions: readonly string[]): Promise<readonly AgentStateRow[]> {
    const named = [...new Set(sessions)].filter(referenceTargetFits);
    const pages = await Promise.all(
      Array.from({ length: Math.ceil(named.length / KNOWN_SESSIONS_MAX) }, (_, page) =>
        this.#json<PageOfAgentStateRow>("GET", ["api", "v2", "agents", "states"], undefined, {
          id: named.slice(page * KNOWN_SESSIONS_MAX, (page + 1) * KNOWN_SESSIONS_MAX),
        })
      )
    );
    return pages.flatMap((page) => page.items ?? []);
  }

  async whoami(): Promise<WhoamiResponse> {
    return this.#json("GET", ["api", "v1", "whoami"]);
  }

  async limits(): Promise<DispatchLimitSet> {
    const { limits } = await this.#json<SchemaRead>("GET", ["api", "v2", "schema"]);
    return limits;
  }

  async readRoute(path: string, read: CutlessRead = {}): Promise<RouteAnswer> {
    return this.#route("GET", path, undefined, read);
  }

  async sendRoute(method: DispatchApiMethod, path: string, body?: string): Promise<RouteAnswer> {
    return this.#route(method, path, body);
  }

  async myInbox(read: AsOfRead = {}): Promise<MeInbox> {
    return this.#read(["api", "v2", "me", "inbox"], { state: "unread" }, read);
  }

  async credentialPending(): Promise<CredentialPendingRow[]> {
    return this.#wholeList(["api", "v2", "credential-requests"], (row) => row.record_id);
  }

  async createProject(input: CreateProjectInput): Promise<WithWriteRecipients<ProjectV2>> {
    return this.#write("POST", ["api", "v2", "projects"], WRITE_ROWS.createProject, input);
  }

  async listProjects(): Promise<ProjectV2[]> {
    return this.#wholeList(["api", "v2", "projects"], (row) => row.key);
  }

  async listArchitectureSources(project: string): Promise<ArchitectureSource[]> {
    return this.#wholeList(
      ["api", "v2", "projects", project, "architecture-sources"],
      (row) => row.repo
    );
  }

  async syncArchitectureSources(
    project: string,
    repo?: string
  ): Promise<WithWriteRecipients<PageOfArchitectureSource>> {
    return this.#write(
      "POST",
      ["api", "v2", "projects", project, "architecture-syncs"],
      WRITE_ROWS.syncArchitectureSources,
      repo === undefined ? undefined : { repos: [repo] }
    );
  }

  async listSpecSources(project: string): Promise<SpecSource[]> {
    return this.#json("GET", ["api", "v1", "projects", project, "spec-sources"]);
  }

  async resolveAsk(id: string, input: ResolveAskStateInput): Promise<AskWriteV2> {
    return this.#write("PUT", ["api", "v2", "asks", id, "state"], WRITE_ROWS.resolveAsk, input);
  }

  async answerAsk(id: string, input: Omit<AnswerAskStateInput, "state">): Promise<AskWriteV2> {
    const state: AnswerAskStateInput = { state: "answered", ...input };
    return this.#write("PUT", ["api", "v2", "asks", id, "state"], WRITE_ROWS.answerAsk, state);
  }

  async requestApproval(
    artifactID: string,
    input: { actor: Actor; summary: string; include_verification?: boolean }
  ): Promise<WithWriteRecipients<ApprovalRequestV2> & { recorded: boolean }> {
    const answer = await this.#writeAnswer<ApprovalRequestV2>(
      "POST",
      ["api", "v2", "artifacts", artifactID, "approval-requests"],
      WRITE_ROWS.requestApproval,
      input
    );
    return { ...answer.payload, recorded: answer.status === 201 };
  }

  async planApprove(
    artifactID: string,
    input: { actor: Actor; version: number }
  ): Promise<WithWriteRecipients<ArtifactReview>> {
    return this.#write(
      "POST",
      ["api", "v2", "artifacts", artifactID, "plan-reviews"],
      WRITE_ROWS.planApprove,
      input
    );
  }

  async reviewArtifact(
    artifactID: string,
    version: number,
    input: {
      readonly actor?: Actor;
      readonly state: "approved" | "changes_requested";
      readonly reason?: string;
    }
  ): Promise<WithWriteRecipients<ArtifactReview>> {
    const path = ["api", "v2", "artifacts", artifactID, "reviews"];
    const body = { actor: input.actor, state: input.state, reason: input.reason, version };
    try {
      const route = await this.#credential.approveRoute?.(this.#credentialSignal(this.#signal));
      const via = route === undefined ? undefined : this.#throughProxy(route, this.#url(path));
      return await this.#write("POST", path, WRITE_ROWS.reviewArtifact, body, { via });
    } catch (error) {
      throw scrubError(
        this.#refusalOfNoRoute(error, path, (route) => reviewNoRouteRefusal(this.#baseUrl, route))
      );
    }
  }

  #throughProxy(route: ApproveRoute, url: string): ProxyTransport {
    const target = new URL(url);
    if (
      target.protocol !== "https:" ||
      target.port !== "" ||
      !route.hosts.includes(target.hostname)
    ) {
      throw new LoggableError(
        `a person's review goes through Cipher's proxy, which reaches https://${route.hosts.join(" and https://")} alone, and the Dispatch URL is ${urlForText(this.#baseUrl, DISPATCH_URL_SETTING)}, so no review was sent`
      );
    }
    const proxy = new URL(route.proxyUrl);
    proxy.username = "agent";
    proxy.password = route.proxyPassword;
    const proxyBasic = Buffer.from(`${proxy.username}:${route.proxyPassword}`).toString("base64");
    holdSecret(proxyBasic, Date.now());
    this.#sent.note({ Authorization: route.proxyPassword });
    this.#sent.note({ Authorization: `Basic ${proxyBasic}` });
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => ({ Authorization: `DPoP ${route.placeholder}` }),
      secret: () => route.placeholder,
    };
    return { credential, init: { proxy: proxy.toString(), tls: { ca: route.caCertificate } } };
  }

  async recordResult(
    issue: string,
    input: RecordCheckResultInput
  ): Promise<WithWriteRecipients<CheckResultRecorded>> {
    return this.#write(
      "POST",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "results"],
      WRITE_ROWS.recordResult,
      input
    );
  }

  async dryRunResult(issue: string, input: RecordCheckResultInput): Promise<CheckResultDryRun> {
    const path = ["api", "v2", "issues", await this.#resolveIssue(issue), "results", "dry-run"];
    try {
      return await this.#writingNothing<CheckResultDryRun>(
        "POST",
        path,
        WRITE_ROWS.dryRunResult,
        input
      );
    } catch (error) {
      throw this.#refusalOfNoRoute(error, path, (route) =>
        resultDryRunNoRouteRefusal(this.#baseUrl, route)
      );
    }
  }

  async carryResult(
    issue: string,
    input: CarryCheckResultInput
  ): Promise<WithWriteRecipients<CheckResultRecorded>> {
    const path = ["api", "v2", "issues", await this.#resolveIssue(issue), "result-carries"];
    return this.#write("POST", path, WRITE_ROWS.carryResult, input);
  }

  async dryRunCarryResult(issue: string, input: CarryCheckResultInput): Promise<CheckResultDryRun> {
    const path = [
      "api",
      "v2",
      "issues",
      await this.#resolveIssue(issue),
      "result-carries",
      "dry-run",
    ];
    return this.#writingNothing("POST", path, WRITE_ROWS.dryRunCarryResult, input);
  }

  async issueResults(issue: string, at?: string, read: AsOfRead = {}): Promise<IssueCheckResults> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "results"],
      at === undefined ? undefined : { at },
      read
    );
  }

  async recordDeploy(input: DeployInput): Promise<WithWriteRecipients<{ deploy: Deploy }>> {
    const { write_recipients, ...deploy } = await this.#write<WithWriteRecipients<Deploy>>(
      "POST",
      ["api", "v2", "deploys"],
      WRITE_ROWS.recordDeploy,
      input
    );
    return write_recipients === undefined ? { deploy } : { deploy, write_recipients };
  }

  async deploys(repo: string): Promise<DeploysResponse> {
    const deploys = await this.#everyRow<Deploy>(
      ["api", "v2", "deploys"],
      ({ program }) => program,
      { repo }
    );
    const [owner = "", name = ""] = repo.split("/");
    return { repo: canonicalRepo(owner, name), deploys };
  }

  async mergeBotShadow(repo: string, day: string): Promise<MergeBotShadowV2> {
    return this.#json("GET", ["api", "internal", "merge-bot", "shadow"], undefined, { repo, day });
  }

  async issueTreeViewPage(
    key: string,
    view: NonNullable<IssueTreeRead["view"]>,
    cursor: string | undefined
  ): Promise<IssueTreeRead> {
    return this.#json("GET", ["api", "v2", "issues", key, "tree"], undefined, {
      view,
      ...(cursor === undefined ? {} : { cursor }),
    });
  }

  async mergeBotStaging(repo: string, day: string): Promise<MergeBotStagingsV2> {
    return this.#json("GET", ["api", "v2", "merge-bot", "staging"], undefined, { repo, day });
  }

  async retractResult(
    resultID: string,
    input: CheckResultRetractionInput
  ): Promise<WithWriteRecipients<CheckResultRetracted & { readonly result_id: string }>> {
    const { id, retracted, write_recipients } = await this.#write<
      WithWriteRecipients<{ readonly id: string; readonly retracted: CheckResultRetracted }>
    >("PUT", ["api", "v2", "results", resultID, "state"], WRITE_ROWS.retractResult, {
      ...input,
      state: "retracted",
    });
    return {
      result_id: id,
      ...retracted,
      ...(write_recipients === undefined ? {} : { write_recipients }),
    };
  }

  async editAsk(id: string, input: EditAskInput): Promise<AskWriteV2> {
    return this.#write("PATCH", ["api", "v2", "asks", id], WRITE_ROWS.editAsk, input);
  }

  async comment(issue: string, input: CreateCommentInput): Promise<Advised<CommentWriteResponse>> {
    const key = await this.#resolveIssue(issue);
    return this.#writeComment(
      "POST",
      ["api", "v2", "issues", key, "comments"],
      WRITE_ROWS.comment,
      input,
      [missingIssueRefusal(key, "not found")]
    );
  }

  async listIssueAsks(
    issue: string,
    state?: "all" | "open" | "answered",
    read: AsOfRead = {}
  ): Promise<AskWithTrees[]> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "asks"],
      state === undefined ? undefined : { state },
      read
    );
  }

  async getArtifactAsks(
    id: string,
    state?: "all" | "open" | "answered",
    read: AsOfRead = {}
  ): Promise<AskWithTrees[]> {
    return this.#read(
      ["api", "v1", "artifacts", id, "asks"],
      state === undefined ? undefined : { state },
      read
    );
  }

  async artifactAsk(
    id: string,
    input: CreateAskInput
  ): Promise<
    WithWriteRecipients<Advised<AskWithTrees & ComparedAsk & Pick<AskMentionResponse, "under">>>
  > {
    return this.#write(
      "POST",
      ["api", "v2", "artifacts", id, "asks"],
      WRITE_ROWS.artifactAsk,
      input
    );
  }

  async suggest(
    issue: string,
    input: Omit<CreateCommentInput, "body" | "suggestion"> & {
      readonly body?: string;
      readonly replace_with: string;
    }
  ): Promise<WithWriteRecipients<Advised<CommentWriteResponse>>> {
    const { replace_with, ...comment } = input;
    const key = await this.#resolveIssue(issue);
    return this.#writeComment(
      "POST",
      ["api", "v2", "issues", key, "comments"],
      WRITE_ROWS.suggest,
      {
        ...comment,
        suggestion: { replace_with },
      },
      [missingIssueRefusal(key, "not found")]
    );
  }

  async getArtifactComments(id: string, read: AsOfRead = {}): Promise<Comment[]> {
    return read.asOf === undefined
      ? this.#commentsAt(["api", "v2", "artifacts", id, "comments"], read)
      : this.#pastComments(["api", "v1", "artifacts", id, "comments"], read);
  }

  async artifactComment(
    id: string,
    input: CreateCommentInput
  ): Promise<Advised<CommentWriteResponse>> {
    return this.#writeComment(
      "POST",
      ["api", "v2", "artifacts", id, "comments"],
      WRITE_ROWS.artifactComment,
      input
    );
  }

  async artifactSuggest(
    id: string,
    input: Omit<CreateCommentInput, "body" | "suggestion"> & {
      readonly body?: string;
      readonly replace_with: string;
    }
  ): Promise<WithWriteRecipients<Advised<CommentWriteResponse>>> {
    const { replace_with, ...comment } = input;
    return this.#writeComment(
      "POST",
      ["api", "v2", "artifacts", id, "comments"],
      WRITE_ROWS.artifactSuggest,
      {
        ...comment,
        suggestion: { replace_with },
      }
    );
  }

  async message(
    issue: string,
    input: CreateMessageInput
  ): Promise<WithWriteRecipients<Advised<Message>>> {
    const key = await this.#resolveIssue(issue);
    return this.#write(
      "POST",
      ["api", "v2", "issues", key, "messages"],
      WRITE_ROWS.message,
      input,
      { refusals: [missingIssueRefusal(key, "not found")] }
    );
  }

  async agentMessage(
    sessionId: string,
    input: CreateAgentMessageInput
  ): Promise<WithWriteRecipients<Message>> {
    return this.#write(
      "POST",
      ["api", "v2", "agents", sessionId, "messages"],
      WRITE_ROWS.agentMessage,
      input
    );
  }

  async agentComment(
    sessionId: string,
    input: DirectPostInput
  ): Promise<WithWriteRecipients<CommentWithTrees>> {
    return this.#writeComment(
      "POST",
      ["api", "v2", "agents", sessionId, "comments"],
      WRITE_ROWS.agentComment,
      input
    );
  }

  async directReply(
    id: string,
    input: DirectReplyInput,
    options: { readonly followUp?: boolean } = {}
  ): Promise<WithWriteRecipients<CommentReplyRead>> {
    return this.#write(
      "POST",
      ["api", "v1", "comments", id, "direct-replies"],
      WRITE_ROWS.directReply,
      input,
      { query: options.followUp === true ? { follow_up: "true" } : undefined }
    );
  }

  async messageReply(
    id: string,
    input: MessageReplyInput,
    options: { readonly followUp?: boolean } = {}
  ): Promise<WithWriteRecipients<MessageReplyResult>> {
    return this.#write(
      "POST",
      ["api", "v1", "messages", id, "reply"],
      WRITE_ROWS.messageReply,
      input,
      { query: options.followUp === true ? { follow_up: "true" } : undefined }
    );
  }

  async deliveryReply(
    resource: "message" | "comment",
    id: string,
    input: Readonly<Record<string, unknown>>,
    options: { readonly followUp?: boolean; readonly direct?: boolean; readonly key?: string } = {}
  ): Promise<void> {
    const route =
      resource === "message"
        ? ["messages", id, "reply"]
        : options.direct === true
          ? ["comments", id, "direct-replies"]
          : ["comments", id, "reply"];
    await this.#write("POST", ["api", "v1", ...route], WRITE_ROWS.deliveryReply, input, {
      key: options.key,
      query: options.followUp === true ? { follow_up: "true" } : undefined,
    });
  }

  async getMessage(issue: string, id: string, read: AsOfRead = {}): Promise<MessageRead> {
    const key = await this.#resolveIssue(issue, read);
    if (read.asOf !== undefined) {
      return this.#read(["api", "v1", "issues", key, "messages", id], undefined, read);
    }
    const missing = new DispatchServiceError(
      "NOT_FOUND",
      404,
      isIdPrefix(id) ? `no message whose id starts with "${id}"` : "not found"
    );
    const thread = await this.#messageThread(
      id,
      undefined,
      read,
      missingMessageRefusals(id, ["no message has the id ", "message not found"])
    ).catch((error: unknown) => {
      const isDirect =
        error instanceof DispatchServiceError &&
        error.code === "SESSION_REQUIRED" &&
        error.message === DIRECT_THREAD_WITHOUT_SESSION;
      throw isDirect ? missing : error;
    });
    const named = namedMessage(thread, id);
    if (named?.message.issue_key !== key) throw missing;
    return named;
  }

  async getMessageThread(id: string, session?: string, read: AsOfRead = {}): Promise<MessageRead> {
    return read.asOf === undefined
      ? this.#messageThread(id, session, read, missingMessageRefusals(id))
      : this.#read(
          ["api", "v1", "messages", id],
          session === undefined ? undefined : { session },
          read
        );
  }

  async getDeliveredMessage(id: string, session: string): Promise<MessageRead> {
    return this.#read(["api", "v1", "messages", id], { session }, {});
  }

  async #messageThread(
    id: string,
    session: string | undefined,
    read: AsOfRead,
    refusals: readonly RefusalWording[]
  ): Promise<MessageRead> {
    return messageReadOf(
      await this.#readPost<MessageThreadV2>(
        ["api", "v2", "messages", id],
        session === undefined ? undefined : { session },
        read,
        refusals
      )
    );
  }

  async editMessage(
    id: string,
    input: { readonly body: string; readonly actor: Actor }
  ): Promise<WithWriteRecipients<Message>> {
    return this.#write("PATCH", ["api", "v2", "messages", id], WRITE_ROWS.editMessage, input, {
      refusals: missingMessageRefusals(id),
    });
  }

  async deleteMessage(id: string, actor: Actor): Promise<WithWriteRecipients<Message>> {
    return this.#write(
      "DELETE",
      ["api", "v2", "messages", id],
      WRITE_ROWS.deleteMessage,
      { actor },
      { refusals: missingMessageRefusals(id) }
    );
  }

  async messageHistory(
    id: string,
    session?: string,
    read: AsOfRead = {}
  ): Promise<PostCorrectionsV2 | PostHistoryRead> {
    const query = session === undefined ? undefined : { session };
    return read.asOf === undefined
      ? this.#readPost<PostCorrectionsV2>(
          ["api", "v2", "messages", id, "corrections"],
          query,
          read,
          missingMessageRefusals(id)
        )
      : this.#read<PostHistoryRead>(["api", "v1", "messages", id, "history"], query, read);
  }

  async issueMessages(issue: string, read: AsOfRead = {}): Promise<MessageRead[]> {
    const key = await this.#resolveIssue(issue, read);
    if (read.asOf !== undefined) {
      return this.#read(["api", "v1", "issues", key, "messages"], undefined, read);
    }
    const threads = await this.#everyPost<MessageThreadV2>(
      ["api", "v2", "issues", key, "messages"],
      read
    );
    return threads.map(messageReadOf);
  }

  async #pastComments(path: readonly string[], read: AsOfRead): Promise<Comment[]> {
    return (await this.#read<Comment[]>(path, undefined, read)).map(commentOf);
  }

  async #commentsAt(path: readonly string[], read: AsOfRead): Promise<Comment[]> {
    return (await this.#everyPost<Comment>(path, read)).map(commentOf);
  }

  async #everyPost<Post extends { readonly id: string }>(
    path: readonly string[],
    read: AsOfRead
  ): Promise<Post[]> {
    return everyRow<Post>(
      (page) => this.#read(path, page, read),
      ({ id }) => id,
      listMoved(path)
    );
  }

  async acceptMessageDelivery(
    id: string,
    attempt: number,
    input: {
      readonly actor: Actor;
      readonly firstHandling?: { readonly token: string; readonly key: string };
    },
    beforeSend?: () => void,
    timing?: {
      readonly envoy_stored_at: string;
      readonly plugin_receipt_to_accept_ms: number;
    },
    retainedKey?: string
  ): Promise<AcceptedMessageDelivery> {
    const proof = input.firstHandling;
    const body = proof === undefined ? input : { actor: input.actor, first_handling: proof.token };
    return this.#write(
      "POST",
      ["api", "v1", "messages", id, "deliveries", String(attempt), "accept"],
      WRITE_ROWS.acceptMessageDelivery,
      timing === undefined ? body : { ...body, ...timing },
      { beforeSend, key: proof?.key ?? retainedKey, saysWait: proof !== undefined }
    );
  }

  /** `PUT /api/v2/comments/{id}/deliveries/{attempt}/state` with the state `accepted`: this
   *  session records that it took that attempt of a post of its direct conversation as its user's
   *  own turn, and gets back the attempt with the post's stored body, which is what it injects.
   *  Dispatch holds the take to the checks of `acceptMessageDelivery`, on a post written to this
   *  session itself; any refusal throws a `DispatchServiceError` naming the check. A process of a
   *  build without the route answers no route, and the take goes again after each of
   *  `NO_ROUTE_RETRY_DELAYS_MS`. After a lost answer or a 5xx it goes again under its key, and
   *  Dispatch answers the session that already took the attempt with what it stored. Optional
   *  timing is only for logs. `firstHandling`, the proof of the listener's first-handling record,
   *  goes as `first_handling` with its key as the request's Idempotency-Key, so Dispatch takes an
   *  attempt older than a minute that the listener saw this session receive in time. `beforeSend`
   *  runs before each send while none can have reached Dispatch, and nothing more is sent once it
   *  throws. A take that may be stored is sent to its end without it, since its answer is what
   *  lets a session that closed tell the person. */
  async acceptCommentDelivery(
    id: string,
    attempt: number,
    input: {
      readonly actor: Actor;
      readonly firstHandling?: { readonly token: string; readonly key: string };
    },
    beforeSend?: () => void,
    timing?: {
      readonly envoy_stored_at: string;
      readonly plugin_receipt_to_accept_ms: number;
    },
    retainedKey?: string
  ): Promise<AcceptedCommentDelivery> {
    const proof = input.firstHandling;
    return this.#write(
      "PUT",
      ["api", "v2", "comments", id, "deliveries", String(attempt), "state"],
      WRITE_ROWS.acceptCommentDelivery,
      {
        state: "accepted",
        actor: input.actor,
        ...timing,
        ...(proof === undefined ? {} : { first_handling: proof.token }),
      },
      { beforeSend, key: proof?.key ?? retainedKey, saysWait: proof !== undefined }
    );
  }

  async artifact(
    issue: string,
    input: CreateArtifactInput
  ): Promise<
    Advised<ArtifactUploadV2> & {
      readonly artifact: { readonly issue_key: string };
    }
  > {
    const key = await this.#resolveIssue(issue);
    return this.#upload(
      ["api", "v2", "issues", key, "artifacts"],
      input,
      WRITE_ROWS.artifact,
      undefined,
      [...UPLOAD_REFUSALS, missingIssueRefusal(key, "not found")]
    );
  }

  async getArtifact(id: string, read: DocumentRead = {}): Promise<Artifact> {
    return this.#read(["api", "v1", "artifacts", id], undefined, read);
  }

  async deleteArtifact(id: string, actor: Actor): Promise<undefined | WriteValue<null>> {
    return this.#write(
      "DELETE",
      ["api", "v2", "artifacts", id],
      WRITE_ROWS.deleteArtifact,
      { actor },
      { prefer: WRITE_RECIPIENTS_PREFERENCE }
    );
  }

  async restoreArtifact(id: string, actor: Actor): Promise<WithWriteRecipients<Artifact>> {
    return this.#write(
      "POST",
      ["api", "v2", "artifacts", id, "restores"],
      WRITE_ROWS.restoreArtifact,
      { actor }
    );
  }

  async docRead(id: string, version?: undefined, read?: AsOfRead): Promise<ArtifactText>;
  async docRead(id: string, version: number, read?: AsOfRead): Promise<ArtifactVersionText>;
  async docRead(
    id: string,
    version?: number,
    read?: AsOfRead
  ): Promise<ArtifactText | ArtifactVersionText>;
  async docRead(
    id: string,
    version?: number,
    read: AsOfRead = {}
  ): Promise<ArtifactText | ArtifactVersionText> {
    return version === undefined
      ? this.#liveText(id, undefined, read)
      : this.#read(["api", "v1", "artifacts", id, "versions", String(version)], undefined, read);
  }

  async specForm(id: string, version?: number): Promise<SpecFormRead> {
    return this.#json(
      "GET",
      ["api", "v1", "artifacts", id, "spec-form"],
      undefined,
      version === undefined ? undefined : { version }
    );
  }

  async docReadWithBlocks(id: string, read: AsOfRead = {}): Promise<ArtifactText> {
    return this.#liveText(id, { blocks: true }, read);
  }

  async #liveText(id: string, query: object | undefined, read: AsOfRead): Promise<ArtifactText> {
    const path = ["api", "v1", "artifacts", id, "text"];
    const headers = { [DISPATCH_ASKS_HEADER]: "1" };
    return this.#read<ArtifactText>(path, query, read, undefined, headers);
  }

  async fileVersion(
    id: string,
    version: number,
    read: AsOfRead = {}
  ): Promise<ArtifactFileVersion> {
    const { method, writes } = UNKEYED_REQUESTS.GET;
    const url = this.#url(
      ["api", "v1", "artifacts", id, "versions", String(version)],
      undefined,
      read.asOf
    );
    const repeat: ReadRepeat = { spent: false };
    return this.#noRoute(async () => {
      const { answer: response } = await this.#send(
        method,
        url,
        writes,
        undefined,
        "*/*",
        undefined,
        undefined,
        repeat
      );
      return this.#answerAtCut(url, response, read, async () => {
        if (!response.ok) return this.#response<never>(method, url, response, writes);
        return {
          mime: response.headers.get("Content-Type") ?? "application/octet-stream",
          bytes: new Uint8Array(await response.arrayBuffer()),
        };
      });
    });
  }

  async artifactBlocks(id: string): Promise<ArtifactBlock[]> {
    const { blocks } = await this.#json<{ readonly blocks?: ArtifactBlock[] }>(
      "GET",
      ["api", "v2", "artifacts", id],
      undefined,
      { include: "blocks" }
    );
    if (blocks === undefined)
      throw new DispatchServiceError("NOT_DOCUMENT", 400, "artifact is not a document");
    return blocks;
  }

  async issueArtifactBlocks(
    issue: string,
    slug: string,
    read: AsOfRead = {}
  ): Promise<ArtifactBlock[]> {
    return this.#read(["api", "v1", "issues", issue, "artifacts", slug, "blocks"], undefined, read);
  }

  async projectArtifactBlocks(
    project: string,
    slug: string,
    read: AsOfRead = {}
  ): Promise<ArtifactBlock[]> {
    return this.#read(
      ["api", "v1", "projects", project, "artifacts", slug, "blocks"],
      undefined,
      read
    );
  }

  async issueCoverage(key: string): Promise<IssueCoverage> {
    return this.#json("GET", ["api", "v1", "issues", await this.#resolveIssue(key), "coverage"]);
  }

  async issueCheckIn(issue: string): Promise<IssueCheckInRead> {
    let read: Pick<IssueReadV2, "key" | "check_in">;
    try {
      read = await this.#read(
        ["api", "v2", "issues", await this.#resolveIssue(issue)],
        { include: "check_in" },
        { noRouteStands: true }
      );
    } catch (error) {
      if (
        answeredByOlderBuild(error) ||
        queryKeyUnknown(error, "include") ||
        (error instanceof DispatchServiceError &&
          error.status === 400 &&
          error.code === "INVALID_QUERY" &&
          error.message.startsWith("include takes ") &&
          error.message.includes('"check_in"'))
      ) {
        throw new DispatchCheckInsUnsupportedError();
      }
      throw error;
    }
    const { key, check_in: checkIn } = read;
    if (checkIn === undefined) throw new DispatchCheckInsUnsupportedError();
    return { check_in: checkIn === null ? null : { ...checkIn, issue_key: key } };
  }

  async sessionCheckIns(session: string): Promise<SessionCheckIns> {
    let rows: IssueListItemV2[];
    try {
      rows = await this.#everyRow<IssueListItemV2>(["api", "v2", "issues"], ({ key }) => key, {
        check_in: session,
        include: "check_in",
      });
    } catch (error) {
      if (!queryKeyUnknown(error, "check_in")) throw error;
      const listed: SessionCheckInsView = await this.#json("GET", [
        "api",
        "v2",
        "agents",
        session,
        "check-ins",
      ]);
      return {
        check_ins: listed.check_ins.map((checkIn) =>
          sessionCheckIn(checkIn, checkIn.issue_key, checkIn.issue_open, listed.now)
        ),
      };
    }
    const checkIns: SessionCheckIn[] = [];
    for (const { key, closed_at, check_in: checkIn } of rows) {
      if (checkIn === undefined) {
        throw new Error(
          `Dispatch listed issue ${key} without the check_in that include=check_in asks for`
        );
      }
      if (checkIn?.session_id === session) {
        checkIns.push(sessionCheckIn(checkIn, key, closed_at === null, checkIn.now));
      }
    }
    return { check_ins: checkIns };
  }

  async recordCheckInReminder(
    session: string,
    issueKey: string,
    checkInId: string,
    key: string = crypto.randomUUID()
  ): Promise<RecordReminderResult> {
    try {
      const input: RecordCheckInReminderInput = {
        check_in_id: checkInId,
        actor: { kind: "session", id: session },
      };
      const recorded = await this.#write<RecordedCheckInReminder>(
        "POST",
        ["api", "v2", "issues", issueKey, "check-in", "reminders"],
        WRITE_ROWS.recordCheckInReminder,
        input,
        { key }
      );
      return { kind: "recorded", ...recorded };
    } catch (error) {
      if (
        error instanceof DispatchWriteLandedError &&
        (error.code === IDEMPOTENCY_KEY_COMMITTED || error.code === IDEMPOTENCY_ANSWER_NOT_KEPT)
      ) {
        return { kind: "answer_unavailable" };
      }
      if (error instanceof DispatchServiceError && error.fromDispatch) {
        if (
          error.code === CHECK_IN_NOT_DUE &&
          error.dueAt !== undefined &&
          error.now !== undefined
        ) {
          return { kind: "not_due", due_at: error.dueAt, now: error.now };
        }
        if (error.keptUnderKey) return { kind: "refused", code: error.code };
      }
      throw error;
    }
  }

  async issueLegion(key: string): Promise<IssueReadV2> {
    return this.#json("GET", ["api", "v2", "issues", await this.#resolveIssue(key)], undefined, {
      include: "legion",
      exclude: "artifacts",
    });
  }

  async docEdit(
    id: string,
    input: EditArtifactInput,
    key?: string
  ): Promise<Advised<EditArtifactResponseV2>> {
    return this.#write("POST", ["api", "v2", "artifacts", id, "edits"], WRITE_ROWS.docEdit, input, {
      key,
      refusals: EDIT_REFUSALS,
    });
  }

  async renameArtifact(
    id: string,
    input: { readonly name: string; readonly actor: Actor }
  ): Promise<WithWriteRecipients<ArtifactV2>> {
    return this.#write("PATCH", ["api", "v2", "artifacts", id], WRITE_ROWS.renameArtifact, input, {
      refusals: PLAN_DOCUMENT_REFUSALS,
    });
  }

  async getArtifactEvents(
    id: string,
    after = 0,
    limit = 200,
    read: AsOfRead = {}
  ): Promise<DispatchEvent[]> {
    return this.#read(["api", "v1", "artifacts", id, "events"], { after, limit }, read);
  }

  async getArtifactReviews(id: string): Promise<ArtifactReviewRead[]> {
    const reviews: ArtifactReviewRead[] = [];
    for (;;) {
      const page = await this.#json<PageOfArtifactReviewRead>(
        "GET",
        ["api", "v2", "artifacts", id, "reviews"],
        undefined,
        { limit: ARTIFACT_REVIEW_PAGE, offset: reviews.length }
      );
      const items = page.items ?? [];
      reviews.push(...items);
      if (items.length === 0 || reviews.length >= page.total) return reviews;
    }
  }

  async getAsk(id: string, read: AsOfRead = {}): Promise<AskRead> {
    return this.#read(["api", "v1", "asks", id], undefined, read);
  }

  async followAsk(id: string, sessionId: string, actor: Actor): Promise<AskFollower> {
    const path = ["api", "v2", "asks", id, "followers", sessionId];
    return this.#write("PUT", path, WRITE_ROWS.followAsk, { actor });
  }

  async unfollowAsk(
    id: string,
    sessionId: string,
    actor: Actor
  ): Promise<undefined | WriteValue<null>> {
    return this.#write(
      "DELETE",
      ["api", "v2", "asks", id, "followers", sessionId],
      WRITE_ROWS.unfollowAsk,
      { actor },
      { prefer: WRITE_RECIPIENTS_PREFERENCE }
    );
  }

  async followCommentThread(
    id: string,
    sessionId: string,
    actor: Actor
  ): Promise<WithWriteRecipients<CommentThreadFollower>> {
    return this.#write(
      "PUT",
      ["api", "v2", "comments", id, "followers", sessionId],
      WRITE_ROWS.followCommentThread,
      { actor },
      { refusals: missingCommentRefusals(id) }
    );
  }

  async unfollowCommentThread(
    id: string,
    sessionId: string,
    actor: Actor
  ): Promise<undefined | WriteValue<null>> {
    return this.#write(
      "DELETE",
      ["api", "v2", "comments", id, "followers", sessionId],
      WRITE_ROWS.unfollowCommentThread,
      { actor },
      { prefer: WRITE_RECIPIENTS_PREFERENCE, refusals: missingCommentRefusals(id) }
    );
  }

  async listCommentThreadFollowers(id: string): Promise<CommentThreadFollowers> {
    return this.#json("GET", ["api", "v2", "comments", id, "followers"]);
  }

  async getComment(
    id: string,
    read: AsOfRead = {},
    delivery?: { readonly session: string; readonly target: string; readonly attempt: number },
    session?: string
  ): Promise<CommentRead> {
    const reader = session === undefined ? {} : { session };
    if (read.asOf === undefined && delivery === undefined) {
      return commentReadOf(
        await this.#readPost<CommentReadV2>(
          ["api", "v2", "comments", id],
          reader,
          read,
          missingCommentRefusals(id)
        )
      );
    }
    const thread = await this.#read<CommentRead>(
      ["api", "v1", "comments", id],
      {
        ...reader,
        ...(delivery === undefined
          ? {}
          : {
              delivery_session: delivery.session,
              delivery_target: delivery.target,
              delivery_attempt: delivery.attempt,
            }),
      },
      read
    );
    return {
      ...thread,
      comment: commentOf(thread.comment),
      replies: thread.replies?.map(commentOf) ?? null,
    };
  }

  async resolveComment(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#putCommentState(id, WRITE_ROWS.resolveComment, "resolved", actor);
  }

  async reopenComment(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#putCommentState(id, WRITE_ROWS.reopenComment, "open", actor);
  }

  async acceptSuggestion(
    id: string,
    actor: Actor
  ): Promise<WithWriteRecipients<AcceptSuggestionResponse>> {
    return this.#putCommentState(id, WRITE_ROWS.acceptSuggestion, "accepted", actor);
  }

  async rejectSuggestion(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#putCommentState(id, WRITE_ROWS.rejectSuggestion, "rejected", actor);
  }

  async editComment(
    id: string,
    input: { readonly body: string; readonly actor: Actor }
  ): Promise<WithWriteRecipients<Comment>> {
    return this.#writeComment(
      "PATCH",
      ["api", "v2", "comments", id],
      WRITE_ROWS.editComment,
      input,
      missingCommentRefusals(id)
    );
  }

  async deleteComment(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#writeComment(
      "DELETE",
      ["api", "v2", "comments", id],
      WRITE_ROWS.deleteComment,
      { actor },
      missingCommentRefusals(id)
    );
  }

  async commentHistory(
    id: string,
    read: AsOfRead = {}
  ): Promise<PostCorrectionsV2 | PostHistoryRead> {
    return read.asOf === undefined
      ? this.#readPost<PostCorrectionsV2>(
          ["api", "v2", "comments", id, "corrections"],
          undefined,
          read,
          missingCommentRefusals(id)
        )
      : this.#read<PostHistoryRead>(["api", "v1", "comments", id, "history"], undefined, read);
  }

  async getComments(issue: string, read: AsOfRead = {}): Promise<Comment[]> {
    const key = await this.#resolveIssue(issue, read);
    return read.asOf === undefined
      ? this.#commentsAt(["api", "v2", "issues", key, "comments"], read)
      : this.#pastComments(["api", "v1", "issues", key, "comments"], read);
  }

  async mergedWorkflowPull(
    issue: string,
    subject: { claim: string; launch: number; repository: string; branch: string; head: string }
  ): Promise<
    | { repo: string; number: number; state: "merged"; head: string }
    | { state: "unverified" }
    | undefined
  > {
    const answer = await this.#json("GET", ["api", "v2", "issues", issue, "workflow"]);
    const records = legacyWorkflowMerges.parse(answer);
    if (records.issue !== issue) return { state: "unverified" };
    const [pull, ...duplicates] =
      records.legacy_merged_pulls?.filter(
        (pull) =>
          pull.claim === subject.claim &&
          pull.launch === subject.launch &&
          pull.branch === subject.branch &&
          pull.repository.toLowerCase() === subject.repository.toLowerCase()
      ) ?? [];
    if (pull === undefined) return undefined;
    if (duplicates.length > 0 || pull.head === "" || pull.head !== subject.head) {
      return { state: "unverified" };
    }
    return { repo: pull.repository, number: pull.number, state: "merged", head: pull.head };
  }

  async unsubscribeRequests(
    sessionID: string,
    page: { readonly limit: number; readonly offset: number }
  ): Promise<readonly UnsubscribeRequest[]> {
    const path = ["api", "v2", "agents", sessionID, "unsubscribe-requests"];
    const { items } = await this.#json<{ readonly items: readonly UnsubscribeRequest[] | null }>(
      "GET",
      path,
      undefined,
      page
    );
    return items ?? [];
  }

  async reportUnsubscribeRequest(sessionID: string, eventID: string): Promise<void> {
    const path = ["api", "v2", "agents", sessionID, "unsubscribe-requests", eventID, "report"];
    await this.#write("PUT", path, UNREAD_ANSWER, {
      actor: { kind: "session", id: sessionID },
    });
  }

  async reportHeldMessages(sessionID: string, count: number, reason: HeldReason): Promise<void> {
    await this.#write("PATCH", ["api", "v2", "agents", sessionID], UNREAD_ANSWER, {
      actor: { kind: "session", id: sessionID },
      held_messages: count > 0 ? { count, reason } : { count },
    });
  }

  async writePersonWait(
    issue: string,
    id: string,
    input:
      | Required<Pick<WorkflowWaitRequest, "ask_id" | "ask_revision" | "deadline">>
      | (WorkflowWaitAcknowledgement & { disposition: "received" }),
    signal?: AbortSignal
  ): Promise<WorkflowWait> {
    const path = ["api", "v2", "issues", issue, "workflow", "waits", id];
    if ("disposition" in input) path.push("acknowledgement");
    const wait = await this.#write<WorkflowWait>("PUT", path, WRITE_ROWS.writePersonWait, input, {
      signal,
    });
    if (
      wait?.id !== id ||
      !wait.declared?.event_id ||
      ("disposition" in input
        ? !wait.acknowledged_event_id ||
          wait.disposition !== input.disposition ||
          (input.answer_event_id !== undefined
            ? wait.answered?.event_id !== input.answer_event_id
            : wait.declared.event_id !== input.deadline_event_id || wait.answered != null)
        : wait.ask_id !== input.ask_id ||
          wait.ask_revision !== input.ask_revision ||
          !wait.deadline ||
          Date.parse(wait.deadline) !== Date.parse(input.deadline))
    ) {
      throw new Error("Dispatch did not confirm the requested wait. Retry with the same wait_id.");
    }
    return wait;
  }

  async reportWorkflowRun(
    issue: string,
    run: string,
    input: WorkflowRunReportInput,
    signal: AbortSignal | undefined,
    requestKey: string
  ): Promise<WorkflowRunReportReceipt> {
    return this.#workflowRunReport(issue, run, input, { requestKey }, signal);
  }

  async readWorkflowRunReportReceipt(
    issue: string,
    run: string,
    input: Pick<WorkflowRunReportInput, "launch" | "binding_id"> & { readonly receiptId: string },
    signal?: AbortSignal
  ): Promise<WorkflowRunReportReceipt> {
    const { receiptId, ...report } = input;
    return this.#workflowRunReport(issue, run, report, { receiptId }, signal);
  }

  async #workflowRunReport(
    issue: string,
    run: string,
    input: Pick<WorkflowRunReportInput, "launch" | "binding_id">,
    request: { readonly requestKey: string } | { readonly receiptId: string },
    signal: AbortSignal | undefined
  ): Promise<WorkflowRunReportReceipt> {
    const runId = run.toLowerCase();
    const path = ["api", "v2", "issues", issue, "runs", runId, "reports"];
    const receiptId = "receiptId" in request ? request.receiptId.toLowerCase() : undefined;
    const retryWords =
      receiptId === undefined
        ? "Send the same handoff_complete call again to get its receipt."
        : "Read the same report receipt again.";
    const redact = (text: string): string => text.replaceAll(input.binding_id, "[redacted]");
    let answer: unknown;
    try {
      answer =
        "requestKey" in request
          ? await this.#json(
              "PUT",
              path,
              input,
              undefined,
              signal,
              {},
              {
                [IDEMPOTENCY_KEY_HEADER]: request.requestKey,
              }
            )
          : await this.#json(
              "GET",
              [...path, request.receiptId.toLowerCase()],
              undefined,
              undefined,
              signal
            );
    } catch (error) {
      if (receiptId === undefined && answeredByOlderBuild(error)) {
        throw new Error(
          "Dispatch did not confirm its durable report capability. Send the same handoff_complete call again."
        );
      }
      if (
        error instanceof DispatchServiceError &&
        error.fromDispatch &&
        (error.status < 500 ||
          (error.status === 503 && error.code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE))
      ) {
        throw scrubError(
          new DispatchServiceError(redact(error.code), error.status, redact(messageFor(error)))
        );
      }
      throw new Error(`Dispatch did not confirm the task report. ${retryWords}`);
    }
    const parsed = WorkflowRunReportReceiptSchema.safeParse(answer);
    if (
      !parsed.success ||
      parsed.data.issue !== issue ||
      parsed.data.run !== runId ||
      parsed.data.launch !== input.launch ||
      (receiptId === undefined
        ? parsed.data.status !== "accepted" && parsed.data.status !== "historical"
        : parsed.data.id !== receiptId)
    ) {
      throw new Error(`Dispatch did not return a receipt for this task report. ${retryWords}`);
    }
    const redactValues = (fields: Record<string, unknown>): void => {
      for (const field in fields) {
        if (!Object.hasOwn(fields, field)) continue;
        const value = fields[field];
        if (typeof value === "string") {
          fields[field] = redact(value);
        } else if (value !== null && typeof value === "object") {
          redactValues(value as Record<string, unknown>);
        }
      }
    };
    redactValues(parsed.data);
    return parsed.data;
  }

  async writeHandoff(
    issue: string,
    phase: string,
    input: { readonly actor: Actor; readonly body: string }
  ): Promise<WithWriteRecipients<HandoffSummary>> {
    return this.#write(
      "POST",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "handoffs"],
      WRITE_ROWS.writeHandoff,
      { ...input, phase }
    );
  }

  async listHandoffs(issue: string): Promise<HandoffSummary[]> {
    return this.#everyRow<HandoffSummary>(
      ["api", "v2", "issues", await this.#resolveIssue(issue), "handoffs"],
      ({ id }) => id
    );
  }

  async latestHandoff(issue: string, phase: string): Promise<Handoff | undefined> {
    const page: PageOfHandoffV2 = await this.#json(
      "GET",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "handoffs"],
      undefined,
      { phase, sort: "-version", limit: 1, include: "body" }
    );
    const latest = page.items?.[0];
    if (latest === undefined) return undefined;
    if (latest.body === undefined) {
      throw new Error(`Dispatch answered handoff ${latest.id} without its body.`);
    }
    return { ...latest, body: latest.body };
  }

  async handoff(id: string): Promise<Handoff> {
    return this.#json("GET", ["api", "v2", "handoffs", id]);
  }

  async applyConversationNodes(
    issue: string,
    input: NodeOperationsInput
  ): Promise<WithWriteRecipients<NodeOperationsWritten>> {
    return this.#write(
      "POST",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "node-operations"],
      WRITE_ROWS.conversationNodes,
      input
    );
  }

  async listSteps(
    issue: string
  ): Promise<{ readonly issue: string; readonly tasks: readonly StepTask[] }> {
    const key = await this.#resolveIssue(issue);
    const tasks = await this.#everyRow<StepTask>(
      ["api", "v2", "issues", key, "step-tasks"],
      ({ task }) => task
    );
    return { issue: key, tasks };
  }

  async listIssueSubscribers(issue: string): Promise<Subscriber[]> {
    return this.#everySubscriber([
      "api",
      "v2",
      "issues",
      await this.#resolveIssue(issue),
      "subscribers",
    ]);
  }

  async listFinishedIssues(project: string, window: PlansWindow): Promise<FinishedIssue[]> {
    return this.#wholeList(["api", "v2", "projects", project, "plans"], (row) => row.issue, window);
  }

  async listFinishedIssuePage(
    project: string,
    query: PlansWindow & { readonly planned_or_rated?: true; readonly limit: number }
  ): Promise<PageOfFinishedIssue> {
    return this.#json("GET", ["api", "v2", "projects", project, "plans"], undefined, query);
  }

  async getIssueReferenceSummary(
    issue: string,
    query?: { readonly mentions: false }
  ): Promise<ReferenceSummaryV2> {
    return this.#json(
      "GET",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "reference-summary"],
      undefined,
      query
    );
  }

  async getIssueMentions(issue: string, query: IssueMentionsQuery): Promise<PageOfReferenceRowV2> {
    return this.#json(
      "GET",
      ["api", "v2", "issues", await this.#resolveIssue(issue), "references"],
      undefined,
      query
    );
  }

  async readLinksWithin(issueRef: string): Promise<PlacedLink[]> {
    const asked = { to: issueRef, kind: "prevented_by,part_of", within: true };
    return (await this.#everyLink(asked)).links;
  }

  async getReferences(query: GraphReferencesQuery): Promise<GraphReferences> {
    const { kind = [], dependencyKind } = query;
    const { node, links } = await this.#everyLink({
      ...("to" in query ? { to: query.to } : { from: query.from }),
      ...(kind.length === 0 ? {} : { kind: kind.join(",") }),
      ...(dependencyKind === undefined ? {} : { dependency_kind: dependencyKind }),
    });
    return {
      node,
      edges: links.map(({ at, ...link }) => (at === undefined ? link : { ...link, block: at })),
    };
  }

  async #everyLink(asked: object): Promise<NodeLinks> {
    const first = await this.#json<LinksPagedByOffset | HoldersPagedByNext>(
      "GET",
      LINKS_PATH,
      undefined,
      { ...asked, limit: LIST_PAGE }
    );
    if ("node" in first) return this.#everyLinkByOffset(asked, first);
    const [end, direction] =
      first.to === null ? ([first.from, "out"] as const) : ([first.to, "in"] as const);
    const links = (await this.#everyHolderByNext(first)).flatMap(({ node, links: held }) =>
      (held ?? []).map((link): PlacedLink => ({ node, ...link, direction }))
    );
    const newestFirst = (left: PlacedLink, right: PlacedLink) =>
      Date.parse(right.created_at) - Date.parse(left.created_at);
    return { node: end, links: links.sort(newestFirst) };
  }

  async #everyLinkByOffset(asked: object, first: LinksPagedByOffset): Promise<NodeLinks> {
    let { node } = first;
    let unread: LinksPagedByOffset | undefined = first;
    const placed = await everyRow(
      async ({ limit, offset }) => {
        const query = { ...asked, limit, offset };
        const page =
          unread ?? (await this.#json<LinksPagedByOffset>("GET", LINKS_PATH, undefined, query));
        unread = undefined;
        ({ node } = page);
        const items = (page.items ?? []).map((link, index) => ({ place: offset + index, link }));
        return { items, total: page.total };
      },
      (row) => JSON.stringify(row),
      listMoved(LINKS_PATH)
    );
    return { node, links: placed.map(({ link }) => link) };
  }

  async #everyHolderByNext(first: HoldersPagedByNext): Promise<LinkHolder[]> {
    const holders = [...(first.items ?? [])];
    for (let { next } = first; next; ) {
      const query = Object.fromEntries(new URL(next, this.#baseUrl).searchParams);
      const page = await this.#json<HoldersPagedByNext>("GET", LINKS_PATH, undefined, query);
      holders.push(...(page.items ?? []));
      next = page.next;
    }
    return holders;
  }

  #writePayload<T>(method: string, url: string, answer: WriteAnswer, write: WriteCall): T {
    const stores = rowStores(write.row);
    if (!answer.response.ok) {
      if (!stores && answer.echoed && answer.code === IDEMPOTENCY_KEY_COMMITTED)
        throw this.#missingWriteAnswer(method, url, answer.response, write, answer.text);
      return this.#payloadOf<T>(
        method,
        url,
        answer,
        stores,
        write.refusals,
        stores && answer.echoed
      );
    }
    if (NULL_BODY_STATUSES.has(answer.response.status) && !stores)
      return this.#payloadOf<T>(method, url, answer, stores);
    const value = answer.json?.value;
    const replayed = answer.response.headers.get(IDEMPOTENCY_REPLAYED_HEADER)?.trim() === "?1";
    if (answerNotKept(answer.response.status, replayed, value)) {
      throw this.#missingWriteAnswer(
        method,
        url,
        answer.response,
        write,
        answer.text,
        undefined,
        IDEMPOTENCY_ANSWER_NOT_KEPT
      );
    }
    const parsed = write.row.safeParse(value);
    if (!parsed.success)
      throw this.#missingWriteAnswer(
        method,
        url,
        answer.response,
        write,
        answer.text,
        parsed.error
      );
    return value as T;
  }

  #missingWriteAnswer(
    method: string,
    url: string,
    response: Response,
    write: WriteCall,
    text: string,
    cause?: unknown,
    code: DispatchLandedCode = DISPATCH_ANSWER_LOST
  ): Error {
    const shown = requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING);
    if (!rowStores(write.row))
      return code === IDEMPOTENCY_ANSWER_NOT_KEPT && keyEchoed(response, write.key)
        ? new DispatchAnswerNotKeptError(response.status, method, shown)
        : new DispatchAnswerMissingError(response.status, method, shown, { cause });
    if (keyEchoed(response, write.key))
      return new DispatchWriteLandedError(code, response.status, method, shown, { cause });
    const names =
      keyNamedBack(response) === "" ? "naming no key back" : "naming another request's key back";
    return new DispatchWriteUnsettledError(
      this.#gatewayError(method, url, response, text, "the write's answer", true, {
        advice: "the write may have reached Dispatch behind what answered it",
        also: `${names}, `,
      }),
      write.progress.sent,
      write.key
    );
  }

  async #writeAnswer<T>(
    method: WriteMethod,
    path: readonly string[],
    row: WriteRow,
    body?: unknown,
    options: WriteOptions = {}
  ): Promise<{ readonly status: number; readonly payload: T }> {
    const url = this.#url(path, options.query);
    const write = this.#writeCall(method, url, row, options);
    const answer = await this.#sendWrite(
      method,
      url,
      body === undefined ? undefined : { content: JSON.stringify(body), type: "application/json" },
      "application/json",
      options.signal,
      write,
      options.via,
      options.beforeSend
    );
    return {
      status: answer.response.status,
      payload: this.#writePayload<T>(method, url, answer, write),
    };
  }

  async #writeComment<T extends Comment>(
    method: WriteMethod,
    path: readonly string[],
    row: WriteRow,
    body: object,
    missing: readonly RefusalWording[] = []
  ): Promise<T> {
    return commentOf(
      await this.#write<T>(method, path, row, body, { refusals: [...EDIT_REFUSALS, ...missing] })
    );
  }

  async #putCommentState<T extends Comment>(
    id: string,
    row: WriteRow,
    state: "resolved" | "open" | "accepted" | "rejected",
    actor: Actor
  ): Promise<T> {
    return this.#writeComment(
      "PUT",
      ["api", "v2", "comments", id, "state"],
      row,
      { state, actor },
      missingCommentRefusals(id)
    );
  }

  async #write<T>(
    method: WriteMethod,
    path: readonly string[],
    row: WriteRow,
    body?: unknown,
    options: WriteOptions = {}
  ): Promise<T> {
    return (await this.#writeAnswer<T>(method, path, row, body, options)).payload;
  }

  async #everyRow<T>(
    path: readonly string[],
    keyOf: (row: T) => string,
    query: Readonly<Record<string, string>> = {}
  ): Promise<T[]> {
    return everyRow(({ offset }) => this.#listPage<T>(path, query, offset), keyOf, listMoved(path));
  }

  async #everySubscriber(path: readonly string[]): Promise<Subscriber[]> {
    const found = new Map<string, Subscriber>();
    let listed: number | undefined;
    for (let reading = 1; reading <= LIST_READINGS; reading++) {
      for (let offset = 0; offset === 0 || offset < (listed ?? 0); offset += LIST_PAGE) {
        const { items, total } = await this.#listPage<Subscriber>(path, {}, offset);
        if (total !== listed || found.size > total) found.clear();
        listed = total;
        for (const row of items ?? []) found.set(row.session_id, row);
        if (found.size === total) {
          return [...found.values()].sort(
            (left, right) =>
              right.last_seen - left.last_seen || (left.session_id < right.session_id ? -1 : 1)
          );
        }
      }
    }
    throw new Error(listMoved(path));
  }

  #listPage<T>(path: readonly string[], query: Readonly<Record<string, string>>, offset: number) {
    return this.#json<ListPage<T>>("GET", path, undefined, { ...query, limit: LIST_PAGE, offset });
  }

  async specCheckResults(
    project: string,
    commit: string,
    check?: string
  ): Promise<SpecCheckResult[]> {
    return this.#everyRow<SpecCheckResult>(
      ["api", "v2", "projects", project, "spec-check-results"],
      ({ id }) => id,
      { commit, ...(check === undefined ? {} : { check }) }
    );
  }

  async recordSpecCheckResult(
    project: string,
    input: SpecCheckResultInput
  ): Promise<WithWriteRecipients<SpecCheckResult>> {
    const { commit, check, verdict, observed } = input;
    const body = { commit, check, verdict, observed };
    return this.#write(
      "POST",
      ["api", "v2", "projects", project, "spec-check-results"],
      WRITE_ROWS.recordSpecCheckResult,
      body
    );
  }

  async #resolveIssue(issueReference: string, read: AsOfRead = {}): Promise<string> {
    if (!issueReference.includes("#")) return issueReference;
    const key = `${read.asOf ?? ""}\n${issueReference}`;
    let resolved = this.#resolvedIssues.get(key);
    if (!resolved) {
      resolved = this.#issueLinkedTo(issueReference, read);
      this.#resolvedIssues.set(key, resolved);
    }
    try {
      return await resolved;
    } catch (error) {
      this.#resolvedIssues.delete(key);
      throw error;
    }
  }

  async #issueLinkedTo(reference: string, read: AsOfRead): Promise<string> {
    const page: IssueListPageV2 = await this.#read(
      ["api", "v2", "issues"],
      { ref: reference },
      { asOf: read.asOf, answeredAt: (cut) => read.answeredAt?.(cut) }
    );
    const [key, ...others] = (page.items ?? []).map((issue) => issue.key).sort();
    if (key === undefined) {
      throw new DispatchServiceError(
        "ISSUE_NOT_FOUND",
        404,
        `no Dispatch issue is linked to ${reference}`
      );
    }
    if (others.length > 0) {
      throw new DispatchServiceError(
        "AMBIGUOUS_ISSUE_REF",
        400,
        `external issue reference "${reference}" is linked to multiple Dispatch issues: ${[key, ...others].join(", ")}`
      );
    }
    return key;
  }

  #wholeList<Row>(
    path: readonly string[],
    keyOf: (row: Row) => string,
    query: object = {}
  ): Promise<Row[]> {
    return everyRow(
      (page) => this.#json<ListPage<Row>>("GET", path, undefined, { ...query, ...page }),
      keyOf,
      LIST_KEPT_CHANGING
    );
  }

  async #readPost<T>(
    path: readonly string[],
    query: object | undefined,
    read: AsOfRead,
    refusals: readonly RefusalWording[]
  ): Promise<T> {
    return await this.#json<T>("GET", path, undefined, query, undefined, read, undefined, refusals);
  }

  async #json<T>(
    request: JsonRequest,
    path: readonly string[],
    body?: unknown,
    query?: object,
    signal?: AbortSignal,
    read: RequestRead = {},
    headers?: Readonly<Record<string, string>>,
    refusals?: readonly RefusalWording[]
  ): Promise<T> {
    const { method, writes } = UNKEYED_REQUESTS[request];
    const url = this.#url(path, query, read.asOf);
    const encoded: EncodedBody | undefined =
      body === undefined ? undefined : { content: JSON.stringify(body), type: "application/json" };
    const repeat: ReadRepeat | undefined = writes ? undefined : { spent: false };
    const attempt = async (): Promise<T> => {
      const { answer: response } = await this.#send(
        method,
        url,
        writes,
        encoded,
        undefined,
        signal,
        headers,
        repeat
      );
      return this.#answerAtCut(url, response, read, () =>
        this.#response<T>(method, url, response, writes, refusals)
      );
    };
    return read.noRouteStands ? attempt() : this.#noRoute(attempt, signal);
  }

  async #read<T>(
    path: readonly string[],
    query: object | undefined,
    read: RequestRead,
    signal?: AbortSignal,
    headers?: Readonly<Record<string, string>>
  ): Promise<T> {
    return await this.#json<T>("GET", path, undefined, query, signal, read, headers);
  }

  async #answerAtCut<T>(
    url: string,
    response: Response,
    read: DocumentRead,
    payload: () => Promise<T>
  ): Promise<T> {
    const answer = await payload().catch((error: unknown) => {
      throw this.#refusedAtCut(error, url, response, read.asOf);
    });
    this.#answeredAtCut(url, response, read);
    if (
      response.headers.get(DISPATCH_DOCUMENT_RETIRED_HEADER)?.trim() ===
      DISPATCH_DOCUMENT_RETIRED_VALUE
    ) {
      read.retired?.();
    }
    return answer;
  }

  #refusedAtCut(
    error: unknown,
    url: string,
    response: Response,
    asOf: string | undefined
  ): unknown {
    if (asOf === undefined || !(error instanceof DispatchServiceError) || !error.fromDispatch) {
      return error;
    }
    const words = asOfRefusalWords(
      error,
      `GET ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)}`,
      asOf,
      response.headers.get(DISPATCH_AS_OF_FILLED_THROUGH_HEADER)
    );
    return words === undefined ? error : new DispatchServiceError(error.code, error.status, words);
  }

  #answeredAtCut(url: string, response: Response, read: AsOfRead): void {
    const cut = response.headers.get(DISPATCH_AS_OF_HEADER);
    if (cut === null) {
      if (read.asOf === undefined) return;
      throw new AsOfNotAnswered(
        `GET ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)}`,
        read.asOf
      );
    }
    read.answeredAt?.(cut);
    const absent = parseAsOfAbsent(response.headers.get(DISPATCH_AS_OF_ABSENT_HEADER));
    if (absent.length > 0) read.absent?.(absent);
  }

  async #noRoute<T>(attempt: () => Promise<T>, signal?: AbortSignal): Promise<T> {
    if (!this.#retryNoRoute) return await attempt();
    return await retryNoRoute(attempt, isNoRoute, {
      exhausted: () => new DispatchNoRouteError(),
      signal: signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal]),
      sleep: this.#sleep,
    });
  }

  #refusalOfNoRoute(
    error: unknown,
    path: readonly string[],
    refuse: (route: string) => DispatchServiceError
  ): unknown {
    if (!answeredByOlderBuild(error)) return error;
    return refuse(`POST /${path.map((segment) => encodeURIComponent(segment)).join("/")}`);
  }

  #writeCall(
    method: WriteMethod,
    url: string,
    row: WriteRow,
    {
      key,
      refusals = [],
      prefer,
      commitsStepsFirst = false,
      saysWait = false,
      checkCredentialEcho = false,
    }: Pick<
      WriteOptions,
      "key" | "refusals" | "prefer" | "commitsStepsFirst" | "saysWait" | "checkCredentialEcho"
    >
  ): WriteCall {
    return {
      key: key ?? crypto.randomUUID(),
      refusals,
      request: `${method} ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)}`,
      row,
      progress: { sent: 0, running: false, toldRunning: false },
      prefer,
      commitsStepsFirst,
      saysWait,
      checkCredentialEcho,
    };
  }

  async #upload<T>(
    path: readonly string[],
    input: CreateArtifactInput,
    row: WriteRow,
    key?: string,
    refusals: readonly RefusalWording[] = UPLOAD_REFUSALS
  ): Promise<T> {
    if (input.file === undefined) {
      return this.#write("POST", path, row, input, { key, refusals });
    }
    const form = new FormData();
    form.set("name", input.name);
    if (input.summary !== undefined) form.set("summary", input.summary);
    if (input.precondition !== undefined)
      form.set("precondition", JSON.stringify(input.precondition));
    if (input.delete_count !== undefined) form.set("delete_count", String(input.delete_count));
    if (input.actor !== undefined) form.set("actor", JSON.stringify(input.actor));
    form.set("file", input.file, input.name);
    return this.#form(path, form, row, { key, refusals });
  }

  async #form<T>(
    path: readonly string[],
    form: FormData,
    row: WriteRow,
    options: Pick<WriteOptions, "key" | "refusals">
  ): Promise<T> {
    const url = this.#url(path);
    const encoded = new Response(form);
    const type = encoded.headers.get("Content-Type") ?? "multipart/form-data";
    const body: EncodedBody = { content: new Uint8Array(await encoded.arrayBuffer()), type };
    const write = this.#writeCall("POST", url, row, options);
    const answer = await this.#sendWrite("POST", url, body, "application/json", undefined, write);
    return this.#writePayload<T>("POST", url, answer, write);
  }

  async #writingNothing<T>(
    method: WriteMethod,
    path: readonly string[],
    row: WriteRow,
    body: unknown,
    options: Pick<WriteOptions, "query" | "refusals"> = {}
  ): Promise<T> {
    for (let keys = 1; ; keys++) {
      try {
        return await this.#write<T>(method, path, row, body, options);
      } catch (error) {
        if (!(error instanceof DispatchAnswerNotKeptError) || keys === 2) throw error;
      }
    }
  }

  async #route(
    method: "GET" | DispatchApiMethod,
    path: string,
    body?: string,
    read: CutlessRead = {}
  ): Promise<RouteAnswer> {
    const { writes } = UNKEYED_REQUESTS[method];
    const keyed = (method === "PUT" || method === "DELETE") && putOrDeleteReadsKey(path);
    const target = new URL(path.slice(1), `${this.#baseUrl}/`);
    const url = target.toString();
    const encoded = body === undefined ? undefined : { content: body, type: "application/json" };
    if (method === sessionMoveReservationMethod(path)) {
      let response: Response;
      try {
        ({ answer: response } = await this.#sendOnce(
          method,
          url,
          encoded,
          "application/json",
          undefined,
          undefined,
          false,
          []
        ));
      } catch {
        throw new Error(
          "Dispatch session move reservation got no HTTP response; it may have taken effect"
        );
      }
      const message = "Dispatch session move reservation response body omitted";
      if (await answersNoRoute(response)) throw new Error(`${message} (HTTP 404 NO_ROUTE)`);
      if (!response.ok) throw new Error(`${message} (HTTP ${response.status})`);
      return { status: response.status, payload: { message, status: response.status } };
    }
    const { answer: response, presentations } = await this.#send(
      method,
      url,
      writes,
      encoded,
      undefined,
      undefined,
      writes
        ? {
            Prefer: WRITE_RECIPIENTS_PREFERENCE,
            ...(keyed ? { [IDEMPOTENCY_KEY_HEADER]: crypto.randomUUID() } : {}),
          }
        : undefined,
      writes ? undefined : { spent: false }
    );
    if (!response.ok) {
      return {
        status: response.status,
        payload: await this.#response(method, url, response, writes),
      };
    }
    const answer = await this.#routeAnswer(method, url, response, presentations, writes);
    this.#answeredAtCut(url, response, read);
    return answer;
  }

  async #routeAnswer(
    method: "GET" | DispatchApiMethod,
    url: string,
    response: Response,
    presentations: readonly Readonly<Record<string, string>>[],
    writes: boolean
  ): Promise<RouteAnswer> {
    const bytes = new Uint8Array(await response.arrayBuffer());
    const credentials = new Set(this.#sent.with(this.token));
    for (const headers of presentations) addPresentedCredentials(credentials, headers);
    const raw = Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    refuseCredentialEcho(response.status, raw, credentials);
    if (!isAttachment(response.headers) && isJson(response)) {
      const text = new TextDecoder().decode(bytes);
      const json = parsedJson(response, text, credentials, {
        unkeyedWrite: writes,
        checkCredentialEcho: true,
      });
      if (json !== undefined) {
        return {
          status: response.status,
          payload: this.#payloadOf(method, url, { response, text, json }, writes),
        };
      }
    }
    return {
      status: response.status,
      body: bytes,
      type: response.headers.get("Content-Type") ?? undefined,
    };
  }

  async #send(
    method: string,
    url: string,
    writes: boolean,
    body?: EncodedBody,
    accept = "application/json",
    signal?: AbortSignal,
    headers?: Readonly<Record<string, string>>,
    repeat?: ReadRepeat
  ): Promise<SentRequest> {
    const presentations: Readonly<Record<string, string>>[] = [];
    const once = (): Promise<OneSend> =>
      this.#sendOnce(method, url, body, accept, signal, headers, writes, presentations, repeat);
    let toldStale = false;
    let current: SentRequest;
    for (let attempt = 1; ; attempt++) {
      let sent = await once();
      if (!toldStale && this.#credential.stale !== undefined && (await tokenNotLive(sent.answer))) {
        toldStale = true;
        this.#credential.stale(undefined, sent.presented);
        sent = await once();
      }
      const { answer } = sent;
      const refusal = await refusalToWaitOut(method, answer, writes, this.#sent.with(this.token));
      if (refusal === undefined) {
        current = { answer, presentations };
        break;
      }
      const asked = retryAfterMs(answer.headers);
      const waitMs = asked || WAIT_OUT_DEFAULT_MS;
      const seconds = Math.ceil(waitMs / 1_000);
      const wait = waitMs + Math.random() * WAIT_OUT_JITTER_MS;
      const refused =
        `${refusal.error}; Dispatch refused ${attempt === 1 ? "1 attempt" : `${attempt} attempts`} ` +
        `with ${answer.status} ${refusal.code}`;
      if (attempt > WAIT_OUT_RETRIES) {
        throw refusalError(
          answer,
          refusal,
          asked > 0
            ? `${refused}, waiting out its Retry-After between them, so wait ${seconds} s ` +
                "(Retry-After) and try again"
            : `${refused}, waiting between them, and the last asked for no wait the client ` +
                `could use, so wait ${seconds} s and try again`
        );
      }
      const pastDeadline =
        asked > 0
          ? `${refused}, and waiting the ${seconds} s it asks for (Retry-After) would pass the ` +
            `client's deadline, so wait ${seconds} s and try again`
          : `${refused}, and waiting ${seconds} s, as it asked for no wait the client could ` +
            `use, would pass the client's deadline, so wait ${seconds} s and try again`;
      if (performance.now() + wait + WAIT_OUT_SEND_RESERVE_MS >= this.#deadlineAt) {
        throw refusalError(answer, refusal, pastDeadline);
      }
      try {
        await (this.writeRetry.pause ?? pauseFor)(
          wait,
          signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal])
        );
      } catch (error) {
        if (signal?.aborted !== true && stoppedEvent(this.#signal, false, error) === "deadline") {
          throw refusalError(answer, refusal, pastDeadline);
        }
        throw error;
      }
    }
    if (!writes || !mayHaveReachedServer(current.answer.status)) return current;
    const refusal: unknown = await this.#response(method, url, current.answer, writes).catch(
      (error: unknown) => error
    );
    if (
      refusal instanceof DispatchServiceError &&
      refusal.fromDispatch &&
      !storedNothing(refusal.status, refusal.code) &&
      !tokenNotChecked(refusal)
    ) {
      throw new DispatchWriteUnsettledError(refusal, 1, undefined);
    }
    throw refusal;
  }

  async #present(
    method: string,
    url: string,
    limit: AbortSignal,
    presentations: Readonly<Record<string, string>>[]
  ): Promise<Readonly<Record<string, string>>> {
    const presented = await this.#credential.headers(
      method,
      url,
      undefined,
      this.#credentialSignal(limit)
    );
    this.#sent.note(presented);
    presentations.push(presented);
    return presented;
  }

  async #sendOnce(
    method: string,
    url: string,
    body: EncodedBody | undefined,
    accept: string,
    signal: AbortSignal | undefined,
    headers: Readonly<Record<string, string>> | undefined,
    writes: boolean,
    presentations: Readonly<Record<string, string>>[],
    repeat?: ReadRepeat
  ): Promise<OneSend> {
    const limit = signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal]);
    const requested = {
      Accept: accept,
      ...(body === undefined ? {} : { "Content-Type": body.type }),
      ...headers,
    };
    if (repeat !== undefined) {
      return this.#readAnswer(method, url, body, requested, limit, presentations, repeat);
    }
    const presented = await this.#present(method, url, limit, presentations);
    const request = (): string =>
      `${method} ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)}`;
    let answer: Response;
    try {
      answer = await this.#fetch(url, {
        method,
        headers: requestHeaders(requested, presented, this.#userAgent),
        signal: limit,
        ...(body === undefined ? {} : { body: body.content }),
      });
    } catch (error) {
      if (!writes) throw error;
      const stop = stoppedEvent(limit, true, error);
      if (
        stop === "cancelled-in-flight" ||
        (error instanceof DispatchUnreachableError && error.reachedNothing) ||
        error instanceof AirlockTunnelRefusedError
      ) {
        throw error;
      }
      const last = error instanceof Error ? error : new Error(String(error));
      throw new DispatchWriteUnsettledError(
        last,
        1,
        undefined,
        unansweredClause(stop ?? "reset", request(), last)
      );
    }
    const { status, statusText, headers: answerHeaders } = answer;
    if (!writes || !canHoldBody(status)) return { answer, presented };
    let bytes: ArrayBuffer;
    try {
      bytes = await answer.arrayBuffer();
    } catch (error) {
      const { event, failure } = bodyInterruption(limit, error, request(), status);
      if (event === "cancelled-in-flight") throw error;
      const last = failure instanceof Error ? failure : new Error(String(failure));
      throw new DispatchWriteUnsettledError(
        last,
        1,
        undefined,
        unansweredClause(event, request(), last)
      );
    }
    return {
      answer: new Response(bytes, { status, statusText, headers: answerHeaders }),
      presented,
    };
  }

  #readAnswer(
    method: string,
    url: string,
    body: EncodedBody | undefined,
    requested: Readonly<Record<string, string>>,
    limit: AbortSignal,
    presentations: Readonly<Record<string, string>>[],
    repeat: ReadRepeat
  ): Promise<OneSend> {
    let sent = false;
    const endsBeforeSilence = this.#deadlineAt - performance.now() <= READ_SILENCE_MS;
    const ask = async ({ signal, moved }: Ask) => {
      const bound = AbortSignal.any([limit, signal]);
      const presented = await this.#present(method, url, bound, presentations);
      sent = true;
      moved();
      const answer = await this.#fetch(url, {
        method,
        headers: requestHeaders(requested, presented, this.#userAgent),
        signal: bound,
        ...(body === undefined ? {} : { body: body.content }),
      });
      moved();
      const { status, statusText, headers, body: stream } = answer;
      if (stream === null || !canHoldBody(status)) return { answer, presented };
      const chunks: Uint8Array[] = [];
      for await (const chunk of stream) {
        moved();
        chunks.push(chunk);
      }
      const whole = new Response(Buffer.concat(chunks), { status, statusText, headers });
      return { answer: whole, presented };
    };
    return firstWholeAnswer({
      ask,
      armSilence: endsBeforeSilence ? () => () => {} : (this.writeRetry.armSilence ?? armTimer),
      broke: (error) => sent && !limit.aborted && connectionBroke(error),
      cancelled: (error) => stoppedEvent(limit, false, error) === "cancelled",
      final: ({ answer }) => !outage(answer.status),
      takeSecond: () => {
        const left = !repeat.spent;
        repeat.spent = true;
        return left;
      },
    });
  }

  async #sendWrite(
    method: string,
    url: string,
    body: EncodedBody | undefined,
    accept: string,
    signal: AbortSignal | undefined,
    write: WriteCall,
    via?: ProxyTransport,
    beforeSend?: () => void
  ): Promise<WriteAnswer> {
    let limit = signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal]);
    const { key, progress } = write;
    const stores = rowStores(write.row);
    const credential = via?.credential ?? this.#credential;
    const presentations = write.checkCredentialEcho ? new Set<string>() : undefined;
    const headers: Record<string, string> = {
      Accept: accept,
      [IDEMPOTENCY_KEY_HEADER]: key,
      ...(write.prefer === undefined ? {} : { Prefer: write.prefer }),
    };
    if (body !== undefined) headers["Content-Type"] = body.type;
    const {
      pausesMs,
      withinMs,
      queueFullWithinMs,
      silenceMs,
      inFlightPauseMs,
      inFlightWithinMs,
      lastAskAt,
      runPauseMs,
      runWithinMs,
    } = this.writeRetry;
    const pause = this.writeRetry.pause ?? pauseFor;
    const bodyBytes =
      body === undefined
        ? 0
        : typeof body.content === "string"
          ? Buffer.byteLength(body.content)
          : body.content.byteLength;
    const upload = bodyBytes >= STREAMED_BODY_MIN;
    const lastAsk = lastAskAt ?? this.#madeAt + inFlightWithinMs;
    const routeWaits = this.#retryNoRoute ? [...NO_ROUTE_RETRY_DELAYS_MS] : [];
    let state: WriteState = "nothing-sent";
    let deadTokenTold = false;
    let started = this.#now();
    let paced = 1;
    let mayStartRunAt: number | undefined;
    let runUntil: number | undefined;
    let toldRunWait = false;
    let inFlight = false;
    let credentialFailure: unknown;
    let login: string | undefined;
    const pastLastAsk = (): boolean => this.#now() > (runUntil ?? lastAsk);
    const attempt = async (): Promise<WriteAttempt> => {
      let presented: Readonly<Record<string, string>> | undefined;
      try {
        limit.throwIfAborted();
        presented = await credential.headers(method, url, undefined, this.#credentialSignal(limit));
        this.#sent.note(presented);
        limit.throwIfAborted();
      } catch (error) {
        return {
          event: stoppedEvent(limit, false, error) ?? credentialEvent(error),
          failure: error,
          ...(presented === undefined ? {} : { presented }),
          ...(error === limit.reason ? {} : { credentialFailure: error }),
        };
      }
      const identity = credential.identity?.(presented);
      if (state === "may-have-landed" && identity !== login) {
        return {
          event: "no-credential-final",
          failure: new Error(
            `${write.request} would present as another identity than the attempt before it (a sign-out, a sign-in or a session switch came between them), which Dispatch may key apart from the write, so it is not sent again`
          ),
          presented,
        };
      }
      if (state === "nothing-sent") beforeSend?.();
      if (presentations !== undefined) addPresentedCredentials(presentations, presented);
      const sent = { as: identity, with: presented, at: this.#now() };
      progress.sent += 1;
      let response: Response;
      try {
        response = await this.#attempt(
          url,
          method,
          requestHeaders(
            write.saysWait
              ? { ...headers, Prefer: `wait=${Math.floor(this.#msLeft() / 1000)}` }
              : headers,
            presented,
            this.#userAgent
          ),
          body,
          silenceMs,
          limit,
          credential,
          via?.init
        );
      } catch (error) {
        return {
          event:
            stoppedEvent(limit, true, error) ??
            (error instanceof AirlockTunnelRefusedError
              ? proxyEvent(error.status, false)
              : error instanceof WriteAttemptSilent
                ? "silence"
                : error instanceof DispatchUnreachableError && error.reachedNothing
                  ? "unreached"
                  : "reset"),
          failure: error,
          presented,
          sent,
        };
      }
      const echoed = keyEchoed(response, key);
      const heard = { retryAfterMs: retryAfterMs(response.headers) };
      const tokens = this.#sent.with(this.token);
      const checkCredentialEcho = response.ok && presentations !== undefined;
      if (checkCredentialEcho) {
        for (const token of tokens) presentations.add(token);
      }
      let answer: WriteAnswer;
      try {
        answer = await writeAnswer(
          response,
          echoed,
          checkCredentialEcho ? presentations : tokens,
          checkCredentialEcho
        );
      } catch (error) {
        if (error instanceof DispatchCredentialEchoError) throw error;
        return {
          ...bodyInterruption(limit, error, write.request, response.status),
          presented,
          sent,
          heard,
        };
      }
      return {
        event: answerEvent(
          answer,
          credential.stale !== undefined && !deadTokenTold,
          write.commitsStepsFirst
        ),
        answer,
        presented,
        sent,
        heard,
      };
    };
    const next = async (): Promise<WriteAttempt> => {
      const result = await attempt();
      if (result.presented !== undefined) credentialFailure = undefined;
      if (result.credentialFailure !== undefined) credentialFailure = result.credentialFailure;
      if (result.sent !== undefined) {
        login = result.sent.as;
        if (result.event !== "in-flight" || mayStartRunAt === undefined) {
          mayStartRunAt = result.sent.at;
        }
      }
      if (result.event === "in-flight") progress.toldRunning = true;
      return result;
    };
    const waitStopped = (error: unknown): WriteAttempt => ({
      ...(state === "nothing-sent" && error instanceof Error && error.name === "TimeoutError"
        ? last
        : {}),
      event: stoppedEvent(limit, false, error) ?? "cancelled",
      failure: error,
    });
    let last = await next();
    let event = last.event;
    for (;;) {
      const step = writeStep(state, event, stores);
      state = step.state;
      if ((event === "silence" || event === "in-flight") && !upload) {
        if (!stores) {
          inFlight = true;
        } else if (runUntil === undefined && mayStartRunAt !== undefined) {
          runUntil = Math.max(lastAsk, mayStartRunAt + runWithinMs);
          progress.running = true;
          this.#extendOnce(runUntil - this.#now() + silenceMs);
          limit = signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal]);
        }
      }
      switch (step.action) {
        case "settle":
          if (last.answer === undefined) {
            throw new Error(`${write.request}: the write table settled on ${event} with no answer`);
          }
          return last.answer;
        case "end":
          throw await this.#endWrite(
            method,
            url,
            state,
            event === "exhausted" ? last.event : event,
            last.answer,
            state === "nothing-sent" &&
              credentialFailure !== undefined &&
              (event === "deadline" || event === "cancelled")
              ? credentialFailure
              : last.failure,
            write,
            event === "exhausted" && last.event === "no-route" && this.#retryNoRoute,
            via
          );
        case "retry-at-once":
          deadTokenTold = true;
          credential.stale?.(undefined, last.sent?.with);
          if (pastLastAsk()) {
            event = "exhausted";
            continue;
          }
          last = await next();
          event = last.event;
          continue;
        case "retry-route": {
          const delay = routeWaits.shift();
          if (delay === undefined) {
            event = "exhausted";
            continue;
          }
          try {
            await this.#sleep(jitteredDelay(delay), limit);
          } catch (error) {
            last = waitStopped(error);
            event = last.event;
            continue;
          }
          if (pastLastAsk()) {
            event = "exhausted";
            continue;
          }
          started = this.#now();
          paced = 1;
          last = await next();
          event = last.event;
          continue;
        }
        case "retry": {
          const now = this.#now();
          const inFlightPace = Math.min(pausesMs[paced - 1] ?? inFlightPauseMs, inFlightPauseMs);
          let scheduled: number | undefined;
          let latest: number;
          if (runUntil !== undefined) {
            scheduled = now < lastAsk ? inFlightPace : runPauseMs;
            latest = runUntil;
            if (latest > now) scheduled = Math.min(scheduled, latest - now);
          } else if (inFlight) {
            scheduled = inFlightPace;
            latest = lastAsk;
          } else if (last.answer?.code === "EDIT_QUEUE_FULL") {
            scheduled = pausesMs[paced - 1] ?? pausesMs.at(-1);
            latest = Math.min(this.#madeAt + queueFullWithinMs, lastAsk);
          } else {
            scheduled = pausesMs[paced - 1];
            latest = Math.min(started + withinMs, lastAsk);
          }
          let retryAfter = last.heard?.retryAfterMs ?? 0;
          if (write.saysWait && scheduled !== undefined) {
            const lastPause = Math.max(LAST_ASKS_PAUSE_MIN_MS, this.#msLeft() / 2);
            scheduled = Math.min(scheduled, lastPause);
            if (last.event === "in-flight") {
              retryAfter = Math.min(retryAfter, lastPause);
            }
          }
          const wait = Math.max(scheduled ?? 0, retryAfter);
          const again = scheduled !== undefined && now + wait <= latest;
          if (!again) {
            event = "exhausted";
            continue;
          }
          if (runUntil !== undefined && !toldRunWait) {
            toldRunWait = true;
            this.#onRunWait?.({
              key,
              withinMs: Math.max(0, this.#deadlineAt - performance.now()),
              toldRunning: progress.toldRunning,
            });
          }
          try {
            await pause(wait, limit);
          } catch (error) {
            last = waitStopped(error);
            event = last.event;
            continue;
          }
          if (this.#now() > latest) {
            event = "exhausted";
            continue;
          }
          paced += 1;
          last = await next();
          event = last.event;
          continue;
        }
      }
    }
  }

  #credentialSignal(limit: AbortSignal): AbortSignal {
    return credentialDeadline(limit, Math.max(1, this.#deadlineAt - performance.now()));
  }

  #extendOnce(spanMs: number): void {
    if (!this.#extendable) return;
    this.#extendable = false;
    const now = performance.now();
    this.#deadlineAt = Math.max(this.#deadlineAt, now + spanMs);
    this.#signal = requestSignal(this.#stop, Math.max(0, this.#deadlineAt - now));
  }

  async outsideDeadline<Result>(work: () => Promise<Result>): Promise<Result> {
    const began = performance.now();
    const beganRetrying = this.#now();
    try {
      return await work();
    } finally {
      const now = performance.now();
      this.#deadlineAt += now - began;
      this.#madeAt += this.#now() - beganRetrying;
      this.#signal = requestSignal(this.#stop, Math.max(0, this.#deadlineAt - now));
    }
  }

  #msLeft(): number {
    return Math.max(0, this.#deadlineAt - performance.now());
  }

  #now(): number {
    return this.writeRetry.now?.() ?? performance.now();
  }

  async #attempt(
    url: string,
    method: string,
    headers: Record<string, string>,
    body: EncodedBody | undefined,
    silenceMs: number,
    limit: AbortSignal,
    credential: RequestCredential,
    transport?: ProxyTransport["init"]
  ): Promise<Response> {
    const cut = new AbortController();
    const silent = (): void => cut.abort(new WriteAttemptSilent(silenceMs));
    const armSilence = this.writeRetry.armSilence ?? armTimer;
    let disarm = armSilence(silenceMs, silent);
    let answered = false;
    let movedAt = this.#now();
    const moved = (at?: number): void => {
      const now = this.#now();
      const when = at ?? now;
      if (answered || when < movedAt) return;
      movedAt = when;
      disarm();
      disarm = armSilence(Math.max(0, silenceMs - (now - when)), silent);
    };
    const signal = AbortSignal.any([limit, cut.signal]);
    const sent = body === undefined ? { headers } : attemptBody(body, headers, moved);
    const key = headers[IDEMPOTENCY_KEY_HEADER];
    const stopAsking =
      sent.body instanceof ReadableStream && key !== undefined
        ? this.#askReceived(key, silenceMs, signal, credential, transport, () => movedAt, moved)
        : () => {};
    try {
      return await this.#fetch(url, { method, signal, ...transport, ...sent });
    } catch (error) {
      if (cut.signal.aborted && !limit.aborted) throw cut.signal.reason;
      throw error;
    } finally {
      answered = true;
      disarm();
      stopAsking();
    }
  }

  #askReceived(
    key: string,
    silenceMs: number,
    attempt: AbortSignal,
    credential: RequestCredential,
    transport: ProxyTransport["init"] | undefined,
    movedAt: () => number,
    moved: (at: number) => void
  ): () => void {
    const stop = new AbortController();
    const asking = AbortSignal.any([attempt, stop.signal]);
    const everyMs = silenceMs / 4;
    const url = this.#url(["api", "v2", "request-keys", key, "received"]);
    void (async () => {
      let earlier: { readonly received: number; readonly at: number } | undefined;
      for (;;) {
        try {
          await pauseFor(everyMs, asking);
        } catch {
          return;
        }
        if (this.#now() - movedAt() < everyMs) continue;
        const at = this.#now();
        const received = await this.#received(
          url,
          credential,
          transport,
          AbortSignal.any([asking, AbortSignal.timeout(everyMs)])
        );
        if (asking.aborted) return;
        if (received === undefined) continue;
        if (earlier !== undefined && received > earlier.received) moved(earlier.at);
        earlier = { received, at };
      }
    })();
    return () => stop.abort();
  }

  async #received(
    url: string,
    credential: RequestCredential,
    transport: ProxyTransport["init"] | undefined,
    signal: AbortSignal
  ): Promise<number | undefined> {
    try {
      const presented = await credential.headers("GET", url, undefined, signal);
      this.#sent.note(presented);
      const response = await this.#fetch(url, {
        headers: requestHeaders({ Accept: "application/json" }, presented, this.#userAgent),
        signal,
        ...transport,
      });
      if (!response.ok) {
        await response.body?.cancel();
        return undefined;
      }
      const receipt = parsedJson(response, await response.text(), [], {
        ignoreContentType: true,
      })?.value as RequestKeyReceived | undefined;
      return receipt?.received;
    } catch {
      return undefined;
    }
  }

  async #endWrite(
    method: string,
    url: string,
    state: WriteState,
    event: WriteEvent,
    answer: WriteAnswer | undefined,
    failure: unknown,
    write: WriteCall,
    routeSpent: boolean,
    via: ProxyTransport | undefined
  ): Promise<unknown> {
    const { request, progress } = write;
    if (
      answer?.response.status === 409 &&
      answer.code === IDEMPOTENCY_KEY_COMMITTED &&
      !answer.echoed
    ) {
      return this.#missingWriteAnswer(method, url, answer.response, write, answer.text);
    }
    let own: unknown = failure;
    if (answer?.proxy !== undefined) {
      own =
        via === undefined
          ? this.#airlockAnswer(answer, answer.proxy)
          : this.#proxyRefusal(
              request,
              via,
              answer.response.status,
              answer.proxy.code,
              answer.text,
              state,
              event
            );
    } else if (via !== undefined && failure instanceof AirlockTunnelRefusedError) {
      own = this.#proxyRefusal(
        request,
        via,
        failure.status,
        failure.proxyCode ?? failure.code,
        "",
        state,
        event
      );
    } else if (via !== undefined && failure instanceof DispatchUnreachableError) {
      own = this.#proxyUnreachable(via, failure, state);
    } else if (answer?.response.ok === true) {
      if (!answer.echoed || !rowStores(write.row)) {
        return this.#missingWriteAnswer(method, url, answer.response, write, answer.text);
      }
      const { status } = answer.response;
      own = new Error(
        answer.notJson
          ? `${request} answered ${status} with ${bodyForText(answer.text, this.#sent.with(this.token), "JSON")}, though every Dispatch write answers JSON, so something in Dispatch's place answered`
          : `${request} answered ${status} with a body that is not the JSON its Content-Type says`
      );
    } else if (answer !== undefined) {
      own =
        event === "no-route" && routeSpent
          ? new DispatchNoRouteError()
          : this.#payloadOrError(method, url, answer, rowStores(write.row), write.refusals);
    }
    if (state === "nothing-sent" && event === "silence" && own instanceof Error) {
      return new Error(`${request} ${own.message}.`, { cause: own });
    }
    if (own instanceof DispatchWriteLandedError || state === "nothing-sent") return own;
    const last = own instanceof Error ? own : new Error(String(own));
    const running =
      progress.running && (event === "deadline" || event === "deadline-in-flight")
        ? { told: progress.toldRunning }
        : undefined;
    const unanswered =
      running !== undefined || answer === undefined || answer.proxy !== undefined
        ? unansweredClause(event, request, last, running)
        : undefined;
    return new DispatchWriteUnsettledError(last, progress.sent, write.key, unanswered, running);
  }

  #proxyUnreachable(
    via: ProxyTransport,
    failure: DispatchUnreachableError,
    state: WriteState
  ): DispatchUnreachableError {
    const again =
      state === "nothing-sent" ? " The review can be sent again once the broker answers." : "";
    return new DispatchUnreachableError(
      `Dispatch at ${urlForText(this.#baseUrl, DISPATCH_URL_SETTING)}, through Cipher's proxy at ${originOf(via.init.proxy)}, is unreachable: ${failure.failure}. The proxy is the secrets broker's.${again}`,
      failure.reachedNothing,
      failure.failure
    );
  }

  #proxyRefusal(
    request: string,
    via: ProxyTransport,
    status: number,
    code: string,
    text: string,
    state: WriteState,
    event: WriteEvent
  ): DispatchProxyRefusalError {
    const said = excerpt(text, this.#sent.with(this.token));
    const by = `${request} was answered ${status} ${code} by Cipher's proxy at ${originOf(via.init.proxy)}${said === "" ? "" : ` (${JSON.stringify(said)})`}`;
    const message =
      state !== "nothing-sent"
        ? event === "proxy-unsettled"
          ? `${by}, after this attempt may have reached Dispatch`
          : `${by} before this attempt left the proxy, after an earlier attempt of the review may have reached Dispatch`
        : event === "proxy-failed"
          ? `${by} before any of it left the proxy, so nothing reached Dispatch. The proxy is the secrets broker's, and a new \`dispatch review\` trades a new grant once the broker answers.`
          : `${by} before any of it left the proxy, so nothing reached Dispatch${code === PROXY_REQUEST_NOT_ALLOWED ? REVIEW_NOT_IN_APPROVE_RULE : ", and a new `dispatch review` trades a new grant."}`;
    return new DispatchProxyRefusalError(code, status, message);
  }

  #airlockAnswer(answer: WriteAnswer, proxy: ProxyOwnAnswer): Error {
    const body = excerpt(answer.text, this.#sent.with(this.token));
    const { status } = answer.response;
    return proxy.left
      ? new AirlockOutcomeUnknownError(status, proxy.code, body)
      : new AirlockRefusedError(status, proxy.code, body);
  }

  #url(path: readonly string[], query?: object, asOf?: string): string {
    if (path.some((segment) => pathNamesNothingPattern.test(segment))) {
      throw new DispatchEmptyPathError(path);
    }
    const url = new URL(
      `${path.map((segment) => encodeURIComponent(segment)).join("/")}`,
      `${this.#baseUrl}/`
    );
    if (query) {
      for (const [name, value] of Object.entries(query)) {
        if (typeof value === "string" || typeof value === "number" || typeof value === "boolean") {
          url.searchParams.set(name, String(value));
        } else if (Array.isArray(value)) {
          for (const item of value) url.searchParams.append(name, String(item));
        }
      }
    }
    if (asOf !== undefined) url.searchParams.set("as_of", asOf);
    return url.toString();
  }

  async #response<T>(
    method: string,
    url: string,
    response: Response,
    writes: boolean,
    refusals?: readonly RefusalWording[]
  ): Promise<T> {
    if (response.ok && isAttachment(response.headers)) {
      await response.body?.cancel();
      throw new Error(
        `${method} ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)} answered ` +
          `${response.status} with a stored file's bytes (Content-Disposition: attachment), ` +
          "not Dispatch's JSON, so none of it is read as the answer."
      );
    }
    const text = await response.text();
    return this.#payloadOf<T>(
      method,
      url,
      {
        response,
        text,
        json: parsedJson(response, text, this.#sent.with(this.token), { unkeyedWrite: writes }),
      },
      writes,
      refusals
    );
  }

  #payloadOf<T>(
    method: string,
    url: string,
    answer: { readonly response: Response; readonly text: string; readonly json: ParsedJson },
    writes: boolean,
    refusals: readonly RefusalWording[] = [],
    keptUnderKey = false
  ): T {
    const { response, text, json } = answer;
    const payload: unknown = json === undefined ? text : json.value;
    if (!response.ok) {
      const refusal = refusalIn(json);
      if (refusal !== undefined) {
        if (response.status === 409 && refusal.code === IDEMPOTENCY_KEY_COMMITTED) {
          throw new DispatchWriteLandedError(
            IDEMPOTENCY_KEY_COMMITTED,
            response.status,
            method,
            requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)
          );
        }
        const worded = inWords(refusal, refusals);
        throw refusalError(response, worded, worded.error, keptUnderKey);
      }
      throw this.#gatewayError(method, url, response, text, "Dispatch's error JSON", writes);
    }
    if (json === undefined && !NULL_BODY_STATUSES.has(response.status)) {
      throw this.#gatewayError(method, url, response, text, "JSON", writes);
    }
    const replayed = response.headers.get(IDEMPOTENCY_REPLAYED_HEADER)?.trim() === "?1";
    if (answerNotKept(response.status, replayed, payload)) {
      throw new DispatchWriteLandedError(
        IDEMPOTENCY_ANSWER_NOT_KEPT,
        response.status,
        method,
        requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)
      );
    }
    return payload as T;
  }

  #payloadOrError(
    method: string,
    url: string,
    answer: WriteAnswer,
    writes: boolean,
    refusals: readonly RefusalWording[]
  ): unknown {
    try {
      return this.#payloadOf(method, url, answer, writes, refusals);
    } catch (error) {
      return error;
    }
  }

  #gatewayError(
    method: string,
    url: string,
    response: Response,
    text: string,
    notWhat: string,
    writes: boolean,
    caller: { readonly advice?: string; readonly also?: string } = {}
  ): DispatchGatewayError {
    const tokens = this.#sent.with(this.token);
    const body = bodyForText(text, tokens, notWhat);
    const reasonPhrase = excerpt(response.statusText, tokens);
    const reason = reasonPhrase === "" ? "" : ` ${reasonPhrase}`;
    const target = redirectOrigin(response, url, tokens);
    const redirected =
      target === undefined ? "" : ` (a redirect to ${target}, which this client does not follow)`;
    const request = `${method} ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)}`;
    return new DispatchGatewayError(
      response.status,
      `${request} answered ${response.status}${reason}${redirected} with ${body}, ${caller.also ?? ""}${GATEWAY_PAGE}`,
      caller.advice ?? gatewayAdvice(writes, response.status)
    );
  }
}
