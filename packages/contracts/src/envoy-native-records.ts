import { TMUX_LAYOUT_MAX } from "./dispatch-api-constants";
import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { envoyTopicDigest } from "./envoy-native-context-records";
import { textDigest } from "./envoy-native-digest";
import { isStreamId, JSON_SEQUENCE_MAX, parseCanonicalTime } from "./envoy-native-frames";
import {
  ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_PRESENCE_BUCKET,
  ENVOY_TRANSFERS_BUCKET,
  isContextId,
  isLegacySessionId,
  isNativeSessionId,
  JETSTREAM_DIRECT_GET_PREFIX,
  KV_STREAM_PREFIX,
  parseSessionMailboxSubject,
} from "./envoy-native-subjects";
import {
  BASE64URL_ALPHABET,
  base64,
  GO_SPACE_CLASS,
  isDigestHex,
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  readNativeJson,
  textBytes,
} from "./envoy-native-text";
import { sha256Hex } from "./sha256";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The records of Envoy's native delivery that services, Dispatch, the daemon and the client
 * libraries share: a client instance's presence in `envoy_presence`, a session's positions in
 * `envoy_session_positions` and a session's transfer state and its topic keys in `envoy_transfers`,
 * with their keys and the predecessor-progress key of `envoy_session_positions`. Each is a JSON
 * object with snake_case names. A decoder here refuses an unknown protocol version, a missing
 * field, a field it does not know and a value past its bound; the Go twins in
 * `packages/envoy/listenerwire/native` (`presence.go`, `position.go`, `transfer.go`) encode the
 * same objects in one fixed field order, and the presence, native position and transfer encoders
 * here write the same bytes. A transfer state is JSON in the rules of the context records (`v`
 * first, no white space, digests of 64 lowercase hexadecimal characters, ids of 32, whole numbers
 * in decimal, times as their canonical RFC 3339 text in UTC, and every other string a word of this
 * module). `fixtures/envoy-native/presence.json`, `position.json` and `transfer.json` hold both
 * languages to the same bytes. Every constant here is written into Go by
 * `scripts/gen-go-envoy-native-records.ts`.
 */

/** The protocol version each record carries; a decoder refuses any other. */
export const ENVOY_PRESENCE_PROTOCOL = 1;
export const ENVOY_POSITION_PROTOCOL = 1;
/** The version a transfer state carries in `v`; a decoder refuses any other. */
export const ENVOY_TRANSFER_VERSION = 1;

/** The presence key's instance token for a client that sent no instance id: base64url of any
 *  bytes is never one character, so no encoded id is this. */
export const ENVOY_PRESENCE_MISSING_INSTANCE = "_" as const;
/** The position key of a session's legacy path, `<sid>.legacy`; a context id is never this. */
export const ENVOY_LEGACY_POSITION_TOKEN = "legacy" as const;
/** The first token of a native context's position key, `n.<pkey>`, and of a predecessor-progress
 *  key, `p.<pred>`, each followed by a digest of 64 lowercase hexadecimal characters. A legacy key
 *  is `<sid>.legacy`, and `legacy` is no digest, so no legacy key is one of these. */
export const ENVOY_NATIVE_POSITION_KEY_TOKEN = "n" as const;
export const ENVOY_PREDECESSOR_PROGRESS_KEY_TOKEN = "p" as const;
/** The domain tags of the digests those keys hold (`textDigest`): `<pkey>` over the session id and
 *  the context id, and `<pred>` over the successor's session id and context id and the
 *  predecessor's session id. */
export const ENVOY_POSITION_KEY_TAG = "envoy-position-key-v1" as const;
export const ENVOY_PREDECESSOR_PROGRESS_KEY_TAG = "envoy-pred-progress-v1" as const;

/** Why the last write of a native position advanced it: a handled copy, a repeat answered
 *  `already-applied`, a refusal after its dead letter, a gap, a transfer, the context's
 *  registration, whose write holds the register answer's watermark and `registration_seq` before
 *  the context handles its first copy, or an accounted write. An accounted write handles nothing:
 *  it advances `read_seq`, and `mailbox_seq` with it after activation, past copies the merged view
 *  excludes or past a marker that carries nothing for the host, or it moves only the watermark,
 *  `accounted_seq` and `accounted_at`. It keeps `source_stream_id` and `source_seq`, and counts as
 *  neither a receipt nor a refusal. */
export const ENVOY_POSITION_OUTCOMES = [
  "handled",
  "repeat",
  "refused",
  "gap",
  "transfer",
  "registered",
  "accounted",
] as const;
export type EnvoyPositionOutcome = (typeof ENVOY_POSITION_OUTCOMES)[number];

/** The states of a session's transfer key, in the order a forward move writes them, and the
 *  state a move back writes last. */
export const ENVOY_TRANSFER_STATES = [
  "prepared",
  "committed",
  "open",
  "activated",
  "aborted",
] as const;
export type EnvoyTransferState = (typeof ENVOY_TRANSFER_STATES)[number];

/** The reason of the Cipher transition a move appends: this prefix, then the transfer id. */
export const ENVOY_TRANSFER_REASON_PREFIX = "envoy-transfer:" as const;

/** The name of a transfer's target profile: one of Cipher's two delivery profiles. */
export const ENVOY_TRANSFER_PROFILES = ["legacy", "native"] as const;
export type EnvoyTransferProfileName = (typeof ENVOY_TRANSFER_PROFILES)[number];

/**
 * Why a committed transfer's start is the source stream's retained start rather than the legacy
 * consumer's acknowledgement floor, the word its `reason` names beside `floor_unknown`: no legacy
 * consumer of the session stands on the server, so no server record holds its floor
 * (`consumer_missing`); the floor is below the source stream's first retained sequence, so mail
 * after it may have expired unread (`expired`); or the source stream's identity is no longer the
 * one the floor was recorded under, so a restore may have reused the sequences at and below it
 * (`stream_replaced`).
 */
export const ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS = [
  "consumer_missing",
  "expired",
  "stream_replaced",
] as const;
export type EnvoyTransferFloorUnknownReason = (typeof ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS)[number];

/** The first token of a transfer's topic key, `t.<tkey>.<topic>`. A transfer key is a session id
 *  alone, one token, so no transfer key is a topic key. */
export const ENVOY_TRANSFER_TOPIC_KEY_TOKEN = "t" as const;
/** The domain tag of a transfer's tkey (`textDigest`) over the session id and the transfer id. */
export const ENVOY_TRANSFER_KEY_TAG = "envoy-transfer-key-v1" as const;
/** The most followed subjects a committed transfer names: a context's topic limit. */
export const ENVOY_TRANSFER_MAX_TOPICS = 256;
/** The longest role-side cut's identity, in bytes of visible ASCII. */
export const ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES = 256;

/**
 * The bound of each presence field, in UTF-8 bytes unless it says otherwise. Each text field also
 * holds no control character, so its JSON is at most twice its bytes and two quotes.
 */
export const ENVOY_PRESENCE_LIMITS = {
  /** ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES: twice the 32 hexadecimal characters every client mints
   *  (`newClientInstanceID` in `@legion/envoy-client`'s transport). */
  client_instance_id: ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES,
  /** npm's limit on a package name. */
  plugin: 214,
  /** node-semver's limit on a version. */
  plugin_version: 256,
  /** The longest listener machine id (`bus.CheckListenerMachineID`: `listener-<id>` within NATS's
   *  255-byte consumer name). */
  machine_id: 246,
  /** The longest DNS name. */
  host: 253,
  /** Linux's PATH_MAX. */
  dir: 4096,
  /** One line a person reads in a listing of sessions. */
  title: 1024,
  /** One capability word (`DELIVERY_CAPABILITIES`, `SHELL_INPUT_CAPABILITY`). */
  capability: 32,
  /** How many capability words one presence names. */
  capabilities: 16,
  /** Each name and id of a tmux place but its layout. */
  tmux_name: 256,
  /** A tmux place's layout: `TMUX_LAYOUT_MAX`, past which the client already drops it. */
  tmux_layout: TMUX_LAYOUT_MAX,
  /** A window's or pane's index, a C int in tmux. */
  tmux_index: 2_147_483_647,
} as const;

/**
 * The encoded maxima of a transfer's states, in the context records' JSON rules, where a number
 * takes at most 20 digits and a time 30 characters:
 * - a `committed` state, 41,880 bytes, the size with the session id at its bound as a subject
 *   token, SUBJECT_MAX_BYTES (4,032 bytes), each byte written as JSON's longest escape (`\u00xx`),
 *   and the digests of ENVOY_TRANSFER_MAX_TOPICS followed subjects:
 *   `{"v":1,"state":"committed","transfer":…,"session":…,"source_stream":…,"profile":{"name":"native","version":…},"start":…,"floor_unknown":true,"reason":…,"topics":[…],"transition":{"place":…,"link":…,"at":…}}`.
 *   All of it but the reason word and the topic digests is 24,696 bytes, the topic digests 17,151
 *   (66 bytes each and a comma between two), and that leaves 33 for the reason word. A session id
 *   holds no character JSON escapes and is at most ENVOY_NATIVE_SESSION_ID_MAX_BYTES, and the
 *   longest word of ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS is 16 bytes, so no state written here
 *   comes near it;
 * - an `activated` state, 42,406 bytes: the committed maximum, whose state word is as long, and the
 *   526 bytes of `,"role_cut":…` with a cut of ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES, each byte written
 *   as two (a quote or a backslash);
 * - an `open` state, 42,401 bytes: the activated maximum less the five bytes by which `open` is
 *   shorter than `activated`.
 * A `prepared` or `aborted` state holds a subset of a committed one's fields. ENVOY_TRANSFER_MAX_BYTES
 * is the largest of them, past which no state is read: the most a transfer key's value holds.
 */
export const ENVOY_TRANSFER_COMMITTED_MAX_BYTES = 41_880;
export const ENVOY_TRANSFER_ACTIVATED_MAX_BYTES =
  ENVOY_TRANSFER_COMMITTED_MAX_BYTES +
  `,"role_cut":""`.length +
  2 * ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES;
export const ENVOY_TRANSFER_OPEN_MAX_BYTES =
  ENVOY_TRANSFER_ACTIVATED_MAX_BYTES - ("activated".length - "open".length);
export const ENVOY_TRANSFER_MAX_BYTES = ENVOY_TRANSFER_ACTIVATED_MAX_BYTES;

/** A role-side cut's identity: visible ASCII alone. */
export const ENVOY_VISIBLE_ASCII_PATTERN = /^[\x21-\x7e]+$/;
/** One capability word a session advertises (`aside`, `btw`, `steer`, `shell-input`). */
export const ENVOY_CAPABILITY_PATTERN = /^[a-z][a-z0-9-]*$/;
/** Go's zero time, which a Go record writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";
/** A character no followed subject holds: a control character as Go's `unicode.IsControl` reads
 *  one, or white space as its `unicode.IsSpace` does. */
const BLANK_OR_CONTROL = new RegExp(`[\\p{Cc}${GO_SPACE_CLASS}]`, "u");
/** The field a presence or position names its protocol version in, and the one a record in the
 *  context records' JSON rules, a transfer state, names its version in. */
const PROTOCOL_FIELD = "protocol";
const VERSION_FIELD = "v";

type Fields = Record<string, unknown>;

/** U+2028 and U+2029, which Go's encoding/json escapes in every string and JSON.stringify writes
 *  as they are. */
const LINE_SEPARATORS = /[\u2028\u2029]/g;

/**
 * `wire`, a record's fields in its Go wire struct's order, as Go's `encodeRecord` (`records.go`)
 * writes it: encoding/json with HTML escaping off and no trailing newline. JSON.stringify writes
 * the same text for every value a record holds (the fields in the order they were set, an
 * undefined one left out, whole numbers in decimal, and each string with `\"`, `\\`, `\b`, `\f`,
 * `\n`, `\r`, `\t`, every other code point below U+0020 as `\u00xx` in lowercase hexadecimal, and
 * `<`, `>` and `&` as they are), but for U+2028 and U+2029, which only a string can hold and Go
 * escapes. A lone surrogate, which has no UTF-8 encoding and which Go refuses, comes out as its
 * escape, which every decoder here refuses.
 */
function encodeRecord(wire: Fields): string {
  return JSON.stringify(wire).replace(LINE_SEPARATORS, (separator) =>
    separator === "\u2028" ? "\\u2028" : "\\u2029"
  );
}

class RecordReader {
  private constructor(
    readonly what: string,
    private readonly fields: Fields
  ) {}

  static parse(what: string, text: string, maxBytes?: number): RecordReader {
    if (maxBytes !== undefined && utf8Bytes(text) > maxBytes) {
      throw new Error(`${what}: an encoding longer than ${maxBytes} bytes`);
    }
    let value: unknown;
    try {
      value = readNativeJson(text);
    } catch (error) {
      throw new Error(`${what}: not JSON: ${(error as Error).message}`);
    }
    return RecordReader.of(what, value);
  }

  static of(what: string, value: unknown): RecordReader {
    if (typeof value !== "object" || value === null || Array.isArray(value)) {
      throw new Error(`${what}: not a JSON object`);
    }
    return new RecordReader(what, value as Fields);
  }

  fail(reason: string): never {
    throw new Error(`${this.what}: ${reason}`);
  }

  /** Refuses a field outside required and optional, and a missing required one. */
  keys(required: readonly string[], optional: readonly string[] = []): this {
    for (const key of Object.keys(this.fields)) {
      if (!required.includes(key) && !optional.includes(key)) this.fail(`unknown field ${key}`);
    }
    for (const key of required) {
      if (!(key in this.fields)) this.fail(`missing field ${key}`);
    }
    return this;
  }

  has(key: string): boolean {
    return key in this.fields;
  }

  protocol(version: number): void {
    const value = this.fields[PROTOCOL_FIELD];
    if (value !== version) this.fail(`unknown protocol version ${JSON.stringify(value)}`);
  }

  /** Refuses a record in the context records' JSON rules whose `v` is not `version`. */
  version(version: number): void {
    const value = this.fields[VERSION_FIELD];
    if (value !== version) this.fail(`unknown version ${JSON.stringify(value)}`);
  }

  /** A text field: well-formed, with no control character, of at most max bytes. */
  text(key: string, max: number, nonEmpty = false): string {
    const value = this.fields[key];
    if (typeof value !== "string") this.fail(`${key} is not a string`);
    if (!isWellFormedText(value) || hasControlCharacter(value)) {
      this.fail(`${key} holds a control character or no UTF-8 encoding`);
    }
    if (utf8Bytes(value) > max) this.fail(`${key} is longer than ${max} bytes`);
    if (nonEmpty && value === "") this.fail(`${key} is empty`);
    return value;
  }

  matching(key: string, valid: (value: string) => boolean, what: string): string {
    const value = this.fields[key];
    if (typeof value !== "string" || !valid(value)) this.fail(`${key} is not ${what}`);
    return value;
  }

  /** One word of `values`. */
  oneOf<T extends string>(key: string, values: readonly T[]): T {
    const value = this.fields[key];
    if (!(values as readonly unknown[]).includes(value)) {
      this.fail(`${key} ${JSON.stringify(value)} is none of ${values.join(", ")}`);
    }
    return value as T;
  }

  /** A field of visible ASCII alone, of at most max bytes. */
  visibleText(key: string, max: number, what: string): string {
    return this.matching(
      key,
      (value) => value.length <= max && ENVOY_VISIBLE_ASCII_PATTERN.test(value),
      what
    );
  }

  streamIdentity(key: string): string {
    return this.matching(key, isStreamId, "a stream identity");
  }

  /** A session id of the native path, which presence and a transfer name. */
  session(key: string): string {
    return this.matching(key, isNativeSessionId, "a session id of the native path");
  }

  /** A whole number from 0 to max. */
  integer(key: string, max = JSON_SEQUENCE_MAX): number {
    const value = this.fields[key];
    if (!isWholeNumber(value, max)) this.fail(`${key} is not a whole number from 0 to ${max}`);
    return value;
  }

  boolean(key: string): boolean {
    const value = this.fields[key];
    if (typeof value !== "boolean") this.fail(`${key} is not true or false`);
    return value;
  }

  /** A time's canonical text (`parseCanonicalTime`) other than Go's zero time. */
  time(key: string): string {
    return this.matching(
      key,
      (value) => value !== GO_ZERO_TIME && parseCanonicalTime(value) !== undefined,
      "a canonical RFC 3339 time in UTC"
    );
  }

  array(key: string): readonly unknown[] {
    const value = this.fields[key];
    if (!Array.isArray(value)) this.fail(`${key} is not a list`);
    return value;
  }

  object(key: string): RecordReader {
    return RecordReader.of(`${this.what} ${key}`, this.fields[key]);
  }
}

/** `sid`, refused unless it is a session id of the native path. */
function sessionId(sid: string): string {
  if (!isNativeSessionId(sid)) {
    throw new Error(`not a session id of the native path: ${JSON.stringify(sid)}`);
  }
  return sid;
}

/** `ctx`, refused unless it is a context id. */
function contextId(ctx: string): string {
  if (!isContextId(ctx)) throw new Error(`not a context id: ${JSON.stringify(ctx)}`);
  return ctx;
}

/** A tmux place as a presence carries it, in the names every side of the listener's hop uses. */
export interface EnvoyTmuxPlace {
  readonly socket: string;
  readonly server_pid: string;
  readonly session_name: string;
  readonly window_id: string;
  readonly window_index: number;
  readonly window_name: string;
  readonly pane_id: string;
  readonly pane_index: number;
  readonly layout?: string;
  readonly zoomed: boolean;
}

/**
 * One client instance's presence: the stable instance, or `instance_missing` for a client that
 * sent none, the session's metadata of the listener's session record (`SessionEntry`), the plugin
 * and its version, and the protocol. No field is a time: a reader takes a presence's age from the
 * entry's server-stored time.
 */
export interface EnvoyPresence {
  readonly protocol: typeof ENVOY_PRESENCE_PROTOCOL;
  readonly session_id: string;
  readonly client_instance_id: string;
  readonly instance_missing: boolean;
  readonly plugin: string;
  readonly plugin_version: string;
  readonly machine_id: string;
  readonly host: string;
  readonly dir: string;
  readonly title: string;
  readonly capabilities: readonly string[];
  readonly tmux_place?: EnvoyTmuxPlace;
}

/** The presence key of a session's client instance: `<sid>.<base64url of the id's UTF-8, no
 *  padding>`, and `<sid>._` for a client that sent no id, for which no id is made up. */
export function envoyPresenceKey(sid: string, clientInstanceId: string): string {
  sessionId(sid);
  if (clientInstanceId === "") return `${sid}.${ENVOY_PRESENCE_MISSING_INSTANCE}`;
  RecordReader.of("presence key", { client_instance_id: clientInstanceId }).text(
    "client_instance_id",
    ENVOY_PRESENCE_LIMITS.client_instance_id
  );
  return `${sid}.${base64(textBytes(clientInstanceId), BASE64URL_ALPHABET, false)}`;
}

/** The subject of a client instance's presence key in the `envoy_presence` bucket,
 *  `$KV.envoy_presence.<envoyPresenceKey>`: the missing-instance key's for an empty
 *  `clientInstanceId`. The Go twin is `native.PresenceKeySubject`. */
export function presenceKeySubject(sid: string, clientInstanceId: string): string {
  return `$KV.${ENVOY_PRESENCE_BUCKET}.${envoyPresenceKey(sid, clientInstanceId)}`;
}

function decodeTmuxPlace(reader: RecordReader): EnvoyTmuxPlace {
  reader.keys(
    [
      "socket",
      "server_pid",
      "session_name",
      "window_id",
      "window_index",
      "window_name",
      "pane_id",
      "pane_index",
      "zoomed",
    ],
    ["layout"]
  );
  const name = ENVOY_PRESENCE_LIMITS.tmux_name;
  const index = ENVOY_PRESENCE_LIMITS.tmux_index;
  return {
    socket: reader.text("socket", name, true),
    server_pid: reader.text("server_pid", name, true),
    session_name: reader.text("session_name", name, true),
    window_id: reader.text("window_id", name, true),
    window_index: reader.integer("window_index", index),
    window_name: reader.text("window_name", name),
    pane_id: reader.text("pane_id", name, true),
    pane_index: reader.integer("pane_index", index),
    ...(reader.has("layout")
      ? { layout: reader.text("layout", ENVOY_PRESENCE_LIMITS.tmux_layout, true) }
      : {}),
    zoomed: reader.boolean("zoomed"),
  };
}

export function decodeEnvoyPresence(text: string): EnvoyPresence {
  const reader = RecordReader.parse("presence", text).keys(
    [
      "protocol",
      "session_id",
      "client_instance_id",
      "instance_missing",
      "plugin",
      "plugin_version",
      "machine_id",
      "host",
      "dir",
      "title",
      "capabilities",
    ],
    ["tmux_place"]
  );
  reader.protocol(ENVOY_PRESENCE_PROTOCOL);
  const sid = reader.session("session_id");
  const limits = ENVOY_PRESENCE_LIMITS;
  const clientInstanceId = reader.text("client_instance_id", limits.client_instance_id);
  const instanceMissing = reader.boolean("instance_missing");
  if (instanceMissing !== (clientInstanceId === "")) {
    reader.fail("instance_missing must be true exactly when client_instance_id is empty");
  }
  const capabilities = reader.array("capabilities");
  if (capabilities.length > limits.capabilities) {
    reader.fail(`capabilities names more than ${limits.capabilities}`);
  }
  for (const capability of capabilities) {
    if (
      typeof capability !== "string" ||
      capability.length > limits.capability ||
      !ENVOY_CAPABILITY_PATTERN.test(capability)
    ) {
      reader.fail(`capabilities holds ${JSON.stringify(capability)}, which is no capability word`);
    }
  }
  return {
    protocol: ENVOY_PRESENCE_PROTOCOL,
    session_id: sid,
    client_instance_id: clientInstanceId,
    instance_missing: instanceMissing,
    plugin: reader.text("plugin", limits.plugin),
    plugin_version: reader.text("plugin_version", limits.plugin_version),
    machine_id: reader.text("machine_id", limits.machine_id),
    host: reader.text("host", limits.host),
    dir: reader.text("dir", limits.dir),
    title: reader.text("title", limits.title),
    capabilities: capabilities as string[],
    ...(reader.has("tmux_place")
      ? { tmux_place: decodeTmuxPlace(reader.object("tmux_place")) }
      : {}),
  };
}

/**
 * Writes `presence` as the bucket stores it: the bytes `native.EncodePresence` writes, in its wire
 * struct's field order, with `tmux_place` left out when absent and its `layout` when absent or
 * empty, as Go's `omitempty` leaves them out. It refuses what decodeEnvoyPresence refuses, so no
 * writer stores a presence a reader cannot read.
 */
export function encodeEnvoyPresence(presence: EnvoyPresence): string {
  const place = presence.tmux_place;
  const text = encodeRecord({
    protocol: presence.protocol,
    session_id: presence.session_id,
    client_instance_id: presence.client_instance_id,
    instance_missing: presence.instance_missing,
    plugin: presence.plugin,
    plugin_version: presence.plugin_version,
    machine_id: presence.machine_id,
    host: presence.host,
    dir: presence.dir,
    title: presence.title,
    capabilities: presence.capabilities,
    tmux_place:
      place === undefined
        ? undefined
        : {
            socket: place.socket,
            server_pid: place.server_pid,
            session_name: place.session_name,
            window_id: place.window_id,
            window_index: place.window_index,
            window_name: place.window_name,
            pane_id: place.pane_id,
            pane_index: place.pane_index,
            layout: place.layout === "" ? undefined : place.layout,
            zoomed: place.zoomed,
          },
  });
  decodeEnvoyPresence(text);
  return text;
}

/** A session's legacy position: the source stream's identity and the session's source position
 *  on it, which only the listener's durable acknowledgements advance. */
export interface EnvoyLegacyPosition {
  readonly protocol: typeof ENVOY_POSITION_PROTOCOL;
  readonly source_stream_id: string;
  readonly source_seq: number;
}

/**
 * A native context's position, each field as the parent design's "Context admission and
 * eligibility" gives it: the mailbox stream's identity and the context's mailbox subject, the last
 * copy handled from it (`mailbox_seq`), the registration in force (`registration_seq`, the
 * sequence its commit's record landed at in ENVOY_NOTIFICATIONS, and `registration_stream`, the
 * SHA-256 of the identity of ENVOY_NOTIFICATIONS it landed under, 64 lowercase hexadecimal
 * characters), the merged view's cursor (`read_seq`, valid only for that registration), the
 * highest source handled (`source_stream_id`, `source_seq`: empty and 0 together before the
 * context handles its first copy, and neither alone), the retention watermark (`accounted_seq`, and
 * `accounted_at`, a catch-up service time, absent until the first watermark), why the last write
 * advanced it (`outcome`) and the repeats it counted.
 */
export interface EnvoyNativePosition {
  readonly protocol: typeof ENVOY_POSITION_PROTOCOL;
  readonly mailbox_stream_id: string;
  readonly mailbox_subject: string;
  readonly mailbox_seq: number;
  readonly registration_seq: number;
  readonly registration_stream: string;
  readonly read_seq: number;
  readonly source_stream_id: string;
  readonly source_seq: number;
  readonly accounted_seq: number;
  readonly accounted_at?: string;
  readonly outcome: EnvoyPositionOutcome;
  readonly repeats: number;
}

/** A session's legacy position key, `<sid>.legacy`, of a session id of the legacy path, at most
 *  ENVOY_SESSION_ID_MAX_BYTES bytes. */
export function envoyLegacyPositionKey(sid: string): string {
  if (!isLegacySessionId(sid)) {
    throw new Error(`not a session id of the legacy path: ${JSON.stringify(sid)}`);
  }
  return `${sid}.${ENVOY_LEGACY_POSITION_TOKEN}`;
}

/**
 * A native context's position key, `n.<pkey>`, where `<pkey>` is `textDigest` of
 * ENVOY_POSITION_KEY_TAG over the session id and the context id: 66 bytes, and 94 as a subject
 * (`nativePositionKeySubject`), whatever the session id's length. A reader computes it from the
 * session and context it reads for.
 */
export function envoyNativePositionKey(sid: string, ctx: string): string {
  const pkey = textDigest(ENVOY_POSITION_KEY_TAG, [sessionId(sid), contextId(ctx)]);
  return `${ENVOY_NATIVE_POSITION_KEY_TOKEN}.${pkey}`;
}

/**
 * The predecessor-progress key of a successor's context through one predecessor, `p.<pred>`, where
 * `<pred>` is `textDigest` of ENVOY_PREDECESSOR_PROGRESS_KEY_TAG over the successor's session id
 * `sid`, its context id `ctx` and the predecessor's session id `predecessor`, in that order: 66
 * bytes, and 94 as a subject (`predecessorProgressKeySubject`), whatever the two session ids'
 * lengths. A reader computes it from the successor's session and context and the predecessor.
 */
export function envoyPredecessorProgressKey(sid: string, ctx: string, predecessor: string): string {
  const pred = textDigest(ENVOY_PREDECESSOR_PROGRESS_KEY_TAG, [
    sessionId(sid),
    contextId(ctx),
    sessionId(predecessor),
  ]);
  return `${ENVOY_PREDECESSOR_PROGRESS_KEY_TOKEN}.${pred}`;
}

/** The subject of a session's legacy position key in the `envoy_session_positions` bucket,
 *  `$KV.envoy_session_positions.<sid>.legacy`. The Go twin is `native.LegacyPositionKeySubject`. */
export function legacyPositionKeySubject(sid: string): string {
  return `$KV.${ENVOY_POSITIONS_BUCKET}.${envoyLegacyPositionKey(sid)}`;
}

/** The subject of a native context's position key in the `envoy_session_positions` bucket,
 *  `$KV.envoy_session_positions.n.<pkey>`, 94 bytes. The Go twin is
 *  `native.NativePositionKeySubject`. */
export function nativePositionKeySubject(sid: string, ctx: string): string {
  return `$KV.${ENVOY_POSITIONS_BUCKET}.${envoyNativePositionKey(sid, ctx)}`;
}

/** The direct get a session reads its own native position by,
 *  `$JS.API.DIRECT.GET.KV_envoy_session_positions.$KV.envoy_session_positions.n.<pkey>`, 140 bytes.
 *  The Go twin is `native.NativePositionDirectGetSubject`. */
export function nativePositionDirectGetSubject(sid: string, ctx: string): string {
  return `${JETSTREAM_DIRECT_GET_PREFIX}${KV_STREAM_PREFIX}${ENVOY_POSITIONS_BUCKET}.${nativePositionKeySubject(sid, ctx)}`;
}

/** The subject of a predecessor-progress key in the `envoy_session_positions` bucket,
 *  `$KV.envoy_session_positions.p.<pred>`, 94 bytes. The Go twin is
 *  `native.PredecessorProgressKeySubject`. */
export function predecessorProgressKeySubject(
  sid: string,
  ctx: string,
  predecessor: string
): string {
  return `$KV.${ENVOY_POSITIONS_BUCKET}.${envoyPredecessorProgressKey(sid, ctx, predecessor)}`;
}

/**
 * The `registration_stream` a native position names for `identity`, the identity of
 * ENVOY_NOTIFICATIONS under which the registration's commit record landed: the SHA-256 of the
 * identity's bytes as 64 lowercase hexadecimal characters, with no domain tag and no length prefix
 * (`sha256Hex`, as `envoyTransferDigest` hashes), so catch-up and both native libraries name one
 * stream by one digest. Throws for an identity that is no stream identity (`isStreamId`). The Go
 * twin is `native.RegistrationStream`.
 */
export function registrationStream(identity: string): string {
  if (!isStreamId(identity)) throw new Error(`not a stream identity: ${JSON.stringify(identity)}`);
  return sha256Hex(textBytes(identity));
}

export function decodeEnvoyLegacyPosition(text: string): EnvoyLegacyPosition {
  const reader = RecordReader.parse("legacy position", text).keys([
    "protocol",
    "source_stream_id",
    "source_seq",
  ]);
  reader.protocol(ENVOY_POSITION_PROTOCOL);
  return {
    protocol: ENVOY_POSITION_PROTOCOL,
    source_stream_id: reader.streamIdentity("source_stream_id"),
    source_seq: reader.integer("source_seq"),
  };
}

export function decodeEnvoyNativePosition(text: string): EnvoyNativePosition {
  const reader: RecordReader = RecordReader.parse("native position", text).keys(
    [
      "protocol",
      "mailbox_stream_id",
      "mailbox_subject",
      "mailbox_seq",
      "registration_seq",
      "registration_stream",
      "read_seq",
      "source_stream_id",
      "source_seq",
      "accounted_seq",
      "outcome",
      "repeats",
    ],
    ["accounted_at"]
  );
  reader.protocol(ENVOY_POSITION_PROTOCOL);
  const mailbox = reader.matching(
    "mailbox_subject",
    (value) => parseSessionMailboxSubject(value) !== undefined,
    "a session context's mailbox"
  );
  const outcome = reader.oneOf("outcome", ENVOY_POSITION_OUTCOMES);
  const accountedSeq = reader.integer("accounted_seq");
  const accountedAt = reader.has("accounted_at") ? reader.time("accounted_at") : undefined;
  if (accountedSeq > 0 && accountedAt === undefined) {
    reader.fail("accounted_seq is above 0 with no accounted_at");
  }
  const sourceStreamId = reader.matching(
    "source_stream_id",
    (value) => value === "" || isStreamId(value),
    "a stream identity or empty"
  );
  const sourceSeq = reader.integer("source_seq");
  // A context that has handled no copy yet names no source: an empty source_stream_id and
  // source_seq 0, which only come together.
  if ((sourceStreamId === "") !== (sourceSeq === 0)) {
    reader.fail(
      "source_stream_id is empty exactly when source_seq is 0, for a context that has handled no copy yet"
    );
  }
  return {
    protocol: ENVOY_POSITION_PROTOCOL,
    mailbox_stream_id: reader.streamIdentity("mailbox_stream_id"),
    mailbox_subject: mailbox,
    mailbox_seq: reader.integer("mailbox_seq"),
    registration_seq: reader.integer("registration_seq"),
    registration_stream: reader.matching(
      "registration_stream",
      isDigestHex,
      "a SHA-256 digest of 64 lowercase hexadecimal characters"
    ),
    read_seq: reader.integer("read_seq"),
    source_stream_id: sourceStreamId,
    source_seq: sourceSeq,
    accounted_seq: accountedSeq,
    ...(accountedAt === undefined ? {} : { accounted_at: accountedAt }),
    outcome,
    repeats: reader.integer("repeats"),
  };
}

/**
 * Writes `position` as the bucket stores it: the bytes `native.EncodeNativePosition` writes, in
 * its wire struct's field order, with `accounted_at` left out when absent or empty, as Go's
 * `omitempty` leaves it out. It refuses what decodeEnvoyNativePosition refuses, so no writer
 * stores a position a reader cannot read.
 */
export function encodeEnvoyNativePosition(position: EnvoyNativePosition): string {
  const text = encodeRecord({
    protocol: position.protocol,
    mailbox_stream_id: position.mailbox_stream_id,
    mailbox_subject: position.mailbox_subject,
    mailbox_seq: position.mailbox_seq,
    registration_seq: position.registration_seq,
    registration_stream: position.registration_stream,
    read_seq: position.read_seq,
    source_stream_id: position.source_stream_id,
    source_seq: position.source_seq,
    accounted_seq: position.accounted_seq,
    accounted_at: position.accounted_at === "" ? undefined : position.accounted_at,
    outcome: position.outcome,
    repeats: position.repeats,
  });
  decodeEnvoyNativePosition(text);
  return text;
}

/** A transfer's target profile: its name and the SHA-256 of its version (`envoyTransferDigest`),
 *  since no rule bounds a profile version's length. */
export interface EnvoyTransferProfile {
  readonly name: EnvoyTransferProfileName;
  readonly version: string;
}

/** The identity of the Cipher transition a forward move appended: its place in the chain, its
 *  link digest and its commit time. */
export interface EnvoyTransition {
  readonly place: number;
  readonly link: string;
  readonly at: string;
}

/** What every state of a transfer holds: the transfer id, 128 random bits; the session; the
 *  SHA-256 of the source stream's identity (`envoyTransferDigest`), since no rule bounds a stream
 *  identity's length; and the target profile. */
interface EnvoyTransferBase {
  readonly v: typeof ENVOY_TRANSFER_VERSION;
  readonly transfer: string;
  readonly session: string;
  readonly source_stream: string;
  readonly profile: EnvoyTransferProfile;
}

/** A transfer before its start is known, or after a move back. */
export interface EnvoyTransferUncommitted extends EnvoyTransferBase {
  readonly state: "prepared" | "aborted";
}

/** A committed transfer: its start, which is the legacy consumer's acknowledgement floor or, with
 *  `floor_unknown` and its `reason`, the source stream's retained start; the topic digest
 *  (`envoyTopicDigest`) of each of the session's followed subjects, each subject under its own
 *  topic key (`envoyTransferTopicKey`), each with one eligibility interval, the sources after the
 *  start; and the transition's identity. */
export interface EnvoyTransferCommitted extends EnvoyTransferBase {
  readonly state: "committed";
  readonly start: number;
  readonly floor_unknown: boolean;
  readonly reason?: EnvoyTransferFloorUnknownReason;
  readonly topics: readonly string[];
  readonly transition: EnvoyTransition;
}

/** An open or activated transfer: the committed fields and the identity of the role-side cut for
 *  the session's cohort, as the role side names it. */
export interface EnvoyTransferOpen extends Omit<EnvoyTransferCommitted, "state"> {
  readonly state: "open" | "activated";
  readonly role_cut: string;
}

export type EnvoyTransfer = EnvoyTransferUncommitted | EnvoyTransferCommitted | EnvoyTransferOpen;

/** `transferId`, refused unless it is 128 random bits as 32 lowercase hexadecimal characters. */
function transferId(id: string): string {
  if (!isRandomId(id)) throw new Error(`not a transfer id: ${JSON.stringify(id)}`);
  return id;
}

/** The SHA-256 of `value`'s UTF-8 bytes, in lowercase hexadecimal: how a transfer state names its
 *  source stream's identity (`source_stream`) and its target profile's version
 *  (`profile.version`). Throws for a value that holds a lone surrogate, which has no UTF-8 bytes.
 *  The Go twin is `native.TransferDigest`. */
export function envoyTransferDigest(value: string): string {
  return sha256Hex(textBytes(value));
}

/** The key of a session's transfer in `envoy_transfers`: the session id alone. */
export function envoyTransferKey(sid: string): string {
  return sessionId(sid);
}

/** A transfer's tkey: `textDigest` of ENVOY_TRANSFER_KEY_TAG over the session id and the transfer
 *  id, which every topic key of the transfer holds. The Go twin is `native.TransferTkey`. */
export function envoyTransferTkey(sid: string, transfer: string): string {
  return textDigest(ENVOY_TRANSFER_KEY_TAG, [sessionId(sid), transferId(transfer)]);
}

/**
 * The topic key of one followed subject of a transfer, `t.<tkey>.<topic>`, where `topic` is the
 * subject's topic digest (`envoyTopicDigest`): 131 bytes, and 151 as a subject
 * (`transferTopicKeySubject`), whatever the session id's length. Its value is the subject
 * (`decodeEnvoyTransferTopic`). The Go twin is `native.TransferTopicKey`.
 */
export function envoyTransferTopicKey(sid: string, transfer: string, topic: string): string {
  if (!isDigestHex(topic)) throw new Error(`not a topic digest: ${JSON.stringify(topic)}`);
  return `${ENVOY_TRANSFER_TOPIC_KEY_TOKEN}.${envoyTransferTkey(sid, transfer)}.${topic}`;
}

/** The subject of a transfer's topic key in the `envoy_transfers` bucket,
 *  `$KV.envoy_transfers.t.<tkey>.<topic>`, 151 bytes. The Go twin is
 *  `native.TransferTopicKeySubject`. */
export function transferTopicKeySubject(sid: string, transfer: string, topic: string): string {
  return `$KV.${ENVOY_TRANSFERS_BUCKET}.${envoyTransferTopicKey(sid, transfer, topic)}`;
}

export function envoyTransitionReason(transfer: string): string {
  return `${ENVOY_TRANSFER_REASON_PREFIX}${transferId(transfer)}`;
}

/** The transfer id a transition's reason names, and undefined for a reason of any other form,
 *  which names no transfer. */
export function parseEnvoyTransitionReason(reason: string): string | undefined {
  if (!reason.startsWith(ENVOY_TRANSFER_REASON_PREFIX)) return undefined;
  const transfer = reason.slice(ENVOY_TRANSFER_REASON_PREFIX.length);
  return isRandomId(transfer) ? transfer : undefined;
}

/** Whether `subject` is a followed subject: a NATS subject under `notifications.` of at most
 *  SUBJECT_MAX_BYTES, whose tokens are non-empty, with `*` and `>` only as whole tokens and `>`
 *  only last, and no white space as Go's `unicode.IsSpace` reads it or control character
 *  (`BLANK_OR_CONTROL`). */
function isFollowedSubject(subject: string): boolean {
  if (!subject.startsWith("notifications.") || utf8Bytes(subject) > SUBJECT_MAX_BYTES) return false;
  if (!isWellFormedText(subject) || BLANK_OR_CONTROL.test(subject)) return false;
  const tokens = subject.split(".");
  return tokens.every(
    (token, i) =>
      token !== "" &&
      (!token.includes("*") || token === "*") &&
      (!token.includes(">") || (token === ">" && i === tokens.length - 1))
  );
}

/** The followed subject a transfer's topic key of `topic` holds, its value: refused unless it is a
 *  followed subject, at most SUBJECT_MAX_BYTES, whose topic digest is `topic`. The Go twin is
 *  `native.DecodeTransferTopic`. */
export function decodeEnvoyTransferTopic(value: string, topic: string): string {
  if (!isFollowedSubject(value)) {
    throw new Error(
      `transfer topic: ${JSON.stringify(value)} is not a subject under notifications.`
    );
  }
  if (envoyTopicDigest(value) !== topic) {
    throw new Error(`transfer topic: the subject's topic digest is not ${JSON.stringify(topic)}`);
  }
  return value;
}

function decodeProfile(reader: RecordReader): EnvoyTransferProfile {
  reader.keys(["name", "version"]);
  return {
    name: reader.oneOf("name", ENVOY_TRANSFER_PROFILES),
    version: reader.matching("version", isDigestHex, "a SHA-256 digest of the profile's version"),
  };
}

/** The topic digests of a committed transfer: each once, at most ENVOY_TRANSFER_MAX_TOPICS. */
function decodeTopics(reader: RecordReader): string[] {
  const values = reader.array("topics");
  if (values.length > ENVOY_TRANSFER_MAX_TOPICS) {
    reader.fail(`more than ${ENVOY_TRANSFER_MAX_TOPICS} topics`);
  }
  const seen = new Set<string>();
  return values.map((value, i) => {
    if (typeof value !== "string" || !isDigestHex(value)) {
      reader.fail(`topics[${i}] is not a topic digest of 64 lowercase hexadecimal characters`);
    }
    if (seen.has(value)) reader.fail(`topic ${value} is named twice`);
    seen.add(value);
    return value;
  });
}

function decodeTransition(reader: RecordReader): EnvoyTransition {
  reader.keys(["place", "link", "at"]);
  return {
    place: reader.integer("place"),
    link: reader.matching("link", isDigestHex, "a digest of 64 lowercase hexadecimal characters"),
    at: reader.time("at"),
  };
}

const TRANSFER_BASE_FIELDS = ["v", "state", "transfer", "session", "source_stream", "profile"];
const TRANSFER_COMMIT_FIELDS = ["start", "floor_unknown", "topics", "transition"];

/**
 * Decodes a session's transfer key. A `prepared` or `aborted` state carries no start, transition
 * or role-side cut; a `committed` state carries the start and the transition and no role-side
 * cut; an `open` or `activated` state carries all three; `floor_unknown` carries its `reason`, and
 * a reason comes with nothing else. An encoding past ENVOY_TRANSFER_MAX_BYTES is refused.
 */
export function decodeEnvoyTransfer(text: string): EnvoyTransfer {
  const reader = RecordReader.parse("transfer", text, ENVOY_TRANSFER_MAX_BYTES);
  reader.version(ENVOY_TRANSFER_VERSION);
  const state = reader.oneOf("state", ENVOY_TRANSFER_STATES);
  const committed = state !== "prepared" && state !== "aborted";
  const opened = state === "open" || state === "activated";
  for (const key of [...TRANSFER_COMMIT_FIELDS, "reason", "role_cut"]) {
    const allowed = key === "role_cut" ? opened : committed;
    if (!allowed && reader.has(key)) reader.fail(`a ${state} state carries ${key}`);
  }
  reader.keys(
    [
      ...TRANSFER_BASE_FIELDS,
      ...(committed ? TRANSFER_COMMIT_FIELDS : []),
      ...(opened ? ["role_cut"] : []),
    ],
    committed ? ["reason"] : []
  );
  const v = ENVOY_TRANSFER_VERSION;
  const base = {
    transfer: reader.matching("transfer", isRandomId, "a transfer id"),
    session: reader.session("session"),
    source_stream: reader.matching(
      "source_stream",
      isDigestHex,
      "a SHA-256 digest of the source stream's identity"
    ),
    profile: decodeProfile(reader.object("profile")),
  };
  if (!committed) return { v, state, ...base };
  const start = reader.integer("start");
  const floorUnknown = reader.boolean("floor_unknown");
  if (floorUnknown !== reader.has("reason")) reader.fail("floor_unknown and reason come together");
  const commit = {
    ...base,
    start,
    floor_unknown: floorUnknown,
    ...(floorUnknown
      ? { reason: reader.oneOf("reason", ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS) }
      : {}),
    topics: decodeTopics(reader),
    transition: decodeTransition(reader.object("transition")),
  };
  if (!opened) return { v, state: "committed", ...commit };
  const cut = reader.visibleText(
    "role_cut",
    ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES,
    "a role-side cut's identity"
  );
  return { v, state, ...commit, role_cut: cut };
}

/**
 * Writes `transfer` as the bucket stores it: the bytes `native.EncodeTransfer` writes, its fields
 * in the order `v`, `state`, `transfer`, `session`, `source_stream`, `profile` (`name`, `version`),
 * `start`, `floor_unknown`, `reason`, `topics`, `transition` (`place`, `link`, `at`) and
 * `role_cut`, each one its state carries. It refuses what decodeEnvoyTransfer refuses, so the move
 * tool stores no state a reader cannot read.
 */
export function encodeEnvoyTransfer(transfer: EnvoyTransfer): string {
  const commit =
    transfer.state === "committed" || transfer.state === "open" || transfer.state === "activated"
      ? {
          start: transfer.start,
          floor_unknown: transfer.floor_unknown,
          reason: transfer.reason,
          topics: [...transfer.topics],
          transition: {
            place: transfer.transition.place,
            link: transfer.transition.link,
            at: transfer.transition.at,
          },
        }
      : {};
  const cut =
    transfer.state === "open" || transfer.state === "activated"
      ? { role_cut: transfer.role_cut }
      : {};
  const text = encodeRecord({
    v: transfer.v,
    state: transfer.state,
    transfer: transfer.transfer,
    session: transfer.session,
    source_stream: transfer.source_stream,
    profile: { name: transfer.profile.name, version: transfer.profile.version },
    ...commit,
    ...cut,
  });
  decodeEnvoyTransfer(text);
  return text;
}
