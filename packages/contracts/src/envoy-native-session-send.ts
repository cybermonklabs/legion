import { decodeEnvelope, type Envelope } from "./envelope";
import { COPY_TEXT_MAX_BYTES } from "./envoy-native-copy";
import { NATS_MSG_ID_HEADER, type NativeHeaders } from "./envoy-native-frames";
import {
  type CanonicalScope,
  decodeRoleSendAnswer,
  encodeRoleSendRequest,
  type RoleDeliveryMode,
  type RoleSendAnswer,
  type RoleSendHolder,
  ROLE_SERVICE_REQUEST_MAX_BYTES,
  roleScopeMaySend,
  roleSendRequestBytes,
  roleSendSubject,
} from "./envoy-native-role-service";
import { isNativeSessionId, isSubjectToken, roleMailboxSubject } from "./envoy-native-subjects";
import { isTaskSubagentAddress, taskSubagentOwner } from "./envoy-native-task-subagent";
import { isRandomId, isWellFormedText, objectText, quoted, textBytes } from "./envoy-native-text";
import { tokenAnswerContextId } from "./envoy-native-token";
import { goTrimSpace } from "./go-blank";
import { agentSubject, NO_PROJECT, roleSubject, SUBJECT_MAX_BYTES } from "./subject";

/** The stream that takes a message to an agent, and the header by which a send asks for it. */
export const SESSION_SEND_STREAM = "ENVOY_NOTIFICATIONS";
export const NATS_EXPECTED_STREAM_HEADER = "Nats-Expected-Stream";

/** How long a program waits for the answer to one try. Without one it keeps the message and tries again. */
export const SESSION_SEND_ANSWER_WAIT_MS = 10_000;
/** The pause after the first try without an answer. Each later pause is twice as long, up to the most. */
export const SESSION_SEND_PAUSE_FIRST_MS = 1_000;
export const SESSION_SEND_PAUSE_MAX_MS = 30_000;
/** How long a program that closes goes on trying to store what it keeps. Its caller can name a shorter time. */
export const SESSION_SEND_CLOSE_WAIT_MS = 660_000;
/** What a program keeps at most. It refuses a message that finds no room, and drops none that it keeps. */
export const SESSION_SEND_KEPT_MAX = 1_000;
export const SESSION_SEND_KEPT_MAX_BYTES = 16_777_216;
/** The most bytes of the key by which a sender names its message, such as the one of an earlier try. */
export const SESSION_SEND_KEY_MAX_BYTES = 256;

/**
 * Why a message is not stored and never will be: no program sends it again. The first seven are the form's
 * own, before anything goes out. `outside_grant` and `uncaptured` are the hub's word, `role_service` is a
 * request that the role service does not take, and `full` and `closing` are the program's.
 *
 * A message to a role is also refused for a reason of `ROLE_SEND_REFUSALS` or `ROLE_ENDED_REASONS`, in the
 * role service's word. `too_large` is the same word in both.
 */
export const SESSION_SEND_REFUSALS = [
  "sender",
  "not_allowed",
  "project",
  "target",
  "message",
  "id",
  "too_large",
  "outside_grant",
  "uncaptured",
  "role_service",
  "full",
  "closing",
] as const;
export type SessionSendRefusal = (typeof SESSION_SEND_REFUSALS)[number];

/**
 * Why nobody knows yet whether a message is stored: the program keeps it and sends the same bytes again under
 * the same id. An answer that says to wait has the role service's word, one of `ROLE_UNAVAILABLE_REASONS`.
 */
export const SESSION_SEND_WAITS = [
  "unavailable",
  "stream_full",
  "no_leader",
  "unconfirmed",
  "in_process",
  "stream_error",
  "no_acknowledgement",
  "service_error",
] as const;
export type SessionSendWait = (typeof SESSION_SEND_WAITS)[number];

/** The first words of the two lines that a program writes to its log, which an alert counts. */
export const SESSION_SEND_LINES = {
  kept: "Envoy send kept:",
  stored: "Envoy send stored:",
} as const;

/** The line for a message that the program begins to keep, or that is stored after the program kept it. */
export function sessionSendLine(state: keyof typeof SESSION_SEND_LINES, id: string): string {
  return `${SESSION_SEND_LINES[state]} ${id}`;
}

/** A message that the form does not take. Nothing of it went out. `message` never holds the message's text. */
export class SessionSendRefused extends Error {
  constructor(
    readonly reason: SessionSendRefusal,
    fault: string
  ) {
    super(`session send: ${reason}: ${fault}`);
  }
}

/**
 * The session that sends. `rights` is the authority of its token. `subagent` is the address of its task
 * subagent where that one speaks.
 *
 * The rest is what the reader sees of the sender. A message says it only where its subject names every project
 * of the rights, so that whoever copies it can keep the name of a private project from a reader.
 */
export interface SessionSender {
  readonly session: string;
  readonly subagent?: string;
  readonly rights: CanonicalScope;
  readonly machine?: string;
  readonly cwd?: string;
  readonly title?: string;
  readonly roles?: readonly string[];
}

/** What the agent says. `payload` stands beside the text, such as a delivery mode. */
export interface SessionSendText {
  readonly text: string;
  readonly payload?: string;
  readonly in_reply_to?: string;
  readonly supersedes?: string;
  readonly urgency?: Envelope["urgency"];
  readonly expects_reply?: Envelope["expects_reply"];
  readonly expires_at?: number;
}

/**
 * The names of one message. `id` is random, 32 lowercase hexadecimal digits, and stays with the message for
 * every try: the stream drops a second message with it for 72 hours, and nobody else can know it before the
 * first is stored. `key` is the sender's own name for the message, and `id` where it has none. `at` is the
 * time in milliseconds.
 */
export interface SessionSendNames {
  readonly id: string;
  readonly key?: string;
  readonly at: number;
}

/** One message as it goes out, the same bytes at every try. */
export interface SessionSend {
  readonly id: string;
  readonly publication_id: string;
  readonly subject: string;
  readonly headers: NativeHeaders;
  readonly body: string;
}

const SUMMARY_MAX = 160;
const CONTROL = /\p{Cc}/u;
const TAKEOVER_TARGET = "takeover";

/** The first line of `text` that is not blank, at most 160 characters with the ellipsis. */
export function oneLineSummary(text: string): string {
  const line = text
    .split("\n")
    .map((part) => part.replace(/^[ \t\r]+/, ""))
    .find((part) => goTrimSpace(part) !== "");
  if (line === undefined) return "";
  const characters = [...line];
  return characters.length <= SUMMARY_MAX
    ? line
    : `${characters.slice(0, SUMMARY_MAX - 1).join("")}…`;
}

function refused(reason: SessionSendRefusal, fault: string): never {
  throw new SessionSendRefused(reason, fault);
}

function checkSender(sender: SessionSender): void {
  if (!isNativeSessionId(sender.session)) {
    refused("sender", "the session id is none of the native path");
  }
  if (sender.subagent !== undefined && taskSubagentOwner(sender.subagent) !== sender.session) {
    refused("sender", "the subagent is none of the session");
  }
  if (!roleScopeMaySend(sender.rights)) refused("not_allowed", "the token gives no right to send");
}

function keyOf(names: SessionSendNames): string {
  if (!isRandomId(names.id)) refused("id", "the id is not 32 lowercase hexadecimal digits");
  const key = names.key ?? names.id;
  if (
    !isWellFormedText(key) ||
    goTrimSpace(key) === "" ||
    CONTROL.test(key) ||
    textBytes(key).length > SESSION_SEND_KEY_MAX_BYTES
  ) {
    refused(
      "id",
      `the key is blank, has a control character or is over ${SESSION_SEND_KEY_MAX_BYTES} bytes`
    );
  }
  return key;
}

function projectOf(rights: CanonicalScope, named: string | undefined): string {
  if (named === undefined) {
    return (rights.projects.length === 1 ? rights.projects[0] : undefined) ?? NO_PROJECT;
  }
  if (named !== NO_PROJECT && !rights.projects.includes(named)) {
    refused("project", "the token does not name the project");
  }
  return named;
}

function stampOf(sender: SessionSender, project: string): string {
  const fields: [string, string][] = [["session_id", quoted(sender.session)]];
  if (sender.rights.projects.every((own) => own === project)) {
    if (sender.machine) fields.push(["machine", quoted(sender.machine)]);
    if (sender.cwd) fields.push(["cwd", quoted(sender.cwd)]);
    if (sender.title) fields.push(["title", quoted(sender.title)]);
    if (sender.roles?.length) fields.push(["roles", JSON.stringify(sender.roles)]);
  }
  return objectText(fields);
}

function envelopeText(
  sender: SessionSender,
  said: SessionSendText,
  names: SessionSendNames,
  topic: string,
  dedupeKey: string,
  stamp: string
): string {
  const summary = oneLineSummary(said.text);
  const payload = said.payload ?? (said.text === summary ? "" : said.text);
  const fields: [string, string][] = [
    ["event_id", quoted(names.id)],
    ["source", quoted("agent")],
    ["source_event_id", quoted(names.id)],
    ["source_session", quoted(sender.subagent ?? sender.session)],
    ["topic", quoted(topic)],
    ["dedupe_key", quoted(dedupeKey)],
    ["issued_at", JSON.stringify(names.at)],
  ];
  if (said.expires_at !== undefined) {
    fields.push(["expires_at", JSON.stringify(said.expires_at)]);
  }
  fields.push(["payload_summary", quoted(summary)]);
  if (payload !== "") fields.push(["payload", quoted(payload)]);
  fields.push(["trace_id", quoted(names.id)], ["sender", stamp]);
  for (const name of ["in_reply_to", "supersedes"] as const) {
    const value = said[name];
    if (value) fields.push([name, quoted(value)]);
  }
  if (said.urgency !== undefined) fields.push(["urgency", quoted(said.urgency)]);
  if (said.expects_reply !== undefined) {
    fields.push(["expects_reply", JSON.stringify(said.expects_reply)]);
  }
  const text = objectText(fields);
  const words = [
    said.text,
    payload,
    said.in_reply_to,
    said.supersedes,
    sender.machine,
    sender.cwd,
    sender.title,
  ];
  if (![...words, ...(sender.roles ?? [])].every((word) => isWellFormedText(word ?? ""))) {
    refused("message", "a text of it has no UTF-8 encoding");
  }
  try {
    decodeEnvelope(text);
  } catch {
    refused("message", "no reader takes the envelope");
  }
  return text;
}

/**
 * A message to an agent, which the session stores in the log itself. `to.project` is one of the session's own
 * projects or `_`. Where the caller names none it is the only project of the session's rights, and `_` for a
 * session with none or with several. It changes nothing for the agent that gets the message.
 *
 * It refuses a message whose reader could not be handed it whole: what counts is its text as the one JSON
 * string of a mailbox copy, at most `COPY_TEXT_MAX_BYTES`.
 */
export function agentSend(
  sender: SessionSender,
  to: { readonly session: string; readonly project?: string },
  said: SessionSendText,
  names: SessionSendNames
): SessionSend {
  checkSender(sender);
  const key = keyOf(names);
  const project = projectOf(sender.rights, to.project);
  const target = to.session;
  const ofSubagent = isTaskSubagentAddress(target);
  if (
    !isSubjectToken(target) ||
    target === TAKEOVER_TARGET ||
    (ofSubagent && taskSubagentOwner(target) === undefined)
  ) {
    refused("target", "the target is no address of an agent");
  }
  const subject = agentSubject(project, target);
  if (textBytes(subject).length > SUBJECT_MAX_BYTES) refused("target", "the address is too long");
  const dedupeKey = `agent.${target}.${key}`;
  const body = envelopeText(sender, said, names, subject, dedupeKey, stampOf(sender, project));
  const bytes = textBytes(quoted(body)).length;
  if (bytes > COPY_TEXT_MAX_BYTES) {
    refused("too_large", `${bytes} bytes as its reader gets it, more than ${COPY_TEXT_MAX_BYTES}`);
  }
  const publication_id = `${dedupeKey}:${subject}:${names.id}`;
  return {
    id: names.id,
    publication_id,
    subject,
    headers: [
      [NATS_MSG_ID_HEADER, publication_id],
      [NATS_EXPECTED_STREAM_HEADER, SESSION_SEND_STREAM],
    ],
    body,
  };
}

/**
 * A message to a role, which the session asks the role service to store. The service judges the role's project
 * by the session's rights, and writes the sender, the times and the ids of the message itself.
 */
export function roleSend(
  sender: SessionSender,
  to: {
    readonly project: string;
    readonly role: string;
    readonly delivery_mode?: RoleDeliveryMode;
  },
  said: SessionSendText,
  names: SessionSendNames
): SessionSend {
  checkSender(sender);
  if (sender.subagent !== undefined) refused("sender", "a subagent sends to no role");
  const publication_id = `publish.${keyOf(names)}`;
  try {
    roleMailboxSubject(to.project, to.role);
  } catch {
    refused("target", "the project and the role name no mailbox of a role");
  }
  const topic = roleSubject(to.project, to.role);
  const stamp = objectText([["session_id", quoted(sender.session)]]);
  const request = {
    publication_id,
    role: to.role,
    project: to.project,
    projects: to.project === NO_PROJECT ? [] : [to.project],
    envelope: envelopeText(sender, said, names, topic, publication_id, stamp),
    delivery_mode: to.delivery_mode ?? "ordinary",
    authority: { scope: sender.rights },
  };
  const bytes = roleSendRequestBytes(request);
  if (bytes > ROLE_SERVICE_REQUEST_MAX_BYTES) {
    refused("too_large", `a request of ${bytes} bytes, more than ${ROLE_SERVICE_REQUEST_MAX_BYTES}`);
  }
  const body = encodeRoleSendRequest(request);
  const context = tokenAnswerContextId(sender.rights, sender.session);
  return {
    id: names.id,
    publication_id,
    subject: roleSendSubject("session", sender.session, context),
    headers: [],
    body,
  };
}

/** What came back for one try: the NATS status of an answer without a body, or a service's error code. */
export interface SessionSendReply {
  readonly status?: string;
  readonly error_code?: string;
  readonly body: string;
}

/**
 * What became of one try. After `stored` and `refused` the program forgets the message. After `again` it keeps
 * it, and waits at least `after_ms` where that is not 0. `repeat` says that an earlier try had stored it.
 */
export type SessionSendOutcome =
  | {
      readonly outcome: "stored";
      readonly repeat?: true;
      readonly sequence?: bigint;
      readonly event_id?: string;
      readonly holder?: RoleSendHolder;
    }
  | { readonly outcome: "refused"; readonly reason: string; readonly holder?: RoleSendHolder }
  | { readonly outcome: "again"; readonly reason: string; readonly after_ms: number };

const again = (reason: string, after_ms = 0): SessionSendOutcome => ({
  outcome: "again",
  reason,
  after_ms,
});

const NO_RESPONDERS = "503";
const LIMITS_REACHED = [
  "maximum messages exceeded",
  "maximum bytes exceeded",
  "maximum messages per subject exceeded",
];

/** What JetStream's error `code` with its `description` means for a publish: a refusal, or a wait. */
export function publishErrorReason(
  code: number,
  description: string
): { readonly refused: SessionSendRefusal } | { readonly wait: SessionSendWait } {
  switch (code) {
    case 10054:
    case 10097:
      return { refused: "too_large" };
    case 10060:
      return { refused: "uncaptured" };
    case 10077:
      if (description === "message too large") return { refused: "too_large" };
      return { wait: LIMITS_REACHED.includes(description) ? "stream_full" : "stream_error" };
    case 10158:
      return { wait: "in_process" };
    default:
      return { wait: "stream_error" };
  }
}

/** Reads the stream's answer to `agentSend`. An answer that is not the stream's says nothing of the message. */
export function agentSendOutcome(reply: SessionSendReply): SessionSendOutcome {
  if (reply.status === NO_RESPONDERS && reply.body === "") return again("unconfirmed");
  let answer: { stream?: unknown; seq?: unknown; duplicate?: unknown; error?: unknown } | null;
  try {
    answer = JSON.parse(reply.body);
  } catch {
    return again("no_acknowledgement");
  }
  if (typeof answer !== "object" || answer === null) return again("no_acknowledgement");
  if (answer.error !== undefined) {
    const { err_code: code, description } = (answer.error ?? {}) as Record<string, unknown>;
    const reason = publishErrorReason(
      typeof code === "number" ? code : 0,
      typeof description === "string" ? description : ""
    );
    return "refused" in reason
      ? { outcome: "refused", reason: reason.refused }
      : again(reason.wait);
  }
  const { stream, seq } = answer;
  if (stream !== SESSION_SEND_STREAM || !Number.isSafeInteger(seq) || (seq as number) < 1) {
    return again("no_acknowledgement");
  }
  return {
    outcome: "stored",
    sequence: BigInt(seq as number),
    ...(answer.duplicate === true && { repeat: true }),
  };
}

const REFUSED_REQUEST = ["400", "403", "409"];

/** Reads the role service's answer to `roleSend`. An answer about another message says nothing of this one. */
export function roleSendOutcome(
  publicationId: string,
  reply: SessionSendReply
): SessionSendOutcome {
  if (reply.error_code !== undefined) {
    return REFUSED_REQUEST.includes(reply.error_code)
      ? { outcome: "refused", reason: "role_service" }
      : again("service_error");
  }
  if (reply.status === NO_RESPONDERS && reply.body === "") return again("unconfirmed");
  let answer: RoleSendAnswer;
  try {
    answer = decodeRoleSendAnswer(reply.body);
  } catch {
    return again("no_acknowledgement");
  }
  if (answer.publication_id !== publicationId) return again("no_acknowledgement");
  switch (answer.outcome) {
    case "delivered":
      return {
        outcome: "stored",
        event_id: answer.event_id,
        ...(answer.holder && { holder: answer.holder }),
      };
    case "stored":
      return { outcome: "stored", event_id: answer.event_id };
    case "unavailable":
      return again(answer.reason ?? "unavailable", answer.retry_after_ms);
    case "refused":
      return {
        outcome: "refused",
        reason: answer.reason,
        ...(answer.holder && { holder: answer.holder }),
      };
    case "ended":
      return { outcome: "refused", reason: answer.reason };
  }
}

/** The pause before the next try, after `tries` tries without a word and an answer that asked for `after_ms`. */
export function sessionSendPauseMs(tries: number, after_ms = 0): number {
  const own = SESSION_SEND_PAUSE_FIRST_MS * 2 ** (Math.max(tries, 1) - 1);
  return Math.max(Math.min(own, SESSION_SEND_PAUSE_MAX_MS), after_ms);
}

/** Whether a program that has `kept` messages of `keptBytes` bytes in all has room for one of `bytes` more. */
export function sessionSendFits(kept: number, keptBytes: number, bytes: number): boolean {
  return kept < SESSION_SEND_KEPT_MAX && keptBytes + bytes <= SESSION_SEND_KEPT_MAX_BYTES;
}
