import type {
  ASK_TURNS,
  DELIVERY_CAPABILITIES,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  SEARCH_OPERATORS,
} from "./dispatch-api-constants";

export const GITHUB_SNIPPET_REPOSITORY_ID_HEADER = "X-Dispatch-Snippet-Repository-ID";

export const GITHUB_SNIPPET_VALIDITY_MS_HEADER = "X-Dispatch-Snippet-Validity-Ms";

export interface GitHubSnippetMetadata {
  readonly repositoryId: string;
  readonly deadline: number;
}

export function readGitHubSnippetMetadata(
  headers: Pick<Headers, "get">,
  startedAt: number,
  now: number = Date.now()
): GitHubSnippetMetadata | null {
  const repositoryId = headers.get(GITHUB_SNIPPET_REPOSITORY_ID_HEADER);
  const validity = headers.get(GITHUB_SNIPPET_VALIDITY_MS_HEADER);
  if (
    repositoryId === null ||
    !/^[1-9][0-9]*$/.test(repositoryId) ||
    validity === null ||
    !/^[0-9]+$/.test(validity)
  )
    return null;
  const milliseconds = Number(validity);
  const deadline = startedAt + milliseconds;
  if (
    !Number.isSafeInteger(milliseconds) ||
    milliseconds <= 0 ||
    !Number.isSafeInteger(startedAt) ||
    !Number.isSafeInteger(deadline) ||
    !Number.isFinite(now) ||
    now >= deadline
  )
    return null;
  return { repositoryId, deadline };
}

export const DISPATCH_TIMING_HEADER = "Dispatch-Timing";

export const DISPATCH_TIMING_ID_HEADER = "Dispatch-Timing-Id";

export const DISPATCH_TIMING_GET_ROUTES = {
  ask: "/api/v1/asks/{id}",
  comment: "/api/v1/comments/{id}",
  issueComments: "/api/v1/issues/{key}/comments",
  issueMessages: "/api/v1/issues/{key}/messages",
  artifactComments: "/api/v1/artifacts/{id}/comments",
  live: "/api/v1/agents/{session_id}/messages",
} as const;

export const DISPATCH_TIMING_POST_ROUTES = {
  live: DISPATCH_TIMING_GET_ROUTES.live,
  askAnswer: "/api/v1/asks/{id}/answer",
  issueComments: DISPATCH_TIMING_GET_ROUTES.issueComments,
} as const;

export type AskTurn = (typeof ASK_TURNS)[number];

export type DeliveryCapability = (typeof DELIVERY_CAPABILITIES)[number];

export type MessageDeliveryMode = DeliveryCapability;

export const HANDOFF_BODIES_MAX_IDS = 20;

export const HANDOFF_BODIES_MAX_BYTES = 1_048_576;

export const DELIVERY_ACCEPT_WINDOW_MS = 60 * 1000;

/**
 * How long a repeated delivery is recognised, in milliseconds: the window behind the dashboard's
 * promise that a same-mode Retry "won't deliver it twice". This comment is where that promise is
 * stated; every other place that relies on it points here.
 *
 * Dispatch keys a targeted message's send by message and mode (`<message>:<mode>`) and a comment
 * mention's by comment, target and the mode the comment recorded on that mention
 * (`<comment>:<target>:<the mention's mode>`, whatever mode each attempt went in), the same for
 * every attempt, and the listener makes that key, scoped to the recipient
 * (`agent.<session>.<key>`), the envelope's `dedupe_key`. A Retry of a send that already landed -
 * in the same mode, or in any mode at all for a mention - therefore repeats that frame's dedupe
 * key, and only that: the listener mints a new
 * `event_id` for every send. Two things recognise the repeat inside this window. The notification
 * stream recognises a repeat of every send or publish that names its `idempotency_key` on the
 * listener's routes, whatever the key's form, and of every key that names its event
 * (`dedupeKeyNamesItsEvent` in `envelope.ts`, which every Dispatch key does). Each host recognises
 * only a key that names its event. A recipient is protected by whichever of them sits between it
 * and the bus:
 *
 * - The notification stream stores such a frame under a MsgId of its dedupe key and topic, so it
 *   keeps one copy and answers the repeat as a duplicate, which the attempt records as
 *   `duplicate`. Every session is reached from that stored copy — by the relay of its own
 *   consumer, or by the listener's push to its serve port — so the stream's check sits between
 *   the bus and each of them.
 * - Each host hands its agent at most one frame per such key inside this window, through
 *   `createDeliveryDedupe` in `@legion/envoy-client/delivery`, which catches a repeat the
 *   stream's own window no longer holds. A frame the host answered with an error instead (a BTW
 *   whose side turn failed) was never handed over, so the host releases its key and a same-mode
 *   re-send of it reaches the agent.
 *
 * It fails in three places. A host's `createDeliveryDedupe` holds its keys in memory, so a host
 * that keeps nothing else and restarts after the first frame landed has forgotten it, and a Retry
 * reaches that agent a second time; that is ordinary, not rare: `claude --resume` starts a new
 * channel process on the same conversation, and a Sandbox pod resumes its session in a new
 * process. pi-envoy and claude-envoy, from the releases that carry
 * `@legion/envoy-client/delivery-ledger`, also keep a ledger of the frames their session was handed (pi-envoy in the session's
 * transcript, claude-envoy in a file per session id) and drop a repeat it holds after a restart,
 * for 72 hours and up to 20,000 frames; only a crash between the hand-over and the ledger write
 * still lets that Retry through. Older plugins still forget, and the dashboard cannot tell which
 * one a session runs. The stream stores a re-send of an attempt the session answered with an
 * error no more than any other repeat, so a session the listener pushes to never receives it, and
 * its attempt reads as a duplicate. The dashboard therefore offers no same-mode Retry for such an
 * attempt and points at a mode change, which is a new key for a targeted message - a comment
 * mention's mode change repeats the mention's one key, so it delivers nothing once an attempt of
 * that mention reached the session; sending that Retry under a new key is
 * LEGION-431. And a host keeps at most `DELIVERY_DEDUPE_KEY_LIMIT` keys, forgetting the oldest
 * past it, so a re-send of a key it was handed before that many later ones reaches the agent
 * again. The limit is two and a half times what the whole stream stored in
 * one window when it was set, so a host reaches it only once traffic grows past that or a
 * producer floods a topic it follows.
 *
 * Past the window neither remembers the key, and a same-mode retry is a second delivery. A repeat
 * under a key of the caller's own form is recognised by the stream alone, so after this window it
 * is stored and delivered again. The dashboard makes the promise only inside the window, and names
 * the restart (`packages/dispatch/web/src/features/conversation/delivery.ts`).
 * `scripts/gen-go.ts` emits this as `contracts.DeliveryDuplicateWindow`, which `bus/stream.go`
 * uses for both the stream's duplicate window and its retention.
 *
 * It also bounds webhook redelivery dedupe: a GitHub or Slack envelope is stored under a MsgId
 * of its delivery id, and GitHub redelivers deliveries up to three days old, so a window shorter
 * than that lets a GitHub redelivery be stored, and handed to a host, twice.
 *
 * This window bounds a *delivery* retry, not a repeated *write*: a write's `Idempotency-Key`
 * (`IDEMPOTENCY_KEY_HEADER`) is recognised for `IDEMPOTENCY_KEY_TTL_MS`, however late within
 * that the repeat arrives.
 */
export const DELIVERY_DUPLICATE_WINDOW_MS = 72 * 60 * 60 * 1000;

export const DELIVERY_DUPLICATE_WINDOW_HOURS = DELIVERY_DUPLICATE_WINDOW_MS / 3_600_000;

export const KEPT_ROLE_WINDOW_MAX_MS = 3 * 60 * 60 * 1000;

export const RELAY_ATTEMPTS_BEFORE_FAILED = 3;

export const TAKEN_TOOL_NAMES_MAX = 64;
export const TAKEN_TOOL_NAME_MAX_BYTES = 200;

export const MINUTES_ATTRIBUTE_MAX = 10_000;

export const IDEMPOTENCY_KEY_MAX = 128;

export const IDEMPOTENCY_KEY_PATTERN = new RegExp(`^[A-Za-z0-9._:-]{1,${IDEMPOTENCY_KEY_MAX}}$`);

export const IDEMPOTENCY_KEY_REUSED = "KEY_REUSED";

export const IDEMPOTENCY_KEY_INVALID = "KEY_INVALID";

/**
 * The request header a reader of the text routes (`GET /api/v1/artifacts/{id}/text` and its issue
 * and project slug forms) sends, as `Dispatch-Asks: 1`, to say that it reads their `asks` member.
 * Dispatch then serves markdown with none of an ask block's eight server-owned attributes, which
 * the reader can upload back unchanged. A request without it, as every reader of a release before
 * the header sends, is served the form kept for one release: each ask block keeps its state, its
 * answerer, its time and a copy's provenance on its opening line, and holds no answer's words.
 * Both forms answer the same token. The reads that send it are packages/envoy-client's
 * `DispatchClient.docRead` of a live text and `docReadWithBlocks`, which `dispatch doc-read`,
 * `dispatch request-approval` and the document targets read through, and the page's reads of the
 * text routes. `dispatch api` sends a GET of those routes as its caller writes it, a path and no
 * header, so it is served the kept form.
 */
export const DISPATCH_ASKS_HEADER = "Dispatch-Asks";

export const DISPATCH_DOCUMENT_RETIRED_HEADER = "Dispatch-Document-Retired";

export const DISPATCH_DOCUMENT_RETIRED_VALUE = "?1";

export const DISPATCH_SIGN_IN_REQUIRED = "SIGN_IN_REQUIRED";

export const SPEC_CHECK_OBSERVED_MAX = 2000;

export const SPEC_CHECK_OBSERVED_CUT_NOTE = `\n[The middle of the text is cut here. A result keeps ${SPEC_CHECK_OBSERVED_MAX} characters of what the job observed: its start and its end.]\n`;

export const SPEC_CHECK_OBSERVED_START = 500;

export const SPEC_CHECK_OBSERVED_END =
  SPEC_CHECK_OBSERVED_MAX - SPEC_CHECK_OBSERVED_START - [...SPEC_CHECK_OBSERVED_CUT_NOTE].length;

export const SPEC_CHECK_RESULT_BOUND_MS = 60_000;

export const SESSION_WRITES_SINCE_HUMAN_MAX = 100;

export type IdempotencyLandedCode =
  | typeof IDEMPOTENCY_KEY_COMMITTED
  | typeof IDEMPOTENCY_ANSWER_NOT_KEPT;

export const IDEMPOTENCY_LEASE_MS = 60 * 1000;

export const IDEMPOTENCY_RUN_LIMIT_MS = 10 * 60 * 1000;

export const NO_LIVE_SESSION = "no live session";

export type SearchOperator = (typeof SEARCH_OPERATORS)[number];

export const SESSION_ANSWER_RELATIONS = [
  "answered_your_ask",
  "answered_an_ask",
  "declined_your_ask",
  "declined_an_ask",
  "replied_on_your_ask",
  "replied_in_a_comment_thread",
  "commented_on_a_document",
  "commented_on_an_issue",
  "mentioned_you",
  "sent_you_a_message",
  "replied_to_your_message",
] as const;

export type SessionAnswerRelation = (typeof SESSION_ANSWER_RELATIONS)[number];

export const DISPATCH_AS_OF_NOT_SERVED = "AS_OF_NOT_SERVED";

export const DISPATCH_INVALID_AS_OF = "INVALID_AS_OF";

export const DISPATCH_AS_OF_SEARCH_NOT_FILLED = "AS_OF_SEARCH_NOT_FILLED";

export const DISPATCH_AS_OF_HEADER = "Dispatch-As-Of";

export const DISPATCH_AS_OF_ABSENT_HEADER = "Dispatch-As-Of-Absent";

export const DISPATCH_AS_OF_FILLED_THROUGH_HEADER = "Dispatch-As-Of-Filled-Through";

export function parseAsOfAbsent(header: string | null | undefined): string[] {
  return (header ?? "")
    .split(",")
    .map((pointer) => pointer.trim())
    .filter((pointer) => pointer !== "");
}

export const DOCUMENT_SCHEMA_CLOSE_REASON = "DOC_SCHEMA";

export const DOCUMENT_REBUILT_CLOSE_REASON = "the document was rebuilt after this page loaded it";

export const DOCUMENT_DELETED_CLOSE_CODE = 4410;

export const DOCUMENT_DELETED_CLOSE_REASON = "DOC_DELETED_SINCE_OPENED";

export const DOCUMENT_TOO_LARGE_CLOSE_CODE = 4413;

export const DOCUMENT_TOO_LARGE_CLOSE_REASON = "DOC_TOO_LARGE";

export const DOCUMENT_TOO_TANGLED_CLOSE_REASON = "DOC_TOO_TANGLED";

export const DOCUMENT_NEEDS_REBUILD_CLOSE_REASON = "DOC_NEEDS_REBUILD";

export const DOCUMENT_UPDATE_REFUSED_CLOSE_REASON = "DOC_UPDATE_REFUSED";

export const DOCUMENT_CLIENT_ID_REFUSED_CLOSE_REASON = "DOC_CLIENT_ID_REFUSED";

export const DOCUMENT_CLIENT_ID_PARAMETER = "client_id";

export const DOCUMENT_CLIENT_ID_MESSAGE_PREFIX = "dispatch.client_id:";

export const DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX = "dispatch.update_refused:";

export const DOCUMENT_BUSY_CLOSE_CODE = 4503;

export const DOCUMENT_BUSY_CLOSE_REASON = "DOC_BUSY";

export const LIVE_SOCKET_MIN_AGE_MS = 1_800_000;
export const LIVE_SOCKET_MAX_AGE_MS = 3_600_000;
export const LIVE_SOCKET_MAX_SUBSCRIPTIONS = 64;
export const LIVE_SOCKET_BUILD_RETIRED_CLOSE = 4002;
export const DASHBOARD_ENTRY_CHUNK_PATTERN = /^\/assets\/index-[^/]+\.js$/;
export const DISPATCH_WEB_BUILD_HEADER = "Dispatch-Web-Build";
export const LIVE_SOCKET_WEB_BUILD_PARAM = "web_build";

export const DISPATCH_MESSAGE_SOURCE_HEADER = "Dispatch-Message-Source";

export const DISPATCH_LIVE_VIEW_MESSAGE_SOURCE = "live-view";

export const DISPATCH_UPLOAD_SOURCE_FIELD = "upload_source";

export const DISPATCH_FILE_PICKER_UPLOAD_SOURCE = "file-picker";

export const DISPATCH_AGENT_HISTORY_PROBE_HEADER = "X-Dispatch-Agent-History-Probe";

export const DISPATCH_SERVER_STARTED_SUBJECT = "notifications.dispatch.server.started";
