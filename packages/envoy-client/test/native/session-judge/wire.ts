import {
  decodeSessionLiveCopy,
  sessionMailboxSubject,
  decodeHeartbeatAnswer,
  decodeSessionListRequest,
  decodeSessionMailRequest,
  decodeSessionReceiptRequest,
  decodeSessionRefuseRequest,
  ROLE_AUTHORITY_HEADER,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { rightsAt, SESSION } from "./context";
import type { SessionRequest } from "./types";

export interface Frame {
  readonly subject: string;
  readonly headers: readonly (readonly [string, string])[];
  readonly body: Uint8Array;
  readonly reply?: string;
}

export function wireFaults(
  verb: SessionRequest["verb"] | "heartbeat",
  frame: Frame,
  level: number
): readonly string[] {
  const faults: string[] = [];
  if (frame.subject !== sessionServiceSubject(verb, SESSION, rightsAt(level).context))
    faults.push(`calls: subject (${verb})`);
  if (frame.reply !== undefined) faults.push(`calls: reply_address (${verb})`);
  return faults;
}

export function readRequest(
  verb: SessionRequest["verb"],
  body: Uint8Array
): { readonly id: string; readonly request: SessionRequest } | undefined {
  try {
    switch (verb) {
      case "list": {
        const { request_id, ...request } = decodeSessionListRequest(body);
        return { id: request_id, request: { verb, request } };
      }
      case "mail": {
        const { request_id, ...request } = decodeSessionMailRequest(body);
        return { id: request_id, request: { verb, request } };
      }
      case "receipt": {
        const { request_id, ...request } = decodeSessionReceiptRequest(body);
        return { id: request_id, request: { verb, request } };
      }
      case "refuse": {
        const { request_id, ...request } = decodeSessionRefuseRequest(body);
        return { id: request_id, request: { verb, request } };
      }
    }
  } catch {
    return undefined;
  }
}

export function requestRightsFit(frame: Frame, level: number): boolean {
  const authority = frame.headers.filter(([name]) => name === ROLE_AUTHORITY_HEADER);
  return authority.length === 1 && authority[0]?.[1] === rightsAt(level).authority;
}

export function heartbeatRefusal(body: Uint8Array): string | undefined {
  try {
    const answer = decodeHeartbeatAnswer(body);
    return "refusal" in answer ? answer.refusal.code : undefined;
  } catch {
    return undefined;
  }
}

export function liveFrom(frame: Frame, level: number) {
  if (!frame.headers.some(([name]) => name === "Nats-Stream")) return undefined;
  const subjects = frame.headers.filter(([name]) => name === "Nats-Subject");
  if (
    subjects.length !== 1 ||
    subjects[0]?.[1] !== sessionMailboxSubject(SESSION, rightsAt(level).context)
  )
    return undefined;
  try {
    return decodeSessionLiveCopy(SESSION, frame.headers, frame.body);
  } catch {
    return undefined;
  }
}
