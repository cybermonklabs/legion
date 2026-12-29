import { isFinalRefusal, TradeRetryingError } from "@legion/cipher-client/token-errors";
import type {
  AcceptedMessageDelivery,
  AcceptSuggestionResponse,
  Actor,
  ActorInput,
  Advised,
  Agent,
  AnswerAskInput,
  ApprovalRequestResponse,
  ArchitectureSource,
  Artifact,
  ArtifactBlock,
  ArtifactReferences,
  ArtifactReview,
  ArtifactText,
  ArtifactUploadResponse,
  ArtifactVersionText,
  AskRead,
  AskWithTrees,
  CarryCheckResultInput,
  CheckResultDryRun,
  CheckResultRecorded,
  CheckResultRetraction,
  CheckResultRetractionInput,
  ClaimedIssue,
  Comment,
  CommentRead,
  CommentThreadFollowers,
  CommentWriteResponse,
  ConstraintInput,
  ConstraintRead,
  CreateAgentMessageInput,
  CreateArtifactInput,
  CreateAskInput,
  CreateCommentInput,
  CreatedProject,
  CreateIssueInput,
  CreateMessageInput,
  CreateProjectInput,
  CreateVersionInput,
  CredentialPendingResponse,
  DeliveryRankDecision,
  DeliveryRankOrder,
  DeliveryRankOrderRequest,
  DeliveryRankOrderUnread,
  DeliveryRankRequest,
  DeliveryRankUnread,
  DeployInput,
  DeployResponse,
  DeploysResponse,
  DispatchApiMethod,
  DispatchEvent,
  DispatchLimits,
  DispatchServiceErrorShape,
  DocumentAdvised,
  EditArtifactInput,
  EditArtifactResponse,
  EditAskInput,
  FileRoundTripInput,
  GraphEdge,
  GraphEdgeKind,
  GraphReferences,
  Handoff,
  HandoffSummary,
  Issue,
  IssueCheckResults,
  IssueConstraints,
  IssueCoverage,
  IssueDetails,
  IssuePriority,
  IssueProposed,
  IssueRead,
  IssueReferencesAnswer,
  IssueRouteStatus,
  IssueSteps,
  IssueSummary,
  IssueSummaryPage,
  ItemBlocks,
  LensFinding,
  LensFindingInput,
  LensInvocationInput,
  LensInvoked,
  MarkdownRoundTripInput,
  MarkdownRoundTripResponse,
  Message,
  MessageRead,
  MessageReplyInput,
  MessageReplyResult,
  NodeLenses,
  NodeStateInput,
  NodeStateWritten,
  OpenAsksResponse,
  PointerInput,
  PointerWritten,
  PostHistoryRead,
  PremortemConvertInput,
  PremortemReport,
  Priorities,
  Project,
  ProjectPlans,
  RecordCheckResultInput,
  RelatedCheckInput,
  RequestKeyReceived,
  ResolveAskInput,
  RiskInput,
  RiskWritten,
  SearchResponse,
  SearchResultKind,
  SessionAnswersResponse,
  SpecCheckResult,
  SpecCheckResultInput,
  SpecCheckResults,
  SpecFormRead,
  SpecSource,
  StatusChangeAnswer,
  StatusChangeInput,
  Subscriber,
  Suggestions,
  UpdateIssueInput,
  Version,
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
  IDEMPOTENCY_KEY_PATTERN,
  IDEMPOTENCY_KEY_REUSED,
  IDEMPOTENCY_LEASE_MS,
  IDEMPOTENCY_REPLAYED_HEADER,
  IDEMPOTENCY_RUN_LIMIT_MS,
  type IdempotencyLandedCode,
  jitteredDelay,
  NO_ROUTE_MESSAGE_PREFIX,
  NO_ROUTE_RETRY_DELAYS_MS,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
  parseAsOfAbsent,
  retriesUnderKey,
  retryNoRoute,
  type Sleep,
  sleep,
  TEXT_REFUSAL_HEADER,
  TRANSACTION_OUTCOME_UNKNOWN,
  TRANSACTION_TIMEOUT,
} from "@legion/contracts";
import {
  type ArtifactV2,
  type IssueTreeRead,
  type MeInbox,
  type MergeBotShadowV2,
  type MergeBotStagingsV2,
  type NativeJsonSource,
  type PageOfArtifactV2,
  readNativeJson,
  type WorkflowRunReportInput,
  type WorkflowRunReportReceipt,
  WorkflowRunReportReceiptSchema,
  type WorkflowWait,
  type WorkflowWaitAcknowledgement,
  type WorkflowWaitRequest,
} from "@legion/contracts/dispatch-api-v2";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { holdSecret, holdUrlUserinfo, scrubError } from "@legion/contracts/held-secrets";
import {
  isAttachment,
  mayHaveReachedServer,
  outage,
  retryAfterMs,
} from "@legion/contracts/http-status";
import { errorClass, isCleanUrl, requestForText, urlForText } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { type ZodType, z } from "zod";
import { version as envoyClientVersion } from "../package.json" with { type: "json" };
import {
  type ApproveRoute,
  credentialDeadline,
  DispatchWriteCaller,
  type RequestCredential,
} from "./bearer";
import { type IssueNeedsAnswer, rowStores, WRITE_ROWS } from "./dispatch-write-rows";
import {
  certificateRefused,
  connectionSentNothing,
  fetchFailed,
  LoggableError,
  messageFor,
  reachedNothing,
  sentAgainByBun,
} from "./errors";
import { bodyForText, excerpt, redirectOrigin, SentTokens } from "./excerpt";
import { pathNamesNothingPattern } from "./go-space";
import { rfc3339Millis } from "./rfc3339";
import { printable } from "./runner-log";
import { type Ask, firstWholeAnswer, READ_SILENCE_MS } from "./second-ask";
import { canonicalReportUUID, matchesReportFacts } from "./workflow-report-facts";
import { type WriteEvent, type WriteState, writeStep } from "./write-outcome";

const legacyWorkflowMerges = z.object({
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
});

const DISPATCH_URL_SETTING = "the configured Dispatch URL";

export type {
  CredentialPendingResponse,
  CredentialPendingRow,
  CredentialSession,
  DispatchServiceErrorShape,
} from "@legion/contracts";

function ownerAndName(repo: string): [string, string] {
  const [owner, name, ...rest] = repo.split("/");
  if (!owner || !name || rest.length > 0) {
    throw new Error(`repository must be owner/name, got ${JSON.stringify(repo)}`);
  }
  return [owner, name];
}

export interface ArtifactFileVersion {
  readonly mime: string;
  readonly bytes: Uint8Array;
}

export interface AcceptedCommentDelivery {
  readonly comment_id: string;
  readonly attempt: number;
  readonly body: string;
  readonly delivery: string;
  readonly session_id: string | null;
  readonly accepted_as?: string;
  readonly accepted_at?: string;
}

export interface DirectReplyInput {
  readonly actor: Actor;
  readonly attempt: number;
  readonly body: string;
}

export interface DirectReplyRead {
  readonly id: string;
  readonly body: string;
  readonly reply_to: string | null;
  readonly answers?: string | null;
  readonly duplicate?: boolean;
}

export type RouteAnswer =
  | { readonly status: number; readonly payload: unknown }
  | { readonly status: number; readonly body: Uint8Array; readonly type: string | undefined };

type RefusalMember = "candidates" | "changed" | "current" | "hint" | "issues" | "mismatches";

type RefusalMembers = { readonly [Member in RefusalMember]: DispatchServiceErrorShape[Member] } & {
  readonly unguardedBlocks: DispatchServiceErrorShape["unguarded_blocks"];
  readonly deleteCount: DispatchServiceErrorShape["delete_count"];
  readonly queryKey: string | undefined;
};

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
  readonly textRefusal: boolean;
  readonly hint: string | undefined;

  constructor(
    readonly code: string,
    readonly status: number,
    message: string,
    details: {
      readonly [Member in keyof RefusalMembers]?: RefusalMembers[Member] | undefined;
    } & {
      readonly textRefusal?: boolean | undefined;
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
    this.textRefusal = details.textRefusal ?? false;
    this.hint = details.hint;
  }
}

export class DispatchGatewayError extends DispatchServiceError {
  override readonly fromDispatch = false;
  readonly transient: boolean;

  constructor(
    status: number,
    readonly answer: string,
    readonly advice: string,
    message = `${answer}, so ${advice}.`,
    readonly mayHaveReachedDispatch = mayHaveReachedServer(status),
    code = `HTTP_${status}`
  ) {
    super(code, status, message);
    this.transient = gatewayClears(status);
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

function boundProxyAnswer(
  response: Response,
  via: ProxyTransport | undefined
): ProxyOwnAnswer | undefined {
  if (via === undefined || via.bypass !== undefined) return undefined;
  const forwarded = response.headers.get(PROXY_FORWARDED_HEADER)?.trim().toLowerCase();
  const named = response.headers.get(PROXY_CODE_HEADER)?.trim() ?? "";
  if (forwarded !== "false" && forwarded !== "unknown" && named === "") return undefined;
  return { code: named === "" ? `HTTP_${response.status}` : named, left: forwarded !== "false" };
}

function proxyEvent(status: number, left: boolean): WriteEvent {
  if (left) return "proxy-unsettled";
  return outage(status) ? "proxy-failed" : "proxy-refused";
}

const SAME_FOR_EVERY_COPY: ReadonlySet<number> = new Set([400, 405, 413, 415, 422]);

const SAME_CODE_FOR_EVERY_COPY: Readonly<Partial<Record<string, number>>> = {
  SOURCE_ACCESS: 409,
  ASK_THREAD: 409,
  NOT_AN_ISSUE_MESSAGE: 409,
  ARTIFACT_NOT_UNTOUCHED: 409,
  COMMENT_NOT_FOUND: 404,
  MESSAGE_NOT_FOUND: 404,
};

// Dispatch's project setting writes (sightProjectSettings). None changes who sees the project,
// as its access writes can.
const PROJECT_SETTING_ROUTE =
  /\/api\/(?:v1\/projects\/[^/]+\/(?:default-assignee|default-repository|gated-steps|proven-sessions|spec-sources\/[^/]+\/[^/]+)|v[12]\/projects\/[^/]+\/(?:controller|legion\/daemon|architecture-sources\/[^/]+\/[^/]+))$/;

const POST_DELETE_ROUTE = /\/api\/v1\/(?:comments|messages)\/[^/]+$/;
const CONDITIONAL_COMMENT_ROUTE = /\/api\/v2\/comments\/[^/]+\/body$/;

function sameForEveryCopy(
  method: string,
  url: string,
  refusal: unknown
): refusal is DispatchServiceError {
  return (
    refusal instanceof DispatchServiceError &&
    refusal.fromDispatch &&
    !isNoRoute(refusal) &&
    ((SAME_FOR_EVERY_COPY.has(refusal.status) &&
      (refusal.status !== 400 ||
        method !== "PUT" ||
        !CONDITIONAL_COMMENT_ROUTE.test(new URL(url).pathname) ||
        refusal.code === "PRECONDITION_REQUIRED")) ||
      (Object.hasOwn(SAME_CODE_FOR_EVERY_COPY, refusal.code) &&
        SAME_CODE_FOR_EVERY_COPY[refusal.code] === refusal.status) ||
      (refusal.code === "PROJECT_NOT_FOUND" &&
        refusal.status === 404 &&
        PROJECT_SETTING_ROUTE.test(new URL(url).pathname)) ||
      (method === "DELETE" &&
        refusal.code === "NOT_FOUND" &&
        refusal.status === 404 &&
        POST_DELETE_ROUTE.test(new URL(url).pathname)))
  );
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
    readonly running?: WriteRunning,
    resent = false
  ) {
    let answer: string;
    let why =
      (last instanceof DispatchServiceError && mayHaveReachedServer(last.status)) ||
      last instanceof DispatchProxyRefusalError
        ? "an attempt of the write may have reached Dispatch"
        : resent
          ? "Bun may have sent an earlier copy of it on a kept-alive connection that then closed, and that copy may have reached Dispatch"
          : "an earlier attempt of the write may have reached Dispatch";
    if (last instanceof DispatchGatewayError) {
      answer = last.answer;
      if (last.status < 300 || (!resent && key === undefined)) {
        why = "the write may have reached Dispatch behind what answered it";
      } else if (key !== undefined && last.mayHaveReachedDispatch) {
        why = "an attempt of the write may have reached Dispatch";
      }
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
      last instanceof DispatchServiceError && last.fromDispatch && !(resent && key === undefined)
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
    const request = `${method} ${shownUrl}`;
    super(
      `${request} was made, but ${lost} (${code}), so this command cannot print what it ` +
        "made: read it back with `dispatch read`, or with the matching list for something it created.",
      options
    );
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

function asErrorShape(value: unknown): DispatchServiceErrorShape & { readonly key?: unknown } {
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

function jsonHoldsCredential(payload: unknown, credentials: ReadonlySet<string>): boolean {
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

export function isNoRoute(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.status === 404 &&
    (error.code === "NOT_FOUND" || error.code === "NO_ROUTE") &&
    error.message.startsWith(NO_ROUTE_MESSAGE_PREFIX)
  );
}

export class DispatchNoRouteError extends DispatchServiceError {
  constructor() {
    super("NOT_FOUND", 404, NO_ROUTE_ROLLING_RELEASE_MESSAGE);
  }
}

export function refusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    !(error instanceof DispatchNoRouteError || isNoRoute(error)) &&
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

const PROJECT_DOCUMENT_PAGE = 200;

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

export type CutlessRead = Omit<AsOfRead, "asOf"> & { readonly asOf?: never };

export interface ArtifactListOptions {
  readonly includeDeleted?: boolean;
}

export type DocumentArtifact = Artifact | (ArtifactV2 & { readonly versions?: never });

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

function reviewNoRouteRefusal(
  baseUrl: string,
  route: string,
  version: number
): DispatchServiceError {
  const shown = urlForText(baseUrl, DISPATCH_URL_SETTING);
  const health = isCleanUrl(baseUrl) ? `${baseUrl}/healthz` : "/healthz on that server";
  return new DispatchServiceError(
    "NOT_FOUND",
    404,
    `Dispatch at ${shown} answered no route for ${route} each time the review was sent, and an ` +
      "answer of no route records no review. This build is older than that route. No other review " +
      "route was asked: the review route an older build serves takes no version, and it " +
      `would record the review at a version that build chooses, which may not be version ${version}. ` +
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

function statusChangeNoRouteRefusal(baseUrl: string, route: string): DispatchServiceError {
  return new DispatchServiceError(
    "NOT_FOUND",
    404,
    `Dispatch at ${urlForText(baseUrl, DISPATCH_URL_SETTING)} answered no route for ${route} each ` +
      "time the status change was sent. This build is older than that route, so it takes no " +
      "include_children or unlink_children, and nothing changed. No PATCH was sent in its " +
      "place, since a PATCH would write the status without the option."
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
  readonly since?: number;
};

export interface IssueReadOptions {
  readonly events?: number | "all" | undefined;
}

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

function reportRequestKey(value: string): string | undefined {
  const trimmed = goTrimSpace(value);
  const bare = trimmed.startsWith('"') && trimmed.endsWith('"') ? trimmed.slice(1, -1) : trimmed;
  return IDEMPOTENCY_KEY_PATTERN.exec(bare)?.[0] === bare ? bare : undefined;
}

function safeReportCode(code: string, status: number): string {
  if (PROXY_CODE_FORM.exec(code)?.[0] === code) return code;
  const masked = code.replaceAll("[redacted]", "R");
  if (masked !== code && /^[A-Z][A-Z0-9_:-]{0,255}$/.exec(masked)?.[0] === masked) return code;
  return `HTTP_${status}`;
}

function strictReportJson(text: string): unknown {
  const sources = new WeakMap<object, NativeJsonSource>();
  const value = readNativeJson(text, sources);
  if (value === null || typeof value !== "object" || sources.get(value)?.doubled !== false) {
    throw new SyntaxError("The report receipt must be a JSON object with distinct members.");
  }
  const pull: unknown = Reflect.get(value, "pull_request");
  if (pull !== null && typeof pull === "object" && sources.get(pull)?.doubled !== false) {
    throw new SyntaxError("The report pull request must have distinct members.");
  }
  return value;
}

function defaultFetchUsesProxy(): boolean {
  return ["HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"].some(
    (name) => Boolean(process.env[name])
  );
}

interface SavedReportSend {
  readonly session: string;
  readonly recovering: boolean;
  readonly body: string;
  readonly caller?: DispatchWriteCaller;
}

interface ReportResponse<T> {
  readonly storedKey?: string | undefined;
  readonly body?: string | undefined;
  readonly caller?: DispatchWriteCaller | undefined;
  readonly sensitive: readonly string[];
  readonly retryWords: string;
  readonly check: (
    answer: unknown,
    response: Response,
    singleCopy: boolean,
    body: string | undefined
  ) => T | undefined;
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
  readonly priorRateLimit?: Response;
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
      return last instanceof AirlockTunnelRefusedError
        ? `${request} failed on its last attempt: the airlock proxy refused the connection for it (${last.status === 0 ? last.reason : `${last.status} ${last.reason}`.trimEnd()})`
        : `${request} failed on its last attempt (${last.message})`;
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
}

export interface ApproveRouteProxy {
  readonly url: string;
  readonly respectNoProxy: false;
}

const APPROVE_PROXY_USER = "agent";

export function approveRouteProxy(route: ApproveRoute): ApproveRouteProxy {
  const proxy = new URL(route.proxyUrl);
  proxy.username = APPROVE_PROXY_USER;
  proxy.password = route.proxyPassword;
  return { url: proxy.toString(), respectNoProxy: false };
}

const NO_PROXY_ON_NAMED_PROXY_SINCE = "1.3.9";

const RESPECT_NO_PROXY_SINCE = "1.4.3";

export interface NoProxyBypass {
  readonly variable: "no_proxy" | "NO_PROXY";
  readonly value: string;
}

export interface ReviewProxy {
  readonly proxy: string | ApproveRouteProxy;
  readonly bypass?: NoProxyBypass | undefined;
}

export function reviewProxyFor(
  route: ApproveRoute,
  bun: string,
  env: Readonly<Record<string, string | undefined>>
): ReviewProxy {
  const proxy = approveRouteProxy(route);
  if (Bun.semver.order(bun, RESPECT_NO_PROXY_SINCE) >= 0) return { proxy };
  if (Bun.semver.order(bun, NO_PROXY_ON_NAMED_PROXY_SINCE) < 0) return { proxy: proxy.url };
  const lowercaseVariable = "no_proxy";
  const uppercaseVariable = "NO_PROXY";
  const lower = env[lowercaseVariable] ?? "";
  const bypass: NoProxyBypass =
    lower === ""
      ? { variable: uppercaseVariable, value: env[uppercaseVariable] ?? "" }
      : { variable: lowercaseVariable, value: lower };
  return bypass.value === "" ? { proxy: proxy.url } : { proxy: proxy.url, bypass };
}

export function unreachableThroughProxy(
  dispatch: string,
  chosen: ReviewProxy,
  bun: string,
  failure: DispatchUnreachableError,
  state: WriteState
): DispatchUnreachableError {
  const proxy = originOf(chosen.proxy);
  const { bypass } = chosen;
  const message =
    bypass === undefined
      ? `Dispatch at ${dispatch}, through Cipher's proxy at ${proxy}, is unreachable: ${failure.failure}. The proxy is the secrets broker's.${
          state !== "nothing-sent"
            ? ""
            : certificateRefused(failure.failure)
              ? " Nothing reached Dispatch."
              : " The review can be sent again once the broker answers."
        }`
      : `Dispatch at ${dispatch} is unreachable: ${failure.failure}. Bun ${bun} sends a request straight to a host that NO_PROXY covers, even one that names a proxy, and ${bypass.variable} holds ${JSON.stringify(bypass.value)}, so this review may not have gone through Cipher's proxy at ${proxy}. Bun ${RESPECT_NO_PROXY_SINCE} or later sends it through that proxy whatever NO_PROXY holds.${
          state === "nothing-sent" ? " Nothing reached Dispatch." : ""
        }`;
  return new DispatchUnreachableError(message, failure.reachedNothing, failure.failure);
}

interface ProxyTransport {
  readonly credential: RequestCredential;
  readonly init: {
    readonly proxy: string | ApproveRouteProxy;
    readonly tls: { readonly ca: string };
  };
  readonly bypass?: NoProxyBypass | undefined;
}

function originOf(proxy: string | ApproveRouteProxy): string {
  const parsed = new URL(typeof proxy === "string" ? proxy : proxy.url);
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

function parsedJson(
  response: Response,
  text: string,
  parse: (text: string) => unknown = JSON.parse
): ParsedJson {
  if (text === "" || !isJson(response)) return undefined;
  try {
    return { value: parse(text) };
  } catch {
    return undefined;
  }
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
  };
}

const WAIT_OUT_RETRIES = 2;

const WAIT_OUT_DEFAULT_MS = 1_000;

const WAIT_OUT_JITTER_MS = 250;

const WAIT_OUT_SEND_RESERVE_MS = 1_000;

function refusalError(
  response: Response,
  refusal: DispatchRefusal,
  message = refusal.error
): DispatchServiceError {
  return new DispatchServiceError(
    refusal.code ?? `HTTP_${response.status}`,
    response.status,
    message,
    { ...refusal, textRefusal: response.headers.has(TEXT_REFUSAL_HEADER) },
    retryAfterMs(response.headers) || null
  );
}

function writeQueueRefusal(code: string | undefined): boolean {
  return code === "OVERLOADED" || code === "EDIT_QUEUE_FULL";
}

function waitsOut(method: string, status: number, code: string | undefined): boolean {
  if (status === 429) return writeQueueRefusal(code);
  return (
    status === 503 && method === "GET" && (code === "DATABASE_BUSY" || code === "REQUEST_TIMEOUT")
  );
}

async function refusalToWaitOut(
  method: string,
  response: Response
): Promise<DispatchRefusal | undefined> {
  const { status } = response;
  if ((status !== 429 && status !== 503) || !isJson(response)) return undefined;
  const text = await response
    .clone()
    .text()
    .catch(() => "");
  const refusal = refusalIn(parsedJson(response, text));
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
  proxy: ProxyOwnAnswer | undefined,
  writes: boolean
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
      proxy,
    };
  }
  const text = await response.text().catch((error: unknown) => {
    if (writes && response.status === 429) return "";
    throw error;
  });
  const typed = isJson(response);
  const json = parsedJson(response, text);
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
    proxy,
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

function answerEvent(answer: WriteAnswer, canTellDeadToken: boolean, writes: boolean): WriteEvent {
  const { status } = answer.response;
  if (answer.proxy !== undefined) return proxyEvent(status, answer.proxy.left);
  if (writes && status === 429) return "may-have-run";
  if (status >= 200 && status < 300) {
    if (answer.notJson) return "foreign-2xx";
    if (answer.malformed) return "body-malformed";
    return answer.echoed ? "applied" : "foreign-2xx";
  }
  if (status >= 300 && status < 400) return "redirect";
  if (status === 401 && answer.code === BROKER_TOKEN_NOT_ACTIVE) {
    return canTellDeadToken ? "dead-token" : "unjudged";
  }
  if (
    status === 404 &&
    (answer.code === "NOT_FOUND" || answer.code === "NO_ROUTE") &&
    answer.error?.startsWith(NO_ROUTE_MESSAGE_PREFIX) === true
  ) {
    return "no-route";
  }
  if (status === 401 && answer.echoed) return "uncommitted-401";
  if (tokenNotCheckedAnswer(status, answer.code)) return "try-later";
  const textRefusal =
    answer.error !== undefined && answer.response.headers.has(TEXT_REFUSAL_HEADER);
  if (!textRefusal && retriesUnderKey(status, answer.code)) {
    if (status === 409) return "in-flight";
    return answer.error === undefined || mayHaveReachedServer(status)
      ? "may-have-run"
      : "try-later";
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
  return {
    event: "body-broken",
    failure: new Error(`${request} lost the body of its ${status} answer (${errorClass(error)})`),
  };
}

const BROKER_TOKEN_NOT_ACTIVE = "BROKER_TOKEN_NOT_ACTIVE";

export async function tokenNotLive(response: Response): Promise<boolean> {
  if (response.status !== 401 || !isJson(response)) return false;
  const body: unknown = await response
    .clone()
    .json()
    .catch(() => undefined);
  return asErrorShape(body).code === BROKER_TOKEN_NOT_ACTIVE;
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
  if (writes) {
    return "the write may or may not have reached Dispatch: check whether it took effect before retrying it";
  }
  return gatewayClears(status)
    ? "a retry may succeed"
    : "a retry gets the same answer until the Dispatch URL, or whatever answers in its place, is fixed";
}

function gatewayClears(status: number): boolean {
  return outage(status) || (status >= 200 && status < 300);
}

const RAW_DOCUMENT_EDIT_ROUTE =
  /^\/api\/v1(?:\/(?:issues|projects)\/[^/]+)?\/artifacts\/[^/]+\/edits$/;

const RAW_EDIT_SUCCESS = z.object({
  applied: z.number().int().nonnegative(),
  changed: z.boolean(),
  lost_ops: z.array(z.number().int().nonnegative()).nullable(),
  token: z.string().regex(/^sha256:[0-9a-f]{64}$/),
  unchanged_ops: z.array(z.number().int().nonnegative()).nullable(),
  version: z
    .object({
      authors: z.array(z.object({ kind: z.string(), id: z.string() })).nullable(),
      created_at: z.iso.datetime({ offset: true }),
      named: z.boolean(),
      number: z.number().int().positive(),
      summary: z.string().nullable(),
    })
    .nullable(),
  written: z.string(),
});

function rawEditChecksDocument(method: string, path: string, body: string | undefined): boolean {
  if (method !== "POST" || !RAW_DOCUMENT_EDIT_ROUTE.test(path) || body === undefined) return false;
  try {
    const sources = new WeakMap<object, NativeJsonSource>();
    const input = readNativeJson(body, sources) as {
      precondition?: { document?: unknown; blocks?: unknown };
    } | null;
    const precondition = input?.precondition;
    return (
      input !== null &&
      precondition !== undefined &&
      typeof precondition?.document === "string" &&
      /^sha256:[0-9a-f]{64}$/.exec(precondition.document)?.[0] === precondition.document &&
      (precondition.blocks == null ||
        (Array.isArray(precondition.blocks) && precondition.blocks.length === 0)) &&
      sources.get(input)?.doubled === false &&
      sources.get(precondition)?.doubled === false &&
      Object.keys(input).every(
        (key) => key === "precondition" || key.toLowerCase() !== "precondition"
      ) &&
      Object.keys(precondition).every(
        (key) =>
          key === "document" ||
          key === "blocks" ||
          !["document", "blocks"].includes(key.toLowerCase())
      )
    );
  } catch {
    return false;
  }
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

type JsonRequest = Exclude<keyof typeof UNKEYED_REQUESTS, "POST" | "PATCH">;

type WriteMethod = "POST" | "PATCH" | "PUT";

type WriteRow = ZodType;

interface WriteOptions {
  readonly query?: object | undefined;
  readonly key?: string | undefined;
  readonly via?: ProxyTransport | undefined;
  readonly beforeSend?: (() => void) | undefined;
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

function normalizeRequestKey(key: string): string {
  return key.trim().replace(/^"(.*)"$/, "$1");
}

function keyNamedBack(response: Response): string {
  return normalizeRequestKey(response.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "");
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
  readonly #madeAt: number;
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
              init?.keepalive === false
                ? connectionSentNothing(error)
                : reachedNothing(error, init?.method ?? "GET"),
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
      ["api", "v1", "issues"],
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
      includeDeleted ? { include_deleted: "true" } : undefined,
      read
    );
  }

  async markdownRoundTrip(markdown: string, newDocument = false): Promise<string> {
    return this.#roundTrip(
      ["api", "v1", "markdown", "round-trip"],
      WRITE_ROWS.markdownRoundTrip,
      { markdown },
      newDocument
    );
  }

  async fileRoundTrip(bytes: Uint8Array, newDocument = false): Promise<string> {
    const file = Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString("base64");
    return this.#roundTrip(
      ["api", "v1", "markdown", "file-round-trip"],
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
      path,
      row,
      newDocument ? { ...body, new_document: true } : body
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
        if (
          !(error instanceof DispatchServiceError) ||
          error.status !== 400 ||
          error.code !== "QUERY_KEY_UNKNOWN" ||
          error.queryKey !== "reference"
        ) {
          throw error;
        }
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

  async projectArtifact(
    project: string,
    input: CreateArtifactInput,
    key?: string
  ): Promise<DocumentAdvised<ArtifactUploadResponse>> {
    return this.#upload(
      ["api", "v1", "projects", project, "artifacts"],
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
  ): Promise<Advised<ArtifactUploadResponse>> {
    return this.#upload(
      ["api", "v1", "agents", sessionId, "artifacts"],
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
      ["api", "v1", "projects", project, "related"],
      WRITE_ROWS.related,
      input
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

  async getIssue(issue: string, read: AsOfRead = {}): Promise<IssueDetails> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read)],
      { referenced_by_count: "none" },
      read
    );
  }

  async updateIssue(
    issue: string,
    input: UpdateIssueInput
  ): Promise<WithWriteRecipients<Advised<Issue>> & IssueNeedsAnswer> {
    return this.#write(
      "PATCH",
      ["api", "v1", "issues", await this.#resolveIssue(issue)],
      input.components === undefined ? WRITE_ROWS.updateIssue : WRITE_ROWS.updateIssueComponents,
      input
    );
  }

  async changeIssueStatus(
    issue: string,
    input: StatusChangeInput
  ): Promise<WithWriteRecipients<StatusChangeAnswer>> {
    const path = ["api", "v1", "issues", await this.#resolveIssue(issue), "status-change"];
    try {
      return await this.#write("POST", path, WRITE_ROWS.changeIssueStatus, input);
    } catch (error) {
      throw this.#refusalOfNoRoute(error, path, (route) =>
        statusChangeNoRouteRefusal(this.#baseUrl, route)
      );
    }
  }

  async dryRunStatusChange(issue: string, input: StatusChangeInput): Promise<void> {
    const path = ["api", "v1", "issues", await this.#resolveIssue(issue), "status-change"];
    try {
      await this.#writingNothing(path, WRITE_ROWS.dryRunStatusChange, { ...input, dry_run: true });
    } catch (error) {
      throw this.#refusalOfNoRoute(error, path, (route) =>
        statusChangeNoRouteRefusal(this.#baseUrl, route)
      );
    }
  }

  async claimIssue(
    issue: string,
    input: { readonly actor?: Actor } = {}
  ): Promise<WithWriteRecipients<ClaimedIssue>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "claim"],
      WRITE_ROWS.claimIssue,
      input
    );
  }

  async releaseIssueClaim(
    issue: string,
    input: { readonly actor?: Actor } = {}
  ): Promise<WithWriteRecipients<ClaimedIssue>> {
    return this.#json(
      "DELETE",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "claim"],
      input
    );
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

  async read(
    issueReference: string,
    options: IssueReadOptions = {},
    read: AsOfRead = {}
  ): Promise<IssueRead> {
    const issueKey = await this.#resolveIssue(issueReference, read);
    const issue = await this.getIssue(issueKey, read);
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

  async ask(
    issue: string,
    input: CreateAskInput
  ): Promise<WithWriteRecipients<Advised<AskWithTrees>>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "asks"],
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

  async priorities(projects: readonly string[] = []): Promise<Priorities> {
    return this.#json("GET", ["api", "v1", "priorities"], undefined, { project: projects });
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

  async listAgents(): Promise<Agent[]> {
    return this.#json("GET", ["api", "v1", "agents"]);
  }

  async whoami(): Promise<WhoamiResponse> {
    return this.#json("GET", ["api", "v1", "whoami"]);
  }

  async limits(): Promise<DispatchLimits> {
    return this.#json("GET", ["api", "v1", "limits"]);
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

  async credentialPending(): Promise<CredentialPendingResponse | null> {
    return this.#json("GET", ["api", "v1", "credential-requests"], undefined, { approver: "me" });
  }

  async createProject(input: CreateProjectInput): Promise<WithWriteRecipients<CreatedProject>> {
    return this.#write("POST", ["api", "v1", "projects"], WRITE_ROWS.createProject, input);
  }

  async listProjects(): Promise<Project[]> {
    return this.#json("GET", ["api", "v1", "projects"]);
  }

  async listArchitectureSources(project: string): Promise<ArchitectureSource[]> {
    try {
      return await this.#json("GET", ["api", "v1", "projects", project, "architecture-sources"]);
    } catch (error) {
      if (!(error instanceof DispatchNoRouteError)) throw error;
    }
    try {
      const source: ArchitectureSource | null = await this.#json("GET", [
        "api",
        "v1",
        "projects",
        project,
        "architecture-source",
      ]);
      return source === null ? [] : [source];
    } catch (error) {
      if (
        error instanceof DispatchServiceError &&
        error.status === 404 &&
        error.code === "SOURCE_NOT_FOUND"
      ) {
        return [];
      }
      throw error;
    }
  }

  async syncArchitectureSources(
    project: string
  ): Promise<ArchitectureSource[] | WriteValue<ArchitectureSource[]>> {
    try {
      return await this.#write(
        "POST",
        ["api", "v1", "projects", project, "architecture-sources", "sync"],
        WRITE_ROWS.syncArchitectureSources
      );
    } catch (error) {
      if (!(error instanceof DispatchNoRouteError)) throw error;
    }
    const source: WithWriteRecipients<ArchitectureSource> = await this.#write(
      "POST",
      ["api", "v1", "projects", project, "architecture-source", "sync"],
      WRITE_ROWS.syncArchitectureSource
    );
    return source.write_recipients === undefined
      ? [source]
      : { value: [source], write_recipients: source.write_recipients };
  }

  async syncArchitectureSource(
    project: string,
    repo: string
  ): Promise<WithWriteRecipients<ArchitectureSource>> {
    const [owner, name] = ownerAndName(repo);
    return this.#write(
      "POST",
      ["api", "v1", "projects", project, "architecture-sources", owner, name, "sync"],
      WRITE_ROWS.syncArchitectureSource
    );
  }

  async listSpecSources(project: string): Promise<SpecSource[]> {
    return this.#json("GET", ["api", "v1", "projects", project, "spec-sources"]);
  }

  async resolveAsk(id: string, input: ResolveAskInput): Promise<WithWriteRecipients<AskWithTrees>> {
    return this.#write("POST", ["api", "v1", "asks", id, "resolve"], WRITE_ROWS.resolveAsk, input);
  }

  async answerAsk(id: string, input: AnswerAskInput): Promise<WithWriteRecipients<AskWithTrees>> {
    return this.#write("POST", ["api", "v1", "asks", id, "answer"], WRITE_ROWS.answerAsk, input);
  }

  async requestApproval(
    artifactID: string,
    input: { actor: Actor; summary: string; include_verification?: boolean }
  ): Promise<WithWriteRecipients<ApprovalRequestResponse> & { recorded: boolean }> {
    const answer = await this.#writeAnswer<ApprovalRequestResponse>(
      "POST",
      ["api", "v1", "artifacts", artifactID, "approval-requests"],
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
      ["api", "v1", "artifacts", artifactID, "plan-reviews"],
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
    const path = ["api", "v1", "artifacts", artifactID, "versions", String(version), "reviews"];
    const body = { actor: input.actor, state: input.state, reason: input.reason };
    try {
      const route = await this.#credential.approveRoute?.(this.#credentialSignal(this.#signal));
      const via = route === undefined ? undefined : this.#throughProxy(route, this.#url(path));
      return await this.#write("POST", path, WRITE_ROWS.reviewArtifact, body, { via });
    } catch (error) {
      throw scrubError(
        this.#refusalOfNoRoute(error, path, (route) =>
          reviewNoRouteRefusal(this.#baseUrl, route, version)
        )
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
    const { proxy, bypass } = reviewProxyFor(route, Bun.version, process.env);
    const proxyBasic = Buffer.from(`${APPROVE_PROXY_USER}:${route.proxyPassword}`).toString(
      "base64"
    );
    holdSecret(proxyBasic, Date.now());
    this.#sent.note({ Authorization: route.proxyPassword });
    this.#sent.note({ Authorization: `Basic ${proxyBasic}` });
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => ({ Authorization: `DPoP ${route.placeholder}` }),
      secret: () => route.placeholder,
    };
    return { credential, init: { proxy, tls: { ca: route.caCertificate } }, bypass };
  }

  async recordResult(
    issue: string,
    input: RecordCheckResultInput
  ): Promise<WithWriteRecipients<CheckResultRecorded>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "results"],
      WRITE_ROWS.recordResult,
      input
    );
  }

  async dryRunResult(issue: string, input: RecordCheckResultInput): Promise<CheckResultDryRun> {
    const path = ["api", "v1", "issues", await this.#resolveIssue(issue), "results", "dry-run"];
    try {
      return await this.#writingNothing<CheckResultDryRun>(path, WRITE_ROWS.dryRunResult, input);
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
    const path = ["api", "v1", "issues", await this.#resolveIssue(issue), "result-carries"];
    return this.#write("POST", path, WRITE_ROWS.carryResult, input);
  }

  async dryRunCarryResult(issue: string, input: CarryCheckResultInput): Promise<CheckResultDryRun> {
    const path = [
      "api",
      "v1",
      "issues",
      await this.#resolveIssue(issue),
      "result-carries",
      "dry-run",
    ];
    return this.#writingNothing(path, WRITE_ROWS.dryRunCarryResult, input);
  }

  async issueResults(issue: string, at?: string, read: AsOfRead = {}): Promise<IssueCheckResults> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "results"],
      at === undefined ? undefined : { at },
      read
    );
  }

  async recordDeploy(input: DeployInput): Promise<WithWriteRecipients<DeployResponse>> {
    return this.#write("POST", ["api", "v1", "deploys"], WRITE_ROWS.recordDeploy, input);
  }

  async deploys(repo: string): Promise<DeploysResponse> {
    return this.#json("GET", ["api", "v1", "deploys"], undefined, { repo });
  }

  async mergeBotShadow(repo: string, day: string): Promise<MergeBotShadowV2> {
    return this.#json("GET", ["api", "v2", "merge-bot", "shadow"], undefined, { repo, day });
  }

  async issuePlanPage(key: string, cursor: string | undefined): Promise<IssueTreeRead> {
    return this.#json("GET", ["api", "v2", "issues", key, "tree"], undefined, {
      view: "plan",
      ...(cursor === undefined ? {} : { cursor }),
    });
  }

  async mergeBotStaging(repo: string, day: string): Promise<MergeBotStagingsV2> {
    return this.#json("GET", ["api", "v2", "merge-bot", "staging"], undefined, { repo, day });
  }

  async retractResult(
    resultID: string,
    input: CheckResultRetractionInput
  ): Promise<WithWriteRecipients<CheckResultRetraction>> {
    return this.#write(
      "POST",
      ["api", "v1", "results", resultID, "retract"],
      WRITE_ROWS.retractResult,
      input
    );
  }

  async editAsk(id: string, input: EditAskInput): Promise<WithWriteRecipients<AskWithTrees>> {
    return this.#write("PATCH", ["api", "v1", "asks", id], WRITE_ROWS.editAsk, input);
  }

  async comment(issue: string, input: CreateCommentInput): Promise<Advised<CommentWriteResponse>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "comments"],
      WRITE_ROWS.comment,
      input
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
  ): Promise<WithWriteRecipients<Advised<AskWithTrees>>> {
    return this.#write(
      "POST",
      ["api", "v1", "artifacts", id, "asks"],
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
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "comments"],
      WRITE_ROWS.suggest,
      {
        ...comment,
        suggestion: { replace_with },
      }
    );
  }

  async getArtifactComments(id: string, read: AsOfRead = {}): Promise<Comment[]> {
    return this.#read(["api", "v1", "artifacts", id, "comments"], undefined, read);
  }

  async artifactComment(
    id: string,
    input: CreateCommentInput
  ): Promise<Advised<CommentWriteResponse>> {
    return this.#write(
      "POST",
      ["api", "v1", "artifacts", id, "comments"],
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
    return this.#write(
      "POST",
      ["api", "v1", "artifacts", id, "comments"],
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
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "messages"],
      WRITE_ROWS.message,
      input
    );
  }

  async agentMessage(
    sessionId: string,
    input: CreateAgentMessageInput
  ): Promise<WithWriteRecipients<Message>> {
    return this.#write(
      "POST",
      ["api", "v1", "agents", sessionId, "messages"],
      WRITE_ROWS.agentMessage,
      input
    );
  }

  async directReply(
    id: string,
    input: DirectReplyInput,
    options: { readonly followUp?: boolean } = {}
  ): Promise<WithWriteRecipients<DirectReplyRead>> {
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
    options: { readonly followUp?: boolean; readonly direct?: boolean } = {}
  ): Promise<void> {
    const route =
      resource === "message"
        ? ["messages", id, "reply"]
        : options.direct === true
          ? ["comments", id, "direct-replies"]
          : ["comments", id, "reply"];
    await this.#write("POST", ["api", "v1", ...route], WRITE_ROWS.deliveryReply, input, {
      query: options.followUp === true ? { follow_up: "true" } : undefined,
    });
  }

  async getMessage(issue: string, id: string, read: AsOfRead = {}): Promise<MessageRead> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "messages", id],
      undefined,
      read
    );
  }

  async getMessageThread(id: string, session?: string, read: AsOfRead = {}): Promise<MessageRead> {
    return this.#read(
      ["api", "v1", "messages", id],
      session === undefined ? undefined : { session },
      read
    );
  }

  async editMessage(
    id: string,
    input: { readonly body: string; readonly actor: Actor }
  ): Promise<WithWriteRecipients<Message>> {
    return this.#write("PATCH", ["api", "v1", "messages", id], WRITE_ROWS.editMessage, input);
  }

  async deleteMessage(id: string, actor: Actor): Promise<WithWriteRecipients<Message>> {
    return this.#json("DELETE", ["api", "v1", "messages", id], { actor });
  }

  async messageHistory(
    id: string,
    session?: string,
    read: AsOfRead = {}
  ): Promise<PostHistoryRead> {
    return this.#read(
      ["api", "v1", "messages", id, "history"],
      session === undefined ? undefined : { session },
      read
    );
  }

  async issueMessages(issue: string, read: AsOfRead = {}): Promise<MessageRead[]> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "messages"],
      undefined,
      read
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
      { beforeSend, key: proof?.key ?? retainedKey }
    );
  }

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
      { beforeSend, key: proof?.key ?? retainedKey }
    );
  }

  async artifact(
    issue: string,
    input: CreateArtifactInput
  ): Promise<
    Advised<ArtifactUploadResponse> & {
      readonly artifact: Artifact & { readonly issue_key: string };
    }
  > {
    return this.#upload(
      ["api", "v1", "issues", await this.#resolveIssue(issue), "artifacts"],
      input,
      WRITE_ROWS.artifact
    );
  }

  async getArtifact(id: string, read: DocumentRead = {}): Promise<Artifact> {
    return this.#read(["api", "v1", "artifacts", id], undefined, read);
  }

  async deleteArtifact(id: string, actor: Actor): Promise<undefined | WriteValue<null>> {
    const answer = await this.#json<"" | WriteValue<null>>(
      "DELETE",
      ["api", "v1", "artifacts", id],
      { actor },
      undefined,
      undefined,
      {},
      { Prefer: WRITE_RECIPIENTS_PREFERENCE }
    );
    return answer === "" ? undefined : answer;
  }

  async restoreArtifact(id: string, actor: Actor): Promise<WithWriteRecipients<Artifact>> {
    return this.#write(
      "POST",
      ["api", "v1", "artifacts", id, "restores"],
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
    return this.#json("GET", ["api", "v1", "artifacts", id, "blocks"]);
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

  async commentBlocks(id: string): Promise<ItemBlocks> {
    return this.#json("GET", ["api", "v1", "comments", id, "blocks"]);
  }

  async messageBlocks(id: string, session?: string): Promise<ItemBlocks> {
    return this.#json(
      "GET",
      ["api", "v1", "messages", id, "blocks"],
      undefined,
      session === undefined ? undefined : { session }
    );
  }

  async docEdit(
    id: string,
    input: EditArtifactInput,
    key?: string
  ): Promise<Advised<EditArtifactResponse>> {
    return this.#write("POST", ["api", "v1", "artifacts", id, "edits"], WRITE_ROWS.docEdit, input, {
      key,
    });
  }

  async nameArtifactVersion(id: string, input: CreateVersionInput): Promise<Version> {
    return this.#write(
      "POST",
      ["api", "v1", "artifacts", id, "versions"],
      WRITE_ROWS.nameArtifactVersion,
      input
    );
  }

  async renameArtifact(
    id: string,
    input: { readonly name: string; readonly actor: Actor }
  ): Promise<WithWriteRecipients<Artifact>> {
    return this.#write("PATCH", ["api", "v1", "artifacts", id], WRITE_ROWS.renameArtifact, input);
  }

  async getArtifactEvents(
    id: string,
    after = 0,
    limit = 200,
    read: AsOfRead = {}
  ): Promise<DispatchEvent[]> {
    return this.#read(["api", "v1", "artifacts", id, "events"], { after, limit }, read);
  }

  async getArtifactReferences(id: string): Promise<ArtifactReferences> {
    return this.#json("GET", ["api", "v1", "artifacts", id, "references"]);
  }

  async getAsk(id: string, read: AsOfRead = {}): Promise<AskRead> {
    return this.#read(["api", "v1", "asks", id], undefined, read);
  }

  async followAsk(
    id: string,
    sessionId: string,
    actor: Actor
  ): Promise<undefined | WriteValue<null>> {
    const answer = await this.#json<"" | WriteValue<null>>(
      "PUT",
      ["api", "v1", "asks", id, "followers", sessionId],
      { actor },
      undefined,
      undefined,
      {},
      { Prefer: WRITE_RECIPIENTS_PREFERENCE }
    );
    return answer === "" ? undefined : answer;
  }

  async unfollowAsk(
    id: string,
    sessionId: string,
    actor: Actor
  ): Promise<undefined | WriteValue<null>> {
    const answer = await this.#json<"" | WriteValue<null>>(
      "DELETE",
      ["api", "v1", "asks", id, "followers", sessionId],
      { actor },
      undefined,
      undefined,
      {},
      { Prefer: WRITE_RECIPIENTS_PREFERENCE }
    );
    return answer === "" ? undefined : answer;
  }

  async followCommentThread(
    id: string,
    sessionId: string,
    actor: Actor
  ): Promise<undefined | WriteValue<null>> {
    const answer = await this.#json<"" | WriteValue<null>>(
      "PUT",
      ["api", "v1", "comments", id, "followers", sessionId],
      { actor },
      undefined,
      undefined,
      {},
      { Prefer: WRITE_RECIPIENTS_PREFERENCE }
    );
    return answer === "" ? undefined : answer;
  }

  async unfollowCommentThread(
    id: string,
    sessionId: string,
    actor: Actor
  ): Promise<undefined | WriteValue<null>> {
    const answer = await this.#json<"" | WriteValue<null>>(
      "DELETE",
      ["api", "v1", "comments", id, "followers", sessionId],
      { actor },
      undefined,
      undefined,
      {},
      { Prefer: WRITE_RECIPIENTS_PREFERENCE }
    );
    return answer === "" ? undefined : answer;
  }

  async listCommentThreadFollowers(id: string): Promise<CommentThreadFollowers> {
    return this.#json("GET", ["api", "v1", "comments", id, "followers"]);
  }

  async getComment(
    id: string,
    read: AsOfRead = {},
    delivery?: { readonly session: string; readonly target: string; readonly attempt: number },
    session?: string
  ): Promise<CommentRead> {
    const query = {
      ...(session === undefined ? {} : { session }),
      ...(delivery === undefined
        ? {}
        : {
            delivery_session: delivery.session,
            delivery_target: delivery.target,
            delivery_attempt: delivery.attempt,
          }),
    };
    return this.#read(
      ["api", "v1", "comments", id],
      Object.keys(query).length === 0 ? undefined : query,
      read
    );
  }

  async resolveComment(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#write(
      "POST",
      ["api", "v1", "comments", id, "resolve"],
      WRITE_ROWS.resolveComment,
      {
        actor,
      }
    );
  }

  async reopenComment(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#write("POST", ["api", "v1", "comments", id, "reopen"], WRITE_ROWS.reopenComment, {
      actor,
    });
  }

  async acceptSuggestion(
    id: string,
    actor: Actor
  ): Promise<WithWriteRecipients<AcceptSuggestionResponse>> {
    return this.#write(
      "POST",
      ["api", "v1", "comments", id, "accept"],
      WRITE_ROWS.acceptSuggestion,
      { actor }
    );
  }

  async rejectSuggestion(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#write(
      "POST",
      ["api", "v1", "comments", id, "reject"],
      WRITE_ROWS.rejectSuggestion,
      { actor }
    );
  }

  async editComment(
    id: string,
    input: { readonly body: string; readonly actor: Actor }
  ): Promise<WithWriteRecipients<Comment>> {
    return this.#write("PATCH", ["api", "v1", "comments", id], WRITE_ROWS.editComment, input);
  }

  async deleteComment(id: string, actor: Actor): Promise<WithWriteRecipients<Comment>> {
    return this.#json("DELETE", ["api", "v1", "comments", id], { actor });
  }

  async commentHistory(id: string, read: AsOfRead = {}): Promise<PostHistoryRead> {
    return this.#read(["api", "v1", "comments", id, "history"], undefined, read);
  }

  async getComments(issue: string, read: AsOfRead = {}): Promise<Comment[]> {
    return this.#read(
      ["api", "v1", "issues", await this.#resolveIssue(issue, read), "comments"],
      undefined,
      read
    );
  }

  /** Read the assigned pull and check its recorded merge against the local head. */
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
    const wait = await this.#json<WorkflowWait>("PUT", path, input, undefined, signal);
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
    requestKey: string,
    saved?: SavedReportSend
  ): Promise<WorkflowRunReportReceipt> {
    return this.#workflowRunReport(issue, run, input, { requestKey, saved }, signal);
  }

  async readWorkflowRunReportReceipt(
    issue: string,
    run: string,
    input: Pick<WorkflowRunReportInput, "launch" | "binding_id"> & {
      readonly receiptId: string;
      readonly session?: string;
    },
    signal?: AbortSignal
  ): Promise<WorkflowRunReportReceipt> {
    const { receiptId, session, ...report } = input;
    return this.#workflowRunReport(issue, run, report, { receiptId, session }, signal);
  }

  async #workflowRunReport(
    issue: string,
    run: string,
    input: Pick<WorkflowRunReportInput, "launch" | "binding_id" | "after_receipt">,
    request:
      | { readonly requestKey: string; readonly saved: SavedReportSend | undefined }
      | { readonly receiptId: string; readonly session: string | undefined },
    signal: AbortSignal | undefined
  ): Promise<WorkflowRunReportReceipt> {
    const runId = canonicalReportUUID(run);
    const write = "requestKey" in request;
    const receiptId = write ? undefined : canonicalReportUUID(request.receiptId);
    const expectedSession = write ? request.saved?.session : request.session;
    if (runId === undefined || (!write && receiptId === undefined)) {
      throw new Error("The workflow report requires a valid run and receipt identity.");
    }
    const path = ["api", "v2", "issues", issue, "runs", runId, "reports"];
    const retryWords = !write
      ? "Read the same report receipt again."
      : request.saved === undefined
        ? "Send the same handoff_complete report again under its original key and bytes."
        : "Send the same handoff_complete call again to get its receipt.";
    const redact = (text: string): string => {
      for (const secret of [...this.#sent.with(this.token), input.binding_id]) {
        if (secret !== "") text = text.replaceAll(secret, "[redacted]");
      }
      return text;
    };
    const storedKey = write ? reportRequestKey(request.requestKey) : undefined;
    const report: ReportResponse<WorkflowRunReportReceipt> = {
      storedKey,
      body: write ? request.saved?.body : undefined,
      caller: write ? (request.saved?.caller ?? new DispatchWriteCaller()) : undefined,
      sensitive: [input.binding_id],
      retryWords,
      check: (answer, response, singleCopy, body) => {
        const parsed = WorkflowRunReportReceiptSchema.safeParse(answer);
        if (!parsed.success) return undefined;
        const { data } = parsed;
        if (
          data.issue !== issue ||
          data.run !== runId ||
          data.launch !== input.launch ||
          canonicalReportUUID(data.id) !== data.id ||
          (expectedSession !== undefined && data.session !== expectedSession)
        ) {
          return undefined;
        }
        if (!write) return data.id === receiptId ? data : undefined;
        const echo = response.headers.get(IDEMPOTENCY_KEY_HEADER);
        const canOmitEcho =
          singleCopy &&
          request.saved === undefined &&
          this.fetchImpl === fetch &&
          !defaultFetchUsesProxy();
        if (
          storedKey === undefined ||
          (echo === null ? !canOmitEcho : reportRequestKey(echo) !== storedKey) ||
          body === undefined
        ) {
          return undefined;
        }
        const submitted = readNativeJson(body) as WorkflowRunReportInput;
        return matchesReportFacts(submitted, data) ? data : undefined;
      },
    };
    let receipt: WorkflowRunReportReceipt;
    try {
      receipt = await this.#json(
        write ? "PUT" : "GET",
        receiptId === undefined ? path : [...path, receiptId],
        write ? input : undefined,
        undefined,
        signal,
        {},
        write ? { [IDEMPOTENCY_KEY_HEADER]: request.requestKey } : undefined,
        report
      );
    } catch (error) {
      if (!write) {
        if (error instanceof DispatchServiceError && error.fromDispatch) {
          throw scrubError(
            new DispatchServiceError(redact(error.code), error.status, redact(messageFor(error)))
          );
        }
        throw error;
      }
      const refusal = error instanceof DispatchWriteUnsettledError ? error.last : error;
      const recovering = request.saved?.recovering === true;
      if (refusal instanceof DispatchServiceError && refusal.status === 429) {
        const summary =
          "Dispatch did not confirm the task report. The report may have reached Dispatch.";
        throw new DispatchGatewayError(
          429,
          summary,
          retryWords,
          `${summary} ${retryWords}`,
          true,
          safeReportCode(redact(refusal.code), 429)
        );
      }
      if (
        signal?.aborted &&
        error === refusal &&
        !(refusal instanceof DispatchServiceError && refusal.status === 400)
      ) {
        throw error;
      }
      if (
        refusal instanceof DispatchServiceError &&
        refusal.fromDispatch &&
        refusal.status === 503 &&
        refusal.code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE &&
        error === refusal &&
        !recovering
      ) {
        throw scrubError(
          new DispatchServiceError(refusal.code, refusal.status, redact(messageFor(refusal)))
        );
      }
      if (
        !recovering &&
        refusal === error &&
        ((refusal instanceof DispatchUnreachableError && refusal.reachedNothing) ||
          refusal instanceof AirlockTunnelRefusedError)
      ) {
        throw error;
      }
      if (refusal instanceof DispatchNoRouteError || isNoRoute(refusal)) {
        const detail = "Dispatch did not confirm its durable report capability.";
        if (refusal === error && !recovering) throw new Error(`${detail} ${retryWords}`);
        throw new DispatchGatewayError(
          404,
          detail,
          retryWords,
          `${detail} The report may have reached Dispatch. ${retryWords}`,
          true
        );
      }
      if (
        request.saved === undefined &&
        refusal === error &&
        refusal instanceof DispatchServiceError &&
        refusal.fromDispatch &&
        refusal.status !== 400 &&
        refusal.status < 500
      ) {
        throw scrubError(
          new DispatchServiceError(
            redact(refusal.code),
            refusal.status,
            redact(messageFor(refusal))
          )
        );
      }
      if (
        refusal instanceof DispatchGatewayError &&
        refusal.status >= 200 &&
        refusal.status < 300
      ) {
        throw error;
      }
      const summary = "Dispatch did not confirm the task report.";
      if (!(refusal instanceof DispatchServiceError)) {
        throw new DispatchWriteUnsettledError(new Error(`${summary} ${retryWords}`), 1, undefined);
      }
      const { status } = refusal;
      const code = safeReportCode(redact(refusal.code), status);
      throw new DispatchGatewayError(
        status,
        summary,
        retryWords,
        `${code}: ${summary} The report may have reached Dispatch. ${retryWords}`,
        true,
        code
      );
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
    redactValues(receipt);
    return receipt;
  }

  async writeHandoff(
    issue: string,
    phase: string,
    input: { readonly actor: Actor; readonly body: string }
  ): Promise<WithWriteRecipients<HandoffSummary>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "handoffs", phase],
      WRITE_ROWS.writeHandoff,
      input
    );
  }

  async listHandoffs(issue: string): Promise<HandoffSummary[]> {
    return this.#json("GET", ["api", "v1", "issues", await this.#resolveIssue(issue), "handoffs"]);
  }

  async latestHandoff(issue: string, phase: string): Promise<Handoff> {
    return this.#json("GET", [
      "api",
      "v1",
      "issues",
      await this.#resolveIssue(issue),
      "handoffs",
      phase,
      "latest",
    ]);
  }

  async handoff(id: string): Promise<Handoff> {
    return this.#json("GET", ["api", "v1", "handoffs", id]);
  }

  async invokeLens(
    issue: string,
    input: LensInvocationInput
  ): Promise<WithWriteRecipients<LensInvoked>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "lenses"],
      WRITE_ROWS.invokeLens,
      input
    );
  }

  async addLensFinding(
    issue: string,
    lens: string,
    input: LensFindingInput
  ): Promise<WithWriteRecipients<LensFinding>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "nodes", lens, "findings"],
      WRITE_ROWS.addLensFinding,
      input
    );
  }

  async writeRisk(issue: string, input: RiskInput): Promise<WithWriteRecipients<RiskWritten>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "risks"],
      WRITE_ROWS.writeRisk,
      input
    );
  }

  async writeConstraint(
    issue: string,
    input: ConstraintInput
  ): Promise<WithWriteRecipients<ConstraintRead>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "constraints"],
      WRITE_ROWS.writeConstraint,
      input
    );
  }

  async issueConstraints(issue: string): Promise<IssueConstraints> {
    return this.#json("GET", [
      "api",
      "v1",
      "issues",
      await this.#resolveIssue(issue),
      "constraints",
    ]);
  }

  async writePointer(
    issue: string,
    node: string,
    input: PointerInput
  ): Promise<WithWriteRecipients<PointerWritten>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "nodes", node, "pointers"],
      WRITE_ROWS.writePointer,
      input
    );
  }

  async lenses(on: string): Promise<NodeLenses> {
    return this.#json("GET", ["api", "v1", "lenses"], undefined, { on });
  }

  async writeNodeState(
    issue: string,
    node: string,
    input: NodeStateInput
  ): Promise<WithWriteRecipients<NodeStateWritten>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "nodes", node, "state"],
      WRITE_ROWS.writeNodeState,
      input
    );
  }

  async settleNode(
    issue: string,
    node: string,
    input: ActorInput
  ): Promise<WithWriteRecipients<NodeStateWritten>> {
    return this.#write(
      "POST",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "nodes", node, "settle"],
      WRITE_ROWS.settleNode,
      input
    );
  }

  async issueProposed(issue: string): Promise<IssueProposed> {
    return this.#json("GET", ["api", "v1", "issues", await this.#resolveIssue(issue), "proposed"]);
  }

  async convertPremortem(
    issue: string,
    slug: string,
    input: PremortemConvertInput
  ): Promise<WithWriteRecipients<PremortemReport>> {
    return this.#write(
      "POST",
      [
        "api",
        "v1",
        "issues",
        await this.#resolveIssue(issue),
        "artifacts",
        slug,
        "premortem-convert",
      ],
      WRITE_ROWS.convertPremortem,
      input
    );
  }

  async listSteps(issue: string): Promise<IssueSteps> {
    return this.#json("GET", ["api", "v1", "issues", await this.#resolveIssue(issue), "steps"]);
  }

  async listIssueSubscribers(issue: string): Promise<Subscriber[]> {
    return this.#json("GET", [
      "api",
      "v1",
      "issues",
      await this.#resolveIssue(issue),
      "subscribers",
    ]);
  }

  async listProjectPlans(
    project: string,
    query: {
      readonly since?: string | undefined;
      readonly until?: string | undefined;
      readonly planned_or_rated?: boolean | undefined;
      readonly limit?: number | undefined;
    } = {}
  ): Promise<ProjectPlans> {
    return this.#json("GET", ["api", "v1", "projects", project, "plans"], undefined, query);
  }

  async getIssueReferences(issue: string): Promise<IssueReferencesAnswer> {
    return this.#json(
      "GET",
      ["api", "v1", "issues", await this.#resolveIssue(issue), "references"],
      undefined,
      { versions: "latest" }
    );
  }

  async getReferences(query: GraphReferencesQuery): Promise<GraphReferences> {
    return this.#json("GET", ["api", "v1", "references"], undefined, {
      ...("to" in query ? { to: query.to } : { from: query.from }),
      ...(query.kind === undefined || query.kind.length === 0
        ? {}
        : { kind: query.kind.join(",") }),
      ...(query.dependencyKind === undefined ? {} : { dependency_kind: query.dependencyKind }),
      ...(query.since === undefined ? {} : { since: query.since }),
    });
  }

  #writePayload<T>(method: string, url: string, answer: WriteAnswer, write: WriteCall): T {
    const stores = rowStores(write.row);
    if (!answer.response.ok) {
      if (!stores && answer.echoed && answer.code === IDEMPOTENCY_KEY_COMMITTED)
        throw this.#missingWriteAnswer(method, url, answer.response, write, answer.text);
      return this.#payloadOf<T>(method, url, answer, stores);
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
    const write = this.#writeCall(method, url, row, options.key);
    const answer = await this.#sendWrite(
      method,
      url,
      body === undefined ? undefined : { content: JSON.stringify(body), type: "application/json" },
      "application/json",
      undefined,
      write,
      options.via,
      options.beforeSend
    );
    return {
      status: answer.response.status,
      payload: this.#writePayload<T>(method, url, answer, write),
    };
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

  async specCheckResults(
    project: string,
    commit: string,
    check?: string
  ): Promise<SpecCheckResults> {
    return this.#json("GET", ["api", "v1", "projects", project, "results"], undefined, {
      commit,
      check,
    });
  }

  async recordSpecCheckResult(
    project: string,
    input: SpecCheckResultInput,
    requestKey?: string
  ): Promise<WithWriteRecipients<SpecCheckResult>> {
    const { commit, check, verdict, observed } = input;
    const body = { commit, check, verdict, observed };
    return this.#write(
      "POST",
      ["api", "v1", "projects", project, "results"],
      WRITE_ROWS.recordSpecCheckResult,
      body,
      { key: requestKey }
    );
  }

  async #resolveIssue(issueReference: string, read: AsOfRead = {}): Promise<string> {
    if (!issueReference.includes("#")) return issueReference;
    const key = `${read.asOf ?? ""}\n${issueReference}`;
    let resolved = this.#resolvedIssues.get(key);
    if (!resolved) {
      resolved = this.#read<{ key: string }>(
        ["api", "v1", "issues", "resolve"],
        { ref: issueReference },
        read
      ).then((resolution) => resolution.key);
      this.#resolvedIssues.set(key, resolved);
    }
    try {
      return await resolved;
    } catch (error) {
      this.#resolvedIssues.delete(key);
      throw error;
    }
  }
  async #json<T>(
    request: JsonRequest,
    path: readonly string[],
    body?: unknown,
    query?: object,
    signal?: AbortSignal,
    read: DocumentRead = {},
    headers?: Readonly<Record<string, string>>,
    receipt?: ReportResponse<T>
  ): Promise<T> {
    const { method, writes } = UNKEYED_REQUESTS[request];
    const url = this.#url(path, query, read.asOf);
    const encoded: EncodedBody | undefined =
      body === undefined
        ? undefined
        : { content: receipt?.body ?? JSON.stringify(body), type: "application/json" };
    const repeat: ReadRepeat | undefined = writes ? undefined : { spent: false };
    let sends = 0;
    return this.#noRoute(async () => {
      sends++;
      const {
        answer: response,
        priorRateLimit,
        presentations,
      } = await this.#send(
        method,
        url,
        writes,
        encoded,
        undefined,
        signal,
        headers,
        repeat,
        receipt === undefined ? undefined : { ...receipt, firstSend: sends === 1 }
      );
      return this.#answerAtCut(url, response, read, async () => {
        if (receipt === undefined || !response.ok) {
          return this.#response<T>(method, url, response, writes, receipt?.sensitive);
        }
        const answer = await this.#response<unknown>(
          method,
          url,
          response,
          writes,
          receipt.sensitive,
          strictReportJson
        )
          .then((payload) =>
            receipt.check(
              payload,
              response,
              priorRateLimit === undefined && sends === 1 && presentations.length === 1,
              typeof encoded?.content === "string" ? encoded.content : undefined
            )
          )
          .catch(() => undefined);
        if (answer !== undefined) return answer;
        if (priorRateLimit !== undefined) {
          return this.#response<T>(method, url, priorRateLimit, writes, receipt.sensitive);
        }
        const detail = "Dispatch did not return a receipt for this task report.";
        const message = `${detail} ${writes ? "The report may have reached Dispatch. " : ""}${receipt.retryWords}`;
        if (writes)
          throw new DispatchGatewayError(
            response.status,
            detail,
            receipt.retryWords,
            message,
            true
          );
        throw new Error(message);
      });
    }, signal);
  }

  async #read<T>(
    path: readonly string[],
    query: object | undefined,
    read: DocumentRead,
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
    let unsettled: DispatchWriteUnsettledError | undefined;
    return await retryNoRoute(
      attempt,
      (error) => {
        if (
          error instanceof DispatchWriteUnsettledError &&
          error.key !== undefined &&
          isNoRoute(error.last)
        ) {
          unsettled = error;
          return true;
        }
        return isNoRoute(error);
      },
      {
        exhausted: () => unsettled ?? new DispatchNoRouteError(),
        signal: signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal]),
        sleep: this.#sleep,
      }
    );
  }

  #refusalOfNoRoute(
    error: unknown,
    path: readonly string[],
    refuse: (route: string) => DispatchServiceError
  ): unknown {
    if (!(error instanceof DispatchNoRouteError) && !isNoRoute(error)) return error;
    return refuse(`POST /${path.map((segment) => encodeURIComponent(segment)).join("/")}`);
  }

  #writeCall(method: WriteMethod, url: string, row: WriteRow, key: string | undefined): WriteCall {
    return {
      key: key ?? crypto.randomUUID(),
      request: `${method} ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)}`,
      row,
      progress: { sent: 0, running: false, toldRunning: false },
    };
  }

  async #upload<T>(
    path: readonly string[],
    input: CreateArtifactInput,
    row: WriteRow,
    key?: string
  ): Promise<T> {
    if (input.file === undefined) {
      return this.#write("POST", path, row, input, { key });
    }
    const form = new FormData();
    form.set("name", input.name);
    if (input.summary !== undefined) form.set("summary", input.summary);
    if (input.precondition !== undefined)
      form.set("precondition", JSON.stringify(input.precondition));
    if (input.delete_count !== undefined) form.set("delete_count", String(input.delete_count));
    if (input.actor !== undefined) form.set("actor", JSON.stringify(input.actor));
    form.set("file", input.file, input.name);
    return this.#form(path, form, row, key);
  }

  async #form<T>(
    path: readonly string[],
    form: FormData,
    row: WriteRow,
    key: string | undefined
  ): Promise<T> {
    const url = this.#url(path);
    const encoded = new Response(form);
    const type = encoded.headers.get("Content-Type") ?? "multipart/form-data";
    const body: EncodedBody = { content: new Uint8Array(await encoded.arrayBuffer()), type };
    const write = this.#writeCall("POST", url, row, key);
    const answer = await this.#sendWrite("POST", url, body, "application/json", undefined, write);
    return this.#writePayload<T>("POST", url, answer, write);
  }

  async #writingNothing<T>(path: readonly string[], row: WriteRow, body: unknown): Promise<T> {
    for (let keys = 1; ; keys++) {
      try {
        return await this.#write<T>("POST", path, row, body);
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
    const target = new URL(path.slice(1), `${this.#baseUrl}/`);
    const url = target.toString();
    const encoded = body === undefined ? undefined : { content: body, type: "application/json" };
    if (method === "POST" && target.pathname.endsWith("/api/v2/session-moves")) {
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
      } catch (error) {
        if (error instanceof DispatchUnreachableError && error.reachedNothing) {
          throw new Error(
            `Dispatch session move reservation was not made: ${error.message} Nothing reached Dispatch.`
          );
        }
        if (error instanceof AirlockTunnelRefusedError) {
          throw new Error(`Dispatch session move reservation was not made: ${error.message}.`);
        }
        throw new Error(
          "Dispatch session move reservation got no HTTP response; it may have taken effect"
        );
      }
      void response.body?.cancel().catch(() => undefined);
      const message = "Dispatch session move reservation response body omitted";
      if (!response.ok) {
        const answer = `${message} (HTTP ${response.status})`;
        const advice = "The reservation may have taken effect. Check it before retrying.";
        throw new DispatchGatewayError(
          response.status,
          answer,
          advice,
          `${answer}. ${advice}`,
          true
        );
      }
      return { status: response.status, payload: { message, status: response.status } };
    }
    const {
      answer: response,
      priorRateLimit,
      presentations,
    } = await this.#send(
      method,
      url,
      writes,
      encoded,
      undefined,
      undefined,
      writes ? { Prefer: WRITE_RECIPIENTS_PREFERENCE } : undefined,
      writes ? undefined : { spent: false }
    );
    if (!response.ok) {
      return {
        status: response.status,
        payload: await this.#response(method, url, response, writes),
      };
    }
    if (priorRateLimit !== undefined) {
      const recovered = await this.#routeAnswer(method, url, response, presentations, writes).catch(
        () => undefined
      );
      if (
        recovered?.status !== 200 ||
        !("payload" in recovered) ||
        !RAW_EDIT_SUCCESS.safeParse(recovered.payload).success
      ) {
        return {
          status: priorRateLimit.status,
          payload: await this.#response(method, url, priorRateLimit, writes),
        };
      }
      this.#answeredAtCut(url, response, read);
      return recovered;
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
    for (const headers of presentations) {
      for (const [name, value] of Object.entries(headers)) {
        const header = name.toLowerCase();
        if (header !== "authorization" && header !== "dpop") continue;
        const credential = value.trim();
        if (credential === "") continue;
        credentials.add(credential);
        if (header === "authorization") credentials.add(credential.replace(/^\S+\s+/, ""));
      }
    }
    const raw = Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    for (const credential of credentials) {
      if (raw.includes(credential)) throw new DispatchCredentialEchoError(response.status);
    }
    if (!isAttachment(response.headers) && isJson(response)) {
      const text = new TextDecoder().decode(bytes);
      const json = parsedJson(response, text);
      if (json !== undefined) {
        if (text.includes("\\") && jsonHoldsCredential(json.value, credentials)) {
          throw new DispatchCredentialEchoError(response.status);
        }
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
    repeat?: ReadRepeat,
    report?: Pick<ReportResponse<unknown>, "caller" | "storedKey" | "sensitive"> & {
      readonly firstSend: boolean;
    }
  ): Promise<SentRequest> {
    const presentations: Readonly<Record<string, string>>[] = [];
    let caller = report?.caller;
    const once = (): Promise<OneSend> =>
      this.#sendOnce(
        method,
        url,
        body,
        accept,
        signal,
        headers,
        writes,
        presentations,
        repeat,
        report !== undefined,
        caller
      );
    const resent = writes && sentAgainByBun(method);
    const unsettled = (refusal: Error, attempts: number): Error =>
      resent
        ? new DispatchWriteUnsettledError(
            refusal,
            attempts,
            headers?.[IDEMPOTENCY_KEY_HEADER],
            undefined,
            undefined,
            true
          )
        : refusal;
    let toldStale = false;
    let current: SentRequest;
    let received429: SentRequest | undefined;
    const nativeReportSend =
      report?.firstSend === true && this.fetchImpl === fetch && !defaultFetchUsesProxy();
    for (let attempt = 1; ; attempt++) {
      let sent: OneSend;
      try {
        sent = await once();
        if (
          !toldStale &&
          this.#credential.stale !== undefined &&
          (await tokenNotLive(sent.answer))
        ) {
          toldStale = true;
          this.#credential.stale(undefined, sent.presented);
          sent = await once();
        }
      } catch (error) {
        if (received429 !== undefined) return received429;
        throw error;
      }
      const { answer } = sent;
      if (writes && answer.status === 429) {
        received429 ??= { answer, presentations };
        if (attempt > WAIT_OUT_RETRIES) return received429;
        const basePath = new URL(`${this.#baseUrl}/`).pathname;
        const path = new URL(url).pathname.slice(basePath.length - 1);
        if (
          report?.storedKey === undefined &&
          !rawEditChecksDocument(
            method,
            path,
            typeof body?.content === "string" ? body.content : undefined
          )
        ) {
          return received429;
        }
        caller ??= new DispatchWriteCaller();
        caller.confirm(this.#credential, sent.presented);
        const wait =
          (retryAfterMs(answer.headers) || WAIT_OUT_DEFAULT_MS) +
          Math.random() * WAIT_OUT_JITTER_MS;
        if (performance.now() + wait + WAIT_OUT_SEND_RESERVE_MS >= this.#deadlineAt) {
          return received429;
        }
        try {
          await (this.writeRetry.pause ?? pauseFor)(
            wait,
            signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal])
          );
        } catch {
          return received429;
        }
        continue;
      }
      if (!answer.ok && received429 !== undefined) return received429;
      const refusal = await refusalToWaitOut(method, answer);
      if (refusal === undefined) {
        current = {
          answer,
          presentations,
          ...(received429 === undefined ? {} : { priorRateLimit: received429.answer }),
        };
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
        throw unsettled(
          refusalError(
            answer,
            refusal,
            asked > 0
              ? `${refused}, waiting out its Retry-After between them, so wait ${seconds} s ` +
                  "(Retry-After) and try again"
              : `${refused}, waiting between them, and the last asked for no wait the client ` +
                  `could use, so wait ${seconds} s and try again`
          ),
          attempt
        );
      }
      const pastDeadline =
        asked > 0
          ? `${refused}, and waiting the ${seconds} s it asks for (Retry-After) would pass the ` +
            `client's deadline, so wait ${seconds} s and try again`
          : `${refused}, and waiting ${seconds} s, as it asked for no wait the client could ` +
            `use, would pass the client's deadline, so wait ${seconds} s and try again`;
      if (performance.now() + wait + WAIT_OUT_SEND_RESERVE_MS >= this.#deadlineAt) {
        throw unsettled(refusalError(answer, refusal, pastDeadline), attempt);
      }
      try {
        await (this.writeRetry.pause ?? pauseFor)(
          wait,
          signal === undefined ? this.#signal : AbortSignal.any([this.#signal, signal])
        );
      } catch (error) {
        if (signal?.aborted !== true && stoppedEvent(this.#signal, false, error) === "deadline") {
          throw unsettled(refusalError(answer, refusal, pastDeadline), attempt);
        }
        throw error;
      }
    }
    if (resent && !current.answer.ok) {
      const refusal: unknown = await this.#response(
        method,
        url,
        current.answer,
        writes,
        report?.sensitive
      ).catch((error: unknown) => error);
      if (
        !(refusal instanceof Error) ||
        sameForEveryCopy(method, url, refusal) ||
        (nativeReportSend &&
          presentations.length === 1 &&
          refusal instanceof DispatchServiceError &&
          refusal.fromDispatch &&
          refusal.status === 503 &&
          refusal.code === RUN_REPORT_PULL_IDENTITY_UNAVAILABLE)
      ) {
        throw refusal;
      }
      throw unsettled(refusal, 1);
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
    repeat?: ReadRepeat,
    retainReportStatus = false,
    caller?: DispatchWriteCaller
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
    caller?.confirm(this.#credential, presented);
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
        (stop === "cancelled-in-flight" && !retainReportStatus) ||
        (error instanceof DispatchUnreachableError && error.reachedNothing) ||
        (error instanceof AirlockTunnelRefusedError && !sentAgainByBun(method))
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
      if (status !== 429 && !(retainReportStatus && status === 400)) {
        const { event, failure } = bodyInterruption(limit, error, request(), status);
        if (event === "cancelled-in-flight" && !retainReportStatus) throw error;
        const last = failure instanceof Error ? failure : new Error(String(failure));
        throw new DispatchWriteUnsettledError(
          last,
          1,
          undefined,
          unansweredClause(event, request(), last)
        );
      }
      bytes = new ArrayBuffer(0);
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
        // Classify a failed connection as unsent before deciding to retry a read.
        keepalive: false,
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
    const resent = stores && sentAgainByBun(method);
    const credential = via?.credential ?? this.#credential;
    const headers: Record<string, string> = {
      Accept: accept,
      [IDEMPOTENCY_KEY_HEADER]: key,
      ...(write.row === WRITE_ROWS.syncArchitectureSources
        ? { Prefer: WRITE_RECIPIENTS_PREFERENCE }
        : {}),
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
      const sent = { as: identity, with: presented, at: this.#now() };
      progress.sent += 1;
      let response: Response;
      try {
        response = await this.#attempt(
          url,
          method,
          requestHeaders(headers, presented, this.#userAgent),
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
              ? proxyEvent(error.status, sentAgainByBun(method))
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
      let answer: WriteAnswer;
      try {
        answer = await writeAnswer(response, echoed, boundProxyAnswer(response, via), stores);
      } catch (error) {
        return {
          ...bodyInterruption(limit, error, write.request, response.status),
          presented,
          sent,
          heard,
        };
      }
      return {
        event: answerEvent(answer, credential.stale !== undefined && !deadTokenTold, stores),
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
    let firstRateLimit: WriteAnswer | undefined;
    for (;;) {
      if (stores && last.answer?.response.status === 429 && last.answer.proxy === undefined) {
        firstRateLimit ??= last.answer;
      }
      if (
        firstRateLimit !== undefined &&
        event === "judged" &&
        last.answer?.code !== IDEMPOTENCY_KEY_COMMITTED
      ) {
        event = "unjudged";
      }
      const step = writeStep(state, event, stores);
      state =
        resent && last.answer !== undefined && step.action !== "settle"
          ? "may-have-landed"
          : step.state;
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
            write.row === WRITE_ROWS.recordSpecCheckResult
              ? (firstRateLimit ?? last.answer)
              : last.answer,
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
          } else if (write.row === WRITE_ROWS.docEdit && last.answer?.response.status === 429) {
            scheduled = pausesMs[paced - 1] ?? pausesMs.at(-1);
            latest = Math.min(this.#madeAt + queueFullWithinMs, lastAsk);
          } else {
            scheduled = pausesMs[paced - 1];
            latest = Math.min(started + withinMs, lastAsk);
          }
          const wait = Math.max(scheduled ?? 0, last.heard?.retryAfterMs ?? 0);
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
    const url = this.#url(["api", "v1", "request-keys", key, "received"]);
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
      const answer = (await response.json()) as RequestKeyReceived;
      return answer.received;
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
    const resent = rowStores(write.row) && sentAgainByBun(method);
    if (
      answer?.response.status === 409 &&
      answer.code === IDEMPOTENCY_KEY_COMMITTED &&
      !answer.echoed
    ) {
      return this.#missingWriteAnswer(method, url, answer.response, write, answer.text);
    }
    let own: unknown = failure;
    if (via !== undefined && answer?.proxy !== undefined) {
      own = this.#proxyRefusal(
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
      own = unreachableThroughProxy(
        urlForText(this.#baseUrl, DISPATCH_URL_SETTING),
        { proxy: via.init.proxy, bypass: via.bypass },
        Bun.version,
        failure,
        state
      );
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
        event === "no-route" && routeSpent && !resent
          ? new DispatchNoRouteError()
          : this.#payloadOrError(method, url, answer, rowStores(write.row));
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
    return new DispatchWriteUnsettledError(
      last,
      progress.sent,
      write.key,
      unanswered,
      running,
      resent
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
    const retryAfterFailure =
      code === "GRANT_UNREADABLE"
        ? "The broker could not read the grant. Run `dispatch review` again when the broker can read grants."
        : "Run `dispatch review` again after the proxy recovers.";
    const message =
      state !== "nothing-sent"
        ? event === "proxy-unsettled"
          ? `${by}, after this attempt may have reached Dispatch`
          : `${by} before this attempt left the proxy, after an earlier attempt of the review may have reached Dispatch`
        : event === "proxy-failed"
          ? `${by} before any of it left the proxy, so nothing reached Dispatch. ${retryAfterFailure}`
          : `${by} before any of it left the proxy, so nothing reached Dispatch, and a new \`dispatch review\` trades a new grant.`;
    return new DispatchProxyRefusalError(code, status, message);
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
    sensitive: readonly string[] = [],
    parse?: (text: string) => unknown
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
      { response, text, json: parsedJson(response, text, parse) },
      writes,
      sensitive
    );
  }

  #payloadOf<T>(
    method: string,
    url: string,
    answer: { readonly response: Response; readonly text: string; readonly json: ParsedJson },
    writes: boolean,
    sensitive: readonly string[] = []
  ): T {
    const { response, text, json } = answer;
    const payload: unknown = json === undefined ? text : json.value;
    if (!response.ok) {
      const refusal = refusalIn(json);
      if (
        writes &&
        (response.status === 429 ||
          (response.status === 400 && sensitive.length !== 0 && refusal === undefined))
      ) {
        const { code } = asErrorShape(json?.value);
        throw this.#gatewayError(method, url, response, text, "a conclusive write answer", writes, {
          code: typeof code === "string" ? code : undefined,
          sensitive,
        });
      }
      if (!(response.status >= 300 && response.status < 400) && refusal !== undefined) {
        if (response.status === 409 && refusal.code === IDEMPOTENCY_KEY_COMMITTED) {
          throw new DispatchWriteLandedError(
            IDEMPOTENCY_KEY_COMMITTED,
            response.status,
            method,
            requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)
          );
        }
        throw refusalError(response, refusal);
      }
      throw this.#gatewayError(method, url, response, text, "Dispatch's error JSON", writes, {
        sensitive,
      });
    }
    if (json === undefined && !NULL_BODY_STATUSES.has(response.status)) {
      throw this.#gatewayError(method, url, response, text, "JSON", writes, { sensitive });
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

  #payloadOrError(method: string, url: string, answer: WriteAnswer, writes: boolean): unknown {
    try {
      return this.#payloadOf(method, url, answer, writes);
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
    caller: {
      readonly advice?: string;
      readonly also?: string;
      readonly code?: string | undefined;
      readonly sensitive?: readonly string[];
    } = {}
  ): DispatchGatewayError {
    const tokens = [...this.#sent.with(this.token), ...(caller.sensitive ?? [])];
    const body = printable(bodyForText(text, tokens, notWhat));
    const reasonPhrase = printable(excerpt(response.statusText, tokens));
    const reason = reasonPhrase === "" ? "" : ` ${reasonPhrase}`;
    const target = redirectOrigin(response, url, tokens);
    const redirected =
      target === undefined ? "" : ` (a redirect to ${target}, which this client does not follow)`;
    const request = `${method} ${requestForText(this.#baseUrl, url, DISPATCH_URL_SETTING)}`;
    const mayHaveReachedDispatch = writes || mayHaveReachedServer(response.status);
    return new DispatchGatewayError(
      response.status,
      `${request} answered ${response.status}${reason}${redirected} with ${body}, ${caller.also ?? ""}${GATEWAY_PAGE}`,
      caller.advice ?? gatewayAdvice(writes, response.status),
      undefined,
      mayHaveReachedDispatch,
      caller.code === undefined ? undefined : printable(excerpt(caller.code, tokens)) || undefined
    );
  }
}
