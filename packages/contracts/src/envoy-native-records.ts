import { TMUX_LAYOUT_MAX } from "./dispatch-api-constants";
import { utf8Bytes } from "./dispatch-text-rules";
import { ENVOY_CONTEXT_MAX_TOPICS, envoyTopicDigest } from "./envoy-native-context-records";
import { textDigest } from "./envoy-native-digest";
import { isStreamId, JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { bodyText, encodeRecord, RecordReader } from "./envoy-native-record-reader";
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
  textBytes,
} from "./envoy-native-text";
import { sha256Hex } from "./sha256";
import { SUBJECT_MAX_BYTES } from "./subject";

export const ENVOY_PRESENCE_PROTOCOL = 1;
export const ENVOY_POSITION_PROTOCOL = 1;
export const ENVOY_TRANSFER_VERSION = 1;

export const ENVOY_PRESENCE_MISSING_INSTANCE = "_" as const;
export const ENVOY_LEGACY_POSITION_TOKEN = "legacy" as const;
export const ENVOY_NATIVE_POSITION_KEY_TOKEN = "n" as const;
export const ENVOY_PREDECESSOR_PROGRESS_KEY_TOKEN = "p" as const;
export const ENVOY_POSITION_KEY_TAG = "envoy-position-key-v1" as const;
export const ENVOY_PREDECESSOR_PROGRESS_KEY_TAG = "envoy-pred-progress-v1" as const;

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

export const ENVOY_TRANSFER_STATES = [
  "prepared",
  "committed",
  "open",
  "activated",
  "aborted",
] as const;
export type EnvoyTransferState = (typeof ENVOY_TRANSFER_STATES)[number];

export const ENVOY_TRANSFER_REASON_PREFIX = "envoy-transfer:" as const;

export const ENVOY_TRANSFER_PROFILES = ["legacy", "native"] as const;
export type EnvoyTransferProfileName = (typeof ENVOY_TRANSFER_PROFILES)[number];

export const ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS = [
  "consumer_missing",
  "expired",
  "stream_replaced",
] as const;
export type EnvoyTransferFloorUnknownReason = (typeof ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS)[number];

export const ENVOY_TRANSFER_TOPIC_KEY_TOKEN = "t" as const;
export const ENVOY_TRANSFER_KEY_TAG = "envoy-transfer-key-v1" as const;
export const ENVOY_TRANSFER_MAX_TOPICS = ENVOY_CONTEXT_MAX_TOPICS;
export const ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES = 256;

export const ENVOY_PRESENCE_LIMITS = {
  client_instance_id: ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES,
  plugin: 214,
  plugin_version: 256,
  machine_id: 246,
  host: 253,
  machine_label: 253,
  dir: 4096,
  title: 1024,
  capability: 32,
  capabilities: 16,
  tmux_name: 256,
  tmux_layout: TMUX_LAYOUT_MAX,
  tmux_index: 2_147_483_647,
  mailboxes: 64,
  mail_session: 200,
  mail_identity: 97,
} as const;

export const ENVOY_PRESENCE_MAX_BYTES =
  22_725 +
  `,"mail":{"mailbox_id":"","at_host":{}}`.length +
  ENVOY_PRESENCE_LIMITS.mail_identity +
  ENVOY_PRESENCE_LIMITS.mailboxes *
    (ENVOY_PRESENCE_LIMITS.mail_session + `"":${JSON_SEQUENCE_MAX},`.length) -
  1;

export const ENVOY_TRANSFER_COMMITTED_MAX_BYTES = 41_880;
export const ENVOY_TRANSFER_ACTIVATED_MAX_BYTES =
  ENVOY_TRANSFER_COMMITTED_MAX_BYTES +
  `,"role_cut":""`.length +
  2 * ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES;
export const ENVOY_TRANSFER_OPEN_MAX_BYTES =
  ENVOY_TRANSFER_ACTIVATED_MAX_BYTES - ("activated".length - "open".length);
export const ENVOY_TRANSFER_MAX_BYTES = ENVOY_TRANSFER_ACTIVATED_MAX_BYTES;

export const ENVOY_VISIBLE_ASCII_PATTERN = /^[\x21-\x7e]+$/;
export const ENVOY_CAPABILITY_PATTERN = /^[a-z][a-z0-9-]*$/;
export const ENVOY_MAILBOX_ID_PATTERN = /^[A-Za-z0-9._-]+$/;
const BLANK_OR_CONTROL = new RegExp(`[\\p{Cc}${GO_SPACE_CLASS}]`, "u");

function sessionId(sid: string): string {
  if (!isNativeSessionId(sid)) {
    throw new Error(`not a session id of the native path: ${JSON.stringify(sid)}`);
  }
  return sid;
}

function contextId(ctx: string): string {
  if (!isContextId(ctx)) throw new Error(`not a context id: ${JSON.stringify(ctx)}`);
  return ctx;
}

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

export interface EnvoyPresenceMail {
  readonly mailbox_id?: string;
  readonly at_host?: Readonly<Record<string, number>>;
}

export interface EnvoyPresence {
  readonly protocol: typeof ENVOY_PRESENCE_PROTOCOL;
  readonly session_id: string;
  readonly client_instance_id: string;
  readonly instance_missing: boolean;
  readonly plugin: string;
  readonly plugin_version: string;
  readonly machine_id: string;
  readonly host: string;
  readonly machine_label?: string;
  readonly dir: string;
  readonly title: string;
  readonly capabilities: readonly string[];
  readonly tmux_place?: EnvoyTmuxPlace;
  readonly mail?: EnvoyPresenceMail;
}

export function envoyPresenceKey(sid: string, clientInstanceId: string): string {
  sessionId(sid);
  if (clientInstanceId === "") return `${sid}.${ENVOY_PRESENCE_MISSING_INSTANCE}`;
  RecordReader.of("presence key", { client_instance_id: clientInstanceId }).text(
    "client_instance_id",
    ENVOY_PRESENCE_LIMITS.client_instance_id
  );
  return `${sid}.${base64(textBytes(clientInstanceId), BASE64URL_ALPHABET, false)}`;
}

export function presenceKeySubject(sid: string, clientInstanceId: string): string {
  return `$KV.${ENVOY_PRESENCE_BUCKET}.${envoyPresenceKey(sid, clientInstanceId)}`;
}

function decodeTmuxPlace(reader: RecordReader): EnvoyTmuxPlace {
  reader.required([
    "socket",
    "server_pid",
    "session_name",
    "window_id",
    "window_index",
    "window_name",
    "pane_id",
    "pane_index",
    "zoomed",
  ]);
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

function decodePresenceMail(reader: RecordReader): EnvoyPresenceMail {
  const limits = ENVOY_PRESENCE_LIMITS;
  const mailboxId = reader.has("mailbox_id")
    ? reader.matching(
        "mailbox_id",
        (id) => id.length <= limits.mail_identity && ENVOY_MAILBOX_ID_PATTERN.test(id),
        "a mailbox identity"
      )
    : undefined;
  const mail = mailboxId === undefined ? {} : { mailbox_id: mailboxId };
  if (!reader.has("at_host")) return mail;
  const atHost = reader.object("at_host");
  const sessions = Object.keys(reader.value("at_host") as Record<string, unknown>);
  if (sessions.length > limits.mailboxes) {
    reader.fail(`at_host names more than ${limits.mailboxes} mailboxes`);
  }
  if (sessions.length > 0 && mailboxId === undefined) {
    reader.fail("at_host names a mailbox beside no mailbox_id");
  }
  const copies = sessions.map((session) => {
    if (session.length > limits.mail_session || !isNativeSessionId(session)) {
      reader.fail(`at_host names ${JSON.stringify(session)}, which is no session id`);
    }
    return [session, atHost.integer(session, JSON_SEQUENCE_MAX, 1)] as const;
  });
  return { ...mail, at_host: Object.fromEntries(copies) };
}

function readPresenceMail(value: unknown): EnvoyPresenceMail | undefined {
  try {
    return decodePresenceMail(RecordReader.of("presence mail", value));
  } catch {
    return undefined;
  }
}

export function readEnvoyPresence(reader: RecordReader): EnvoyPresence {
  reader.required([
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
  ]);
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
  const mail = reader.has("mail") ? readPresenceMail(reader.value("mail")) : undefined;
  return {
    protocol: ENVOY_PRESENCE_PROTOCOL,
    session_id: sid,
    client_instance_id: clientInstanceId,
    instance_missing: instanceMissing,
    plugin: reader.text("plugin", limits.plugin),
    plugin_version: reader.text("plugin_version", limits.plugin_version),
    machine_id: reader.text("machine_id", limits.machine_id),
    host: reader.text("host", limits.host),
    ...(reader.has("machine_label")
      ? { machine_label: reader.text("machine_label", limits.machine_label, true) }
      : {}),
    dir: reader.text("dir", limits.dir),
    title: reader.text("title", limits.title),
    capabilities: capabilities as string[],
    ...(reader.has("tmux_place")
      ? { tmux_place: decodeTmuxPlace(reader.object("tmux_place")) }
      : {}),
    ...(mail === undefined ? {} : { mail }),
  };
}

export function decodeEnvoyPresence(body: string | Uint8Array): EnvoyPresence {
  return readEnvoyPresence(RecordReader.parse("presence", body));
}

function encodePresenceMail(mail: EnvoyPresenceMail): string {
  const { mailbox_id, at_host } = decodePresenceMail(
    RecordReader.parse(
      "presence mail",
      encodeRecord({ mailbox_id: mail.mailbox_id, at_host: mail.at_host })
    )
  );
  const members = mailbox_id === undefined ? [] : [`"mailbox_id":"${mailbox_id}"`];
  if (at_host !== undefined) {
    const copies = Object.keys(at_host)
      .sort()
      .map((session) => `"${session}":${at_host[session]}`);
    members.push(`"at_host":{${copies.join(",")}}`);
  }
  return `{${members.join(",")}}`;
}

export function encodeEnvoyPresence(presence: EnvoyPresence): string {
  const place = presence.tmux_place;
  const record = encodeRecord({
    protocol: presence.protocol,
    session_id: presence.session_id,
    client_instance_id: presence.client_instance_id,
    instance_missing: presence.instance_missing,
    plugin: presence.plugin,
    plugin_version: presence.plugin_version,
    machine_id: presence.machine_id,
    host: presence.host,
    machine_label: presence.machine_label === "" ? undefined : presence.machine_label,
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
  const text =
    presence.mail === undefined
      ? record
      : `${record.slice(0, -1)},"mail":${encodePresenceMail(presence.mail)}}`;
  decodeEnvoyPresence(text);
  return text;
}

export interface EnvoyLegacyPosition {
  readonly protocol: typeof ENVOY_POSITION_PROTOCOL;
  readonly source_stream_id: string;
  readonly source_seq: number;
}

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

export function envoyLegacyPositionKey(sid: string): string {
  if (!isLegacySessionId(sid)) {
    throw new Error(`not a session id of the legacy path: ${JSON.stringify(sid)}`);
  }
  return `${sid}.${ENVOY_LEGACY_POSITION_TOKEN}`;
}

export function envoyNativePositionKey(sid: string, ctx: string): string {
  const pkey = textDigest(ENVOY_POSITION_KEY_TAG, [sessionId(sid), contextId(ctx)]);
  return `${ENVOY_NATIVE_POSITION_KEY_TOKEN}.${pkey}`;
}

export function envoyPredecessorProgressKey(sid: string, ctx: string, predecessor: string): string {
  const pred = textDigest(ENVOY_PREDECESSOR_PROGRESS_KEY_TAG, [
    sessionId(sid),
    contextId(ctx),
    sessionId(predecessor),
  ]);
  return `${ENVOY_PREDECESSOR_PROGRESS_KEY_TOKEN}.${pred}`;
}

export function legacyPositionKeySubject(sid: string): string {
  return `$KV.${ENVOY_POSITIONS_BUCKET}.${envoyLegacyPositionKey(sid)}`;
}

export function nativePositionKeySubject(sid: string, ctx: string): string {
  return `$KV.${ENVOY_POSITIONS_BUCKET}.${envoyNativePositionKey(sid, ctx)}`;
}

export function nativePositionDirectGetSubject(sid: string, ctx: string): string {
  return `${JETSTREAM_DIRECT_GET_PREFIX}${KV_STREAM_PREFIX}${ENVOY_POSITIONS_BUCKET}.${nativePositionKeySubject(sid, ctx)}`;
}

export function predecessorProgressKeySubject(
  sid: string,
  ctx: string,
  predecessor: string
): string {
  return `$KV.${ENVOY_POSITIONS_BUCKET}.${envoyPredecessorProgressKey(sid, ctx, predecessor)}`;
}

export function registrationStream(identity: string): string {
  if (!isStreamId(identity)) throw new Error(`not a stream identity: ${JSON.stringify(identity)}`);
  return sha256Hex(textBytes(identity));
}

export function decodeEnvoyLegacyPosition(body: string | Uint8Array): EnvoyLegacyPosition {
  const reader = RecordReader.parse("legacy position", body).keys([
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

export function decodeEnvoyNativePosition(body: string | Uint8Array): EnvoyNativePosition {
  const reader: RecordReader = RecordReader.parse("native position", body).keys(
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

export interface EnvoyTransferProfile {
  readonly name: EnvoyTransferProfileName;
  readonly version: string;
}

export interface EnvoyTransition {
  readonly place: number;
  readonly link: string;
  readonly at: string;
}

interface EnvoyTransferBase {
  readonly v: typeof ENVOY_TRANSFER_VERSION;
  readonly transfer: string;
  readonly session: string;
  readonly source_stream: string;
  readonly profile: EnvoyTransferProfile;
}

export interface EnvoyTransferUncommitted extends EnvoyTransferBase {
  readonly state: "prepared" | "aborted";
}

export interface EnvoyTransferCommitted extends EnvoyTransferBase {
  readonly state: "committed";
  readonly start: number;
  readonly floor_unknown: boolean;
  readonly reason?: EnvoyTransferFloorUnknownReason;
  readonly topics: readonly string[];
  readonly transition: EnvoyTransition;
}

export interface EnvoyTransferOpen extends Omit<EnvoyTransferCommitted, "state"> {
  readonly state: "open" | "activated";
  readonly role_cut: string;
}

export type EnvoyTransfer = EnvoyTransferUncommitted | EnvoyTransferCommitted | EnvoyTransferOpen;

function transferId(id: string): string {
  if (!isRandomId(id)) throw new Error(`not a transfer id: ${JSON.stringify(id)}`);
  return id;
}

export function envoyTransferDigest(value: string): string {
  return sha256Hex(textBytes(value));
}

export function envoyTransferKey(sid: string): string {
  return sessionId(sid);
}

export function envoyTransferTkey(sid: string, transfer: string): string {
  return textDigest(ENVOY_TRANSFER_KEY_TAG, [sessionId(sid), transferId(transfer)]);
}

export function envoyTransferTopicKey(sid: string, transfer: string, topic: string): string {
  if (!isDigestHex(topic)) throw new Error(`not a topic digest: ${JSON.stringify(topic)}`);
  return `${ENVOY_TRANSFER_TOPIC_KEY_TOKEN}.${envoyTransferTkey(sid, transfer)}.${topic}`;
}

export function transferTopicKeySubject(sid: string, transfer: string, topic: string): string {
  return `$KV.${ENVOY_TRANSFERS_BUCKET}.${envoyTransferTopicKey(sid, transfer, topic)}`;
}

export function envoyTransitionReason(transfer: string): string {
  return `${ENVOY_TRANSFER_REASON_PREFIX}${transferId(transfer)}`;
}

export function parseEnvoyTransitionReason(reason: string): string | undefined {
  if (!reason.startsWith(ENVOY_TRANSFER_REASON_PREFIX)) return undefined;
  const transfer = reason.slice(ENVOY_TRANSFER_REASON_PREFIX.length);
  return isRandomId(transfer) ? transfer : undefined;
}

function isFollowedSubject(subject: string): boolean {
  if (!subject.startsWith("notifications.") || utf8Bytes(subject) > SUBJECT_MAX_BYTES) return false;
  if (BLANK_OR_CONTROL.test(subject)) return false;
  const tokens = subject.split(".");
  return tokens.every(
    (token, i) =>
      token !== "" &&
      (!token.includes("*") || token === "*") &&
      (!token.includes(">") || (token === ">" && i === tokens.length - 1))
  );
}

export function decodeEnvoyTransferTopic(value: string | Uint8Array, topic: string): string {
  const subject = bodyText("transfer topic", value);
  if (!isFollowedSubject(subject)) {
    throw new Error(`transfer topic: ${JSON.stringify(subject)} is not a followed subject`);
  }
  if (envoyTopicDigest(subject) !== topic) {
    throw new Error(`transfer topic: the subject's topic digest is not ${JSON.stringify(topic)}`);
  }
  return subject;
}

function decodeProfile(reader: RecordReader): EnvoyTransferProfile {
  reader.keys(["name", "version"]);
  return {
    name: reader.oneOf("name", ENVOY_TRANSFER_PROFILES),
    version: reader.matching("version", isDigestHex, "a SHA-256 digest of the profile's version"),
  };
}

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

export function decodeEnvoyTransfer(body: string | Uint8Array): EnvoyTransfer {
  const reader = RecordReader.parse("transfer", body, ENVOY_TRANSFER_MAX_BYTES);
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
  const cut = reader.matching(
    "role_cut",
    (value) =>
      value.length <= ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES && ENVOY_VISIBLE_ASCII_PATTERN.test(value),
    "a role-side cut's identity"
  );
  return { v, state, ...commit, role_cut: cut };
}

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
