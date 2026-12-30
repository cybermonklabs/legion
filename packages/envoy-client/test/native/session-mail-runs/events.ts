import {
  decodeHeartbeatAnswer,
  decodeHeartbeatRequest,
  decodeSessionListAnswer,
  decodeSessionListRequest,
  decodeSessionLiveCopy,
  decodeSessionMailAnswer,
  decodeSessionMailRequest,
  decodeSessionReceiptAnswer,
  decodeSessionReceiptRequest,
  decodeSessionRefuseAnswer,
  decodeSessionRefuseRequest,
  type HeartbeatAnswer,
  type HeartbeatRequest,
  type SessionCallAnswer,
  type SessionListRequest,
  type SessionListResult,
  type SessionLiveCopy,
  type SessionMailPage,
  type SessionMailRequest,
  type SessionPlaces,
  type SessionReceiptRequest,
  type SessionRefuseRequest,
  type SessionRefuseStatus,
} from "@legion/contracts/envoy-native";
import type {
  ClientStart,
  HostWord,
  RunLiveCopy,
  RunRights,
  RunVerb,
  SessionItem,
  SessionNews,
  SessionTold,
  TopicChange,
} from "./client";
import type { MailSaid } from "./data";
import { SESSION } from "./messages";
import type { Copy, Message } from "./stores";

export type Asked =
  | { readonly verb: "heartbeat"; readonly request: HeartbeatRequest }
  | { readonly verb: "list"; readonly request: SessionListRequest }
  | { readonly verb: "mail"; readonly request: SessionMailRequest }
  | { readonly verb: "receipt"; readonly request: SessionReceiptRequest }
  | { readonly verb: "refuse"; readonly request: SessionRefuseRequest };

export type Answered =
  | { readonly verb: "heartbeat"; readonly answer: HeartbeatAnswer }
  | { readonly verb: "list"; readonly answer: SessionCallAnswer<SessionListResult> }
  | { readonly verb: "mail"; readonly answer: SessionCallAnswer<SessionMailPage> }
  | { readonly verb: "receipt"; readonly answer: SessionCallAnswer<SessionPlaces> }
  | {
      readonly verb: "refuse";
      readonly answer: SessionCallAnswer<{ readonly status: SessionRefuseStatus }>;
    };

/** One request of the library, with its number in the run. */
export type Call = Asked & {
  readonly id: number;
  readonly at: number;
  readonly connection: number;
  readonly context: string;
};

export interface Give {
  readonly id: number;
  readonly item: SessionItem;
  readonly key: string;
  readonly notNows: number;
  readonly at: number;
  readonly connection: number;
}

export interface Save {
  readonly id: number;
  readonly news: SessionNews;
  readonly at: number;
}

/** What happens in a run, in its order. `answer` and `live` come before the library hears of them. */
export type RunEvent =
  | { readonly kind: "start"; readonly start: ClientStart }
  | { readonly kind: "up"; readonly connection: number; readonly rights: RunRights }
  | { readonly kind: "down"; readonly connection: number }
  | { readonly kind: "rights"; readonly rights: RunRights }
  | { readonly kind: "stop" | "end"; readonly bound: number | undefined }
  | { readonly kind: "gone"; readonly isCrash: boolean }
  | { readonly kind: "changes"; readonly changes: readonly TopicChange[] }
  | {
      readonly kind: "live";
      readonly copy: RunLiveCopy;
      readonly read: SessionLiveCopy | undefined;
      readonly isOwn: boolean;
    }
  | { readonly kind: "call"; readonly call: Call }
  | { readonly kind: "serve"; readonly call: Call }
  | { readonly kind: "answer"; readonly call: Call; readonly answered: Answered | undefined }
  | { readonly kind: "give"; readonly give: Give }
  | { readonly kind: "word"; readonly give: Give; readonly word: HostWord }
  | { readonly kind: "save"; readonly save: Save }
  | { readonly kind: "saved"; readonly save: Save; readonly isSaved: boolean }
  | { readonly kind: "ask" }
  | { readonly kind: "topics"; readonly topics: readonly TopicChange[] | "not-known" }
  | { readonly kind: "tell"; readonly told: SessionTold }
  | { readonly kind: "stored"; readonly message: Message; readonly copy: Copy | undefined }
  | { readonly kind: "said"; readonly says: MailSaid }
  | { readonly kind: "finish" };

export type EventOf<Kind extends RunEvent["kind"]> = Extract<RunEvent, { readonly kind: Kind }>;

export function readCall(verb: RunVerb, body: string): Asked {
  switch (verb) {
    case "heartbeat":
      return { verb, request: decodeHeartbeatRequest(body, SESSION) };
    case "list":
      return { verb, request: decodeSessionListRequest(body) };
    case "mail":
      return { verb, request: decodeSessionMailRequest(body) };
    case "receipt":
      return { verb, request: decodeSessionReceiptRequest(body) };
    case "refuse":
      return { verb, request: decodeSessionRefuseRequest(body) };
  }
}

function decodeAnswer(verb: RunVerb, body: string): Answered {
  switch (verb) {
    case "heartbeat":
      return { verb, answer: decodeHeartbeatAnswer(body) };
    case "list":
      return { verb, answer: decodeSessionListAnswer(body) };
    case "mail":
      return { verb, answer: decodeSessionMailAnswer(body) };
    case "receipt":
      return { verb, answer: decodeSessionReceiptAnswer(body) };
    case "refuse":
      return { verb, answer: decodeSessionRefuseAnswer(body) };
  }
}

/** The answer as the codecs read it, or undefined for one that they refuse. */
export function readAnswer(verb: RunVerb, body: string): Answered | undefined {
  try {
    return decodeAnswer(verb, body);
  } catch {
    return undefined;
  }
}

export function readLive({ headers, body }: RunLiveCopy): SessionLiveCopy | undefined {
  try {
    return decodeSessionLiveCopy(SESSION, headers, body);
  } catch {
    return undefined;
  }
}

/** One event as one line that is the same for the same event. */
export function lineOf(event: RunEvent): string {
  const { kind, ...rest } = event;
  return `${kind} ${JSON.stringify(rest, (_, value: unknown) => {
    if (typeof value === "bigint") return Number(value);
    if (value instanceof Map) return Object.fromEntries(value);
    return value;
  })}`;
}
