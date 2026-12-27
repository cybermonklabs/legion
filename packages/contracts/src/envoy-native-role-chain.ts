import { formatNatsTimeStamp, JSON_SEQUENCE_MAX, parseNatsTimeStamp } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import { pageTake, wholeNumberText } from "./envoy-native-text";

export const ROLE_CHAIN_PROTOCOL = 1;
export const ROLE_CHAIN_KINDS = ["chain"] as const;
export type RoleChainKind = (typeof ROLE_CHAIN_KINDS)[number];
export const ROLE_CHAIN_OUTCOMES = ["page", "restart", "unavailable", "refused"] as const;
export type RoleChainOutcome = (typeof ROLE_CHAIN_OUTCOMES)[number];
export const ROLE_CHAIN_REFUSAL_REASONS = [
  "malformed",
  "unknown_protocol",
  "unknown_kind",
] as const;
export type RoleChainRefusalReason = (typeof ROLE_CHAIN_REFUSAL_REASONS)[number];
export const ROLE_CHAIN_STATES = ["live", "unresponsive", "gone"] as const;
export type RoleChainState = (typeof ROLE_CHAIN_STATES)[number];

export const ROLE_CHAIN_REQUEST_MAX_BYTES = 16384;
export const ROLE_CHAIN_CONTINUATION_MAX_BYTES = 256;
export const ROLE_CHAIN_CONTINUATION_PATTERN = new RegExp(
  `^[A-Za-z0-9_-]{1,${ROLE_CHAIN_CONTINUATION_MAX_BYTES}}$`
);
export const ROLE_CHAIN_ANSWER_MAX_BYTES = 65536;

const PAGE_HEAD = `{"protocol":${ROLE_CHAIN_PROTOCOL},"outcome":"page","rows":[`;
const PAGE_TAIL = `],"continuation":`;

export const ROLE_CHAIN_PAGE_METADATA_MAX_BYTES =
  PAGE_HEAD.length + PAGE_TAIL.length + ROLE_CHAIN_CONTINUATION_MAX_BYTES + '""}'.length;

export interface RoleChainRequest {
  readonly kind: RoleChainKind;
  readonly session: string;
  readonly continuation: string | null;
}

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

function readContinuation(reader: RecordReader): string | null {
  return reader.isNull("continuation")
    ? null
    : reader.matching(
        "continuation",
        (value) => ROLE_CHAIN_CONTINUATION_PATTERN.test(value),
        "a continuation"
      );
}

function stage<T>(reason: RoleChainRefusalReason, read: () => T): T {
  try {
    return read();
  } catch (error) {
    throw new RoleChainRequestError(reason, (error as Error).message);
  }
}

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

function checkAnswered(request: RoleChainRequest | null): void {
  if (request === null) return;
  try {
    encodeRoleChainRequest(request);
  } catch (error) {
    throw new TypeError(`${ANSWER}: the request it answers: ${(error as Error).message}`);
  }
}

export function decodeRoleChainAnswer(
  body: string | Uint8Array,
  request: RoleChainRequest | null
): RoleChainAnswer {
  checkAnswered(request);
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

function rowText(row: RoleChainRow): string {
  if (!isNativeSessionId(row.successor) || !isNativeSessionId(row.predecessor)) {
    throw new TypeError(`${ANSWER}: a row's session id is not of the native path`);
  }
  if (!ROLE_CHAIN_STATES.includes(row.state)) {
    throw new TypeError(`${ANSWER}: unknown state ${JSON.stringify(row.state)}`);
  }
  return `{"successor":"${row.successor}","predecessor":"${row.predecessor}","effective_end":"${formatNatsTimeStamp(row.effective_end)}","state":"${row.state}"}`;
}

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

export function roleChainRowBytes(row: RoleChainRow): number {
  return rowText(row).length;
}

export function roleChainPageTake(rowBytes: readonly number[]): number {
  return pageTake(rowBytes, ROLE_CHAIN_PAGE_METADATA_MAX_BYTES, ROLE_CHAIN_ANSWER_MAX_BYTES);
}
