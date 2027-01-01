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
  GITHUB_TOPIC_PREFIX,
  LEGION_NOTICE_TOPIC_PREFIX,
  legionWakeSubject,
  NATS_MAX_CONTROL_LINE_BYTES,
  NATS_SIZE_FIELD_MAX_DIGITS,
  NATS_SUBSCRIPTION_ID_MAX_DIGITS,
  NO_PROJECT,
  PRIVATE_PREFIX,
  SUBJECT_MAX_BYTES,
  sanitizeSubjectSegment,
} from "./subject";

export const ENVOY_SESSION_MAILBOX_PREFIX = "notifications.envoy.mailbox.session." as const;
export const ENVOY_SESSION_LIST_PREFIX = "notifications.envoy.list." as const;
export const ENVOY_SESSION_LIST_MAX_BYTES = 80 * 1024;
export const ENVOY_ROLE_MAILBOX_PREFIX = "notifications.envoy.mailbox.role." as const;
export const ENVOY_MAILBOX_FENCE_PREFIX = "notifications.envoy.mailbox.fence." as const;
export const ENVOY_SESSION_LIVE_PREFIX = "envoy.live.session." as const;
export const ENVOY_AUTHORITY_RECORD_PREFIX = "notifications.envoy.authority.repository." as const;
export const ENVOY_AUTHORITY_PASS_SUBJECT = "notifications.envoy.authority.pass" as const;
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
export const ENVOY_CATCHUP_REPLY_TOKEN = "catchup" as const;
export const ENVOY_HEARTBEAT_VERB = "heartbeat" as const;
export const ENVOY_ROLE_SERVICE_PREFIX = "envoy.roles.v1." as const;
export const ENVOY_ROLE_CHAIN_VERB = "successors" as const;
export const ENVOY_ROLE_CHAIN_CALLERS = ["catchup", "listener"] as const;
export type RoleChainCaller = (typeof ENVOY_ROLE_CHAIN_CALLERS)[number];
/** The role service's verbs of a session that holds a role or claims one. */
export const ENVOY_ROLE_CALL_VERBS = [
  "claim",
  "read",
  "catchup",
  "receipt",
  "refuse",
  "release",
] as const;
export type RoleCallVerb = (typeof ENVOY_ROLE_CALL_VERBS)[number];
export const ENVOY_ROLE_HOLDERS_VERB = "holders" as const;
export const ENVOY_ROLE_HOLDERS_PREFIX =
  `${ENVOY_ROLE_SERVICE_PREFIX}${ENVOY_ROLE_HOLDERS_VERB}.dispatch.` as const;
export const ENVOY_DISPATCH_ENDPOINTS = [
  "interests_list",
  "interests_unfollow",
  "sends_resolve",
  "sessions_successors",
  "sessions_roles",
] as const;
export type DispatchEndpoint = (typeof ENVOY_DISPATCH_ENDPOINTS)[number];
export const ENVOY_DISPATCH_IDENTITY_MAX_BYTES = 255;
export const ENVOY_INBOX_ROOT = "_INBOX_envoy." as const;
export const ENVOY_SESSION_INBOX_PREFIX = `${ENVOY_INBOX_ROOT}session.` as const;
export const ENVOY_DAEMON_INBOX_PREFIX = `${ENVOY_INBOX_ROOT}daemon.` as const;
export const AGENT_INPUT_CUT_SUBJECT = "notifications.envoy.agentinput.cut" as const;
export const ENVOY_CATCHUP_VISIBILITY_SUBJECT = "notifications.envoy.catchup.visibility" as const;
/** The secrets broker's wake of one session; only the broker publishes it. */
export const ENVOY_BROKER_WAKE_PREFIX = "notifications.envoy.brokerwake." as const;
/** Envoy's notice to a session, such as the dead letter of a role message; the listener, catch-up and the role service publish it. */
export const ENVOY_NOTICE_PREFIX = "notifications.envoy.notice." as const;
/** Dispatch's copy for one session. */
export const DISPATCH_AGENT_PREFIX = "notifications.dispatch.agent." as const;
/** Its owner and name tokens are each `_`, so no follow of a repository's events holds the copy. */
export const GITHUB_MERGE_STATE_PREFIX = `${GITHUB_TOPIC_PREFIX}_._.merge_state.` as const;
export const ENVOY_PRESENCE_BUCKET = "envoy_presence" as const;
export const ENVOY_POSITIONS_BUCKET = "envoy_session_positions" as const;
export const ENVOY_TRANSFERS_BUCKET = "envoy_transfers" as const;
export const ENVOY_CONTEXT_RECORDS_BUCKET = "envoy_context_records" as const;
export const PRIVATE_PROJECT_SUBJECT_PREFIX = PRIVATE_PREFIX;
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
const ROLE_CALL_VERB_MAX_BYTES = Math.max(...ENVOY_ROLE_CALL_VERBS.map((verb) => verb.length));
const ROLE_CHAIN_PREFIX = `${ENVOY_ROLE_SERVICE_PREFIX}${ENVOY_ROLE_CHAIN_VERB}.`;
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
    ROLE_CALL_VERB_MAX_BYTES +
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

const ROLE_CHAIN_CALLER_MAX_BYTES = Math.max(
  ...ENVOY_ROLE_CHAIN_CALLERS.map((caller) => caller.length)
);

const ROLE_CHAIN_SUBJECT_MAX_OVERHEAD = ROLE_CHAIN_PREFIX.length + ROLE_CHAIN_CALLER_MAX_BYTES + 1;

const ROLE_CHAIN_REPLY_MAX_OVERHEAD =
  ENVOY_INBOX_ROOT.length + ROLE_CHAIN_CALLER_MAX_BYTES + 1 + ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES;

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

/** The most UTF-8 bytes a role holds: the longest role whose mailbox subject fits SUBJECT_MAX_BYTES. */
export const ENVOY_ROLE_MAX_BYTES =
  SUBJECT_MAX_BYTES - `${ENVOY_ROLE_MAILBOX_PREFIX}${NO_PROJECT}.`.length;

const SUBJECT_TOKEN_PATTERN = new RegExp(`^[^.*>\\p{Cc}\\p{Cs}${GO_SPACE_CLASS}]+$`, "u");

export function isSubjectToken(token: string): boolean {
  return SUBJECT_TOKEN_PATTERN.test(token);
}

/** Whether `role` is one subject token of at most ENVOY_ROLE_MAX_BYTES, a role some project's mailbox subject can name. */
export function isRole(role: string): boolean {
  return utf8Bytes(role) <= ENVOY_ROLE_MAX_BYTES && isSubjectToken(role);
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

function repositoryToken(part: string, lowerASCII: boolean): string {
  if (!isWellFormedText(part)) refuse("not a repository part with a UTF-8 encoding", part);
  const sanitized = sanitizeSubjectSegment(part);
  const token = lowerASCII
    ? sanitized.replace(/[A-Z]/g, (letter) => letter.toLowerCase())
    : sanitized;
  if (!isSubjectToken(token)) refuse("not a repository part of one subject token", part);
  return token;
}

export function repositoryAuthoritySubject(owner: string, repo: string): string {
  return bounded(
    `${ENVOY_AUTHORITY_RECORD_PREFIX}${repositoryToken(owner, true)}.${repositoryToken(repo, true)}`
  );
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

export function roleCallSubject(verb: RoleCallVerb, sid: string, ctx: string): string {
  if (!ENVOY_ROLE_CALL_VERBS.includes(verb)) refuse("not a role call", verb);
  return `${ENVOY_ROLE_SERVICE_PREFIX}${verb}${SESSION_SERVICE_TOKEN}${sessionAndContext(sid, ctx)}`;
}

/** The subject on which Dispatch, signed in as `identity`, reads the held roles that the service serves. */
export function roleHoldersSubject(identity: string): string {
  if (!isSubjectToken(identity)) refuse("not an identity of one subject token", identity);
  return bounded(`${ENVOY_ROLE_HOLDERS_PREFIX}${identity}`);
}

function isRoleChainCaller(caller: string): caller is RoleChainCaller {
  return (ENVOY_ROLE_CHAIN_CALLERS as readonly string[]).includes(caller);
}

function isRoleChainIdentity(identity: string): boolean {
  return utf8Bytes(identity) <= ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES && isSubjectToken(identity);
}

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

export function roleChainSubject(caller: string, identity: string): string {
  return `${ROLE_CHAIN_PREFIX}${callerAndIdentity(caller, identity)}`;
}

export function roleChainReplyPrefix(caller: string, identity: string): string {
  return `${ENVOY_INBOX_ROOT}${callerAndIdentity(caller, identity)}`;
}

export function parseRoleChainSubject(
  subject: string
): { caller: RoleChainCaller; identity: string } | undefined {
  if (!subject.startsWith(ROLE_CHAIN_PREFIX)) return undefined;
  const [caller = "", identity = "", ...extra] = subject.slice(ROLE_CHAIN_PREFIX.length).split(".");
  return extra.length === 0 && isRoleChainCaller(caller) && isRoleChainIdentity(identity)
    ? { caller, identity }
    : undefined;
}

export function dispatchEndpointPrefix(endpoint: DispatchEndpoint): string {
  const [service, verb] = endpoint.split("_");
  return `envoy.${service}.v1.${verb}.dispatch.`;
}

export function dispatchEndpointSubject(endpoint: string, identity: string): string {
  const known = ENVOY_DISPATCH_ENDPOINTS.find((candidate) => candidate === endpoint);
  if (known === undefined) refuse("not an endpoint for Dispatch", endpoint);
  if (utf8Bytes(identity) > ENVOY_DISPATCH_IDENTITY_MAX_BYTES || !isSubjectToken(identity)) {
    refuse(
      `not an identity of one subject token of at most ${ENVOY_DISPATCH_IDENTITY_MAX_BYTES} bytes`,
      identity
    );
  }
  return `${dispatchEndpointPrefix(known)}${identity}`;
}

export function sessionReplyPrefix(sid: string, ctx: string): string {
  return `${ENVOY_SESSION_INBOX_PREFIX}${sessionAndContext(sid, ctx)}`;
}

export function sessionServiceReplyPrefix(sid: string, ctx: string): string {
  return `${sessionReplyPrefix(sid, ctx)}.${ENVOY_CATCHUP_REPLY_TOKEN}`;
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

export function brokerWakeSubject(sid: string): string {
  return `${ENVOY_BROKER_WAKE_PREFIX}${nativeSessionId(sid)}`;
}

function underProjectSession(prefix: string, project: string, sid: string): string {
  if (project !== NO_PROJECT && !PROJECT_KEY_PATTERN.test(project)) {
    refuse("not a project key", project);
  }
  return `${prefix}${project}.${nativeSessionId(sid)}`;
}

export function noticeSubject(project: string, sid: string): string {
  return underProjectSession(ENVOY_NOTICE_PREFIX, project, sid);
}

export function dispatchAgentSubject(project: string, sid: string): string {
  return underProjectSession(DISPATCH_AGENT_PREFIX, project, sid);
}

const PULL_REQUEST_NUMBER_PATTERN = /^[1-9][0-9]*$/;

/** The owner and name are written as `githubSubject` writes them. */
export function mergeStateSubject(
  owner: string,
  repo: string,
  pullRequest: string,
  sid: string
): string {
  const ownerToken = repositoryToken(owner, false);
  const repoToken = repositoryToken(repo, false);
  if (!PULL_REQUEST_NUMBER_PATTERN.test(pullRequest)) {
    refuse("not a pull request number", pullRequest);
  }
  return bounded(
    `${GITHUB_MERGE_STATE_PREFIX}${nativeSessionId(sid)}.${ownerToken}.${repoToken}.${pullRequest}`
  );
}

/** A merge-state copy's subject read back, the owner and name as the subject writes them. */
export interface MergeStateCopy {
  readonly owner: string;
  readonly repo: string;
  readonly pullRequest: string;
  readonly sid: string;
}

export function parseMergeStateSubject(subject: string): MergeStateCopy | undefined {
  if (!subject.startsWith(GITHUB_MERGE_STATE_PREFIX) || utf8Bytes(subject) > SUBJECT_MAX_BYTES) {
    return undefined;
  }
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

export function daemonReadSubject(token: string): string {
  return `${ENVOY_CATCHUP_PREFIX}read.daemon.${legionToken(token)}`;
}

export function daemonReplyPrefix(token: string): string {
  return `${ENVOY_DAEMON_INBOX_PREFIX}${legionToken(token)}`;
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
    `${ENVOY_RETIRE_PREFIX}>`,
  ];
}

export function projectWakeSubject(project: string, isPrivate: boolean): string {
  const token = legionProjectToken(project, "project");
  if (!isPrivate) return legionWakeSubject(token);
  if (!isSubjectToken(project)) refuse("not a private project of one subject token", project);
  return bounded(`${PRIVATE_PROJECT_SUBJECT_PREFIX}${project}.${LEGION_NOTICE_TOPIC_PREFIX}wake`);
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
