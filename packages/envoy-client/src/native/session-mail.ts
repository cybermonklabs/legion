import type { EnvoyPresence } from "@legion/contracts/envoy-native";
import type { SessionMailHost, SessionMailOptions, TopicChange } from "./host";
import type { SignedIn } from "./role-links";
import type { RoleMail } from "./role-mail";

export interface SessionMailOpening {
  readonly session: string;
  readonly process: string;
  readonly signIn: (signal: AbortSignal) => Promise<SignedIn>;
  readonly presence: () => EnvoyPresence;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly host: SessionMailHost;
  readonly start: SessionMailOptions;
}

interface MailStatus {
  readonly listConfirmedAt?: number;
  readonly nothingMissingAt: ReadonlyMap<string, number>;
}

export interface Ended {
  readonly handled: readonly string[];
}

export type TakeOrder = (order: Uint8Array, reply?: (answer: Uint8Array) => boolean) => void;

export interface SessionMail extends Pick<RoleMail, "want" | "take" | "release" | "holder"> {
  change(changes: readonly TopicChange[]): void;
  status(): MailStatus;
  close(withinMs?: number): Promise<void>;
  end(withinMs?: number): Promise<Ended>;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: TakeOrder): void;
}

export type OpenSessionMail = (options: SessionMailOpening) => SessionMail;
