import type { SessionMessageCopy } from "@legion/contracts/envoy-native";
import type { SessionMailOptions as LibraryOptions } from "../native/follows";
import type { HostWord, MailHost, RoleGiven } from "../native/host";
import type {
  SessionNews as LibraryNews,
  SessionWord as LibraryWord,
  TopicChange,
} from "../native/session-news";
import type { SessionItem as LibraryItem, SessionMailNotice } from "../native/session-state";
import type { ReplacedAnswer } from "./records-native";

type GapWord = Parameters<Extract<RoleGiven, { readonly kind: "gap" }>["answer"]>[0];

type MessageItem = Omit<Extract<LibraryItem, { readonly kind: "message" }>, "mail"> & {
  readonly mail: SessionMessageCopy;
  readonly from?: string;
  readonly givenAgain?: true;
  readonly givenAt?: number;
};
type NewsItem = Exclude<LibraryItem, { readonly kind: "message" }>;

export type SessionItem = MessageItem | NewsItem;

export type SessionGiven =
  | (MessageItem & { readonly answer: (word: HostWord) => void })
  | (NewsItem & { readonly answer: (word: GapWord) => void });

export type SessionWord =
  | LibraryWord
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number };

export interface SessionNews extends Omit<LibraryNews, "notices" | "replaced"> {
  readonly notices?: readonly SessionWord[];
  readonly replaced?: readonly ReplacedAnswer[];
  readonly leftOut?: { readonly count: number; readonly since: number };
}

export interface SessionMailHost extends Pick<MailHost, "tell"> {
  give(given: RoleGiven | SessionGiven): void | Promise<void>;
  tellSession(notice: SessionMailNotice): void;
  save(news: SessionNews): Promise<void>;
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

export interface SessionMailOptions extends LibraryOptions {
  readonly replaced?: readonly {
    readonly session: string;
    readonly answer?: ReplacedAnswer["answer"];
  }[];
  readonly handledBefore?: readonly string[];
}
