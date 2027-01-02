import { oneForm, RecordReader, requestId } from "./envoy-native-record-reader";
import {
  answerText,
  count,
  isWord,
  list,
  messageContentText,
  messageId,
  milliseconds,
  present,
  readAnswer,
  readMessageContent,
  readTopicReason,
  type SessionCallAnswer,
  type SessionMessageContent,
  type SessionTopicRefusalReason,
  storeId,
  textsText,
  topicReasonText,
  word,
  words,
} from "./envoy-native-session-call";
import { SESSION_REFUSE_NEWER_FORMAT } from "./envoy-native-session-mail";
import {
  decodeSessionReadOneRequest,
  encodeSessionReadOneRequest,
  type SessionReadOneRequest,
  type SessionStoredMessage,
} from "./envoy-native-session-read";
import { checked, number, objectText, quoted } from "./envoy-native-text";

/**
 * The form of the call `read` by which a session reads stored messages of a topic that it need not follow. Its other
 * form, for one message, is in `envoy-native-session-read.ts`, and `decodeSessionReadRequest` takes both. The Go twin is
 * `session_read_page.go` of `packages/envoy/listenerwire/native`, and both run
 * `fixtures/envoy-native/session-read.json`. Every number here counts in the log of all messages, and compares only
 * under one `log_id`.
 *
 * A page has at most this many messages, and `SESSION_READ_DEFAULT_LIMIT` where its request names no `limit`.
 */
export const SESSION_READ_MAX_LIMIT = 100;
export const SESSION_READ_DEFAULT_LIMIT = 50;
/** What a page's request is answered with. A decoder refuses another word, since no page can stand for it. */
export const SESSION_READ_PAGE_STATUSES = ["page", "refused", "other_log"] as const;
/**
 * Why the text of a CI event is not in a page. The store of these events has it no more, it does not fit into an
 * answer, or it did not come in time: that store gave no answer, or another page was reading from it. A later release
 * can have more words.
 */
export const SESSION_READ_CI_EVENTS = ["ended", "too_large", "unavailable"] as const;

/** A number of the log `log_id`. */
export interface SessionLogPlace {
  readonly log_id: string;
  readonly log_seq: bigint;
}

/**
 * Asks for stored messages of `topic`, in stored order: those behind `after`, those since the time `since` in
 * milliseconds, or with neither those from the oldest one that still stands. A topic is any text here: the service
 * judges it and answers a wrong one with `refused`. A decoder gives `limit` always. Only messages that the page gives
 * or names count toward it; a hidden or forged message takes no place.
 */
export interface SessionReadPageRequest {
  readonly request_id: string;
  readonly topic: string;
  readonly after?: SessionLogPlace;
  readonly since?: number;
  readonly limit: number;
}

export type SessionReadRequest = SessionReadPageRequest | SessionReadOneRequest;

/** What names a stored message, whatever its kind. Its number counts in the log that the page names. */
export type SessionStoredMessageId = Pick<SessionStoredMessage, "log_seq" | "message_id">;

/**
 * A message of a page, whose text a `too_large` one does not hold whole. The log has only a reference to a CI event, and
 * `body` is the event itself. Where its text cannot be had, `body` is the reference (`decodeCiReference`), and
 * `ci_event` has a word of `SESSION_READ_CI_EVENTS` or of a later release, which a session counts as `ended`.
 */
export interface SessionPageMessage extends SessionStoredMessageId, SessionMessageContent {
  readonly kind: "message" | "too_large";
  readonly ci_event?: string;
}

/** A message whose kind, `word`, comes from a later release. */
export interface SessionNewerMessage extends SessionStoredMessageId {
  readonly kind: typeof SESSION_REFUSE_NEWER_FORMAT;
  readonly word: string;
}

/** A message that could be named and not read, and why. `word` is its kind where that could be read. */
export interface SessionUnreadableMessage extends SessionStoredMessageId {
  readonly kind: "unreadable";
  readonly word?: string;
  readonly fault: string;
}

export type SessionReadMessage =
  | SessionPageMessage
  | SessionNewerMessage
  | SessionUnreadableMessage;

/** Numbers of the log from `from` to `to`, both among them. */
export interface SessionLogRange {
  readonly from: bigint;
  readonly to: bigint;
}

/**
 * One page. `reached` is how far the service has looked, and the `after` of the next request. Only a page without
 * `more` says that nothing else is there, and a page can be empty and have `more`. `expired` names the numbers behind
 * `after` that the log has let go. `unreadable` names those up to `reached` at which the log has no message, damaged or
 * deleted, or one that the session may see and of which no copy can be made. `leaves_out` says what the topic could match
 * and a read does not bring, each a word of `SESSION_TOPIC_GAPS` or of a later release. It rests on the topic and the
 * rights alone, so it never says that such a message is there. The text has each of these two lists only where it holds
 * something, and a decoder gives it always.
 */
export interface SessionReadPage {
  readonly status: "page";
  readonly log_id: string;
  readonly reached: bigint;
  readonly more: boolean;
  readonly expired?: SessionLogRange;
  readonly unreadable: readonly SessionLogRange[];
  readonly leaves_out: readonly string[];
  readonly messages: readonly SessionReadMessage[];
}

/** A page, why the topic is not read, or the word that `after` counts under another log than that of now. */
export type SessionReadPageResult =
  | SessionReadPage
  | ({ readonly status: "refused" } & SessionTopicRefusalReason)
  | { readonly status: "other_log" };

/** Reads a request for stored messages, in either form. */
export function decodeSessionReadRequest(body: string | Uint8Array): SessionReadRequest {
  const reader = RecordReader.parse("session read request", body);
  const request_id = requestId(reader);
  if (oneForm(reader, ["topic", "one"], "a read") === "one") {
    return decodeSessionReadOneRequest(body);
  }
  if (reader.has("after") && reader.has("since")) reader.fail("since beside after");
  const after = reader.has("after") ? reader.object("after") : undefined;
  return {
    request_id,
    topic: reader.string("topic"),
    ...(after && {
      after: { log_id: storeId(after, "log_id"), log_seq: count(after, "log_seq", 0) },
    }),
    ...(reader.has("since") ? { since: milliseconds(reader, "since") } : {}),
    limit: reader.has("limit")
      ? reader.integer("limit", SESSION_READ_MAX_LIMIT, 1)
      : SESSION_READ_DEFAULT_LIMIT,
  };
}

export function encodeSessionReadRequest(request: SessionReadRequest): string {
  if (!("topic" in request)) return encodeSessionReadOneRequest(request);
  if ("log_id" in request) throw new Error("a read of more than one form");
  const text = objectText([
    ["request_id", quoted(request.request_id)],
    ["topic", quoted(request.topic)],
    ...present("after", request.after, (after) =>
      objectText([
        ["log_id", quoted(after.log_id)],
        ["log_seq", number(after.log_seq)],
      ])
    ),
    ...present("since", request.since, number),
    ["limit", number(request.limit)],
  ]);
  return checked(text, decodeSessionReadRequest);
}

function isStoredKind(kind: string): kind is SessionPageMessage["kind"] {
  return kind === "message" || kind === "too_large";
}

function readMessage(reader: RecordReader): SessionReadMessage {
  const id = { log_seq: count(reader, "log_seq"), message_id: messageId(reader) };
  const found = reader.value("kind");
  try {
    const kind = word(reader, "kind");
    return isStoredKind(kind)
      ? {
          ...id,
          kind,
          ...(reader.has("ci_event") ? { ci_event: word(reader, "ci_event") } : {}),
          ...readMessageContent(reader),
        }
      : { ...id, kind: SESSION_REFUSE_NEWER_FORMAT, word: kind };
  } catch (error) {
    const known = isWord(found) ? { word: found } : {};
    return { ...id, kind: "unreadable", ...known, fault: (error as Error).message };
  }
}

function isStored(message: SessionReadMessage): message is SessionPageMessage {
  return isStoredKind(message.kind);
}

function messageText(message: SessionReadMessage): string {
  return objectText([
    ["log_seq", number(message.log_seq)],
    ...present("kind", isStored(message) ? message.kind : message.word, quoted),
    ["message_id", quoted(message.message_id)],
    ...(isStored(message)
      ? [...present("ci_event", message.ci_event, quoted), ...messageContentText(message)]
      : []),
  ]);
}

function readRange(reader: RecordReader, reached: bigint, least: bigint): SessionLogRange {
  const from = BigInt(reader.integer("from", Number(reached), Number(least)));
  return { from, to: BigInt(reader.integer("to", Number(reached), Number(from))) };
}

function rangeText(range: SessionLogRange): string {
  return objectText([
    ["from", number(range.from)],
    ["to", number(range.to)],
  ]);
}

function readUnreadable(reader: RecordReader, reached: bigint): readonly SessionLogRange[] {
  if (!reader.has("unreadable")) return [];
  let least = 1n;
  return reader.array("unreadable").map((value, i) => {
    const range = readRange(
      RecordReader.of(`${reader.what} unreadable ${i}`, value),
      reached,
      least
    );
    least = range.to + 1n;
    return range;
  });
}

function readMessages(reader: RecordReader, reached: bigint): readonly SessionReadMessage[] {
  const values = reader.array("messages");
  if (values.length > SESSION_READ_MAX_LIMIT) {
    reader.fail(`${values.length} messages, more than ${SESSION_READ_MAX_LIMIT}`);
  }
  let last = 0n;
  return values.map((value, i) => {
    const message = readMessage(RecordReader.of(`${reader.what} message ${i}`, value));
    if (message.log_seq <= last) {
      reader.fail(`message ${i} does not follow the message before it`);
    }
    if (message.log_seq > reached) reader.fail(`message ${i} lies behind the end of the page`);
    last = message.log_seq;
    return message;
  });
}

function readPageResult(reader: RecordReader): SessionReadPageResult {
  const status = reader.oneOf("status", SESSION_READ_PAGE_STATUSES);
  if (status === "other_log") return { status };
  if (status === "refused") return { status, ...readTopicReason(reader) };
  const log_id = storeId(reader, "log_id");
  const reached = count(reader, "reached", 0);
  return {
    status,
    log_id,
    reached,
    more: reader.boolean("more"),
    ...(reader.has("expired") ? { expired: readRange(reader.object("expired"), reached, 1n) } : {}),
    unreadable: readUnreadable(reader, reached),
    leaves_out: reader.has("leaves_out") ? words(reader, "leaves_out") : [],
    messages: readMessages(reader, reached),
  };
}

function pageResultText(result: SessionReadPageResult): string {
  const status = ["status", quoted(result.status)] as const;
  if (result.status === "other_log") return objectText([status]);
  if (result.status === "refused") return objectText([status, ...topicReasonText(result)]);
  return objectText([
    status,
    ["log_id", quoted(result.log_id)],
    ["reached", number(result.reached)],
    ["more", String(result.more)],
    ...present("expired", result.expired, rangeText),
    ...(result.unreadable.length > 0
      ? ([["unreadable", list(result.unreadable.map(rangeText))]] as const)
      : []),
    ...(result.leaves_out.length > 0
      ? ([["leaves_out", textsText(result.leaves_out)]] as const)
      : []),
    ["messages", list(result.messages.map(messageText))],
  ]);
}

/**
 * Reads the answer to a request for a page. One fault only the session can see, since it rests on its request: `more`
 * with a `reached` that is not above its `after`. A message that cannot be read takes nothing from the others: it is a
 * `SessionUnreadableMessage`. The whole answer is refused for a message without its number or its id.
 */
export function decodeSessionReadPageAnswer(
  body: string | Uint8Array
): SessionCallAnswer<SessionReadPageResult> {
  return readAnswer("session read answer", body, readPageResult);
}

/**
 * The text of an answer to a request for a page. A message that could not be read, or whose kind this release does not
 * know, is written by its name and its kind alone.
 */
export function encodeSessionReadPageAnswer(
  answer: SessionCallAnswer<SessionReadPageResult>
): string {
  return checked(answerText(answer, pageResultText), (text) => {
    const read = decodeSessionReadPageAnswer(text);
    if (!("result" in answer) || !("result" in read)) return;
    if (answer.result.status !== "page" || read.result.status !== "page") return;
    const given = answer.result.messages;
    read.result.messages.forEach((message, i) => {
      if (message.kind === "unreadable" && given[i]?.kind !== "unreadable") {
        throw new Error(`a message that could not be read: ${message.fault}`);
      }
    });
  });
}
