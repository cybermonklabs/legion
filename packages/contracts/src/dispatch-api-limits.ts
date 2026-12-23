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

/**
 * The close code the document websocket (`/ws/doc/{room}`) closes a connection of a page with the
 * `document-delete` capability with when the connection is not of the document its page read: the
 * count of deletes it carries is lower than the document's own (`artifact_deletions.delete_count`),
 * so the document was deleted after the page read it, or the room it joined holds another document
 * than the one that read answered, because the room was loaded before a delete the document has
 * had since or has dropped an update. What the page holds of the document, and what it typed
 * since, is not the document's to store. The page reads the count from the answer to its read of
 * the document's text (`ArtifactText.delete_count`) and puts it on the socket's URL as
 * `delete_count`; a page that carries none is held to count 0. The server closes with this code in
 * place of any sync when a socket's admission finds the count lower; before any answer to the
 * socket's token when the count the token step reads again is not the one the admission held the
 * socket to, or the document has been deleted since; and where a delete closes the room the socket
 * joined. An earlier page, one without the capability, destroys its editor on this code, so it is
 * never closed with it: its upgrade is refused `409 EARLIER_PAGE_REFUSED` at a count above 0, and
 * its token step and a delete's close give it `DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE`. The
 * dashboard reads this code as "this document was deleted since you opened it": it stops the
 * provider, drops its copy of the document, and reads the document again, so the connection that
 * follows carries the count of that read and sweeps the edits its browser kept at a lower count.
 * The pinned `@hocuspocus/provider` (2.15) stops reconnecting only on 4401, 4403 and 1009
 */
export const DOCUMENT_DELETED_CLOSE_CODE = 4410;

export const DOCUMENT_DELETED_CLOSE_REASON = "DOC_DELETED_SINCE_OPENED";

/**
 * The code of the `503` a write answers whose transaction the bound of one server transaction (5 s)
 * stopped before its commit: the transaction rolled back, nothing was written, and sending the
 * write again is safe. It is Dispatch's verdict, though its keyed layer keeps it under no key, so a
 * keyed write asks again under its key. Go's `apicode.TransactionTimeout`.
 */
export const TRANSACTION_TIMEOUT = "TRANSACTION_TIMEOUT";

/**
 * The code of the `503` a write answers whose bound of one server transaction ended while its
 * commit ran: Postgres may have written it all, so its outcome is unknown, and a read shows whether
 * it was applied. Every route that answers it makes no second change when the same write is sent
 * again, so sending it again is safe. Go's `apicode.TransactionOutcomeUnknown`.
 */
export const TRANSACTION_OUTCOME_UNKNOWN = "TRANSACTION_OUTCOME_UNKNOWN";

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
/** The request header a page puts on every request it makes, beside `DISPATCH_WEB_BUILD_HEADER`:
 *  what its code can do, as tokens separated by commas, each trimmed of spaces and matched exactly,
 *  where every value of a repeated header counts. A page that names its build and not
 *  `WEB_CAPABILITY_DOCUMENT_DELETE` is an earlier page, which Dispatch answers in the forms that
 *  keep its saved rows. It grants no authority. Generated into Go as
 *  `contracts.DispatchWebCapabilitiesHeader`. */
export const DISPATCH_WEB_CAPABILITIES_HEADER = "Dispatch-Web-Capabilities";
/** The query parameter a page's document socket names its capabilities in, the value
 *  `DISPATCH_WEB_CAPABILITIES_HEADER` carries, since a browser sets no header on a websocket.
 *  Generated into Go as `contracts.WebCapabilitiesParam`. */
export const WEB_CAPABILITIES_PARAM = "web_capabilities";
/** The capability of a page that keeps what was typed through a document's delete and restore: it
 *  saves its input before it tears its editor down, and draws a deleted document and its restore.
 *  Generated into Go as `contracts.WebCapabilityDocumentDelete`. */
export const WEB_CAPABILITY_DOCUMENT_DELETE = "document-delete";

export const DISPATCH_MESSAGE_SOURCE_HEADER = "Dispatch-Message-Source";

export const DISPATCH_LIVE_VIEW_MESSAGE_SOURCE = "live-view";

export const DISPATCH_UPLOAD_SOURCE_FIELD = "upload_source";

export const DISPATCH_FILE_PICKER_UPLOAD_SOURCE = "file-picker";

export const DISPATCH_AGENT_HISTORY_PROBE_HEADER = "X-Dispatch-Agent-History-Probe";

export const DISPATCH_SERVER_STARTED_SUBJECT = "notifications.dispatch.server.started";
