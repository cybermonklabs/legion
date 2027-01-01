import { isOriginProject, isOriginSubject, JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { oneForm, RecordReader, requestId } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import {
  compareUtf8,
  DIGEST_HEX_LENGTH,
  isDigestHex,
  isRandomId,
  number,
  objectText,
  quoted,
} from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

export const SESSION_CALL_REFUSALS = [
  "unavailable",
  "bad_request",
  "other_mailbox",
  "no_list",
  "list_too_large",
] as const;
/** The most mailboxes that a session reads at once: its own and those of 64 replaced sessions. */
export const SESSION_MAX_MAILBOXES = 65;
/** The most bytes of a `mailbox_id` or a `log_id`, which is a text without a meaning for its reader. */
export const SESSION_STORE_ID_MAX_BYTES = 97;
export const SESSION_STORE_ID_PATTERN = new RegExp(
  `^[A-Za-z0-9._-]{1,${SESSION_STORE_ID_MAX_BYTES}}$`
);
export const SESSION_WORD_MAX_BYTES = 64;
/** A refusal's code, a copy's kind and a gap's reason, also those of a later release. */
export const SESSION_WORD_PATTERN = new RegExp(`^[a-z0-9_-]{1,${SESSION_WORD_MAX_BYTES}}$`);

/**
 * Why a call has no result. `unavailable` has `retry_after_ms`, and `gaps_full` only where the record has
 * no room for another gap. `other_mailbox` has the `mailbox_id` of now. A code that is none of
 * `SESSION_CALL_REFUSALS` comes from a later release, and a session treats it as `bad_request`.
 */
export interface SessionCallRefusal {
  readonly code: string;
  readonly retry_after_ms?: number;
  readonly mailbox_id?: string;
  readonly gaps_full?: true;
}

/** An answer to the call that `request_id` names. The library takes the first and drops later answers. */
export type SessionCallAnswer<Result> =
  | { readonly request_id: string; readonly result: Result }
  | { readonly request_id: string; readonly refusal: SessionCallRefusal };

/** An answer to the request `request_id` that cannot be read beyond that id. */
export class UnreadableSessionAnswer extends Error {
  constructor(
    readonly request_id: string,
    reason: string
  ) {
    super(reason);
  }
}

/** A gap that the host saved, named in a receipt by its session and id alone. */
export interface SessionGapId {
  readonly session: string;
  readonly gap_id: string;
}

/**
 * Mail that a session does not get here, in a page or in a list answer. `gap_id`, 32 lowercase hexadecimal
 * digits, is its name alone, drawn anew whenever a gap is noted or two are joined. A host tells a page's gap
 * only for a new id. A list's gap is told once for each list taken in with it, by number and `write`.
 * `session` is whose mail it is, which can differ from the reader. `last_lost` is a mailbox number, absent
 * where unknown or where `went_back` or `went_to` lost nothing. `since` is in milliseconds. `to` is
 * `went_to`'s alone. `open_start` says the loss can begin before `since`; a gap that lost nothing has none.
 * A kind of a later release is shown and confirmed like `lost`.
 */
export interface SessionMailPageGap {
  readonly gap_id: string;
  readonly kind: string;
  readonly session: string;
  readonly mailbox_id: string;
  readonly last_lost?: bigint;
  readonly since: number;
  readonly to?: string;
  readonly open_start?: true;
}

/** A message of the log. `body` is the text of its envelope, and `first_at` is in milliseconds. */
export interface SessionMessageContent {
  readonly first_at: number;
  readonly publication_digest: string;
  readonly publisher: string;
  readonly mention_dedupe_keys: ReadonlyMap<string, string>;
  readonly origin_subject: string;
  readonly origin_project: string;
  readonly body: string;
}

/** Why a topic is not followed or read, one of `SESSION_TOPIC_REASONS`, and the topic to name in its place, if any. */
export interface SessionTopicRefusalReason {
  readonly reason: string;
  readonly instead?: string;
}

const STORE_ID = `1 to ${SESSION_STORE_ID_MAX_BYTES} letters, digits, dots, hyphens and underscores`;
const DIGEST = `${DIGEST_HEX_LENGTH} lowercase hexadecimal characters`;
const WORD = `one lowercase word of at most ${SESSION_WORD_MAX_BYTES} bytes`;

export const list = (texts: readonly string[]): string => `[${texts.join(",")}]`;

export type Field = readonly [name: string, text: string];

export function present<T>(
  name: string,
  value: T | undefined,
  text: (value: T) => string
): Field[] {
  return value === undefined ? [] : [[name, text(value)]];
}

export function mapText<T>(map: ReadonlyMap<string, T>, text: (value: T) => string): string {
  const entries = [...map].sort(([a], [b]) => compareUtf8(a, b));
  return objectText(entries.map(([name, value]) => [name, text(value)]));
}

export function count(reader: RecordReader, key: string, least = 1): bigint {
  return BigInt(reader.integer(key, JSON_SEQUENCE_MAX, least));
}

export function milliseconds(reader: RecordReader, key: string): number {
  return reader.integer(key, JSON_SEQUENCE_MAX, 1);
}

export function word(reader: RecordReader, key: string): string {
  return reader.matching(key, isWord, WORD);
}

export function isWord(value: unknown): value is string {
  return typeof value === "string" && SESSION_WORD_PATTERN.test(value);
}

export function storeId(reader: RecordReader, key: string): string {
  return reader.matching(key, (value) => SESSION_STORE_ID_PATTERN.test(value), STORE_ID);
}

export function hexId(reader: RecordReader, key: string): string {
  return reader.matching(key, isRandomId, "32 lowercase hexadecimal characters");
}

export function messageId(reader: RecordReader): string {
  return reader.matching("message_id", isDigestHex, DIGEST);
}

export function readMessageContent(reader: RecordReader): SessionMessageContent {
  const first_at = milliseconds(reader, "first_at");
  const publication_digest = reader.matching("publication_digest", isDigestHex, DIGEST);
  const publisher = reader.text("publisher", SUBJECT_MAX_BYTES, true);
  const mentions = reader.object("mention_dedupe_keys");
  return {
    first_at,
    publication_digest,
    publisher,
    mention_dedupe_keys: new Map(mentions.names().map((key) => [key, mentions.string(key)])),
    origin_subject: reader.matching("origin_subject", isOriginSubject, "a subject"),
    origin_project: reader.matching("origin_project", isOriginProject, "a project key or empty"),
    body: reader.string("body"),
  };
}

export function messageContentText(message: SessionMessageContent): Field[] {
  return [
    ["first_at", number(message.first_at)],
    ["publication_digest", quoted(message.publication_digest)],
    ["publisher", quoted(message.publisher)],
    ["mention_dedupe_keys", mapText(message.mention_dedupe_keys, quoted)],
    ["origin_subject", quoted(message.origin_subject)],
    ["origin_project", quoted(message.origin_project)],
    ["body", quoted(message.body)],
  ];
}

export function readTopicReason(reader: RecordReader): SessionTopicRefusalReason {
  const reason = word(reader, "reason");
  if (!reader.has("instead")) return { reason };
  const instead = reader.string("instead");
  return instead === "" ? reader.fail("instead is empty") : { reason, instead };
}

export function topicReasonText({ reason, instead }: SessionTopicRefusalReason): Field[] {
  return [["reason", quoted(reason)], ...present("instead", instead, quoted)];
}

export function gapsFull(reader: RecordReader): { readonly gaps_full?: true } {
  return reader.has("gaps_full") && reader.boolean("gaps_full") ? { gaps_full: true } : {};
}

export function readSessionMailPageGap(reader: RecordReader): SessionMailPageGap {
  const gap_id = hexId(reader, "gap_id");
  const kind = word(reader, "kind");
  const lossless = kind === "went_back" || kind === "went_to";
  return {
    gap_id,
    kind,
    session: reader.session("session"),
    mailbox_id: storeId(reader, "mailbox_id"),
    ...(!lossless && reader.has("last_lost") ? { last_lost: count(reader, "last_lost") } : {}),
    since: milliseconds(reader, "since"),
    ...(kind === "went_to" ? { to: reader.session("to") } : {}),
    ...(!lossless && reader.has("open_start") && reader.boolean("open_start")
      ? { open_start: true }
      : {}),
  };
}

export function sessionMailPageGapText(gap: SessionMailPageGap): string {
  const lossless = gap.kind === "went_back" || gap.kind === "went_to";
  if (gap.to !== undefined && gap.kind !== "went_to") {
    throw new Error(`to beside a gap of the kind ${gap.kind}`);
  }
  if (gap.last_lost !== undefined && lossless) {
    throw new Error(`last_lost beside a gap of the kind ${gap.kind}`);
  }
  if (gap.open_start !== undefined && lossless) {
    throw new Error(`open_start beside a gap of the kind ${gap.kind}`);
  }
  return objectText([
    ["gap_id", quoted(gap.gap_id)],
    ["kind", quoted(gap.kind)],
    ["session", quoted(gap.session)],
    ["mailbox_id", quoted(gap.mailbox_id)],
    ...present("last_lost", gap.last_lost, number),
    ["since", number(gap.since)],
    ...present("to", gap.to, quoted),
    ...present("open_start", gap.open_start, String),
  ]);
}

function readRefusal(reader: RecordReader): SessionCallRefusal {
  const code = word(reader, "code");
  switch (code) {
    case "unavailable":
      return { code, retry_after_ms: milliseconds(reader, "retry_after_ms"), ...gapsFull(reader) };
    case "other_mailbox":
      return { code, mailbox_id: storeId(reader, "mailbox_id") };
    default:
      return { code };
  }
}

function refusalText(refusal: SessionCallRefusal): string {
  const { code, retry_after_ms: retry, mailbox_id: mailbox, gaps_full: full } = refusal;
  if (!(SESSION_CALL_REFUSALS as readonly string[]).includes(code)) {
    throw new Error(
      `a refusal's code ${quoted(code)} is none of ${SESSION_CALL_REFUSALS.join(", ")}`
    );
  }
  if (retry !== undefined && code !== "unavailable") {
    throw new Error(`retry_after_ms beside the code ${code}`);
  }
  if (mailbox !== undefined && code !== "other_mailbox") {
    throw new Error(`mailbox_id beside the code ${code}`);
  }
  if (full !== undefined && code !== "unavailable") {
    throw new Error(`gaps_full beside the code ${code}`);
  }
  return objectText([
    ["code", quoted(code)],
    ...present("retry_after_ms", retry, number),
    ...present("mailbox_id", mailbox, quoted),
    ...present("gaps_full", full, String),
  ]);
}

export function readAnswer<Result>(
  what: string,
  body: string | Uint8Array,
  read: (result: RecordReader) => Result
): SessionCallAnswer<Result> {
  const reader = RecordReader.parse(what, body);
  const request_id = requestId(reader);
  try {
    return oneForm(reader, ["result", "refusal"], "an answer") === "refusal"
      ? { request_id, refusal: readRefusal(reader.object("refusal")) }
      : { request_id, result: read(reader.object("result")) };
  } catch (error) {
    throw new UnreadableSessionAnswer(request_id, (error as Error).message);
  }
}

export function answerText<Result>(
  answer: SessionCallAnswer<Result>,
  text: (result: Result) => string
): string {
  if ("refusal" in answer && "result" in answer) throw new Error("a result beside a refusal");
  return objectText([
    ["request_id", quoted(answer.request_id)],
    "refusal" in answer
      ? ["refusal", refusalText(answer.refusal)]
      : ["result", text(answer.result)],
  ]);
}

export function mailboxes<T>(
  reader: RecordReader,
  key: string,
  read: (mailboxes: RecordReader, session: string) => T
): ReadonlyMap<string, T> {
  const members = reader.object(key);
  return new Map(
    members.names().map((session) => {
      if (!isNativeSessionId(session)) members.fail("names no session id of the native path");
      return [session, read(members, session)];
    })
  );
}

export function texts(reader: RecordReader, key: string): readonly string[] {
  return reader
    .array(key)
    .map((value, i) =>
      typeof value === "string" ? value : reader.fail(`${key} ${i} is not a string`)
    );
}

export function textsText(values: readonly string[]): string {
  return list(values.map(quoted));
}

export function words(reader: RecordReader, key: string): readonly string[] {
  return texts(reader, key).map((value, i) =>
    isWord(value) ? value : reader.fail(`${key} ${i} is not ${WORD}`)
  );
}

export function takenOff(reader: RecordReader): ReadonlyMap<string, readonly string[]> {
  const topics = reader.object("taken_off");
  return new Map(
    topics.names().map((reason) => {
      if (!isWord(reason)) topics.fail(`a reason is not ${WORD}`);
      return [reason, texts(topics, reason)];
    })
  );
}
