import type { Envelope } from "@legion/contracts";
import type {
  AgentInputRefusalCase,
  RoleMailCopy,
  RoleRefuseRequest,
} from "@legion/contracts/envoy-native";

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

type SavedWord = "handled" | "handled-before" | "not-now";
export type HostWord = SavedWord | "never" | { readonly never: AgentInputRefusalCase };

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
      readonly answer: (word: SavedWord) => void;
    }
  | (GapItem & { readonly answer: (word: SavedWord) => void })
);

export type SessionNotice =
  | { readonly kind: "presence-silent"; readonly since: number }
  | { readonly kind: "presence-answers" }
  | { readonly kind: "presence-refused"; readonly code: string }
  | { readonly kind: "presence-unfit"; readonly field: string }
  | { readonly kind: "no-rights" };

export interface RoleHost {
  give(given: RoleGiven): void | Promise<void>;
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}

interface SessionMailCopy {
  readonly message_id: string;
  readonly first_at: number;
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly origin_project: string;
  readonly body: string;
}

export interface SessionGap {
  readonly kind: string;
  readonly session: string;
  readonly mailbox_id: string;
  readonly last_lost?: bigint;
  readonly since: number;
  readonly open_start?: boolean;
  readonly to?: string;
  readonly followsSlept?: boolean;
}

export type SessionItem =
  | {
      readonly kind: "message";
      readonly mail: SessionMailCopy;
      readonly envelope: Envelope;
      readonly from?: string;
      readonly handledElsewhere?: "yes" | "maybe";
      readonly givenAgain?: true;
      readonly givenAt?: number;
    }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "gap"; readonly gap: SessionGap };

export type SessionGiven =
  | (Extract<SessionItem, { kind: "message" }> & { readonly answer: (word: HostWord) => void })
  | (Exclude<SessionItem, { kind: "message" }> & { readonly answer: (word: GapWord) => void });

export interface TopicChange {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
  readonly wasFollowed?: true;
}

interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
  readonly cameBy?: number;
}

export interface LeftOut {
  readonly topic: string;
  readonly what: readonly string[];
}

export interface ReplacedAnswer {
  readonly session: string;
  readonly answer: "taken" | "later" | "held" | "unknown" | "went-back";
  readonly by?: string;
  readonly since?: number;
}

type ProjectRecord = string;

export type SessionWord =
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number }
  | {
      readonly kind: "project-back";
      readonly project: string;
      readonly since: number;
      readonly until: number;
    }
  | { readonly kind: "mail-may-be-missing"; readonly since?: number; readonly until?: number };

export interface SessionNews {
  readonly answered: readonly string[];
  readonly list?: {
    readonly topics: readonly string[];
    readonly leavesOut: readonly LeftOut[];
    readonly at: ListAt;
  };
  readonly changes?: readonly TopicChange[];
  readonly refused: readonly {
    readonly topic: string;
    readonly reason: string;
    readonly instead?: string;
  }[];
  readonly takenOff: readonly { readonly topic: string; readonly reason: string }[];
  readonly takenOn: readonly {
    readonly topic: string;
    readonly reason: "move" | "changed_elsewhere";
  }[];
  readonly followsGone?: true;
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: true;
  readonly listAskIsOver?: true;
  readonly replaced?: readonly ReplacedAnswer[];
  readonly leftOut?: { readonly count: number; readonly since: number };
  readonly projectRecord?: ProjectRecord;
  readonly notices?: readonly SessionWord[];
}

export type SessionMailNotice =
  | SessionNotice
  | { readonly kind: "last-handled"; readonly messageId: string }
  | { readonly kind: "mail-silent"; readonly since: number }
  | { readonly kind: "mail-answers" }
  | { readonly kind: "call-unfit"; readonly call: "list" | "mail" | "receipt" | "refuse" }
  | { readonly kind: "changes-silent"; readonly since: number; readonly topics: readonly string[] }
  | { readonly kind: "changes-answered"; readonly topics: readonly string[] }
  | { readonly kind: "sign-in-refused"; readonly differs?: "projects" | "access" | "identity" }
  | { readonly kind: "project-gone"; readonly project: string };

interface MailHost {
  give(given: RoleGiven | SessionGiven): void | Promise<void>;
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}

export interface SessionMailHost extends MailHost {
  tellSession(notice: SessionMailNotice): void;
  save(news: SessionNews): Promise<void>;
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

export interface SessionMailOptions {
  readonly changes: readonly TopicChange[];
  readonly savedList?: { readonly at: ListAt; readonly topics: readonly string[] };
  readonly listConfirmedAt: number;
  readonly pathChangeSaved?: string;
  readonly replaced?: readonly {
    readonly session: string;
    readonly answer?: ReplacedAnswer["answer"];
  }[];
  readonly projectRecord?: ProjectRecord | "none" | "lost";
  readonly listWasAsked?: boolean;
  readonly handledBefore?: readonly string[];
  readonly isNew: boolean;
}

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
