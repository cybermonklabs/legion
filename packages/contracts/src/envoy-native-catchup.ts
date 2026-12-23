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

/**
 * The wire forms of two catch-up reads, the pieces of catch-up's tail check that this package
 * declares, and the frame-acceptance check of a frame's mailbox. The Go twins are in
 * packages/envoy/listenerwire/native (catchup.go), and fixtures/envoy-native/inherited-read.json
 * and fixtures/envoy-native/role-catchup.json hold both languages to the same bytes. Every
 * constant here is written into Go by `scripts/gen-go-envoy-native-frames.ts`.
 *
 * The inherited read is how a successor N reads the direct mail of the predecessors its session's
 * succession links name:
 * - each heartbeat tail check and each inherited-read request carries a progress report in its
 *   PROGRESS_REPORT_FIELD: for each predecessor, its session id and the last sequence of its copies
 *   the library handled since its last report, for at most the predecessors of the answer before
 *   it (`progressReportWithin`);
 * - the tail check's answer says in its PREDECESSOR_MAIL_FIELD whether any predecessor holds a copy
 *   that can reach N, or, above N's progress through it, a copy not for N before which a retention
 *   gap was told, which an inherited read tells with a gap item in that copy's place; the library
 *   then sends an inherited read;
 * - an inherited read sends the predecessors' copies in catch-up frames of its request, each frame
 *   naming the predecessor's context mailbox in `Nats-Subject` (`NativeFrame.mailbox_session` and
 *   `mailbox_context`), and its answer lists the predecessors the read covered, each with the last
 *   sequence it sent, and names the predecessor to go on from where the next entry would pass the
 *   stored-read page budget (`inheritedReadPageTake`), so a chain of any length is listed in pages.
 * The tail check's request and answer are the catch-up service's own types, which carry the first
 * two pieces; nothing here declares them.
 *
 * The ordered role catch-up is the read with which a role holder fills the gap before a role copy
 * whose predecessor is above its position: a request on `roleCatchupSubject`,
 * `envoy.roles.v1.catchup.session.<sid>.<ctx>`, the role service's request subject, which bounds
 * its page by a count of frames and of bytes; catch-up frames of that request in one chain, which
 * `buildServiceFrame` makes; and an answer that names its last frame's sequence, the last of the
 * page, and carries gap evidence at or below it, each gap as a gap with its gap digest.
 *
 * The requests and answers are JSON in the rules of the context records: one object with no white
 * space and its fields in the order each encoder writes them, `v` (CATCHUP_FORM_VERSION) first; a
 * request id as 32 lowercase hexadecimal characters, 128 random bits; and each sequence a whole
 * number in decimal from 0 to JSON_SEQUENCE_MAX. Each decoder takes a form's bytes or its text and
 * reads it with `RecordReader` (`envoy-native-record-reader.ts`), refusing, with an Error naming
 * why, a body that is not UTF-8, text that `readNativeJson` refuses, a `v` other than
 * CATCHUP_FORM_VERSION, a missing or unknown field and a value of another form, and each encoder
 * refuses what its decoder refuses, so no writer sends a form a reader cannot read.
 */

/** The version every request and answer here carries in its `v`. */
export const CATCHUP_FORM_VERSION = 1;
/** The field of a heartbeat tail check's request and of an inherited-read request that holds the
 *  progress report (`encodeProgressReport`). */
export const PROGRESS_REPORT_FIELD = "progress" as const;
/** The field of a heartbeat tail check's answer that says whether any predecessor holds a copy that
 *  can reach N, or a copy not for N above N's progress before which a retention gap was told, whose
 *  gap item the inherited read sends (`encodePredecessorMail`). */
export const PREDECESSOR_MAIL_FIELD = "predecessor_mail" as const;
/** The kinds of a context's pending catch-up request: a read of its own session's mailboxes
 *  through its merged view, an inherited read of its predecessors' mailboxes, and an ordered role
 *  catch-up of a role mailbox. A context has at most one pending. */
export const CATCHUP_REQUEST_KINDS = ["merged_view", "inherited_read", "role"] as const;
export type CatchupRequestKind = (typeof CATCHUP_REQUEST_KINDS)[number];

/**
 * A predecessor and a last sequence of its copies, the entry of a progress report and of an
 * inherited read's answer. In a progress report `last_seq` is the last sequence of the predecessor's
 * copies that the library handled since its last report, at least 1; in an answer, the last sequence
 * the read sent N from that predecessor, 0 where it sent none.
 */
export interface PredecessorSeq {
  readonly session: string;
  readonly last_seq: bigint;
}

/** The `progress` field of a heartbeat tail check or inherited-read request. */
export type ProgressReport = readonly PredecessorSeq[];
/** The tail check's `predecessor_mail` answer, true when inherited mail is available. */
export type PredecessorMail = boolean;

/** An inherited-read request. */
export interface InheritedReadRequest {
  /** The request id, which each catch-up frame of the read names in `Envoy-Frame-Request`. */
  readonly request: string;
  readonly progress: ProgressReport;
  /** The predecessor the read goes on from, which the answer before it named in `next`, or null
   *  for a read from the start of N's chain. */
  readonly from: string | null;
}

/** An inherited read's answer. */
export interface InheritedReadAnswer {
  readonly request: string;
  /** The predecessors the read covered, in the chain's order, each with the last sequence it
   *  sent. */
  readonly covered: readonly PredecessorSeq[];
  /** The predecessor to go on from, the first the read left out, or null where `covered` reaches
   *  the end of N's chain. */
  readonly next: string | null;
}

/** A context's pending catch-up request: its id, and for an inherited read, the session ids of
 *  the predecessors the read covered. */
export type PendingCatchupRequest =
  | {
      readonly kind: "inherited_read";
      readonly request: string;
      readonly covered: readonly string[];
    }
  | { readonly kind: "merged_view" | "role"; readonly request: string };

/** The context a frame's mailbox is accepted for. */
export interface FrameAcceptanceContext {
  /** The context's own session: every context mailbox of it is the context's to read. */
  readonly session: string;
  /** The mailbox subjects of the roles the context holds. */
  readonly roleMailboxes: readonly string[];
  readonly pending?: PendingCatchupRequest;
}

/** An ordered role catch-up request. */
export interface RoleCatchupRequest {
  readonly request: string;
  /** The role's project, a project key or NO_PROJECT for a role of no project, and the role, each
   *  in a field of its own: they name the role mailbox the read returns. */
  readonly project: string;
  readonly role: string;
  /** The requested position: the read returns the role mailbox's copies above it. */
  readonly position: bigint;
  /** The page's bounds, both required: the most frames, from 1 to STORED_READ_PAGE_MAX_ITEMS, the
   *  operation-scoped stored read's page, and the most bytes, from ROLE_SERVICE_FRAME_MAX_BYTES,
   *  which admits one frame, to JSON_SEQUENCE_MAX. */
  readonly max_frames: number;
  readonly max_bytes: number;
}

/** An ordered role catch-up's answer. */
export interface RoleCatchupAnswer {
  readonly request: string;
  /** The identity of the mailbox stream the service read, which each gap digest hashes. */
  readonly mailbox_stream_id: string;
  /** The sequence of the read's last frame, the last of the page the request's bounds allow, or
   *  the requested position where it sent none. */
  readonly last_seq: bigint;
  /** The read's gap evidence, at or below `last_seq`, at or below the requested position
   *  included, each a gap of ROLE_GAP_KINDS with its gap digest and no field a reader could take
   *  for a handled message: a scalar gap names its covered sequence, and a retention descriptor's
   *  gap its interval (`from`, `through`] and its range digest. An encoder writes no digest; the
   *  decoder computes each. */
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
  "gaps",
] as const;
const SCALAR_GAP_FIELDS = ["kind", "covered_seq"] as const;
const RANGE_GAP_FIELDS = ["kind", "from", "through"] as const;

function refuse(what: string, reason: string): never {
  throw new Error(`${what}: ${reason}`);
}

/** A form's request id: 128 random bits. */
const REQUEST_ID = "32 lowercase hexadecimal characters";

/** A sequence as a form writes it, refused past JSON_SEQUENCE_MAX. */
function seqText(value: bigint): string {
  return wholeNumberText(value, JSON_SEQUENCE_MAX);
}

/** A string as a form writes it, as ECMAScript's JSON.stringify writes it. */
function jsonText(value: string): string {
  return JSON.stringify(value);
}

/** The entries `values` lists, each `{session, last_seq}` with `last_seq` at least `least`, no
 *  predecessor named twice. */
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

/** Decodes a progress report, the JSON list a tail check's or an inherited-read request's
 *  PROGRESS_REPORT_FIELD holds: each entry a predecessor's session id and a `last_seq` of at least
 *  1, no predecessor named twice, and an empty list for a report of none. */
export function decodeProgressReport(body: string | Uint8Array): ProgressReport {
  const value = readBody(PROGRESS_REPORT, body);
  if (!Array.isArray(value)) refuse(PROGRESS_REPORT, "not a JSON list");
  return readEntries(PROGRESS_REPORT, value, 1);
}

/** Writes a progress report, the bytes `native.EncodeProgressReport` writes, refusing what
 *  `decodeProgressReport` refuses. */
export function encodeProgressReport(report: ProgressReport): string {
  const text = entriesText(report);
  decodeProgressReport(text);
  return text;
}

/**
 * Whether a progress report keeps to the answer before it: every predecessor it names is one that
 * answer covered, at or below the last sequence the answer sent from it, since the library handles
 * only copies a read sent it. With no inherited-read answer before it, as after a tail check's, a
 * report names none.
 */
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

/** Decodes the tail check's predecessor answer, the JSON boolean its PREDECESSOR_MAIL_FIELD holds:
 *  true where a predecessor holds a copy that can reach N, so the library sends an inherited read. */
export function decodePredecessorMail(body: string | Uint8Array): PredecessorMail {
  const value = readBody(PREDECESSOR_MAIL, body);
  if (typeof value !== "boolean") refuse(PREDECESSOR_MAIL, "not true or false");
  return value;
}

/** Writes the tail check's predecessor answer, `true` or `false`. */
export function encodePredecessorMail(held: PredecessorMail): string {
  return held ? "true" : "false";
}

/** Decodes an inherited-read request: its request id, its progress report (`decodeProgressReport`)
 *  and the predecessor it goes on from, null for a read from the start of N's chain. */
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

/** Writes an inherited-read request, fields in this order: `v`, `request`, `progress` and `from`,
 *  the bytes `native.EncodeInheritedReadRequest` writes, refusing what
 *  `decodeInheritedReadRequest` refuses. */
export function encodeInheritedReadRequest(request: InheritedReadRequest): string {
  const from = request.from === null ? "null" : jsonText(request.from);
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(request.request)},"${PROGRESS_REPORT_FIELD}":${entriesText(request.progress)},"from":${from}}`;
  decodeInheritedReadRequest(text);
  return text;
}

/** Decodes an inherited read's answer. It refuses a predecessor covered twice, a `next` that the
 *  answer also covers, and a `next` beside no covered predecessor, since every page covers at least
 *  one. */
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

/** Writes an inherited read's answer, fields in this order: `v`, `request`, `covered` and `next`,
 *  the bytes `native.EncodeInheritedReadAnswer` writes, refusing what
 *  `decodeInheritedReadAnswer` refuses. */
export function encodeInheritedReadAnswer(answer: InheritedReadAnswer): string {
  const next = answer.next === null ? "null" : jsonText(answer.next);
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(answer.request)},"covered":${entriesText(answer.covered)},"next":${next}}`;
  decodeInheritedReadAnswer(text);
  return text;
}

/** The request id of the answer `inheritedReadPageTake` measures: every request id is
 *  RANDOM_ID_HEX_LENGTH lowercase hexadecimal characters, which JSON writes as they are, so any one
 *  gives an answer its size. The Go twin measures with the same id. */
const INHERITED_READ_PAGE_REQUEST = "0".repeat(RANDOM_ID_HEX_LENGTH);

/**
 * The number of predecessor entries one answer takes, in chain order: the most whose answer, as
 * `encodeInheritedReadAnswer` writes it with the first predecessor left out as its `next`, fits
 * `storedReadPageBudgetBytes(sourceLimit)`. The first entry that would pass that budget belongs to
 * the next page. An answer grows with each entry it covers, so a search by doubling and then
 * halving finds the count, encoding O(k log k) entries for a page of k.
 */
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

/** Builds one inherited-read answer within R5's stored-read page budget. The next request starts
 *  at `next`, which is not among this answer's covered predecessors. */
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

/**
 * The frame-acceptance check of the mailbox a decoded frame names in `Nats-Subject`, as "Accounts
 * and what a client accepts" rules for a context: a context mailbox of its own session, its own or
 * another context's, which a replacement context reads; a role mailbox of a role it holds; and a
 * context mailbox of another session only in a catch-up frame of the context's pending
 * inherited-read request, whose `Envoy-Frame-Request` names that request and which covered that
 * mailbox's session. A catch-up frame naming a mailbox its request did not cover fails, and so does
 * every other frame naming a mailbox of another session: a republished frame, a role frame, and a
 * catch-up frame of any other request. The request chain a catch-up frame keeps is the library's to
 * check.
 */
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

/** Decodes an ordered role catch-up request. It refuses a project that is neither a project key
 *  nor NO_PROJECT, a role that is not one subject token, as `roleMailboxSubject` does, and a
 *  request that lacks either page bound or holds one outside its range. */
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

/** Writes an ordered role catch-up request, fields in this order: `v`, `request`, `project`,
 *  `role`, `position`, `max_frames` and `max_bytes`, the bytes `native.EncodeRoleCatchupRequest`
 *  writes, refusing what `decodeRoleCatchupRequest` refuses. It goes on `roleCatchupSubject` of the
 *  context that sends it. */
export function encodeRoleCatchupRequest(request: RoleCatchupRequest): string {
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(request.request)},"project":${jsonText(request.project)},"role":${jsonText(request.role)},"position":${seqText(request.position)},"max_frames":${wholeNumberText(request.max_frames, JSON_SEQUENCE_MAX)},"max_bytes":${wholeNumberText(request.max_bytes, JSON_SEQUENCE_MAX)}}`;
  decodeRoleCatchupRequest(text);
  return text;
}

/** One gap of a role catch-up answer: a scalar gap `{kind, covered_seq}` of a covered sequence
 *  from 1 to `lastSeq`, or a retention descriptor's gap `{kind, from, through}`, its kind
 *  `retention` and 0 ≤ `from` < `through` ≤ `lastSeq`, each with its digest over the role mailbox
 *  and the stream identity. */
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

/**
 * Decodes an ordered role catch-up's answer to `request`, the pending request it answers. It
 * refuses an answer naming another request id, a `last_seq` below the requested position, a gap
 * above `last_seq`, and a gap that is not one of `readRoleGap`'s forms. Each gap decodes as a gap
 * of its kind: a gap at or below the requested position is gap evidence like any other, and a
 * retention descriptor's gap is the range form with the range digest `gapRangeDigest` computes,
 * never a scalar gap.
 */
export function decodeRoleCatchupAnswer(
  body: string | Uint8Array,
  request: RoleCatchupRequest
): RoleCatchupAnswer {
  const subject = roleMailboxSubject(request.project, request.role);
  const reader = RecordReader.parse(ROLE_CATCHUP_ANSWER, body).keys(ROLE_CATCHUP_ANSWER_FIELDS);
  reader.version(CATCHUP_FORM_VERSION);
  reader.matching("request", (id) => id === request.request, `the request's id ${request.request}`);
  const streamId = reader.streamIdentity("mailbox_stream_id");
  const lastSeq = BigInt(reader.integer("last_seq"));
  if (lastSeq < request.position) {
    reader.fail(`last_seq ${lastSeq} is below the requested position ${request.position}`);
  }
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
  return { request: request.request, mailbox_stream_id: streamId, last_seq: lastSeq, gaps };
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

/** Writes an ordered role catch-up's answer to `request`, fields in this order: `v`, `request`,
 *  `mailbox_stream_id`, `last_seq` and `gaps`, each gap `{kind, covered_seq}` or
 *  `{kind, from, through}` by its form and with no digest, the bytes
 *  `native.EncodeRoleCatchupAnswer` writes, refusing what `decodeRoleCatchupAnswer` refuses. */
export function encodeRoleCatchupAnswer(
  answer: RoleCatchupAnswer,
  request: RoleCatchupRequest
): string {
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(answer.request)},"mailbox_stream_id":${jsonText(answer.mailbox_stream_id)},"last_seq":${seqText(answer.last_seq)},"gaps":[${answer.gaps.map(roleGapText).join(",")}]}`;
  decodeRoleCatchupAnswer(text, request);
  return text;
}
