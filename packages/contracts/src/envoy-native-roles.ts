import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { bodyText, RecordReader } from "./envoy-native-record-reader";
import { ENVOY_PRESENCE_LIMITS } from "./envoy-native-records";
import { roleMailboxSubject } from "./envoy-native-subjects";

/** The protocol version of a lease read's request and answer; a decoder refuses any other. */
export const ROLE_LEASE_READ_PROTOCOL = 1;
/**
 * The results a lease read answers:
 * - `lease`: the role's lease, held or released;
 * - `no_lease`: nobody has claimed the role, ever or since its leases were lost, or its holder's
 *   session is one the caller may not see, in a project the caller sees;
 * - `not_allowed`: the caller's token does not see the role's project, whether or not the role has
 *   a holder;
 * - `unavailable`: the lease cannot be read now, or nobody can say now whether the project is
 *   public, so the caller asks again.
 */
export const ROLE_LEASE_RESULTS = ["lease", "no_lease", "not_allowed", "unavailable"] as const;
export type RoleLeaseResult = (typeof ROLE_LEASE_RESULTS)[number];
/** The state of a held lease's holder session. */
export const ROLE_HOLDER_STATES = ["live", "unresponsive", "gone"] as const;
export type RoleHolderState = (typeof ROLE_HOLDER_STATES)[number];

/** A lease read's request: the role mailbox whose role's lease the caller reads. The role service
 *  takes the caller from the request's subject, so the body names none. */
export interface RoleLeaseReadRequest {
  readonly role: string;
  readonly project: string;
}

/** A held lease's holder. */
export interface RoleLeaseHolder {
  readonly session: string;
  /** The client instance the holder's presence names, empty for the session's connections that sent
   *  no instance id. */
  readonly client_instance_id: string;
  readonly holder_state: RoleHolderState;
  /** When the holder was last seen, in Unix milliseconds, or null where it has no presence. */
  readonly last_seen: number | null;
  /** Whether the holder gave the role back, which frees it after one live window. */
  readonly handed_back: boolean;
}

/** A lease read's answer. A release leaves a lease with no holder and with its epoch as it is; the
 *  next holder gets a higher epoch. An `unavailable` carries the epoch where the calling session sees
 *  the role's project, somebody holds the role, and it is unknown whether that holder runs or whether
 *  the session sees it. */
export type RoleLeaseRead =
  | {
      readonly result: "lease";
      readonly holder: RoleLeaseHolder | null;
      readonly holder_epoch: bigint;
    }
  | { readonly result: "no_lease" }
  | { readonly result: "not_allowed" }
  | {
      readonly result: "unavailable";
      readonly retry_after_ms: number;
      readonly holder_epoch?: bigint;
    };

const ROLE_LEASE_READ_REQUEST = "role lease read request";
const ROLE_LEASE_READ = "role lease read";

const REQUEST_FIELDS = ["protocol", "role", "project"] as const;
const LEASE_FIELDS = ["protocol", "result", "holder", "holder_epoch"] as const;
const RESULT_ONLY_FIELDS = ["protocol", "result"] as const;
const UNAVAILABLE_FIELDS = ["protocol", "result", "retry_after_ms"] as const;
const HOLDER_FIELDS = [
  "session",
  "client_instance_id",
  "holder_state",
  "last_seen",
  "handed_back",
] as const;

function writeRoleLeaseReadRequest(request: RoleLeaseReadRequest): string {
  return `{"protocol":${ROLE_LEASE_READ_PROTOCOL},"role":${JSON.stringify(request.role)},"project":${JSON.stringify(request.project)}}`;
}

/** The JSON text of `holder`, whatever its values: an encoder that writes it reads its text back, as
 *  `encodeRoleLeaseRead` does, to refuse a holder `readRoleLeaseHolder` refuses. */
export function roleLeaseHolderText(holder: RoleLeaseHolder): string {
  return `{"session":${JSON.stringify(holder.session)},"client_instance_id":${JSON.stringify(holder.client_instance_id)},"holder_state":${JSON.stringify(holder.holder_state)},"last_seen":${holder.last_seen},"handed_back":${holder.handed_back}}`;
}

function writeRoleLeaseRead(read: RoleLeaseRead): string {
  const head = `{"protocol":${ROLE_LEASE_READ_PROTOCOL},"result":${JSON.stringify(read.result)}`;
  switch (read.result) {
    case "lease": {
      const holder = read.holder === null ? "null" : roleLeaseHolderText(read.holder);
      return `${head},"holder":${holder},"holder_epoch":${read.holder_epoch}}`;
    }
    case "unavailable": {
      const epoch = read.holder_epoch === undefined ? "" : `,"holder_epoch":${read.holder_epoch}`;
      return `${head},"retry_after_ms":${read.retry_after_ms}${epoch}}`;
    }
    default:
      return `${head}}`;
  }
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
 *  the decoder refuses, and for one that carries a field its result does not, which its text could
 *  not hold. */
export function encodeRoleLeaseRead(read: RoleLeaseRead): string {
  const text = writeRoleLeaseRead(read);
  const written = decodeRoleLeaseRead(text);
  if (written === undefined) throw new TypeError(`not a role lease read: ${text}`);
  const fields: Record<string, unknown> = read;
  const carried = Object.keys(fields).find(
    (field) => fields[field] !== undefined && !(field in written)
  );
  if (carried !== undefined) {
    throw new TypeError(`a role lease read of result ${read.result} carries ${carried}`);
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

/** The holder that `reader`, on the holder's own object, holds. Throws for a missing, unknown or
 *  malformed field: a session that is no session id, or a client instance id the presence record
 *  refuses, among them. */
export function readRoleLeaseHolder(reader: RecordReader): RoleLeaseHolder {
  reader.keys(HOLDER_FIELDS);
  return {
    session: reader.session("session"),
    client_instance_id: reader.text("client_instance_id", ENVOY_PRESENCE_LIMITS.client_instance_id),
    holder_state: reader.oneOf("holder_state", ROLE_HOLDER_STATES),
    last_seen: reader.isNull("last_seen") ? null : reader.integer("last_seen"),
    handed_back: reader.boolean("handed_back"),
  };
}

function readEpoch(reader: RecordReader): bigint {
  return BigInt(reader.integer("holder_epoch", JSON_SEQUENCE_MAX, 1));
}

function readRoleLeaseRead(reader: RecordReader): RoleLeaseRead {
  reader.protocol(ROLE_LEASE_READ_PROTOCOL);
  const result = reader.oneOf("result", ROLE_LEASE_RESULTS);
  switch (result) {
    case "lease":
      reader.keys(LEASE_FIELDS);
      return {
        result,
        holder: reader.isNull("holder") ? null : readRoleLeaseHolder(reader.object("holder")),
        holder_epoch: readEpoch(reader),
      };
    case "no_lease":
    case "not_allowed":
      reader.keys(RESULT_ONLY_FIELDS);
      return { result };
    case "unavailable":
      reader.keys(UNAVAILABLE_FIELDS, ["holder_epoch"]);
      return {
        result,
        retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1),
        ...(reader.has("holder_epoch") ? { holder_epoch: readEpoch(reader) } : {}),
      };
  }
}

/**
 * The read `body` holds, from its bytes or its text, or undefined for one the library must not act
 * on: not UTF-8, not a JSON object, another protocol, an unknown result, a missing, unknown or
 * malformed field, a field of another result, or any text but the one `encodeRoleLeaseRead` writes
 * for what it holds.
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
