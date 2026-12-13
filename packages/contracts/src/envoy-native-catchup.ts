import { gapDigest, gapRangeDigest } from "./envoy-native-digest";
import {
  type FrameGap,
  isStreamId,
  JSON_SEQUENCE_MAX,
  type NativeFrame,
  ROLE_GAP_KINDS,
  storedReadPageBudgetBytes,
} from "./envoy-native-frames";
import { isNativeSessionId, roleMailboxSubject } from "./envoy-native-subjects";
import {
  isRandomId,
  isWholeNumber,
  RANDOM_ID_HEX_LENGTH,
  readNativeJson,
  wholeNumberText,
} from "./envoy-native-text";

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
 *   that can reach N, and the library then sends an inherited read;
 * - an inherited read sends the predecessors' copies in catch-up frames of its request, each frame
 *   naming the predecessor's context mailbox in `Nats-Subject` (`NativeFrame.mailbox_session` and
 *   `mailbox_context`), and its answer lists the predecessors the read covered, each with the last
 *   sequence it sent, and names the predecessor to go on from where the next entry would pass the
 *   stored-read page budget (`inheritedReadPageTake`), so a chain of any length is listed in pages.
 * The tail check's request and answer are the catch-up service's own types, which carry the first
 * two pieces; nothing here declares them.
 *
 * The ordered role catch-up is the read with which a role holder fills the gap before a role copy
 * whose predecessor is above its position: a request on `roleCatchupSubject`, catch-up frames of
 * that request in one chain, which `buildServiceFrame` makes, and an answer that names its last
 * frame's sequence and carries gap evidence, each gap as a gap with its gap digest.
 *
 * The requests and answers are JSON in the rules of the context records: one object with no white
 * space and its fields in the order each encoder writes them, `v` (CATCHUP_FORM_VERSION) first; a
 * request id as 32 lowercase hexadecimal characters, 128 random bits; and each sequence a whole
 * number in decimal from 0 to JSON_SEQUENCE_MAX. Each decoder refuses, with an Error naming why,
 * text that `readNativeJson` refuses, a `v` other than CATCHUP_FORM_VERSION, a missing or unknown
 * field and a value of another form, and each encoder refuses what its decoder refuses, so no
 * writer sends a form a reader cannot read.
 */

/** The version every request and answer here carries in its `v`. */
export const CATCHUP_FORM_VERSION = 1;
/** The field of a heartbeat tail check's request and of an inherited-read request that holds the
 *  progress report (`encodeProgressReport`). */
export const PROGRESS_REPORT_FIELD = "progress" as const;
/** The field of a heartbeat tail check's answer that says whether any predecessor holds a copy that
 *  can reach N (`encodePredecessorMail`). */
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
}

/** An ordered role catch-up's answer. */
export interface RoleCatchupAnswer {
  readonly request: string;
  /** The identity of the mailbox stream the service read, which each gap digest hashes. */
  readonly mailbox_stream_id: string;
  /** The sequence of the read's last frame, or the requested position where it sent none. */
  readonly last_seq: bigint;
  /** The read's gap evidence, at or below the requested position included, each a gap of
   *  ROLE_GAP_KINDS with its gap digest and no field a reader could take for a handled message: a
   *  scalar gap names its covered sequence, and a retention descriptor's gap its interval (`from`,
   *  `through`] and its range digest. An encoder writes no digest; the decoder computes each. */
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
const ROLE_CATCHUP_REQUEST_FIELDS = ["v", "request", "project", "role", "position"] as const;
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

function parse(what: string, text: string): unknown {
  try {
    return readNativeJson(text);
  } catch (error) {
    return refuse(what, `not JSON: ${(error as Error).message}`);
  }
}

/** `value` as an object holding exactly the fields `names`. */
function objectOf<K extends string>(
  what: string,
  value: unknown,
  names: readonly K[]
): Record<K, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    refuse(what, "not a JSON object");
  }
  const fields = value as Record<string, unknown>;
  for (const key of Object.keys(fields)) {
    if (!(names as readonly string[]).includes(key)) refuse(what, `unknown field ${key}`);
  }
  for (const key of names) {
    if (!(key in fields)) refuse(what, `missing field ${key}`);
  }
  return fields as Record<K, unknown>;
}

/** The fields `names` of the one JSON object `text` holds, with `v` at CATCHUP_FORM_VERSION. */
function readForm<K extends string>(
  what: string,
  text: string,
  names: readonly K[]
): Record<K, unknown> {
  const fields = objectOf(what, parse(what, text), names);
  const version = (fields as Record<string, unknown>)["v"];
  if (version !== CATCHUP_FORM_VERSION) refuse(what, `unknown version ${String(version)}`);
  return fields;
}

/** A sequence field: a whole number from `least` to JSON_SEQUENCE_MAX. */
function seqField(what: string, key: string, value: unknown, least = 0n): bigint {
  if (!isWholeNumber(value, JSON_SEQUENCE_MAX) || BigInt(value) < least) {
    refuse(what, `${key} is not a whole number from ${least} to ${JSON_SEQUENCE_MAX}`);
  }
  return BigInt(value);
}

function requestField(what: string, value: unknown): string {
  if (typeof value !== "string" || !isRandomId(value)) {
    refuse(what, "request is not 32 lowercase hexadecimal characters");
  }
  return value;
}

function sessionField(what: string, key: string, value: unknown): string {
  if (typeof value !== "string" || !isNativeSessionId(value)) {
    refuse(what, `${key} is not a session id of the native path`);
  }
  return value;
}

function textField(what: string, key: string, value: unknown): string {
  if (typeof value !== "string") refuse(what, `${key} is not a string`);
  return value;
}

/** A sequence as a form writes it, refused past JSON_SEQUENCE_MAX. */
function seqText(value: bigint): string {
  return wholeNumberText(value, JSON_SEQUENCE_MAX);
}

/** A string as a form writes it, as ECMAScript's JSON.stringify writes it. */
function jsonText(value: string): string {
  return JSON.stringify(value);
}

/** The entries `value` lists, each `{session, last_seq}` with `last_seq` at least `least`, no
 *  predecessor named twice. */
function readEntries(what: string, value: unknown, least: bigint): PredecessorSeq[] {
  if (!Array.isArray(value)) refuse(what, "not a JSON list");
  const seen = new Set<string>();
  return value.map((item: unknown, i) => {
    const entry = `${what} entry ${i}`;
    const fields = objectOf(entry, item, ENTRY_FIELDS);
    const session = sessionField(entry, "session", fields.session);
    const lastSeq = seqField(entry, "last_seq", fields.last_seq, least);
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
export function decodeProgressReport(text: string): ProgressReport {
  return readEntries(PROGRESS_REPORT, parse(PROGRESS_REPORT, text), 1n);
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
export function decodePredecessorMail(text: string): PredecessorMail {
  const value = parse(PREDECESSOR_MAIL, text);
  if (typeof value !== "boolean") refuse(PREDECESSOR_MAIL, "not true or false");
  return value;
}

/** Writes the tail check's predecessor answer, `true` or `false`. */
export function encodePredecessorMail(held: PredecessorMail): string {
  return held ? "true" : "false";
}

/** Decodes an inherited-read request: its request id, its progress report (`decodeProgressReport`)
 *  and the predecessor it goes on from, null for a read from the start of N's chain. */
export function decodeInheritedReadRequest(text: string): InheritedReadRequest {
  const fields = readForm(INHERITED_READ_REQUEST, text, INHERITED_READ_REQUEST_FIELDS);
  return {
    request: requestField(INHERITED_READ_REQUEST, fields.request),
    progress: readEntries(
      `${INHERITED_READ_REQUEST} ${PROGRESS_REPORT_FIELD}`,
      fields.progress,
      1n
    ),
    from: fields.from === null ? null : sessionField(INHERITED_READ_REQUEST, "from", fields.from),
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
export function decodeInheritedReadAnswer(text: string): InheritedReadAnswer {
  const fields = readForm(INHERITED_READ_ANSWER, text, INHERITED_READ_ANSWER_FIELDS);
  const request = requestField(INHERITED_READ_ANSWER, fields.request);
  const covered = readEntries(`${INHERITED_READ_ANSWER} covered`, fields.covered, 0n);
  if (fields.next === null) return { request, covered, next: null };
  const next = sessionField(INHERITED_READ_ANSWER, "next", fields.next);
  if (covered.length === 0) refuse(INHERITED_READ_ANSWER, "next beside no covered predecessor");
  if (covered.some((entry) => entry.session === next)) {
    refuse(INHERITED_READ_ANSWER, `next ${next} is a covered predecessor`);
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

/** An answer's bytes beside its entries, the commas between them and its `next`'s value. */
const ANSWER_FIXED_BYTES =
  `{"v":${CATCHUP_FORM_VERSION},"request":"","covered":[],"next":}`.length + RANDOM_ID_HEX_LENGTH;

/**
 * The number of predecessor entries one answer takes, in chain order. It counts their exact
 * encoded bytes, including the continuation, against `storedReadPageBudgetBytes(sourceLimit)`.
 * The first entry that would exceed that budget belongs to the next page.
 */
export function inheritedReadPageTake(
  predecessors: readonly PredecessorSeq[],
  sourceLimit: number
): number {
  const budget = storedReadPageBudgetBytes(sourceLimit);
  const seen = new Set<string>();
  for (const entry of predecessors) {
    sessionField(INHERITED_READ_PAGE, "session", entry.session);
    seqText(entry.last_seq);
    if (seen.has(entry.session)) refuse(INHERITED_READ_PAGE, "a predecessor is named twice");
    seen.add(entry.session);
  }
  let used = ANSWER_FIXED_BYTES;
  let taken = 0;
  for (const entry of predecessors) {
    const bytes =
      `{"session":"","last_seq":}`.length +
      entry.session.length +
      entry.last_seq.toString().length +
      (taken === 0 ? 0 : 1);
    const nextEntry = predecessors[taken + 1];
    const next = nextEntry === undefined ? "null".length : nextEntry.session.length + 2;
    if (used + bytes + next > budget) break;
    used += bytes;
    taken++;
  }
  return taken;
}

/** Builds one inherited-read answer within R5's stored-read page budget. The next request starts
 *  at `next`, which is not among this answer's covered predecessors. */
export function buildInheritedReadAnswer(
  request: string,
  predecessors: readonly PredecessorSeq[],
  sourceLimit: number
): InheritedReadAnswer {
  requestField(INHERITED_READ_ANSWER, request);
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
 *  nor NO_PROJECT, and a role that is not one subject token, as `roleMailboxSubject` does. */
export function decodeRoleCatchupRequest(text: string): RoleCatchupRequest {
  const fields = readForm(ROLE_CATCHUP_REQUEST, text, ROLE_CATCHUP_REQUEST_FIELDS);
  const request = requestField(ROLE_CATCHUP_REQUEST, fields.request);
  const project = textField(ROLE_CATCHUP_REQUEST, "project", fields.project);
  const role = textField(ROLE_CATCHUP_REQUEST, "role", fields.role);
  try {
    roleMailboxSubject(project, role);
  } catch (error) {
    refuse(ROLE_CATCHUP_REQUEST, `names no role mailbox: ${(error as Error).message}`);
  }
  return {
    request,
    project,
    role,
    position: seqField(ROLE_CATCHUP_REQUEST, "position", fields.position),
  };
}

/** Writes an ordered role catch-up request, fields in this order: `v`, `request`, `project`, `role`
 *  and `position`, the bytes `native.EncodeRoleCatchupRequest` writes, refusing what
 *  `decodeRoleCatchupRequest` refuses. It goes on `roleCatchupSubject` of the context that sends
 *  it. */
export function encodeRoleCatchupRequest(request: RoleCatchupRequest): string {
  const text = `{"v":${CATCHUP_FORM_VERSION},"request":${jsonText(request.request)},"project":${jsonText(request.project)},"role":${jsonText(request.role)},"position":${seqText(request.position)}}`;
  decodeRoleCatchupRequest(text);
  return text;
}

/** One gap of a role catch-up answer: a scalar gap `{kind, covered_seq}` of a covered sequence of
 *  at least 1, or a retention descriptor's gap `{kind, from, through}`, its kind `retention` and
 *  0 ≤ `from` < `through`, each with its digest over the role mailbox and the stream identity. */
function readRoleGap(what: string, value: unknown, subject: string, streamId: string): FrameGap {
  const kindOf = (fields: { kind: unknown }) => {
    if (!(ROLE_GAP_KINDS as readonly unknown[]).includes(fields.kind)) {
      refuse(what, `kind ${JSON.stringify(fields.kind)} is none of ${ROLE_GAP_KINDS.join(", ")}`);
    }
    return fields.kind as (typeof ROLE_GAP_KINDS)[number];
  };
  const isRange =
    typeof value === "object" && value !== null && ("from" in value || "through" in value);
  if (!isRange) {
    const fields = objectOf(what, value, SCALAR_GAP_FIELDS);
    const kind = kindOf(fields);
    const covered = seqField(what, "covered_seq", fields.covered_seq, 1n);
    return {
      kind,
      form: "scalar",
      covered_seq: covered,
      digest: gapDigest(subject, streamId, covered),
    };
  }
  const fields = objectOf(what, value, RANGE_GAP_FIELDS);
  const kind = kindOf(fields);
  if (kind !== "retention") refuse(what, `a ${kind} gap has no range form`);
  const from = seqField(what, "from", fields.from);
  const through = seqField(what, "through", fields.through);
  if (from >= through) refuse(what, `the interval (${from}, ${through}] is empty`);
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
 * refuses an answer naming another request id, a `last_seq` below the requested position, and a
 * gap that is not one of `readRoleGap`'s forms. Each gap decodes as a gap of its kind: a gap at or
 * below the requested position is gap evidence like any other, and a retention descriptor's gap
 * is the range form with the range digest `gapRangeDigest` computes, never a scalar gap.
 */
export function decodeRoleCatchupAnswer(
  text: string,
  request: RoleCatchupRequest
): RoleCatchupAnswer {
  const subject = roleMailboxSubject(request.project, request.role);
  const fields = readForm(ROLE_CATCHUP_ANSWER, text, ROLE_CATCHUP_ANSWER_FIELDS);
  if (fields.request !== request.request) {
    refuse(ROLE_CATCHUP_ANSWER, `request ${JSON.stringify(fields.request)} is not the request's`);
  }
  if (typeof fields.mailbox_stream_id !== "string" || !isStreamId(fields.mailbox_stream_id)) {
    refuse(ROLE_CATCHUP_ANSWER, "mailbox_stream_id is no stream identity");
  }
  const streamId = fields.mailbox_stream_id;
  const lastSeq = seqField(ROLE_CATCHUP_ANSWER, "last_seq", fields.last_seq, request.position);
  if (!Array.isArray(fields.gaps)) refuse(ROLE_CATCHUP_ANSWER, "gaps is not a JSON list");
  const gaps = fields.gaps.map((gap: unknown, i) =>
    readRoleGap(`${ROLE_CATCHUP_ANSWER} gap ${i}`, gap, subject, streamId)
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
