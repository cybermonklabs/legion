import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { oneForm, RecordReader, requestId } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import {
  compareBytes,
  isRandomId,
  number,
  objectText,
  quoted,
  textBytes,
} from "./envoy-native-text";

export const SESSION_CALL_REFUSALS = [
  "unavailable",
  "bad_request",
  "other_mailbox",
  "no_list",
  "list_too_large",
] as const;
export const SESSION_MAX_MAILBOXES = 65;
export const SESSION_STORE_ID_MAX_BYTES = 97;
export const SESSION_STORE_ID_PATTERN = new RegExp(
  `^[A-Za-z0-9._-]{1,${SESSION_STORE_ID_MAX_BYTES}}$`
);
export const SESSION_WORD_PATTERN = /^[a-z0-9_-]{1,64}$/;

const WENT_BACK = "went_back";
const WENT_TO = "went_to";
export const SESSION_MAIL_GAP_KINDS = ["lost", WENT_BACK, WENT_TO] as const;

export interface SessionCallRefusal {
  readonly code: string;
  readonly retry_after_ms?: number;
  readonly mailbox_id?: string;
  readonly gaps_full?: true;
}

export type SessionCallAnswer<Result> =
  | { readonly request_id: string; readonly result: Result }
  | { readonly request_id: string; readonly refusal: SessionCallRefusal };

export interface SessionGapId {
  readonly session: string;
  readonly gap_id: string;
}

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

const STORE_ID = `1 to ${SESSION_STORE_ID_MAX_BYTES} letters, digits, dots, hyphens and underscores`;
const WORD = "one lowercase word of at most 64 bytes";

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

export function storeId(reader: RecordReader, key: "mailbox_id" | "log_id" | "list_id"): string {
  return reader.matching(key, (value) => SESSION_STORE_ID_PATTERN.test(value), STORE_ID);
}

export function hexId(reader: RecordReader, key: string): string {
  return reader.matching(key, isRandomId, "32 lowercase hexadecimal characters");
}

export function gapsFull(reader: RecordReader): { readonly gaps_full?: true } {
  return reader.has("gaps_full") && reader.boolean("gaps_full") ? { gaps_full: true } : {};
}

function losesNothing(kind: string): boolean {
  return kind === WENT_BACK || kind === WENT_TO;
}

export function readSessionMailPageGap(reader: RecordReader): SessionMailPageGap {
  const gap_id = hexId(reader, "gap_id");
  const kind = word(reader, "kind");
  const lossless = losesNothing(kind);
  return {
    gap_id,
    kind,
    session: reader.session("session"),
    mailbox_id: storeId(reader, "mailbox_id"),
    ...(!lossless && reader.has("last_lost") ? { last_lost: count(reader, "last_lost") } : {}),
    since: milliseconds(reader, "since"),
    ...(kind === WENT_TO ? { to: reader.session("to") } : {}),
    ...(!lossless && reader.has("open_start") && reader.boolean("open_start")
      ? { open_start: true }
      : {}),
  };
}

export function sessionMailPageGapText(gap: SessionMailPageGap): string {
  const lossless = losesNothing(gap.kind);
  if (gap.to !== undefined && gap.kind !== WENT_TO) {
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
