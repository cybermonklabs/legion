import { oneForm, RecordReader, requestId } from "./envoy-native-record-reader";
import {
  answerText,
  count,
  type Field,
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
import { checked, number, objectText, quoted } from "./envoy-native-text";

/**
 * The call `read`, by which a session reads stored messages of a topic that it need not follow, or one message by its
 * number, on `envoy.catchup.v1.read.session.<session>.<context>` (`sessionServiceSubject`). The Go twin is
 * `session_read.go` of `packages/envoy/listenerwire/native`, and both run `fixtures/envoy-native/session-read.json`.
 * It follows the rules of `envoy-native-session-mail.ts`: a decoder passes over a field that it does not know, and an
 * encoder refuses what its decoder refuses.
 *
 * Every number here but `seq` counts in the log of all messages, and compares only under one `log_id`.
 */
export const SESSION_READ_VERB = "read";
/** How many messages a page has at most, and how many where its request names no `limit`. */
export const SESSION_READ_MAX_LIMIT = 100;
export const SESSION_READ_DEFAULT_LIMIT = 50;
/** What a page's request is answered with. A decoder refuses another word, since no page can stand for it. */
export const SESSION_READ_PAGE_STATUSES = ["page", "refused", "other_log"] as const;
/** What a request for one message is answered with. Another word is read as `ended`. */
export const SESSION_READ_ONE_STATUSES = ["message", "too_large", "ended", "not_for_you"] as const;
export type SessionReadOneStatus = (typeof SESSION_READ_ONE_STATUSES)[number];
/** What a stored message holds: its text, or a word of the service in place of a text that was too large. */
export const SESSION_STORED_MESSAGE_KINDS = ["message", "too_large"] as const;
export type SessionStoredMessageKind = (typeof SESSION_STORED_MESSAGE_KINDS)[number];

/** A number of the log `log_id`. */
export interface SessionLogPlace {
  readonly log_id: string;
  readonly log_seq: bigint;
}

/**
 * Asks for stored messages of `topic`, in stored order: those behind `after`, those since the time `since` in
 * milliseconds, or with neither those from the oldest one that still stands. A topic is any text here: the service
 * judges it and answers a wrong one with `refused`. A decoder gives `limit` always.
 */
export interface SessionReadPageRequest {
  readonly request_id: string;
  readonly topic: string;
  readonly after?: SessionLogPlace;
  readonly since?: number;
  readonly limit: number;
}

/**
 * Asks for the one message at a number of the log. `mailbox_id`, `session` and `seq` stand together or not at all, and
 * name the copy that led to it.
 */
export interface SessionReadOneRequest {
  readonly request_id: string;
  readonly one: SessionLogPlace & {
    readonly mailbox_id?: string;
    readonly session?: string;
    readonly seq?: bigint;
  };
}

export type SessionReadRequest = SessionReadPageRequest | SessionReadOneRequest;

/** What names a stored message, whatever its kind. Its number counts in the log that the page or the request names. */
export interface SessionStoredMessageId {
  readonly log_seq: bigint;
  readonly message_id: string;
}

/** A stored message: a copy of a page of mail without all that only a mailbox knows. */
export interface SessionStoredMessage extends SessionStoredMessageId, SessionMessageContent {
  readonly kind: SessionStoredMessageKind;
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
  | SessionStoredMessage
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

/**
 * The one message, or why there is none: it does not fit into an answer, its text has `ended`, or at that number stands
 * nothing that this session may read.
 */
export type SessionReadOneResult =
  | { readonly status: "message"; readonly message: SessionReadMessage }
  | { readonly status: Exclude<SessionReadOneStatus, "message"> };

function readLogPlace(reader: RecordReader, least: number): SessionLogPlace {
  return { log_id: storeId(reader, "log_id"), log_seq: count(reader, "log_seq", least) };
}

function logPlaceTexts(place: SessionLogPlace): Field[] {
  return [
    ["log_id", quoted(place.log_id)],
    ["log_seq", number(place.log_seq)],
  ];
}

function readOne(reader: RecordReader): SessionReadOneRequest["one"] {
  const place = readLogPlace(reader, 1);
  if (!["mailbox_id", "session", "seq"].some((key) => reader.has(key))) return place;
  return {
    ...place,
    mailbox_id: storeId(reader, "mailbox_id"),
    session: reader.session("session"),
    seq: count(reader, "seq"),
  };
}

export function decodeSessionReadRequest(body: string | Uint8Array): SessionReadRequest {
  const reader = RecordReader.parse("session read request", body);
  const request_id = requestId(reader);
  if (oneForm(reader, ["topic", "one"], "a read") === "one") {
    return { request_id, one: readOne(reader.object("one")) };
  }
  if (reader.has("after") && reader.has("since")) reader.fail("since beside after");
  return {
    request_id,
    topic: reader.string("topic"),
    ...(reader.has("after") ? { after: readLogPlace(reader.object("after"), 0) } : {}),
    ...(reader.has("since") ? { since: milliseconds(reader, "since") } : {}),
    limit: reader.has("limit")
      ? reader.integer("limit", SESSION_READ_MAX_LIMIT, 1)
      : SESSION_READ_DEFAULT_LIMIT,
  };
}

export function encodeSessionReadRequest(request: SessionReadRequest): string {
  const text = objectText([
    ["request_id", quoted(request.request_id)],
    ...("topic" in request
      ? [
          ["topic", quoted(request.topic)] as const,
          ...present("after", request.after, (after) => objectText(logPlaceTexts(after))),
          ...present("since", request.since, number),
          ["limit", number(request.limit)] as const,
        ]
      : []),
    ...("one" in request
      ? [
          [
            "one",
            objectText([
              ...logPlaceTexts(request.one),
              ...present("mailbox_id", request.one.mailbox_id, quoted),
              ...present("session", request.one.session, quoted),
              ...present("seq", request.one.seq, number),
            ]),
          ] as const,
        ]
      : []),
  ]);
  return checked(text, decodeSessionReadRequest);
}

function isStoredKind(kind: string): kind is SessionStoredMessageKind {
  return (SESSION_STORED_MESSAGE_KINDS as readonly string[]).includes(kind);
}

function readMessage(reader: RecordReader): SessionReadMessage {
  const id = { log_seq: count(reader, "log_seq"), message_id: messageId(reader) };
  const found = reader.value("kind");
  try {
    const kind = word(reader, "kind");
    return isStoredKind(kind)
      ? { ...id, kind, ...readMessageContent(reader) }
      : { ...id, kind: SESSION_REFUSE_NEWER_FORMAT, word: kind };
  } catch (error) {
    const known = isWord(found) ? { word: found } : {};
    return { ...id, kind: "unreadable", ...known, fault: (error as Error).message };
  }
}

function isStored(message: SessionReadMessage): message is SessionStoredMessage {
  return isStoredKind(message.kind);
}

function messageText(message: SessionReadMessage): string {
  return objectText([
    ["log_seq", number(message.log_seq)],
    ["message_id", quoted(message.message_id)],
    ...present("kind", isStored(message) ? message.kind : message.word, quoted),
    ...(isStored(message) ? messageContentText(message) : []),
  ]);
}

function asGiven(given: SessionReadMessage | undefined, read: SessionReadMessage | undefined) {
  if (given?.kind !== "unreadable" && read?.kind === "unreadable") {
    throw new Error(`a message that could not be read: ${read.fault}`);
  }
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
    const messages = read.result.messages;
    answer.result.messages.forEach((given, i) => {
      asGiven(given, messages[i]);
    });
  });
}

function readOneResult(reader: RecordReader): SessionReadOneResult {
  const said = word(reader, "status");
  const status = SESSION_READ_ONE_STATUSES.find((known) => known === said) ?? "ended";
  return status === "message"
    ? { status, message: readMessage(reader.object("message")) }
    : { status };
}

/** Reads the answer to a request for one message. Where that message cannot be read, it says so in its place. */
export function decodeSessionReadOneAnswer(
  body: string | Uint8Array
): SessionCallAnswer<SessionReadOneResult> {
  return readAnswer("session read answer", body, readOneResult);
}

export function encodeSessionReadOneAnswer(
  answer: SessionCallAnswer<SessionReadOneResult>
): string {
  const text = answerText(answer, (result) =>
    objectText([
      ["status", quoted(result.status)],
      ...(result.status === "message" ? ([["message", messageText(result.message)]] as const) : []),
    ])
  );
  return checked(text, (written) => {
    const read = decodeSessionReadOneAnswer(written);
    if (!("result" in answer) || !("result" in read)) return;
    if (answer.result.status !== "message" || read.result.status !== "message") return;
    asGiven(answer.result.message, read.result.message);
  });
}
