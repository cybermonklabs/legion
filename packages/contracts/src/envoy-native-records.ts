import { TMUX_LAYOUT_MAX } from "./dispatch-api-constants";
import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { textDigest } from "./envoy-native-digest";
import { isStreamId, JSON_SEQUENCE_MAX, parseCanonicalTime } from "./envoy-native-frames";
import {
  ENVOY_POSITIONS_BUCKET,
  ENVOY_PRESENCE_BUCKET,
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
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The records of Envoy's native delivery that services, Dispatch, the daemon and the client
 * libraries share: a client instance's presence in `envoy_presence`, a session's positions in
 * `envoy_session_positions` and a session's transfer key in `envoy_transfers`, with their keys and
 * the predecessor-progress key of `envoy_session_positions`. Each is a JSON object with snake_case
 * names. A decoder here refuses an unknown protocol version, a missing field, a field it does not
 * know and a value past its bound; the Go twins in `packages/envoy/listenerwire/native`
 * (`presence.go`, `position.go`, `transfer.go`) encode the same objects in one fixed field order,
 * and the presence and native position encoders here write the same bytes, for a client that
 * writes its own presence and positions. `fixtures/envoy-native/presence.json`, `position.json`
 * and `transfer.json` hold both languages to the same bytes. Every constant here is written into Go
 * by `scripts/gen-go-envoy-native-records.ts`.
 */

/** The protocol version each record carries; a decoder refuses any other. */
export const ENVOY_PRESENCE_PROTOCOL = 1;
export const ENVOY_POSITION_PROTOCOL = 1;
export const ENVOY_TRANSFER_PROTOCOL = 1;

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

/**
 * The bound of each presence field, in UTF-8 bytes unless it says otherwise. Each text field also
 * holds no control character, so its JSON is at most twice its bytes and two quotes.
 */
export const ENVOY_PRESENCE_LIMITS = {
  /** Twice the 32 hexadecimal characters every client mints (`newClientInstanceID` in
   *  `@legion/envoy-client`'s transport). */
  client_instance_id: 64,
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

/** The bound of each transfer field, in UTF-8 bytes. The profile's name and version and the
 *  role-side cut are visible ASCII; the reason of an unknown floor is text a person reads. */
export const ENVOY_TRANSFER_LIMITS = {
  target_profile: 64,
  target_profile_version: 64,
  floor_unknown_reason: 1024,
  role_cut: 256,
} as const;

/**
 * The largest encoded transfer value. Its followed subjects are a session's consumer filter
 * subjects, which the listener sends in one consumer create request and so already holds within
 * NATS's 1 MiB max payload: a registration whose filter does not fit is refused
 * (`refused` in packages/envoy/cmd/listener/session_delivery.go, and the max payload in
 * `apiBodyLimit`'s comment in packages/envoy/cmd/listener/body_limit.go). The transfer value is
 * one KV message under the same max payload, less the room a compare-and-set write's headers
 * take (`kvchunk.HeaderBytes`, 1 KiB), so the move tool refuses a session whose value does not fit
 * rather than lose a followed subject.
 */
export const ENVOY_TRANSFER_VALUE_MAX_BYTES = (1 << 20) - (1 << 10);

/** A profile's name and version and a role-side cut's identity: visible ASCII alone. */
export const ENVOY_VISIBLE_ASCII_PATTERN = /^[\x21-\x7e]+$/;
/** One capability word a session advertises (`aside`, `btw`, `steer`, `shell-input`). */
export const ENVOY_CAPABILITY_PATTERN = /^[a-z][a-z0-9-]*$/;
/** Go's zero time, which a Go record writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";
/** A character no followed subject holds: a control character as Go's `unicode.IsControl` reads
 *  one, or white space as its `unicode.IsSpace` does. */
const BLANK_OR_CONTROL = new RegExp(`[\\p{Cc}${GO_SPACE_CLASS}]`, "u");
/** The field every record names its protocol version in. */
const PROTOCOL_FIELD = "protocol";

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

/** One followed subject of a transfer and its one eligibility interval: the sources after
 *  `after`, which is at or after the transfer's start. */
export interface EnvoyFollowedSubject {
  readonly subject: string;
  readonly after: number;
}

/** The identity of the Cipher transition a forward move appended: its place in the chain, its
 *  link digest and its commit time. */
export interface EnvoyTransition {
  readonly place: number;
  readonly digest: string;
  readonly committed_at: string;
}

interface EnvoyTransferBase {
  readonly protocol: typeof ENVOY_TRANSFER_PROTOCOL;
  readonly transfer_id: string;
  readonly session_id: string;
  readonly source_stream_id: string;
  readonly target_profile: string;
  readonly target_profile_version: string;
}

/** A transfer before its start is known, or after a move back. */
export interface EnvoyTransferUncommitted extends EnvoyTransferBase {
  readonly state: "prepared" | "aborted";
}

/** A committed transfer: its start (the floor, or with `floor_unknown` and its reason the
 *  retained start), the session's followed subjects and the transition's identity. */
export interface EnvoyTransferCommitted extends EnvoyTransferBase {
  readonly state: "committed";
  readonly start: number;
  readonly floor_unknown: boolean;
  readonly floor_unknown_reason?: string;
  readonly followed: readonly EnvoyFollowedSubject[];
  readonly transition: EnvoyTransition;
}

/** An open or activated transfer: the committed fields and the role-side cut's identity. */
export interface EnvoyTransferOpen extends Omit<EnvoyTransferCommitted, "state"> {
  readonly state: "open" | "activated";
  readonly role_cut: string;
}

export type EnvoyTransfer = EnvoyTransferUncommitted | EnvoyTransferCommitted | EnvoyTransferOpen;

/** The fields a registration record that activates a transfer copies from its `open` state, as
 *  that record's `transfer` member. */
export interface EnvoyTransferRegistration {
  readonly transfer_id: string;
  readonly start: number;
  readonly floor_unknown: boolean;
  readonly followed: readonly EnvoyFollowedSubject[];
}

/** The key of a session's transfer in `envoy_transfers`: the session id alone. */
export function envoyTransferKey(sid: string): string {
  return sessionId(sid);
}

export function envoyTransitionReason(transferId: string): string {
  if (!isRandomId(transferId)) {
    throw new Error(`not a transfer id: ${JSON.stringify(transferId)}`);
  }
  return `${ENVOY_TRANSFER_REASON_PREFIX}${transferId}`;
}

/** The transfer id a transition's reason names, and undefined for a reason of any other form,
 *  which names no transfer. */
export function parseEnvoyTransitionReason(reason: string): string | undefined {
  if (!reason.startsWith(ENVOY_TRANSFER_REASON_PREFIX)) return undefined;
  const transferId = reason.slice(ENVOY_TRANSFER_REASON_PREFIX.length);
  return isRandomId(transferId) ? transferId : undefined;
}

/** Whether `subject` is a followed subject: a NATS subject under `notifications.`, whose tokens are
 *  non-empty, with `*` and `>` only as whole tokens and `>` only last, and no white space as Go's
 *  `unicode.IsSpace` reads it or control character (`BLANK_OR_CONTROL`). */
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

function decodeFollowed(reader: RecordReader, start: number): EnvoyFollowedSubject[] {
  const seen = new Set<string>();
  return reader.array("followed").map((entry, i) => {
    const item: RecordReader = RecordReader.of(`${reader.what} followed[${i}]`, entry).keys([
      "subject",
      "after",
    ]);
    const subject = item.matching("subject", isFollowedSubject, "a subject under notifications.");
    if (seen.has(subject)) item.fail(`subject ${subject} is followed twice`);
    seen.add(subject);
    const after = item.integer("after");
    if (after < start) item.fail(`its eligibility interval begins before the start ${start}`);
    return { subject, after };
  });
}

function decodeTransition(reader: RecordReader): EnvoyTransition {
  reader.keys(["place", "digest", "committed_at"]);
  return {
    place: reader.integer("place"),
    digest: reader.matching(
      "digest",
      isDigestHex,
      "a digest of 64 lowercase hexadecimal characters"
    ),
    committed_at: reader.time("committed_at"),
  };
}

const TRANSFER_BASE_FIELDS = [
  "protocol",
  "state",
  "transfer_id",
  "session_id",
  "source_stream_id",
  "target_profile",
  "target_profile_version",
] as const;
const TRANSFER_COMMIT_FIELDS = ["start", "floor_unknown", "followed", "transition"] as const;

/**
 * Decodes a session's transfer key. A `prepared` or `aborted` state carries no start, transition
 * or role-side cut; a `committed` state carries the start and the transition and no role-side
 * cut; an `open` or `activated` state carries all three; `floor_unknown` carries its reason, and
 * a reason comes with nothing else.
 */
export function decodeEnvoyTransfer(text: string): EnvoyTransfer {
  const reader = RecordReader.parse("transfer", text, ENVOY_TRANSFER_VALUE_MAX_BYTES);
  reader.protocol(ENVOY_TRANSFER_PROTOCOL);
  const state = reader.oneOf("state", ENVOY_TRANSFER_STATES);
  const committed = state !== "prepared" && state !== "aborted";
  const opened = state === "open" || state === "activated";
  for (const key of [...TRANSFER_COMMIT_FIELDS, "floor_unknown_reason", "role_cut"]) {
    const allowed = key === "role_cut" ? opened : committed;
    if (!allowed && reader.has(key)) reader.fail(`a ${state} state carries ${key}`);
  }
  reader.keys(
    [
      ...TRANSFER_BASE_FIELDS,
      ...(committed ? TRANSFER_COMMIT_FIELDS : []),
      ...(opened ? ["role_cut"] : []),
    ],
    committed ? ["floor_unknown_reason"] : []
  );
  const limits = ENVOY_TRANSFER_LIMITS;
  const base: EnvoyTransferBase = {
    protocol: ENVOY_TRANSFER_PROTOCOL,
    transfer_id: reader.matching("transfer_id", isRandomId, "a transfer id"),
    session_id: reader.session("session_id"),
    source_stream_id: reader.streamIdentity("source_stream_id"),
    target_profile: reader.visibleText("target_profile", limits.target_profile, "a profile name"),
    target_profile_version: reader.visibleText(
      "target_profile_version",
      limits.target_profile_version,
      "a profile version"
    ),
  };
  if (!committed) return { ...base, state };
  const start = reader.integer("start");
  const floorUnknown = reader.boolean("floor_unknown");
  if (floorUnknown !== reader.has("floor_unknown_reason")) {
    reader.fail("floor_unknown and floor_unknown_reason come together");
  }
  const commit = {
    ...base,
    start,
    floor_unknown: floorUnknown,
    ...(floorUnknown
      ? {
          floor_unknown_reason: reader.text(
            "floor_unknown_reason",
            limits.floor_unknown_reason,
            true
          ),
        }
      : {}),
    followed: decodeFollowed(reader, start),
    transition: decodeTransition(reader.object("transition")),
  };
  if (!opened) return { ...commit, state: "committed" };
  return {
    ...commit,
    state,
    role_cut: reader.visibleText("role_cut", limits.role_cut, "a role-side cut's identity"),
  };
}

/** Decodes the `transfer` member of a registration record that activated a transfer, from its JSON
 *  text. */
export function decodeEnvoyTransferRegistration(text: string): EnvoyTransferRegistration {
  const reader = RecordReader.parse(
    "transfer registration",
    text,
    ENVOY_TRANSFER_VALUE_MAX_BYTES
  ).keys(["transfer_id", "start", "floor_unknown", "followed"]);
  const start = reader.integer("start");
  return {
    transfer_id: reader.matching("transfer_id", isRandomId, "a transfer id"),
    start,
    floor_unknown: reader.boolean("floor_unknown"),
    followed: decodeFollowed(reader, start),
  };
}
