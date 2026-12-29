import {
  type CanonicalScope,
  decodeHeartbeatAnswer,
  decodeSessionListAnswer,
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  decodeSessionReceiptAnswer,
  decodeSessionRefuseAnswer,
  type EnvoyPresence,
  encodeHeartbeatRequest,
  encodeRoleRequestAuthority,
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
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import type { SessionAnswer, SessionRequest } from "../../../src/native/session";
import type { Clock, Delivery, Frame, Verb } from "../session-mail/types";

export const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";

export const KEPT = "ACME";
export const SEEN = "BETA";
export const HIDDEN = "CORE";

/** @internal What the session may see grows and shrinks along this line. Each run starts in the middle of it. */
export const RIGHTS = [[KEPT], [KEPT, SEEN], [KEPT, SEEN, HIDDEN]].map((projects) => {
  const scope: CanonicalScope = {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects,
    binding_generation: 0,
    on_behalf_of: "person:someone",
  };
  const authority = encodeRoleRequestAuthority({ scope });
  return { scope, projects, authority, context: tokenAnswerContextId(scope, SESSION) };
});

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

function rightsAt(level: number) {
  const rights = RIGHTS[level];
  if (rights === undefined) throw new Error(`no rights ${level}`);
  return rights;
}

export function sees(level: number, project: string): boolean {
  return rightsAt(level).projects.includes(project);
}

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
  verb: Exclude<Verb, "heartbeat">,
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

/** @internal The library passes over an answer to another request. No event makes one, so here it is the service's fault. */
export function mustAnswer(call: number, { request_id }: { readonly request_id: string }): void {
  if (request_id !== hex(call, 32)) throw new Error("the service answered another request");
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
