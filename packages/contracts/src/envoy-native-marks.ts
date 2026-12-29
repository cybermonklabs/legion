import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  JSON_SEQUENCE_MAX,
  PROJECT_KEY_MAX_BYTES,
  STREAM_ID_MAX_BYTES,
} from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import { isRandomId, RANDOM_ID_HEX_LENGTH } from "./envoy-native-text";

/** The bucket of the marks and of each owner's `complete` key. The two answers and the projects
 *  lie in the stores of the services that write them. */
export const MARKS_BUCKET = "envoy_session_marks";
/** Fan-out's own bucket, which holds its answers and the projects among its other keys. */
export const FANOUT_BUCKET = "envoy_fanout";

/** The keys that name an owner and a session, by their first token. `complete` names an owner alone. */
export const MARK_SESSION_KEY_KINDS = ["mark", "mail", "projects", "roles"] as const;
export type MarkSessionKeyKind = (typeof MARK_SESSION_KEY_KINDS)[number];
export const MARK_COMPLETE_KEY_KIND = "complete";

export const MARK_STATES = ["stands", "ended"] as const;
export type MarkState = (typeof MARK_STATES)[number];
/** Why a mark ended: its agent runs again, its owner gave the suspend up or deleted the agent, an
 *  operator ended it, the session's own end, or its move to another listener. */
export const MARK_END_REASONS = [
  "resumed",
  "gave_up",
  "deleted",
  "operator",
  "session",
  "moved",
] as const;
export type MarkEndReason = (typeof MARK_END_REASONS)[number];

/** What a service answers about a mark: nothing waits, something waits, or the mark keeps nothing. */
export const ANSWER_STATES = ["none", "waits", "refused"] as const;
export type AnswerState = (typeof ANSWER_STATES)[number];
/** Why fan-out refuses a mark: its owner is not the one that the session signed in with. */
export const ANSWER_REFUSAL_REASONS = ["not_owner"] as const;
export type AnswerRefusalReason = (typeof ANSWER_REFUSAL_REASONS)[number];

/** How long an end stays in the store: the `Nats-TTL` of its write. */
export const MARK_ENDED_TTL_SECONDS = 259_200;

export const MARK_OWNER_MAX_BYTES = 64;
export const MARK_OWNER_PATTERN = new RegExp(`^[a-z0-9-]{1,${MARK_OWNER_MAX_BYTES}}$`);
/** The label of the session's machine and its title, in UTF-8 bytes. A session without one has the
 *  empty text. */
export const MARK_HOST_MAX_BYTES = 64;
export const MARK_TITLE_MAX_BYTES = 256;
export const MARK_PROJECTS_MAX = 64;

const CANONICAL_TIME_MAX_BYTES = "9999-12-31T23:59:59.999999999Z".length;
const NUMBER = String(JSON_SEQUENCE_MAX).length;
const quoted = (bytes: number) => bytes + 2;
const textJson = (bytes: number) => 2 * bytes + 2;
const longest = (words: readonly string[]) => Math.max(...words.map((word) => word.length));
const member = (name: string, valueBytes: number) => quoted(name.length) + 1 + valueBytes;
const object = (...members: number[]) =>
  2 + members.reduce((sum, bytes) => sum + bytes, 0) + members.length - 1;

const ID = quoted(RANDOM_ID_HEX_LENGTH);
const TIME = quoted(CANONICAL_TIME_MAX_BYTES);
const STORE = quoted(STREAM_ID_MAX_BYTES);

/** The encoded size of each value's largest vector, every field at its bound. */
export const MARK_MAX_BYTES = object(
  member("state", quoted("ended".length)),
  member("id", ID),
  member("at", TIME),
  member("host", textJson(MARK_HOST_MAX_BYTES)),
  member("title", textJson(MARK_TITLE_MAX_BYTES)),
  member("reason", quoted(longest(MARK_END_REASONS)))
);
export const COMPLETE_MAX_BYTES = object(
  member("store", STORE),
  member("owner_gone", "true".length)
);
export const ANSWER_MAX_BYTES = Math.max(
  object(
    member("id", ID),
    member("state", quoted("none".length)),
    member("up_to", object(member("copy", NUMBER), member("stores", ID)))
  ),
  object(member("id", ID), member("state", quoted("waits".length)), member("since", TIME)),
  object(
    member("id", ID),
    member("state", quoted("refused".length)),
    member("reason", quoted(longest(ANSWER_REFUSAL_REASONS)))
  )
);
export const PROJECTS_MAX_BYTES = object(
  member("id", ID),
  member("projects", 2 + MARK_PROJECTS_MAX * quoted(PROJECT_KEY_MAX_BYTES) + MARK_PROJECTS_MAX - 1)
);

export type Mark = {
  readonly id: string;
  /** When the agent was suspended, or when its mark ended. A mark that its owner writes again after
   *  a loss of the store keeps the time of the suspend. */
  readonly at: string;
  /** The label of the machine under which Dispatch groups the session. */
  readonly host: string;
  /** At most MARK_TITLE_MAX_BYTES bytes: the owner cuts a longer title at a whole character. */
  readonly title: string;
} & ({ readonly state: "stands" } | { readonly state: "ended"; readonly reason: MarkEndReason });

export interface Complete {
  /** The identity of the store of marks in which every mark of the owner is right. */
  readonly store: string;
  /** An operator wrote the key for an owner that never comes back: the answers to its marks go too,
   *  unless a mark stands or cannot be read. An owner that comes back writes the key without it. */
  readonly owner_gone?: true;
}

/** One copy: its number, and a digest of the stores under which the answer holds, in 32 lowercase
 *  hexadecimal characters: the mailbox, the log and the store of session records. Fan-out alone reads
 *  `stores`. */
export interface MailCopy {
  readonly copy: number;
  readonly stores: string;
}

/** An answer to the mark with this id. Fan-out's "none" names the copy up to which it holds; the
 *  role service's names none. */
export type Answer = { readonly id: string } & (
  | { readonly state: "none"; readonly up_to?: MailCopy }
  | { readonly state: "waits"; readonly since: string }
  | { readonly state: "refused"; readonly reason: AnswerRefusalReason }
);

export interface Projects {
  readonly id: string;
  readonly projects: readonly string[];
}

export type MarkKeyName =
  | { readonly kind: MarkSessionKeyKind; readonly owner: string; readonly session: string }
  | { readonly kind: typeof MARK_COMPLETE_KEY_KIND; readonly owner: string };

/** The parts of one of the five keys; undefined for every other text. */
export function parseMarkKey(key: string): MarkKeyName | undefined {
  const [kind = "", owner = "", session, ...rest] = key.split(".");
  if (rest.length > 0 || !MARK_OWNER_PATTERN.test(owner)) return undefined;
  if (kind === MARK_COMPLETE_KEY_KIND) return session === undefined ? { kind, owner } : undefined;
  if (!(MARK_SESSION_KEY_KINDS as readonly string[]).includes(kind)) return undefined;
  if (session === undefined || !isNativeSessionId(session)) return undefined;
  return { kind: kind as MarkSessionKeyKind, owner, session };
}

function keyOf(...tokens: string[]): string {
  const key = tokens.join(".");
  if (parseMarkKey(key) === undefined) {
    throw new TypeError(`${JSON.stringify(key)} is no key of a mark`);
  }
  return key;
}

export const markKey = (owner: string, session: string): string => keyOf("mark", owner, session);
export const completeKey = (owner: string): string => keyOf(MARK_COMPLETE_KEY_KIND, owner);
export const mailKey = (owner: string, session: string): string => keyOf("mail", owner, session);
export const projectsKey = (owner: string, session: string): string =>
  keyOf("projects", owner, session);
export const rolesKey = (owner: string, session: string): string => keyOf("roles", owner, session);

const readId = (reader: RecordReader): string => reader.matching("id", isRandomId, "a random id");

export function decodeMark(body: string | Uint8Array): Mark {
  const reader = RecordReader.parse("mark", body, MARK_MAX_BYTES);
  const state = reader.oneOf("state", MARK_STATES);
  reader.keys(["state", "id", "at", "host", "title", ...(state === "ended" ? ["reason"] : [])]);
  const mark = {
    id: readId(reader),
    at: reader.time("at"),
    host: reader.text("host", MARK_HOST_MAX_BYTES),
    title: reader.text("title", MARK_TITLE_MAX_BYTES),
  };
  return state === "stands"
    ? { state, ...mark }
    : { state, ...mark, reason: reader.oneOf("reason", MARK_END_REASONS) };
}

export function encodeMark(mark: Mark): string {
  const { state, id, at, host, title } = mark;
  return checked(
    { state, id, at, host, title, ...(mark.state === "ended" ? { reason: mark.reason } : {}) },
    decodeMark
  );
}

export function decodeComplete(body: string | Uint8Array): Complete {
  const reader = RecordReader.parse("complete", body, COMPLETE_MAX_BYTES);
  const store = reader.keys(["store"], ["owner_gone"]).streamIdentity("store");
  if (!reader.has("owner_gone")) return { store };
  if (!reader.boolean("owner_gone")) reader.fail("owner_gone is false: leave it out");
  return { store, owner_gone: true };
}

export function encodeComplete({ store, owner_gone }: Complete): string {
  return checked(owner_gone === undefined ? { store } : { store, owner_gone }, decodeComplete);
}

export function decodeAnswer(body: string | Uint8Array): Answer {
  const reader = RecordReader.parse("answer", body, ANSWER_MAX_BYTES);
  const state = reader.oneOf("state", ANSWER_STATES);
  switch (state) {
    case "none": {
      const id = readId(reader.keys(["id", "state"], ["up_to"]));
      if (!reader.has("up_to")) return { id, state };
      const upTo = reader.object("up_to").keys(["copy", "stores"]);
      return {
        id,
        state,
        up_to: {
          copy: upTo.integer("copy"),
          stores: upTo.matching("stores", isRandomId, "a digest"),
        },
      };
    }
    case "waits":
      reader.keys(["id", "state", "since"]);
      return { id: readId(reader), state, since: reader.time("since") };
    case "refused":
      reader.keys(["id", "state", "reason"]);
      return {
        id: readId(reader),
        state,
        reason: reader.oneOf("reason", ANSWER_REFUSAL_REASONS),
      };
  }
}

export function encodeAnswer(answer: Answer): string {
  const { id, state } = answer;
  switch (answer.state) {
    case "none":
      return checked(
        answer.up_to === undefined
          ? { id, state }
          : { id, state, up_to: { copy: answer.up_to.copy, stores: answer.up_to.stores } },
        decodeAnswer
      );
    case "waits":
      return checked({ id, state, since: answer.since }, decodeAnswer);
    default:
      return checked({ id, state, reason: answer.reason }, decodeAnswer);
  }
}

export function decodeProjects(body: string | Uint8Array): Projects {
  const reader: RecordReader = RecordReader.parse("projects", body, PROJECTS_MAX_BYTES).keys([
    "id",
    "projects",
  ]);
  const id = readId(reader);
  const projects = reader.array("projects").map((value) => {
    if (typeof value !== "string" || !PROJECT_KEY_PATTERN.test(value)) {
      reader.fail("projects holds what is not a project key");
    }
    return value;
  });
  if (projects.length > MARK_PROJECTS_MAX) {
    reader.fail(`projects lists more than ${MARK_PROJECTS_MAX} keys`);
  }
  projects.forEach((key, i) => {
    if (i > 0 && key <= (projects[i - 1] as string)) {
      reader.fail("projects is not sorted, or names a project two times");
    }
  });
  return { id, projects };
}

export function encodeProjects({ id, projects }: Projects): string {
  return checked({ id, projects: [...projects].sort() }, decodeProjects);
}

function checked(wire: Record<string, unknown>, decode: (body: string) => unknown): string {
  const text = JSON.stringify(wire);
  decode(text);
  return text;
}
