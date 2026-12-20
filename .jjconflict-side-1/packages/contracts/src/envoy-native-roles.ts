import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { ENVOY_PRESENCE_LIMITS } from "./envoy-native-records";
import { isNativeSessionId, roleMailboxSubject } from "./envoy-native-subjects";
import { isWellFormedText, isWholeNumber, readNativeJson } from "./envoy-native-text";

/**
 * The role service's wire that a role holder's library speaks, and its codecs: the request and the
 * answer of a lease read. The Go twin is in packages/envoy/listenerwire/native (leaseread.go),
 * scripts/gen-go-envoy-native-roles.ts writes the words below into roles_generated.go there, and
 * fixtures/envoy-native/role-lease-read.json is the vector set both run.
 *
 * Each is one JSON object in one field order, its strings written as `JSON.stringify` writes them.
 * A decoder reads the fields, writes them again and takes the text only when it is what it wrote,
 * so white space, another field order, a field twice, an unknown field, a field of another lease
 * result and an escape the writer does not write are each refused, and one value has one text. A
 * number is a whole number from 0 to JSON_SEQUENCE_MAX, read as `readNativeJson` reads one.
 *
 * A lease read's request is the body sent on `envoy.roles.v1.read.<kind>.<caller>`: `protocol`,
 * then `role` and `project`, the tokens of the role's mailbox subject. The caller is the one the
 * subject names, never a field of the body.
 *
 * A lease read's answer is `protocol`, then `result`:
 * - `lease`: `holder`, `holder_generation`, `holder_epoch` and `serving_side`. `holder` is null for
 *   a vacant lease, which a release leaves with no holder and with its epoch pair, the count raised.
 *   Otherwise it is the holder's `session` (a session id), its `client_instance_id`, the client
 *   instance its presence names, and its `holder_state`. A session's connections that sent no
 *   instance id are one holder of their own, whose `client_instance_id` is empty;
 * - `no_lease`: nothing more.
 */

/** The protocol version of a lease read's request and answer; a decoder refuses any other. */
export const ROLE_LEASE_READ_PROTOCOL = 1;
/** The results a lease read answers: a lease, held or vacant, or no lease. */
export const ROLE_LEASE_RESULTS = ["lease", "no_lease"] as const;
export type RoleLeaseResult = (typeof ROLE_LEASE_RESULTS)[number];
/** The state of a held lease's holder session. */
export const ROLE_HOLDER_STATES = ["live", "unresponsive", "gone"] as const;
export type RoleHolderState = (typeof ROLE_HOLDER_STATES)[number];
/** The side that serves a role. */
export const ROLE_SERVING_SIDES = ["listener", "role_service"] as const;
export type RoleServingSide = (typeof ROLE_SERVING_SIDES)[number];

/** A lease read's request: the role mailbox whose role's lease the caller reads. */
export interface RoleLeaseReadRequest {
  readonly role: string;
  readonly project: string;
}

/** The epoch pair and serving side a lease carries. */
export interface RoleLeasePair {
  readonly holder_generation: bigint;
  readonly holder_epoch: bigint;
  readonly serving_side: RoleServingSide;
}

/** A held lease's holder: its session, the client instance its presence names (empty for the
 *  session's connections that sent no instance id), and its session's state. */
export interface RoleLeaseHolder {
  readonly session: string;
  readonly client_instance_id: string;
  readonly holder_state: RoleHolderState;
}

/** A lease read's answer: a lease, whose holder is null while it is vacant, or no lease. */
export type RoleLeaseRead =
  | (RoleLeasePair & { readonly result: "lease"; readonly holder: RoleLeaseHolder | null })
  | { readonly result: "no_lease" };

/** The text of `request`, whatever its values. */
function writeRoleLeaseReadRequest(request: RoleLeaseReadRequest): string {
  return `{"protocol":${ROLE_LEASE_READ_PROTOCOL},"role":${JSON.stringify(request.role)},"project":${JSON.stringify(request.project)}}`;
}

/** The text of `read`, whatever its values. */
function writeRoleLeaseRead(read: RoleLeaseRead): string {
  const head = `{"protocol":${ROLE_LEASE_READ_PROTOCOL},"result":${JSON.stringify(read.result)}`;
  if (read.result === "no_lease") return `${head}}`;
  const { holder } = read;
  const holderText =
    holder === null
      ? "null"
      : `{"session":${JSON.stringify(holder.session)},"client_instance_id":${JSON.stringify(holder.client_instance_id)},"holder_state":${JSON.stringify(holder.holder_state)}}`;
  return `${head},"holder":${holderText},"holder_generation":${read.holder_generation},"holder_epoch":${read.holder_epoch},"serving_side":${JSON.stringify(read.serving_side)}}`;
}

/** The JSON text of `request`, which `decodeRoleLeaseReadRequest` takes back. Throws a TypeError
 *  for a request the decoder refuses. */
export function encodeRoleLeaseReadRequest(request: RoleLeaseReadRequest): string {
  const text = writeRoleLeaseReadRequest(request);
  if (decodeRoleLeaseReadRequest(text) === undefined) {
    throw new TypeError(`not a role lease read request: ${text}`);
  }
  return text;
}

/** The JSON text of `read`, which `decodeRoleLeaseRead` takes back. Throws a TypeError for a read
 *  the decoder refuses. */
export function encodeRoleLeaseRead(read: RoleLeaseRead): string {
  const text = writeRoleLeaseRead(read);
  if (decodeRoleLeaseRead(text) === undefined) {
    throw new TypeError(`not a role lease read: ${text}`);
  }
  return text;
}

/** `value` as a JSON object, or undefined for any other value. Its fields are read by
 *  destructuring: claude-envoy compiles this module with `noPropertyAccessFromIndexSignature`,
 *  which refuses a dotted read of an index signature. */
function asObject(value: unknown): Record<string, unknown> | undefined {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return undefined;
  return value as Record<string, unknown>;
}

/** The JSON object `text` holds, or undefined for text `readNativeJson` refuses or a value that is
 *  no object. */
function readObject(text: string): Record<string, unknown> | undefined {
  try {
    return asObject(readNativeJson(text));
  } catch {
    return undefined;
  }
}

function sequence(value: unknown): bigint | undefined {
  return isWholeNumber(value, JSON_SEQUENCE_MAX) ? BigInt(value) : undefined;
}

function isWord<T extends string>(words: readonly T[], value: unknown): value is T {
  return typeof value === "string" && (words as readonly string[]).includes(value);
}

/** Whether `roleMailboxSubject(project, role)` takes the two. */
function isRoleMailbox(project: string, role: string): boolean {
  try {
    roleMailboxSubject(project, role);
    return true;
  } catch {
    return false;
  }
}

/** A holder's client instance id: the presence record's rule (no control character, at most its
 *  bound), empty for the session's connections that sent no instance id. */
function isClientInstanceId(value: unknown): value is string {
  return (
    typeof value === "string" &&
    isWellFormedText(value) &&
    !hasControlCharacter(value) &&
    utf8Bytes(value) <= ENVOY_PRESENCE_LIMITS.client_instance_id
  );
}

/**
 * The lease read request `text` holds, or undefined for one the role service must not act on:
 * text `readNativeJson` refuses, not a JSON object, another protocol, a missing or malformed field,
 * a role or project `roleMailboxSubject` refuses, or any text but the one
 * `encodeRoleLeaseReadRequest` writes for what it holds.
 */
export function decodeRoleLeaseReadRequest(text: string): RoleLeaseReadRequest | undefined {
  const fields = readObject(text);
  if (fields === undefined) return undefined;
  const { protocol, role, project } = fields;
  if (protocol !== ROLE_LEASE_READ_PROTOCOL) return undefined;
  if (typeof role !== "string" || typeof project !== "string" || !isRoleMailbox(project, role)) {
    return undefined;
  }
  const request: RoleLeaseReadRequest = { role, project };
  return writeRoleLeaseReadRequest(request) === text ? request : undefined;
}

/** The holder `value` holds: null for a vacant lease, or undefined for one the library must not
 *  act on: no object, a session that is no session id, a missing or malformed client instance id,
 *  or an unknown holder state. */
function holderOf(value: unknown): RoleLeaseHolder | null | undefined {
  if (value === null) return null;
  const fields = asObject(value);
  if (fields === undefined) return undefined;
  const { session, client_instance_id: id, holder_state: state } = fields;
  if (typeof session !== "string" || !isNativeSessionId(session)) return undefined;
  if (!isClientInstanceId(id) || !isWord(ROLE_HOLDER_STATES, state)) return undefined;
  return { session, client_instance_id: id, holder_state: state };
}

/**
 * The read `text` holds, or undefined for one the library must not act on: text `readNativeJson`
 * refuses, not a JSON object, another protocol, an unknown result, holder state or serving side, a
 * missing or malformed field, a holder `holderOf` refuses, a `no_lease` answer that carries a
 * holder, an epoch pair or a serving side, or any text but the one `encodeRoleLeaseRead` writes
 * for what it holds.
 */
export function decodeRoleLeaseRead(text: string): RoleLeaseRead | undefined {
  const fields = readObject(text);
  if (fields === undefined) return undefined;
  const { protocol, result } = fields;
  if (protocol !== ROLE_LEASE_READ_PROTOCOL || !isWord(ROLE_LEASE_RESULTS, result)) {
    return undefined;
  }
  let read: RoleLeaseRead;
  if (result === "no_lease") {
    read = { result };
  } else {
    const { holder_generation: rawGeneration, holder_epoch: rawEpoch, serving_side: side } = fields;
    const generation = sequence(rawGeneration);
    const epoch = sequence(rawEpoch);
    if (generation === undefined || epoch === undefined || !isWord(ROLE_SERVING_SIDES, side)) {
      return undefined;
    }
    const { holder: rawHolder } = fields;
    const holder = holderOf(rawHolder);
    if (holder === undefined) return undefined;
    read = {
      result,
      holder,
      holder_generation: generation,
      holder_epoch: epoch,
      serving_side: side,
    };
  }
  return writeRoleLeaseRead(read) === text ? read : undefined;
}
