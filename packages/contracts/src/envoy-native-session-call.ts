import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { oneForm, RecordReader, requestId } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import { compareBytes, number, objectText, quoted, textBytes } from "./envoy-native-text";

export const SESSION_CALL_REFUSALS = [
  "unavailable",
  "bad_request",
  "other_mailbox",
  "no_list",
  "list_too_large",
] as const;
/** The most bytes of a `mailbox_id` or a `log_id`, which is a text without a meaning for its reader. */
export const SESSION_STORE_ID_MAX_BYTES = 97;
export const SESSION_STORE_ID_PATTERN = new RegExp(
  `^[A-Za-z0-9._-]{1,${SESSION_STORE_ID_MAX_BYTES}}$`
);
export const SESSION_WORD_MAX_BYTES = 64;
/** A refusal's code, a copy's kind and a gap's reason, also those of a later release. */
export const SESSION_WORD_PATTERN = new RegExp(`^[a-z0-9_-]{1,${SESSION_WORD_MAX_BYTES}}$`);

/**
 * Why a call has no result. `unavailable` has `retry_after_ms`, and `other_mailbox` the `mailbox_id` of
 * now. A code that is none of `SESSION_CALL_REFUSALS` comes from a later release, and a session treats
 * it as `bad_request`.
 */
export interface SessionCallRefusal {
  readonly code: string;
  readonly retry_after_ms?: number;
  readonly mailbox_id?: string;
}

/** The answer to the call that `request_id` names. */
export type SessionCallAnswer<Result> =
  | { readonly request_id: string; readonly result: Result }
  | { readonly request_id: string; readonly refusal: SessionCallRefusal };

const STORE_ID = `1 to ${SESSION_STORE_ID_MAX_BYTES} letters, digits, dots, hyphens and underscores`;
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
  const names = [...map].map(([name, value]) => ({ name, value, bytes: textBytes(name) }));
  names.sort((a, b) => compareBytes(a.bytes, b.bytes));
  return objectText(names.map(({ name, value }) => [name, text(value)]));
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

function readRefusal(reader: RecordReader): SessionCallRefusal {
  const code = word(reader, "code");
  switch (code) {
    case "unavailable":
      return { code, retry_after_ms: milliseconds(reader, "retry_after_ms") };
    case "other_mailbox":
      return { code, mailbox_id: storeId(reader, "mailbox_id") };
    default:
      return { code };
  }
}

function refusalText(refusal: SessionCallRefusal): string {
  const { code, retry_after_ms: retry, mailbox_id: mailbox } = refusal;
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
  return objectText([
    ["code", quoted(code)],
    ...present("retry_after_ms", retry, number),
    ...present("mailbox_id", mailbox, quoted),
  ]);
}

export function readAnswer<Result>(
  what: string,
  body: string | Uint8Array,
  read: (result: RecordReader) => Result
): SessionCallAnswer<Result> {
  const reader = RecordReader.parse(what, body);
  const request_id = requestId(reader);
  return oneForm(reader, ["result", "refusal"], "an answer") === "refusal"
    ? { request_id, refusal: readRefusal(reader.object("refusal")) }
    : { request_id, result: read(reader.object("result")) };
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
