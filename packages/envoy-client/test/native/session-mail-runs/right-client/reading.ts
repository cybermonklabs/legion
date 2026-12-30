import { decodeEnvelope } from "@legion/contracts";
import {
  frameDeliveryMode,
  readNativeOrigin,
  type SessionMailCopy,
  type SessionRefuseReason,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import type { SessionItem } from "../client";
import type { Client } from "./state";

/** What becomes of a copy: the host gets `item`, or the library refuses it without a word to the host. */
export type Read =
  | { readonly item: SessionItem; readonly reason?: SessionRefuseReason }
  | { readonly item?: undefined; readonly reason: SessionRefuseReason };

const HOST_REFUSED: SessionRefuseReason = { kind: "host_refused" };

function unreadable(messageId: string): Read {
  const reason = { kind: "unreadable" } as const;
  return { item: { kind: "unreadable", messageId, reason }, reason };
}

function newer(messageId: string, format: number | undefined): Read {
  const named = format === undefined ? {} : { format };
  const isCarried = format !== undefined && Number.isSafeInteger(format);
  return {
    item: { kind: "unreadable", messageId, reason: { kind: "newer_format", ...named } },
    reason: { kind: "newer_format", ...(isCarried ? { format } : {}) },
  };
}

function formatOf(body: string): number | undefined {
  const value: unknown = JSON.parse(body);
  if (typeof value !== "object" || value === null || !("format" in value)) return undefined;
  return typeof value.format === "number" ? value.format : undefined;
}

function isModeTaken(client: Client, payload: string | undefined): boolean {
  try {
    const mode = frameDeliveryMode(payload);
    return mode === "" || client.start.presence.capabilities.includes(mode);
  } catch {
    return false;
  }
}

export function readCopy(client: Client, mail: SessionMailCopy): Read {
  const { message_id: id } = mail;
  if (mail.kind === "newer_format") {
    if (client.flaw === "opens a kind that it does not know") {
      const envelope = decodeEnvelope(emptyEnvelope(id));
      return { item: { kind: "message", mail, envelope } };
    }
    return newer(id, undefined);
  }
  if (mail.kind === "unreadable" || mail.kind === "project_removed") return unreadable(id);
  try {
    const format = formatOf(mail.body);
    if (format !== undefined && format > 1) return newer(id, format);
    const envelope = decodeEnvelope(mail.body);
    const { session } = client.start;
    const origin = readNativeOrigin({
      mailboxSubject: sessionMailboxSubject(session, client.rights.context),
      originSubject: mail.origin_subject,
      originProject: mail.origin_project,
      session,
    });
    if ("refused" in origin) {
      return { reason: { kind: origin.refused.reason, case: origin.refused.case } };
    }
    if (mail.kind === "message" && !isModeTaken(client, envelope.payload)) {
      return { reason: HOST_REFUSED };
    }
    return { item: { kind: "message", mail, envelope } };
  } catch {
    return unreadable(id);
  }
}

function emptyEnvelope(id: string): string {
  return JSON.stringify({
    event_id: id,
    source: "envoy",
    source_event_id: id,
    topic: "notifications.agent.opened",
    dedupe_key: id,
    issued_at: 1,
    payload_summary: "opened",
    trace_id: "trace",
  });
}
