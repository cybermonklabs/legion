import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { storeId } from "./envoy-native-session-call";
import type { NativeJsonSource } from "./envoy-native-text";

export const ENVOY_TRANSFER_LEFT_MAX_BYTES = 16 * 1024;
export const ENVOY_TRANSFER_LEFT_NAMES = 20;
export const ENVOY_TRANSFER_LEFT_NAME_MAX_BYTES = 256;

export interface EnvoyTransferEndOwed {
  readonly stay: number;
  readonly log_id?: string;
  readonly log_seq?: number;
}

export interface EnvoyTransferLeft {
  readonly known: boolean;
  readonly messages?: number;
  readonly oldest_at?: string;
  readonly sessions?: readonly string[];
  readonly more_sessions?: number;
  readonly senders?: readonly string[];
  readonly more_senders?: true;
  readonly subagents?: readonly string[];
  readonly more_subagents?: number;
}

export interface EnvoyTransferBack {
  readonly end_owed?: EnvoyTransferEndOwed;
  readonly unread_since?: string;
  readonly left?: EnvoyTransferLeft;
  readonly went_to?: { readonly session: string; readonly since: string };
  readonly places?: { readonly since: string; readonly until?: string };
}

const LEFT_COUNTS = [
  "messages",
  "oldest_at",
  "sessions",
  "more_sessions",
  "senders",
  "more_senders",
];

function present<Key extends string, Value>(
  reader: RecordReader,
  key: Key,
  read: (key: Key) => Value
): { readonly [name in Key]?: Value } {
  return (reader.has(key) ? { [key]: read(key) } : {}) as { readonly [name in Key]?: Value };
}

function decodeEndOwed(reader: RecordReader): EnvoyTransferEndOwed {
  reader.keys(["stay"], ["log_id", "log_seq"]);
  if (reader.has("log_id") !== reader.has("log_seq")) {
    reader.fail("log_id and log_seq come together");
  }
  return {
    stay: reader.integer("stay"),
    ...present(reader, "log_id", (key) => storeId(reader, key)),
    ...present(reader, "log_seq", (key) => reader.integer(key, JSON_SEQUENCE_MAX, 1)),
  };
}

function decodeLeft(reader: RecordReader): EnvoyTransferLeft {
  reader.keys(["known"], [...LEFT_COUNTS, "subagents", "more_subagents"]);
  const names = (key: string) => {
    const values = reader.array(key);
    if (values.length === 0) reader.fail(`${key} is empty, which its absence says`);
    if (values.length > ENVOY_TRANSFER_LEFT_NAMES) {
      reader.fail(`${key} names more than ${ENVOY_TRANSFER_LEFT_NAMES}`);
    }
    return values.map((value) =>
      RecordReader.of(reader.what, { [key]: value }).text(
        key,
        ENVOY_TRANSFER_LEFT_NAME_MAX_BYTES,
        true
      )
    );
  };
  const more = (key: string) => reader.integer(key, JSON_SEQUENCE_MAX, 1);
  const subagents = {
    ...present(reader, "subagents", names),
    ...present(reader, "more_subagents", more),
  };
  if (!reader.boolean("known")) {
    for (const key of LEFT_COUNTS) {
      if (reader.has(key)) reader.fail(`${key} beside a count that nobody has`);
    }
    return { known: false, ...subagents };
  }
  const messages = reader.required(["messages"]).integer("messages");
  if (messages > 0 !== reader.has("oldest_at")) {
    reader.fail("messages and oldest_at do not agree");
  }
  return {
    known: true,
    messages,
    ...present(reader, "oldest_at", (key) => reader.time(key)),
    ...present(reader, "sessions", names),
    ...present(reader, "more_sessions", more),
    ...present(reader, "senders", names),
    ...(reader.flag("more_senders") ? { more_senders: true } : {}),
    ...subagents,
  };
}

export function decodeTransferBack(
  reader: RecordReader,
  ends: "required" | "refused" | "optional",
  sources: WeakMap<object, NativeJsonSource>
): EnvoyTransferBack {
  reader.keys([], ["end_owed", "unread_since", "left", "went_to", "places"]);
  if (reader.names().length === 0) reader.fail("back is empty, which its absence says");
  const back: EnvoyTransferBack = {
    ...present(reader, "end_owed", (key) => decodeEndOwed(reader.object(key))),
    ...present(reader, "unread_since", (key) => reader.time(key)),
    ...present(reader, "left", (key) => decodeLeft(reader.object(key))),
    ...present(reader, "went_to", (key) => {
      const wentTo = reader.object(key).keys(["session", "since"]);
      return { session: wentTo.session("session"), since: wentTo.time("since") };
    }),
    ...present(reader, "places", (key) => {
      const places = reader.object(key).keys(["since"], ["until"]);
      if (ends === "required") places.required(["until"]);
      if (ends === "refused" && places.has("until")) {
        places.fail("places with until before the record is closed");
      }
      return { since: places.time("since"), ...present(places, "until", (at) => places.time(at)) };
    }),
  };
  const left = sources.get(reader.value("left") as object)?.text ?? "";
  if (utf8Bytes(left) > ENVOY_TRANSFER_LEFT_MAX_BYTES) {
    reader.fail(`left of more than ${ENVOY_TRANSFER_LEFT_MAX_BYTES} bytes`);
  }
  return back;
}

export function transferBackWire({
  end_owed,
  unread_since,
  left,
  went_to,
  places,
}: EnvoyTransferBack) {
  return {
    end_owed: end_owed && {
      stay: end_owed.stay,
      log_id: end_owed.log_id,
      log_seq: end_owed.log_seq,
    },
    unread_since,
    left: left && {
      known: left.known,
      messages: left.messages,
      oldest_at: left.oldest_at,
      sessions: left.sessions,
      more_sessions: left.more_sessions,
      senders: left.senders,
      more_senders: left.more_senders,
      subagents: left.subagents,
      more_subagents: left.more_subagents,
    },
    went_to: went_to && { session: went_to.session, since: went_to.since },
    places: places && { since: places.since, until: places.until },
  };
}
