import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { GO_SPACE_CLASS, isDigestHex, isWellFormedText } from "./envoy-native-text";
import { isLegionProjectToken, legionProjectToken } from "./legion-roles";
import {
  LEGION_NOTICE_TOPIC_PREFIX,
  legionWakeSubject,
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
/** A session context's dead letters: `<prefix><sid>.<ctx>`. */
export const ENVOY_DEAD_LETTER_PREFIX = "notifications.envoy.deadletter." as const;
/** Catch-up's request subjects: `<prefix><verb>.session.<sid>.<ctx>` for a session context and
 *  `<prefix>read.daemon.<token>` for a daemon's trusted read. */
export const ENVOY_CATCHUP_PREFIX = "envoy.catchup.v1." as const;
/** The reply prefix of a session context's requests: `<prefix><sid>.<ctx>`. */
export const ENVOY_SESSION_INBOX_PREFIX = "_INBOX_envoy.session." as const;
/** The reply prefix of a daemon's requests: `<prefix><token>`. */
export const ENVOY_DAEMON_INBOX_PREFIX = "_INBOX_envoy.daemon." as const;
/** The barrier the operator's `agent-input-cut` verb publishes, a named control family of
 *  ENVOY_NOTIFICATIONS that answers no project. */
export const AGENT_INPUT_CUT_SUBJECT = "notifications.envoy.agentinput.cut" as const;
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
 * The most bytes a session id of the native path holds: the largest session id for which every
 * session subject these builders and envoy-native-records.ts's make fits SUBJECT_MAX_BYTES. The
 * longest of them besides the session id is the presence key subject of the longest instance
 * token, `$KV.envoy_presence.<sid>.<instance>`: 19 bytes before the session id, a dot, and the
 * base64url of a 64-byte client instance id, 86 characters, so 4,032 − 19 − 1 − 86 = 3,926 bytes.
 * A session service subject whose verb is ENVOY_CATCHUP_VERB_MAX_BYTES long is as long; every other
 * session subject is shorter (the session mailbox subject, 101 bytes besides the session id, would
 * allow 3,931), and the native position key and the predecessor-progress key are digests, as long
 * whatever the session id. envoy-native-subjects.test.ts computes the bound from the builders and
 * holds this to it.
 */
export const ENVOY_NATIVE_SESSION_ID_MAX_BYTES = 3926;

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

/** A role's mailbox, under its project as a token of its own: a project key, or `NO_PROJECT` for a
 *  role of no project. */
export function roleMailboxSubject(project: string, role: string): string {
  if (project !== NO_PROJECT && !PROJECT_KEY_PATTERN.test(project)) {
    refuse("not a project key", project);
  }
  if (!isSubjectToken(role)) refuse("not a role of one subject token", role);
  return bounded(`${ENVOY_ROLE_MAILBOX_PREFIX}${project}.${role}`);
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
  return bounded(`${ENVOY_CATCHUP_PREFIX}${verb}.session.${sessionAndContext(sid, ctx)}`);
}

export function sessionReplyPrefix(sid: string, ctx: string): string {
  return `${ENVOY_SESSION_INBOX_PREFIX}${sessionAndContext(sid, ctx)}`;
}

/** `prefix` followed by `sid` and `ctx`, the two tokens a session context's subjects end in, each
 *  checked as every context subject's builder here checks them, and the whole bounded like
 *  `sessionServiceSubject`: the one rule a context subject built in another module, such as the
 *  role service's (`roleSessionSubject`), takes its tokens by. */
export function underSessionContext(prefix: string, sid: string, ctx: string): string {
  return bounded(`${prefix}${sessionAndContext(sid, ctx)}`);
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
    `${ENVOY_COPY_FENCE_PREFIX}>`,
    `${ENVOY_DEAD_LETTER_PREFIX}>`,
    AGENT_INPUT_CUT_SUBJECT,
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
