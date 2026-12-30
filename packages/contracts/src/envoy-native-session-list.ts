import { RecordReader, requestId } from "./envoy-native-record-reader";
import { type EnvoyPresence, encodeEnvoyPresence, readEnvoyPresence } from "./envoy-native-records";
import {
  answerText,
  count,
  type Field,
  hexId,
  list,
  mailboxes,
  mapText,
  milliseconds,
  present,
  readAnswer,
  readSessionMailPageGap,
  type SessionCallAnswer,
  type SessionMailPageGap,
  sessionMailPageGapText,
  storeId,
  takenOff,
  texts,
  textsText,
  word,
  words,
} from "./envoy-native-session-call";
import { isContextId, isNativeSessionId } from "./envoy-native-subjects";
import { checked, number, objectText, quoted } from "./envoy-native-text";

export const SESSION_LIST_VERB = "list";
export const SESSION_LIST_MAX_REPLACES = 1000;
export const SESSION_PATH_CHANGE_SAVED_MAX_BYTES = 256;
export const SESSION_PATH_CHANGE_SAVED_PATTERN = new RegExp(
  `^[A-Za-z0-9._-]{1,${SESSION_PATH_CHANGE_SAVED_MAX_BYTES}}$`
);

export const SESSION_LIST_STATUSES = ["stored", "changed", "no_list", "ended"] as const;
export type SessionListStatus = (typeof SESSION_LIST_STATUSES)[number];
export const SESSION_TOPIC_REASONS = [
  "not_a_topic",
  "private_lane",
  "name_of_another_session",
  "private_project",
  "limited_member",
  "raw_ci",
  "ci_not_yet",
  "not_taken_over",
  "no_right",
  "list_full",
] as const;
export const SESSION_TOPIC_GAPS = [
  "private_projects",
  "github_events",
  "no_project",
  "ci_events",
  "direct_mail",
] as const;
export const SESSION_REPLACED_STATUSES = [
  "taken",
  "later",
  "held",
  "unknown",
  "try_again",
] as const;

export interface SessionListBase {
  readonly log_id: string;
  readonly list_seq: bigint;
  readonly write: string;
}

interface ListChange {
  readonly request_id: string;
  readonly start: boolean;
  readonly base: SessionListBase | null;
  readonly add: readonly string[];
  readonly remove: readonly string[];
  readonly saved: readonly string[];
  readonly new_session: boolean;
  readonly replaces?: readonly string[];
  readonly presence?: EnvoyPresence;
  readonly path_change?: bigint;
  readonly path_change_saved?: string;
}

export type SessionListChange = ListChange &
  (
    | {
        readonly whole: true;
        readonly last_write: string | null;
        readonly came_by: bigint | null;
      }
    | { readonly whole: false; readonly last_write?: never; readonly came_by?: never }
  );

export interface SessionListEnd {
  readonly request_id: string;
  readonly end: true;
  readonly list_id: string;
}

export type SessionListRequest = SessionListChange | SessionListEnd;

export interface SessionTopicGap {
  readonly topic: string;
  readonly what: readonly string[];
}

export interface SessionList extends SessionListBase {
  readonly list_id: string;
  readonly topics: readonly string[];
  readonly leaves_out: readonly SessionTopicGap[];
  readonly taken_off: ReadonlyMap<string, readonly string[]>;
  readonly left_out?: bigint;
  readonly left_out_since?: number;
  readonly came_by?: bigint;
}

export interface SessionListLacks {
  readonly projects: readonly string[];
  readonly others: boolean;
}

export interface SessionTopicRefusal {
  readonly topic: string;
  readonly reason: string;
  readonly instead?: string;
}

export interface SessionTopicsLater {
  readonly topics: readonly string[];
  readonly retry_after_ms: number;
}

export interface SessionReplaced {
  readonly status: string;
  readonly by?: string;
  readonly retry_after_ms?: number;
}

export type SessionListResult =
  | {
      readonly status: "stored";
      readonly list: SessionList;
      readonly added: readonly string[];
      readonly refused: readonly SessionTopicRefusal[];
      readonly later?: SessionTopicsLater;
      readonly replaced?: ReadonlyMap<string, SessionReplaced>;
      readonly gap?: SessionMailPageGap;
      readonly path_change_saved?: string;
    }
  | {
      readonly status: "changed";
      readonly list: SessionList;
      readonly context_id: string;
      readonly lacks?: SessionListLacks;
      readonly gap?: SessionMailPageGap;
    }
  | {
      readonly status: "no_list";
      readonly last_write: string | null;
      readonly lacks?: SessionListLacks;
      readonly came_by?: bigint;
    }
  | { readonly status: "ended" };

function readBase(reader: RecordReader): SessionListBase {
  return {
    log_id: storeId(reader, "log_id"),
    list_seq: count(reader, "list_seq"),
    write: hexId(reader, "write"),
  };
}

function orNull<T>(value: T | null, text: (value: T) => string): string {
  return value === null ? "null" : text(value);
}

function baseTexts(base: SessionListBase): Field[] {
  return [
    ["log_id", quoted(base.log_id)],
    ["list_seq", number(base.list_seq)],
    ["write", quoted(base.write)],
  ];
}

function readStay(reader: RecordReader): { readonly came_by: bigint | null } {
  return { came_by: reader.isNull("came_by") ? null : count(reader, "came_by") };
}

function readLastWrite(reader: RecordReader): { readonly last_write: string | null } {
  return { last_write: reader.isNull("last_write") ? null : hexId(reader, "last_write") };
}

function readPathChangeSaved(reader: RecordReader): { readonly path_change_saved?: string } {
  if (!reader.has("path_change_saved")) return {};
  return {
    path_change_saved: reader.matching(
      "path_change_saved",
      (value) => SESSION_PATH_CHANGE_SAVED_PATTERN.test(value),
      `1 to ${SESSION_PATH_CHANGE_SAVED_MAX_BYTES} letters, digits, dots, hyphens and underscores`
    ),
  };
}

function readReplaces(reader: RecordReader): { readonly replaces?: readonly string[] } {
  if (!reader.has("replaces")) return {};
  const replaces = texts(reader, "replaces");
  if (replaces.length > SESSION_LIST_MAX_REPLACES) {
    reader.fail(`${replaces.length} replaced sessions, more than ${SESSION_LIST_MAX_REPLACES}`);
  }
  replaces.forEach((session, i) => {
    if (!isNativeSessionId(session)) {
      reader.fail(`replaces ${i} is not a session id of the native path`);
    }
  });
  return { replaces };
}

export function decodeSessionListRequest(body: string | Uint8Array): SessionListRequest {
  const reader = RecordReader.parse("session list request", body);
  const request_id = requestId(reader);
  if (reader.has("end")) {
    if (!reader.boolean("end")) reader.fail("end is not true");
    return { request_id, end: true, list_id: storeId(reader, "list_id") };
  }
  const start = reader.boolean("start");
  const whole = reader.boolean("whole");
  const base = reader.isNull("base") ? null : readBase(reader.object("base"));
  if (whole && !start) reader.fail("a whole list without start");
  if (whole !== reader.has("last_write")) reader.fail("only one of whole and last_write");
  if (whole !== reader.has("came_by")) reader.fail("only one of whole and came_by");
  if (start !== reader.has("presence")) reader.fail("only one of start and presence");
  for (const key of ["path_change", "path_change_saved"]) {
    if (!start && reader.has(key)) reader.fail(`${key} without start`);
  }
  return {
    request_id,
    start,
    base,
    add: texts(reader, "add"),
    remove: texts(reader, "remove"),
    ...(whole ? { whole, ...readLastWrite(reader), ...readStay(reader) } : { whole }),
    saved: texts(reader, "saved"),
    new_session: reader.boolean("new_session"),
    ...readReplaces(reader),
    ...(start ? { presence: readEnvoyPresence(reader.object("presence")) } : {}),
    ...(reader.has("path_change") ? { path_change: count(reader, "path_change", 0) } : {}),
    ...readPathChangeSaved(reader),
  };
}

export function encodeSessionListRequest(request: SessionListRequest): string {
  const text =
    "end" in request
      ? objectText([
          ["request_id", quoted(request.request_id)],
          ["end", String(request.end)],
          ["list_id", quoted(request.list_id)],
        ])
      : objectText([
          ["request_id", quoted(request.request_id)],
          ["start", String(request.start)],
          ["base", request.base === null ? "null" : objectText(baseTexts(request.base))],
          ["add", textsText(request.add)],
          ["remove", textsText(request.remove)],
          ["whole", String(request.whole)],
          ...present("last_write", request.last_write, (write) => orNull(write, quoted)),
          ...present("came_by", request.came_by, (move) => orNull(move, number)),
          ["saved", textsText(request.saved)],
          ["new_session", String(request.new_session)],
          ...present("replaces", request.replaces, textsText),
          ...present("presence", request.presence, encodeEnvoyPresence),
          ...present("path_change", request.path_change, number),
          ...present("path_change_saved", request.path_change_saved, quoted),
        ]);
  return checked(text, decodeSessionListRequest);
}

function readList(reader: RecordReader): SessionList {
  const leftOut = reader.has("left_out") ? count(reader, "left_out", 0) : 0n;
  return {
    ...readBase(reader),
    list_id: storeId(reader, "list_id"),
    topics: texts(reader, "topics"),
    leaves_out: reader.array("leaves_out").map((value, i) => {
      const gap = RecordReader.of(`${reader.what} leaves_out ${i}`, value);
      return { topic: gap.string("topic"), what: words(gap, "what") };
    }),
    taken_off: takenOff(reader),
    ...(leftOut === 0n
      ? {}
      : { left_out: leftOut, left_out_since: milliseconds(reader, "left_out_since") }),
    ...(reader.has("came_by") ? { came_by: count(reader, "came_by") } : {}),
  };
}

function lacksNothing({ projects, others }: SessionListLacks): boolean {
  return projects.length === 0 && !others;
}

function readLacks(reader: RecordReader): { readonly lacks?: SessionListLacks } {
  if (!reader.has("lacks")) return {};
  const left = reader.object("lacks");
  const lacks = { projects: texts(left, "projects"), others: left.boolean("others") };
  return lacksNothing(lacks) ? {} : { lacks };
}

function listText(value: SessionList): string {
  const { left_out = 0n, left_out_since } = value;
  if (left_out === 0n && left_out_since !== undefined) {
    throw new Error("left_out_since without left_out");
  }
  return objectText([
    ...baseTexts(value),
    ["list_id", quoted(value.list_id)],
    ["topics", textsText(value.topics)],
    [
      "leaves_out",
      list(
        value.leaves_out.map(({ topic, what }) =>
          objectText([
            ["topic", quoted(topic)],
            ["what", textsText(what)],
          ])
        )
      ),
    ],
    ["taken_off", mapText(value.taken_off, textsText)],
    ...(left_out === 0n ? [] : ([["left_out", number(left_out)]] as const)),
    ...present("left_out_since", left_out_since, number),
    ...present("came_by", value.came_by, number),
  ]);
}

function readResult(reader: RecordReader): SessionListResult {
  const status = reader.oneOf("status", SESSION_LIST_STATUSES);
  if (status === "ended") return { status };
  if (status === "no_list")
    return {
      status,
      ...readLastWrite(reader),
      ...readLacks(reader),
      ...(reader.has("came_by") ? { came_by: count(reader, "came_by") } : {}),
    };
  const current = readList(reader.object("list"));
  if (status === "changed") {
    const context_id = reader.matching("context_id", isContextId, "a context id");
    return {
      status,
      list: current,
      context_id,
      ...readLacks(reader),
      ...(reader.has("gap") ? { gap: readSessionMailPageGap(reader.object("gap")) } : {}),
    };
  }
  return {
    status,
    list: current,
    added: texts(reader, "added"),
    refused: reader.array("refused").map((value, i) => {
      const topic = RecordReader.of(`${reader.what} refused ${i}`, value);
      if (topic.has("instead") && topic.string("instead") === "") topic.fail("instead is empty");
      return {
        topic: topic.string("topic"),
        reason: word(topic, "reason"),
        ...(topic.has("instead") ? { instead: topic.string("instead") } : {}),
      };
    }),
    ...readLater(reader),
    ...(reader.has("replaced")
      ? {
          replaced: mailboxes(reader, "replaced", (replaced, session) =>
            readReplacedStatus(replaced.object(session))
          ),
        }
      : {}),
    ...(reader.has("gap") ? { gap: readSessionMailPageGap(reader.object("gap")) } : {}),
    ...readPathChangeSaved(reader),
  };
}

function readLater(reader: RecordReader): { readonly later?: SessionTopicsLater } {
  if (!reader.has("later")) return {};
  const wait = reader.object("later");
  const later = {
    topics: texts(wait, "topics"),
    retry_after_ms: milliseconds(wait, "retry_after_ms"),
  };
  return later.topics.length === 0 ? {} : { later };
}

function readReplacedStatus(reader: RecordReader): SessionReplaced {
  const status = word(reader, "status");
  switch (status) {
    case "held":
      return { status, by: reader.session("by") };
    case "try_again":
      return { status, retry_after_ms: milliseconds(reader, "retry_after_ms") };
    default:
      return { status };
  }
}

function replacedText({ status, by, retry_after_ms: retry }: SessionReplaced): string {
  if (by !== undefined && status !== "held") throw new Error(`by beside the status ${status}`);
  if (retry !== undefined && status !== "try_again") {
    throw new Error(`retry_after_ms beside the status ${status}`);
  }
  return objectText([
    ["status", quoted(status)],
    ...present("by", by, quoted),
    ...present("retry_after_ms", retry, number),
  ]);
}

function lacksTexts(lacks: SessionListLacks | undefined): Field[] {
  if (lacks === undefined || lacksNothing(lacks)) return [];
  const { projects, others } = lacks;
  return [
    [
      "lacks",
      objectText([
        ["projects", textsText(projects)],
        ["others", String(others)],
      ]),
    ],
  ];
}

function laterTexts(later: SessionTopicsLater | undefined): Field[] {
  if (later === undefined || later.topics.length === 0) return [];
  const { topics, retry_after_ms } = later;
  return [
    [
      "later",
      objectText([
        ["topics", textsText(topics)],
        ["retry_after_ms", number(retry_after_ms)],
      ]),
    ],
  ];
}

type ResultField<Result> = Result extends unknown ? Exclude<keyof Result, "status"> : never;

const RESULT_FIELDS: Readonly<
  Record<ResultField<SessionListResult>, readonly SessionListStatus[]>
> = {
  list: ["stored", "changed"],
  context_id: ["changed"],
  lacks: ["changed", "no_list"],
  came_by: ["no_list"],
  gap: ["stored", "changed"],
  last_write: ["no_list"],
  added: ["stored"],
  refused: ["stored"],
  later: ["stored"],
  replaced: ["stored"],
  path_change_saved: ["stored"],
};

function resultText(result: SessionListResult): string {
  const given: { readonly [field: string]: unknown } = result;
  for (const [field, statuses] of Object.entries(RESULT_FIELDS)) {
    if (given[field] !== undefined && !statuses.includes(result.status)) {
      throw new Error(`${field} beside the status ${result.status}`);
    }
  }
  return objectText([
    ["status", quoted(result.status)],
    ...("list" in result && result.list !== undefined
      ? ([["list", listText(result.list)]] as const)
      : []),
    ...(result.status === "changed" ? ([["context_id", quoted(result.context_id)]] as const) : []),
    ...(result.status === "no_list"
      ? ([["last_write", orNull(result.last_write, quoted)]] as const)
      : []),
    ...("lacks" in result ? lacksTexts(result.lacks) : []),
    ...(result.status === "no_list" ? present("came_by", result.came_by, number) : []),
    ...(result.status === "stored"
      ? ([
          ["added", textsText(result.added)],
          [
            "refused",
            list(
              result.refused.map(({ topic, reason, instead }) =>
                objectText([
                  ["topic", quoted(topic)],
                  ["reason", quoted(reason)],
                  ...present("instead", instead, quoted),
                ])
              )
            ),
          ],
          ...laterTexts(result.later),
          ...present("replaced", result.replaced, (replaced) => mapText(replaced, replacedText)),
          ...present("gap", result.gap, sessionMailPageGapText),
          ...present("path_change_saved", result.path_change_saved, quoted),
        ] as const)
      : []),
    ...(result.status === "changed" ? present("gap", result.gap, sessionMailPageGapText) : []),
  ]);
}

export function decodeSessionListAnswer(
  body: string | Uint8Array
): SessionCallAnswer<SessionListResult> {
  return readAnswer("session list answer", body, readResult);
}

export function encodeSessionListAnswer(answer: SessionCallAnswer<SessionListResult>): string {
  return checked(answerText(answer, resultText), decodeSessionListAnswer);
}
