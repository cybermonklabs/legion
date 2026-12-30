import {
  isOriginProject,
  isOriginSubject,
  JSON_SEQUENCE_MAX,
  NATS_SEQUENCE_HEADER,
  type NativeHeaders,
  parseSequence,
} from "./envoy-native-frames";
import { RecordReader, requestId } from "./envoy-native-record-reader";
import {
  answerText,
  count,
  type Field,
  gapsFull,
  hexId,
  isWord,
  list,
  mailboxes,
  mapText,
  milliseconds,
  present,
  readAnswer,
  readSessionMailPageGap,
  SESSION_MAX_MAILBOXES,
  type SessionCallAnswer,
  type SessionGapId,
  type SessionMailPageGap,
  sessionMailPageGapText,
  storeId,
  word,
} from "./envoy-native-session-call";
import { AGENT_INPUT_REFUSED } from "./envoy-native-subjects";
import {
  checked,
  DIGEST_HEX_LENGTH,
  isDigestHex,
  number,
  objectText,
  quoted,
} from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

export {
  SESSION_CALL_REFUSALS,
  SESSION_MAIL_GAP_KINDS,
  SESSION_MAX_MAILBOXES,
  SESSION_STORE_ID_MAX_BYTES,
  SESSION_STORE_ID_PATTERN,
  SESSION_WORD_PATTERN,
  type SessionCallAnswer,
  type SessionCallRefusal,
  type SessionGapId,
  type SessionMailPageGap,
} from "./envoy-native-session-call";

export const SESSION_CALL_VERBS = ["mail", "receipt", "refuse"] as const;
export type SessionCallVerb = (typeof SESSION_CALL_VERBS)[number];
export const SESSION_MAIL_COPY_KINDS = ["message", "too_large", "project_removed"] as const;
export const SESSION_LIVE_GAP = "gap";
export const SESSION_LIVE_HEADERS = {
  mailbox_id: "Envoy-Mailbox-Id",
  before: "Envoy-Mailbox-Before",
  log_id: "Envoy-Log-Id",
  log_seq: "Envoy-Log-Seq",
  list_seq: "Envoy-List-Seq",
  message_id: "Envoy-Message-Id",
  kind: "Envoy-Kind",
} as const;
export const SESSION_HANDLED_ELSEWHERE = ["no", "yes", "maybe"] as const;
export type SessionHandledElsewhere = (typeof SESSION_HANDLED_ELSEWHERE)[number];
export const SESSION_REFUSE_STATUSES = ["refused", "not_here"] as const;
export type SessionRefuseStatus = (typeof SESSION_REFUSE_STATUSES)[number];
export const SESSION_REFUSE_NEWER_FORMAT = "newer_format";
export const REFUSE_KINDS = [
  SESSION_REFUSE_NEWER_FORMAT,
  "unreadable",
  AGENT_INPUT_REFUSED,
  "host_refused",
] as const;
export const SESSION_MAIL_PAGE_MAX_COPIES = 100;
export const SESSION_MAIL_PAGE_MAX_GAPS = 32;
export const SESSION_MAIL_PAGE_MAX_GIVEN_AGAIN = 16;
export interface SessionPlace {
  readonly seq: bigint;
  readonly log_id: string;
  readonly log_seq: bigint;
}

export interface SessionMailRequest {
  readonly request_id: string;
  readonly mailbox_id?: string;
  readonly after: ReadonlyMap<string, bigint>;
  readonly reach?: bigint;
}

export interface SessionCopyId {
  readonly session: string;
  readonly seq: bigint;
  readonly log_id: string;
  readonly log_seq: bigint;
  readonly message_id: string;
}

export interface SessionCopyName extends SessionCopyId {
  readonly before: bigint;
  readonly list_seq: bigint;
}

export interface SessionMessageCopy extends SessionCopyName {
  readonly kind: "message" | "too_large";
  readonly handled_elsewhere?: SessionHandledElsewhere;
  readonly first_at: number;
  readonly publication_digest: string;
  readonly publisher: string;
  readonly mention_dedupe_keys: ReadonlyMap<string, string>;
  readonly origin_subject: string;
  readonly origin_project: string;
  readonly body: string;
}

export interface SessionProjectRemoved extends SessionCopyName {
  readonly kind: "project_removed";
  readonly handled_elsewhere?: SessionHandledElsewhere;
  readonly first_at: number;
  readonly origin_project: string;
}

export interface SessionNewerCopy extends SessionCopyName {
  readonly kind: typeof SESSION_REFUSE_NEWER_FORMAT;
  readonly word: string;
}

export interface SessionUnreadableCopy extends SessionCopyId {
  readonly before?: bigint;
  readonly list_seq?: bigint;
  readonly kind: "unreadable";
  readonly word?: string;
  readonly fault: string;
}

export type SessionMailCopy =
  | SessionMessageCopy
  | SessionProjectRemoved
  | SessionNewerCopy
  | SessionUnreadableCopy;

export interface SessionGivenId {
  readonly given_at: number;
  readonly session: string;
  readonly seq: bigint;
}

export type SessionGivenCopy = SessionMailCopy & SessionGivenId;

export interface SessionLiveGap {
  readonly kind: typeof SESSION_LIVE_GAP;
  readonly seq: bigint;
}

export type SessionSentCopy =
  | Omit<SessionMessageCopy, "seq" | "handled_elsewhere">
  | Omit<SessionProjectRemoved, "seq" | "handled_elsewhere">;

export interface SessionLiveCopy {
  readonly mailbox_id: string;
  readonly copy: SessionMailCopy | SessionLiveGap;
}

export interface SessionHandled {
  readonly log_id: string;
  readonly log_seq: bigint;
  readonly message_id: string;
}

export interface SessionMailPage {
  readonly mailbox_id: string;
  readonly log_id: string;
  readonly through: ReadonlyMap<string, SessionPlace>;
  readonly more_mailboxes?: bigint;
  readonly more: boolean;
  readonly retry_after_ms?: number;
  readonly gaps_full?: true;
  readonly gaps: readonly SessionMailPageGap[];
  readonly given_again: readonly SessionGivenCopy[];
  readonly host_handled?: SessionHandled;
  readonly copies: readonly SessionMailCopy[];
}

export interface SessionReceiptRequest {
  readonly request_id: string;
  readonly mailbox_id: string;
  readonly log_id: string;
  readonly places: ReadonlyMap<string, SessionPlace>;
  readonly handled: SessionHandled | null;
  readonly gaps: readonly SessionGapId[];
  readonly given_again: readonly SessionGivenId[];
}

export interface SessionPlaces {
  readonly mailbox_id: string;
  readonly log_id: string;
  readonly places: ReadonlyMap<string, SessionPlace>;
}

export interface SessionRefuseReason {
  readonly kind: string;
  readonly case?: string;
  readonly format?: number;
}

export interface SessionRefuseRequest {
  readonly request_id: string;
  readonly mailbox_id: string;
  readonly session: string;
  readonly seq: bigint;
  readonly reason: SessionRefuseReason;
}

const DIGEST = `${DIGEST_HEX_LENGTH} lowercase hexadecimal characters`;
function messageId(reader: RecordReader): string {
  return reader.matching("message_id", isDigestHex, DIGEST);
}

function ownLogId(reader: RecordReader, logId: string): string {
  return reader.has("log_id") ? storeId(reader, "log_id") : logId;
}

function logIdText(own: string, logId: string): Field[] {
  return own === logId ? [] : [["log_id", quoted(own)]];
}

function readPlace(reader: RecordReader, logId: string): SessionPlace {
  const place = {
    seq: count(reader, "seq", 0),
    log_id: ownLogId(reader, logId),
    log_seq: count(reader, "log_seq", 0),
  };
  if (place.seq === 0n && place.log_seq !== 0n) reader.fail("log_seq beside a seq of 0");
  return place;
}

function readPlaces(
  reader: RecordReader,
  key: string,
  logId: string
): ReadonlyMap<string, SessionPlace> {
  return mailboxes(reader, key, (members, session) => readPlace(members.object(session), logId));
}

function placesText(places: ReadonlyMap<string, SessionPlace>, logId: string): string {
  return mapText(places, (place) =>
    objectText([
      ["seq", number(place.seq)],
      ...logIdText(place.log_id, logId),
      ["log_seq", number(place.log_seq)],
    ])
  );
}

function readHandled(
  reader: RecordReader,
  key: "handled" | "host_handled",
  logId: string
): SessionHandled {
  const handled = reader.object(key);
  return {
    log_id: ownLogId(handled, logId),
    log_seq: count(handled, "log_seq"),
    message_id: messageId(handled),
  };
}

function handledText(handled: SessionHandled, logId: string): string {
  return objectText([
    ...logIdText(handled.log_id, logId),
    ["log_seq", number(handled.log_seq)],
    ["message_id", quoted(handled.message_id)],
  ]);
}

function readGaps<T>(reader: RecordReader, read: (gap: RecordReader) => T): readonly T[] {
  return reader
    .array("gaps")
    .map((value, i) => read(RecordReader.of(`${reader.what} gap ${i}`, value)));
}

function receiptGapText(gap: SessionGapId): string {
  return objectText([
    ["session", quoted(gap.session)],
    ["gap_id", quoted(gap.gap_id)],
  ]);
}

export function decodeSessionMailRequest(body: string | Uint8Array): SessionMailRequest {
  const reader = RecordReader.parse("session mail request", body);
  const request_id = requestId(reader);
  const after = mailboxes(reader, "after", (members, session) => count(members, session, 0));
  const reach = reader.has("reach") ? count(reader, "reach", 0) : 0n;
  return {
    request_id,
    ...(after.size > 0 || reach > 0n ? { mailbox_id: storeId(reader, "mailbox_id") } : {}),
    after,
    ...(reach > 0n ? { reach } : {}),
  };
}

export function encodeSessionMailRequest(request: SessionMailRequest): string {
  const { mailbox_id: mailbox, after } = request;
  const reach = request.reach === 0n ? undefined : request.reach;
  const text = objectText([
    ["request_id", quoted(request.request_id)],
    ...(after.size > 0 || reach !== undefined ? present("mailbox_id", mailbox, quoted) : []),
    ["after", mapText(after, number)],
    ...present("reach", reach, number),
  ]);
  return checked(text, decodeSessionMailRequest);
}

function readCopyId(reader: RecordReader, logId: string): SessionCopyId {
  return {
    session: reader.session("session"),
    seq: count(reader, "seq"),
    log_id: ownLogId(reader, logId),
    log_seq: count(reader, "log_seq"),
    message_id: messageId(reader),
  };
}

function readCopyName(reader: RecordReader, id: SessionCopyId): SessionCopyName {
  return { ...id, before: count(reader, "before", 0), list_seq: count(reader, "list_seq") };
}

function orUnreadable(
  name: (SessionCopyId | SessionCopyName) & { readonly word?: string },
  read: () => SessionMailCopy
): SessionMailCopy {
  try {
    return read();
  } catch (error) {
    return { ...name, kind: "unreadable", fault: (error as Error).message };
  }
}

function readCopy(reader: RecordReader, logId: string): SessionMailCopy {
  const id = readCopyId(reader, logId);
  const kind = reader.value("kind");
  const known = isWord(kind) ? { word: kind } : {};
  return orUnreadable({ ...id, ...known }, () => {
    const name = readCopyName(reader, id);
    return orUnreadable({ ...name, ...known }, () =>
      readContent(name, word(reader, "kind"), () => reader, "page")
    );
  });
}

function readHandledElsewhere(reader: RecordReader): SessionHandledElsewhere {
  const elsewhere = word(reader, "handled_elsewhere");
  return SESSION_HANDLED_ELSEWHERE.find((known) => known === elsewhere) ?? "maybe";
}

function readContent(
  name: SessionCopyName,
  kind: string,
  content: () => RecordReader,
  from: "page" | "live"
): SessionMailCopy {
  if (kind !== "message" && kind !== "too_large" && kind !== "project_removed") {
    return { ...name, kind: SESSION_REFUSE_NEWER_FORMAT, word: kind };
  }
  const reader = content();
  const common = {
    ...(from === "page" ? { handled_elsewhere: readHandledElsewhere(reader) } : {}),
    first_at: milliseconds(reader, "first_at"),
  };
  if (kind === "project_removed") {
    const project = (value: string) => value !== "" && isOriginProject(value);
    return {
      ...name,
      kind,
      ...common,
      origin_project: reader.matching("origin_project", project, "a project key"),
    };
  }
  const mentions = reader.object("mention_dedupe_keys");
  return {
    ...name,
    kind,
    ...common,
    publication_digest: reader.matching("publication_digest", isDigestHex, DIGEST),
    publisher: reader.text("publisher", SUBJECT_MAX_BYTES, true),
    mention_dedupe_keys: new Map(mentions.names().map((key) => [key, mentions.string(key)])),
    origin_subject: reader.matching("origin_subject", isOriginSubject, "a subject"),
    origin_project: reader.matching("origin_project", isOriginProject, "a project key or empty"),
    body: reader.string("body"),
  };
}

type WholeCopy = SessionMessageCopy | SessionProjectRemoved;

function isWhole(copy: SessionMailCopy): copy is WholeCopy {
  return copy.kind !== SESSION_REFUSE_NEWER_FORMAT && copy.kind !== "unreadable";
}

function whole(copy: SessionMailCopy): WholeCopy {
  if (copy.kind === SESSION_REFUSE_NEWER_FORMAT) {
    throw new Error(`a copy of the kind ${quoted(copy.word)}, which this release does not know`);
  }
  if (copy.kind === "unreadable") {
    throw new Error(`a copy that could not be read: ${copy.fault}`);
  }
  return copy;
}

function contentText(copy: WholeCopy | SessionSentCopy): Field[] {
  const message = copy.kind === "project_removed" ? undefined : copy;
  return [
    ["first_at", number(copy.first_at)],
    ...(message === undefined
      ? []
      : ([
          ["publication_digest", quoted(message.publication_digest)],
          ["publisher", quoted(message.publisher)],
          ["mention_dedupe_keys", mapText(message.mention_dedupe_keys, quoted)],
          ["origin_subject", quoted(message.origin_subject)],
        ] as const)),
    ["origin_project", quoted(copy.origin_project)],
    ...(message === undefined ? [] : ([["body", quoted(message.body)]] as const)),
  ];
}

function copyTexts(copy: SessionMailCopy, logId: string): Field[] {
  return [
    ["session", quoted(copy.session)],
    ["seq", number(copy.seq)],
    ...present("before", copy.before, number),
    ...logIdText(copy.log_id, logId),
    ["log_seq", number(copy.log_seq)],
    ...present("list_seq", copy.list_seq, number),
    ["message_id", quoted(copy.message_id)],
    ...present("kind", isWhole(copy) ? copy.kind : copy.word, quoted),
    ...(isWhole(copy)
      ? [...present("handled_elsewhere", copy.handled_elsewhere, quoted), ...contentText(copy)]
      : []),
  ];
}

function atMost(reader: RecordReader, most: number, what: string, items: number): void {
  if (items > most) reader.fail(`${items} ${what}, more than ${most}`);
}

function readCopies(
  reader: RecordReader,
  through: ReadonlyMap<string, SessionPlace>,
  logId: string
): readonly SessionMailCopy[] {
  const values = reader.array("copies");
  atMost(reader, SESSION_MAIL_PAGE_MAX_COPIES, "copies", values.length);
  const last = new Map<string, bigint>();
  return values.map((value, i) => {
    const copy = readCopy(RecordReader.of(`${reader.what} copy ${i}`, value), logId);
    if (copy.seq <= (last.get(copy.session) ?? 0n)) {
      reader.fail(`copy ${i} does not follow the copy before it`);
    }
    if (copy.seq > (through.get(copy.session)?.seq ?? 0n)) {
      reader.fail(`copy ${i} lies behind the end of the page`);
    }
    last.set(copy.session, copy.seq);
    return copy;
  });
}

function readPage(reader: RecordReader): SessionMailPage {
  const log_id = storeId(reader, "log_id");
  const through = readPlaces(reader, "through", log_id);
  atMost(reader, SESSION_MAX_MAILBOXES, "mailboxes", through.size);
  const more = reader.boolean("more");
  const waits = reader.has("retry_after_ms");
  if (more && waits) reader.fail("retry_after_ms beside more");
  if (through.size === 0 && !more && !waits) {
    reader.fail("the page names no mailbox, and neither more nor a wait");
  }
  const gaps = readGaps(reader, readSessionMailPageGap);
  atMost(reader, SESSION_MAIL_PAGE_MAX_GAPS, "gaps", gaps.length);
  const again = reader.array("given_again");
  atMost(reader, SESSION_MAIL_PAGE_MAX_GIVEN_AGAIN, "copies given again", again.length);
  return {
    mailbox_id: storeId(reader, "mailbox_id"),
    log_id,
    through,
    ...(reader.has("more_mailboxes") ? { more_mailboxes: count(reader, "more_mailboxes") } : {}),
    more,
    ...(waits ? { retry_after_ms: milliseconds(reader, "retry_after_ms") } : {}),
    ...gapsFull(reader),
    gaps,
    given_again: again.map((value, i) => {
      const copy = RecordReader.of(`${reader.what} copy ${i} given again`, value);
      return { given_at: milliseconds(copy, "given_at"), ...readCopy(copy, log_id) };
    }),
    ...(reader.has("host_handled")
      ? { host_handled: readHandled(reader, "host_handled", log_id) }
      : {}),
    copies: readCopies(reader, through, log_id),
  };
}

function pageText(page: SessionMailPage): string {
  const given = page.given_again.map((copy) =>
    objectText([["given_at", number(copy.given_at)], ...copyTexts(copy, page.log_id)])
  );
  return objectText([
    ["mailbox_id", quoted(page.mailbox_id)],
    ["log_id", quoted(page.log_id)],
    ["through", placesText(page.through, page.log_id)],
    ...present("more_mailboxes", page.more_mailboxes, number),
    ["more", String(page.more)],
    ...present("retry_after_ms", page.retry_after_ms, number),
    ...present("gaps_full", page.gaps_full, String),
    ["gaps", list(page.gaps.map(sessionMailPageGapText))],
    ["given_again", list(given)],
    ...present("host_handled", page.host_handled, (handled) => handledText(handled, page.log_id)),
    ["copies", list(page.copies.map((copy) => objectText(copyTexts(copy, page.log_id))))],
  ]);
}

export function decodeSessionMailAnswer(
  body: string | Uint8Array
): SessionCallAnswer<SessionMailPage> {
  return readAnswer("session mail answer", body, readPage);
}

export function encodeSessionMailAnswer(answer: SessionCallAnswer<SessionMailPage>): string {
  return checked(answerText(answer, pageText), (text) => {
    const read = decodeSessionMailAnswer(text);
    if (!("result" in answer) || !("result" in read)) return;
    const copies = [...read.result.given_again, ...read.result.copies];
    [...answer.result.given_again, ...answer.result.copies].forEach((given, i) => {
      const copy = copies[i];
      if (copy === undefined || given.kind === "unreadable") return;
      if (isWhole(given) || copy.kind === "unreadable") whole(copy);
    });
  });
}

export function decodeSessionLiveCopy(
  session: string,
  headers: NativeHeaders,
  body: string | Uint8Array
): SessionLiveCopy {
  const what = "live copy";
  const fail = (reason: string): never => {
    throw new Error(`${what}: ${reason}`);
  };
  const header = (name: string): string => {
    const values = headers.filter(([other]) => other === name);
    if (values.length !== 1) fail(`${name} stands ${values.length} times`);
    return values[0]?.[1] ?? "";
  };
  const sequence = (name: string): number => {
    const seq = parseSequence(header(name));
    return seq === undefined ? fail(`${name} is not a decimal number`) : Number(seq);
  };
  const names = SESSION_LIVE_HEADERS;
  const numbered = RecordReader.of(what, {
    seq: sequence(NATS_SEQUENCE_HEADER),
    mailbox_id: header(names.mailbox_id),
  });
  const mailbox_id = storeId(numbered, "mailbox_id");
  const kinds = headers.filter(([other]) => other === names.kind);
  const kind = kinds.length === 1 ? kinds[0]?.[1] : undefined;
  if (kind === SESSION_LIVE_GAP) return { mailbox_id, copy: { kind, seq: count(numbered, "seq") } };
  const id = readCopyId(
    RecordReader.of(what, {
      session,
      seq: numbered.value("seq"),
      log_id: header(names.log_id),
      log_seq: sequence(names.log_seq),
      message_id: header(names.message_id),
    }),
    ""
  );
  const known = isWord(kind) ? { word: kind } : {};
  const copy = orUnreadable({ ...id, ...known }, () => {
    const rest = RecordReader.of(what, {
      before: sequence(names.before),
      list_seq: sequence(names.list_seq),
    });
    const name = readCopyName(rest, id);
    const content = () => RecordReader.parse(`${what} ${name.seq}`, body);
    return orUnreadable({ ...name, ...known }, () =>
      readContent(
        name,
        word(RecordReader.of(what, { kind: header(names.kind) }), "kind"),
        content,
        "live"
      )
    );
  });
  return { mailbox_id, copy };
}

export function encodeSessionLiveCopy(
  mailbox_id: string,
  copy: SessionSentCopy
): { readonly headers: NativeHeaders; readonly body: string } {
  if ("handled_elsewhere" in copy) throw new Error("handled_elsewhere in a live copy");
  const names = SESSION_LIVE_HEADERS;
  const headers: NativeHeaders = [
    [names.mailbox_id, mailbox_id],
    [names.before, number(copy.before)],
    [names.log_id, copy.log_id],
    [names.log_seq, number(copy.log_seq)],
    [names.list_seq, number(copy.list_seq)],
    [names.message_id, copy.message_id],
    [names.kind, copy.kind],
  ];
  const body = objectText(contentText(copy));
  const stored: NativeHeaders = [...headers, [NATS_SEQUENCE_HEADER, number(copy.before + 1n)]];
  const read = decodeSessionLiveCopy(copy.session, stored, body).copy;
  if (read.kind === SESSION_LIVE_GAP) throw new Error("a gap is no copy of the mail");
  whole(read);
  return { headers, body };
}

export function decodeSessionReceiptRequest(body: string | Uint8Array): SessionReceiptRequest {
  const reader = RecordReader.parse("session receipt request", body);
  const request_id = requestId(reader);
  const log_id = storeId(reader, "log_id");
  return {
    request_id,
    mailbox_id: storeId(reader, "mailbox_id"),
    log_id,
    places: readPlaces(reader, "places", log_id),
    handled: reader.isNull("handled") ? null : readHandled(reader, "handled", log_id),
    gaps: readGaps(reader, (gap) => ({
      session: gap.session("session"),
      gap_id: hexId(gap, "gap_id"),
    })),
    given_again: reader.array("given_again").map((value, i) => {
      const copy = RecordReader.of(`${reader.what} given_again ${i}`, value);
      return {
        given_at: milliseconds(copy, "given_at"),
        session: copy.session("session"),
        seq: count(copy, "seq"),
      };
    }),
  };
}

export function encodeSessionReceiptRequest(request: SessionReceiptRequest): string {
  const { handled, log_id: logId } = request;
  const text = objectText([
    ["request_id", quoted(request.request_id)],
    ["mailbox_id", quoted(request.mailbox_id)],
    ["log_id", quoted(logId)],
    ["places", placesText(request.places, logId)],
    ["handled", handled === null ? "null" : handledText(handled, logId)],
    ["gaps", list(request.gaps.map(receiptGapText))],
    [
      "given_again",
      list(
        request.given_again.map((copy) =>
          objectText([
            ["given_at", number(copy.given_at)],
            ["session", quoted(copy.session)],
            ["seq", number(copy.seq)],
          ])
        )
      ),
    ],
  ]);
  return checked(text, decodeSessionReceiptRequest);
}

export function decodeSessionReceiptAnswer(
  body: string | Uint8Array
): SessionCallAnswer<SessionPlaces> {
  return readAnswer("session receipt answer", body, (result) => {
    const log_id = storeId(result, "log_id");
    return {
      mailbox_id: storeId(result, "mailbox_id"),
      log_id,
      places: readPlaces(result, "places", log_id),
    };
  });
}

export function encodeSessionReceiptAnswer(answer: SessionCallAnswer<SessionPlaces>): string {
  const text = answerText(answer, (result) =>
    objectText([
      ["mailbox_id", quoted(result.mailbox_id)],
      ["log_id", quoted(result.log_id)],
      ["places", placesText(result.places, result.log_id)],
    ])
  );
  return checked(text, decodeSessionReceiptAnswer);
}

function readReason(reader: RecordReader): SessionRefuseReason {
  const kind = word(reader, "kind");
  switch (kind) {
    case AGENT_INPUT_REFUSED:
      return { kind, case: word(reader, "case") };
    case SESSION_REFUSE_NEWER_FORMAT:
      return reader.has("format")
        ? { kind, format: reader.integer("format", JSON_SEQUENCE_MAX, 1) }
        : { kind };
    default:
      return { kind };
  }
}

export function decodeSessionRefuseRequest(body: string | Uint8Array): SessionRefuseRequest {
  const reader = RecordReader.parse("session refusal request", body);
  return {
    request_id: requestId(reader),
    mailbox_id: storeId(reader, "mailbox_id"),
    session: reader.session("session"),
    seq: count(reader, "seq"),
    reason: readReason(reader.object("reason")),
  };
}

export function encodeSessionRefuseRequest(request: SessionRefuseRequest): string {
  const { kind, case: refusalCase, format } = request.reason;
  if (
    (refusalCase !== undefined && kind !== AGENT_INPUT_REFUSED) ||
    (format !== undefined && kind !== SESSION_REFUSE_NEWER_FORMAT)
  ) {
    throw new Error(`the reason ${quoted(kind)} has a field of another one`);
  }
  const text = objectText([
    ["request_id", quoted(request.request_id)],
    ["mailbox_id", quoted(request.mailbox_id)],
    ["session", quoted(request.session)],
    ["seq", number(request.seq)],
    [
      "reason",
      objectText([
        ["kind", quoted(kind)],
        ...present("case", refusalCase, quoted),
        ...present("format", format, number),
      ]),
    ],
  ]);
  return checked(text, decodeSessionRefuseRequest);
}

export function decodeSessionRefuseAnswer(
  body: string | Uint8Array
): SessionCallAnswer<{ readonly status: SessionRefuseStatus }> {
  return readAnswer("session refusal answer", body, (result) => {
    const status = word(result, "status");
    return { status: SESSION_REFUSE_STATUSES.find((known) => known === status) ?? "not_here" };
  });
}

export function encodeSessionRefuseAnswer(
  answer: SessionCallAnswer<{ readonly status: SessionRefuseStatus }>
): string {
  const text = answerText(answer, ({ status }) => objectText([["status", quoted(status)]]));
  return checked(text, decodeSessionRefuseAnswer);
}
