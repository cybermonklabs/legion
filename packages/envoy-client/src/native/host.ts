import type { Envelope } from "@legion/contracts";
import type {
  AgentInputRefusalCase,
  RoleMailCopy,
  RoleRefuseRequest,
  SessionMailCopy,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import type { SessionNews, TopicChange } from "./session-news";
import type { WatchNotice } from "./session-watch";

export type { SessionMailOptions } from "./follows";
export type { ProjectRecord } from "./project-record";
export type { ListAt, SessionNews, SessionWord, TopicChange } from "./session-news";

export type RefusalReason = RoleRefuseRequest["reason"];

interface CopyItem {
  readonly kind: "copy";
  readonly mail: RoleMailCopy;
  readonly envelope: Envelope;
}

interface GapItem {
  readonly kind: "gap";
  readonly at: number;
}

export type RoleItem = CopyItem | GapItem;

type GapWord = "handled" | "handled-before" | "not-now";
export type HostWord = GapWord | "never" | { readonly never: AgentInputRefusalCase };

export type HoldNotice =
  | { readonly kind: "held" }
  | { readonly kind: "pending" }
  | { readonly kind: "lost"; readonly holder?: string }
  | { readonly kind: "not-allowed" };

export type RoleNotice =
  | HoldNotice
  | { readonly kind: "newer"; readonly mail: RoleMailCopy; readonly format: number }
  | { readonly kind: "unreadable"; readonly copy: string }
  | { readonly kind: "silent"; readonly since: number }
  | { readonly kind: "answers" };

export interface RoleName {
  readonly role: string;
  readonly project: string;
}

export type RoleGiven = { readonly role: RoleName } & (
  | (CopyItem & { readonly answer: (word: HostWord) => void })
  | (GapItem & { readonly answer: (word: GapWord) => void })
);

export type SessionNotice =
  | { readonly kind: "presence-silent"; readonly since: number }
  | { readonly kind: "presence-answers" }
  | { readonly kind: "presence-refused"; readonly code: string }
  | { readonly kind: "presence-unfit"; readonly field: string }
  | { readonly kind: "no-rights" };

/** The callbacks needed by a host that takes role mail. */
export interface MailHost<Given = RoleGiven> {
  give(given: Given): void | Promise<void>;
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}

/** Session mail is given without a role and in the session mailbox's order. */
export type SessionItem =
  | { readonly kind: "message"; readonly mail: SessionMailCopy; readonly envelope: Envelope }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "gap"; readonly gap: SessionMailPageGap; readonly followsSlept?: true };

/** The host answers only after its record is durable. */
export type SessionGiven = SessionItem & { readonly answer: (word: HostWord) => void };

/** Session notices that need no durable host record. */
export type SessionMailNotice =
  | SessionNotice
  | WatchNotice
  | { readonly kind: "last-handled"; readonly messageId: string }
  | { readonly kind: "call-unfit"; readonly call: "list" | "mail" | "receipt" | "refuse" }
  | { readonly kind: "sign-in-refused"; readonly differs?: "projects" | "access" | "identity" }
  | { readonly kind: "project-gone"; readonly project: string };

/** The library asks for durable session calls only when session mail is enabled. */
export interface SessionMailHost extends MailHost<RoleGiven | SessionGiven> {
  tellSession(notice: SessionMailNotice): void;
  save(news: SessionNews): Promise<void>;
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

/**
 * How far this program has read the session's mail, with two times of its own clock that it keeps in memory alone.
 * Both are the time at which a heartbeat went out, so neither is ever too late. An answer that names a gap, or that
 * comes while a list or a loss waits for its `save`, moves neither of them.
 * `listConfirmedAt`: fan-out copied by the saved list then, so a loss of that list shows from then on. The host saves it
 * with each write of what it has handled, and gives it back as `SessionMailOptions.listConfirmedAt`. Absent until there
 * was one in this run.
 * `nothingMissingAt`: for each mailbox that is read, when nothing lay in it that the host did not have.
 */
export interface MailStatus {
  readonly number: { readonly seq: bigint; readonly log_seq: bigint; readonly log_id: string };
  readonly reach: bigint;
  readonly answered?: { readonly seq: bigint; readonly log_seq: bigint; readonly log_id: string };
  readonly movedAt?: number;
  readonly oldestOpen?: number;
  readonly handledAbove: number;
  readonly live: number;
  readonly page: number;
  readonly dropped: number;
  readonly reads: Readonly<Record<string, number>>;
  readonly listConfirmedAt?: number;
  readonly nothingMissingAt: ReadonlyMap<string, number>;
}
