import type { EnvoyPresence, SessionMessageCopy } from "@legion/contracts/envoy-native";
import type { SessionMailOptions as LibraryOptions } from "../native/follows";
import type { HostWord, MailHost, MailStatus, RoleGiven } from "../native/host";
import type { SignedIn } from "../native/mail-connection";
import type { RoleMail } from "../native/mail-open";
import type {
  SessionNews as LibraryNews,
  SessionWord as LibraryWord,
  TopicChange,
} from "../native/session-news";
import type { SessionItem as LibraryItem, SessionMailNotice } from "../native/session-state";
import type { ReplacedAnswer } from "./records-native";

export interface CiWithoutText {
  readonly reason: "ended" | "too_large" | "unavailable";
  readonly kind: string;
  readonly action: string;
  readonly repository: string;
  readonly commit: string;
  readonly check?: string;
  readonly id?: number;
  readonly attempt?: number;
}

type GapWord = Parameters<Extract<RoleGiven, { readonly kind: "gap" }>["answer"]>[0];

type MessageItem = Omit<Extract<LibraryItem, { readonly kind: "message" }>, "mail"> & {
  readonly mail: SessionMessageCopy;
  readonly from?: string;
  readonly givenAgain?: true;
  readonly givenAt?: number;
  readonly ciWithoutText?: CiWithoutText;
};
type NewsItem = Exclude<LibraryItem, { readonly kind: "message" }>;

export type SessionItem = MessageItem | NewsItem;

export type SessionGiven =
  | (MessageItem & { readonly answer: (word: HostWord) => void })
  | (NewsItem & { readonly answer: (word: GapWord) => void });

export type SessionWord =
  | LibraryWord
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number };

export interface SessionNews extends Omit<LibraryNews, "notices"> {
  readonly notices?: readonly SessionWord[];
  readonly replaced?: readonly ReplacedAnswer[];
  readonly leftOut?: { readonly count: number; readonly since: number };
}

export type MailNotice =
  | SessionMailNotice
  | { readonly kind: "receipts-silent"; readonly since: number }
  | { readonly kind: "receipts-answered" };

export interface SessionMailHost extends Pick<MailHost, "tell"> {
  give(given: RoleGiven | SessionGiven): void | Promise<void>;
  tellSession(notice: MailNotice): void;
  save(news: SessionNews): Promise<void>;
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

export interface SessionMailOptions extends LibraryOptions {
  readonly replaced?: readonly {
    readonly session: string;
    readonly answer?: ReplacedAnswer["answer"];
  }[];
  readonly handledBefore?: readonly string[] | Promise<readonly string[]>;
}

export interface SessionMailOpening {
  readonly session: string;
  readonly process: string;
  readonly signIn: (signal: AbortSignal) => Promise<SignedIn>;
  readonly presence: () => EnvoyPresence;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly host: SessionMailHost;
  readonly start: SessionMailOptions;
}

export type TakeOrder = (
  order: Uint8Array,
  reply?: (answer: Uint8Array) => boolean
) => void | Promise<void>;

export interface Ended {
  readonly handled: readonly string[];
}

export interface SessionMail extends Pick<RoleMail, "want" | "take" | "release" | "holder"> {
  readonly ready: Promise<void>;
  change(changes: readonly TopicChange[]): void;
  status(): Pick<MailStatus, "listConfirmedAt" | "nothingMissingAt">;
  close(withinMs?: number): Promise<void>;
  end(withinMs?: number): Promise<Ended>;
  sendFrame(frame: Uint8Array): boolean;
  onOrder(take: TakeOrder): void;
}

export type OpenSessionMail = (options: SessionMailOpening) => SessionMail;
