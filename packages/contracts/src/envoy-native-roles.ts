import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { bodyText, RecordReader } from "./envoy-native-record-reader";
import { ENVOY_PRESENCE_LIMITS } from "./envoy-native-records";
import { roleMailboxSubject } from "./envoy-native-subjects";

/**
 * The role service's wire that a role holder's library speaks, and its codecs: the request and the
 * answer of a lease read. The Go twin is in packages/envoy/listenerwire/native (leaseread.go),
 * scripts/gen-go-envoy-native-roles.ts writes the words below into roles_generated.go there, and
 * fixtures/envoy-native/role-lease-read.json is the vector set both run.
 *
 * Each is one JSON object in one field order, its strings written as `JSON.stringify` writes them.
 * A decoder takes the body's bytes or its text and reads it with `RecordReader`, so a body that is
 * not UTF-8 is refused, as Go refuses it. It reads the fields, writes them again and takes the text
 * only when it is what it wrote, so white space, another field order, a field twice, an unknown
 * field, a field of another lease result and an escape the writer does not write are each refused,
 * and one value has one text. A number is a whole number up to JSON_SEQUENCE_MAX, read as
 * `readNativeJson` reads one: from 1 for `holder_generation` and from 0 for every other number.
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
 *   instance id are one holder of their own, whose `client_instance_id` is empty. Held or
 *   vacant, `holder_generation` is from 1: 0 is what a role service that leaves it unset writes;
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

const ROLE_LEASE_READ_REQUEST = "role lease read request";
const ROLE_LEASE_READ = "role lease read";

const REQUEST_FIELDS = ["protocol", "role", "project"] as const;
const NO_LEASE_FIELDS = ["protocol", "result"] as const;
/** The fields a lease carries after its result, none of which a `no_lease` answer carries. */
const LEASE_FIELDS = ["holder", "holder_generation", "holder_epoch", "serving_side"] as const;
const HOLDER_FIELDS = ["session", "client_instance_id", "holder_state"] as const;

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
 *  the decoder refuses, and for a `no_lease` read that carries a field of a lease, which its text
 *  could not hold. */
export function encodeRoleLeaseRead(read: RoleLeaseRead): string {
  if (read.result === "no_lease") {
    const fields: Record<string, unknown> = read;
    const carried = LEASE_FIELDS.find((field) => fields[field] !== undefined);
    if (carried !== undefined) throw new TypeError(`a no_lease role lease read carries ${carried}`);
  }
  const text = writeRoleLeaseRead(read);
  if (decodeRoleLeaseRead(text) === undefined) {
    throw new TypeError(`not a role lease read: ${text}`);
  }
  return text;
}

/**
 * The lease read request `body` holds, from its bytes or its text, or undefined for one the role
 * service must not act on: not UTF-8, not a JSON object, another protocol, a missing, unknown or
 * malformed field, a role or project `roleMailboxSubject` refuses, or any text but the one
 * `encodeRoleLeaseReadRequest` writes for what it holds.
 */
export function decodeRoleLeaseReadRequest(
  body: string | Uint8Array
): RoleLeaseReadRequest | undefined {
  try {
    const text = bodyText(ROLE_LEASE_READ_REQUEST, body);
    const reader = RecordReader.parse(ROLE_LEASE_READ_REQUEST, text).keys(REQUEST_FIELDS);
    reader.protocol(ROLE_LEASE_READ_PROTOCOL);
    const request: RoleLeaseReadRequest = {
      role: reader.string("role"),
      project: reader.string("project"),
    };
    // Throws for a role and project that name no role mailbox.
    roleMailboxSubject(request.project, request.role);
    return writeRoleLeaseReadRequest(request) === text ? request : undefined;
  } catch {
    return undefined;
  }
}

/** A held lease's holder, an object of exactly its session, a session id; its client instance id,
 *  the presence record's text (no control character, at most its bound), empty included; and its
 *  state. */
function readHolder(holder: RecordReader): RoleLeaseHolder {
  holder.keys(HOLDER_FIELDS);
  return {
    session: holder.session("session"),
    client_instance_id: holder.text("client_instance_id", ENVOY_PRESENCE_LIMITS.client_instance_id),
    holder_state: holder.oneOf("holder_state", ROLE_HOLDER_STATES),
  };
}

/** The read `reader` holds, refusing one the library must not act on. */
function readRoleLeaseRead(reader: RecordReader): RoleLeaseRead {
  reader.protocol(ROLE_LEASE_READ_PROTOCOL);
  const result = reader.oneOf("result", ROLE_LEASE_RESULTS);
  if (result === "no_lease") {
    reader.keys(NO_LEASE_FIELDS);
    return { result };
  }
  reader.keys([...NO_LEASE_FIELDS, ...LEASE_FIELDS]);
  return {
    result,
    holder: reader.isNull("holder") ? null : readHolder(reader.object("holder")),
    holder_generation: BigInt(reader.integer("holder_generation", JSON_SEQUENCE_MAX, 1)),
    holder_epoch: BigInt(reader.integer("holder_epoch")),
    serving_side: reader.oneOf("serving_side", ROLE_SERVING_SIDES),
  };
}

/**
 * The read `body` holds, from its bytes or its text, or undefined for one the library must not act
 * on: not UTF-8, not a JSON object, another protocol, an unknown result, holder state or serving
 * side, a missing, unknown or malformed field, a holder whose session is no session id or whose
 * client instance id the presence record refuses, a `no_lease` answer that carries a holder, an
 * epoch pair or a serving side, or any text but the one `encodeRoleLeaseRead` writes for what it
 * holds.
 */
export function decodeRoleLeaseRead(body: string | Uint8Array): RoleLeaseRead | undefined {
  try {
    const text = bodyText(ROLE_LEASE_READ, body);
    const read = readRoleLeaseRead(RecordReader.parse(ROLE_LEASE_READ, text));
    return writeRoleLeaseRead(read) === text ? read : undefined;
  } catch {
    return undefined;
  }
}
