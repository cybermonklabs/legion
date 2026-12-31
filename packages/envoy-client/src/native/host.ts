import type { Envelope } from "@legion/contracts";
import type {
  AgentInputRefusalCase,
  RoleMailCopy,
  RoleRefuseRequest,
  SessionTopicGap,
} from "@legion/contracts/envoy-native";
import type { SessionGap, SessionNews, TopicChange } from "./session-news";
import type { SessionItem as Item, SessionMailNotice } from "./session-state";

export type { SessionMailOptions } from "./follows";
export type { ProjectRecord } from "./project-record";
export type { ListAt, SessionGap, SessionNews, SessionWord, TopicChange } from "./session-news";
export type { SessionMailNotice } from "./session-state";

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

/** What a host can say of an item that it can only save: it never refuses one. */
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

/** A message that cannot be read comes without its content, and is refused only after the host has
 *  saved its word on it: a program that ends in between gets it again. */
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

/** All that a host with role mail alone needs. */
export interface MailHost<Given = RoleGiven> {
  give(given: Given): void | Promise<void>;
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}

/** A followed topic that does not bring everything, and what it leaves out, both in the service's own words. */
export type LeftOut = SessionTopicGap;

/** The mark `followsSlept` stands in the gap, as it does where a list's answer has brought the gap. */
export type SessionItem =
  | Exclude<Item, { readonly kind: "gap" }>
  | { readonly kind: "gap"; readonly gap: SessionGap };

/** It names no role, and a `RoleGiven` names one. */
export type SessionGiven =
  | (Extract<SessionItem, { readonly kind: "message" }> & {
      readonly answer: (word: HostWord) => void;
    })
  | (Exclude<SessionItem, { readonly kind: "message" }> & {
      readonly answer: (word: GapWord) => void;
    });

/**
 * A host that takes session mail too. `save` comes one at a time and again after five seconds where it failed, and it
 * holds back no mail. `wholeList` is asked where only the host can still know the topics: it saves each as a change
 * without an answer before it gives them, so that a stop in between loses none.
 */
export interface SessionMailHost extends MailHost<RoleGiven | SessionGiven> {
  tellSession(notice: SessionMailNotice): void;
  save(news: SessionNews): Promise<void>;
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

/**
 * How far this program has read the session's mail, with two times of its own clock that it keeps in memory alone.
 * Both are the time at which a heartbeat went out, so neither is ever too late. An answer that names a gap moves neither
 * of them, nor does one that comes while a list waits for the host's topics, or a list or a loss for its `save`.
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
