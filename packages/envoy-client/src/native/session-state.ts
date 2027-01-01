import type { Envelope } from "@legion/contracts";
import type {
  CiReference,
  HeartbeatMail,
  SessionCallAnswer,
  SessionHandled,
  SessionListChange,
  SessionListEnd,
  SessionListResult,
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
  SessionMailRequest,
  SessionPlaces,
  SessionReadOneRequest,
  SessionReadOneResult,
  SessionReceiptRequest,
  SessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import type { CallBound } from "./call-bound";
import type { Follows, ListCall, ListMoment } from "./follows";
import type { GivenAgain, NamedCopy } from "./given-again";
import type { HostWord, SessionNotice } from "./host";
import type { ListRow } from "./list-row";
import { type ReadCall, type ReadReason, TRY_MS } from "./mailbox";
import { type Mailboxes, type ReceiptOfAll, storeOf } from "./other-mailboxes";
import type { Row } from "./row";
import type { CiLookups } from "./session-ci";
import { type Elsewheres, elsewhereUntil, type Naming } from "./session-elsewhere";
import type { SessionNews, TopicChange } from "./session-news";
import type { Refusals } from "./session-refusals";
import type { SessionUnder } from "./session-rights";
import { type Pace, sent } from "./session-waits";
import { PAUSES } from "./wait";
import type { SessionWatch, WatchNotice } from "./session-watch";

/** What the reference of a CI event says of it, and why its text is missing: its store has it no more (`ended`), it is
 * too large to be sent, or the store did not answer in time (`unavailable`). `check` is the name of a check, and `id`
 * GitHub's id of the run or the number of the pull request. */
export interface CiWithoutText {
  readonly reason: "ended" | "too_large" | "unavailable";
  readonly kind: string;
  readonly action: string;
  readonly repository: string;
  readonly commit: string;
  readonly check?: string | undefined;
  readonly id?: number | undefined;
  readonly attempt?: number | undefined;
}

export type SessionItem =
  | {
      readonly kind: "message";
      readonly mail: SessionMailCopy;
      readonly envelope: Envelope;
      /** The replaced session in whose mailbox the message lay. */
      readonly from?: string;
      /** Another session has handled the message, or may have. */
      readonly handledElsewhere?: "yes" | "maybe";
      /** The message is a CI event without its text. `mail` and `envelope` are then only the reference to it. */
      readonly ciWithoutText?: CiWithoutText;
      /** An operator gives the message again, or a server brought it late, and when, in milliseconds since 1970. Both stand
       * together. The host shows it once for each pair of `message_id` and `givenAt`, although it can know the id. */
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
  | { readonly kind: "gap"; readonly gap: SessionMailPageGap; readonly followsSlept?: true };

interface SignInRefused {
  readonly kind: "sign-in-refused";
  readonly differs?: "projects" | "access" | "identity";
}

export type SessionMailNotice =
  | SessionNotice
  | WatchNotice
  | { readonly kind: "last-handled"; readonly messageId: string }
  | {
      readonly kind: "call-unfit";
      readonly call: "list" | "mail" | "receipt" | "refuse" | "read";
    }
  | SignInRefused
  | { readonly kind: "project-gone"; readonly project: string }
  /** No connection opens while the sign-in gives this reason for naming no path. It is asked again. */
  | { readonly kind: "path-unknown"; readonly reason: string }
  /** The session's mail is on the old path, and this object opens no connection any more. None of the changes had an answer here. */
  | { readonly kind: "old-path"; readonly changes: readonly TopicChange[] };

export type SessionRequest =
  | {
      readonly verb: "list";
      readonly request:
        | Omit<SessionListChange, "request_id" | "presence">
        | Omit<SessionListEnd, "request_id">;
    }
  | { readonly verb: "mail"; readonly request: Omit<SessionMailRequest, "request_id"> }
  | { readonly verb: "receipt"; readonly request: ReceiptRequest }
  | { readonly verb: "refuse"; readonly request: Omit<SessionRefuseRequest, "request_id"> }
  | { readonly verb: "read"; readonly request: Omit<SessionReadOneRequest, "request_id"> };

export type SessionAnswer = SessionCallAnswer<
  | SessionListResult
  | SessionMailPage
  | SessionPlaces
  | SessionReadOneResult
  | { readonly status: string }
>;

export interface HeartbeatFence {
  readonly connection: number;
  readonly list: ListMoment;
  readonly receipts: number;
  readonly pages: number;
  readonly words: number;
  readonly sentAt: number;
}

export type SessionEvent =
  | { readonly kind: "time"; readonly isStarting?: boolean }
  | { readonly kind: "up" | "rights"; readonly under: SessionUnder }
  | {
      readonly kind:
        | "down"
        | "rights-ended"
        | "no-rights"
        | "old-path"
        | "beat"
        | "presence-ended"
        | "roles-ended"
        | "signed-in-again";
    }
  | SignInRefused
  | {
      readonly kind: "live";
      readonly own: boolean;
      readonly live: SessionLiveCopy;
      readonly connection?: number;
    }
  | {
      readonly kind: "live-unreadable";
      readonly mailbox?: { readonly id: string; readonly seq: bigint };
      readonly own: boolean;
      readonly connection?: number;
    }
  | { readonly kind: "answer"; readonly call: number; readonly answer: SessionAnswer }
  | { readonly kind: "malformed"; readonly call: number }
  | { readonly kind: "handled-before"; readonly ids: readonly string[] }
  | { readonly kind: "capabilities"; readonly capabilities: readonly string[] }
  | { readonly kind: "word"; readonly call: number; readonly word: HostWord }
  | { readonly kind: "failure"; readonly call: number; readonly error: unknown }
  | { readonly kind: "path-unknown"; readonly reason: string }
  | { readonly kind: "changes"; readonly changes: readonly TopicChange[] }
  | { readonly kind: "whole"; readonly words: readonly TopicChange[] | "not-known" }
  | { readonly kind: "whole-failed" }
  | { readonly kind: "saved" | "save-failed"; readonly id: number }
  | {
      readonly kind: "heartbeat";
      readonly fence: HeartbeatFence;
      readonly mail?: HeartbeatMail | undefined;
    }
  | { readonly kind: "close"; readonly withinMs: number }
  | { readonly kind: "end"; readonly withinMs: number; readonly isReplaced?: boolean };

export type SessionAct =
  | { readonly kind: "call"; readonly call: number; readonly request: SessionRequest }
  | { readonly kind: "give"; readonly call: number; readonly item: SessionItem }
  | { readonly kind: "save"; readonly id: number; readonly news: SessionNews }
  | { readonly kind: "whole" | "ready" | "end-presence" | "sign-in-again" }
  | { readonly kind: "tell"; readonly notice: SessionMailNotice }
  | { readonly kind: "beat-by"; readonly at: number }
  | { readonly kind: "project-removed"; readonly messageId: string; readonly project: string }
  | { readonly kind: "failed"; readonly error: unknown }
  | {
      readonly kind: "line";
      readonly what: string;
      readonly since: number;
      readonly messageId?: string;
      readonly moves?: boolean;
    };

export type Queued =
  | {
      /** @internal The name of the mailbox in which the copy lies (`boxOfCopy`). */
      readonly store: string;
      readonly mail: SessionMailCopy;
      readonly item: Exclude<SessionItem, { kind: "gap" }>;
      readonly isOnlyLive?: true;
      /** @internal The message is the reference of a CI event, whose text is still to come. */
      readonly reference?: CiReference;
      /** @internal The copies of it whose text has ended, while another copy is asked for. */
      readonly ended?: readonly NamedCopy[];
    }
  | { readonly gap: SessionMailPageGap; readonly followsSlept?: true };

export type ReceiptRequest = Omit<SessionReceiptRequest, "request_id">;

export type Attempt = {
  readonly call: number;
  readonly pages: number;
  readonly words: number;
  readonly isRepeated?: true;
} & (
  | { readonly kind: "list"; readonly list: ListCall }
  | { readonly kind: "mail"; readonly read: ReadCall }
  | {
      readonly kind: "receipt";
      readonly request: ReceiptRequest & ReceiptOfAll;
    }
  | { readonly kind: "refuse"; readonly messageId: string; readonly store: string }
  | { readonly kind: "end"; readonly listId: string }
);

/** @internal What this connection knows of a record that has no room for a further gap. */
export interface FullRecord {
  /** @internal The newest call when a refusal said so. One read goes for the gaps after it. */
  readonly readAfter?: number;
  /** @internal The gaps that flagged pages have brought, with the mailbox and the log of the newest. */
  readonly page?: {
    readonly mailbox_id: string;
    readonly log_id: string;
    readonly gaps: ReadonlySet<string>;
  };
}

/** @internal A flagged page counts until an ordinary page comes, or another mailbox than its own becomes the `present` one after it. */
export const withoutFullPage = ({ page, ...full }: FullRecord, present?: string): FullRecord =>
  page !== undefined && page.mailbox_id === present ? { ...full, page } : full;

export type Lane = "list" | "mail" | "receipt" | "end";

interface PastTry {
  readonly attempt: Attempt;
  readonly until: number;
}

export interface Session extends Mailboxes {
  readonly name: string;
  readonly capabilities: readonly string[];
  readonly limits: { readonly hostCalls: number };
  readonly up: boolean;
  readonly barred: boolean;
  readonly version: number;
  readonly follows: Follows;
  readonly awaitsHandled?: true | undefined;
  readonly row: Row<Queued>;
  readonly again: GivenAgain;
  readonly refusals: Refusals;
  readonly calls: number;
  readonly bound: CallBound;
  readonly attempts: readonly Attempt[];
  readonly past: ReadonlyMap<number, PastTry>;
  readonly lanes: Readonly<Record<Lane, Pace>>;
  readonly ci: CiLookups;
  readonly elsewhere: Elsewheres;
  readonly handledAnswered: SessionHandled | null;
  readonly listConfirmedAt?: number;
  readonly nothingMissingAt: ReadonlyMap<string, number>;
  readonly receipts: number;
  readonly lastHandledTold: boolean;
  /** @internal For each session whose mailbox is read, the highest number there of a message that the host has had. */
  readonly atHost: ReadonlyMap<string, bigint>;
  readonly counters: {
    readonly live: number;
    readonly page: number;
    readonly dropped: number;
    readonly reads: Readonly<Partial<Record<ReadReason, number>>>;
  };
  readonly movedAt?: number | undefined;
  readonly hostPause?: number | undefined;
  /** @internal When the host last put off each message. One whose five seconds are over leaves with the next put-off. */
  readonly putAside: ReadonlyMap<string, number>;
  /** @internal The furthest place of each session that the pages of a mailbox have reached in this program, the mailbox with the newest page
   * last. */
  readonly furthest: ReadonlyMap<string, ReadonlyMap<string, bigint>>;
  readonly gapDemand?: number | undefined;
  readonly full: FullRecord;
  /** @internal A sign-in of this connection is stored. */
  readonly hasSignedIn?: true | undefined;
  readonly unknownSince?: number | undefined;
  readonly offSince?: number | undefined;
  readonly whole?: { readonly until?: number } | undefined;
  readonly saving?: { readonly id: number; readonly until?: number } | undefined;
  /** @internal A change that the session starts with gets its time with the first event. */
  readonly changeSince: ReadonlyMap<string, number | undefined>;
  readonly mailHeldSince?: number | undefined;
  readonly watched: SessionWatch;
  readonly quietBeats: number;
  readonly unfit: ReadonlySet<SessionRequest["verb"]>;
  /** @internal How many tries of the list in a row have found another program's list. */
  readonly changedTries: number;
  /** @internal How many tries of the whole list in a row have heard `no_list`. */
  readonly wholeTries: number;
  /**
   * @internal The lists in a row that have heard `no_list`, without the whole lists that followed. Their pause begins
   * once the recovery is stored, and holds back every list but one that the mail waits for.
   */
  readonly lost: { readonly tries: number; readonly pace?: Pace };
  readonly listRow: ListRow;
  readonly end?: {
    readonly forever: boolean;
    readonly last: number;
    readonly sendAt: number;
    readonly sent: boolean;
    readonly answered: boolean;
    readonly presence: boolean;
    /** @internal Every end waits first for the event `roles-ended`. */
    readonly awaitsRoles: boolean;
    /** @internal The end of a replaced session waits for no open call: what the host has not handled goes to the next one. */
    readonly awaitsHost: boolean;
    readonly listId?: string | undefined;
  };
  readonly ready: boolean;
}

export interface Turn {
  state: Session;
  readonly now: number;
  readonly random: () => number;
  readonly acts: SessionAct[];
  readonly due: number[];
}

export function update(turn: Turn, change: Partial<Session>): void {
  turn.state = { ...turn.state, ...change };
}

export function lane(turn: Turn, name: Lane, pace: Pace): void {
  update(turn, { lanes: { ...turn.state.lanes, [name]: pace } });
}

export function later(turn: Turn, at: number | undefined): void {
  if (at !== undefined && at > turn.now) turn.due.push(at);
}

type SentWith = "call" | "pages" | "words";

export function send(
  turn: Turn,
  request: SessionRequest,
  attempt:
    | Omit<Extract<Attempt, { kind: "list" }>, SentWith>
    | Omit<Extract<Attempt, { kind: "mail" }>, SentWith>
    | Omit<Extract<Attempt, { kind: "receipt" }>, SentWith>
    | Omit<Extract<Attempt, { kind: "refuse" }>, SentWith>
    | Omit<Extract<Attempt, { kind: "end" }>, SentWith>
): number {
  const call = turn.state.calls + 1;
  const { mailbox, others } = turn.state;
  const attempts = turn.state.attempts.map((open) =>
    open.kind === attempt.kind &&
    (attempt.kind !== "refuse" || (open.kind === "refuse" && open.messageId === attempt.messageId))
      ? { ...open, isRepeated: true as const }
      : open
  );
  update(turn, {
    calls: call,
    attempts: [...attempts, { ...attempt, call, pages: mailbox.pages, words: others.words }],
  });
  turn.acts.push({ kind: "call", call, request });
  return call;
}

export function waiting(turn: Turn, name: Lane, call: number, pauses = PAUSES): void {
  const pace = sent(turn.state.lanes[name], call, turn.now, turn.random, pauses);
  lane(turn, name, pace);
  later(turn, pace.wait?.until);
}

export function newestHandled(
  old: SessionHandled | null,
  next: SessionHandled | null,
  log: string
): SessionHandled | null {
  return next !== null &&
    (old === null ||
      (old.log_id === next.log_id ? next.log_seq > old.log_seq : next.log_id === log))
    ? next
    : old;
}

export function drop(turn: Turn, call: number): void {
  update(turn, { attempts: turn.state.attempts.filter((attempt) => attempt.call !== call) });
}

export function namingOf(attempt: Attempt): Naming | undefined {
  const { kind } = attempt;
  if (kind === "refuse") return { kind, store: storeOf(attempt.store) };
  const { mailbox_id: store = undefined } =
    kind === "receipt" ? attempt.request : kind === "mail" ? attempt.read : {};
  return store === undefined || kind === "list" || kind === "end" ? undefined : { kind, store };
}

export function isHeldElsewhere(turn: Turn, naming: Naming): boolean {
  const until = elsewhereUntil(turn.state.elsewhere, naming);
  later(turn, until);
  return turn.now < until;
}

export function outdate(turn: Turn, which: (attempt: Attempt) => boolean): void {
  const until = turn.now + TRY_MS;
  const past = new Map([...turn.state.past].filter(([, one]) => turn.now < one.until));
  for (const attempt of turn.state.attempts)
    if (which(attempt)) past.set(attempt.call, { attempt, until });
  update(turn, { past, attempts: turn.state.attempts.filter((attempt) => !which(attempt)) });
}

export function remove(turn: Turn, kind: Attempt["kind"], through = Infinity): void {
  update(turn, {
    attempts: turn.state.attempts.filter(
      (attempt) => attempt.kind !== kind || attempt.call > through
    ),
  });
}
