import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { DIGEST_HEX_LENGTH, GO_SPACE_CLASS, isDigestHex } from "./envoy-native-text";
import { isLegionProjectToken, legionProjectToken } from "./legion-roles";
import {
  GITHUB_TOPIC_PREFIX,
  LEGION_NOTICE_TOPIC_PREFIX,
  legionWakeSubject,
  NATS_MAX_CONTROL_LINE_BYTES,
  NATS_SIZE_FIELD_MAX_DIGITS,
  NATS_SUBSCRIPTION_ID_MAX_DIGITS,
  NO_PROJECT,
  SUBJECT_MAX_BYTES,
  sanitizeSubjectSegment,
} from "./subject";

export const ENVOY_SESSION_MAILBOX_PREFIX = "notifications.envoy.mailbox.session." as const;
export const ENVOY_ROLE_MAILBOX_PREFIX = "notifications.envoy.mailbox.role." as const;
export const ENVOY_MAILBOX_FENCE_PREFIX = "notifications.envoy.mailbox.fence." as const;
export const ENVOY_SESSION_LIVE_PREFIX = "envoy.live.session." as const;
export const ENVOY_AUTHORITY_RECORD_PREFIX = "notifications.envoy.authority.repository." as const;
export const ENVOY_AUTHORITY_PASS_SUBJECT = "notifications.envoy.authority.pass" as const;
/** The pass subject of ENVOY_CONTROL, where fan-out stores each pass record's leading copy before
 *  the pass record itself, one subject for every pass. */
export const ENVOY_CONTROL_PASS_SUBJECT = "notifications.envoy.control.fanout.pass" as const;
export const ENVOY_AUTHORITY_INDEX_SUBJECT = "notifications.envoy.authority.index" as const;
export const ENVOY_CONTEXT_PREFIX = "notifications.envoy.context." as const;
export const ENVOY_CONTEXT_SYNC_TOKEN = "sync" as const;
export const ENVOY_CONTEXT_SYNC_SUBJECT =
  `${ENVOY_CONTEXT_PREFIX}${ENVOY_CONTEXT_SYNC_TOKEN}` as const;
export const ENVOY_RETIRE_PREFIX = "notifications.envoy.retire." as const;
export const ENVOY_COPY_FENCE_PREFIX = "notifications.envoy.fanout.owner." as const;
export const ENVOY_DEAD_LETTER_PREFIX = "notifications.envoy.deadletter." as const;
export const ENVOY_ROLE_DEAD_LETTER_PREFIX = `${ENVOY_DEAD_LETTER_PREFIX}r.` as const;
export const ENVOY_CATCHUP_PREFIX = "envoy.catchup.v1." as const;
export const ENVOY_ROLE_SERVICE_PREFIX = "envoy.roles.v1." as const;
export const ENVOY_SESSION_INBOX_PREFIX = "_INBOX_envoy.session." as const;
export const ENVOY_DAEMON_INBOX_PREFIX = "_INBOX_envoy.daemon." as const;
export const AGENT_INPUT_CUT_SUBJECT = "notifications.envoy.agentinput.cut" as const;
export const ENVOY_CATCHUP_VISIBILITY_SUBJECT =
  "notifications.envoy.control.catchup.visibility" as const;
/** Catch-up's witness of a new sending connection (CatchupWitness), one subject of ENVOY_CONTROL
 *  for every replica's witness. */
export const ENVOY_CATCHUP_WITNESS_SUBJECT = "notifications.envoy.control.catchup.witness" as const;
/** The secrets broker's wake of one session, `<prefix><sid>`, which only the `broker-wake` kind
 *  publishes: direct mail of that session. */
export const ENVOY_BROKER_WAKE_PREFIX = "notifications.envoy.brokerwake." as const;
/** The listener's notice to a session, the dead letter of a role copy the legacy listener keeps,
 *  sent to the copy's stated sender: `<prefix><project>.<sid>`, the project a key of its own token
 *  or `NO_PROJECT`. It answers that project, so it is no native family. */
export const ENVOY_NOTICE_PREFIX = "notifications.envoy.notice." as const;
export const ENVOY_PRESENCE_BUCKET = "envoy_presence" as const;
export const ENVOY_POSITIONS_BUCKET = "envoy_session_positions" as const;
export const ENVOY_TRANSFERS_BUCKET = "envoy_transfers" as const;
export const ENVOY_CONTEXT_RECORDS_BUCKET = "envoy_context_records" as const;
export const PRIVATE_PROJECT_SUBJECT_PREFIX = "private." as const;
export const KV_STREAM_PREFIX = "KV_" as const;
export const JETSTREAM_DIRECT_GET_PREFIX = "$JS.API.DIRECT.GET." as const;

export const ENVOY_SESSION_ID_MAX_BYTES = 253;

export const ENVOY_SESSION_ID_PATTERN = /^[-/_=A-Za-z0-9]+$/;

export const ENVOY_CATCHUP_VERB_MAX_BYTES = 15;
export const ENVOY_CATCHUP_VERB_PATTERN = new RegExp(
  `^[a-z][a-z0-9_-]{0,${ENVOY_CATCHUP_VERB_MAX_BYTES - 1}}$`
);

export const ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES = 64;

const CONTEXT_TOKEN_BYTES = 1 + DIGEST_HEX_LENGTH;
const SESSION_SERVICE_TOKEN = ".session.";
const ROLE_CATCHUP_VERB = "catchup";
const PRESENCE_INSTANCE_TOKEN_MAX_BYTES = Math.ceil((ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES * 8) / 6);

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

export const ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES = 66;

const SESSION_REPLY_MAX_OVERHEAD =
  ENVOY_SESSION_INBOX_PREFIX.length + CONTEXT_TOKEN_BYTES + ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES;

function clientLineBytes(verb: string, ...argumentBytes: number[]): number {
  return verb.length + argumentBytes.reduce((sum, bytes) => sum + 1 + bytes, 0) + "\r\n".length;
}

function largestSessionIdWithin(limit: number, bytesAt: (sidBytes: number) => number): number {
  const fixed = bytesAt(0);
  return Math.floor((limit - fixed) / (bytesAt(1) - fixed));
}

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

/**
 * One NATS subject token that names nothing but itself: non-empty, well-formed text holding no `.`,
 * `*`, `>`, white space as Go's `unicode.IsSpace` reads it, or control character as
 * `unicode.IsControl` does. A lone surrogate, which has no UTF-8 encoding, is `\p{Cs}` to a `u`
 * pattern, and a surrogate pair is the one character it encodes.
 */
export const SUBJECT_TOKEN_PATTERN = new RegExp(`^[^.*>\\p{Cc}\\p{Cs}${GO_SPACE_CLASS}]+$`, "u");
export function isSubjectToken(token: string): boolean {
  return SUBJECT_TOKEN_PATTERN.test(token);
}

export function isNativeSessionId(sid: string): boolean {
  return sid.length <= ENVOY_NATIVE_SESSION_ID_MAX_BYTES && ENVOY_SESSION_ID_PATTERN.test(sid);
}

export function isLegacySessionId(sid: string): boolean {
  return sid.length <= ENVOY_SESSION_ID_MAX_BYTES && ENVOY_SESSION_ID_PATTERN.test(sid);
}

export function isContextId(ctx: string): boolean {
  return isDigestHex(ctx);
}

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

export function legionTokenProject(token: string): string | undefined {
  if (!isLegionProjectToken(token)) return undefined;
  const project = token.toUpperCase();
  return PROJECT_KEY_PATTERN.test(project) ? project : undefined;
}

function refuse(what: string, value: unknown): never {
  throw new Error(`${what}: ${typeof value === "string" ? JSON.stringify(value) : String(value)}`);
}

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

const PARTITION_MAX = 2n ** 64n - 1n;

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

function underRole(prefix: string, project: string, role: string): string {
  if (project !== NO_PROJECT && !PROJECT_KEY_PATTERN.test(project)) {
    refuse("not a project key", project);
  }
  if (!isSubjectToken(role)) refuse("not a role of one subject token", role);
  return bounded(`${prefix}${project}.${role}`);
}

export function roleMailboxSubject(project: string, role: string): string {
  return underRole(ENVOY_ROLE_MAILBOX_PREFIX, project, role);
}

export function sessionLiveSubject(sid: string, ctx: string): string {
  return `${ENVOY_SESSION_LIVE_PREFIX}${sessionAndContext(sid, ctx)}`;
}

export function repositoryAuthoritySubject(owner: string, repo: string): string {
  const key = [owner, repo].map((part) => {
    const token = sanitizeSubjectSegment(part).replace(/[A-Z]/g, (letter) => letter.toLowerCase());
    if (!isSubjectToken(token)) refuse("not a repository part of one subject token", part);
    return token;
  });
  return bounded(`${ENVOY_AUTHORITY_RECORD_PREFIX}${key.join(".")}`);
}

export function contextSubject(sid: string, ctx: string): string {
  return `${ENVOY_CONTEXT_PREFIX}${sessionAndContext(sid, ctx)}`;
}

export function retirementRequestSubject(partition: number | bigint): string {
  return `${ENVOY_RETIRE_PREFIX}${partitionToken(partition)}`;
}

export function sessionServiceSubject(verb: string, sid: string, ctx: string): string {
  if (!ENVOY_CATCHUP_VERB_PATTERN.test(verb)) refuse("not a catch-up verb", verb);
  return bounded(
    `${ENVOY_CATCHUP_PREFIX}${verb}${SESSION_SERVICE_TOKEN}${sessionAndContext(sid, ctx)}`
  );
}

export function roleCatchupSubject(sid: string, ctx: string): string {
  return `${ENVOY_ROLE_SERVICE_PREFIX}${ROLE_CATCHUP_VERB}${SESSION_SERVICE_TOKEN}${sessionAndContext(sid, ctx)}`;
}

export function sessionReplyPrefix(sid: string, ctx: string): string {
  return `${ENVOY_SESSION_INBOX_PREFIX}${sessionAndContext(sid, ctx)}`;
}

/** `prefix` followed by `sid` and `ctx`, the two tokens a session context's subjects end in, each
 *  checked as every context subject's builder here checks them, and the whole bounded as every
 *  subject is: the one rule a context subject built in another module, such as the role service's
 *  (`roleSessionSubject`), takes its tokens by. */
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

export function roleDeadLetterSubject(project: string, role: string): string {
  return underRole(ENVOY_ROLE_DEAD_LETTER_PREFIX, project, role);
}

export function transferKeySubject(sid: string): string {
  return `$KV.${ENVOY_TRANSFERS_BUCKET}.${nativeSessionId(sid)}`;
}

/** The secrets broker's wake of session `sid`: `notifications.envoy.brokerwake.<sid>`. */
export function brokerWakeSubject(sid: string): string {
  return `${ENVOY_BROKER_WAKE_PREFIX}${nativeSessionId(sid)}`;
}

/** The listener's notice to session `sid` under `project`, a project key or `NO_PROJECT`:
 *  `notifications.envoy.notice.<project>.<sid>`. */
export function noticeSubject(project: string, sid: string): string {
  if (project !== NO_PROJECT && !PROJECT_KEY_PATTERN.test(project)) {
    refuse("not a project key", project);
  }
  return `${ENVOY_NOTICE_PREFIX}${project}.${nativeSessionId(sid)}`;
}
export function daemonReadSubject(token: string): string {
  return `${ENVOY_CATCHUP_PREFIX}read.daemon.${legionToken(token)}`;
}

export function daemonReplyPrefix(token: string): string {
  return `${ENVOY_DAEMON_INBOX_PREFIX}${legionToken(token)}`;
}

/** The merge-state copy of a pull request that names one session: `<prefix><sid>.<owner>.<repo>.<n>`.
 *  Its owner and name tokens after GitHub's prefix are each `_`, so no follow of a repository's
 *  events holds it, and its session comes before the repository, so no session is read as a kind. */
export const GITHUB_MERGE_STATE_PREFIX = `${GITHUB_TOPIC_PREFIX}_._.merge_state.` as const;

/** A pull request's number as a subject writes it: a whole number from 1, with no leading zero. */
export const PULL_REQUEST_NUMBER_PATTERN = /^[1-9][0-9]*$/;

/**
 * The merge-state copy of pull request `pullRequest` of `owner`/`repo` that names session `sid`:
 * `GITHUB_MERGE_STATE_PREFIX` and `<sid>.<owner>.<repo>.<n>`, the owner and name written as
 * `githubSubject` writes them. `parseMergeStateSubject`, and its Go twin
 * `native.ParseMergeStateSubject`, read it back. It grows with its repository's name, which no
 * session publishes, so SESSION_SUBJECT_MAX_OVERHEAD leaves it out, and it is refused past
 * SUBJECT_MAX_BYTES.
 */
export function mergeStateSubject(
  owner: string,
  repo: string,
  pullRequest: string,
  sid: string
): string {
  const parts = [owner, repo].map((part) => {
    const token = sanitizeSubjectSegment(part);
    if (!isSubjectToken(token)) refuse("not a repository part of one subject token", part);
    return token;
  });
  if (!PULL_REQUEST_NUMBER_PATTERN.test(pullRequest)) {
    refuse("not a pull request number", pullRequest);
  }
  return bounded(
    `${GITHUB_MERGE_STATE_PREFIX}${nativeSessionId(sid)}.${parts.join(".")}.${pullRequest}`
  );
}

/** A merge-state copy's subject read back: the session it names, and the owner and name tokens and
 *  the number of its pull request, the owner and name as the subject writes them. */
export interface MergeStateCopy {
  readonly owner: string;
  readonly repo: string;
  readonly pullRequest: string;
  readonly sid: string;
}

/** The merge-state copy `subject` names (`mergeStateSubject`), or undefined for any other subject.
 *  The GitHub row of `subjectProject` applies the same checks through the constants they read, so
 *  the barrel carries no function of this module. */
export function parseMergeStateSubject(subject: string): MergeStateCopy | undefined {
  if (!subject.startsWith(GITHUB_MERGE_STATE_PREFIX)) return undefined;
  const [sid = "", owner = "", repo = "", pullRequest = "", ...extra] = subject
    .slice(GITHUB_MERGE_STATE_PREFIX.length)
    .split(".");
  return extra.length === 0 &&
    isNativeSessionId(sid) &&
    isSubjectToken(owner) &&
    isSubjectToken(repo) &&
    PULL_REQUEST_NUMBER_PATTERN.test(pullRequest)
    ? { owner, repo, pullRequest, sid }
    : undefined;
}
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
    ENVOY_CATCHUP_WITNESS_SUBJECT,
    `${ENVOY_RETIRE_PREFIX}>`,
  ];
}

export function projectWakeSubject(project: string, isPrivate: boolean): string {
  const subject = legionWakeSubject(legionProjectToken(project, "project"));
  if (!isPrivate) return subject;
  if (!isSubjectToken(project)) refuse("not a private project of one subject token", project);
  return bounded(`${PRIVATE_PROJECT_SUBJECT_PREFIX}${project}.${subject}`);
}

export const AGENT_INPUT_SEGMENT = "input" as const;
export const AGENT_INPUT_VERSION = "v1" as const;
export const AGENT_INPUT_KINDS = ["instruction", "control"] as const;
export type AgentInputKind = (typeof AGENT_INPUT_KINDS)[number];

export const AGENT_INPUT_IN_FAMILY = "agent_input" as const;
export const AGENT_INPUT_MALFORMED = "malformed" as const;
export const AGENT_INPUT_OUTSIDE = "outside" as const;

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

export const AGENT_INPUT_REFUSED = "agent_input_refused" as const;
export const AGENT_INPUT_REFUSAL_CASES = [
  "role_mailbox",
  "other_session",
  "project_mismatch",
  "unsupported_version_or_kind",
  "malformed",
] as const;
export type AgentInputRefusalCase = (typeof AGENT_INPUT_REFUSAL_CASES)[number];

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

export function agentInputSubject(token: string, sid: string, kind: string): string {
  if (legionTokenProject(token) === undefined) refuse("not a token that names a project", token);
  nativeSessionId(sid);
  if (!isAgentInputKind(kind)) refuse("not an agent-input kind", kind);
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}.${AGENT_INPUT_SEGMENT}.${AGENT_INPUT_VERSION}.${sid}.${kind}`;
}

export function parseAgentInputSubject(subject: string): AgentInputParse {
  if (!subject.startsWith(LEGION_NOTICE_TOPIC_PREFIX)) return { class: AGENT_INPUT_OUTSIDE };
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

export interface NativeOrigin {
  readonly subject: string;
  readonly project: string;
  readonly agentInput?: AgentInput;
}

export interface AgentInputRefusal {
  readonly reason: typeof AGENT_INPUT_REFUSED;
  readonly case: AgentInputRefusalCase;
}

export interface NativeOriginFrame {
  readonly mailboxSubject: string;
  readonly originSubject: string;
  readonly originProject: string;
  readonly session: string;
}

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
