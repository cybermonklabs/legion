import type { Envelope } from "@legion/contracts";
import type {
  EnvoyContextAuthority,
  EnvoyPresence,
  NativeHeaders,
  SessionMailCopy,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import type { NativeClock } from "../../../src/native/clock";

export type RunVerb = "heartbeat" | "list" | "mail" | "receipt" | "refuse";

export interface RunRights {
  readonly context: string;
  readonly authority: EnvoyContextAuthority;
}

/** One request as it leaves the library. Its subject has the verb, the session and `context`. */
export interface RunCall {
  readonly verb: RunVerb;
  readonly connection: number;
  readonly context: string;
  readonly body: string;
}

/** `connection` is the one that brought the copy, which can be the one before the present one. */
export interface RunLiveCopy {
  readonly connection: number;
  readonly headers: NativeHeaders;
  readonly body: string;
}

export type SessionItem =
  | { readonly kind: "message"; readonly mail: SessionMailCopy; readonly envelope: Envelope }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "gap"; readonly gap: SessionMailPageGap };

export type HostWord = "handled" | "not-now" | "never";

/**
 * `notNows` is how many times this program has heard "not now" for the item when it starts the call. `answer` may be
 * called long after, and never comes once the program is gone.
 */
export interface RunGiven {
  readonly item: SessionItem;
  readonly notNows: number;
  readonly answer: (word: HostWord) => void;
}

export interface TopicChange {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
  readonly wasFollowed?: true;
}

export interface ListAt {
  readonly logId: string;
  readonly listSeq: bigint;
  readonly cameBy?: number;
}

export interface SavedList {
  readonly at: ListAt;
  readonly topics: readonly string[];
}

export interface LeftOut {
  readonly topic: string;
  readonly what: readonly string[];
}

export type SessionWord =
  | { readonly kind: "project-lost"; readonly project: string; readonly since: number }
  | {
      readonly kind: "project-back";
      readonly project: string;
      readonly since: number;
      readonly until: number;
    }
  | { readonly kind: "mail-may-be-missing"; readonly since?: number; readonly until?: number };

/** What the host writes in one step. A field that stands for no news is empty or absent. */
export interface SessionNews {
  readonly answered: readonly string[];
  readonly list?: SavedList & { readonly leavesOut: readonly LeftOut[] };
  readonly changes?: readonly TopicChange[];
  readonly refused: readonly {
    readonly topic: string;
    readonly reason: string;
    readonly instead?: string;
  }[];
  readonly takenOff: readonly { readonly topic: string; readonly reason: string }[];
  readonly takenOn: readonly { readonly topic: string; readonly reason: string }[];
  readonly followsGone?: true;
  readonly pathChangeSaved?: string;
  readonly listWasAsked?: true;
  readonly listAskIsOver?: true;
  readonly projectRecord?: string;
  readonly notices?: readonly SessionWord[];
}

export type SessionTold =
  | { readonly kind: "last-handled"; readonly messageId: string }
  | { readonly kind: "mail-silent"; readonly since: number }
  | { readonly kind: "mail-answers" }
  | { readonly kind: "changes-silent"; readonly since: number; readonly topics: readonly string[] }
  | { readonly kind: "changes-answered"; readonly topics: readonly string[] }
  | { readonly kind: "call-unfit"; readonly call: RunVerb };

export type ReadReason = "first page" | "higher number" | "more" | "gap" | "put off" | "again";

/** Times are those of the clock in milliseconds, and numbers those of the session's own mailbox. */
export interface MailStatus {
  readonly listConfirmedAt?: number;
  readonly nothingMissingAt?: number;
  readonly number: number;
  readonly answered: number;
  readonly handledAbove: number;
  readonly oldestOpenSince?: number;
  readonly cameLive: number;
  readonly cameByPage: number;
  readonly droppedLive: number;
  readonly reads: Readonly<Partial<Record<ReadReason, number>>>;
  readonly reach?: number;
  readonly placeMovedAt?: number;
}

/** What the host has saved, as a program gets it when it starts. */
export interface ClientStart {
  readonly session: string;
  readonly presence: EnvoyPresence;
  readonly rights: RunRights;
  readonly changes: readonly TopicChange[];
  readonly savedList?: SavedList;
  readonly listWasAsked: boolean;
  readonly isNew: boolean;
  readonly projectRecord?: string;
  readonly pathChangeSaved?: string;
  readonly listConfirmedAt: number;
}

/** All that a library can reach. `random` gives numbers from 0 to below 1. */
export interface SessionRunOutside {
  readonly clock: NativeClock;
  readonly random: () => number;
  /** The answer can come late, twice or never. */
  readonly call: (call: RunCall, answer: (body: string) => void) => void;
  /** False if the giving itself failed, which counts as "not now". */
  readonly give: (given: RunGiven) => boolean;
  /** One at a time. `isSaved` is false if the host could not write. */
  readonly save: (news: SessionNews, done: (isSaved: boolean) => void) => void;
  readonly wholeList: (done: (topics: readonly TopicChange[] | "not-known") => void) => void;
  readonly tell: (told: SessionTold) => void;
}

/** One program of one session. Each call returns at once. */
export interface SessionRunClient {
  /** The session has other rights from now on. The connection counts for nothing until `up` names a new one. */
  rights(rights: RunRights): void;
  up(connection: number): void;
  down(connection: number): void;
  live(copy: RunLiveCopy): void;
  /** Wishes that the host has saved. */
  change(changes: readonly TopicChange[]): void;
  status(): MailStatus;
  stop(withinMs?: number): void;
  end(withinMs?: number): void;
  /** The process is gone, and nothing that it had asked for is answered any more. */
  crash(): void;
}

export type StartSessionRunClient = (
  outside: SessionRunOutside,
  start: ClientStart
) => SessionRunClient;
