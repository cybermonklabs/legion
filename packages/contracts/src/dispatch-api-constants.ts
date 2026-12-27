import type { CredentialPendingRow, MyReplyRow } from "./dispatch-api.generated";
import type { DispatchScope } from "./dispatch-api-core";
import { EVENT_TYPE_MEMBERS } from "./dispatch-api-event-members";
import type { EventType } from "./dispatch-api-events";
import type { MyReplyAgentRow, MyReplyThreadRow } from "./dispatch-api-inbox";
import { outage } from "./http-status";

/**
 * Go's `model.Scopes` and the check `agent_tokens_scopes_check` copy this list by hand, so change
 * all three together.
 */
export const DISPATCH_SCOPES = ["person", "approve", "p0", "settings", "issue-create"] as const;

export const DISPATCH_EXPLICIT_ONLY_SCOPES = [
  "p0",
  "settings",
  "issue-create",
] as const satisfies readonly DispatchScope[];

export function isExplicitOnlyScope(
  scope: string
): scope is (typeof DISPATCH_EXPLICIT_ONLY_SCOPES)[number] {
  return (DISPATCH_EXPLICIT_ONLY_SCOPES as readonly string[]).includes(scope);
}

/** `approve` is not consentable because it settles decisions the person must make. */
export const DISPATCH_SIGN_IN_SCOPES = [
  "person",
  "p0",
  "issue-create",
] as const satisfies readonly DispatchScope[];
export type DispatchSignInScope = (typeof DISPATCH_SIGN_IN_SCOPES)[number];

/** Token readers accept `settings` before sign-in grants it, so readers can deploy first. */
export const DISPATCH_TOKEN_SCOPES = [
  "person",
  "approve",
  "p0",
  "settings",
  "issue-create",
  "read",
] as const;

/**
 * A session that misses heartbeats under load may still be working, so its claim needs a grace
 * period before another session takes its branch.
 * Keep this grace between the listener's default live window and gone horizon so a slow
 * session keeps its work without a lost session blocking the branch until the horizon.
 * A person can force the claim to recover work sooner.
 */
export const ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS = 20 * 60 * 1000;

/**
 * Bounds the duplicate-title comparison and the refusal that quotes a candidate's whole title.
 * Production's longest title was 326 characters when this was set.
 */
export const ISSUE_TITLE_MAX = 1000;

export const MAX_ISSUE_BLOCKERS = 20;

/**
 * Counts only an issue's own priorities: counting inherited priorities would let a deep issue
 * exceed the cap without writing a relation.
 */
export const MAX_ISSUE_ADVANCES = 20;

export const MAX_ISSUE_LABELS = 20;

export const ISSUE_LABEL_MAX = 40;

export const MAX_ISSUE_COMPONENTS = 50;

export const MARKDOWN_DOCUMENT_MAX_BYTES = 1 << 20;

export const MARKDOWN_DOCUMENT_TOO_LARGE = `a markdown document is at most ${MARKDOWN_DOCUMENT_MAX_BYTES / (1 << 20)} MiB; a larger file is stored as a binary artifact under another content type`;

/**
 * Distinguishes a refusal of the uploaded text from a failure of its preflight request.
 * A client checks the header's presence so a new text refusal reaches older clients without
 * teaching them a new status or code.
 */
export const TEXT_REFUSAL_HEADER = "Dispatch-Text-Refusal";

export const MAX_ISSUE_PAGE_LIMIT = 250;

export const DEFAULT_ISSUE_PAGE_LIMIT = 50;

export const MAX_THREAD_PAGE_LIMIT = 100;

export const DEFAULT_THREAD_PAGE_LIMIT = 20;

export const DEFAULT_ISSUE_READ_EVENTS = 10;

/** A history reader must treat a full page as possibly having an older page. */
export const POST_HISTORY_PAGE_LIMIT = 200;

export const PRIORITY_ID_MAX = 200;

/**
 * Bounds a project name to about two lines of the sidebar's rail. Production's longest name was 25
 * characters when this was set.
 */
export const PROJECT_NAME_MAX = 80;

export const JSON_REQUEST_MAX_BYTES = 1 << 20;

/**
 * A tmux layout grows with every split, so sending it unbounded can make every heartbeat large.
 * Receivers must enforce the bound too because the listener does not validate the layout.
 */
export const TMUX_LAYOUT_MAX = 2_000;

export const ASK_TURNS = ["human", "agent"] as const;

/** Narrow Inbox rows here because the wire shape leaves each kind's fields optional. */
export function inboxThreadRow(row: MyReplyRow): MyReplyThreadRow | MyReplyAgentRow {
  return row.kind === "agent" ? (row as MyReplyAgentRow) : (row as MyReplyThreadRow);
}

/** An expired request needs no decision even while it remains listed for dismissal. */
export function awaitsDecision(row: Pick<CredentialPendingRow, "state">): boolean {
  return row.state !== "expired";
}

export function signInScopes(row: {
  readonly dispatch_scopes?: readonly string[] | null | undefined;
}): readonly string[] | null {
  return Array.isArray(row.dispatch_scopes) ? row.dispatch_scopes : null;
}

export const INBOX_DISMISSED_PAGE = 200;

export const INBOX_THREAD_KINDS = ["reply", "agent"] as const;

export const INBOX_THREAD_TYPES = [
  "question",
  "decision",
  "approval",
  "comment",
  "message",
  "agent",
] as const;

export const INBOX_DISMISS_ROW_PREFIXES = { reply: "reply:", agent: "agent:" } as const;

export const DELIVERY_CAPABILITIES = ["aside", "btw", "steer"] as const;

export const SHELL_INPUT_CAPABILITY = "shell-input";

/**
 * Do not retry a queued delivery: the message is already stored for the session, so another send can duplicate it.
 */
export const DELIVERY_ATTEMPT_STATES = ["pending", "sent", "queued", "failed"] as const;

export type DeliveryAttemptState = (typeof DELIVERY_ATTEMPT_STATES)[number];

export const SETTLED_DELIVERY_STATES = [
  "sent",
  "queued",
  "failed",
] as const satisfies readonly DeliveryAttemptState[];

export type SettledDeliveryState = (typeof SETTLED_DELIVERY_STATES)[number];

/** Guards against a runaway broadcast because select-all makes a large send one click. */
export const MAX_BROADCAST_RECIPIENTS = 100;

/**
 * Batch a page's missing session references at this bound to avoid one lookup per reference. It
 * holds one page's references with room to spare, so a page normally asks once.
 */
export const KNOWN_SESSIONS_MAX = 100;

/**
 * Keeps a heavy issue page's reference targets in one request, subject to its URL budget. The
 * heaviest page measured, on 2026-11-05, named 247 distinct references.
 */
export const REFERENCE_TARGETS_MAX = 256;

/**
 * Use one key for retries of one write intent and a new key for a new intent.
 * After KEY_COMMITTED, read what the write changed instead of sending it under a new key:
 * its commit may have succeeded even though its answer was lost.
 * A Define's 5xx while saving its initial record is stored; model work starts after its commit.
 */
export const IDEMPOTENCY_KEY_HEADER = "Idempotency-Key";

export const IDEMPOTENCY_REPLAYED_HEADER = "Idempotency-Replayed";

/** Retry under the same key, after Retry-After when present: this request was not run. */
export const IDEMPOTENCY_KEY_IN_FLIGHT = "KEY_IN_FLIGHT";

/** Treat the write as committed and read it again instead of issuing a second write. */
export const IDEMPOTENCY_KEY_COMMITTED = "KEY_COMMITTED";

/**
 * A replay without its original answer requires a fresh read of what the request wrote.
 * A request that wrote nothing may be sent again under a new key.
 */
export const IDEMPOTENCY_ANSWER_NOT_KEPT = "ANSWER_NOT_KEPT";

/**
 * Binds a page's write to the person who pressed it: another tab can change the cookie before
 * this tab learns that a different person signed in.
 */
export const DISPATCH_LOGIN_HEADER = "Dispatch-Login";

/** Drop pending writes pressed by the login that no longer matches the caller. */
export const DISPATCH_LOGIN_CHANGED = "LOGIN_CHANGED";

/**
 * A stored verdict, not an outage: use a new key to retry while the original key is retained,
 * since replay cannot write the handoff after a later settle.
 */
export const CHECK_STATES_UNSETTLED = "CHECK_STATES_UNSETTLED";

export const CARRY_SOURCE_HAS_NO_PASS = "CARRY_SOURCE_HAS_NO_PASS";
export const CARRY_SOURCE_NOT_IN_PULL_REQUEST = "CARRY_SOURCE_NOT_IN_PULL_REQUEST";
export const CHECK_CANNOT_BE_CARRIED = "CHECK_CANNOT_BE_CARRIED";

export const RESULT_CARRY_REASON_MAX = 300;

/**
 * Retry an unanswered keyed write under the same key so a lost answer cannot duplicate it.
 * The page classifies a Define's stored failure while saving its initial record as a refusal
 * before consulting this rule; its model starts only after that record commits.
 */
export function retriesUnderKey(status: number, code: string | undefined): boolean {
  if (status === 503 && code === CHECK_STATES_UNSETTLED) return false;
  return outage(status) || (status === 409 && code === IDEMPOTENCY_KEY_IN_FLIGHT);
}

/**
 * Read again what a replayed write changed when its original answer is unavailable.
 * A request that wrote nothing may be sent again under a new key.
 * Only a replay can lack its answer: any other 2xx is the resource itself, whatever `code` it holds.
 */
export function answerNotKept(status: number, replayed: boolean, body: unknown): boolean {
  return (
    replayed &&
    status >= 200 &&
    status < 300 &&
    typeof body === "object" &&
    body !== null &&
    Reflect.get(body, "code") === IDEMPOTENCY_ANSWER_NOT_KEPT
  );
}

export const IDEMPOTENCY_KEY_TTL_MS = 24 * 60 * 60 * 1000;

/**
 * Bounds the promise that retrying a delivery in the same mode will not deliver it twice.
 * A host without a durable delivery ledger forgets its received keys on restart, so a retry
 * can reach the agent again; even a ledger cannot cover a crash between handover and its write.
 * The dashboard cannot tell which hosts keep a ledger, so its retry advice names a restart for every
 * session. A restart is ordinary: `claude --resume` starts a new process on the same conversation.
 * A host also forgets keys after DELIVERY_DEDUPE_KEY_LIMIT later deliveries.
 * Do not offer a same-mode retry after the session reports an error: the stream still suppresses
 * its copy, so the session would receive nothing.
 * Changing mode creates a new key for a targeted message, but not for a comment mention.
 * A retry after this window can deliver again.
 * This bounds delivery retries, not keyed HTTP writes, whose retention is IDEMPOTENCY_KEY_TTL_MS.
 * GitHub permits redelivery of webhooks from the past three days, so a shorter deduplication
 * window would let a redelivery reach a host twice.
 */
export const DELIVERY_DUPLICATE_WINDOW_MS = 72 * 60 * 60 * 1000;

export const DELIVERY_DUPLICATE_WINDOW_HOURS = DELIVERY_DUPLICATE_WINDOW_MS / 3_600_000;

/**
 * A send with no receipt may already have reached the recipient, so, for a targeted message, another
 * mode can deliver it twice.
 * Compose retry advice at render time because its validity ends at DELIVERY_DUPLICATE_WINDOW_MS.
 */
export const RECEIPT_TIMEOUT_CAUSE =
  "The listener didn't answer within the send window; the message may already have been delivered.";

/** Settling by delete ends the attempt without telling whether the message already arrived. */
export const DELETED_POST_DELIVERY_ERROR = "ended by the post's delete";

/**
 * An unacknowledged publish may already be stored, so another send can deliver it twice.
 * Compose retry advice at render time, as for RECEIPT_TIMEOUT_CAUSE.
 */
export const STORE_UNCONFIRMED_CAUSE =
  "The listener sent the message but could not confirm it was stored; the message may already have been delivered.";

/**
 * An unconfirmed forward may already be stored, so sending again can reach the holder twice.
 * Compose retry advice at render time, as for RECEIPT_TIMEOUT_CAUSE.
 */
export const KEPT_FORWARD_UNCONFIRMED_CAUSE =
  "The Envoy listener kept this message for the role, and a forward to its holder was not confirmed before the listener dropped it; the message may already have been delivered.";

export const POSSIBLY_DELIVERED_CAUSES: readonly string[] = [
  RECEIPT_TIMEOUT_CAUSE,
  STORE_UNCONFIRMED_CAUSE,
  KEPT_FORWARD_UNCONFIRMED_CAUSE,
];

export const SEARCH_RESULT_KINDS = ["issue", "document", "comment", "ask", "message"] as const;

/**
 * Keep the keyword-only warning readable by released clients, which ignore unknown degradation
 * values and would otherwise show no warning when the meaning-search slots are busy.
 * When busy meaning search leaves no keyword hits, refuse with SEARCH_BUSY instead of an empty page,
 * unless the search names only comments or documents: the search has not established that nothing
 * matches.
 */
export const SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE = "embedder_unavailable";

export const SEARCH_DEGRADED_MEANING_TIMEOUT = "meaning_timeout";

export const SEARCH_DEGRADED_INDEXES_BUILDING = "indexes_building";

export const SEARCH_OPERATOR_PHRASE = "phrase";

export const SEARCH_OPERATOR_OR = "or";

export const SEARCH_OPERATOR_EXCLUDE = "exclude";

export const SEARCH_OPERATORS = [
  SEARCH_OPERATOR_PHRASE,
  SEARCH_OPERATOR_OR,
  SEARCH_OPERATOR_EXCLUDE,
] as const;

export const SEARCH_BROADENED_NOTICE =
  "No item met the phrase, -word or OR as written, so those conditions were dropped.";

/** Requests restricted to these members, `session` included, can use the older search route safely. */
export const SEARCH_MEMBERS_EVERY_BUILD_READS = [
  "q",
  "project",
  "limit",
  "offset",
  "session",
] as const;

/**
 * Send new search filters to the newer route, so that a server without that route refuses them
 * instead of silently returning rows that do not match. A server that has the route but predates
 * `kind` still drops `kind`.
 */
export function everyBuildReadsSearch(request: object): boolean {
  const read: readonly string[] = SEARCH_MEMBERS_EVERY_BUILD_READS;
  return Object.entries(request).every(
    ([member, value]) => value === undefined || read.includes(member)
  );
}

/** A 401 without this code may come from an authenticating proxy and proves no sign-out. */
export const AUTH_NO_IDENTITY = "NO_IDENTITY";

/** Enforce read-only admission before keyed replay so a saved answer cannot bypass the limit. */
export const DISPATCH_READ_ONLY_TOKEN = "READ_ONLY_TOKEN";

/** Enforce approve-only admission before keyed replay so a saved answer cannot bypass the limit. */
export const DISPATCH_APPROVE_ONLY_TOKEN = "APPROVE_ONLY_TOKEN";

/** Enforce delegation admission before keyed replay so a saved answer cannot bypass the limit. */
export const DISPATCH_DELEGATION_ONLY_TOKEN = "DELEGATION_ONLY_TOKEN";

/** Refuse an unsupported historical read rather than silently answering with present data. */
export const DISPATCH_AS_OF_TOKEN_NOT_SERVED = "AS_OF_TOKEN_NOT_SERVED";

/**
 * Refuse the schema-invalid tree before sync so an editor cannot normalize it and write it back.
 * Reconnect with a fresh document copy after repair or rebuild.
 * Dispatch's own close codes are in WebSocket's private range, 4000 to 4999, where Hocuspocus uses
 * 4401 and 4403.
 */
export const DOCUMENT_SCHEMA_CLOSE_CODE = 4409;

/**
 * A newer build may have written the unknown element during a rolling release.
 * Refuse it before sync so an editor cannot write the tree back without that element.
 * Pinned Hocuspocus 2.15 stops reconnecting only on 4401, 4403 and 1009, so it reconnects with
 * backoff on this code and a later attempt can reach a build that reads it.
 */
export const DOCUMENT_NEWER_CONTENT_CLOSE_CODE = 4425;

export const DOCUMENT_NEWER_CONTENT_CLOSE_REASON = "DOC_NEWER_CONTENT";

/**
 * The close waits for the frame in flight; `docs/site/src/content/docs/dispatch/server/processes.md`
 * explains the wait and a slow peer's abnormal close.
 * Hocuspocus reconnects on this code to have the page's admission judged again.
 * Use it for an earlier page after document deletion because that page destroys its editor on
 * DOCUMENT_DELETED_CLOSE_CODE and may still hold unsaved typing.
 */
export const DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE = 4412;

export const DOCUMENT_ADMISSION_REVOKED_CLOSE_REASON = "DOC_ADMISSION_REVOKED";

/** Supply more of the ID, or choose a candidate, before sending the request again. */
export const ID_AMBIGUOUS = "ID_AMBIGUOUS";

/** Reopen and resume subscriptions on this close instead of refreshing the page. */
export const LIVE_SOCKET_MAX_AGE_CLOSE = 4001;

/**
 * Keep a Kubernetes service account's namespace because different namespaces can each have a
 * default account; leave an unrecognized subject whole rather than guessing which part identifies it.
 */
export function serviceSubjectLabel(subject: string): string {
  const parts = subject.split(":");
  if (
    parts.length === 4 &&
    parts[0] === "system" &&
    parts[1] === "serviceaccount" &&
    parts[2] !== "" &&
    parts[3] !== ""
  ) {
    return `${parts[2]}/${parts[3]}`;
  }
  return subject;
}

/**
 * A missing route can come from the older build during a rollout, and v1 clients test this prefix
 * to tell a missing route from a missing resource.
 * No handler ran, so retrying the same request is safe for any method.
 */
export const NO_ROUTE_MESSAGE_PREFIX = "no route for ";

/** Jitter retries so clients spread their attempts, each of which can reach another process. */
export const NO_ROUTE_RETRY_DELAYS_MS: readonly number[] = [1_000, 2_000, 4_000];

export const NO_ROUTE_ROLLING_RELEASE_MESSAGE =
  "The Dispatch process that answered does not offer this action yet, because a new release of " +
  "Dispatch is in progress. Try again in one minute.";

/**
 * Inject the wait so tests need not sleep. Reject with the signal's reason on an abort, because a
 * retry loop makes another attempt when the wait resolves.
 */
export type Sleep = (ms: number, signal?: AbortSignal | null) => Promise<void>;

export const sleep: Sleep = (ms, signal) => {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  if (signal?.aborted) {
    reject(signal.reason);
    return promise;
  }
  const abort = () => {
    clearTimeout(timer);
    reject(signal?.reason);
  };
  const timer = setTimeout(() => {
    signal?.removeEventListener("abort", abort);
    resolve();
  }, ms);
  signal?.addEventListener("abort", abort, { once: true });
  return promise;
};

export function jitteredDelay(ms: number): number {
  return ms * (0.75 + Math.random() * 0.5);
}

/**
 * Retrying a missing route is safe for any method because no handler ran; another attempt can
 * reach the other build during a rollout.
 * The caller must send the same request on each attempt.
 */
export async function retryNoRoute<T>(
  attempt: () => Promise<T>,
  isNoRoute: (error: unknown) => boolean,
  options: {
    readonly exhausted: () => Error;
    readonly sleep?: Sleep;
    readonly signal?: AbortSignal | null;
  }
): Promise<T> {
  const wait = options.sleep ?? sleep;
  for (const delay of [...NO_ROUTE_RETRY_DELAYS_MS, undefined]) {
    try {
      return await attempt();
    } catch (error) {
      if (!isNoRoute(error)) throw error;
      if (delay === undefined) break;
    }
    await wait(jitteredDelay(delay), options.signal);
  }
  throw options.exhausted();
}

export const DISPATCH_EVENT_TYPES: readonly EventType[] = (
  Object.keys(EVENT_TYPE_MEMBERS) as EventType[]
).sort();

/**
 * Use Object.hasOwn: the registry inherits Object.prototype, so `in` would accept constructor
 * and toString as event types.
 */
export function isEventType(value: string): value is EventType {
  return Object.hasOwn(EVENT_TYPE_MEMBERS, value);
}

/** The known causes of an HTTP Stop refusal with code `AGENT_NO_ANSWER`. */
export const AGENT_INTERRUPT_NO_ANSWER_CAUSES = ["no_responder", "timeout", "unreadable"] as const;

/** Reads a known Stop no-answer cause without loading the response schema. */
export function readAgentInterruptNoAnswerCause(
  payload: unknown
): (typeof AGENT_INTERRUPT_NO_ANSWER_CAUSES)[number] | undefined {
  if (typeof payload !== "object" || payload === null || Array.isArray(payload)) return undefined;
  const response = payload as { code?: unknown; error?: unknown; cause?: unknown };
  if (response.code !== "AGENT_NO_ANSWER" || typeof response.error !== "string") return undefined;
  const responseCause = response.cause;
  for (const cause of AGENT_INTERRUPT_NO_ANSWER_CAUSES) {
    if (responseCause === cause) return cause;
  }
  return undefined;
}
