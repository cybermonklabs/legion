import type { Envelope } from "@legion/contracts";
import type { RoleGiven, RoleHost, RoleName, RoleWord, SessionNotice } from "../native/host";
import type { LeftOut, ReplacedAnswer, TopicChange } from "./records";

export interface SessionMailCopy {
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
  readonly last_lost?: bigint | undefined;
  readonly since: number;
  readonly to?: string | undefined;
  readonly followsSlept?: boolean | undefined;
}

export interface SessionMessage {
  readonly kind: "message";
  readonly mail: SessionMailCopy;
  readonly envelope: Envelope;
  readonly from?: string | undefined;
  readonly handledElsewhere?: "yes" | "maybe" | undefined;
  readonly givenAgain?: boolean | undefined;
  readonly givenAt?: number | undefined;
}

export interface UnreadableMessage {
  readonly kind: "unreadable";
  readonly messageId: string;
  readonly reason:
    | { readonly kind: "newer_format"; readonly format?: number | undefined }
    | { readonly kind: "unreadable" };
}

export type SavedWord = Exclude<RoleWord, { readonly never: unknown }>;

export type SessionGiven =
  | (SessionMessage & { readonly answer: (word: RoleWord) => void })
  | (UnreadableMessage & { readonly answer: (word: SavedWord) => void })
  | {
      readonly kind: "gap";
      readonly gap: SessionGap;
      readonly answer: (word: SavedWord) => void;
    };

export type SessionWord =
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number }
  | {
      readonly kind: "project-back";
      readonly project: string;
      readonly since: number;
      readonly until: number;
    }
  | { readonly kind: "mail-may-be-missing" };

export interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
}

export interface TopicRefusal {
  readonly topic: string;
  readonly reason: string;
  readonly instead?: string | undefined;
}

export interface SessionNews {
  readonly answered: readonly string[];
  readonly list?:
    | {
        readonly topics: readonly string[];
        readonly leavesOut: readonly LeftOut[];
        readonly at: ListAt;
      }
    | undefined;
  readonly refused: readonly TopicRefusal[];
  readonly takenOff: readonly TopicRefusal[];
  readonly followsGone?: true | undefined;
  readonly pathChangeSaved?: string | undefined;
  readonly listAskIsOver?: true | undefined;
  readonly replaced?: readonly ReplacedAnswer[] | undefined;
  readonly leftOut?: { readonly count: number; readonly since: number } | undefined;
  readonly projectRecord?: string | undefined;
  readonly notices?: readonly SessionWord[] | undefined;
}

export type SessionMailNotice =
  | SessionNotice
  | { readonly kind: "last-handled"; readonly messageId: string }
  | { readonly kind: "mail-silent"; readonly since: number }
  | { readonly kind: "mail-answers" }
  | { readonly kind: "call-unfit"; readonly field: string }
  | { readonly kind: "changes-silent"; readonly since: number }
  | { readonly kind: "changes-answered" }
  | { readonly kind: "sign-in-refused"; readonly differs: string }
  | { readonly kind: "project-gone"; readonly project: string };

export interface MailHost {
  give(given: RoleGiven | SessionGiven): void | Promise<void>;
  tell(role: RoleName, notice: Parameters<RoleHost["tell"]>[1]): void;
  tellSession(notice: SessionMailNotice): void;
}

export interface SessionMailHost extends MailHost {
  save(news: SessionNews): Promise<void>;
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

export interface SessionMailOptions {
  readonly changes: readonly TopicChange[];
  readonly listAt?: ListAt | undefined;
  readonly pathChangeSaved?: string | undefined;
  readonly replaced: readonly {
    readonly session: string;
    readonly answer?: ReplacedAnswer["answer"] | undefined;
  }[];
  readonly projectRecord: string;
  readonly listWasAsked: boolean;
  readonly handledBefore?: readonly string[] | undefined;
  readonly isNew: boolean;
}
