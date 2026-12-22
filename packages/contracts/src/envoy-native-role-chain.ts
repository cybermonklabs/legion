import { formatNatsTimeStamp, JSON_SEQUENCE_MAX, parseNatsTimeStamp } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import { wholeNumberText } from "./envoy-native-text";

/**
 * The role service's chain endpoint: the request a caller sends on `roleChainSubject`, and the
 * answer, with their codecs, the size of a row and the rows a page takes. The Go twin is in
 * packages/envoy/listenerwire/native (role_chain.go), and fixtures/envoy-native/role-chain.json is
 * the vector set both run.
 *
 * The request is one JSON object, fields in this order: `protocol`, `kind`, then the fields of its
 * kind. The chain kind's are `session`, the successor whose predecessors the walk reads, and
 * `continuation`, the opaque token of the page before, null on the first page. The decoder gives
 * one result, in this order: `malformed` for a body that is not one JSON object within
 * ROLE_CHAIN_REQUEST_MAX_BYTES or whose `protocol` is missing or not a whole number;
 * `unknown_protocol` for a `protocol` other than ROLE_CHAIN_PROTOCOL; `malformed` for a `kind`
 * that is missing or not a string; `unknown_kind` for a kind this version does not know; then
 * `malformed` for a field of the kind that is missing, unknown or breaks its rule. So a service of
 * this version tells a later protocol or kind apart from a bad request by `protocol` and `kind`
 * alone, whatever the rest of the body holds.
 *
 * The answer is one JSON object, `protocol` then `outcome`, then the fields of its outcome:
 * `page` with `rows` and `continuation`, `restart` with none, `unavailable` with
 * `retry_after_ms`, and `refused` with `reason`. Its decoder reads the fields of its outcome and
 * no other field, so the service can add a field no reader needs, and keeps a refusal of a reason
 * it does not know a refusal; its encoder writes only this version's reasons.
 */

export const ROLE_CHAIN_PROTOCOL = 1;
export const ROLE_CHAIN_KINDS = ["chain"] as const;
export type RoleChainKind = (typeof ROLE_CHAIN_KINDS)[number];
export const ROLE_CHAIN_OUTCOMES = ["page", "restart", "unavailable", "refused"] as const;
export type RoleChainOutcome = (typeof ROLE_CHAIN_OUTCOMES)[number];
/** The reasons of a refusal the service answers, each also what `decodeRoleChainRequest` refuses
 *  a request for. */
export const ROLE_CHAIN_REFUSAL_REASONS = [
  "malformed",
  "unknown_protocol",
  "unknown_kind",
] as const;
export type RoleChainRefusalReason = (typeof ROLE_CHAIN_REFUSAL_REASONS)[number];
/** The state of a link's predecessor. */
export const ROLE_CHAIN_STATES = ["live", "unresponsive", "gone"] as const;
export type RoleChainState = (typeof ROLE_CHAIN_STATES)[number];

/**
 * The most bytes a request holds. The longest chain request is 2,221 bytes, a session id at
 * ENVOY_NATIVE_SESSION_ID_MAX_BYTES and a continuation at ROLE_CHAIN_CONTINUATION_MAX_BYTES; the
 * room above it lets a service of this version read the `kind` of a later kind's longer request
 * and answer `unknown_kind` rather than `malformed`. A later kind whose request can pass it raises
 * it here first.
 */
export const ROLE_CHAIN_REQUEST_MAX_BYTES = 16384;
/** The most characters a continuation holds, room for a version, a 32-byte digest, a position and
 *  a 32-byte MAC in base64url. */
export const ROLE_CHAIN_CONTINUATION_MAX_BYTES = 256;
/** A continuation: 1 to ROLE_CHAIN_CONTINUATION_MAX_BYTES characters of base64url, no padding.
 *  None is empty, so no page ends a walk early by an empty continuation. */
export const ROLE_CHAIN_CONTINUATION_PATTERN = new RegExp(
  `^[A-Za-z0-9_-]{1,${ROLE_CHAIN_CONTINUATION_MAX_BYTES}}$`
);
/**
 * The most bytes an answer holds, counted on its JSON alone. It is below ROLE_SERVICE_FRAME_MAX_BYTES,
 * so a deployment that carries the role service's catch-up frames carries every page, and it holds
 * ROLE_CHAIN_PAGE_METADATA_MAX_BYTES and 16 rows whose session ids are at
 * ENVOY_NATIVE_SESSION_ID_MAX_BYTES, so every page of a walk moves the walk forward.
 */
export const ROLE_CHAIN_ANSWER_MAX_BYTES = 65536;

/** What a page writes before its rows and after them, but for its continuation. */
const PAGE_HEAD = `{"protocol":${ROLE_CHAIN_PROTOCOL},"outcome":"page","rows":[`;
const PAGE_TAIL = `],"continuation":`;

/** The most bytes a page holds besides its rows and the commas between them: its head and tail
 *  around a continuation at ROLE_CHAIN_CONTINUATION_MAX_BYTES, quoted, and the closing brace. */
export const ROLE_CHAIN_PAGE_METADATA_MAX_BYTES =
  PAGE_HEAD.length + PAGE_TAIL.length + ROLE_CHAIN_CONTINUATION_MAX_BYTES + '""}'.length;

export interface RoleChainRequest {
  readonly kind: RoleChainKind;
  readonly session: string;
  readonly continuation: string | null;
}

/** One link of a chain, from a successor back to its predecessor. `effective_end` is the link's
 *  end in nanoseconds from the Unix epoch, written as `Nats-Time-Stamp` is, so that a reader
 *  compares it with a copy's stored time exactly. */
export interface RoleChainRow {
  readonly successor: string;
  readonly predecessor: string;
  readonly effective_end: bigint;
  readonly state: RoleChainState;
}

export type RoleChainAnswer =
  | {
      readonly outcome: "page";
      readonly rows: readonly RoleChainRow[];
      readonly continuation: string | null;
    }
  | { readonly outcome: "restart" }
  | { readonly outcome: "unavailable"; readonly retry_after_ms: number }
  | { readonly outcome: "refused"; readonly reason: string };

/** A request `decodeRoleChainRequest` refuses, with the reason the service answers it with. */
export class RoleChainRequestError extends Error {
  constructor(
    readonly reason: RoleChainRefusalReason,
    message: string
  ) {
    super(message);
    this.name = "RoleChainRequestError";
  }
}

const REQUEST = "role chain request";
const ANSWER = "role chain answer";
const CHAIN_FIELDS = ["protocol", "kind", "session", "continuation"] as const;

/** A continuation, or null for none. */
function readContinuation(reader: RecordReader): string | null {
  return reader.isNull("continuation")
    ? null
    : reader.matching(
        "continuation",
        (value) => ROLE_CHAIN_CONTINUATION_PATTERN.test(value),
        "a continuation"
      );
}

/** `read`'s value, its refusal thrown as a RoleChainRequestError of `reason`. */
function stage<T>(reason: RoleChainRefusalReason, read: () => T): T {
  try {
    return read();
  } catch (error) {
    throw new RoleChainRequestError(reason, (error as Error).message);
  }
}

/** The request `body` holds, from its bytes or its text, or a RoleChainRequestError. */
export function decodeRoleChainRequest(body: string | Uint8Array): RoleChainRequest {
  const reader = stage("malformed", () =>
    RecordReader.parse(REQUEST, body, ROLE_CHAIN_REQUEST_MAX_BYTES)
  );
  const protocol = stage("malformed", () => reader.integer("protocol"));
  if (protocol !== ROLE_CHAIN_PROTOCOL) {
    throw new RoleChainRequestError("unknown_protocol", `${REQUEST}: protocol ${protocol}`);
  }
  const kind = stage("malformed", () => reader.string("kind"));
  if (!(ROLE_CHAIN_KINDS as readonly string[]).includes(kind)) {
    throw new RoleChainRequestError("unknown_kind", `${REQUEST}: kind ${JSON.stringify(kind)}`);
  }
  return stage("malformed", () => {
    reader.keys(CHAIN_FIELDS);
    return {
      kind: kind as RoleChainKind,
      session: reader.session("session"),
      continuation: readContinuation(reader),
    };
  });
}

/** Writes a request, fields in this order: `protocol`, `kind`, `session` and `continuation`, the
 *  bytes `native.EncodeRoleChainRequest` writes, refusing what `decodeRoleChainRequest` refuses. */
export function encodeRoleChainRequest(request: RoleChainRequest): string {
  if (!(ROLE_CHAIN_KINDS as readonly string[]).includes(request.kind)) {
    throw new TypeError(`${REQUEST}: kind ${JSON.stringify(request.kind)}`);
  }
  const continuation =
    request.continuation === null ? "null" : JSON.stringify(request.continuation);
  const text = `{"protocol":${ROLE_CHAIN_PROTOCOL},"kind":${JSON.stringify(request.kind)},"session":${JSON.stringify(request.session)},"continuation":${continuation}}`;
  decodeRoleChainRequest(text);
  return text;
}

function readRow(reader: RecordReader): RoleChainRow {
  const successor = reader.session("successor");
  const predecessor = reader.session("predecessor");
  const end = parseNatsTimeStamp(reader.string("effective_end"));
  if (end === undefined) reader.fail("effective_end is not a Nats-Time-Stamp");
  return {
    successor,
    predecessor,
    effective_end: end,
    state: reader.oneOf("state", ROLE_CHAIN_STATES),
  };
}

/**
 * Refuses a page that cannot answer `request`: a page answers a request; a continuation needs a
 * row; on a first page the first row's successor is the request's session; each other row's
 * successor is the predecessor of the row before it; and the first row's successor and every
 * predecessor are all different. The join to the page before stays with the walk.
 */
function checkPage(
  reader: RecordReader,
  rows: readonly RoleChainRow[],
  continuation: string | null,
  request: RoleChainRequest | null
): void {
  if (request === null) reader.fail("a page answers no request");
  if (continuation !== null && rows.length === 0) reader.fail("a continuation beside no row");
  const named = new Set<string>();
  rows.forEach((row, i) => {
    if (i === 0) {
      if (request.continuation === null && row.successor !== request.session) {
        reader.fail(`the first row's successor ${row.successor} is not the request's session`);
      }
      named.add(row.successor);
    } else if (row.successor !== rows[i - 1]?.predecessor) {
      reader.fail(`row ${i} does not continue the row before it`);
    }
    if (named.has(row.predecessor)) reader.fail(`row ${i} names ${row.predecessor} again`);
    named.add(row.predecessor);
  });
}

/** The answer `body` holds, from its bytes or its text, to `request`, which is null where the
 *  service answers a body it could not decode as a request. A refusal throws. */
export function decodeRoleChainAnswer(
  body: string | Uint8Array,
  request: RoleChainRequest | null
): RoleChainAnswer {
  const reader = RecordReader.parse(ANSWER, body, ROLE_CHAIN_ANSWER_MAX_BYTES);
  reader.protocol(ROLE_CHAIN_PROTOCOL);
  const outcome = reader.oneOf("outcome", ROLE_CHAIN_OUTCOMES);
  switch (outcome) {
    case "page": {
      const rows = reader
        .array("rows")
        .map((value, i) => readRow(RecordReader.of(`${ANSWER} row ${i}`, value)));
      const continuation = readContinuation(reader);
      checkPage(reader, rows, continuation, request);
      return { outcome, rows, continuation };
    }
    case "restart":
      if (request === null || request.continuation === null) {
        reader.fail("a restart answers no continued request");
      }
      return { outcome };
    case "unavailable":
      return { outcome, retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1) };
    case "refused":
      return { outcome, reason: reader.string("reason") };
  }
}

/** A row's JSON text. Every character of it is ASCII, so its length is its size in bytes. */
function rowText(row: RoleChainRow): string {
  if (!isNativeSessionId(row.successor) || !isNativeSessionId(row.predecessor)) {
    throw new TypeError(`${ANSWER}: a row's session id is not of the native path`);
  }
  if (!ROLE_CHAIN_STATES.includes(row.state)) {
    throw new TypeError(`${ANSWER}: unknown state ${JSON.stringify(row.state)}`);
  }
  return `{"successor":"${row.successor}","predecessor":"${row.predecessor}","effective_end":"${formatNatsTimeStamp(row.effective_end)}","state":"${row.state}"}`;
}

/** Writes `answer` to `request`, the bytes `native.EncodeRoleChainAnswer` writes, refusing what
 *  `decodeRoleChainAnswer` refuses and a refusal of a reason this version does not know. */
export function encodeRoleChainAnswer(
  answer: RoleChainAnswer,
  request: RoleChainRequest | null
): string {
  const head = `{"protocol":${ROLE_CHAIN_PROTOCOL},"outcome":"${answer.outcome}"`;
  let text: string;
  switch (answer.outcome) {
    case "page": {
      const continuation =
        answer.continuation === null ? "null" : JSON.stringify(answer.continuation);
      text = `${PAGE_HEAD}${answer.rows.map(rowText).join(",")}${PAGE_TAIL}${continuation}}`;
      break;
    }
    case "restart":
      text = `${head}}`;
      break;
    case "unavailable":
      text = `${head},"retry_after_ms":${wholeNumberText(answer.retry_after_ms, JSON_SEQUENCE_MAX)}}`;
      break;
    case "refused":
      if (!(ROLE_CHAIN_REFUSAL_REASONS as readonly string[]).includes(answer.reason)) {
        throw new TypeError(`${ANSWER}: unknown refusal ${JSON.stringify(answer.reason)}`);
      }
      text = `${head},"reason":"${answer.reason}"}`;
      break;
    default:
      throw new TypeError(`${ANSWER}: unknown outcome in ${head}`);
  }
  decodeRoleChainAnswer(text, request);
  return text;
}

/** The bytes `row` takes in a page, a valid row's alone. */
export function roleChainRowBytes(row: RoleChainRow): number {
  return rowText(row).length;
}

/**
 * How many of the next rows, whose sizes are `rowBytes` (roleChainRowBytes) in chain order, a page
 * takes: it stops before the row that would carry the page past ROLE_CHAIN_ANSWER_MAX_BYTES, with
 * the page's other fields counted at their longest and a comma between rows. So the service fills
 * a page to the bound with no trial encoding, and answers a continuation at the first row it left.
 */
export function roleChainPageTake(rowBytes: readonly number[]): number {
  let used = ROLE_CHAIN_PAGE_METADATA_MAX_BYTES;
  let taken = 0;
  for (const bytes of rowBytes) {
    const next = used + bytes + (taken === 0 ? 0 : 1);
    if (next > ROLE_CHAIN_ANSWER_MAX_BYTES) break;
    used = next;
    taken += 1;
  }
  return taken;
}
