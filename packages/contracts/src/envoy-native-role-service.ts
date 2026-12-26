import { decodeEnvelope } from "./envelope";
import { contextId } from "./envoy-native-context";
import { publicationDigest, statedSender } from "./envoy-native-digest";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import {
  isNativeSessionId,
  isSubjectToken,
  roleMailboxSubject,
} from "./envoy-native-subjects";
import { isDigestHex, isWellFormedText, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";
import { canonicalRole, claimProject, roleClaimKey } from "./subject-project";
import { SUBJECT_MAX_BYTES } from "./subject";

export const ROLE_SERVICE_NAME = "envoy-roles";
export const ROLE_EXECUTE_SUBJECT = "envoy.roles.v1.execute";
export const ROLE_EXECUTE_QUEUE = "envoy-role-executors";
export const ROLE_READ_VERB = "read";
export const ROLE_SEND_VERB = "send";
export const ROLE_COMPLETE_VERB = "complete";
export const ROLE_AUTHORITY_HEADER = "Envoy-Role-Authority";
export const ROLE_LISTENER_CONTEXT_DOMAIN = "envoy-listener-context-v1";
export const ROLE_SERVICE_PROTOCOL = 1;
export const ROLE_SERVICE_REQUEST_MAX_BYTES = 1048576;
export const ROLE_SERVICE_ANSWER_MAX_BYTES = 16384;
export const ROLE_AUTHORITY_MAX_BYTES = 16384;
export const ROLE_SERVICE_TEXT_MAX_BYTES = 4096;
export const ROLE_ACTION_WINDOW_MS = 71 * 60 * 60 * 1000;
export const ROLE_CALLER_KINDS = ["session", "listener", "dispatch", "daemon", "operator"] as const;
export const ROLE_SCOPE_KINDS = [
  "named", "person", "consented", "public", "none", "results", "all",
] as const;
export const ROLE_DELIVERY_MODES = ["ordinary", "connected_only"] as const;
export const ROLE_SEND_OUTCOMES = ["delivered", "stored", "refused", "unavailable"] as const;
export const ROLE_SEND_REFUSALS = [
  "session_stopped", "unclaimed", "holder_lapsed", "lost", "sender_mismatch",
  "forbidden_caller", "forbidden_mode", "no_source_session",
] as const;
export const ROLE_UNAVAILABLE_REASONS = [
  "sender_rate_limited", "role_move_failed", "lease_store_full", "mailbox_full",
] as const;
export const ROLE_ACTION_KINDS = ["keep", "forward"] as const;
export const ROLE_COMPLETION_OUTCOMES = [
  "own_copy", "binding", "preempt", "uncertain", "not_sent", "no_responders",
  "uncaptured_subject", "turn_refused",
] as const;
export const ROLE_COMPLETION_ANSWERS = ["accepted", "unavailable", "refused"] as const;

export interface CanonicalScope {
  readonly scope: string;
  readonly read_only: boolean;
  readonly approve_only: boolean;
  readonly projects: readonly string[];
  readonly owner: string;
  readonly binding_generation: number;
}

export interface VerifiedDelegatedCaller {
  readonly kind: string;
  readonly identity: string;
  readonly session: string;
  readonly process: string;
  readonly scope: CanonicalScope;
}

export interface RoleRequestAuthority {
  readonly scope?: CanonicalScope;
  readonly ceiling?: CanonicalScope;
  readonly delegated?: VerifiedDelegatedCaller;
}

export interface RoleServiceCaller {
  readonly kind: string;
  readonly identity: string;
  readonly context_id: string;
}

export interface RoleActionHolder {
  readonly session: string;
  readonly process: string;
  readonly holder_state: string;
}

export interface RoleSendHolder extends RoleActionHolder {
  readonly holder_generation: number;
  readonly holder_epoch: number;
}

export interface RoleSendRequest {
  readonly publication_id: string;
  readonly role: string;
  readonly project: string;
  readonly envelope: string;
  readonly delivery_mode: string;
  readonly authority: RoleRequestAuthority;
}

export interface RoleSendAnswer {
  readonly publication_id: string;
  readonly outcome: string;
  readonly reason?: string;
  readonly sequence?: number;
  readonly holder?: RoleSendHolder;
  readonly retry_after_ms?: number;
}

export interface RoleExecuteRequest {
  readonly admission_key: string;
  readonly generation: number;
  readonly publication_id: string;
  readonly role: string;
  readonly project: string;
  readonly origin_subject: string;
  readonly publication_digest: string;
  readonly stated_sender: string;
  readonly sender_kind: string;
  readonly created_at: string;
  readonly deadline: string;
  readonly kind: string;
  readonly target: string;
  readonly envelope: string;
  readonly message_id: string;
  readonly msg_id: string;
  readonly delivery_mode: string;
  readonly holder: RoleActionHolder | null;
  readonly id_form: string;
  readonly nonce_suffix: string;
}

export interface RoleExecutionCopy {
  readonly stream_id: string;
  readonly sequence: number;
  readonly stored_at: string;
  readonly keep_until?: string;
}

export interface RoleCompletionRequest {
  readonly action: RoleExecuteRequest;
  readonly outcome: string;
  readonly copy?: RoleExecutionCopy;
  readonly binding?: string;
  readonly duplicate_at?: string;
  readonly nonce?: string;
  readonly authority: RoleRequestAuthority;
}

export interface RoleCompletionAnswer {
  readonly outcome: string;
}

const scopeFields = [
  "scope", "read_only", "approve_only", "projects", "owner", "binding_generation",
] as const;
const delegatedFields = ["kind", "identity", "session", "process", "scope"] as const;
const holderFields = ["session", "process", "holder_state"] as const;
const states = ["live", "unresponsive", "gone"] as const;
const sendingKinds = ["session", "dispatch", "daemon", "operator"] as const;
const executeFields = [
  "protocol", "admission_key", "generation", "publication_id", "role", "project",
  "origin_subject", "publication_digest", "stated_sender", "sender_kind", "created_at",
  "deadline", "kind", "target", "envelope", "message_id", "msg_id", "delivery_mode",
  "holder", "id_form", "nonce_suffix",
] as const;

function scopeValue(r: RecordReader): CanonicalScope {
  r.keys(scopeFields);
  const projects = r.array("projects").map((value) => {
    if (typeof value !== "string") r.fail("projects contains a non-string");
    roleMailboxSubject(value as string, "scope");
    if (value === "_") r.fail("projects contains the project-less token");
    return value as string;
  });
  if (projects.some((project, i) => i > 0 && (projects[i - 1] as string) >= project)) {
    r.fail("projects is not sorted and unique");
  }
  return {
    scope: r.oneOf("scope", ROLE_SCOPE_KINDS),
    read_only: r.boolean("read_only"),
    approve_only: r.boolean("approve_only"),
    projects,
    owner: r.matching(
      "owner",
      (value) => value === "" || /^[a-z0-9-]{1,64}$/.test(value),
      "an owner"
    ),
    binding_generation: r.integer("binding_generation"),
  };
}

function delegatedValue(r: RecordReader): VerifiedDelegatedCaller {
  r.keys(delegatedFields);
  const kind = r.oneOf("kind", sendingKinds);
  const identity = r.matching("identity", isSubjectToken, "one identity token");
  const session = r.text("session", 253);
  if (kind === "session" ? !isNativeSessionId(session) || identity !== session : session !== "") {
    r.fail("session does not match caller kind and identity");
  }
  return {
    kind, identity, session,
    process: r.text("process", 64),
    scope: scopeValue(r.object("scope")),
  };
}

function authorityValue(r: RecordReader): RoleRequestAuthority {
  r.keys([], ["scope", "ceiling", "delegated"]);
  if (r.has("scope")) {
    if (r.has("ceiling") || r.has("delegated")) r.fail("direct scope beside listener authority");
    return { scope: scopeValue(r.object("scope")) };
  }
  if (!r.has("ceiling")) r.fail("missing scope or ceiling");
  return {
    ceiling: scopeValue(r.object("ceiling")),
    ...(r.has("delegated") ? { delegated: delegatedValue(r.object("delegated")) } : {}),
  };
}

export function decodeRoleRequestAuthority(body: string | Uint8Array): RoleRequestAuthority {
  return authorityValue(RecordReader.parse("role authority", body, ROLE_AUTHORITY_MAX_BYTES));
}

export function encodeRoleRequestAuthority(authority: RoleRequestAuthority): string {
  const body = encodeRecord(authority as unknown as Record<string, unknown>);
  decodeRoleRequestAuthority(body);
  return body;
}

export function listenerContextId(identity: string, ceiling: CanonicalScope): string {
  if (!isSubjectToken(identity)) throw new Error("listener identity is not one token");
  const s = scopeValue(RecordReader.of("canonical scope", ceiling));
  return sha256Hex(textBytes(JSON.stringify([
    ROLE_LISTENER_CONTEXT_DOMAIN, identity, s.scope, s.read_only, s.approve_only,
    s.projects, s.owner, s.binding_generation,
  ])));
}

function isLiteralSubject(subject: string): boolean {
  return subject !== "" && textBytes(subject).length <= SUBJECT_MAX_BYTES &&
    subject.split(".").every(isSubjectToken);
}

export function roleScopeMaySend(scope: CanonicalScope): boolean {
  return ["named", "person", "consented", "public", "all"].includes(scope.scope) &&
    !scope.read_only && !scope.approve_only;
}

function verifyListenerAuthority(
  caller: RoleServiceCaller,
  authority: RoleRequestAuthority
): VerifiedDelegatedCaller {
  const ceiling = authority.ceiling;
  if (!ceiling || listenerContextId(caller.identity, ceiling) !== caller.context_id) {
    throw new Error("listener ceiling does not match context");
  }
  const delegated = authority.delegated;
  if (!delegated) {
    return { kind: caller.kind, identity: caller.identity, session: "", process: "", scope: ceiling };
  }
  const aboveProjects = ceiling.scope !== "all" &&
    delegated.scope.projects.some((project) => !ceiling.projects.includes(project));
  if (delegated.scope.scope === "all" || aboveProjects ||
      (roleScopeMaySend(delegated.scope) && !roleScopeMaySend(ceiling))) {
    throw new Error("delegation exceeds listener ceiling");
  }
  return {
    ...delegated,
    scope: {
      ...delegated.scope,
      projects: delegated.scope.projects.filter(
        (project) => ceiling.scope === "all" || ceiling.projects.includes(project)
      ),
    },
  };
}

export function validateRoleAuthority(
  caller: RoleServiceCaller,
  authority: RoleRequestAuthority,
  trustedScope: CanonicalScope | null
): VerifiedDelegatedCaller {
  roleServiceReplyPrefix(caller.kind, caller.identity, caller.context_id);
  const a = decodeRoleRequestAuthority(encodeRoleRequestAuthority(authority));
  if (caller.kind === "listener") return verifyListenerAuthority(caller, a);
  const scope = a.scope;
  if (!scope) throw new Error("caller has no canonical scope");
  if (caller.kind === "session") {
    const ctx = contextId(
      caller.identity, scope.scope, scope.read_only, scope.projects,
      scope.owner, scope.binding_generation
    );
    if (scope.scope === "all" || ctx !== caller.context_id) {
      throw new Error("session scope does not match context");
    }
  } else if (!trustedScope || JSON.stringify(
    scopeValue(RecordReader.of("configured scope", trustedScope))
  ) !== JSON.stringify(scope)) {
    throw new Error("service scope does not match configured authority");
  }
  return {
    kind: caller.kind, identity: caller.identity,
    session: caller.kind === "session" ? caller.identity : "", process: "", scope,
  };
}

function callerSuffix(kind: string, identity: string, context: string): string {
  if (!(ROLE_CALLER_KINDS as readonly string[]).includes(kind) || !isSubjectToken(identity) ||
      (kind === "session" && !isNativeSessionId(identity))) {
    throw new Error("invalid role service caller");
  }
  if (kind === "session" || kind === "listener") {
    if (!isDigestHex(context)) throw new Error("caller requires a context id");
    return `${kind}.${identity}.${context}`;
  }
  if (context !== "") throw new Error("service caller has a context suffix");
  return `${kind}.${identity}`;
}

function bounded(subject: string): string {
  if (textBytes(subject).length > SUBJECT_MAX_BYTES) throw new Error("role service subject is too long");
  return subject;
}

export function roleServiceSubject(
  verb: string, kind: string, identity: string, context: string
): string {
  if (!/^[a-z][a-z0-9_]{0,31}$/.test(verb)) throw new Error("invalid role service verb");
  return bounded(`envoy.roles.v1.${verb}.${callerSuffix(kind, identity, context)}`);
}

export function roleReadSubject(kind: string, identity: string, context: string): string {
  return roleServiceSubject(ROLE_READ_VERB, kind, identity, context);
}

export function roleSendSubject(kind: string, identity: string, context: string): string {
  return roleServiceSubject(ROLE_SEND_VERB, kind, identity, context);
}

export function roleCompletionSubject(identity: string, context: string): string {
  return roleServiceSubject(ROLE_COMPLETE_VERB, "listener", identity, context);
}

export function roleServiceReplyPrefix(kind: string, identity: string, context: string): string {
  return bounded(`_INBOX_envoy.${callerSuffix(kind, identity, context)}`);
}

export function parseRoleServiceSubject(
  subject: string
): { verb: string; caller: RoleServiceCaller } | undefined {
  const parts = subject.split(".");
  if (parts.length !== 6 && parts.length !== 7) return undefined;
  const [root, roles, version, verb, kind, identity, context = ""] = parts;
  if (root !== "envoy" || roles !== "roles" || version !== "v1" || !verb || !kind || !identity) {
    return undefined;
  }
  try {
    if (roleServiceSubject(verb, kind, identity, context) !== subject) return undefined;
    return { verb, caller: { kind, identity, context_id: context } };
  } catch {
    return undefined;
  }
}

export function validRoleServiceReply(reply: string, caller: RoleServiceCaller): boolean {
  try {
    const prefix = `${roleServiceReplyPrefix(caller.kind, caller.identity, caller.context_id)}.`;
    return reply.startsWith(prefix) && reply.length > prefix.length && isLiteralSubject(reply);
  } catch {
    return false;
  }
}

function envelope(r: RecordReader): string {
  const body = r.string("envelope");
  if (!isWellFormedText(body)) r.fail("envelope is not UTF-8");
  decodeEnvelope(body);
  return body;
}

function actionHolder(r: RecordReader, pair = false): RoleActionHolder | RoleSendHolder {
  r.keys(pair ? [...holderFields, "holder_generation", "holder_epoch"] : holderFields);
  const holder = {
    session: r.session("session"), process: r.text("process", 64),
    holder_state: r.oneOf("holder_state", pair ? states : [...states, "stopped"]),
  };
  return pair ? {
    ...holder,
    holder_generation: r.integer("holder_generation"),
    holder_epoch: r.integer("holder_epoch"),
  } : holder;
}

function roleProject(r: RecordReader): { role: string; project: string } {
  const role = r.string("role"), project = r.string("project");
  roleMailboxSubject(project, role);
  return { role, project };
}

function checkedEncode(value: object, decode: (body: string) => unknown): string {
  const body = encodeRecord(value as Record<string, unknown>);
  decode(body);
  return body;
}

export function decodeRoleSendRequest(body: string | Uint8Array): RoleSendRequest {
  const r = RecordReader.parse("role send request", body, ROLE_SERVICE_REQUEST_MAX_BYTES).keys([
    "publication_id", "role", "project", "envelope", "delivery_mode", "authority",
  ]);
  return {
    publication_id: r.text("publication_id", ROLE_SERVICE_TEXT_MAX_BYTES, true),
    ...roleProject(r), envelope: envelope(r),
    delivery_mode: r.oneOf("delivery_mode", ROLE_DELIVERY_MODES),
    authority: authorityValue(r.object("authority")),
  };
}

export function encodeRoleSendRequest(request: RoleSendRequest): string {
  return checkedEncode(request, decodeRoleSendRequest);
}

export function decodeRoleSendAnswer(body: string | Uint8Array): RoleSendAnswer {
  const r = RecordReader.parse("role send answer", body, ROLE_SERVICE_ANSWER_MAX_BYTES);
  const publication_id = r.text("publication_id", ROLE_SERVICE_TEXT_MAX_BYTES, true);
  const outcome = r.oneOf("outcome", ROLE_SEND_OUTCOMES);
  const base = ["publication_id", "outcome"];
  if (outcome === "delivered" || outcome === "stored") {
    r.keys([...base, "sequence", ...(outcome === "delivered" ? ["holder"] : [])]);
    return {
      publication_id, outcome, sequence: r.integer("sequence", JSON_SEQUENCE_MAX, 1),
      ...(outcome === "delivered" ? {
        holder: actionHolder(r.object("holder"), true) as RoleSendHolder,
      } : {}),
    };
  }
  if (outcome === "refused") {
    const reason = r.text("reason", ROLE_SERVICE_TEXT_MAX_BYTES, true);
    const namesHolder = reason === "session_stopped" || reason === "holder_lapsed";
    r.keys([...base, "reason", ...(namesHolder ? ["holder"] : [])]);
    return {
      publication_id, outcome, reason,
      ...(namesHolder ? { holder: actionHolder(r.object("holder"), true) as RoleSendHolder } : {}),
    };
  }
  r.keys([...base, "retry_after_ms"], ["reason"]);
  const reason = r.has("reason") ? r.oneOf("reason", ROLE_UNAVAILABLE_REASONS) : undefined;
  const retry_after_ms = r.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1);
  if (reason !== "sender_rate_limited" && retry_after_ms !== 1000) {
    r.fail("unavailable retry interval is not 1000ms");
  }
  return { publication_id, outcome, retry_after_ms, ...(reason ? { reason } : {}) };
}

export function encodeRoleSendAnswer(answer: RoleSendAnswer): string {
  if (answer.outcome === "refused" &&
      !(ROLE_SEND_REFUSALS as readonly (string | undefined)[]).includes(answer.reason)) {
    throw new Error("unknown send refusal");
  }
  return checkedEncode(answer, decodeRoleSendAnswer);
}

function actionIDs(r: RecordReader, kind: string): {
  message_id: string; msg_id: string; id_form: string; nonce_suffix: string;
} {
  const message_id = r.text("message_id", ROLE_SERVICE_TEXT_MAX_BYTES, true);
  const msg_id = r.text("msg_id", ROLE_SERVICE_TEXT_MAX_BYTES, true);
  const id_form = r.string("id_form"), nonce_suffix = r.string("nonce_suffix");
  if (kind === "keep" ? id_form !== "" || nonce_suffix !== "" :
      !["legacy", "prefixed"].includes(id_form) ||
      (nonce_suffix !== "" && !/^[0-9a-f]{32}$/.test(nonce_suffix))) {
    r.fail("invalid action id form or nonce");
  }
  if (msg_id !== message_id + (nonce_suffix ? `:${nonce_suffix}` : "")) {
    r.fail("msg_id differs from recorded id");
  }
  return { message_id, msg_id, id_form, nonce_suffix };
}

const ROLE_CLAIM_NAME_PATTERN = /^[a-z0-9][a-z0-9_-]*$/;

function executeRoleProject(r: RecordReader): { role: string; project: string } {
  const role = r.string("role");
  const project = r.string("project");
  const parsed = canonicalRole(role);
  const resolved = claimProject(parsed.name, parsed.legacy ? undefined : parsed.project);
  if (
    resolved instanceof Error ||
    resolved !== project ||
    roleClaimKey(resolved, parsed.name) !== role ||
    !ROLE_CLAIM_NAME_PATTERN.test(parsed.name)
  ) {
    r.fail("role is not a canonical role claim key of its project");
  }
  roleMailboxSubject(project, parsed.name);
  return { role, project };
}

function executeValue(r: RecordReader): RoleExecuteRequest {
  r.keys(executeFields);
  r.protocol(ROLE_SERVICE_PROTOCOL);
  const generation = r.integer("generation", JSON_SEQUENCE_MAX, 1);
  const prefix = `adm.${generation}.`;
  const admission_key = r.matching(
    "admission_key",
    (value) => value.startsWith(prefix) && isDigestHex(value.slice(prefix.length)),
    "an admission key of its generation"
  );
  const publication_id = r.text("publication_id", ROLE_SERVICE_TEXT_MAX_BYTES, true);
  const origin_subject = r.matching(
    "origin_subject",
    (value) => parseRoleServiceSubject(value)?.verb === ROLE_SEND_VERB,
    "a role send origin subject"
  );
  const publication_digest = r.matching("publication_digest", isDigestHex, "a publication digest");
  const stated_sender = r.text("stated_sender", ROLE_SERVICE_TEXT_MAX_BYTES);
  const created_at = r.time("created_at"), deadline = r.time("deadline");
  if (Date.parse(deadline) - Date.parse(created_at) !== ROLE_ACTION_WINDOW_MS ||
      deadline.slice(19) !== created_at.slice(19)) {
    r.fail("deadline differs from creation plus action window");
  }
  const kind = r.oneOf("kind", ROLE_ACTION_KINDS);
  const envelopeText = envelope(r);
  if (statedSender(envelopeText) !== stated_sender || publicationDigest(
    stated_sender, { kind: "msg_id", text: publication_id }, origin_subject
  ) !== publication_digest) {
    r.fail("publication identity does not match envelope and origin");
  }
  const holder = r.isNull("holder") ? null : actionHolder(r.object("holder")) as RoleActionHolder;
  if (kind === "forward" && holder === null) r.fail("forward has no recorded holder");
  return {
    admission_key, generation, publication_id, ...executeRoleProject(r), origin_subject,
    publication_digest, stated_sender, sender_kind: r.oneOf("sender_kind", sendingKinds),
    created_at, deadline, kind,
    target: r.matching("target", isLiteralSubject, "a literal target subject"),
    envelope: envelopeText, ...actionIDs(r, kind),
    delivery_mode: r.oneOf("delivery_mode", ROLE_DELIVERY_MODES), holder,
  };
}

export function decodeRoleExecuteRequest(body: string | Uint8Array): RoleExecuteRequest {
  return executeValue(RecordReader.parse("role execute request", body, ROLE_SERVICE_REQUEST_MAX_BYTES));
}

export function encodeRoleExecuteRequest(action: RoleExecuteRequest): string {
  return checkedEncode({ protocol: ROLE_SERVICE_PROTOCOL, ...action }, decodeRoleExecuteRequest);
}

function copyValue(r: RecordReader): RoleExecutionCopy {
  r.keys(["stream_id", "sequence", "stored_at"], ["keep_until"]);
  const stored_at = r.time("stored_at");
  const keep_until = r.has("keep_until") ? r.time("keep_until") : undefined;
  return {
    stream_id: r.streamIdentity("stream_id"), sequence: r.integer("sequence", JSON_SEQUENCE_MAX, 1),
    stored_at, ...(keep_until ? { keep_until } : {}),
  };
}

function bindingValue(body: string, digest: string): void {
  const r = RecordReader.parse("role execution binding", body, ROLE_SERVICE_ANSWER_MAX_BYTES);
  if (r.matching("digest", isDigestHex, "a digest") !== digest) {
    r.fail("binding digest differs from action");
  }
}

export function decodeRoleCompletionRequest(body: string | Uint8Array): RoleCompletionRequest {
  const r = RecordReader.parse("role completion request", body, ROLE_SERVICE_REQUEST_MAX_BYTES);
  const outcome = r.oneOf("outcome", ROLE_COMPLETION_OUTCOMES);
  const evidence = outcome === "own_copy" ? ["copy"] : outcome === "binding" ? ["binding"] :
    outcome === "preempt" ? ["nonce"] : [];
  r.keys(
    ["protocol", "action", "outcome", "authority", ...evidence],
    ["own_copy", "binding"].includes(outcome) ? ["duplicate_at"] : []
  );
  r.protocol(ROLE_SERVICE_PROTOCOL);
  const action = executeValue(r.object("action"));
  const authority = authorityValue(r.object("authority"));
  if (!authority.ceiling || authority.delegated) r.fail("completion requires direct listener ceiling");
  const copy = outcome === "own_copy" ? copyValue(r.object("copy")) : undefined;
  const binding = outcome === "binding" ? r.string("binding") : undefined;
  if (binding !== undefined) bindingValue(binding, action.publication_digest);
  return {
    action, outcome, authority, ...(copy ? { copy } : {}),
    ...(binding !== undefined ? { binding } : {}),
    ...(r.has("duplicate_at") ? { duplicate_at: r.time("duplicate_at") } : {}),
    ...(outcome === "preempt" ? {
      nonce: r.matching("nonce", (value) => /^[0-9a-f]{32}$/.test(value), "a 128-bit nonce"),
    } : {}),
  };
}

export function encodeRoleCompletionRequest(request: RoleCompletionRequest): string {
  return checkedEncode({
    protocol: ROLE_SERVICE_PROTOCOL, ...request,
    action: { protocol: ROLE_SERVICE_PROTOCOL, ...request.action },
  }, decodeRoleCompletionRequest);
}

export function decodeRoleCompletionAnswer(body: string | Uint8Array): RoleCompletionAnswer {
  const r = RecordReader.parse("role completion answer", body, ROLE_SERVICE_ANSWER_MAX_BYTES)
    .keys(["protocol", "outcome"]);
  r.protocol(ROLE_SERVICE_PROTOCOL);
  return { outcome: r.oneOf("outcome", ROLE_COMPLETION_ANSWERS) };
}

export function encodeRoleCompletionAnswer(answer: RoleCompletionAnswer): string {
  return checkedEncode({ protocol: ROLE_SERVICE_PROTOCOL, ...answer }, decodeRoleCompletionAnswer);
}

export function rolePublisherSourceStatus(kind: string, source: string): number {
  if (source === "dispatch") return kind === "dispatch" ? 0 : 403;
  return source === "github" || source === "legion-daemon" ? 400 : 0;
}

