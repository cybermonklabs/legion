import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, oneForm, RecordReader, requestId } from "./envoy-native-record-reader";
import {
  ENVOY_PRESENCE_LIMITS,
  type EnvoyPresence,
  encodeEnvoyPresence,
  readEnvoyPresence,
} from "./envoy-native-records";
import {
  count,
  hexId,
  mailboxes,
  mapText,
  milliseconds,
  present,
  SESSION_MAX_MAILBOXES,
  storeId,
  takenOff,
  textsText,
  word,
} from "./envoy-native-session-call";
import { number, objectText, quoted } from "./envoy-native-text";

export const HEARTBEAT_ANSWER_WAIT_MS = 10_000;
export const HEARTBEAT_PAUSE_MAX_MS = 30_000;
/** The service's wait after unreadable request mail; the valid presence is still stored. */
export const HEARTBEAT_MAIL_RETRY_MS = 60_000;

export const HEARTBEAT_MAIL_STATES = ["known", "unknown"] as const;

/** The highest copy at the host in each own or replaced mailbox, or neither field before the first copy. */
export type HeartbeatMailRequest =
  | { readonly mailbox_id?: never; readonly at_host?: never }
  | { readonly mailbox_id: string; readonly at_host: ReadonlyMap<string, bigint> };

/**
 * Mail is read apart from presence. Unreadable mail, including a later release's state, gives
 * `mail_fault` instead; the library treats it as unknown and waits for its next regular heartbeat.
 * A mailbox absent from `known.newest` is no longer read; the library forgets its number and drops
 * its copies that the host does not have yet. `list_write` is the id of the list in `list_seq`; both are
 * null when no list is in force. A number or id different from the library's own is a reason for `list`.
 * `list_read` says fan-out read that number and id; only with the library's own list and `gaps` false does
 * this heartbeat confirm the list stood when sent. `given_again` says that a copy given again, or one that
 * came late, is not confirmed. In one heartbeat about every ten minutes it also says that a copy told as
 * missing can still come, or that what a move lost is not judged yet.
 */
export type HeartbeatMail =
  | {
      readonly state: "known";
      readonly mailbox_id: string;
      readonly log_id: string;
      readonly list_seq: bigint | null;
      readonly list_write: string | null;
      readonly list_read: boolean;
      readonly newest: ReadonlyMap<string, bigint>;
      readonly taken_off: ReadonlyMap<string, readonly string[]>;
      readonly gaps: boolean;
      readonly given_again: boolean;
      readonly replaces_wanted: boolean;
    }
  | { readonly state: "unknown"; readonly retry_after_ms: number };

export const HEARTBEAT_PRESENCES = ["stands", "ended"] as const;
export type HeartbeatPresence = (typeof HEARTBEAT_PRESENCES)[number];

export const HEARTBEAT_REFUSAL_CODES = ["unavailable", "bad_request"] as const;

const ORDERED_INSTANCE_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

export type HeartbeatRequest =
  | {
      readonly request_id: string;
      readonly presence: EnvoyPresence;
      readonly newer_wanted?: true;
      readonly mail?: HeartbeatMailRequest;
      readonly mail_fault?: string;
    }
  | { readonly request_id: string; readonly end: string };

export interface HeartbeatRefusal {
  readonly code: string;
  readonly retry_after_ms?: number;
}

export type HeartbeatNewer =
  | { readonly newer?: false; readonly newer_id?: never }
  | { readonly newer: true; readonly newer_id: string };

export type HeartbeatAnswer =
  | {
      readonly request_id: string;
      readonly result: HeartbeatNewer & {
        readonly presence: HeartbeatPresence;
        readonly mail?: HeartbeatMail;
        readonly mail_fault?: string;
      };
    }
  | { readonly request_id: string; readonly refusal: HeartbeatRefusal };

export const ENVOY_READ_SERVICE_KEY = "_read_service";
export const ENVOY_LISTENERS_KEY = "_listeners";
export const ENVOY_READ_SERVICE_PROTOCOL = 1;

export interface ReadServiceRecord {
  readonly since?: string;
  readonly previous?: string;
}

const HEARTBEAT_REQUEST = "heartbeat request";
const HEARTBEAT_ANSWER = "heartbeat answer";

function readMailRequest(reader: RecordReader): HeartbeatMailRequest {
  if (reader.has("mailbox_id") !== reader.has("at_host")) {
    reader.fail("mail carries both mailbox_id and at_host, or neither");
  }
  if (!reader.has("mailbox_id")) return {};
  const mailbox_id = storeId(reader, "mailbox_id");
  const at_host = mailboxes(reader, "at_host", (members, session) => count(members, session));
  if (at_host.size > SESSION_MAX_MAILBOXES) {
    reader.fail(`at_host names more than ${SESSION_MAX_MAILBOXES} mailboxes`);
  }
  return { mailbox_id, at_host };
}

function readMail(reader: RecordReader): HeartbeatMail {
  const state = word(reader, "state");
  if (state === "unknown") return { state, retry_after_ms: milliseconds(reader, "retry_after_ms") };
  if (state !== "known") reader.fail(`state ${quoted(state)} is none of known, unknown`);
  const mailbox_id = storeId(reader, "mailbox_id");
  const log_id = storeId(reader, "log_id");
  const list_seq = reader.isNull("list_seq") ? null : count(reader, "list_seq");
  const list_write = reader.isNull("list_write") ? null : hexId(reader, "list_write");
  if ((list_seq === null) !== (list_write === null))
    reader.fail("only one of list_seq and list_write is null");
  const newest = mailboxes(reader, "newest", (members, session) => count(members, session, 0));
  return {
    state,
    mailbox_id,
    log_id,
    list_seq,
    list_write,
    list_read: reader.boolean("list_read"),
    newest,
    taken_off: takenOff(reader),
    gaps: reader.boolean("gaps"),
    given_again: reader.boolean("given_again"),
    replaces_wanted: reader.boolean("replaces_wanted"),
  };
}

function mailPart<T>(
  reader: RecordReader,
  read: (mail: RecordReader) => T
): { readonly mail?: T; readonly mail_fault?: string } {
  if (!reader.has("mail")) return {};
  try {
    return { mail: read(reader.object("mail")) };
  } catch (error) {
    return { mail_fault: (error as Error).message };
  }
}

function readNewer(reader: RecordReader): HeartbeatNewer {
  if (!reader.has("newer")) return {};
  try {
    if (!reader.boolean("newer")) return { newer: false };
    const newer_id = reader.matching(
      "newer_id",
      (id) => ORDERED_INSTANCE_ID.test(id),
      "a UUID of version 7"
    );
    return { newer: true, newer_id };
  } catch {
    return {};
  }
}

function mailRequestText(mail: HeartbeatMailRequest): string {
  RecordReader.of(`${HEARTBEAT_REQUEST} mail`, mail);
  if (mail.at_host !== undefined && typeof mail.at_host.size !== "number") {
    throw new Error(`${HEARTBEAT_REQUEST}: at_host is not a map`);
  }
  return objectText([
    ...present("mailbox_id", mail.mailbox_id, quoted),
    ...present("at_host", mail.at_host, (atHost) =>
      mapText(atHost, (seq) => {
        if (typeof seq !== "bigint")
          throw new Error(`${HEARTBEAT_REQUEST}: at_host sequence is not a bigint`);
        return number(seq);
      })
    ),
  ]);
}

function mailText(mail: HeartbeatMail): string {
  if (
    mail.state === "known" &&
    (typeof mail.newest.size !== "number" || typeof mail.taken_off.size !== "number")
  ) {
    throw new Error(`${HEARTBEAT_ANSWER}: newest and taken_off are not maps`);
  }
  const otherFields =
    mail.state === "known"
      ? ["retry_after_ms"]
      : [
          "mailbox_id",
          "log_id",
          "list_seq",
          "list_write",
          "list_read",
          "newest",
          "taken_off",
          "gaps",
          "given_again",
          "replaces_wanted",
        ];
  for (const field of otherFields) {
    if (field in mail)
      throw new Error(`${HEARTBEAT_ANSWER}: ${field} beside mail state ${mail.state}`);
  }
  if (mail.state === "unknown") {
    milliseconds(RecordReader.of(`${HEARTBEAT_ANSWER} mail`, mail), "retry_after_ms");
  }
  return mail.state === "unknown"
    ? objectText([
        ["state", quoted(mail.state)],
        ["retry_after_ms", number(mail.retry_after_ms)],
      ])
    : objectText([
        ["state", quoted(mail.state)],
        ["mailbox_id", quoted(mail.mailbox_id)],
        ["log_id", quoted(mail.log_id)],
        ["list_seq", mail.list_seq === null ? "null" : number(mail.list_seq)],
        ["list_write", mail.list_write === null ? "null" : quoted(mail.list_write)],
        ["list_read", String(mail.list_read)],
        ["newest", mapText(mail.newest, number)],
        ["taken_off", mapText(mail.taken_off, textsText)],
        ["gaps", String(mail.gaps)],
        ["given_again", String(mail.given_again)],
        ["replaces_wanted", String(mail.replaces_wanted)],
      ]);
}

export function decodeHeartbeatRequest(body: string | Uint8Array, sid: string): HeartbeatRequest {
  const reader = RecordReader.parse(HEARTBEAT_REQUEST, body);
  const request_id = requestId(reader);
  if (oneForm(reader, ["presence", "end"], "a request") === "end") {
    return { request_id, end: reader.text("end", ENVOY_PRESENCE_LIMITS.client_instance_id, true) };
  }
  const nested = reader.object("presence");
  const presence = readEnvoyPresence(nested);
  if (presence.session_id !== sid) {
    nested.fail("session_id is not the session of the request's subject");
  }
  const newerWanted = reader.has("newer_wanted") && reader.boolean("newer_wanted");
  return {
    request_id,
    presence,
    ...(newerWanted ? { newer_wanted: true as const } : {}),
    ...mailPart(reader, readMailRequest),
  };
}

export function encodeHeartbeatRequest(request: HeartbeatRequest): string {
  if (
    "mail_fault" in request ||
    ("end" in request && ("mail" in request || "presence" in request || "newer_wanted" in request))
  ) {
    throw new Error(`${HEARTBEAT_REQUEST}: mail fault or fields beside end`);
  }
  if ("end" in request) {
    const text = encodeRecord({ request_id: request.request_id, end: request.end });
    decodeHeartbeatRequest(text, "");
    return text;
  }
  const text = objectText([
    ["request_id", quoted(request.request_id)],
    ...("presence" in request
      ? ([["presence", encodeEnvoyPresence(request.presence)]] as const)
      : []),
    ...("presence" in request ? present("newer_wanted", request.newer_wanted, String) : []),
    ...("presence" in request ? present("mail", request.mail, mailRequestText) : []),
  ]);
  const decoded = decodeHeartbeatRequest(
    text,
    "presence" in request ? request.presence.session_id : ""
  );
  if ("mail_fault" in decoded) throw new Error(decoded.mail_fault);
  return text;
}

function readRefusal(reader: RecordReader): HeartbeatRefusal {
  const code = word(reader, "code");
  if (code !== "unavailable") return { code };
  return { code, retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1) };
}

export function decodeHeartbeatAnswer(body: string | Uint8Array): HeartbeatAnswer {
  const reader = RecordReader.parse(HEARTBEAT_ANSWER, body);
  const request_id = requestId(reader);
  if (oneForm(reader, ["result", "refusal"], "an answer") === "refusal") {
    return { request_id, refusal: readRefusal(reader.object("refusal")) };
  }
  const result = reader.object("result");
  result.string("presence");
  const presence = result.oneOf("presence", HEARTBEAT_PRESENCES);
  return {
    request_id,
    result: { presence, ...readNewer(result), ...mailPart(result, readMail) },
  };
}

export function encodeHeartbeatAnswer(answer: HeartbeatAnswer): string {
  if ("result" in answer && "mail_fault" in answer.result) {
    throw new Error(`${HEARTBEAT_ANSWER}: mail fault`);
  }
  if ("refusal" in answer) {
    const { code, retry_after_ms } = answer.refusal;
    if (!(HEARTBEAT_REFUSAL_CODES as readonly string[]).includes(code)) {
      throw new Error(
        `${HEARTBEAT_ANSWER}: code ${JSON.stringify(code)} is none of ${HEARTBEAT_REFUSAL_CODES.join(", ")}`
      );
    }
    if (code !== "unavailable" && retry_after_ms !== undefined) {
      throw new Error(`${HEARTBEAT_ANSWER}: retry_after_ms beside the code ${code}`);
    }
  }
  const text = objectText([
    ["request_id", quoted(answer.request_id)],
    ...("result" in answer
      ? ([
          [
            "result",
            objectText([
              ["presence", quoted(answer.result.presence)],
              ...present("newer", answer.result.newer, String),
              ...present("newer_id", answer.result.newer_id, quoted),
              ...present("mail", answer.result.mail, mailText),
            ]),
          ],
        ] as const)
      : []),
    ...("refusal" in answer
      ? ([
          [
            "refusal",
            encodeRecord({
              code: answer.refusal.code,
              retry_after_ms: answer.refusal.retry_after_ms,
            }),
          ],
        ] as const)
      : []),
  ]);
  const decoded = decodeHeartbeatAnswer(text);
  if ("result" in decoded && decoded.result.mail_fault !== undefined) {
    throw new Error(decoded.result.mail_fault);
  }
  if (
    "result" in answer &&
    "result" in decoded &&
    (decoded.result.newer !== answer.result.newer ||
      decoded.result.newer_id !== answer.result.newer_id)
  ) {
    throw new Error(`${HEARTBEAT_ANSWER}: newer_id is not a UUID of version 7 beside newer alone`);
  }
  return text;
}

export function decodeReadServiceRecord(body: string | Uint8Array): ReadServiceRecord {
  const reader = RecordReader.parse("read service record", body);
  reader.keys(["protocol"], ["since", "previous"]).protocol(ENVOY_READ_SERVICE_PROTOCOL);
  if (reader.has("since") !== reader.has("previous")) {
    reader.fail("a record carries both since and previous, or neither");
  }
  if (!reader.has("since")) return {};
  return { since: reader.time("since"), previous: reader.time("previous") };
}

export function encodeReadServiceRecord(record: ReadServiceRecord): string {
  const { since, previous } = record;
  const text = encodeRecord({ protocol: ENVOY_READ_SERVICE_PROTOCOL, since, previous });
  decodeReadServiceRecord(text);
  return text;
}
