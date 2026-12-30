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
  isWord,
  list,
  mailboxes,
  mapText,
  milliseconds,
  present,
  readAnswer,
  type SessionCallAnswer,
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
  SESSION_STORE_ID_MAX_BYTES,
  SESSION_STORE_ID_PATTERN,
  SESSION_WORD_MAX_BYTES,
  SESSION_WORD_PATTERN,
  type SessionCallAnswer,
  type SessionCallRefusal,
} from "./envoy-native-session-call";

/**
 * The three calls by which a session reads its mail and says what it has handled, each on
 * `envoy.catchup.v1.<verb>.session.<session>.<context>` (`sessionServiceSubject`): one request and one answer,
 * each one JSON object. A live copy of the same mail has headers and a body. The Go twin is `session_mail.go`
 * of `packages/envoy/listenerwire/native`, and both run `fixtures/envoy-native/session-mail.json`.
 *
 * Every decoder passes over a field that it does not know, since the other side can be a later release.
 * Every encoder writes one text for one value, the members of a map in the order of their names' bytes,
 * and refuses a value that its decoder refuses.
 *
 * Three numbers count in different places. `seq`, `before`, `after`, `reach` and `last_lost` count the
 * copies of a mailbox and compare only under one `mailbox_id`. `log_seq` and `list_seq` count in the log
 * of all messages and compare only under one `log_id`. After a restore of that log a mailbox still holds
 * copies from the log before, so a place, a copy and the handled copy each have a `log_id`: the text has
 * it only where it is not the one of the whole page or receipt, and a decoder gives it always.
 */
export const SESSION_CALL_VERBS = ["mail", "receipt", "refuse"] as const;
export type SessionCallVerb = (typeof SESSION_CALL_VERBS)[number];
/** What a copy holds: a message, fan-out's word in place of a text that was too large, or the word that the
 * session may no longer see a project. */
export const SESSION_MAIL_COPY_KINDS = ["message", "too_large", "project_removed"] as const;
/** The kind of a live copy that stands for mail that may be missing. A page names such mail in `gaps`. */
export const SESSION_LIVE_GAP = "gap";
/** The headers of a live copy beside `Nats-Sequence`, which is its `seq`. */
export const SESSION_LIVE_HEADERS = {
  mailbox_id: "Envoy-Mailbox-Id",
  before: "Envoy-Mailbox-Before",
  log_id: "Envoy-Log-Id",
  log_seq: "Envoy-Log-Seq",
  list_seq: "Envoy-List-Seq",
  message_id: "Envoy-Message-Id",
  kind: "Envoy-Kind",
} as const;
/**
 * What a gap tells: that mail may be `lost`, that a replaced session `went_back` to its old path and gets its
 * mail itself, or that mail `went_to` another session. A session shows and confirms a gap of a later release's
 * kind like `lost`.
 */
export const SESSION_MAIL_GAP_KINDS = ["lost", "went_back", "went_to"] as const;
/** Whether another session has handled a copy already. Another word is read as `maybe`. */
export const SESSION_HANDLED_ELSEWHERE = ["no", "yes", "maybe"] as const;
export type SessionHandledElsewhere = (typeof SESSION_HANDLED_ELSEWHERE)[number];
/** What became of a refusal. Another word is read as `not_here`. */
export const SESSION_REFUSE_STATUSES = ["refused", "not_here"] as const;
export type SessionRefuseStatus = (typeof SESSION_REFUSE_STATUSES)[number];
/** The kind of a refusal by a library that is older than the copy. */
export const SESSION_REFUSE_NEWER_FORMAT = "newer_format";
/**
 * Why a session can never take a copy, and with all but the first word why the holder of a role cannot. A
 * service stores another word as it stands, and the sender hears no reason then.
 */
export const REFUSE_KINDS = [
  SESSION_REFUSE_NEWER_FORMAT,
  "unreadable",
  AGENT_INPUT_REFUSED,
  "host_refused",
] as const;
/** The most copies, gaps, copies given again and mailboxes of one page. */
export const SESSION_MAIL_PAGE_MAX_COPIES = 100;
export const SESSION_MAIL_PAGE_MAX_GAPS = 32;
export const SESSION_MAIL_PAGE_MAX_GIVEN_AGAIN = 16;
export const SESSION_MAIL_PAGE_MAX_MAILBOXES = 65;
/**
 * How far a mailbox is read or handled. Both numbers are 0 before its first copy. `log_seq` alone is 0 behind a gap
 * that names no message of the log, where no copy came before it.
 */
export interface SessionPlace {
  readonly seq: bigint;
  readonly log_id: string;
  readonly log_seq: bigint;
}

/**
 * Reads the next page. `after` has, for each mailbox, the last copy that this connection got, and a
 * mailbox that it does not name is read from the session's place. `reach` is the highest number that the
 * session has heard of in its own mailbox. `mailbox_id` is the mailbox in which they count, and is
 * written and read only beside a number.
 */
export interface SessionMailRequest {
  readonly request_id: string;
  readonly mailbox_id?: string;
  readonly after: ReadonlyMap<string, bigint>;
  readonly reach?: bigint;
}

/**
 * What a session has to know of a copy to be done with it: `session` and `seq` name it in a refusal, and
 * the others in a receipt.
 */
export interface SessionCopyId {
  readonly session: string;
  readonly seq: bigint;
  readonly log_id: string;
  readonly log_seq: bigint;
  readonly message_id: string;
}

/**
 * What names a copy, whatever its kind. `before` is the number of the copy before it, and a page is not
 * checked for it.
 */
export interface SessionCopyName extends SessionCopyId {
  readonly before: bigint;
  readonly list_seq: bigint;
}

/**
 * `body` is the text of the message's envelope, and `first_at` is in milliseconds. For `too_large`, `body`
 * is an envelope of `envoy` that says so, and every other field is the message's own. `handled_elsewhere` is
 * absent in a live copy, since only a page knows it.
 */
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

/** The word that the session may no longer see the project `origin_project`. */
export interface SessionProjectRemoved extends SessionCopyName {
  readonly kind: "project_removed";
  readonly handled_elsewhere?: SessionHandledElsewhere;
  readonly first_at: number;
  readonly origin_project: string;
}

/** A copy whose kind, `word`, comes from a later release. A session refuses it as a newer format. */
export interface SessionNewerCopy extends SessionCopyName {
  readonly kind: typeof SESSION_REFUSE_NEWER_FORMAT;
  readonly word: string;
}

/**
 * A copy that could be named and not read, and why. A session refuses it alone, but for a live copy with a
 * wrong header (`decodeSessionLiveCopy`), and for one of `given_again`, which a receipt names. `word` is its
 * kind where that could be read. `before` and `list_seq` are absent where they could not.
 */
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

/** What names a copy given again in a receipt. `given_at` is when it was given, in milliseconds. */
export interface SessionGivenId {
  readonly given_at: number;
  readonly session: string;
  readonly seq: bigint;
}

/** A copy that a page gives again. A host shows it once for each pair of `message_id` and `given_at`. */
export type SessionGivenCopy = SessionMailCopy & SessionGivenId;

/** A live copy that says that mail may be missing. Its number stands in no page. */
export interface SessionLiveGap {
  readonly kind: typeof SESSION_LIVE_GAP;
  readonly seq: bigint;
}

/** What fan-out sends of a copy: all but its number, which NATS gives it once it is stored. */
export type SessionSentCopy =
  | Omit<SessionMessageCopy, "seq" | "handled_elsewhere">
  | Omit<SessionProjectRemoved, "seq" | "handled_elsewhere">;

/** A copy as it reaches a session, in the mailbox `mailbox_id`. */
export interface SessionLiveCopy {
  readonly mailbox_id: string;
  readonly copy: SessionMailCopy | SessionLiveGap;
}

/**
 * Mail that a session does not get here. All its fields together are its name, by which a receipt confirms it.
 * `session` is the one whose mail it is, and that can be another one than the reader. `last_lost` is a number of
 * the mailbox: it is absent where nobody knows it, and in a gap of the kind `went_back` or `went_to`, which lost
 * nothing. `since` is in milliseconds. `to` stands in a gap of the kind `went_to` alone: the session that got the
 * mail of `session` from `since` on.
 */
export interface SessionMailGap {
  readonly kind: string;
  readonly session: string;
  readonly mailbox_id: string;
  readonly last_lost?: bigint;
  readonly since: number;
  readonly to?: string;
}

/**
 * A gap as a page names it. `open_start` says that nobody knows when the loss began, so that what is missing can be
 * older than `since`. It is no part of the gap's name: a receipt is not written with it, so a host that hands a page's
 * gap back leaves it out. A gap that lost nothing has none.
 */
export interface SessionMailPageGap extends SessionMailGap {
  readonly open_start?: true;
}

/** A copy that a host handled, by its message and its number in a log. */
export interface SessionHandled {
  readonly log_id: string;
  readonly log_seq: bigint;
  readonly message_id: string;
}

/**
 * One page. `through` is how far it reaches in each mailbox, with the copies that it passed over, and is
 * the `after` of the next request. `more_mailboxes` stands where more mailboxes than `through` can name are not
 * finished, and says how many more: then one that it does not name can still be unfinished. `retry_after_ms`
 * stands where the page ends before a copy that cannot be judged now, so never beside `more`. `given_again` are
 * copies that an operator gives once more or that a server brought late: their numbers move no place, and nobody
 * compares their `before`. `host_handled` is the last copy that the host handled, in the answer to a request with
 * no `after`, where there is one.
 */
export interface SessionMailPage {
  readonly mailbox_id: string;
  readonly log_id: string;
  readonly through: ReadonlyMap<string, SessionPlace>;
  readonly more_mailboxes?: bigint;
  readonly more: boolean;
  readonly retry_after_ms?: number;
  readonly gaps: readonly SessionMailPageGap[];
  readonly given_again: readonly SessionGivenCopy[];
  readonly host_handled?: SessionHandled;
  readonly copies: readonly SessionMailCopy[];
}

/**
 * Says how far all is handled. `places` has, for each mailbox, the last copy up to which every copy is
 * handled. `handled` is the highest copy that the host itself handled, or null for nothing new. `gaps`
 * are those that the host saved, and `given_again` the copies given again that it has shown, or that it
 * confirms without showing them.
 */
export interface SessionReceiptRequest {
  readonly request_id: string;
  readonly mailbox_id: string;
  readonly log_id: string;
  readonly places: ReadonlyMap<string, SessionPlace>;
  readonly handled: SessionHandled | null;
  readonly gaps: readonly SessionMailGap[];
  readonly given_again: readonly SessionGivenId[];
}

/** The places that stand now, for every mailbox that the session still reads. */
export interface SessionPlaces {
  readonly mailbox_id: string;
  readonly log_id: string;
  readonly places: ReadonlyMap<string, SessionPlace>;
}

/**
 * `kind` is a word of `REFUSE_KINDS` or of a later release. `case` stands beside `AGENT_INPUT_REFUSED`
 * alone, one of `AGENT_INPUT_REFUSAL_CASES` or a later one. `format` is the number of the copy's format,
 * where it has one, and stands beside `SESSION_REFUSE_NEWER_FORMAT` alone.
 */
export interface SessionRefuseReason {
  readonly kind: string;
  readonly case?: string;
  readonly format?: number;
}

/** Says that the host can never take one copy. */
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

function losesNothing(kind: string): boolean {
  return kind === "went_back" || kind === "went_to";
}

function readGap(reader: RecordReader): SessionMailGap {
  const kind = word(reader, "kind");
  const numbered = !losesNothing(kind) && reader.has("last_lost");
  return {
    kind,
    session: reader.session("session"),
    mailbox_id: storeId(reader, "mailbox_id"),
    ...(numbered ? { last_lost: count(reader, "last_lost") } : {}),
    since: milliseconds(reader, "since"),
    ...(kind === "went_to" ? { to: reader.session("to") } : {}),
  };
}

function readGaps<T>(reader: RecordReader, read: (gap: RecordReader) => T): readonly T[] {
  return reader
    .array("gaps")
    .map((value, i) => read(RecordReader.of(`${reader.what} gap ${i}`, value)));
}

function readPageGap(reader: RecordReader): SessionMailPageGap {
  const gap = readGap(reader);
  const open = !losesNothing(gap.kind) && reader.has("open_start") && reader.boolean("open_start");
  return open ? { ...gap, open_start: true } : gap;
}

function gapTexts(gap: SessionMailGap): Field[] {
  if (gap.to !== undefined && gap.kind !== "went_to") {
    throw new Error(`to beside a gap of the kind ${gap.kind}`);
  }
  if (gap.last_lost !== undefined && losesNothing(gap.kind)) {
    throw new Error(`last_lost beside a gap of the kind ${gap.kind}`);
  }
  return [
    ["kind", quoted(gap.kind)],
    ["session", quoted(gap.session)],
    ["mailbox_id", quoted(gap.mailbox_id)],
    ...present("last_lost", gap.last_lost, number),
    ["since", number(gap.since)],
    ...present("to", gap.to, quoted),
  ];
}

function pageGapText(gap: SessionMailPageGap): string {
  if (gap.open_start !== undefined && losesNothing(gap.kind)) {
    throw new Error(`open_start beside a gap of the kind ${gap.kind}`);
  }
  return objectText([...gapTexts(gap), ...present("open_start", gap.open_start, String)]);
}

function receiptGapText(gap: SessionMailGap): string {
  if ("open_start" in gap && gap.open_start !== undefined) {
    throw new Error("open_start in a receipt, which names a gap without it");
  }
  return objectText(gapTexts(gap));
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
  atMost(reader, SESSION_MAIL_PAGE_MAX_MAILBOXES, "mailboxes", through.size);
  const more = reader.boolean("more");
  const waits = reader.has("retry_after_ms");
  if (more && waits) reader.fail("retry_after_ms beside more");
  if (through.size === 0 && !more && !waits) {
    reader.fail("the page names no mailbox, and neither more nor a wait");
  }
  const gaps = readGaps(reader, readPageGap);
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
    ["gaps", list(page.gaps.map(pageGapText))],
    ["given_again", list(given)],
    ...present("host_handled", page.host_handled, (handled) => handledText(handled, page.log_id)),
    ["copies", list(page.copies.map((copy) => objectText(copyTexts(copy, page.log_id))))],
  ]);
}

/**
 * Reads the answer to a session's read of its mail. Two faults only the session can see, since they
 * rest on its request: `more` with no `through` above its `after`, and a page that does not name the
 * session's own mailbox and has neither `more` nor a wait. A copy that cannot be read takes nothing from
 * the others: it is a `SessionUnreadableCopy`. The whole answer is refused for a text that is no strict JSON,
 * as one with a lone surrogate, for a copy without its session, its numbers or its ids, which no refusal could
 * name, and for one given again without `given_at`, which no receipt could name.
 */
export function decodeSessionMailAnswer(
  body: string | Uint8Array
): SessionCallAnswer<SessionMailPage> {
  return readAnswer("session mail answer", body, readPage);
}

/**
 * The text of a page or a refusal. A copy that could not be read, or whose kind this release does not know,
 * is written by its name and its kind alone, so that a session refuses that one and gets the others.
 */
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

/**
 * Reads a live copy of the mail of `session`. Its headers and its body together are a copy of a page, no
 * field stands in both, and other headers are passed over. A copy that its headers do not name is a fault of
 * the whole, and any other fault gives a `SessionUnreadableCopy`. After a fault of a header, `list_seq` or
 * `word` is absent: a session drops that copy, keeps its number as `reach` and reads it from a page. With both
 * there the body is at fault, and a session refuses the copy.
 */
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

/**
 * The headers and the body of a live copy in the mailbox `mailbox_id`. A copy that a session could not read
 * is refused, also one with a field that only a page has.
 */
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
    gaps: readGaps(reader, readGap),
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
