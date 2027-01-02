import type {
  HeartbeatMailRequest,
  RoleLeaseRead,
  RoleReleaseMode,
} from "@legion/contracts/envoy-native";
import type { NativeClock } from "./clock";
import type { SessionMailOptions } from "./follows";
import type { HeartbeatAnswer } from "./heartbeat";
import type { MailHost, MailStatus, RoleName, SessionMailHost, TopicChange } from "./host";
import type { Definite } from "./lease";
import type { TakeOrder } from "./mail-agent-stream";
import type { SessionSends } from "./own-sends";
import type { RoleActorOptions } from "./role-actor";
import type { SessionActorOptions } from "./session-actor";

export interface MailWire {
  readonly send: RoleActorOptions["send"];
  readonly beat: (
    end: boolean,
    answer: (answer: HeartbeatAnswer) => void,
    mail?: HeartbeatMailRequest
  ) => () => void;
  readonly close: () => void;
}

export interface SessionMailWire extends MailWire {
  readonly ask: SessionActorOptions["send"];
  readonly signInAgain: SessionActorOptions["signInAgain"];
}

interface CommonOptions {
  readonly session: string;
  readonly process: string;
  readonly capabilities: () => readonly string[];
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly clock?: NativeClock | undefined;
  readonly random?: (() => number) | undefined;
}

export type NativeMailOptions = CommonOptions &
  (
    | { readonly host: MailHost; readonly sessionMail?: undefined; readonly wire: MailWire }
    | {
        readonly host: SessionMailHost;
        readonly sessionMail: SessionMailOptions;
        readonly wire: SessionMailWire;
      }
  );

export type RoleHolder = Definite<RoleLeaseRead> | "not-known";

export interface Ended {
  readonly handled: readonly string[];
}

export interface SessionMail {
  readonly ready: Promise<void>;
  readonly sends: SessionSends;
  change(changes: readonly TopicChange[]): void;
  status(): MailStatus;
  close(withinMs?: number): Promise<void>;
  /** With "replaced" the next session of this program names this one, and the end waits for no open call of the host. Where
   * `handledBefore` has no answer yet, it can pass `withinMs`, until 16 seconds after the opening. */
  end(withinMs?: number, why?: "replaced"): Promise<Ended>;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: TakeOrder): void;
  want(role: RoleName, previous?: string): void;
  take(role: RoleName, seen?: bigint): void;
  release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on">;
  holder(role: RoleName): Promise<RoleHolder>;
}
