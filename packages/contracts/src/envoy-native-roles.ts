import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { ENVOY_PRESENCE_LIMITS } from "./envoy-native-records";
import { isEnvoySessionId, roleMailboxSubject } from "./envoy-native-subjects";
import { isWellFormedText, isWholeNumber, readNativeJson } from "./envoy-native-text";
import { NO_PROJECT } from "./subject";

/**
 * The role service's wire that a role holder's library speaks, and its codecs: the body of a role
 * receipt and the answer of a lease read. The Go twins are in packages/envoy/listenerwire/native
 * (rolereceiptrequest.go and leaseread.go), scripts/gen-go-envoy-native-roles.ts writes the words
 * below into roles_generated.go there, and fixtures/envoy-native/role-receipt-request.json and
 * role-lease-read.json are the vector sets both run.
 *
 * Each is one JSON object in one field order, its strings written as `JSON.stringify` writes them.
 * A decoder reads the fields, writes them again and takes the text only when it is what it wrote,
 * so white space, another field order, a field twice, an unknown field, a field of another lease
 * kind and an escape the writer does not write are each refused, and one value has one text. A
 * number is a whole number from 0 to JSON_SEQUENCE_MAX, read as `readNativeJson` reads one.
 *
 * A role receipt request is the body a role holder sends on
 * `envoy.roles.v1.receipt.session.<sid>.<ctx>` for one message of its role's mailbox, fields in
 * this order: `protocol`; `role` and `project`, each a token `roleMailboxSubject(project, role)`
 * takes, which names the mailbox the message is in; `receipt_seq`, the message's sequence in that
 * mailbox, from 1, which the role receipt answer echoes; then `holder_generation` and
 * `holder_epoch`, the epoch pair of the lease the holder holds, an ordered pair of the holder
 * generation and then a count. The role service checks the receipt against the lease's pair and
 * refuses one at another pair (`other_pair`), and a receipt moves the position of its one
 * message's project.
 *
 * A lease read is the answer of `envoy.roles.v1.read.<kind>.<caller>`: `protocol`, `role` (a
 * token `roleMailboxSubject` takes as a role), `lease`, then by the lease's kind:
 * - `held`: `holder` (a session id), then the holder's client instance as its presence names it,
 *   `client_instance_id`, or `instance_missing: true` for a client that sent none, then
 *   `holder_state`, `holder_generation`, `holder_epoch` and `serving_side`;
 * - `vacant`: `holder_generation`, `holder_epoch` and `serving_side`. A release leaves the lease
 *   with no holder and keeps its epoch pair, the count raised;
 * - `no_lease`: nothing more.
 */

/** The protocol version of a role receipt request and of a lease read; a decoder refuses any
 *  other. */
export const ROLE_RECEIPT_REQUEST_PROTOCOL = 1;
export const ROLE_LEASE_READ_PROTOCOL = 1;
/** The kinds of lease a lease read answers: held by a holder, vacant after a release, or none. */
export const ROLE_LEASE_KINDS = ["held", "vacant", "no_lease"] as const;
export type RoleLeaseKind = (typeof ROLE_LEASE_KINDS)[number];
/** The state of a held lease's holder session. */
export const ROLE_HOLDER_STATES = ["live", "unresponsive", "gone"] as const;
export type RoleHolderState = (typeof ROLE_HOLDER_STATES)[number];
/** The side that serves a role. */
export const ROLE_SERVING_SIDES = ["listener", "role_service"] as const;
export type RoleServingSide = (typeof ROLE_SERVING_SIDES)[number];

export interface RoleReceiptRequest {
  readonly role: string;
  readonly project: string;
  readonly receipt_seq: bigint;
  readonly holder_generation: bigint;
  readonly holder_epoch: bigint;
}

/** The epoch pair and serving side a held or vacant lease carries. */
export interface RoleLeasePair {
  readonly holder_generation: bigint;
  readonly holder_epoch: bigint;
  readonly serving_side: RoleServingSide;
}

/** A held lease's holder instance: its client's instance id, or `instance_missing` for a client
 *  that sent none, never both. */
export type RoleLeaseInstance =
  | { readonly client_instance_id: string; readonly instance_missing?: never }
  | { readonly instance_missing: true; readonly client_instance_id?: never };

export type RoleLeaseRead =
  | (RoleLeasePair &
      RoleLeaseInstance & {
        readonly lease: "held";
        readonly role: string;
        readonly holder: string;
        readonly holder_state: RoleHolderState;
      })
  | (RoleLeasePair & { readonly lease: "vacant"; readonly role: string })
  | { readonly lease: "no_lease"; readonly role: string };

/** The text of `request`, whatever its values. */
function writeRoleReceiptRequest(request: RoleReceiptRequest): string {
  return `{"protocol":${ROLE_RECEIPT_REQUEST_PROTOCOL},"role":${JSON.stringify(request.role)},"project":${JSON.stringify(request.project)},"receipt_seq":${request.receipt_seq},"holder_generation":${request.holder_generation},"holder_epoch":${request.holder_epoch}}`;
}

/** The text of `read`, whatever its values. */
function writeRoleLeaseRead(read: RoleLeaseRead): string {
  let text = `{"protocol":${ROLE_LEASE_READ_PROTOCOL},"role":${JSON.stringify(read.role)},"lease":${JSON.stringify(read.lease)}`;
  if (read.lease === "held") {
    const instance =
      read.instance_missing === true
        ? `"instance_missing":true`
        : `"client_instance_id":${JSON.stringify(read.client_instance_id)}`;
    text += `,"holder":${JSON.stringify(read.holder)},${instance},"holder_state":${JSON.stringify(read.holder_state)}`;
  }
  if (read.lease !== "no_lease") {
    text += `,"holder_generation":${read.holder_generation},"holder_epoch":${read.holder_epoch},"serving_side":${JSON.stringify(read.serving_side)}`;
  }
  return `${text}}`;
}

/** The JSON text of `request`, which `decodeRoleReceiptRequest` takes back. Throws a TypeError for
 *  a request the decoder refuses. */
export function encodeRoleReceiptRequest(request: RoleReceiptRequest): string {
  const text = writeRoleReceiptRequest(request);
  if (decodeRoleReceiptRequest(text) === undefined) {
    throw new TypeError(`not a role receipt request: ${text}`);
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

/** The JSON object `text` holds, or undefined for text `readNativeJson` refuses or a value that is
 *  no object. Its fields are read by destructuring: claude-envoy compiles this module with
 *  `noPropertyAccessFromIndexSignature`, which refuses a dotted read of an index signature. */
function readObject(text: string): Record<string, unknown> | undefined {
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) return undefined;
  return value as Record<string, unknown>;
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

/** A held lease's client instance id: the presence record's rule (no control character, at most
 *  its bound), and not empty. */
function isClientInstanceId(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value !== "" &&
    isWellFormedText(value) &&
    !hasControlCharacter(value) &&
    utf8Bytes(value) <= ENVOY_PRESENCE_LIMITS.client_instance_id
  );
}

/**
 * The request `text` holds, or undefined for one the role service must not act on: text
 * `readNativeJson` refuses, not a JSON object, another protocol, a missing or malformed field, a
 * role or project `roleMailboxSubject` refuses, a `receipt_seq` of 0, or any text but the one
 * `encodeRoleReceiptRequest` writes for what it holds.
 */
export function decodeRoleReceiptRequest(text: string): RoleReceiptRequest | undefined {
  const fields = readObject(text);
  if (fields === undefined) return undefined;
  const { protocol, role, project } = fields;
  if (protocol !== ROLE_RECEIPT_REQUEST_PROTOCOL) return undefined;
  if (typeof role !== "string" || typeof project !== "string" || !isRoleMailbox(project, role)) {
    return undefined;
  }
  const { receipt_seq: rawSeq, holder_generation: rawGeneration, holder_epoch: rawEpoch } = fields;
  const receiptSeq = sequence(rawSeq);
  const generation = sequence(rawGeneration);
  const epoch = sequence(rawEpoch);
  if (receiptSeq === undefined || receiptSeq < 1n || generation === undefined) return undefined;
  if (epoch === undefined) return undefined;
  const request: RoleReceiptRequest = {
    role,
    project,
    receipt_seq: receiptSeq,
    holder_generation: generation,
    holder_epoch: epoch,
  };
  return writeRoleReceiptRequest(request) === text ? request : undefined;
}

/**
 * The read `text` holds, or undefined for one the library must not act on: text `readNativeJson`
 * refuses, not a JSON object, another protocol, an unknown lease kind, holder state or serving
 * side, a missing or malformed field, a role `roleMailboxSubject` refuses, a holder that is no
 * session id, a held lease with both or neither of `client_instance_id` and `instance_missing:
 * true`, a field of another lease kind, or any text but the one `encodeRoleLeaseRead` writes for
 * what it holds.
 */
export function decodeRoleLeaseRead(text: string): RoleLeaseRead | undefined {
  const fields = readObject(text);
  if (fields === undefined) return undefined;
  const { protocol, role, lease } = fields;
  if (protocol !== ROLE_LEASE_READ_PROTOCOL) return undefined;
  if (typeof role !== "string" || !isRoleMailbox(NO_PROJECT, role)) return undefined;
  if (!isWord(ROLE_LEASE_KINDS, lease)) return undefined;
  let read: RoleLeaseRead;
  if (lease === "no_lease") {
    read = { lease, role };
  } else {
    const { holder_generation: rawGeneration, holder_epoch: rawEpoch, serving_side: side } = fields;
    const generation = sequence(rawGeneration);
    const epoch = sequence(rawEpoch);
    if (generation === undefined || epoch === undefined || !isWord(ROLE_SERVING_SIDES, side)) {
      return undefined;
    }
    const pair = { holder_generation: generation, holder_epoch: epoch, serving_side: side };
    if (lease === "vacant") {
      read = { lease, role, ...pair };
    } else {
      const { holder, holder_state: state } = fields;
      const { client_instance_id: id, instance_missing: missing } = fields;
      if (typeof holder !== "string" || !isEnvoySessionId(holder)) return undefined;
      if (!isWord(ROLE_HOLDER_STATES, state)) return undefined;
      let instance: RoleLeaseInstance;
      if (missing === true) instance = { instance_missing: true };
      else if (isClientInstanceId(id)) instance = { client_instance_id: id };
      else return undefined;
      read = { lease, role, holder, ...instance, holder_state: state, ...pair };
    }
  }
  return writeRoleLeaseRead(read) === text ? read : undefined;
}
