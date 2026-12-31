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
import type { RoleActorOptions } from "./role-actor";
import type { SessionActorOptions } from "./session-actor";

/** One connection serves role calls, session calls and presence. */
export interface MailWire {
  readonly send: RoleActorOptions["send"];
  readonly beat: (
    end: boolean,
    answer: (answer: HeartbeatAnswer) => void,
    mail?: HeartbeatMailRequest
  ) => () => void;
  readonly close: () => void;
}

/** What session mail asks of the connection beside the calls for roles. */
export interface SessionMailWire extends MailWire {
  readonly ask: SessionActorOptions["send"];
  readonly signInAgain: SessionActorOptions["signInAgain"];
}

interface CommonOptions {
  readonly session: string;
  readonly process: string;
  readonly capabilities: () => readonly string[];
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly clock?: NativeClock;
  readonly random?: () => number;
}

/** Session mail requires its durable host and its calls. */
export type NativeMailOptions = CommonOptions &
  (
    | { readonly host: MailHost; readonly sessionMail?: undefined; readonly wire: MailWire }
    | {
        readonly host: SessionMailHost;
        readonly sessionMail: SessionMailOptions;
        readonly wire: SessionMailWire;
      }
  );

/** The holder answer, or no definite answer before the request's bound. */
export type RoleHolder = Definite<RoleLeaseRead> | "not-known";

/**
 * The ids of the messages that were handled and that no answered receipt covers. In the same program they go into the
 * next session's `handledBefore`. Those of the ending session's own `handledBefore` are among them, so that after two
 * ends in a row the host passes on only the last one.
 */
export interface Ended {
  readonly handled: readonly string[];
}

/** One session's roles and mail, on one connection and with one heartbeat. */
export interface SessionMail {
  /** Resolves once the first list is stored: a subagent sends nothing under its own name before that. */
  readonly ready: Promise<void>;
  change(changes: readonly TopicChange[]): void;
  status(): MailStatus;
  /** The program stops, and the session's topics stay. */
  close(withinMs?: number): Promise<void>;
  /** The session is over for good. After a stop that has finished it rejects, since nothing can end the list then. */
  end(withinMs?: number): Promise<Ended>;
  /** A frame of the agent's live view. False without a connection. */
  sendFrame(frame: Uint8Array): boolean;
  /**
   * What is asked of the live view, a person's Stop among it. It waits for no open `give`. An order has a `reply` only
   * where this session may use its reply subject: without it the host carries the order out and answers nothing. The
   * answer goes on the connection that stands then, and false says that it was not sent.
   */
  onOrder(take: TakeOrder): void;
  want(role: RoleName, previous?: string): void;
  take(role: RoleName, seen?: bigint): void;
  release(role: RoleName, mode: RoleReleaseMode): Promise<"taken" | "going-on">;
  holder(role: RoleName): Promise<RoleHolder>;
}
