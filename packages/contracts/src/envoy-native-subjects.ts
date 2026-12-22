import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  DIGEST_HEX_LENGTH,
  GO_SPACE_CLASS,
  isDigestHex,
  isWellFormedText,
} from "./envoy-native-text";
import { isLegionProjectToken, legionProjectToken } from "./legion-roles";
import {
  LEGION_NOTICE_TOPIC_PREFIX,
  legionWakeSubject,
  NATS_MAX_CONTROL_LINE_BYTES,
  NATS_SIZE_FIELD_MAX_DIGITS,
  NATS_SUBSCRIPTION_ID_MAX_DIGITS,
  NO_PROJECT,
  SUBJECT_MAX_BYTES,
  sanitizeSubjectSegment,
} from "./subject";

/**
 * The subjects of Envoy's native delivery: the mailboxes, live subjects, control records and
 * request subjects that fan-out, catch-up, the role service and the client libraries share, and
 * the daemon's agent-input family. Each constant here is the one source of its words:
 * `scripts/gen-go-envoy-native-subjects.ts` writes them into
 * `packages/envoy/listenerwire/native/subjects_generated.go`, and the Go builders in that package
 * use the generated names; `PRIVATE_PROJECT_SUBJECT_PREFIX` alone goes to
 * `packages/envoy/listenerwire/legion_project_token_generated.go`, beside the wake lane it opens.
 * `fixtures/envoy-native/subjects.json` and `fixtures/envoy-native/agent-input.json` hold both
 * languages to the same subjects.
 *
 * A project-less direct message's subject is `agentSubject(NO_PROJECT, sid)`
 * (`notifications.agent._.<sid>`); this module has no builder for it.
 */

/** A session context's mailbox in ENVOY_MAILBOXES: `<prefix><sid>.<ctx>`. */
export const ENVOY_SESSION_MAILBOX_PREFIX = "notifications.envoy.mailbox.session." as const;
/** A role's mailbox in ENVOY_MAILBOXES: `<prefix><project>.<role>`, the project a token of its own. */
export const ENVOY_ROLE_MAILBOX_PREFIX = "notifications.envoy.mailbox.role." as const;
/** The mailbox stream's fence of one fan-out partition: `<prefix><partition>`. */
export const ENVOY_MAILBOX_FENCE_PREFIX = "notifications.envoy.mailbox.fence." as const;
/** The live subject a session context's copies are republished to: `<prefix><sid>.<ctx>`. */
export const ENVOY_SESSION_LIVE_PREFIX = "envoy.live.session." as const;
/** A repository's authority record: `<prefix><owner>.<repo>`, in the lower-case encoding below. */
export const ENVOY_AUTHORITY_RECORD_PREFIX = "notifications.envoy.authority.repository." as const;
/** The authority writer's pass record, one subject for every pass. */
export const ENVOY_AUTHORITY_PASS_SUBJECT = "notifications.envoy.authority.pass" as const;
/** The authority index subject, whose one record fan-out's owner of partition 0 writes: one literal
 *  subject of ENVOY_NOTIFICATIONS, with no token after it, a family that answers no project. */
export const ENVOY_AUTHORITY_INDEX_SUBJECT = "notifications.envoy.authority.index" as const;
/** A session context's head subject, where the source of `envoy_context_records` stores each
 *  value of the context's head key: `<prefix><sid>.<ctx>`. */
export const ENVOY_CONTEXT_PREFIX = "notifications.envoy.context." as const;
/** The token after ENVOY_CONTEXT_PREFIX of the sync subject, and after the head key's `h.` of the
 *  sync key. It is one token where a head subject or head key holds two, so neither names a head. */
export const ENVOY_CONTEXT_SYNC_TOKEN = "sync" as const;
/** The sync subject, where the source stores each value of the sync key, which a reader writes to
 *  learn that the source has passed every head written before it. */
export const ENVOY_CONTEXT_SYNC_SUBJECT =
  `${ENVOY_CONTEXT_PREFIX}${ENVOY_CONTEXT_SYNC_TOKEN}` as const;
/** A fan-out partition owner's request to retire a context: `<prefix><partition>`. */
export const ENVOY_RETIRE_PREFIX = "notifications.envoy.retire." as const;
/** The copy fence of one fan-out partition on the source stream: `<prefix><partition>`. */
export const ENVOY_COPY_FENCE_PREFIX = "notifications.envoy.fanout.owner." as const;
/** The dead letters: a session context's at `<prefix><sid>.<ctx>`, and a role's under
 *  ENVOY_ROLE_DEAD_LETTER_PREFIX. */
export const ENVOY_DEAD_LETTER_PREFIX = "notifications.envoy.deadletter." as const;
/** A role's dead letters: `<prefix><project>.<role>`, three tokens after ENVOY_DEAD_LETTER_PREFIX
 *  where a session context's have two. */
export const ENVOY_ROLE_DEAD_LETTER_PREFIX = `${ENVOY_DEAD_LETTER_PREFIX}r.` as const;
/** Catch-up's request subjects: `<prefix><verb>.session.<sid>.<ctx>` for a session context and
 *  `<prefix>read.daemon.<token>` for a daemon's trusted read. */
export const ENVOY_CATCHUP_PREFIX = "envoy.catchup.v1." as const;
/** The role service's request subjects: `<prefix>catchup.session.<sid>.<ctx>` for a session
 *  context's ordered role catch-up (`roleCatchupSubject`), and
 *  `<prefix>successors.<caller>.<identity>` for a chain caller's request (`roleChainSubject`). */
export const ENVOY_ROLE_SERVICE_PREFIX = "envoy.roles.v1." as const;
/** The role service's verb of the chain endpoint, the token after ENVOY_ROLE_SERVICE_PREFIX. */
export const ENVOY_ROLE_CHAIN_VERB = "successors" as const;
/** The callers of the chain endpoint, each a token of its request subject and reply prefix. */
export const ENVOY_ROLE_CHAIN_CALLERS = ["catchup", "fanout"] as const;
export type RoleChainCaller = (typeof ENVOY_ROLE_CHAIN_CALLERS)[number];
/** The reply prefix of a session context's requests: `<prefix><sid>.<ctx>`. */
export const ENVOY_SESSION_INBOX_PREFIX = "_INBOX_envoy.session." as const;
/** The reply prefix of a daemon's requests: `<prefix><token>`. */
export const ENVOY_DAEMON_INBOX_PREFIX = "_INBOX_envoy.daemon." as const;
/** The reply prefix of a chain caller's requests: `<prefix><caller>.<identity>`. */
export const ENVOY_CALLER_INBOX_PREFIX = "_INBOX_envoy." as const;
/** The barrier the operator's `agent-input-cut` verb publishes, a named control family of
 *  ENVOY_NOTIFICATIONS that answers no project. */
export const AGENT_INPUT_CUT_SUBJECT = "notifications.envoy.agentinput.cut" as const;
/** The catch-up visibility subject, whose one record catch-up writes: one literal subject of
 *  ENVOY_NOTIFICATIONS, with no token after it, a named control family that answers no project. */
export const ENVOY_CATCHUP_VISIBILITY_SUBJECT = "notifications.envoy.catchup.visibility" as const;
/** The KV buckets of presence, session positions, transfers and context records. */
export const ENVOY_PRESENCE_BUCKET = "envoy_presence" as const;
export const ENVOY_POSITIONS_BUCKET = "envoy_session_positions" as const;
export const ENVOY_TRANSFERS_BUCKET = "envoy_transfers" as const;
export const ENVOY_CONTEXT_RECORDS_BUCKET = "envoy_context_records" as const;
/** What a private project's lane begins with, before the project and the public subject. */
export const PRIVATE_PROJECT_SUBJECT_PREFIX = "private." as const;
/** The name of the stream behind a KV bucket is this prefix and the bucket's name. */
export const KV_STREAM_PREFIX = "KV_" as const;
/** What a JetStream direct get's subject begins with, before the stream's name, a dot and the
 *  subject whose last message it reads. */
export const JETSTREAM_DIRECT_GET_PREFIX = "$JS.API.DIRECT.GET." as const;

/**
 * The most bytes a session id of the legacy path holds: the session's legacy position key,
 * `<sid>.legacy` (`envoyLegacyPositionKey`), holds it, and so does its legacy consumer, named
 * `s-<sid>` (`bus.SessionConsumerName`), whose name NATS refuses over 255 bytes
 * (`maxConsumerNameBytes` in packages/envoy/internal/bus/stream.go), so no session the listener
 * delivers to today has a longer id. Every other key and subject builder takes the longer ids of
 * the native path (ENVOY_NATIVE_SESSION_ID_MAX_BYTES).
 */
export const ENVOY_SESSION_ID_MAX_BYTES = 253;

/**
 * The characters of a session id of either path. The presence, position and transfer keys hold the
 * session id, and nats.go refuses a KV key byte outside `[-/_=.a-zA-Z0-9]`; the id is one token of
 * those keys and of every subject below, so it holds no `.`.
 */
export const ENVOY_SESSION_ID_PATTERN = /^[-/_=A-Za-z0-9]+$/;

/**
 * The most bytes a catch-up verb holds. A session service subject,
 * `envoy.catchup.v1.<verb>.session.<sid>.<ctx>`, is 91 bytes besides the verb and the session id,
 * and the presence key subject of the longest instance token 106 besides the session id, so with a
 * verb of at most 15 bytes no service subject is longer than that presence key subject, and no verb
 * lowers ENVOY_NATIVE_SESSION_ID_MAX_BYTES.
 */
export const ENVOY_CATCHUP_VERB_MAX_BYTES = 15;
/** A catch-up verb: one lowercase word of at most ENVOY_CATCHUP_VERB_MAX_BYTES bytes. */
export const ENVOY_CATCHUP_VERB_PATTERN = new RegExp(
  `^[a-z][a-z0-9_-]{0,${ENVOY_CATCHUP_VERB_MAX_BYTES - 1}}$`
);

/**
 * The most bytes a client instance id holds: twice the 32 hexadecimal characters every client
 * mints (`newClientInstanceID` in `@legion/envoy-client`'s transport). A presence key's instance
 * token is its base64url, so the native session-id bound reads it here, and
 * `ENVOY_PRESENCE_LIMITS.client_instance_id` in envoy-native-records.ts is this.
 */
export const ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES = 64;

/** What a session context's subject holds after its session id: a dot and the context id. */
const CONTEXT_TOKEN_BYTES = 1 + DIGEST_HEX_LENGTH;
/** What a session service subject holds between its verb and its session id. */
const SESSION_SERVICE_TOKEN = ".session.";
/** The role service's verb of the ordered role catch-up. */
const ROLE_CATCHUP_VERB = "catchup";
/** What every chain request subject begins with: the role service's prefix and the chain verb. */
const ROLE_CHAIN_PREFIX = `${ENVOY_ROLE_SERVICE_PREFIX}${ENVOY_ROLE_CHAIN_VERB}.`;
/** The longest instance token of a presence key: the base64url, with no padding, of the longest
 *  client instance id, 86 characters. */
const PRESENCE_INSTANCE_TOKEN_MAX_BYTES = Math.ceil((ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES * 8) / 6);

/**
 * What the longest session subject these builders and envoy-native-records.ts's make holds besides
 * its session id, 106 bytes: the larger of the session mailbox subject (101), the live subject
 * (84), the head subject (93, as long as the head key's subject), the dead-letter subject (96),
 * the session service subject of the longest verb (106), the role catch-up subject (96), the
 * transfer key subject (20) and the presence key subject of the longest instance token
 * (19 + 1 + 86 = 106). The agent-input subject and the project-less direct message hold fewer, and
 * the native position key, the predecessor-progress key and the context records' other keys are
 * digests, as long whatever the session id. envoy-native-subjects.test.ts measures each builder
 * and holds this to them.
 */
const SESSION_SUBJECT_MAX_OVERHEAD = Math.max(
  ENVOY_SESSION_MAILBOX_PREFIX.length + CONTEXT_TOKEN_BYTES,
  ENVOY_SESSION_LIVE_PREFIX.length + CONTEXT_TOKEN_BYTES,
  ENVOY_CONTEXT_PREFIX.length + CONTEXT_TOKEN_BYTES,
  ENVOY_DEAD_LETTER_PREFIX.length + CONTEXT_TOKEN_BYTES,
  ENVOY_CATCHUP_PREFIX.length +
    ENVOY_CATCHUP_VERB_MAX_BYTES +
    SESSION_SERVICE_TOKEN.length +
    CONTEXT_TOKEN_BYTES,
  ENVOY_ROLE_SERVICE_PREFIX.length +
    ROLE_CATCHUP_VERB.length +
    SESSION_SERVICE_TOKEN.length +
    CONTEXT_TOKEN_BYTES,
  `$KV.${ENVOY_TRANSFERS_BUCKET}.`.length,
  `$KV.${ENVOY_PRESENCE_BUCKET}.`.length + 1 + PRESENCE_INSTANCE_TOKEN_MAX_BYTES
);

/**
 * The most bytes a reply subject that a native library sends holds after its session context's
 * reply prefix, `_INBOX_envoy.session.<sid>.<ctx>` (`sessionReplyPrefix`): the native libraries'
 * own reply form, a dot and a 32-character hexadecimal id of 128 bits for the context's inbox,
 * then a dot and a second such id for each request, 1 + 32 + 1 + 32 = 66 bytes; a presence put
 * sends one. It covers the 32 bytes that nats.go v1.55.0 and nats.js v3.5.0 append to an inbox
 * prefix for a mux request's reply (a dot, a 22-character NUID, a dot and an 8-character token)
 * and the 23 of nats.js's inbox with no mux. `scripts/gen-go.ts` emits it as
 * `native.NativeReplySuffixMaxBytes`.
 */
export const ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES = 66;

/** What the longest reply subject of a session context's request holds besides its session id,
 *  152 bytes: its reply prefix, `_INBOX_envoy.session.<sid>.<ctx>` (`sessionReplyPrefix`, 21 + 65),
 *  and the longest suffix a native library writes after it, ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES
 *  (66). */
const SESSION_REPLY_MAX_OVERHEAD =
  ENVOY_SESSION_INBOX_PREFIX.length + CONTEXT_TOKEN_BYTES + ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES;

/** The bytes of one whole protocol line a client sends, whose arguments are `argumentBytes` long:
 *  its verb, a space before each argument, and the closing CRLF. */
function clientLineBytes(verb: string, ...argumentBytes: number[]): number {
  return verb.length + argumentBytes.reduce((sum, bytes) => sum + 1 + bytes, 0) + "\r\n".length;
}

/** The largest token, a session id or a chain caller's identity, for which `bytesAt(sidBytes)`, a
 *  length that grows by the same whole number of bytes for each byte of the token, stays within
 *  `limit`. */
function largestSessionIdWithin(limit: number, bytesAt: (sidBytes: number) => number): number {
  const fixed = bytesAt(0);
  return Math.floor((limit - fixed) / (bytesAt(1) - fixed));
}

/**
 * The most bytes a session id of the native path holds: the largest session id for which both of
 * these hold.
 * - Every session subject the protocol builds, and every reply subject of a session context's
 *   request, fits SUBJECT_MAX_BYTES. The longest session subject holds 106 bytes besides the
 *   session id (SESSION_SUBJECT_MAX_OVERHEAD), the presence key subject of the longest instance
 *   token, `$KV.envoy_presence.<sid>.<instance>`, among them, and the longest reply subject 152
 *   (SESSION_REPLY_MAX_OVERHEAD), so the subjects alone allow 4,032 − 152 = 3,880 bytes.
 * - Every protocol line a session's client sends fits NATS_MAX_CONTROL_LINE_BYTES, measured whole:
 *   its verb, its spaces and its closing CRLF. The longest is
 *   `HPUB <subject> <reply> <header size> <total size>\r\n`, a presence put's request among them,
 *   with that subject, that reply subject and both sizes at NATS_SIZE_FIELD_MAX_DIGITS:
 *   4 + 1 + (106 + sid) + 1 + (152 + sid) + 1 + 9 + 1 + 9 + 2 = 2·sid + 286 ≤ 4,096, so
 *   sid ≤ 1,905. `PUB <subject> <reply> <size>\r\n` is 11 bytes shorter and allows 1,910, and
 *   `SUB <subject> <sid>\r\n` holds one session-bearing subject: a session subscribes to its live
 *   subject and to subjects under its reply prefix, none longer than that reply subject, so with
 *   that reply subject and a subscription id of NATS_SUBSCRIPTION_ID_MAX_DIGITS it allows
 *   4,096 − 178 = 3,918. A line the server sends a client (`MSG`, `HMSG`) and a line between
 *   servers do not count.
 * So the bound is 1,905 bytes, which the HPUB line sets. The legacy path keeps its own cap,
 * ENVOY_SESSION_ID_MAX_BYTES. envoy-native-subjects.test.ts builds every subject and line at the
 * bound with the builders and one byte past it, and computes the bound again from the builders.
 */
export const ENVOY_NATIVE_SESSION_ID_MAX_BYTES = Math.min(
  largestSessionIdWithin(SUBJECT_MAX_BYTES, (sid) => sid + SESSION_SUBJECT_MAX_OVERHEAD),
  largestSessionIdWithin(SUBJECT_MAX_BYTES, (sid) => sid + SESSION_REPLY_MAX_OVERHEAD),
  largestSessionIdWithin(NATS_MAX_CONTROL_LINE_BYTES, (sid) =>
    clientLineBytes(
      "PUB",
      sid + SESSION_SUBJECT_MAX_OVERHEAD,
      sid + SESSION_REPLY_MAX_OVERHEAD,
      NATS_SIZE_FIELD_MAX_DIGITS
    )
  ),
  largestSessionIdWithin(NATS_MAX_CONTROL_LINE_BYTES, (sid) =>
    clientLineBytes(
      "HPUB",
      sid + SESSION_SUBJECT_MAX_OVERHEAD,
      sid + SESSION_REPLY_MAX_OVERHEAD,
      NATS_SIZE_FIELD_MAX_DIGITS,
      NATS_SIZE_FIELD_MAX_DIGITS
    )
  ),
  largestSessionIdWithin(NATS_MAX_CONTROL_LINE_BYTES, (sid) =>
    clientLineBytes(
      "SUB",
      sid + Math.max(SESSION_SUBJECT_MAX_OVERHEAD, SESSION_REPLY_MAX_OVERHEAD),
      NATS_SUBSCRIPTION_ID_MAX_DIGITS
    )
  )
);

/** The longest chain caller's bytes, a token of each chain request subject and reply prefix. */
const ROLE_CHAIN_CALLER_MAX_BYTES = Math.max(
  ...ENVOY_ROLE_CHAIN_CALLERS.map((caller) => caller.length)
);

/** What a chain request subject holds besides its identity, 34 bytes:
 *  `envoy.roles.v1.successors.<caller>.` of the longer caller, `catchup`. */
const ROLE_CHAIN_SUBJECT_MAX_OVERHEAD = ROLE_CHAIN_PREFIX.length + ROLE_CHAIN_CALLER_MAX_BYTES + 1;

/** What the longest reply subject of a chain request holds besides its identity, 87 bytes: its
 *  reply prefix, `_INBOX_envoy.<caller>.` of the longer caller (21), and the longest suffix a
 *  native library writes after it, ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES (66). */
const ROLE_CHAIN_REPLY_MAX_OVERHEAD =
  ENVOY_CALLER_INBOX_PREFIX.length +
  ROLE_CHAIN_CALLER_MAX_BYTES +
  1 +
  ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES;

/**
 * The most bytes a chain caller's identity holds, derived as ENVOY_NATIVE_SESSION_ID_MAX_BYTES is:
 * the largest identity for which both of these hold.
 * - The reply subject of a chain request fits SUBJECT_MAX_BYTES. It holds 87 bytes besides the
 *   identity (ROLE_CHAIN_REPLY_MAX_OVERHEAD), so it allows 4,032 − 87 = 3,945 bytes; the request
 *   subject, 34 bytes besides it (ROLE_CHAIN_SUBJECT_MAX_OVERHEAD), is shorter.
 * - The PUB and HPUB lines a caller sends with its request subject and that reply subject fit
 *   NATS_MAX_CONTROL_LINE_BYTES, measured whole: the verb, the spaces and the closing CRLF, with
 *   each size field at NATS_SIZE_FIELD_MAX_DIGITS.
 *   `HPUB <subject> <reply> <header size> <total size>\r\n` is
 *   4 + 1 + (34 + id) + 1 + (87 + id) + 1 + 9 + 1 + 9 + 2 = 2·id + 149 ≤ 4,096, so id ≤ 1,973, and
 *   `PUB <subject> <reply> <size>\r\n` is 11 bytes shorter and allows 1,979.
 * So the bound is 1,973 bytes, which the HPUB line sets. A longer identity builds a subject that
 * NATS refuses at the first request, so the builders and the parser refuse it.
 * envoy-native-subjects.test.ts builds each subject and line at the bound with the builders and
 * one byte past it, and computes the bound again from the builders.
 */
export const ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES = Math.min(
  largestSessionIdWithin(SUBJECT_MAX_BYTES, (id) => id + ROLE_CHAIN_REPLY_MAX_OVERHEAD),
  largestSessionIdWithin(NATS_MAX_CONTROL_LINE_BYTES, (id) =>
    clientLineBytes(
      "PUB",
      id + ROLE_CHAIN_SUBJECT_MAX_OVERHEAD,
      id + ROLE_CHAIN_REPLY_MAX_OVERHEAD,
      NATS_SIZE_FIELD_MAX_DIGITS
    )
  ),
  largestSessionIdWithin(NATS_MAX_CONTROL_LINE_BYTES, (id) =>
    clientLineBytes(
      "HPUB",
      id + ROLE_CHAIN_SUBJECT_MAX_OVERHEAD,
      id + ROLE_CHAIN_REPLY_MAX_OVERHEAD,
      NATS_SIZE_FIELD_MAX_DIGITS,
      NATS_SIZE_FIELD_MAX_DIGITS
    )
  )
);

/** A character no subject token holds: `.`, `*`, `>`, a control character as Go's
 *  `unicode.IsControl` reads one, or white space as its `unicode.IsSpace` does. */
const NOT_IN_TOKEN = new RegExp(`[.*>\\p{Cc}${GO_SPACE_CLASS}]`, "u");

/**
 * Whether `token` is one NATS subject token that names nothing but itself: non-empty, well-formed
 * text holding no `.`, `*`, `>`, white space as Go's `unicode.IsSpace` reads it, or control
 * character as `unicode.IsControl` does. The Go twin, `native.ValidSubjectToken`, restates
 * `natsgrant.SessionToken`'s rule, and asks valid UTF-8 as this asks well-formed text.
 */
export function isSubjectToken(token: string): boolean {
  return token !== "" && isWellFormedText(token) && !NOT_IN_TOKEN.test(token);
}

/** Whether `sid` is a session id of the native path: at most `ENVOY_NATIVE_SESSION_ID_MAX_BYTES`
 *  bytes of `ENVOY_SESSION_ID_PATTERN`, the bound read first. */
export function isNativeSessionId(sid: string): boolean {
  return sid.length <= ENVOY_NATIVE_SESSION_ID_MAX_BYTES && ENVOY_SESSION_ID_PATTERN.test(sid);
}

/** Whether `sid` is a session id of the legacy path, which `<sid>.legacy` names: at most
 *  `ENVOY_SESSION_ID_MAX_BYTES` bytes of `ENVOY_SESSION_ID_PATTERN`, the bound read first. */
export function isLegacySessionId(sid: string): boolean {
  return sid.length <= ENVOY_SESSION_ID_MAX_BYTES && ENVOY_SESSION_ID_PATTERN.test(sid);
}

/** Whether `ctx` is a context id: lowercase hexadecimal SHA-256 (`contextId`). */
export function isContextId(ctx: string): boolean {
  return isDigestHex(ctx);
}

/** The session and context a session context's mailbox subject names (`sessionMailboxSubject`),
 *  or undefined for any other subject. */
export function parseSessionMailboxSubject(
  subject: string
): { readonly sid: string; readonly ctx: string } | undefined {
  if (!subject.startsWith(ENVOY_SESSION_MAILBOX_PREFIX)) return undefined;
  const [sid = "", ctx = "", ...extra] = subject
    .slice(ENVOY_SESSION_MAILBOX_PREFIX.length)
    .split(".");
  return extra.length === 0 && isNativeSessionId(sid) && isContextId(ctx)
    ? { sid, ctx }
    : undefined;
}

/** The project a Legion project token names, as the `notifications.legion.>` row of
 *  `subjectProject` reads it: the token's upper case when the token is lowercase letters and
 *  digits and that upper case is a project key, and undefined otherwise. */
export function legionTokenProject(token: string): string | undefined {
  if (!isLegionProjectToken(token)) return undefined;
  const project = token.toUpperCase();
  return PROJECT_KEY_PATTERN.test(project) ? project : undefined;
}

function refuse(what: string, value: unknown): never {
  // JSON.stringify writes no bigint, and NaN or an infinity as null; String writes each as itself.
  throw new Error(`${what}: ${typeof value === "string" ? JSON.stringify(value) : String(value)}`);
}

/** `sid`, refused unless it is a session id of the native path. */
function nativeSessionId(sid: string): string {
  if (!isNativeSessionId(sid)) refuse("not a session id of the native path", sid);
  return sid;
}

function sessionAndContext(sid: string, ctx: string): string {
  nativeSessionId(sid);
  if (!isContextId(ctx)) refuse("not a context id", ctx);
  return `${sid}.${ctx}`;
}

function bounded(subject: string): string {
  if (utf8Bytes(subject) > SUBJECT_MAX_BYTES) {
    refuse(`a subject longer than ${SUBJECT_MAX_BYTES} bytes`, subject);
  }
  return subject;
}

/** The largest fence partition: the Go builders take a partition as a uint64. */
const PARTITION_MAX = 2n ** 64n - 1n;

/**
 * A fence partition's token, the decimal the Go builders write for the same uint64: a bigint from
 * 0 to 2^64 − 1, or a number that is a whole number in that range, 2^53 and past included. A
 * number goes through BigInt, which writes its exact value, where String writes the shortest
 * decimal that reads back as the number (1152921504606847000 for 2^60). A negative value, a
 * fraction, NaN, an infinity and a value past 2^64 − 1 are refused.
 */
function partitionToken(partition: number | bigint): string {
  const value =
    typeof partition === "bigint"
      ? partition
      : Number.isInteger(partition)
        ? BigInt(partition)
        : undefined;
  if (value === undefined || value < 0n || value > PARTITION_MAX) {
    refuse("not a partition number", partition);
  }
  return value.toString();
}

function legionToken(token: string): string {
  if (!isLegionProjectToken(token)) refuse("not a Legion project token", token);
  return token;
}

export function sessionMailboxSubject(sid: string, ctx: string): string {
  return `${ENVOY_SESSION_MAILBOX_PREFIX}${sessionAndContext(sid, ctx)}`;
}

/** `prefix` followed by `project` and `role`, the two tokens a role's subjects end in, neither
 *  changed: `project` a project key, or `NO_PROJECT` for a role of no project, and `role` one
 *  subject token. A subject past SUBJECT_MAX_BYTES is refused. */
function underRole(prefix: string, project: string, role: string): string {
  if (project !== NO_PROJECT && !PROJECT_KEY_PATTERN.test(project)) {
    refuse("not a project key", project);
  }
  if (!isSubjectToken(role)) refuse("not a role of one subject token", role);
  return bounded(`${prefix}${project}.${role}`);
}

/** A role's mailbox, under its project as a token of its own. */
export function roleMailboxSubject(project: string, role: string): string {
  return underRole(ENVOY_ROLE_MAILBOX_PREFIX, project, role);
}

export function sessionLiveSubject(sid: string, ctx: string): string {
  return `${ENVOY_SESSION_LIVE_PREFIX}${sessionAndContext(sid, ctx)}`;
}

/**
 * A repository's authority record, keyed by the GitHub producers' own encoding of the repository
 * (`sanitizeSubjectSegment` of the owner and of the name, as `githubSubject` writes them) in lower
 * case, so `acme/a.b` and `acme/A_B` share one key. Only ASCII letters are lowered: a GitHub owner
 * and name are ASCII, and both languages lower those alike.
 */
export function repositoryAuthoritySubject(owner: string, repo: string): string {
  const key = [owner, repo].map((part) => {
    const token = sanitizeSubjectSegment(part).replace(/[A-Z]/g, (letter) => letter.toLowerCase());
    if (!isSubjectToken(token)) refuse("not a repository part of one subject token", part);
    return token;
  });
  return bounded(`${ENVOY_AUTHORITY_RECORD_PREFIX}${key.join(".")}`);
}

/** A session context's head subject, `notifications.envoy.context.<sid>.<ctx>`: exactly as long
 *  as its head key's subject (`contextHeadKeySubject` in envoy-native-context-records.ts), since
 *  the source's subject transform copies the key's two tokens and both prefixes are 28 bytes. */
export function contextSubject(sid: string, ctx: string): string {
  return `${ENVOY_CONTEXT_PREFIX}${sessionAndContext(sid, ctx)}`;
}

/** A fan-out partition owner's request to retire a context of the partition:
 *  `notifications.envoy.retire.<partition>`, the partition the uint64 the fence subjects take. */
export function retirementRequestSubject(partition: number | bigint): string {
  return `${ENVOY_RETIRE_PREFIX}${partitionToken(partition)}`;
}

/** A session context's catch-up request: `envoy.catchup.v1.<verb>.session.<sid>.<ctx>`. */
export function sessionServiceSubject(verb: string, sid: string, ctx: string): string {
  if (!ENVOY_CATCHUP_VERB_PATTERN.test(verb)) refuse("not a catch-up verb", verb);
  return bounded(
    `${ENVOY_CATCHUP_PREFIX}${verb}${SESSION_SERVICE_TOKEN}${sessionAndContext(sid, ctx)}`
  );
}

/** A session context's ordered role catch-up request,
 *  `envoy.roles.v1.catchup.session.<sid>.<ctx>`: the role service's request subject under the verb
 *  `catchup` for a session caller, of the context that sends it, which may be any context of the
 *  session whose scope sees the role's project. */
export function roleCatchupSubject(sid: string, ctx: string): string {
  return `${ENVOY_ROLE_SERVICE_PREFIX}${ROLE_CATCHUP_VERB}${SESSION_SERVICE_TOKEN}${sessionAndContext(sid, ctx)}`;
}

function isRoleChainCaller(caller: string): caller is RoleChainCaller {
  return (ENVOY_ROLE_CHAIN_CALLERS as readonly string[]).includes(caller);
}

/** Whether `identity` is a chain caller's identity: one subject token of at most
 *  ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES bytes, the bound read first. The builders and the parser
 *  both ask it, so the parser refuses whatever the builders refuse. */
function isRoleChainIdentity(identity: string): boolean {
  return utf8Bytes(identity) <= ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES && isSubjectToken(identity);
}

/** `caller` and `identity`, the two tokens a chain request subject and its reply prefix end in. */
function callerAndIdentity(caller: string, identity: string): string {
  if (!isRoleChainCaller(caller)) refuse("not a chain caller", caller);
  if (!isRoleChainIdentity(identity)) {
    refuse(
      `not an identity of one subject token of at most ${ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES} bytes`,
      identity
    );
  }
  return `${caller}.${identity}`;
}

/** A chain caller's request to the role service, `envoy.roles.v1.successors.<caller>.<identity>`:
 *  `caller` one of ENVOY_ROLE_CHAIN_CALLERS and `identity` one subject token of at most
 *  ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES bytes. */
export function roleChainSubject(caller: string, identity: string): string {
  return `${ROLE_CHAIN_PREFIX}${callerAndIdentity(caller, identity)}`;
}

/** The reply prefix of a chain caller's requests, `_INBOX_envoy.<caller>.<identity>`, for the
 *  caller and identity `roleChainSubject` takes. */
export function roleChainReplyPrefix(caller: string, identity: string): string {
  return `${ENVOY_CALLER_INBOX_PREFIX}${callerAndIdentity(caller, identity)}`;
}

/** The caller and identity a chain request subject names (`roleChainSubject`), or undefined for
 *  any other subject, a reply prefix among them. */
export function parseRoleChainSubject(
  subject: string
): { caller: RoleChainCaller; identity: string } | undefined {
  if (!subject.startsWith(ROLE_CHAIN_PREFIX)) return undefined;
  const [caller = "", identity = "", ...extra] = subject.slice(ROLE_CHAIN_PREFIX.length).split(".");
  return extra.length === 0 && isRoleChainCaller(caller) && isRoleChainIdentity(identity)
    ? { caller, identity }
    : undefined;
}

export function sessionReplyPrefix(sid: string, ctx: string): string {
  return `${ENVOY_SESSION_INBOX_PREFIX}${sessionAndContext(sid, ctx)}`;
}

export function copyFenceSubject(partition: number | bigint): string {
  return `${ENVOY_COPY_FENCE_PREFIX}${partitionToken(partition)}`;
}

export function mailboxFenceSubject(partition: number | bigint): string {
  return `${ENVOY_MAILBOX_FENCE_PREFIX}${partitionToken(partition)}`;
}

export function deadLetterSubject(sid: string, ctx: string): string {
  return `${ENVOY_DEAD_LETTER_PREFIX}${sessionAndContext(sid, ctx)}`;
}

/**
 * A role's dead letters, `notifications.envoy.deadletter.r.<project>.<role>`, under the grammar of
 * `roleMailboxSubject`. Its three tokens after ENVOY_DEAD_LETTER_PREFIX, where `deadLetterSubject`
 * makes two, keep `notifications.envoy.deadletter.r.*.*` and `notifications.envoy.deadletter.*.*`
 * from matching one subject, a session id `r`'s included. Its prefix is as long as
 * ENVOY_ROLE_MAILBOX_PREFIX, so a role whose mailbox subject fits has a dead-letter subject that
 * fits.
 */
export function roleDeadLetterSubject(project: string, role: string): string {
  return underRole(ENVOY_ROLE_DEAD_LETTER_PREFIX, project, role);
}

/** The subject of a session's transfer key, `<sid>` in the `envoy_transfers` bucket. */
export function transferKeySubject(sid: string): string {
  return `$KV.${ENVOY_TRANSFERS_BUCKET}.${nativeSessionId(sid)}`;
}

/** A Legion daemon's trusted read, under its project token. */
export function daemonReadSubject(token: string): string {
  return `${ENVOY_CATCHUP_PREFIX}read.daemon.${legionToken(token)}`;
}

export function daemonReplyPrefix(token: string): string {
  return `${ENVOY_DAEMON_INBOX_PREFIX}${legionToken(token)}`;
}

/** Every native family of the source and mailbox streams, each as the pattern naming all of it
 *  (a prefix and `>`) or as the one literal subject it is: `subjectProject` has a row for each,
 *  answering no project. */
export function envoyNativeFamilies(): string[] {
  return [
    `${ENVOY_SESSION_MAILBOX_PREFIX}>`,
    `${ENVOY_ROLE_MAILBOX_PREFIX}>`,
    `${ENVOY_MAILBOX_FENCE_PREFIX}>`,
    `${ENVOY_CONTEXT_PREFIX}>`,
    `${ENVOY_AUTHORITY_RECORD_PREFIX}>`,
    ENVOY_AUTHORITY_PASS_SUBJECT,
    ENVOY_AUTHORITY_INDEX_SUBJECT,
    `${ENVOY_COPY_FENCE_PREFIX}>`,
    `${ENVOY_DEAD_LETTER_PREFIX}>`,
    AGENT_INPUT_CUT_SUBJECT,
    ENVOY_CATCHUP_VISIBILITY_SUBJECT,
    `${ENVOY_RETIRE_PREFIX}>`,
  ];
}

/**
 * A project's wake lane: `legionWakeSubject` of the project's token (`legionProjectToken`), so
 * `INFRA` wakes on `notifications.legion.infra.wake`; a private project's lane is
 * `private.<project>.` followed by that subject, which needs the project to be one subject token.
 * The Go twin is `listenerwire.ProjectWakeSubject`.
 */
export function projectWakeSubject(project: string, isPrivate: boolean): string {
  const subject = legionWakeSubject(legionProjectToken(project, "project"));
  if (!isPrivate) return subject;
  if (!isSubjectToken(project)) refuse("not a private project of one subject token", project);
  return bounded(`${PRIVATE_PROJECT_SUBJECT_PREFIX}${project}.${subject}`);
}

/** The token after a daemon's project token that opens its agent-input family. */
export const AGENT_INPUT_SEGMENT = "input" as const;
/** The one version of the agent-input family this build reads and writes. */
export const AGENT_INPUT_VERSION = "v1" as const;
export const AGENT_INPUT_KINDS = ["instruction", "control"] as const;
export type AgentInputKind = (typeof AGENT_INPUT_KINDS)[number];

/** What `parseAgentInputSubject` tells a subject apart as: one of the family, a subject under the
 *  family's prefix that does not parse, and a subject outside the family. */
export const AGENT_INPUT_IN_FAMILY = "agent_input" as const;
export const AGENT_INPUT_MALFORMED = "malformed" as const;
export const AGENT_INPUT_OUTSIDE = "outside" as const;

/** Why a subject under the family's prefix does not parse, in the order the parser asks. */
export const AGENT_INPUT_MALFORMED_REASONS = [
  "empty_token",
  "wildcard_token",
  "project_less_token",
  "token_names_no_project",
  "token_count",
  "unsupported_version",
  "invalid_session",
  "unknown_kind",
] as const;
export type AgentInputMalformedReason = (typeof AGENT_INPUT_MALFORMED_REASONS)[number];

/** The permanent refusal a library gives a family copy it does not hand the host, and its cases:
 *  a copy from a role mailbox, a copy for another session, a copy whose origin project is not its
 *  token's, a copy of a version or kind the library does not support, and an origin subject under
 *  the family's prefix that does not parse. */
export const AGENT_INPUT_REFUSED = "agent_input_refused" as const;
export const AGENT_INPUT_REFUSAL_CASES = [
  "role_mailbox",
  "other_session",
  "project_mismatch",
  "unsupported_version_or_kind",
  "malformed",
] as const;
export type AgentInputRefusalCase = (typeof AGENT_INPUT_REFUSAL_CASES)[number];

/** One agent input's subject read back: the daemon's project token and the project it names, the
 *  addressed session, the kind and the version. */
export interface AgentInput {
  readonly token: string;
  readonly project: string;
  readonly session: string;
  readonly kind: AgentInputKind;
  readonly version: string;
}

export type AgentInputParse =
  | { readonly class: typeof AGENT_INPUT_IN_FAMILY; readonly input: AgentInput }
  | { readonly class: typeof AGENT_INPUT_MALFORMED; readonly reason: AgentInputMalformedReason }
  | { readonly class: typeof AGENT_INPUT_OUTSIDE };

function isAgentInputKind(kind: string): kind is AgentInputKind {
  return (AGENT_INPUT_KINDS as readonly string[]).includes(kind);
}

/** The subject of one daemon instruction or control:
 *  `notifications.legion.<token>.input.v1.<sid>.<kind>`. The token must name a project. */
export function agentInputSubject(token: string, sid: string, kind: string): string {
  if (legionTokenProject(token) === undefined) refuse("not a token that names a project", token);
  nativeSessionId(sid);
  if (!isAgentInputKind(kind)) refuse("not an agent-input kind", kind);
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}.${AGENT_INPUT_SEGMENT}.${AGENT_INPUT_VERSION}.${sid}.${kind}`;
}

/**
 * Reads `subject` against the agent-input family. A subject under the family's prefix,
 * `notifications.legion.<token>.input.` followed by at least one more token, is one of the family
 * only when it is exactly `<token>.input.v1.<sid>.<kind>` with a token that names a project, a
 * session id and a known kind; any other subject under the prefix is malformed, with the first
 * reason found. Every other subject is outside the family, `notifications.legion.infra.state`
 * among them.
 */
export function parseAgentInputSubject(subject: string): AgentInputParse {
  if (!subject.startsWith(LEGION_NOTICE_TOPIC_PREFIX)) return { class: AGENT_INPUT_OUTSIDE };
  // The prefix is two tokens, which hold no dot, so the split's first two are its own.
  const tokens = subject.split(".");
  const [, , token = "", segment] = tokens;
  if (tokens.length < 5 || segment !== AGENT_INPUT_SEGMENT) return { class: AGENT_INPUT_OUTSIDE };
  const malformed = (reason: AgentInputMalformedReason): AgentInputParse => ({
    class: AGENT_INPUT_MALFORMED,
    reason,
  });
  if (token === "") return malformed("empty_token");
  if (token === "*" || token === ">") return malformed("wildcard_token");
  if (token === NO_PROJECT) return malformed("project_less_token");
  const project = legionTokenProject(token);
  if (project === undefined) return malformed("token_names_no_project");
  const rest = tokens.slice(4);
  if (rest.length !== 3) return malformed("token_count");
  const [version = "", session = "", kind = ""] = rest;
  if (version !== AGENT_INPUT_VERSION) return malformed("unsupported_version");
  if (!isNativeSessionId(session)) return malformed("invalid_session");
  if (!isAgentInputKind(kind)) return malformed("unknown_kind");
  return { class: AGENT_INPUT_IN_FAMILY, input: { token, project, session, kind, version } };
}

/** The verified origin a library gives the host for one copy: the origin subject and project
 *  fan-out wrote, and, for the agent-input family alone, the parsed input. */
export interface NativeOrigin {
  readonly subject: string;
  readonly project: string;
  readonly agentInput?: AgentInput;
}

export interface AgentInputRefusal {
  readonly reason: typeof AGENT_INPUT_REFUSED;
  readonly case: AgentInputRefusalCase;
}

/** The copy a library reads the origin of: the mailbox subject the frame names, the copy's
 *  `Envoy-Origin-Subject` and `Envoy-Origin-Project`, and the session receiving it. */
export interface NativeOriginFrame {
  readonly mailboxSubject: string;
  readonly originSubject: string;
  readonly originProject: string;
  readonly session: string;
}

/**
 * The origin of one accepted copy, or the refusal of a family copy the host must not handle. A
 * subject outside the family is ordinary input whatever its body says. A subject under the
 * family's prefix is refused when it comes from a role mailbox, when it does not parse (an
 * unsupported version or kind, or any other malformed subject), when it addresses another session
 * and when its origin project is not its token's, in that order.
 */
export function readNativeOrigin(
  frame: NativeOriginFrame
): { readonly origin: NativeOrigin } | { readonly refused: AgentInputRefusal } {
  const refused = (refusalCase: AgentInputRefusalCase) => ({
    refused: { reason: AGENT_INPUT_REFUSED, case: refusalCase },
  });
  const parsed = parseAgentInputSubject(frame.originSubject);
  if (parsed.class === AGENT_INPUT_OUTSIDE) {
    return { origin: { subject: frame.originSubject, project: frame.originProject } };
  }
  if (frame.mailboxSubject.startsWith(ENVOY_ROLE_MAILBOX_PREFIX)) return refused("role_mailbox");
  if (parsed.class === AGENT_INPUT_MALFORMED) {
    return refused(
      parsed.reason === "unsupported_version" || parsed.reason === "unknown_kind"
        ? "unsupported_version_or_kind"
        : "malformed"
    );
  }
  if (parsed.input.session !== frame.session) return refused("other_session");
  if (parsed.input.project !== frame.originProject) return refused("project_mismatch");
  return {
    origin: {
      subject: frame.originSubject,
      project: frame.originProject,
      agentInput: parsed.input,
    },
  };
}
