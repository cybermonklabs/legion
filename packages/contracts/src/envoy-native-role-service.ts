import { utf8Bytes } from "./dispatch-text-rules";
import { decodeEnvelope } from "./envelope";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import { ROLE_HOLDER_STATES, type RoleHolderState } from "./envoy-native-roles";
import {
  ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES,
  ENVOY_INBOX_ROOT,
  ENVOY_ROLE_SERVICE_PREFIX,
  isContextId,
  isNativeSessionId,
  isSubjectToken,
  roleMailboxSubject,
} from "./envoy-native-subjects";
import { type NativeJsonSource, textBytes } from "./envoy-native-text";
import {
  encodeTokenAnswer,
  readProjectKeys,
  readTokenAnswer,
  type TokenAnswer,
  tokenAnswerContextId,
} from "./envoy-native-token";
import { sha256Hex } from "./sha256";
import { SUBJECT_MAX_BYTES } from "./subject";

export const ROLE_SEND_VERB = "send";
/** The part of a reply prefix that keeps the role service's answers apart from a caller's other replies. */
export const ROLE_REPLY_TOKEN = "roles";
export const ROLE_LISTENER_CONTEXT_DOMAIN = "envoy-listener-context-v1";
export const ROLE_SERVICE_REQUEST_MAX_BYTES = 1048576;
export const ROLE_SERVICE_ANSWER_MAX_BYTES = 16384;
export const ROLE_SERVICE_TEXT_MAX_BYTES = 4096;
export const ROLE_AUTHORITY_MAX_BYTES = 16384;
export const ROLE_SEND_PROJECTS_MAX = 64;
export const ROLE_UNAVAILABLE_RETRY_MS = 1000;
/** How long the role service waits for a listener's answer to a send: the listener's longest answer, 8
 *  seconds, and one for the two hops. A caller of the role service waits longer than this. */
export const ROLE_PASS_WAIT_MS = 9000;
export const ROLE_CALLER_KINDS = [
  "session",
  "listener",
  "dispatch",
  "daemon",
  "operator",
  "unnamed",
] as const;
export type RoleCallerKind = (typeof ROLE_CALLER_KINDS)[number];
export const ROLE_UNNAMED_IDENTITY = "-";
export const ROLE_UNVERIFIED = "unverified";
export const ROLE_SCOPE_KINDS = ["named", "person", "public", "none", "results", "all"] as const;
export type RoleScopeKind = (typeof ROLE_SCOPE_KINDS)[number];
export const ROLE_DELIVERY_MODES = ["ordinary", "connected_only"] as const;
export type RoleDeliveryMode = (typeof ROLE_DELIVERY_MODES)[number];
export const ROLE_SEND_OUTCOMES = [
  "delivered",
  "stored",
  "refused",
  "unavailable",
  "ended",
] as const;
/** `forbidden_caller`: the caller has no right to send. `topic_not_in_project`: it may send, but not to
 *  this project. `key_taken`: the publication id already holds another sender's message. */
export const ROLE_SEND_REFUSALS = [
  "session_stopped",
  "unclaimed",
  "holder_lapsed",
  "sender_mismatch",
  "forbidden_caller",
  "topic_not_in_project",
  "forbidden_mode",
  "no_source_session",
  "too_large",
  "key_taken",
] as const;
/** `maybe_stored`: the message may be stored, and the caller repeats the send under the same id. */
export const ROLE_UNAVAILABLE_REASONS = ["sender_rate_limited", "maybe_stored"] as const;
export type RoleUnavailableReason = (typeof ROLE_UNAVAILABLE_REASONS)[number];
export const ROLE_ENDED_REASONS = ["expired", "recipient_refused"] as const;

/** The authority that a role request states: the same object as in a session's token answer. A client
 *  reads that answer's values (`decodeSignInAuthority`) and states them, which the encoder writes as
 *  the one text of `encodeTokenAnswer`. */
export interface CanonicalScope extends TokenAnswer {
  readonly scope: RoleScopeKind;
}

/** A caller's selected fields, as its sign-in proved them. A listener alone states a caller of kind
 *  `unnamed`, whose send names no session, or one whose `on_behalf_of` is `ROLE_UNVERIFIED`, which
 *  nobody proved. A delegated caller holds no caller of its own, so a delegation cannot delegate
 *  again. */
export interface VerifiedDelegatedCaller {
  readonly kind: RoleCallerKind;
  readonly identity: string;
  readonly session: string;
  readonly process: string;
  readonly scope: CanonicalScope;
}

/** The `on_behalf_of` of a service that sends as itself, and of a listener's ceiling. */
export function roleServiceOnBehalfOf(
  kind: Exclude<RoleCallerKind, "session" | "unnamed">,
  identity: string
): string {
  return `${kind}:${identity}`;
}

/** A direct caller's scope, or a listener's ceiling with the caller that it delegates, if any. A
 *  listener's authority holds no `member`, in neither of the two: its context id covers none, so
 *  nothing would prove the word. */
export type RoleRequestAuthority =
  | { readonly scope: CanonicalScope }
  | { readonly ceiling: CanonicalScope; readonly delegated?: VerifiedDelegatedCaller };

/** The identity that a request subject states. `context_id` is empty for every kind but a session and a listener. */
export interface RoleServiceCaller {
  readonly kind: RoleCallerKind;
  readonly identity: string;
  readonly context_id: string;
}

/**
 * A role send.
 *
 * `publication_id` is the id that the stream drops a repeat by. It is the envelope's `dedupe_key`,
 * where one that begins with `publish.` is the listener's publish route's `idempotency_key` without
 * that prefix and any other is the route's `dedupe_key`; or, from a caller of kind `dispatch` alone,
 * the message id of a second or later kept attempt of that key. The role service holds this rule,
 * since a decoder does not know the caller. Whoever passes on a send of a caller of kind `unnamed` puts
 * a digest of its text into the id, because all such callers whom nobody verified are one sender to the
 * role service, which takes a second text under one id for a repeat.
 *
 * `projects` are projects that the message names, sorted by their bytes, each once, at most
 * `ROLE_SEND_PROJECTS_MAX`: of an item of Dispatch, its own project and the second one that an event of
 * two projects names. The envelope can name more, such as the private projects that protect the item,
 * and the role service judges by each that the envelope names, however many they are. `projects` is no
 * right: the caller's rights are in `authority` alone.
 *
 * `envelope` is the message, its bytes carried unchanged. The stored message keeps its `event_id` for
 * a caller of kind `dispatch` alone; for every other caller the listener makes one, and the answer
 * names it.
 */
export interface RoleSendRequest {
  readonly publication_id: string;
  readonly role: string;
  readonly project: string;
  readonly projects: readonly string[];
  readonly envelope: string;
  readonly delivery_mode: RoleDeliveryMode;
  readonly authority: RoleRequestAuthority;
}

/** The holder that a send answer names, with each member that its server knows. */
export interface RoleSendHolder {
  readonly session: string;
  readonly process?: string;
  readonly holder_epoch?: number;
  readonly holder_state?: RoleHolderState;
}

/**
 * A role send's answer. `event_id` is the stored message's, and on a repeat that of the first try.
 * `delivered` leaves `holder` out only where the listener hides the holder from the caller. `ended`
 * says that the first message under this id has ended unread, so the caller must not send it again. A
 * reader takes the `reason` of `refused` or of `ended` that it does not know, since the outcome holds
 * all the same.
 */
export type RoleSendAnswer =
  | {
      readonly publication_id: string;
      readonly outcome: "delivered";
      readonly event_id: string;
      readonly holder?: RoleSendHolder;
    }
  | { readonly publication_id: string; readonly outcome: "stored"; readonly event_id: string }
  | {
      readonly publication_id: string;
      readonly outcome: "refused";
      readonly reason: string;
      readonly holder?: RoleSendHolder;
    }
  | {
      readonly publication_id: string;
      readonly outcome: "unavailable";
      readonly reason?: RoleUnavailableReason;
      readonly retry_after_ms: number;
    }
  | { readonly publication_id: string; readonly outcome: "ended"; readonly reason: string };

const VERB_PATTERN = /^[a-z][a-z0-9_]{0,31}$/;

const DELEGATED_KINDS = ["session", "dispatch", "daemon", "operator", "unnamed"] as const;

function roleWord<T extends string>(r: RecordReader, key: string, words: readonly T[]): T {
  const value = r.string(key);
  return words.find((word) => word === value) ?? r.fail(`${key} is none of ${words.join(", ")}`);
}

function scopeValue(r: RecordReader): CanonicalScope {
  return { ...readTokenAnswer(r), scope: roleWord(r, "scope", ROLE_SCOPE_KINDS) };
}

function verifiedScopeValue(r: RecordReader): CanonicalScope {
  const scope = scopeValue(r);
  if (scope.on_behalf_of === ROLE_UNVERIFIED) {
    r.fail(`on_behalf_of is ${ROLE_UNVERIFIED}, which a listener states of its caller alone`);
  }
  return scope;
}

export function readRoleDelegated(r: RecordReader): VerifiedDelegatedCaller {
  r.keys(["kind", "identity", "session", "process", "scope"]);
  const kind = roleWord(r, "kind", DELEGATED_KINDS);
  const identity = r.matching("identity", isSubjectToken, "one identity token");
  if (kind === "unnamed" && identity !== ROLE_UNNAMED_IDENTITY) {
    r.fail(`identity of a caller of kind ${kind} is not ${ROLE_UNNAMED_IDENTITY}`);
  }
  const session = r.string("session");
  if (kind === "session" ? !isNativeSessionId(session) || session !== identity : session !== "") {
    r.fail("session does not match the caller's kind and identity");
  }
  const process = r.text("process", ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES);
  const scope = scopeValue(r.object("scope"));
  if (scope.on_behalf_of === ROLE_UNVERIFIED) {
    if (kind !== "session" && kind !== "unnamed") {
      r.fail(`on_behalf_of is ${ROLE_UNVERIFIED} for a caller of kind ${kind}`);
    }
    if (scope.scope !== "public" || scope.projects.length > 0) {
      r.fail("an unverified caller has another scope than public with no projects");
    }
  }
  return { kind, identity, session, process, scope };
}

function authorityValue(r: RecordReader): RoleRequestAuthority {
  r.keys([], ["scope", "ceiling", "delegated"]);
  if (r.has("scope")) {
    if (r.has("ceiling") || r.has("delegated")) {
      r.fail("a direct scope beside a listener's authority");
    }
    return { scope: verifiedScopeValue(r.object("scope")) };
  }
  if (!r.has("ceiling")) r.fail("missing field scope or ceiling");
  const ceiling = verifiedScopeValue(r.object("ceiling"));
  refuseMember(r, ceiling);
  if (!r.has("delegated")) return { ceiling };
  const delegated = readRoleDelegated(r.object("delegated"));
  refuseMember(r, delegated.scope);
  return { ceiling, delegated };
}

function refuseMember(r: RecordReader, scope: CanonicalScope): void {
  if (scope.member !== undefined) r.fail("a listener's authority states member");
}

function checkedEncode(value: object, decode: (body: string) => object): string {
  const read = decode(encodeRecord(value as Record<string, unknown>));
  return encodeRecord(read as Record<string, unknown>);
}

function namesNoSession(authority: RoleRequestAuthority): boolean {
  return "ceiling" in authority && authority.delegated?.kind === "unnamed";
}

function decodeAuthority(body: string | Uint8Array): RoleRequestAuthority {
  return authorityValue(RecordReader.parse("role authority", body, ROLE_AUTHORITY_MAX_BYTES));
}

function normalAuthority(authority: RoleRequestAuthority): RoleRequestAuthority {
  return decodeAuthority(checkedEncode(authority, decodeAuthority));
}

export function decodeRoleRequestAuthority(body: string | Uint8Array): RoleRequestAuthority {
  const authority = decodeAuthority(body);
  if (namesNoSession(authority)) {
    throw new Error("role authority: delegated is of kind unnamed, which a send alone names");
  }
  return authority;
}

export function encodeRoleRequestAuthority(authority: RoleRequestAuthority): string {
  return checkedEncode(authority, decodeRoleRequestAuthority);
}

/** Whether the scope permits a role send. Authentication does not imply it. */
export function roleScopeMaySend(scope: CanonicalScope): boolean {
  return (
    ["named", "person", "public", "all"].includes(scope.scope) &&
    !scope.read_only &&
    !scope.approve_only
  );
}

/**
 * A listener's context id: the lowercase hex SHA-256 of the JSON array [ROLE_LISTENER_CONTEXT_DOMAIN,
 * id, scope, read_only, approve_only, projects, owner, binding_generation, on_behalf_of], whose
 * domain keeps it apart from every session's context id. It refuses a ceiling with a `member`.
 */
export function listenerContextId(identity: string, ceiling: CanonicalScope): string {
  if (!isSubjectToken(identity)) throw new Error("a listener's identity is not one subject token");
  encodeRoleRequestAuthority({ ceiling });
  const scope = verifiedScopeValue(RecordReader.of("listener ceiling", ceiling));
  return sha256Hex(
    textBytes(
      JSON.stringify([
        ROLE_LISTENER_CONTEXT_DOMAIN,
        identity,
        scope.scope,
        scope.read_only,
        scope.approve_only,
        scope.projects,
        scope.owner ?? "",
        scope.binding_generation,
        scope.on_behalf_of,
      ])
    )
  );
}

function listenerDelegate(
  caller: RoleServiceCaller,
  authority: RoleRequestAuthority
): VerifiedDelegatedCaller | undefined {
  if (!("ceiling" in authority)) return undefined;
  const { ceiling, delegated } = authority;
  if (listenerContextId(caller.identity, ceiling) !== caller.context_id) return undefined;
  if (delegated === undefined) {
    return { ...identityOf(caller), scope: ceiling };
  }
  const { scope } = delegated;
  const within =
    scope.scope !== "all" &&
    (!roleScopeMaySend(scope) || roleScopeMaySend(ceiling)) &&
    (ceiling.scope === "all" ||
      scope.projects.every((project) => ceiling.projects.includes(project)));
  return within ? delegated : undefined;
}

function identityOf(caller: RoleServiceCaller): Omit<VerifiedDelegatedCaller, "scope"> {
  return {
    kind: caller.kind,
    identity: caller.identity,
    session: caller.kind === "session" ? caller.identity : "",
    process: "",
  };
}

function directCaller(
  caller: RoleServiceCaller,
  authority: RoleRequestAuthority,
  trustedScope: CanonicalScope | null
): VerifiedDelegatedCaller | undefined {
  if (!("scope" in authority)) return undefined;
  const { scope } = authority;
  const verified =
    caller.kind === "session"
      ? scope.scope !== "all" && caller.context_id === tokenAnswerContextId(scope, caller.identity)
      : trustedScope !== null && encodeTokenAnswer(trustedScope) === encodeTokenAnswer(scope);
  return verified ? { ...identityOf(caller), scope } : undefined;
}

/**
 * Proves the scope that a request states against the caller of its subject. A session's scope hashes
 * to its context id, and a listener's ceiling to its own; a trusted service's scope equals
 * `trustedScope`, its configured authority. It proves authority only: the caller checks
 * `roleScopeMaySend` before a send. A delegation never exceeds its listener's ceiling.
 */
export function validateRoleAuthority(
  caller: RoleServiceCaller,
  authority: RoleRequestAuthority,
  trustedScope: CanonicalScope | null
): VerifiedDelegatedCaller {
  callerSuffix(caller.kind, caller.identity, caller.context_id);
  const stated = normalAuthority(authority);
  const verified =
    caller.kind === "listener"
      ? listenerDelegate(caller, stated)
      : directCaller(caller, stated, trustedScope);
  if (verified === undefined) {
    throw new Error(
      `the authority of ${caller.kind} ${caller.identity} does not match its verified context or configured scope`
    );
  }
  return verified;
}

function callerSuffix(kind: string, identity: string, context: string): string {
  if (
    kind === "unnamed" ||
    !(ROLE_CALLER_KINDS as readonly string[]).includes(kind) ||
    !isSubjectToken(identity) ||
    (kind === "session" && !isNativeSessionId(identity))
  ) {
    throw new Error(`${JSON.stringify([kind, identity])} is no role service caller`);
  }
  if (kind === "session" || kind === "listener") {
    if (!isContextId(context)) {
      throw new Error(`a ${kind} caller's subject ends in its context id`);
    }
    return `${kind}.${identity}.${context}`;
  }
  if (context !== "") throw new Error(`a ${kind} caller's subject has no context id`);
  return `${kind}.${identity}`;
}

function bounded(subject: string): string {
  if (textBytes(subject).length > SUBJECT_MAX_BYTES) {
    throw new Error(`a subject past ${SUBJECT_MAX_BYTES} bytes`);
  }
  return subject;
}

/** `envoy.roles.v1.<verb>.<kind>.<identity>`, followed by the context id of a session or a listener. */
export function roleServiceSubject(
  verb: string,
  kind: string,
  identity: string,
  context: string
): string {
  if (!VERB_PATTERN.test(verb)) {
    throw new Error(`${JSON.stringify(verb)} is no role service verb`);
  }
  return bounded(`${ENVOY_ROLE_SERVICE_PREFIX}${verb}.${callerSuffix(kind, identity, context)}`);
}

export function roleSendSubject(kind: string, identity: string, context: string): string {
  return roleServiceSubject(ROLE_SEND_VERB, kind, identity, context);
}

/**
 * The prefix of the replies that a caller takes from the role service, which each of them extends. It
 * lies below the caller's inbox, whose other replies the role service may not publish. A listener's
 * holds `ROLE_REPLY_TOKEN` before its context id: the token after its identity can also be the word of
 * a store account, so the role service's own word stands there.
 */
export function roleServiceReplyPrefix(kind: string, identity: string, context: string): string {
  const suffix = callerSuffix(kind, identity, context);
  return bounded(
    kind === "listener"
      ? `${ENVOY_INBOX_ROOT}${kind}.${identity}.${ROLE_REPLY_TOKEN}.${context}`
      : `${ENVOY_INBOX_ROOT}${suffix}.${ROLE_REPLY_TOKEN}`
  );
}

export function parseRoleServiceSubject(
  subject: string
): { verb: string; caller: RoleServiceCaller } | undefined {
  if (!subject.startsWith(ENVOY_ROLE_SERVICE_PREFIX)) return undefined;
  const parts = subject.slice(ENVOY_ROLE_SERVICE_PREFIX.length).split(".");
  const [verb = "", kind = "", identity = "", context = ""] = parts;
  try {
    if (roleServiceSubject(verb, kind, identity, context) !== subject) return undefined;
  } catch {
    return undefined;
  }
  return { verb, caller: { kind: kind as RoleCallerKind, identity, context_id: context } };
}

/** Whether `reply` is a literal subject under `caller`'s own reply prefix. */
export function validRoleServiceReply(reply: string, caller: RoleServiceCaller): boolean {
  let prefix: string;
  try {
    prefix = roleServiceReplyPrefix(caller.kind, caller.identity, caller.context_id);
  } catch {
    return false;
  }
  return (
    reply.startsWith(`${prefix}.`) &&
    textBytes(reply).length <= SUBJECT_MAX_BYTES &&
    reply.split(".").every(isSubjectToken)
  );
}

function envelopeValue(r: RecordReader): string {
  const envelope = r.string("envelope");
  try {
    decodeEnvelope(envelope);
  } catch {
    r.fail("envelope is not a supported envelope");
  }
  return envelope;
}

function statedAuthority(
  r: RecordReader,
  sources: WeakMap<object, NativeJsonSource>
): RoleRequestAuthority {
  const text = sources.get(r.value("authority") as object)?.text ?? "";
  if (utf8Bytes(text) > ROLE_AUTHORITY_MAX_BYTES) {
    r.fail(`authority is longer than ${ROLE_AUTHORITY_MAX_BYTES} bytes`);
  }
  const authority = authorityValue(r.object("authority"));
  if (encodeRecord({ ...authority }) !== text) {
    r.fail("authority is not the one text of what it holds");
  }
  return authority;
}

/** Reads a role send. It refuses an `authority` whose text is not the one that
 *  `encodeRoleRequestAuthority` writes for what it holds. */
export function decodeRoleSendRequest(body: string | Uint8Array): RoleSendRequest {
  const sources = new WeakMap<object, NativeJsonSource>();
  const r = RecordReader.parse(
    "role send request",
    body,
    ROLE_SERVICE_REQUEST_MAX_BYTES,
    sources
  ).keys([
    "publication_id",
    "role",
    "project",
    "projects",
    "envelope",
    "delivery_mode",
    "authority",
  ]);
  const role = r.string("role");
  const project = r.string("project");
  roleMailboxSubject(project, role);
  const envelope = envelopeValue(r);
  const authority = statedAuthority(r, sources);
  if (namesNoSession(authority) && decodeEnvelope(envelope).source_session) {
    r.fail("the envelope names a source session, and its caller is of kind unnamed");
  }
  return {
    publication_id: r.text("publication_id", ROLE_SERVICE_TEXT_MAX_BYTES, true),
    role,
    project,
    projects: readProjectKeys(r, "projects", ROLE_SEND_PROJECTS_MAX),
    envelope,
    delivery_mode: r.oneOf("delivery_mode", ROLE_DELIVERY_MODES),
    authority,
  };
}

export function encodeRoleSendRequest(request: RoleSendRequest): string {
  const authority = normalAuthority(request.authority);
  return checkedEncode({ ...request, authority }, decodeRoleSendRequest);
}

/** The bytes of `request` as `encodeRoleSendRequest` writes it, also where that is more than a service takes. */
export function roleSendRequestBytes(request: RoleSendRequest): number {
  const authority = normalAuthority(request.authority);
  return textBytes(encodeRecord({ ...request, authority })).length;
}

function holderValue(r: RecordReader): RoleSendHolder {
  r.keys(["session"], ["process", "holder_epoch", "holder_state"]);
  return {
    session: r.session("session"),
    ...(r.has("process")
      ? { process: r.text("process", ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES, true) }
      : {}),
    ...(r.has("holder_epoch")
      ? { holder_epoch: r.integer("holder_epoch", JSON_SEQUENCE_MAX, 1) }
      : {}),
    ...(r.has("holder_state") ? { holder_state: r.oneOf("holder_state", ROLE_HOLDER_STATES) } : {}),
  };
}

function statedHolder(r: RecordReader): { readonly holder?: RoleSendHolder } {
  return r.has("holder") ? { holder: holderValue(r.object("holder")) } : {};
}

function storedEventId(r: RecordReader): string {
  return r.text("event_id", ROLE_SERVICE_TEXT_MAX_BYTES, true);
}

export function decodeRoleSendAnswer(body: string | Uint8Array): RoleSendAnswer {
  const r = RecordReader.parse("role send answer", body, ROLE_SERVICE_ANSWER_MAX_BYTES);
  const publication_id = r.text("publication_id", ROLE_SERVICE_TEXT_MAX_BYTES, true);
  const outcome = r.oneOf("outcome", ROLE_SEND_OUTCOMES);
  const base = ["publication_id", "outcome"];
  switch (outcome) {
    case "delivered":
      r.keys([...base, "event_id"], ["holder"]);
      return { publication_id, outcome, event_id: storedEventId(r), ...statedHolder(r) };
    case "stored":
      r.keys([...base, "event_id"]);
      return { publication_id, outcome, event_id: storedEventId(r) };
    case "refused": {
      const reason = r.text("reason", ROLE_SERVICE_TEXT_MAX_BYTES, true);
      r.keys(
        [...base, "reason", ...(reason === "holder_lapsed" ? ["holder"] : [])],
        reason === "session_stopped" ? ["holder"] : []
      );
      return { publication_id, outcome, reason, ...statedHolder(r) };
    }
    case "unavailable": {
      r.keys([...base, "retry_after_ms"], ["reason"]);
      const reason = r.has("reason") ? r.oneOf("reason", ROLE_UNAVAILABLE_REASONS) : undefined;
      const retry_after_ms = r.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1);
      if (reason !== "sender_rate_limited" && retry_after_ms !== ROLE_UNAVAILABLE_RETRY_MS) {
        r.fail(`retry_after_ms is not ${ROLE_UNAVAILABLE_RETRY_MS}`);
      }
      return { publication_id, outcome, retry_after_ms, ...(reason ? { reason } : {}) };
    }
    case "ended": {
      const reason = r.text("reason", ROLE_SERVICE_TEXT_MAX_BYTES, true);
      r.keys([...base, "reason"]);
      return { publication_id, outcome, reason };
    }
  }
}

/** Refuses a reason of `refused` or of `ended` outside the contract. */
export function encodeRoleSendAnswer(answer: RoleSendAnswer): string {
  if (answer.outcome === "refused" || answer.outcome === "ended") {
    const reasons: readonly string[] =
      answer.outcome === "refused" ? ROLE_SEND_REFUSALS : ROLE_ENDED_REASONS;
    if (!reasons.includes(answer.reason)) {
      throw new Error(
        `role send answer: ${JSON.stringify(answer.reason)} is no reason of ${answer.outcome}`
      );
    }
  }
  return checkedEncode(answer, decodeRoleSendAnswer);
}
