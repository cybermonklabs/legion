import { formatNatsTimeStamp, JSON_SEQUENCE_MAX, parseNatsTimeStamp } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import {
  ENVOY_ROLE_MAILBOX_PREFIX,
  isNativeSessionId,
  isSubjectToken,
  roleMailboxSubject,
} from "./envoy-native-subjects";
import { isRandomId, pageTake, wholeNumberText } from "./envoy-native-text";

export const ROLE_CHAIN_PROTOCOL = 1;
export const ROLE_CHAIN_KINDS = ["chain", "sweep_watermark"] as const;
export type RoleChainKind = (typeof ROLE_CHAIN_KINDS)[number];
export const ROLE_CHAIN_OUTCOMES = [
  "page",
  "restart",
  "watermark",
  "unavailable",
  "refused",
] as const;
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

export type RoleChainRequest =
  | {
      readonly kind: "chain";
      readonly session: string;
      readonly continuation: string | null;
    }
  | { readonly kind: "sweep_watermark"; readonly role: string; readonly subject: string };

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
  | { readonly outcome: "watermark"; readonly stream_id: string; readonly sequence: number }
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
const SWEEP_WATERMARK_FIELDS = ["protocol", "kind", "role", "subject"] as const;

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

function isRoleMailboxOf(subject: string, role: string): boolean {
  const project = subject.slice(ENVOY_ROLE_MAILBOX_PREFIX.length).split(".", 1)[0] ?? "";
  try {
    return roleMailboxSubject(project, role) === subject;
  } catch {
    return false;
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
    if (kind === "sweep_watermark") {
      reader.keys(SWEEP_WATERMARK_FIELDS);
      const role = reader.matching("role", isSubjectToken, "one subject token");
      return {
        kind,
        role,
        subject: reader.matching(
          "subject",
          (subject) => isRoleMailboxOf(subject, role),
          "a role mailbox subject of its role"
        ),
      };
    }
    reader.keys(CHAIN_FIELDS);
    return {
      kind: "chain",
      session: reader.session("session"),
      continuation: readContinuation(reader),
    };
  });
}

export function encodeRoleChainRequest(request: RoleChainRequest): string {
  const head = `{"protocol":${ROLE_CHAIN_PROTOCOL},"kind":${JSON.stringify(request.kind)}`;
  let text: string;
  switch (request.kind) {
    case "chain": {
      const continuation =
        request.continuation === null ? "null" : JSON.stringify(request.continuation);
      text = `${head},"session":${JSON.stringify(request.session)},"continuation":${continuation}}`;
      break;
    }
    case "sweep_watermark":
      text = `${head},"role":${JSON.stringify(request.role)},"subject":${JSON.stringify(request.subject)}}`;
      break;
    default:
      throw new TypeError(`${REQUEST}: unknown kind in ${head}`);
  }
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
  if (request?.kind !== "chain") reader.fail("a page answers no chain request");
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
      if (request?.kind !== "chain" || request.continuation === null) {
        reader.fail("a restart answers no continued request");
      }
      return { outcome };
    case "watermark":
      if (request?.kind !== "sweep_watermark") {
        reader.fail("a watermark answers no sweep_watermark request");
      }
      return {
        outcome,
        stream_id: reader.matching("stream_id", isRandomId, "32 lowercase hexadecimal characters"),
        sequence: reader.integer("sequence"),
      };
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
    case "watermark":
      text = `${head},"stream_id":${JSON.stringify(answer.stream_id)},"sequence":${wholeNumberText(answer.sequence, JSON_SEQUENCE_MAX)}}`;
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
