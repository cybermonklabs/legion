import type { Envelope } from "@legion/contracts";
import type {
  AgentInputRefusalCase,
  RoleMailCopy,
  RoleRefuseRequest,
  SessionTopicGap,
} from "@legion/contracts/envoy-native";
import type { SessionGap, SessionNews, TopicChange } from "./session-news";
import type { SessionItem as Item, SessionMailNotice } from "./session-state";

export type { ProjectRecord } from "../project-record";
export type { SessionMailOptions } from "./follows";
export type { LeftOutSessions, ReplacedAnswer, ReplacedSession } from "./replaced-names";
export type { ListAt, SessionGap, SessionNews, SessionWord, TopicChange } from "./session-news";
export type { CiWithoutText, SessionMailNotice } from "./session-state";

export type RefusalReason = RoleRefuseRequest["reason"];

interface CopyItem {
  readonly kind: "copy";
  readonly mail: RoleMailCopy;
  readonly envelope: Envelope;
}

interface UnreadableItem {
  readonly kind: "unreadable";
  readonly mail: RoleMailCopy;
}

interface GapItem {
  readonly kind: "gap";
  readonly at: number;
}

export type RoleItem = CopyItem | UnreadableItem | GapItem;

export type GapWord = "handled" | "handled-before" | "not-now";
export type HostWord = GapWord | "never" | { readonly never: AgentInputRefusalCase };

export type HoldNotice =
  | { readonly kind: "held" }
  | { readonly kind: "pending"; readonly holder?: string }
  | { readonly kind: "lost"; readonly holder?: string }
  | { readonly kind: "not-allowed" };

export type RoleNotice =
  | HoldNotice
  | { readonly kind: "newer"; readonly mail: RoleMailCopy; readonly format: number }
  | { readonly kind: "silent"; readonly since: number }
  | { readonly kind: "answers" };

export interface RoleName {
  readonly role: string;
  readonly project: string;
}

export type RoleGiven = { readonly role: RoleName } & (
  | (CopyItem & { readonly answer: (word: HostWord) => void })
  | {
      readonly kind: "unreadable";
      readonly copy: string;
      readonly answer: (word: GapWord) => void;
    }
  | (GapItem & { readonly answer: (word: GapWord) => void })
);

export type SessionNotice =
  | { readonly kind: "presence-silent"; readonly since: number }
  | { readonly kind: "presence-answers" }
  | { readonly kind: "presence-refused"; readonly code: string }
  | { readonly kind: "presence-unfit"; readonly field: string }
  | { readonly kind: "no-rights" };

export interface MailHost<Given = RoleGiven> {
  give(given: Given): void | Promise<void>;
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}

export type LeftOut = SessionTopicGap;

export type SessionItem =
  | Exclude<Item, { readonly kind: "gap" }>
  | { readonly kind: "gap"; readonly gap: SessionGap };

export type SessionGiven =
  | (Extract<SessionItem, { readonly kind: "message" }> & {
      readonly answer: (word: HostWord) => void;
    })
  | (Exclude<SessionItem, { readonly kind: "message" }> & {
      readonly answer: (word: GapWord) => void;
    });

export interface SessionMailHost extends MailHost<RoleGiven | SessionGiven> {
  tellSession(notice: SessionMailNotice): void;
  save(news: SessionNews): Promise<void>;
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

export interface MailStatus {
  readonly number: { readonly seq: bigint; readonly log_seq: bigint; readonly log_id: string };
  readonly reach: bigint;
  readonly answered?:
    | { readonly seq: bigint; readonly log_seq: bigint; readonly log_id: string }
    | undefined;
  readonly movedAt?: number | undefined;
  readonly oldestOpen?: number | undefined;
  readonly handledAbove: number;
  readonly live: number;
  readonly page: number;
  readonly dropped: number;
  readonly reads: Readonly<Record<string, number>>;
  readonly listConfirmedAt?: number | undefined;
  readonly nothingMissingAt: ReadonlyMap<string, number>;
}
