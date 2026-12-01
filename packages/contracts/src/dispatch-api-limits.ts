/**
 * Closed lists, caps, codes and header names of the Dispatch API: values the server enforces, the
 * clients refuse on, and `scripts/gen-go.ts` emits into Go, so each is one literal rather than a
 * server string and a client pattern that can drift apart. Other readers take some of them:
 * `packages/envoy-client` and `packages/pi-envoy`, and `dispatch-tools.ts`, which reads
 * `SPEC_CHECK_OBSERVED_MAX` and `SPEC_CHECK_RESULT_BOUND_MS`. The dashboard reads five of them:
 * `DASHBOARD_ENTRY_CHUNK_PATTERN`, `DISPATCH_ASKS_HEADER`, `DISPATCH_WEB_BUILD_HEADER`,
 * `LIVE_SOCKET_BUILD_RETIRED_CLOSE` and `LIVE_SOCKET_WEB_BUILD_PARAM`. The other constants the
 * dashboard reads are in `dispatch-api-constants.ts`. It also reads three helpers of a keyed
 * write's answer here: `pageRetriesUnderKey`, `statusChangeHasUnwritten` and
 * `unwrittenPartsText`. This module builds no schema either: it imports only types, the ones it
 * derives from that module's constants and the status change's answer, but for that module's
 * `retriesUnderKey`, which builds none. The dashboard takes a value of this module through its
 * own subpath, `@legion/contracts/dispatch-api-limits`, never through
 * `@legion/contracts/dispatch-api` or the package index: either would bring the area modules'
 * schemas with the value.
 */
import type { StatusChangeAnswer } from "./dispatch-api.generated";
import {
  type ASK_TURNS,
  type DELIVERY_CAPABILITIES,
  type IDEMPOTENCY_ANSWER_NOT_KEPT,
  type IDEMPOTENCY_KEY_COMMITTED,
  retriesUnderKey,
  type SEARCH_OPERATORS,
} from "./dispatch-api-constants";

export type AskTurn = (typeof ASK_TURNS)[number];

export type DeliveryCapability = (typeof DELIVERY_CAPABILITIES)[number];

export type MessageDeliveryMode = DeliveryCapability;

/**
 * The most bytes the entries of one `GET /api/v1/issues/{key}/handoffs/bodies` answer come to.
 * The route adds each entry's size as it is sent to a count: its body as a JSON string, each `<`,
 * `>` and `&` written as six bytes by Dispatch's encoder, and its `field_trees` where it carries
 * them. It answers no entry that would take the count past this, and names that id and every id
 * after it in `left`, for a later request. The first id asked is always answered, so a body made
 * mostly of escaped characters is the one answer that can pass it. Generated into Go as
 * `contracts.HandoffBodiesMaxBytes`, which the route enforces.
 */
export const HANDOFF_BODIES_MAX_BYTES = 1_048_576;

/** The longest `IDEMPOTENCY_KEY_HEADER` value, in characters. */
export const IDEMPOTENCY_KEY_MAX = 128;

/** A whole `IDEMPOTENCY_KEY_HEADER` value: letters, digits, `.`, `_`, `:` and `-`, from one to
 *  `IDEMPOTENCY_KEY_MAX` characters. Any other is `400 KEY_INVALID` (`IDEMPOTENCY_KEY_INVALID`). */
export const IDEMPOTENCY_KEY_PATTERN = new RegExp(`^[A-Za-z0-9._:-]{1,${IDEMPOTENCY_KEY_MAX}}$`);

/** The code of the `422` for a key already used for a different request (another method,
 *  route, path value or body); that request was not run. */
export const IDEMPOTENCY_KEY_REUSED = "KEY_REUSED";

/** The code of the `400` for an `IDEMPOTENCY_KEY_HEADER` that does not match
 *  `IDEMPOTENCY_KEY_PATTERN`, or is sent twice: named as `KEY_REUSED`, `KEY_IN_FLIGHT` and
 *  `KEY_COMMITTED` are. */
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

/**
 * The code of the `403` for a write by an access token the secrets broker issued that names a
 * session and a service but no person under the project scope `person`: a machine's token, and
 * the machine holding it has signed nobody in, so Dispatch has nobody to record the write under.
 * Its reads are unaffected. A job's token names a service and no person too, but under the
 * project scope `named` or `public`, and Dispatch takes its writes as that service rather than
 * refusing them; so does a token an exchange account entry naming no person minted, under the
 * project scope `named`, whose service is that account. The message names `agent-secrets
 * login`, the one command that makes the write possible, because whoever reads the refusal is
 * whoever must run it.
 */
export const DISPATCH_SIGN_IN_REQUIRED = "SIGN_IN_REQUIRED";

/**
 * The most characters (Unicode code points, Go's runes) of what a CI job observed that a result
 * of a spec check keeps (`POST /api/v1/projects/{key}/results`, `observed`). A text of this many
 * characters or fewer is kept whole. A longer text is kept as its first
 * `SPEC_CHECK_OBSERVED_START` characters, then `SPEC_CHECK_OBSERVED_CUT_NOTE`, then its last
 * `SPEC_CHECK_OBSERVED_END` characters, this many characters in all, so the stored text says
 * where it was cut. Dispatch cuts a longer text so, and `dispatch result --project` cuts it so
 * before it sends it, since a test's log can be larger than any request Dispatch takes.
 * Generated into Go as `contracts.SpecCheckObservedMax`.
 */
export const SPEC_CHECK_OBSERVED_MAX = 2000;

/** The line between the start and the end of an observed text cut to `SPEC_CHECK_OBSERVED_MAX`,
 *  which says that the middle was cut. Generated into Go as `contracts.SpecCheckObservedCutNote`. */
export const SPEC_CHECK_OBSERVED_CUT_NOTE = `\n[The middle of the text is cut here. A result keeps ${SPEC_CHECK_OBSERVED_MAX} characters of what the job observed: its start and its end.]\n`;

/** How many characters of its start a cut observed text keeps: the start names the test that
 *  ran. Generated into Go as `contracts.SpecCheckObservedStart`. */
export const SPEC_CHECK_OBSERVED_START = 500;

/** How many characters of its end a cut observed text keeps, the larger share, because a test's
 *  output says why it failed at its end (the message and the `--- FAIL` line): what
 *  `SPEC_CHECK_OBSERVED_MAX` leaves after the start and the note. Generated into Go as
 *  `contracts.SpecCheckObservedEnd`. */
export const SPEC_CHECK_OBSERVED_END =
  SPEC_CHECK_OBSERVED_MAX - SPEC_CHECK_OBSERVED_START - [...SPEC_CHECK_OBSERVED_CUT_NOTE].length;

/**
 * The one bound of a CI job's `dispatch result --project`, from the call's start: the command
 * ends every call it makes within it, answered or not (`ResultBound` in packages/envoy-client's
 * dispatch-commands/job-result.ts). Generated into Go as `contracts.SpecCheckResultBound`.
 */
export const SPEC_CHECK_RESULT_BOUND_MS = 60_000;

/** The codes of a repeat Dispatch gives no copy of its first answer for: `409 KEY_COMMITTED`, a
 *  write that landed, or a replayed 2xx reading `ANSWER_NOT_KEPT`. A client treats a write's as
 *  landed; a call that writes nothing (`IDEMPOTENCY_ANSWER_NOT_KEPT`) asks again. */
export type IdempotencyLandedCode =
  | typeof IDEMPOTENCY_KEY_COMMITTED
  | typeof IDEMPOTENCY_ANSWER_NOT_KEPT;

/** The code of the `503` for a write whose body was still arriving at the caller's write-request
 *  bound, 45 s after the request arrived: Dispatch cut the read, and nothing of the request ran.
 *  The caller sends the write again only over a faster link, or in smaller writes. */
export const DISPATCH_BODY_TOO_SLOW = "BODY_TOO_SLOW";

/**
 * Whether the page asks again under the same key after an attempt Dispatch answered with `status`
 * and `code`: `retriesUnderKey`, but for a `503 BODY_TOO_SLOW` (`DISPATCH_BODY_TOO_SLOW`), which
 * ends the page's write as Dispatch's refusal. The body was still arriving at the caller's
 * write-request bound, 45 s after the request arrived, so Dispatch cut the read and nothing of
 * the request ran, and the page has no deadline of its own, so it would send without end a body
 * that the same link sends no faster. The `dispatch` command retries that answer by
 * `retriesUnderKey`, since its call's own minute ends its retries.
 */
export function pageRetriesUnderKey(status: number, code: string | undefined): boolean {
  return retriesUnderKey(status, code) && !(status === 503 && code === DISPATCH_BODY_TOO_SLOW);
}

/** One part of a status change's finish that Dispatch left unwritten after a bound ended it. */
export type StatusChangeUnwrittenPart = NonNullable<StatusChangeAnswer["unwritten"]>[number];

/**
 * Whether a `POST /api/v1/issues/{key}/status-change` 2xx answer names any unwritten finish part,
 * so the client sends the same request once more under the same key (`repeatOnce` on the page,
 * `changeIssueStatus` in the CLI). Accepts `unknown` so a resumed write in the page's store can
 * pass its answer straight through without a cast.
 */
export function statusChangeHasUnwritten(answer: unknown): boolean {
  if (typeof answer !== "object" || answer === null) return false;
  const unwritten: unknown = Reflect.get(answer, "unwritten");
  return Array.isArray(unwritten) && unwritten.length > 0;
}

/**
 * Plain-words list of the parts of `key`'s status-change finish that Dispatch did not write,
 * joined with `" or "` to follow `"Dispatch did not "`, or `undefined` when `parts` is empty or
 * omitted. Both parts stay named so the person knows which part was not written.
 */
export function unwrittenPartsText(
  key: string,
  parts: readonly StatusChangeUnwrittenPart[] | undefined
): string | undefined {
  if (parts === undefined || parts.length === 0) return undefined;
  const descriptions: string[] = [];
  if (parts.includes("comment")) {
    descriptions.push(`post its comment on ${key} that lists the issues the change moved`);
  }
  if (parts.includes("recovery_mark")) {
    descriptions.push("record that the change finished");
  }
  return descriptions.join(" or ");
}

/** How long a key's first request holds the key: a repeat within this is
 *  `409 IDEMPOTENCY_KEY_IN_FLIGHT`. One after it, the first one's process presumed dead, is
 *  answered `409 IDEMPOTENCY_KEY_COMMITTED` when that first run's write committed, is answered
 *  from the record on the five routes that keep one (`IDEMPOTENCY_KEY_HEADER`), and otherwise
 *  takes the key over and runs the request again. 60 seconds. */
export const IDEMPOTENCY_LEASE_MS = 60 * 1000;

/**
 * The words that open the Envoy listener's refusal of a session it will not answer for, one it
 * holds no record of or whose record is past the gone horizon: its `404` to a send and to
 * `GET /v1/registry/<id>` reads `no live session <id>`, and may say more after the id
 * (`noLiveSession` in packages/envoy/cmd/listener/api.go). Dispatch writes the same words for
 * such a session itself: with the id after them when its own resolution finds the session absent
 * or gone (`resolveDeliveryTarget` in packages/envoy/internal/dispatch/api/envoy_resolve.go), and
 * bare for a delivery that names no session to send to (`sendResolvedDelivery` in
 * comment_delivery.go) and for a broadcast recipient it leaves out (`resolveBroadcastTargets` in
 * broadcasts.go).
 *
 * Dispatch reads them back: an attempt whose failure opens with them and a space pins no session
 * (`resolvedMention` in comment_delivery.go), and a failure that opens with them is one a listener
 * take-over gives, which the sender tries again (`retryableDeliveryFailure` in envoy_resolve.go).
 * The comment-delivery report classes a mention that failed with them `session-not-live`
 * (`mentionErrorClass` in scripts/dispatch/comment-delivery), and the dashboard prints them as
 * they came. Generated into Go as `contracts.NoLiveSession`, so the listener's refusal, Dispatch's
 * own failures and every reader of either are one literal. A listener and a Dispatch of different
 * releases read each other's refusals, so the words themselves do not change.
 *
 * It is not `no live session holds the role`, the Legion daemon's role refusal
 * (`notify.ErrNoHolder`).
 */
export const NO_LIVE_SESSION = "no live session";

export type SearchOperator = (typeof SEARCH_OPERATORS)[number];

/** What a `SessionAnswer` is to the session Dispatch delivered it to, one snake_case wire value per
 *  relation, each spelling the phrase a reader prints. A session owns an ask when it asked it or
 *  follows it, and only an owner reads `answered_your_ask`, `declined_your_ask` or
 *  `replied_on_your_ask`. In order: a person answered the session's ask; answered an ask the
 *  session does not own, which reached it for another reason (the issue's route or its claim);
 *  declined to answer the session's ask; declined to answer an ask the session does not own;
 *  replied in the thread of the session's ask; replied in a comment thread it wrote in; commented
 *  on a document it wrote; commented on an issue that reaches it (its route, its claim, or a
 *  credit on its primary document); mentioned it; sent it a message (direct, on an issue, or a
 *  broadcast's copy); or replied to its message. A reply in the thread of an ask the session does
 *  not own carries the relation of the reason that delivered it. A decline is the item of the
 *  kind `declined`, whose `text` is the person's own note; on `declined_your_ask` alone,
 *  `dispatch_words` is what Dispatch wrote beside it for the asking agent, so a reader draws the
 *  two apart. Mirrored in Go as the `model.SessionAnswerRelation*` constants, in this order. */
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

/**
 * The code of the `400` for an `as_of` that a route cannot answer. A route that holds no history
 * answers only the present, and it refuses every `as_of` with this code. A route that answers
 * `as_of` refuses with this code a filter parameter that it cannot evaluate at that time. The
 * message names that parameter.
 */
export const DISPATCH_AS_OF_NOT_SERVED = "AS_OF_NOT_SERVED";

/**
 * The code of the `400` for an `as_of` that Dispatch cannot read: a value that is not an RFC 3339
 * time, a time later than the server's present time, or an `as_of` that the request sends more
 * than once.
 */
export const DISPATCH_INVALID_AS_OF = "INVALID_AS_OF";

/**
 * The code of the `409` for a search at a past time that the fill of the keyword table has not
 * reached. That table holds each past version of the text of issues, comments, messages and asks.
 * Where the fill has reached a time, the message and `DISPATCH_AS_OF_FILLED_THROUGH_HEADER` name
 * that time. Where the fill has reached no time yet, the message says so and the answer has no
 * such header.
 */
export const DISPATCH_AS_OF_SEARCH_NOT_FILLED = "AS_OF_SEARCH_NOT_FILLED";

/**
 * The response header on every answer that Dispatch gives as of a past time (the cut). Dispatch
 * gives such an answer for an `as_of` in the request and for a token that carries a cut. The
 * value is the cut in RFC 3339, with six fractional digits, in UTC: `2026-11-19T22:06:00.000000Z`.
 * A server older than `as_of` ignores the parameter and sends no such header. So when a request
 * sends `as_of` and its answer has no such header, the answer is not an answer as of that time.
 */
export const DISPATCH_AS_OF_HEADER = "Dispatch-As-Of";

/**
 * The response header that names each member that a past-time answer omits because the records
 * at the cut (`DISPATCH_AS_OF_HEADER`) cannot give it. The value is a comma-separated list of
 * RFC 6901 JSON Pointers into the answer's body, such as `/route_status`. A pointer segment `*`
 * stands for every member of an array. Dispatch omits such a member and never writes it as
 * `null`, because `null` already means "none". `parseAsOfAbsent` reads the value.
 */
export const DISPATCH_AS_OF_ABSENT_HEADER = "Dispatch-As-Of-Absent";

/**
 * The response header on a `409 AS_OF_SEARCH_NOT_FILLED` (`DISPATCH_AS_OF_SEARCH_NOT_FILLED`) when
 * the fill of the keyword table has reached a time. The value is that time, in RFC 3339. A search
 * at that time or at an earlier time does not get that refusal. When the fill has reached no time
 * yet, the refusal has no such header.
 */
export const DISPATCH_AS_OF_FILLED_THROUGH_HEADER = "Dispatch-As-Of-Filled-Through";

/**
 * The JSON Pointers that a `DISPATCH_AS_OF_ABSENT_HEADER` value names, in the order of the header.
 * It splits the value at each comma, trims each part and removes each empty part. A missing or
 * empty header names no pointer.
 */
export function parseAsOfAbsent(header: string | null | undefined): string[] {
  return (header ?? "")
    .split(",")
    .map((pointer) => pointer.trim())
    .filter((pointer) => pointer !== "");
}

/** The reason the document websocket closes with `DOCUMENT_SCHEMA_CLOSE_CODE`: the code reads of
 *  that document answer (`409 DOC_SCHEMA`). Generated into Go as
 *  `contracts.DocumentSchemaCloseReason`. */
export const DOCUMENT_SCHEMA_CLOSE_REASON = "DOC_SCHEMA";

/** The youngest age at which Dispatch ends a live socket: 30 minutes. */
export const LIVE_SOCKET_MIN_AGE_MS = 1_800_000;
/** The age before which Dispatch ends every live socket: 60 minutes. */
export const LIVE_SOCKET_MAX_AGE_MS = 3_600_000;
/** The most subscriptions one live socket holds at once; a subscribe past it is refused with a
 *  `TOO_MANY_SUBSCRIPTIONS` error frame. */
export const LIVE_SOCKET_MAX_SUBSCRIPTIONS = 64;
/** The close code Dispatch ends a live socket with at once when the socket's page is of a retired
 *  build (`LIVE_SOCKET_WEB_BUILD_PARAM`): the live server processes serve one other dashboard build,
 *  which first started more than an hour ago, and no process of any other build has served within
 *  the hour, so the hour counts from when the fleet last served two builds, however a rollout,
 *  rollback or undone rollout ended. Dispatch accepts the upgrade first, so the page reads the
 *  code; the page stops reconnecting and offers Reload, or reloads at once while it is hidden and
 *  holds nothing the reader could lose. Generated into Go as
 *  `contracts.LiveSocketBuildRetiredClose`. */
export const LIVE_SOCKET_BUILD_RETIRED_CLOSE = 4002;
/** The path of a dashboard build's entry chunk, the one script its `index.html` loads under
 *  `/assets/index-*`: what `dashboard_builds.entry` records, what `GET /api/v1/dashboard/builds`
 *  names a build by, and the value a page names its build by. Generated into Go as
 *  `contracts.DashboardEntryChunkPattern`. */
export const DASHBOARD_ENTRY_CHUNK_PATTERN = /^\/assets\/index-[^/]+\.js$/;
/** The request header a dashboard page puts on every request it makes: its build, the entry chunk
 *  its page names (`DASHBOARD_ENTRY_CHUNK_PATTERN`), or Vite's build id where the page names none.
 *  Dispatch writes it on the request's log line as `web_build` and grants nothing by it. Generated
 *  into Go as `contracts.DispatchWebBuildHeader`. */
export const DISPATCH_WEB_BUILD_HEADER = "Dispatch-Web-Build";
/** The query parameter a page's `GET /ws/live` names its build in, the value
 *  `DISPATCH_WEB_BUILD_HEADER` carries, since a browser sets no header on a websocket. Generated
 *  into Go as `contracts.LiveSocketWebBuildParam`. */
export const LIVE_SOCKET_WEB_BUILD_PARAM = "web_build";

/**
 * The subject Dispatch announces its server fleet's build on, directly on the bus rather than
 * through the outbox (it is no issue's, document's or project's event), as an Envoy envelope with
 * `source` `dispatch` whose payload is `DispatchServerStartedPayload`. One envelope each time the
 * commit every live Dispatch server process serves changes: a rolling update is announced once its
 * last process of the build before has gone, a restart on the announced build is not announced, and
 * a rollback to an earlier build is announced again. Its event id, source event id and dedupe key
 * are `dispatch-server-started-<commit>-<seq>`, `seq` being the announcement's own number. Mirrored
 * by `startup.Subject` in `packages/envoy/internal/dispatch/startup`. The Legion daemon's intake
 * matches no subject to it: an envelope on it is no fact.
 */
export const DISPATCH_SERVER_STARTED_SUBJECT = "notifications.dispatch.server.started";
