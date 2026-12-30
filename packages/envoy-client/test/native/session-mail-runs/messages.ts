import {
  type AgentInputRefusalCase,
  agentInputSubject,
  contextId,
  type EnvoyContextAuthority,
  NATS_LAST_SEQUENCE_HEADER,
  NATS_SEQUENCE_HEADER,
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  type NativeHeaders,
  SESSION_LIVE_GAP,
  SESSION_LIVE_HEADERS,
  type SessionMailCopy,
  type SessionRefuseReason,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import type { RunRights } from "./client";
import { BEGIN_MS } from "./clock";
import type { Copy, Message } from "./stores";

export const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
export const OTHER_SESSION = "01a2a80a-e8ad-7241-9081-1218b905fdad";
/** The modes that the host of the runs takes. */
export const MODES = ["steer"];

export function rightsOf(projects: readonly string[], isLimited: boolean): RunRights {
  const authority: EnvoyContextAuthority = {
    scope: isLimited ? "limited" : "all",
    read_only: false,
    projects,
    owner: "",
    binding_generation: 0,
    on_behalf_of: "somebody",
  };
  return { context: contextId(SESSION, authority), authority };
}

export function hashOf(name: string): string {
  return new Bun.CryptoHasher("sha256").update(name).digest("hex");
}

/** What a kind of message is for the library: what the host gets of it, or how the library refuses it. */
export type Expected =
  | { readonly gets: "message" }
  | {
      readonly gets: "newer";
      readonly format: number | undefined;
      readonly reason: SessionRefuseReason;
    }
  | { readonly gets: "unreadable"; readonly reason: SessionRefuseReason }
  | { readonly gets: "nothing"; readonly reason: SessionRefuseReason };

const FORMATS: Readonly<Record<string, string>> = {
  newer: "3",
  newer_by_the_largest_number: "9007199254740991",
  newer_past_the_largest_number: "9007199254740992",
  newer_by_a_huge_number: "1e30",
  newer_by_a_fraction: "1.5",
};

const ORDERS: Readonly<Record<string, AgentInputRefusalCase>> = {
  foreign_order: "other_session",
  order_of_another_project: "project_mismatch",
  malformed_order: "malformed",
  order_of_a_later_kind: "unsupported_version_or_kind",
};

export const HOST_REFUSED: SessionRefuseReason = { kind: "host_refused" };

export function expectedOf(kind: string): Expected {
  const format = FORMATS[kind];
  if (format !== undefined) {
    const number = Number(format);
    const isCarried = Number.isSafeInteger(number);
    const reason = { kind: "newer_format", ...(isCarried ? { format: number } : {}) };
    return { gets: "newer", format: number, reason };
  }
  const refused = ORDERS[kind];
  if (refused !== undefined) {
    return { gets: "nothing", reason: { kind: "agent_input_refused", case: refused } };
  }
  switch (kind) {
    case "unknown_kind":
      return { gets: "newer", format: undefined, reason: { kind: "newer_format" } };
    case "broken":
      return { gets: "unreadable", reason: { kind: "unreadable" } };
    case "mode_not_taken":
    case "mode_is_a_number":
      return { gets: "nothing", reason: HOST_REFUSED };
    default:
      return { gets: "message" };
  }
}

function subjectOf({ kind, topic }: Message): string {
  const order = agentInputSubject("acme", SESSION, "instruction");
  switch (kind) {
    case "own_order":
    case "order_of_another_project":
      return order;
    case "foreign_order":
      return agentInputSubject("acme", OTHER_SESSION, "instruction");
    case "malformed_order":
      return `${order}.more`;
    case "order_of_a_later_kind":
      return `${order.slice(0, order.lastIndexOf("."))}.later`;
    default:
      return topic?.replace(">", "note") ?? `notifications.agent.${SESSION}`;
  }
}

function payloadOf(kind: string): { readonly payload?: string } {
  const mode = { mode_not_taken: '"btw"', mode_is_a_number: "7", mode_taken: '"steer"' };
  if (kind !== "mode_not_taken" && kind !== "mode_is_a_number" && kind !== "mode_taken") return {};
  return { payload: `{"delivery":{"mode":${mode[kind]}}}` };
}

function bodyOf(message: Message): string {
  const { kind, name } = message;
  if (kind === "broken") return "{";
  const envelope = JSON.stringify({
    event_id: name,
    source: kind === "too_large" ? "envoy" : "agent",
    source_event_id: name,
    topic: subjectOf(message),
    dedupe_key: name,
    issued_at: message.storedAt,
    payload_summary: name,
    trace_id: "trace",
    ...payloadOf(kind),
  });
  const format = FORMATS[kind];
  return format === undefined ? envelope : `{"format":${format},${envelope.slice(1)}`;
}

/** The copy as a page has it. */
export function pageCopy(copy: Copy, message: Message): SessionMailCopy {
  const name = {
    session: SESSION,
    seq: BigInt(copy.seq),
    before: BigInt(copy.before),
    log_id: copy.logId,
    log_seq: BigInt(copy.logSeq),
    list_seq: BigInt(copy.listSeq),
    message_id: message.messageId,
  };
  if (message.kind === "unknown_kind") return { ...name, kind: "newer_format", word: "later_kind" };
  return {
    ...name,
    kind: message.kind === "too_large" ? "too_large" : "message",
    handled_elsewhere: "no",
    ...contentOf(message),
  };
}

function contentOf(message: Message) {
  return {
    first_at: message.storedAt,
    publication_digest: hashOf(`${message.name} published`),
    publisher: "agent",
    mention_dedupe_keys: new Map<string, string>(),
    origin_subject: subjectOf(message),
    origin_project: message.project,
    body: bodyOf(message),
  };
}

export interface LiveText {
  readonly headers: NativeHeaders;
  readonly body: string;
}

/** The copy as fan-out sends it live, without the header `bad`, from the mailbox of `session`. */
export function liveText(
  mailboxId: string,
  copy: Copy,
  context: string,
  session = SESSION,
  bad?: string
): LiveText {
  const { message } = copy;
  const kinds: Readonly<Record<string, string>> = {
    unknown_kind: "later_kind",
    too_large: "too_large",
  };
  const names = SESSION_LIVE_HEADERS;
  const headers: NativeHeaders = [
    [NATS_STREAM_HEADER, "ENVOY_MAILBOX"],
    [NATS_SUBJECT_HEADER, sessionMailboxSubject(session, context)],
    [NATS_SEQUENCE_HEADER, String(copy.seq)],
    [NATS_LAST_SEQUENCE_HEADER, "0"],
    [names.mailbox_id, mailboxId],
    [names.before, String(copy.before)],
    [names.log_id, copy.logId],
    [names.log_seq, String(copy.logSeq)],
    [names.list_seq, String(copy.listSeq)],
    [names.message_id, message?.messageId ?? hashOf(`gap ${copy.seq}`)],
    [names.kind, message === undefined ? SESSION_LIVE_GAP : (kinds[message.kind] ?? "message")],
  ];
  const { mention_dedupe_keys: _, ...content } =
    message === undefined ? { mention_dedupe_keys: undefined } : contentOf(message);
  return {
    headers: headers.filter(([name]) => name !== bad),
    body: message === undefined ? "{}" : JSON.stringify({ ...content, mention_dedupe_keys: {} }),
  };
}

/** Seconds of the script, for a text that a person reads. */
export function secondsOf(at: number): string {
  return ((at - BEGIN_MS) / 1_000).toFixed(3);
}
