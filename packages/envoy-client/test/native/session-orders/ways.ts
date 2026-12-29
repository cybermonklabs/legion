import type { HeartbeatFence, SessionRequest } from "../../../src/native/session";
import type { Verb } from "../session-mail/types";
import type { Kind } from "./open";

export interface Link {
  readonly name: string;
  readonly version: number;
  readonly level: number;
}

/** @internal One frame between the library and the service. The list of them runs beside the timers of the service. */
export type Way =
  | { readonly kind: "live"; readonly link: Link }
  | {
      readonly kind: "request" | "answer";
      readonly link: Link;
      readonly verb: Exclude<Verb, "heartbeat">;
      readonly call: number;
      readonly asked: number;
      readonly request: SessionRequest;
      readonly opens: Kind | undefined;
    }
  | {
      readonly kind: "request" | "answer";
      readonly link: Link;
      readonly verb: "heartbeat";
      readonly call: number;
      readonly asked: number;
      readonly fence: HeartbeatFence;
    };

/** @internal The newest try of a call that has no answer. An older try can have had one: the library took that, or it
 * passed over it and sends the call again after its longest pause, and from outside both look alike until then. */
export interface Unanswered {
  readonly call: number;
  readonly until?: number;
}

export const awaited = ({ verb, request }: SessionRequest): string =>
  verb === "refuse" ? `refuse ${request.seq}` : verb;
