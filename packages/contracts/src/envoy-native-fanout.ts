import { utf8Bytes } from "./dispatch-text-rules";
import { COPY_MESSAGE_ID_MAX_BYTES, isCopyMessageId } from "./envoy-native-copy";
import { isStreamId, STREAM_ID_MAX_BYTES } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { ENVOY_NATIVE_SESSION_ID_MAX_BYTES, isNativeSessionId } from "./envoy-native-subjects";
import {
  isDigestHex,
  isRandomId,
  RANDOM_ID_HEX_LENGTH,
  readNativeJson,
  type NativeJsonSource,
} from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

export const FANOUT_SLICES = 8;
export const FANOUT_STEPS_MAX = 255;
export const FANOUT_PROCESS_MAX_BYTES = 256;
export const FANOUT_KEY_MAX_BYTES = SUBJECT_MAX_BYTES - "$KV.envoy_fanout.".length;
export const SESSION_LIST_MAX_BYTES = 80 * 1024;
export const FANOUT_LOSS_STORES = ["log", "mailboxes"] as const;
export type FanoutLossStore = (typeof FANOUT_LOSS_STORES)[number];
export const FANOUT_LOSS_SUBJECT_MAX_BYTES =
  "$KV.envoy_fanout.loss.".length + Math.max(...FANOUT_LOSS_STORES.map((store) => store.length));
export const FANOUT_BEHIND_REASONS = [
  "copies_in_line",
  "mailbox_refuses",
  "mail_waited",
  "rights_not_readable",
] as const;
export type FanoutBehindReason = (typeof FANOUT_BEHIND_REASONS)[number];
export const FANOUT_ROW_SUBJECT_MAX_BYTES =
  "$KV.envoy_fanout.newest.7.".length + ENVOY_NATIVE_SESSION_ID_MAX_BYTES;
export const FANOUT_BEHIND_SUBJECT_MAX_BYTES =
  "$KV.envoy_fanout.behind.7.".length + ENVOY_NATIVE_SESSION_ID_MAX_BYTES;
export const FANOUT_PLACE_SUBJECT_MAX_BYTES = "$KV.envoy_fanout.place.7".length;
export const FANOUT_OWNER_SUBJECT_MAX_BYTES = "$KV.envoy_fanout.owner.7".length;
export const FANOUT_SIGN_SUBJECT_MAX_BYTES = "$KV.envoy_fanout.sign.7".length;
export const FANOUT_MAIL_SUBJECT_MAX_BYTES =
  "$KV.envoy_fanout.mail.".length + 64 + 1 + ENVOY_NATIVE_SESSION_ID_MAX_BYTES;

export interface FanoutListEntry {
  readonly log_seq: string;
  readonly first_seq: string;
  readonly write_id: string;
}

export interface FanoutSubagentBeforeList {
  readonly log_seq: string;
  readonly stored_at: string;
}

export interface FanoutRow {
  readonly copy: string;
  readonly stored_at?: string;
  readonly mailbox_id?: string;
  readonly log_id?: string;
  readonly log_seq?: string;
  readonly message_id?: string;
  readonly change?: string;
  readonly from_change?: string;
  readonly list?: FanoutListEntry;
  readonly previous_list?: FanoutListEntry;
  readonly steps: readonly string[];
  readonly subagent_before_list?: FanoutSubagentBeforeList;
  readonly ready_owed?: true;
}

export interface FanoutPlace {
  readonly log_id: string;
  readonly log_seq: string;
  readonly log_at?: string;
  readonly mailbox_id: string;
  readonly mailbox_seq: string;
  readonly named_seq: string;
  readonly named_at: string;
  readonly empty_at: string;
}

export interface FanoutOwner {
  readonly process: string;
}

export interface FanoutBehind {
  readonly log_id: string;
  readonly log_seq: string;
  readonly list: string;
  readonly change: string;
  readonly reason: FanoutBehindReason;
}

export interface FanoutSign {
  readonly store: string;
  readonly bucket: string;
  readonly seq: string;
  readonly publication_digest: string;
  readonly stored_at: string;
}

export interface FanoutLoss {
  readonly value: string;
  readonly before: string;
  readonly through: string;
  readonly stream_id: string;
}

type Field = {
  readonly name: string;
  readonly go: string;
  readonly kind:
    | "uint"
    | "time"
    | "stream"
    | "message"
    | "id"
    | "prior_id"
    | "process"
    | "list_text"
    | "behind_reason"
    | "digest"
    | "true"
    | "steps"
    | "FanoutListEntry"
    | "FanoutSubagentBeforeList";
  readonly optional?: boolean;
  readonly copy?: "only" | "kept";
};

/** @internal The generator reads these fields so that both languages keep one wire layout. */
export const FANOUT_WIRE_FORMS = {
  FanoutListEntry: [
    { name: "log_seq", go: "LogSeq", kind: "uint" },
    { name: "first_seq", go: "FirstSeq", kind: "uint" },
    { name: "write_id", go: "WriteID", kind: "id" },
  ],
  FanoutSubagentBeforeList: [
    { name: "log_seq", go: "LogSeq", kind: "uint" },
    { name: "stored_at", go: "StoredAt", kind: "time" },
  ],
  FanoutRow: [
    { name: "copy", go: "Copy", kind: "uint" },
    { name: "stored_at", go: "StoredAt", kind: "time", copy: "only" },
    { name: "mailbox_id", go: "MailboxID", kind: "stream", copy: "kept" },
    { name: "log_id", go: "LogID", kind: "stream", copy: "only" },
    { name: "log_seq", go: "LogSeq", kind: "uint", copy: "only" },
    { name: "message_id", go: "MessageID", kind: "message", copy: "only" },
    { name: "change", go: "Change", kind: "uint", copy: "only" },
    { name: "from_change", go: "FromChange", kind: "uint", copy: "only" },
    { name: "list", go: "List", kind: "FanoutListEntry", optional: true },
    { name: "previous_list", go: "PreviousList", kind: "FanoutListEntry", optional: true },
    { name: "steps", go: "Steps", kind: "steps" },
    {
      name: "subagent_before_list",
      go: "SubagentBeforeList",
      kind: "FanoutSubagentBeforeList",
      optional: true,
    },
    { name: "ready_owed", go: "ReadyOwed", kind: "true", optional: true },
  ],
  FanoutPlace: [
    { name: "log_id", go: "LogID", kind: "stream" },
    { name: "log_seq", go: "LogSeq", kind: "uint" },
    { name: "log_at", go: "LogAt", kind: "time", optional: true },
    { name: "mailbox_id", go: "MailboxID", kind: "stream" },
    { name: "mailbox_seq", go: "MailboxSeq", kind: "uint" },
    { name: "named_seq", go: "NamedSeq", kind: "uint" },
    { name: "named_at", go: "NamedAt", kind: "time" },
    { name: "empty_at", go: "EmptyAt", kind: "time" },
  ],
  FanoutOwner: [{ name: "process", go: "Process", kind: "process" }],
  FanoutBehind: [
    { name: "log_id", go: "LogID", kind: "stream" },
    { name: "log_seq", go: "LogSeq", kind: "uint" },
    { name: "list", go: "List", kind: "list_text" },
    { name: "change", go: "Change", kind: "uint" },
    { name: "reason", go: "Reason", kind: "behind_reason" },
  ],
  FanoutSign: [
    { name: "store", go: "Store", kind: "stream" },
    { name: "bucket", go: "Bucket", kind: "stream" },
    { name: "seq", go: "Seq", kind: "uint" },
    { name: "publication_digest", go: "PublicationDigest", kind: "digest" },
    { name: "stored_at", go: "StoredAt", kind: "time" },
  ],
  FanoutLoss: [
    { name: "value", go: "Value", kind: "id" },
    { name: "before", go: "Before", kind: "prior_id" },
    { name: "through", go: "Through", kind: "uint" },
    { name: "stream_id", go: "StreamID", kind: "stream" },
  ],
} satisfies Record<string, readonly Field[]>;

const U64_MAX = 18446744073709551615n;
const I64_MAX = 9223372036854775807n;
const DECIMAL = /^(0|[1-9][0-9]*)$/;

function decimal(value: unknown, max: bigint): value is string {
  return (
    typeof value === "string" && value.length <= 20 && DECIMAL.test(value) && BigInt(value) <= max
  );
}

function key(slice: number, session?: string): string {
  if (!Number.isInteger(slice) || slice < 0 || slice >= FANOUT_SLICES)
    throw new RangeError(`fanout slice is not from 0 to ${FANOUT_SLICES - 1}`);
  if (session !== undefined && !isNativeSessionId(session))
    throw new TypeError("fanout session is not a native session id");
  return session === undefined ? String(slice) : `${slice}.${session}`;
}

function boundedKey(value: string): string {
  if (utf8Bytes(value) > FANOUT_KEY_MAX_BYTES) throw new RangeError("fanout key is too long");
  return value;
}

export const fanoutRowKey = (slice: number, session: string): string =>
  boundedKey(`newest.${key(slice, session)}`);
export const fanoutPlaceKey = (slice: number): string => boundedKey(`place.${key(slice)}`);
export const fanoutOwnerKey = (slice: number): string => boundedKey(`owner.${key(slice)}`);
export const fanoutBehindKey = (slice: number, session: string): string =>
  boundedKey(`behind.${key(slice, session)}`);
export const fanoutSignKey = (slice: number): string => boundedKey(`sign.${key(slice)}`);
export function fanoutLossKey(store: string): string {
  if (!(FANOUT_LOSS_STORES as readonly string[]).includes(store))
    throw new TypeError("fanout loss store must be log or mailboxes");
  return boundedKey(`loss.${store}`);
}

function readForm(
  name: keyof typeof FANOUT_WIRE_FORMS,
  reader: RecordReader
): Record<string, unknown> {
  const fields: readonly Field[] = FANOUT_WIRE_FORMS[name];
  const noCopy = name === "FanoutRow" && reader.value("copy") === "0";
  reader.keys(
    fields.filter((field) => !field.optional && !(noCopy && field.copy)).map((field) => field.name),
    fields.filter((field) => field.optional || (noCopy && field.copy)).map((field) => field.name)
  );
  const out: Record<string, unknown> = {};
  for (const field of fields) {
    if (field.optional && !reader.has(field.name)) continue;
    if (noCopy && field.copy === "only") {
      const value = reader.value(field.name);
      const zero = field.kind === "time" || field.kind === "uint" ? "0" : "";
      if (value !== undefined && value !== zero && value !== 0)
        reader.fail(`${field.name} is set before the first copy`);
      continue;
    }
    if (noCopy && field.copy === "kept" && !reader.has(field.name)) continue;
    let value: unknown;
    switch (field.kind) {
      case "true":
        if (reader.value(field.name) !== true)
          reader.fail(`${field.name} must be true when present`);
        value = true;
        break;
      case "uint":
      case "time":
        value = reader.matching(
          field.name,
          (text) => decimal(text, field.kind === "time" ? I64_MAX : U64_MAX),
          "canonical decimal text"
        );
        break;
      case "stream":
        value = reader.matching(field.name, isStreamId, "a stream identity");
        break;
      case "id":
        value = reader.matching(field.name, isRandomId, "a random id");
        break;
      case "prior_id":
        value = reader.matching(
          field.name,
          (text) => text === "" || isRandomId(text),
          "a random id or empty"
        );
        break;
      case "message":
        value = reader.matching(field.name, isCopyMessageId, "a copy message id");
        break;
      case "process":
        value = reader.text(field.name, FANOUT_PROCESS_MAX_BYTES, true);
        break;
      case "list_text": {
        value = reader.string(field.name);
        if (utf8Bytes(value as string) > SESSION_LIST_MAX_BYTES)
          reader.fail("list exceeds the stored-list byte limit");
        readNativeJson(value as string);
        break;
      }
      case "behind_reason":
        value = reader.oneOf(field.name, FANOUT_BEHIND_REASONS);
        break;
      case "digest":
        value = reader.matching(field.name, isDigestHex, "a digest");
        break;
      case "steps": {
        const steps = reader.array(field.name);
        if (noCopy && steps.length !== 0) reader.fail("steps are set before the first copy");
        if (steps.length > FANOUT_STEPS_MAX || steps.some((step) => !decimal(step, U64_MAX)))
          reader.fail("steps is not at most 255 uint64 decimal texts");
        value = steps;
        break;
      }
      default:
        value = readForm(field.kind, reader.object(field.name));
    }
    out[field.name] = value;
  }
  return out;
}

const quoted = (bytes: number) => bytes + 2;
const member = (name: string, bytes: number) => quoted(name.length) + 1 + bytes;
const object = (members: readonly number[]) =>
  2 + members.reduce((sum, bytes) => sum + bytes, 0) + Math.max(0, members.length - 1);
function maxBytes(name: keyof typeof FANOUT_WIRE_FORMS): number {
  return object(
    (FANOUT_WIRE_FORMS[name] as readonly Field[]).map(({ name, kind }) => {
      let bytes: number;
      switch (kind) {
        case "true":
          bytes = 4;
          break;
        case "uint":
          bytes = quoted(20);
          break;
        case "time":
          bytes = quoted(19);
          break;
        case "stream":
          bytes = quoted(STREAM_ID_MAX_BYTES);
          break;
        case "id":
        case "prior_id":
          bytes = quoted(RANDOM_ID_HEX_LENGTH);
          break;
        case "message":
          bytes = quoted(2 * COPY_MESSAGE_ID_MAX_BYTES);
          break;
        case "process":
          bytes = quoted(2 * FANOUT_PROCESS_MAX_BYTES);
          break;
        case "list_text":
          bytes = SESSION_LIST_MAX_BYTES;
          break;
        case "behind_reason":
          bytes = quoted(Math.max(...FANOUT_BEHIND_REASONS.map((reason) => reason.length)));
          break;
        case "digest":
          bytes = quoted(64);
          break;
        case "steps":
          bytes = 2 + FANOUT_STEPS_MAX * quoted(20) + FANOUT_STEPS_MAX - 1;
          break;
        default:
          bytes = maxBytes(kind);
      }
      return member(name, bytes);
    })
  );
}

export const FANOUT_ROW_MAX_BYTES = maxBytes("FanoutRow");
export const FANOUT_PLACE_MAX_BYTES = maxBytes("FanoutPlace");
export const FANOUT_OWNER_MAX_BYTES = maxBytes("FanoutOwner");

export const FANOUT_BEHIND_MAX_BYTES = maxBytes("FanoutBehind");
export const FANOUT_SIGN_MAX_BYTES = maxBytes("FanoutSign");
export const FANOUT_LOSS_MAX_BYTES = maxBytes("FanoutLoss");
function decode<T>(
  name: keyof typeof FANOUT_WIRE_FORMS,
  body: string | Uint8Array,
  max: number
): T {
  return readForm(name, RecordReader.parse(name, body, max)) as T;
}
function encode<T>(name: keyof typeof FANOUT_WIRE_FORMS, value: T, max: number): string {
  const text = JSON.stringify(readForm(name, RecordReader.of(name, value)));
  decode(name, text, max);
  return text;
}

export const decodeFanoutRow = (body: string | Uint8Array): FanoutRow =>
  decode("FanoutRow", body, FANOUT_ROW_MAX_BYTES);
export const encodeFanoutRow = (value: FanoutRow): string =>
  encode("FanoutRow", value, FANOUT_ROW_MAX_BYTES);
export const decodeFanoutPlace = (body: string | Uint8Array): FanoutPlace =>
  decode("FanoutPlace", body, FANOUT_PLACE_MAX_BYTES);
export const encodeFanoutPlace = (value: FanoutPlace): string =>
  encode("FanoutPlace", value, FANOUT_PLACE_MAX_BYTES);
export const decodeFanoutOwner = (body: string | Uint8Array): FanoutOwner =>
  decode("FanoutOwner", body, FANOUT_OWNER_MAX_BYTES);
export const encodeFanoutOwner = (value: FanoutOwner): string =>
  encode("FanoutOwner", value, FANOUT_OWNER_MAX_BYTES);
export function decodeFanoutBehind(body: string | Uint8Array): FanoutBehind {
  const sources = new WeakMap<object, NativeJsonSource>();
  const reader = RecordReader.parse("FanoutBehind", body, FANOUT_BEHIND_MAX_BYTES, sources);
  reader.keys(["log_id", "log_seq", "list", "change", "reason"]);
  const list = reader.value("list");
  const text =
    typeof list === "object" && list !== null
      ? (sources.get(list)?.text ?? JSON.stringify(list))
      : JSON.stringify(list);
  return readForm(
    "FanoutBehind",
    RecordReader.of("FanoutBehind", {
      log_id: reader.value("log_id"),
      log_seq: reader.value("log_seq"),
      list: text,
      change: reader.value("change"),
      reason: reader.value("reason"),
    })
  ) as unknown as FanoutBehind;
}
export function encodeFanoutBehind(value: FanoutBehind): string {
  readForm("FanoutBehind", RecordReader.of("FanoutBehind", value));
  const text = `{"log_id":${JSON.stringify(value.log_id)},"log_seq":${JSON.stringify(value.log_seq)},"list":${value.list},"change":${JSON.stringify(value.change)},"reason":${JSON.stringify(value.reason)}}`;
  decodeFanoutBehind(text);
  return text;
}
export const decodeFanoutSign = (body: string | Uint8Array): FanoutSign =>
  decode("FanoutSign", body, FANOUT_SIGN_MAX_BYTES);
export const encodeFanoutSign = (value: FanoutSign): string =>
  encode("FanoutSign", value, FANOUT_SIGN_MAX_BYTES);
export const decodeFanoutLoss = (body: string | Uint8Array): FanoutLoss =>
  decode("FanoutLoss", body, FANOUT_LOSS_MAX_BYTES);
export const encodeFanoutLoss = (value: FanoutLoss): string =>
  encode("FanoutLoss", value, FANOUT_LOSS_MAX_BYTES);
