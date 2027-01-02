import { decodeEnvelope, type Envelope } from "./envelope";
import { COPY_TEXT_MAX_BYTES } from "./envoy-native-copy";
import { frameDeliveryMode } from "./envoy-native-delivery-mode";
import { NATS_MSG_ID_HEADER, type NativeHeaders } from "./envoy-native-frames";
import {
  type CanonicalScope,
  decodeRoleSendAnswer,
  encodeRoleSendRequest,
  ROLE_PASS_WAIT_MS,
  ROLE_SERVICE_REQUEST_MAX_BYTES,
  type RoleDeliveryMode,
  type RoleSendAnswer,
  type RoleSendHolder,
  roleScopeMaySend,
  roleSendRequestBytes,
  roleSendSubject,
} from "./envoy-native-role-service";
import {
  isNativeSessionId,
  isSubjectToken,
  roleMailboxSubject,
  sessionSendSubjectMaxBytes,
} from "./envoy-native-subjects";
import { isTaskSubagentAddress, taskSubagentOwner } from "./envoy-native-task-subagent";
import { isRandomId, isWellFormedText, objectText, quoted, textBytes } from "./envoy-native-text";
import { tokenAnswerContextId } from "./envoy-native-token";
import { goTrimSpace } from "./go-blank";
import { PROGRAM_TOPIC_PREFIX } from "./publisher-source";
import { agentSubject, NO_PROJECT, roleSubject } from "./subject";

export const SESSION_SEND_STREAM = "ENVOY_NOTIFICATIONS";
export const NATS_EXPECTED_STREAM_HEADER = "Nats-Expected-Stream";

export const TEAM_TOPIC_PREFIX = "notifications.team.";

export const SESSION_SEND_ANSWER_WAIT_MS = ROLE_PASS_WAIT_MS + 1_000;
export const SESSION_SEND_PAUSE_FIRST_MS = 1_000;
export const SESSION_SEND_PAUSE_MAX_MS = 30_000;
export const SESSION_SEND_CLOSE_WAIT_MS = 660_000;
export const SESSION_SEND_KEPT_MAX = 1_000;
export const SESSION_SEND_KEPT_MAX_BYTES = 16_777_216;
export const SESSION_SEND_KEY_MAX_BYTES = 256;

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

export const SESSION_SEND_WAITS = [
  "unavailable",
  "stream_full",
  "unconfirmed",
  "in_process",
  "stream_error",
  "no_acknowledgement",
  "service_error",
] as const;
export type SessionSendWait = (typeof SESSION_SEND_WAITS)[number];

export const SESSION_SEND_LINES = {
  kept: "Envoy send kept:",
  stored: "Envoy send stored:",
} as const;

export function sessionSendLine(state: keyof typeof SESSION_SEND_LINES, id: string): string {
  return `${SESSION_SEND_LINES[state]} ${id}`;
}

export class SessionSendRefused extends Error {
  constructor(
    readonly reason: SessionSendRefusal,
    fault: string
  ) {
    super(`session send: ${reason}: ${fault}`);
  }
}

export interface SessionSender {
  readonly session: string;
  readonly subagent?: string;
  readonly rights: CanonicalScope;
  readonly machine?: string;
  readonly cwd?: string;
  readonly title?: string;
  readonly roles?: readonly string[];
}

export interface SessionSendText {
  readonly text: string;
  readonly in_reply_to?: string;
  readonly supersedes?: string;
  readonly urgency?: Envelope["urgency"];
  readonly expects_reply?: Envelope["expects_reply"];
  readonly expires_at?: number;
}

export interface SessionSendNames {
  readonly id: string;
  readonly key?: string;
  readonly at: number;
}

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

function payloadOf(text: string): string {
  return text === oneLineSummary(text) ? "" : text;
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

export function storesOwnSends(rights: CanonicalScope): boolean {
  return roleScopeMaySend(rights) && rights.member === "full";
}

function checkOwnSender(sender: SessionSender): void {
  checkSender(sender);
  if (!storesOwnSends(sender.rights)) {
    refused("not_allowed", "only the session of a full member stores its own messages");
  }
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

function wordsOf(value: string): string {
  if (!isWellFormedText(value)) refused("message", "a text of it has no UTF-8 encoding");
  return quoted(value);
}

function stampOf(sender: SessionSender, project: string): string {
  const fields: [string, string][] = [["session_id", quoted(sender.session)]];
  if (sender.rights.projects.every((own) => own === project)) {
    for (const name of ["machine", "cwd", "title"] as const) {
      const value = sender[name];
      if (value && isWellFormedText(value)) fields.push([name, quoted(value)]);
    }
    if (sender.roles?.length) fields.push(["roles", `[${sender.roles.map(wordsOf).join(",")}]`]);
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
  const payload = payloadOf(said.text);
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
  fields.push(["payload_summary", wordsOf(oneLineSummary(said.text))]);
  if (payload !== "") fields.push(["payload", wordsOf(payload)]);
  fields.push(["trace_id", quoted(names.id)], ["sender", stamp]);
  for (const name of ["in_reply_to", "supersedes"] as const) {
    const value = said[name];
    if (value) fields.push([name, wordsOf(value)]);
  }
  if (said.urgency !== undefined) fields.push(["urgency", quoted(said.urgency)]);
  if (said.expects_reply !== undefined) {
    fields.push(["expects_reply", JSON.stringify(said.expects_reply)]);
  }
  const text = objectText(fields);
  try {
    decodeEnvelope(text);
  } catch {
    refused("message", "no reader takes the envelope");
  }
  return text;
}

function deliveryModeOf(said: SessionSendText): string {
  try {
    return frameDeliveryMode(payloadOf(said.text));
  } catch {
    return refused("message", "its delivery mode cannot be read");
  }
}

function storedSend(
  sender: SessionSender,
  said: SessionSendText,
  names: SessionSendNames,
  project: string,
  subject: string,
  dedupeKey: string
): SessionSend {
  if (textBytes(subject).length > sessionSendSubjectMaxBytes(sender.session)) {
    refused("target", "the address is too long");
  }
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

export function agentSend(
  sender: SessionSender,
  to: { readonly session: string; readonly project?: string },
  said: SessionSendText,
  names: SessionSendNames
): SessionSend {
  checkOwnSender(sender);
  const key = keyOf(names);
  const project = projectOf(sender.rights, to.project);
  const target = to.session;
  const toSubagent = isTaskSubagentAddress(target);
  if (
    !isSubjectToken(target) ||
    target === TAKEOVER_TARGET ||
    (toSubagent && !isSubjectToken(taskSubagentOwner(target) ?? ""))
  ) {
    refused("target", "the target is no address of an agent");
  }
  if (deliveryModeOf(said) !== "" && (toSubagent || sender.subagent !== undefined)) {
    refused("message", "a message to or from a subagent asks for no delivery mode");
  }
  const subject = agentSubject(project, target);
  return storedSend(sender, said, names, project, subject, `agent.${target}.${key}`);
}

export function isTeamTopic(topic: string): boolean {
  return (
    topic.startsWith(TEAM_TOPIC_PREFIX) &&
    !topic.startsWith(PROGRAM_TOPIC_PREFIX) &&
    topic.slice(TEAM_TOPIC_PREFIX.length).split(".").every(isSubjectToken)
  );
}

export function teamSend(
  sender: SessionSender,
  topic: string,
  said: SessionSendText,
  names: SessionSendNames
): SessionSend {
  checkOwnSender(sender);
  if (sender.subagent !== undefined) refused("sender", "a subagent sends to no team");
  const key = keyOf(names);
  if (!isTeamTopic(topic)) refused("target", "the topic is no team's");
  return storedSend(sender, said, names, NO_PROJECT, topic, `publish.${key}`);
}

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
  deliveryModeOf(said);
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
    refused(
      "too_large",
      `a request of ${bytes} bytes, more than ${ROLE_SERVICE_REQUEST_MAX_BYTES}`
    );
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

export interface SessionSendReply {
  readonly status?: string;
  readonly error_code?: string;
  readonly body: string;
}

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

export function roleSendOutcome(
  publicationId: string,
  reply: SessionSendReply
): SessionSendOutcome {
  if (reply.error_code) {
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

export function sessionSendPauseMs(tries: number, after_ms = 0): number {
  const own = SESSION_SEND_PAUSE_FIRST_MS * 2 ** (Math.max(tries, 1) - 1);
  return Math.max(Math.min(own, SESSION_SEND_PAUSE_MAX_MS), after_ms);
}

export function sessionSendFits(kept: number, keptBytes: number, bytes: number): boolean {
  return kept < SESSION_SEND_KEPT_MAX && keptBytes + bytes <= SESSION_SEND_KEPT_MAX_BYTES;
}
