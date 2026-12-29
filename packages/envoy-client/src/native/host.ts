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

interface GapItem {
  readonly kind: "gap";
  readonly at: number;
}

export type RoleItem = CopyItem | GapItem;

type GapWord = "handled" | "handled-before" | "not-now";
export type RoleWord = GapWord | "never" | { readonly never: AgentInputRefusalCase };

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
  | (CopyItem & { readonly answer: (word: RoleWord) => void })
  | (GapItem & { readonly answer: (word: GapWord) => void })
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

export interface SessionMailCopy {
  readonly message_id: string;
  readonly first_at: number;
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly origin_project: string;
  readonly body: string;
}

/**
 * Its whole name is every field but `open_start` and `followsSlept`. A `kind` that the library does
 * not know comes as it stands.
 */
export interface SessionGap {
  readonly kind: string;
  readonly session: string;
  readonly mailbox_id: string;
  readonly last_lost?: bigint;
  readonly since: number;
  /** What is missing can begin before `since`, and the service cannot know when. */
  readonly open_start?: boolean;
  readonly to?: string;
  readonly followsSlept?: boolean;
}

export type SessionItem =
  | {
      readonly kind: "message";
      readonly mail: SessionMailCopy;
      readonly envelope: Envelope;
      /** The replaced session in whose mailbox it lay. */
      readonly from?: string;
      readonly handledElsewhere?: "yes" | "maybe";
      /** It comes again on an operator's word, given at `givenAt`. The host shows it once for each pair of id and time. */
      readonly givenAgain?: true;
      readonly givenAt?: number;
    }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      /** What the refusal will say once the host has saved this. A kind that the library does not know is a newer format without a number. */
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "gap"; readonly gap: SessionGap };

export type SessionGiven =
  | (Extract<SessionItem, { kind: "message" }> & { readonly answer: (word: RoleWord) => void })
  | (Exclude<SessionItem, { kind: "message" }> & { readonly answer: (word: GapWord) => void });

/** The host makes the id and saves the change before it hands it on. */
export interface TopicChange {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
}

/**
 * The number of a list in the log, and the move by which the session's stay on this path began, as
 * Envoy's answer named both. `cameBy` is absent if the session never moved. The host saves it whole,
 * also with a field that it does not know, and compares nothing in it.
 */
export interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
  readonly cameBy?: number;
}

export interface LeftOut {
  readonly topic: string;
  readonly what: readonly string[];
}

/** `held` names who has its mail. `later` is an answer too: its mail comes once it no longer runs. */
export interface ReplacedAnswer {
  readonly session: string;
  readonly answer: "taken" | "later" | "held" | "unknown" | "went-back";
  readonly by?: string;
  readonly since?: number;
}

/** The host saves it whole, reads nothing in it, and gives it back unchanged. At most 64 KiB. */
export type ProjectRecord = string;

export type SessionWord =
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number }
  /** Mail of this project may be missing in this time. One with an earlier `since` takes the place of the one before. */
  | {
      readonly kind: "project-back";
      readonly project: string;
      readonly since: number;
      readonly until: number;
    }
  /**
   * Mail may be missing, and nobody can say of which project. With both times: from a time in which
   * this session could not see everything. With neither: of the last 72 hours, since the record of
   * projects was lost.
   */
  | { readonly kind: "mail-may-be-missing"; readonly since?: number; readonly until?: number };

/** What the host saves in one step. Each field stands only where there is news of it. */
export interface SessionNews {
  /** The ids of changes: strike these and no others. */
  readonly answered: readonly string[];
  /** `at` stands with each list. The host saves it in the same write, under this session's id. */
  readonly list?: {
    readonly topics: readonly string[];
    readonly leavesOut: readonly LeftOut[];
    readonly at: ListAt;
  };
  /**
   * Changes that the library made itself, in the same write as the list: topics of a whole list
   * that went out without the host's changes, and that the service cannot judge yet. The host saves
   * each as one of its own without an answer, with the id that it has here, in front of all others
   * that have none, and gives them back in that order: an end that the agent made meanwhile stays
   * the later one. `answered` ends it like any other.
   */
  readonly changes?: readonly TopicChange[];
  readonly refused: readonly {
    readonly topic: string;
    readonly reason: string;
    readonly instead?: string;
  }[];
  /**
   * Topics that ended without a word of this program's agent. The reason is the service's, or
   * `changed_elsewhere`: the library took in a list that is not the result of its own change, and
   * the topic is not in it.
   */
  readonly takenOff: readonly { readonly topic: string; readonly reason: string }[];
  /**
   * Topics that the session follows without a new word of this program's agent. `move`: the service
   * added them after a move, and names them until the host has saved them. `changed_elsewhere`: as
   * in `takenOff`, for a topic that is new there, or that was missing there and is added again from
   * the saved list.
   */
  readonly takenOn: readonly {
    readonly topic: string;
    readonly reason: "move" | "changed_elsewhere";
  }[];
  /** Neither side had a list. The host saves this first, and only then the empty list goes out. */
  readonly followsGone?: true;
  /** A word of the service about the session's last move. The host saves the newest one and gives it at the next start. */
  readonly pathChangeSaved?: string;
  /**
   * The service has no list, and the library sends the one that it remembers once this is saved. The
   * host makes the same mark as when it is asked for `wholeList`, and gives no list for it.
   */
  readonly listWasAsked?: true;
  /** The first page after a whole list had no gap: no topic slept. */
  readonly listAskIsOver?: true;
  /** For each session that this one replaced and that the service has answered for. */
  readonly replaced?: readonly ReplacedAnswer[];
  /** Older ones beyond the newest 1,000. `since` is when the newest of them was replaced. */
  readonly leftOut?: { readonly count: number; readonly since: number };
  /** The library's own record of the session's projects. It takes the place of the one before. */
  readonly projectRecord?: ProjectRecord;
  /** What the agent has to hear. The host saves these as owed in the same write, and shows each once. */
  readonly notices?: readonly SessionWord[];
}

/** What needs no record: it is told while it is true. */
export type SessionMailNotice =
  | SessionNotice
  /** The last copy that the host handled, once at the start and before any message. */
  | { readonly kind: "last-handled"; readonly messageId: string }
  | { readonly kind: "mail-silent"; readonly since: number }
  | { readonly kind: "mail-answers" }
  /** The service refused a call as malformed. Once for each kind of call, until one of that kind is taken. */
  | { readonly kind: "call-unfit"; readonly call: "list" | "mail" | "receipt" | "refuse" }
  | { readonly kind: "changes-silent"; readonly since: number; readonly topics: readonly string[] }
  | { readonly kind: "changes-answered"; readonly topics: readonly string[] }
  /** Without `differs` the sign-in did not say which. Once until a sign-in is taken. */
  | { readonly kind: "sign-in-refused"; readonly differs?: "projects" | "access" | "identity" }
  /** The same loss goes through `save` too. This one comes at once, also while 16 calls are open. */
  | { readonly kind: "project-gone"; readonly project: string };

export interface MailHost {
  /** A role's item names its role. A session's item names none. */
  give(given: RoleGiven | SessionGiven): void | Promise<void>;
  tell(role: RoleName, notice: RoleNotice): void;
  tellSession(notice: SessionNotice): void;
}

/** A host that takes session mail too. The library asks for these calls only then. */
export interface SessionMailHost extends MailHost {
  tellSession(notice: SessionMailNotice): void;
  /** One at a time. If it fails, it comes again after 5 seconds. It holds back no mail. */
  save(news: SessionNews): Promise<void>;
  /**
   * Asked where the service has no list and the library knows none, and where the service's list
   * stands in another log or under a lower number than the library's. The host first saves each of
   * its topics as a change without an answer, and gives those. So a crash after it loses none that
   * has to wait.
   */
  wholeList(): Promise<readonly TopicChange[] | "not-known">;
}

export interface SessionMailOptions {
  /** The changes that the host saved and that never had an answer, in the order in which it made them. */
  readonly changes: readonly TopicChange[];
  /**
   * The list that the host saved last under this session's id, with its `at`, exactly as `save`
   * brought it: without the changes that had no answer. A copy of a conversation has another id, so
   * it has none.
   */
  readonly savedList?: { readonly at: ListAt; readonly topics: readonly string[] };
  /**
   * The newest `listConfirmedAt` that the host has saved. If it has none: after a lost record the
   * time at which the host noticed the loss, and else the time at which this session first connected
   * on this path. It stands whenever `savedList` does, and counts with it alone: the library takes
   * it as the last moment at which it knew that list, until a heartbeat of this run confirms one.
   */
  readonly listConfirmedAt?: number;
  /** The newest `pathChangeSaved` that the host has saved, unchanged. */
  readonly pathChangeSaved?: string;
  /** Every session that this one replaced, newest first, each with the answer that the host has saved. */
  readonly replaced?: readonly {
    readonly session: string;
    readonly answer?: ReplacedAnswer["answer"];
  }[];
  /**
   * The newest `projectRecord` that the host has saved. "none" if this session never had one: a new
   * session, or its first start on this path. "lost" if it had one and the host has it no more.
   */
  readonly projectRecord?: ProjectRecord | "none" | "lost";
  /** True from the write of `wholeList`, or of `listWasAsked` in `save`, until it is over. Never for a new session. */
  readonly listWasAsked?: boolean;
  /** What the old session's `end` gave, in the same program. */
  readonly handledBefore?: readonly string[];
  /**
   * True if this program starts the session's id for the first time: on an empty conversation, and
   * with no list in the host's record that the service had stored for that id. Whoever made the id:
   * in Legion the daemon does. So a program that dies before the first `stored` says it once more at
   * its next start.
   */
  readonly isNew: boolean;
}
