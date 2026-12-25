import { utf8Bytes } from "./dispatch-text-rules";
import { gapDigest, gapRangeDigest } from "./envoy-native-digest";
import {
  type FrameGap,
  JSON_SEQUENCE_MAX,
  type NativeFrame,
  ROLE_GAP_KINDS,
  ROLE_SERVICE_FRAME_MAX_BYTES,
  STORED_READ_PAGE_MAX_ITEMS,
  storedReadPageBudgetBytes,
} from "./envoy-native-frames";
import { RecordReader, readBody } from "./envoy-native-record-reader";
import { isNativeSessionId, roleMailboxSubject } from "./envoy-native-subjects";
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

export interface RoleCatchupRequest {
  readonly request: string;
  readonly project: string;
  readonly role: string;
  readonly position: bigint;
  readonly max_frames: number;
  readonly max_bytes: number;
}

export type RoleCatchupAnswer =
  | RoleCatchupPage
  | {
      readonly request: string;
      readonly outcome: "unavailable";
      readonly retry_after_ms: number;
    };

export interface RoleCatchupPage {
  readonly outcome?: never;
  readonly request: string;
  readonly mailbox_stream_id: string;
  /**
   * The end of the range that the page read, its markers and its expired copies included, so it can
   * be above the page's last frame.
   */
  readonly last_seq: bigint;
  /**
   * The number of frames, of any kind, that the service sent for this request: a stored gap
   * marker's frame counts, and a gap that `gaps` names and no frame carried does not. Each ask has a
   * request id of its own, also one made again after a page that was not whole. A reader counts the
   * distinct sequences of the frames whose `catchup_request_id` is `request`, so that a late frame
   * of an earlier attempt never counts.
   */
  readonly frames: number;
  readonly gaps: readonly FrameGap[];
}

const PROGRESS_REPORT = "progress report";
const PREDECESSOR_MAIL = "predecessor mail";
const INHERITED_READ_REQUEST = "inherited-read request";
const INHERITED_READ_ANSWER = "inherited-read answer";
const INHERITED_READ_PAGE = "inherited-read page";
const ROLE_CATCHUP_REQUEST = "role catch-up request";
const ROLE_CATCHUP_ANSWER = "role catch-up answer";

const ENTRY_FIELDS = ["session", "last_seq"] as const;
const INHERITED_READ_REQUEST_FIELDS = ["v", "request", PROGRESS_REPORT_FIELD, "from"] as const;
const INHERITED_READ_ANSWER_FIELDS = ["v", "request", "covered", "next"] as const;
const ROLE_CATCHUP_REQUEST_FIELDS = [
  "v",
  "request",
  "project",
  "role",
  "position",
  "max_frames",
  "max_bytes",
] as const;
const ROLE_CATCHUP_ANSWER_FIELDS = [
  "v",
  "request",
  "mailbox_stream_id",
  "last_seq",
  "frames",
  "gaps",
] as const;
const ROLE_CATCHUP_UNAVAILABLE_FIELDS = ["v", "request", "outcome", "retry_after_ms"] as const;
const SCALAR_GAP_FIELDS = ["kind", "covered_seq"] as const;
const RANGE_GAP_FIELDS = ["kind", "from", "through"] as const;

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

export function decodeRoleCatchupRequest(body: string | Uint8Array): RoleCatchupRequest {
  const reader = RecordReader.parse(ROLE_CATCHUP_REQUEST, body).keys(ROLE_CATCHUP_REQUEST_FIELDS);
  reader.version(CATCHUP_FORM_VERSION);
  const request = reader.matching("request", isRandomId, REQUEST_ID);
  const project = reader.string("project");
  const role = reader.string("role");
  try {
    roleMailboxSubject(project, role);
  } catch (error) {
    reader.fail(`names no role mailbox: ${(error as Error).message}`);
  }
  return {
    request,
    project,
    role,
    position: BigInt(reader.integer("position")),
    max_frames: reader.integer("max_frames", STORED_READ_PAGE_MAX_ITEMS, 1),
    max_bytes: reader.integer("max_bytes", JSON_SEQUENCE_MAX, ROLE_SERVICE_FRAME_MAX_BYTES),
  };
}

export function encodeRoleCatchupRequest(request: RoleCatchupRequest): string {
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(request.request)},"project":${jsonText(request.project)},"role":${jsonText(request.role)},"position":${seqText(request.position)},"max_frames":${wholeNumberText(request.max_frames, JSON_SEQUENCE_MAX)},"max_bytes":${wholeNumberText(request.max_bytes, JSON_SEQUENCE_MAX)}}`;
  decodeRoleCatchupRequest(text);
  return text;
}

function readRoleGap(
  gap: RecordReader,
  subject: string,
  streamId: string,
  lastSeq: bigint
): FrameGap {
  const kind = gap.oneOf("kind", ROLE_GAP_KINDS);
  if (!gap.has("from") && !gap.has("through")) {
    gap.keys(SCALAR_GAP_FIELDS);
    const covered = BigInt(gap.integer("covered_seq", JSON_SEQUENCE_MAX, 1));
    if (covered > lastSeq) gap.fail(`covered_seq ${covered} is above last_seq ${lastSeq}`);
    return {
      kind,
      form: "scalar",
      covered_seq: covered,
      digest: gapDigest(subject, streamId, covered),
    };
  }
  gap.keys(RANGE_GAP_FIELDS);
  const from = BigInt(gap.integer("from"));
  const through = BigInt(gap.integer("through"));
  if (kind !== "retention") gap.fail(`a ${kind} gap has no range form`);
  if (from >= through) gap.fail(`the interval (${from}, ${through}] is empty`);
  if (through > lastSeq) gap.fail(`through ${through} is above last_seq ${lastSeq}`);
  return {
    kind,
    form: "range",
    from,
    through,
    digest: gapRangeDigest(subject, streamId, from, through),
  };
}

export function decodeRoleCatchupAnswer(
  body: string | Uint8Array,
  request: RoleCatchupRequest
): RoleCatchupAnswer {
  const subject = roleMailboxSubject(request.project, request.role);
  const reader = RecordReader.parse(ROLE_CATCHUP_ANSWER, body);
  if (reader.has("outcome")) {
    const outcome = reader.oneOf("outcome", ["unavailable"] as const);
    reader.keys(ROLE_CATCHUP_UNAVAILABLE_FIELDS);
    reader.version(CATCHUP_FORM_VERSION);
    reader.matching(
      "request",
      (id) => id === request.request,
      `the request's id ${request.request}`
    );
    return {
      request: request.request,
      outcome,
      retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1),
    };
  }
  reader.keys(ROLE_CATCHUP_ANSWER_FIELDS);
  reader.version(CATCHUP_FORM_VERSION);
  reader.matching("request", (id) => id === request.request, `the request's id ${request.request}`);
  const streamId = reader.streamIdentity("mailbox_stream_id");
  const lastSeq = BigInt(reader.integer("last_seq"));
  if (lastSeq < request.position) {
    reader.fail(`last_seq ${lastSeq} is below the requested position ${request.position}`);
  }
  const frames = reader.integer("frames", STORED_READ_PAGE_MAX_ITEMS);
  if (frames > lastSeq) reader.fail(`frames ${frames} is above last_seq ${lastSeq}`);
  const gaps = reader
    .array("gaps")
    .map((gap, i) =>
      readRoleGap(
        RecordReader.of(`${ROLE_CATCHUP_ANSWER} gap ${i}`, gap),
        subject,
        streamId,
        lastSeq
      )
    );
  return { request: request.request, mailbox_stream_id: streamId, last_seq: lastSeq, frames, gaps };
}

function roleGapText(gap: FrameGap): string {
  const kind = `{"kind":${jsonText(gap.kind)}`;
  if (gap.form === "scalar" && gap.covered_seq !== undefined) {
    return `${kind},"covered_seq":${seqText(gap.covered_seq)}}`;
  }
  if (gap.form === "range" && gap.from !== undefined && gap.through !== undefined) {
    return `${kind},"from":${seqText(gap.from)},"through":${seqText(gap.through)}}`;
  }
  return refuse(ROLE_CATCHUP_ANSWER, "a gap is neither a scalar gap nor a range");
}

export function encodeRoleCatchupAnswer(
  answer: RoleCatchupAnswer,
  request: RoleCatchupRequest
): string {
  if ("outcome" in answer) {
    if (answer.outcome !== "unavailable") {
      return refuse(ROLE_CATCHUP_ANSWER, `unknown outcome ${JSON.stringify(answer.outcome)}`);
    }
    RecordReader.of(ROLE_CATCHUP_ANSWER, answer).keys(["request", "outcome", "retry_after_ms"]);
    const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(answer.request)},"outcome":"unavailable","retry_after_ms":${wholeNumberText(answer.retry_after_ms, JSON_SEQUENCE_MAX)}}`;
    decodeRoleCatchupAnswer(text, request);
    return text;
  }
  RecordReader.of(ROLE_CATCHUP_ANSWER, answer).keys([
    "request",
    "mailbox_stream_id",
    "last_seq",
    "frames",
    "gaps",
  ]);
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(answer.request)},"mailbox_stream_id":${jsonText(answer.mailbox_stream_id)},"last_seq":${seqText(answer.last_seq)},"frames":${wholeNumberText(answer.frames, JSON_SEQUENCE_MAX)},"gaps":[${answer.gaps.map(roleGapText).join(",")}]}`;
  decodeRoleCatchupAnswer(text, request);
  return text;
}
