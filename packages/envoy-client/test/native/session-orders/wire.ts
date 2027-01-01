import {
  decodeHeartbeatAnswer,
  decodeSessionListAnswer,
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  type EnvoyPresence,
  encodeHeartbeatRequest,
  encodeSessionListRequest,
  encodeSessionMailRequest,
  encodeSessionReceiptRequest,
  encodeSessionRefuseRequest,
  type HeartbeatMail,
  type HeartbeatMailRequest,
  ROLE_AUTHORITY_HEADER,
  type SessionLiveCopy,
  sessionMailboxSubject,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import type { SessionAnswer } from "../../../src/native/session";
import { rightsAt, SESSION } from "../session-judge/context";
import type { SessionRequest } from "../session-judge/types";
import type { Clock, Delivery, Frame } from "../session-mail/types";

const presenceOf = (program: string): EnvoyPresence => ({
  protocol: 1,
  session_id: SESSION,
  client_instance_id: program,
  instance_missing: false,
  plugin: "test",
  plugin_version: "1",
  machine_id: "machine",
  host: "host",
  dir: "/work",
  title: "session",
  capabilities: ["steer"],
});

const bytes = new TextEncoder();

export const hex = (n: number, length: number): string => n.toString(16).padStart(length, "0");

export function requestOf(
  program: string,
  level: number,
  call: number,
  request: SessionRequest
): Frame {
  const { context, authority } = rightsAt(level);
  return {
    subject: sessionServiceSubject(request.verb, SESSION, context),
    headers: [[ROLE_AUTHORITY_HEADER, authority]],
    body: bytes.encode(bodyOf(program, request, hex(call, 32))),
  };
}

export function heartbeatOf(
  program: string,
  level: number,
  beat: number,
  mail: HeartbeatMailRequest
): Frame {
  return {
    subject: sessionServiceSubject("heartbeat", SESSION, rightsAt(level).context),
    headers: [],
    body: bytes.encode(
      encodeHeartbeatRequest({ request_id: hex(beat, 32), presence: presenceOf(program), mail })
    ),
  };
}

function bodyOf(program: string, { verb, request }: SessionRequest, request_id: string): string {
  switch (verb) {
    case "list":
      return encodeSessionListRequest(
        "end" in request
          ? { ...request, request_id }
          : { ...request, request_id, ...(request.start ? { presence: presenceOf(program) } : {}) }
      );
    case "mail":
      return encodeSessionMailRequest({ ...request, request_id });
    case "receipt":
      return encodeSessionReceiptRequest({ ...request, request_id });
    case "refuse":
      return encodeSessionRefuseRequest({ ...request, request_id });
  }
}

export function answerOf(
  verb: SessionRequest["verb"],
  body: Uint8Array
): SessionAnswer | undefined {
  try {
    switch (verb) {
      case "list":
        return decodeSessionListAnswer(body);
      case "mail":
        return decodeSessionMailAnswer(body);
      case "receipt":
        return decodeSessionReceiptAnswer(body);
      case "refuse":
        return decodeSessionRefuseAnswer(body);
    }
  } catch {
    return undefined;
  }
}

/** @internal The id under which this call goes out. */
export const idOf = (call: number): string => hex(call, 32);

/** @internal The library passes over an answer to another request. No event makes one, so here it is the service's fault. */
export function mustAnswer(call: number, { request_id }: { readonly request_id: string }): void {
  if (request_id !== idOf(call)) throw new Error("the service answered another request");
}

export function heartbeatAnswerOf(beat: number, body: Uint8Array): HeartbeatMail | undefined {
  const answer = decodeHeartbeatAnswer(body);
  mustAnswer(beat, answer);
  return "result" in answer ? answer.result.mail : undefined;
}

export function liveOf(
  level: number,
  frame: Delivery
): { readonly own: boolean; readonly live: SessionLiveCopy } {
  const subject = frame.headers.find(([name]) => name === "Nats-Subject")?.[1];
  return {
    own: subject === sessionMailboxSubject(SESSION, rightsAt(level).context),
    live: decodeSessionLiveCopy(SESSION, frame.headers, frame.body),
  };
}

/** @internal The service asks for a timer for each frame that is on its way, in the order in which it keeps them. The
 * search decides when one arrives, so the timers never run by themselves. */
export class HeldClock implements Clock {
  readonly timers: (() => void)[] = [];

  constructor(public time: number) {}

  now(): number {
    return this.time;
  }

  setTimer(_ms: number, run: () => void): () => void {
    this.timers.push(run);
    return () => {};
  }
}
