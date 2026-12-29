import type { HeartbeatMailRequest, RoleLeaseRead } from "@legion/contracts/envoy-native";
import type { NativeClock } from "./clock";
import type { SessionMailOptions } from "./follows";
import type { HeartbeatAnswer } from "./heartbeat";
import type { MailHost, SessionMailHost } from "./host";
import type { Definite } from "./lease";
import type { RoleActorOptions } from "./role-actor";
import type { SessionActorOptions } from "./session-actor";

/** One connection serves role calls, session calls and presence. */
export interface MailWire {
  readonly send: RoleActorOptions["send"];
  readonly ask?: SessionActorOptions["send"];
  readonly signInAgain?: (done: () => void) => void;
  readonly beat: (
    end: boolean,
    answer: (answer: HeartbeatAnswer) => void,
    mail?: HeartbeatMailRequest
  ) => () => void;
  readonly close: () => void;
}

interface CommonOptions {
  readonly session: string;
  readonly process: string;
  readonly capabilities: () => readonly string[];
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly clock?: NativeClock;
  readonly random?: () => number;
}

/** Session mail requires its durable host, its request transport and a way to ask for a new token. */
export type NativeMailOptions = CommonOptions &
  (
    | { readonly host: MailHost; readonly sessionMail?: undefined; readonly wire: MailWire }
    | {
        readonly host: SessionMailHost;
        readonly sessionMail: SessionMailOptions;
        readonly wire: MailWire & Required<Pick<MailWire, "ask" | "signInAgain">>;
      }
  );

/** Host options supplied when the library constructs its own wire. */
export type OpenNativeMailOptions =
  | Omit<Extract<NativeMailOptions, { sessionMail?: undefined }>, "wire" | "capabilities">
  | Omit<Extract<NativeMailOptions, { sessionMail: object }>, "wire" | "capabilities">;

/** The holder answer, or no definite answer before the request's bound. */
export type RoleHolder = Definite<RoleLeaseRead> | "not-known";

/** Handled ids that no answered receipt covers when the session ends. */
export interface Ended {
  readonly handled: readonly string[];
}
