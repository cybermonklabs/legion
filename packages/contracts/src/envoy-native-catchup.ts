import { utf8Bytes } from "./dispatch-text-rules";
import {
  JSON_SEQUENCE_MAX,
  type NativeFrame,
  storedReadPageBudgetBytes,
} from "./envoy-native-frames";
import { RecordReader, readBody } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import { isRandomId, RANDOM_ID_HEX_LENGTH, wholeNumberText } from "./envoy-native-text";

export const CATCHUP_FORM_VERSION = 1;
export const PROGRESS_REPORT_FIELD = "progress" as const;
export const PREDECESSOR_MAIL_FIELD = "predecessor_mail" as const;
export const CATCHUP_REQUEST_KINDS = ["merged_view", "inherited_read", "role"] as const;
export type CatchupRequestKind = (typeof CATCHUP_REQUEST_KINDS)[number];

export interface PredecessorSeq {
  readonly session: string;
  readonly last_seq: bigint;
}

export type ProgressReport = readonly PredecessorSeq[];
export type PredecessorMail = boolean;

export interface InheritedReadRequest {
  readonly request: string;
  readonly progress: ProgressReport;
  readonly from: string | null;
}

export interface InheritedReadAnswer {
  readonly request: string;
  readonly covered: readonly PredecessorSeq[];
  readonly next: string | null;
}

export type PendingCatchupRequest =
  | {
      readonly kind: "inherited_read";
      readonly request: string;
      readonly covered: readonly string[];
    }
  | { readonly kind: "merged_view" | "role"; readonly request: string };

export interface FrameAcceptanceContext {
  readonly session: string;
  readonly roleMailboxes: readonly string[];
  readonly pending?: PendingCatchupRequest;
}

const PROGRESS_REPORT = "progress report";
const PREDECESSOR_MAIL = "predecessor mail";
const INHERITED_READ_REQUEST = "inherited-read request";
const INHERITED_READ_ANSWER = "inherited-read answer";
const INHERITED_READ_PAGE = "inherited-read page";

const ENTRY_FIELDS = ["session", "last_seq"] as const;
const INHERITED_READ_REQUEST_FIELDS = ["v", "request", PROGRESS_REPORT_FIELD, "from"] as const;
const INHERITED_READ_ANSWER_FIELDS = ["v", "request", "covered", "next"] as const;

function refuse(what: string, reason: string): never {
  throw new Error(`${what}: ${reason}`);
}

const REQUEST_ID = "32 lowercase hexadecimal characters";

function seqText(value: bigint): string {
  return wholeNumberText(value, JSON_SEQUENCE_MAX);
}

function jsonText(value: string): string {
  return JSON.stringify(value);
}

function readEntries(what: string, values: readonly unknown[], least: number): PredecessorSeq[] {
  const seen = new Set<string>();
  return values.map((item, i) => {
    const entry = RecordReader.of(`${what} entry ${i}`, item).keys(ENTRY_FIELDS);
    const session = entry.session("session");
    const lastSeq = BigInt(entry.integer("last_seq", JSON_SEQUENCE_MAX, least));
    if (seen.has(session)) refuse(what, `predecessor ${session} is named twice`);
    seen.add(session);
    return { session, last_seq: lastSeq };
  });
}

function entriesText(entries: readonly PredecessorSeq[]): string {
  const items = entries.map(
    (entry) => `{"session":${jsonText(entry.session)},"last_seq":${seqText(entry.last_seq)}}`
  );
  return `[${items.join(",")}]`;
}

export function decodeProgressReport(body: string | Uint8Array): ProgressReport {
  const value = readBody(PROGRESS_REPORT, body);
  if (!Array.isArray(value)) refuse(PROGRESS_REPORT, "not a JSON list");
  return readEntries(PROGRESS_REPORT, value, 1);
}

export function encodeProgressReport(report: ProgressReport): string {
  const text = entriesText(report);
  decodeProgressReport(text);
  return text;
}

export function progressReportWithin(
  report: ProgressReport,
  answerBefore: InheritedReadAnswer | null
): boolean {
  const sent = new Map(
    (answerBefore?.covered ?? []).map((entry) => [entry.session, entry.last_seq])
  );
  return report.every((entry) => {
    const last = sent.get(entry.session);
    return last !== undefined && entry.last_seq <= last;
  });
}

export function decodePredecessorMail(body: string | Uint8Array): PredecessorMail {
  const value = readBody(PREDECESSOR_MAIL, body);
  if (typeof value !== "boolean") refuse(PREDECESSOR_MAIL, "not true or false");
  return value;
}

export function encodePredecessorMail(held: PredecessorMail): string {
  return held ? "true" : "false";
}

export function decodeInheritedReadRequest(body: string | Uint8Array): InheritedReadRequest {
  const reader = RecordReader.parse(INHERITED_READ_REQUEST, body).keys(
    INHERITED_READ_REQUEST_FIELDS
  );
  reader.version(CATCHUP_FORM_VERSION);
  return {
    request: reader.matching("request", isRandomId, REQUEST_ID),
    progress: readEntries(
      `${INHERITED_READ_REQUEST} ${PROGRESS_REPORT_FIELD}`,
      reader.array(PROGRESS_REPORT_FIELD),
      1
    ),
    from: reader.isNull("from") ? null : reader.session("from"),
  };
}

export function encodeInheritedReadRequest(request: InheritedReadRequest): string {
  const from = request.from === null ? "null" : jsonText(request.from);
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(request.request)},"${PROGRESS_REPORT_FIELD}":${entriesText(request.progress)},"from":${from}}`;
  decodeInheritedReadRequest(text);
  return text;
}

export function decodeInheritedReadAnswer(body: string | Uint8Array): InheritedReadAnswer {
  const reader = RecordReader.parse(INHERITED_READ_ANSWER, body).keys(INHERITED_READ_ANSWER_FIELDS);
  reader.version(CATCHUP_FORM_VERSION);
  const request = reader.matching("request", isRandomId, REQUEST_ID);
  const covered = readEntries(`${INHERITED_READ_ANSWER} covered`, reader.array("covered"), 0);
  if (reader.isNull("next")) return { request, covered, next: null };
  const next = reader.session("next");
  if (covered.length === 0) reader.fail("next beside no covered predecessor");
  if (covered.some((entry) => entry.session === next)) {
    reader.fail(`next ${next} is a covered predecessor`);
  }
  return { request, covered, next };
}

export function encodeInheritedReadAnswer(answer: InheritedReadAnswer): string {
  const next = answer.next === null ? "null" : jsonText(answer.next);
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(answer.request)},"covered":${entriesText(answer.covered)},"next":${next}}`;
  decodeInheritedReadAnswer(text);
  return text;
}

const INHERITED_READ_PAGE_REQUEST = "0".repeat(RANDOM_ID_HEX_LENGTH);

export function inheritedReadPageTake(
  predecessors: readonly PredecessorSeq[],
  sourceLimit: number
): number {
  const budget = storedReadPageBudgetBytes(sourceLimit);
  const seen = new Set<string>();
  for (const entry of predecessors) {
    if (!isNativeSessionId(entry.session)) {
      refuse(INHERITED_READ_PAGE, "session is not a session id of the native path");
    }
    seqText(entry.last_seq);
    if (seen.has(entry.session)) refuse(INHERITED_READ_PAGE, "a predecessor is named twice");
    seen.add(entry.session);
  }
  const fits = (taken: number): boolean =>
    utf8Bytes(
      encodeInheritedReadAnswer({
        request: INHERITED_READ_PAGE_REQUEST,
        covered: predecessors.slice(0, taken),
        next: predecessors[taken]?.session ?? null,
      })
    ) <= budget;
  let fitting = 0;
  let past = predecessors.length + 1;
  for (let taken = 1; taken < past; taken *= 2) {
    if (!fits(taken)) {
      past = taken;
      break;
    }
    fitting = taken;
  }
  while (past - fitting > 1) {
    const taken = fitting + Math.floor((past - fitting) / 2);
    if (fits(taken)) fitting = taken;
    else past = taken;
  }
  return fitting;
}

export function buildInheritedReadAnswer(
  request: string,
  predecessors: readonly PredecessorSeq[],
  sourceLimit: number
): InheritedReadAnswer {
  if (!isRandomId(request)) refuse(INHERITED_READ_ANSWER, `request is not ${REQUEST_ID}`);
  const taken = inheritedReadPageTake(predecessors, sourceLimit);
  return {
    request,
    covered: predecessors.slice(0, taken),
    next: predecessors[taken]?.session ?? null,
  };
}

export function acceptFrameMailbox(frame: NativeFrame, context: FrameAcceptanceContext): boolean {
  if (frame.mailbox === "role") return context.roleMailboxes.includes(frame.subject);
  if (frame.mailbox_session === undefined) return false;
  if (frame.mailbox_session === context.session) return true;
  const pending = context.pending;
  return (
    frame.kind === "catchup" &&
    pending?.kind === "inherited_read" &&
    frame.catchup_request_id === pending.request &&
    pending.covered.includes(frame.mailbox_session)
  );
}
