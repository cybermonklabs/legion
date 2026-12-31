import type { Envelope } from "@legion/contracts";
import type {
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
  SessionReceiptRequest,
  SessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import type { CallBound } from "./call-bound";
import type { Follows, ListCall, ListMoment } from "./follows";
import type { HostWord, SessionNotice } from "./host";
import { type Mailbox, type ReadCall, type ReadReason, type ReceiptCall, TRY_MS } from "./mailbox";
import type { Row } from "./row";
import { type Elsewheres, elsewhereUntil, type Naming } from "./session-elsewhere";
import type { SessionNews, TopicChange } from "./session-news";
import type { Refusals } from "./session-refusals";
import type { SessionUnder } from "./session-rights";
import { type Pace, sent } from "./session-waits";
import type { SessionWatch, WatchNotice } from "./session-watch";

export type SessionItem =
  /**
   * `mail.origin_subject` is the name under which the message lies in the log. For a private project it can begin with
   * `private.<KEY>.`, where `mail.origin_project` is `<KEY>`: the host shows the name without that. One event can come
   * under both names, and it has the same event id under each.
   */
  | { readonly kind: "message"; readonly mail: SessionMailCopy; readonly envelope: Envelope }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "gap"; readonly gap: SessionMailPageGap; readonly followsSlept?: true };

export type SessionMailNotice =
  | SessionNotice
  | WatchNotice
  | { readonly kind: "last-handled"; readonly messageId: string }
  | { readonly kind: "call-unfit"; readonly call: "list" | "mail" | "receipt" | "refuse" }
  | { readonly kind: "sign-in-refused"; readonly differs?: "projects" | "access" | "identity" }
  | { readonly kind: "project-gone"; readonly project: string };

export type SessionRequest =
  | {
      readonly verb: "list";
      readonly request:
        | Omit<SessionListChange, "request_id" | "presence">
        | Omit<SessionListEnd, "request_id">;
    }
  | { readonly verb: "mail"; readonly request: Omit<SessionMailRequest, "request_id"> }
  | { readonly verb: "receipt"; readonly request: Omit<SessionReceiptRequest, "request_id"> }
  | { readonly verb: "refuse"; readonly request: Omit<SessionRefuseRequest, "request_id"> };

export type SessionAnswer = SessionCallAnswer<
  SessionListResult | SessionMailPage | SessionPlaces | { readonly status: string }
>;

/** What a heartbeat's answer is measured by. `sentAt` is when that heartbeat went out. */
export interface HeartbeatFence {
  readonly connection: number;
  readonly list: ListMoment;
  readonly receipts: number;
  readonly pages: number;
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
        | "beat"
        | "presence-ended"
        | "signed-in-again";
    }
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
  | { readonly kind: "changes"; readonly changes: readonly TopicChange[] }
  | { readonly kind: "whole"; readonly words: readonly TopicChange[] | "not-known" }
  | { readonly kind: "whole-failed" }
  | { readonly kind: "saved" | "save-failed"; readonly id: number }
  | {
      readonly kind: "heartbeat";
      readonly fence: HeartbeatFence;
      readonly mail?: HeartbeatMail;
      readonly regular?: boolean;
    }
  | { readonly kind: "close" | "end"; readonly withinMs: number };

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
      readonly store: string;
      readonly mail: SessionMailCopy;
      readonly item: Exclude<SessionItem, { kind: "gap" }>;
    }
  | { readonly gap: SessionMailPageGap; readonly followsSlept?: true };

/** `pages` is how many pages had come when the call went out, and `isRepeated` that a newer try has gone out since. */
export type Attempt = {
  readonly call: number;
  readonly pages: number;
  readonly isRepeated?: true;
} & (
  | { readonly kind: "list"; readonly list: ListCall }
  | { readonly kind: "mail"; readonly read: ReadCall }
  | {
      readonly kind: "receipt";
      readonly request: Omit<SessionReceiptRequest, "request_id"> & ReceiptCall;
    }
  | { readonly kind: "refuse"; readonly messageId: string; readonly store: string }
  | { readonly kind: "end"; readonly listId: string }
);

export type Lane = "list" | "mail" | "receipt" | "end";

/** A try whose answer a newer one or another mailbox has made needless. It can still be the first to name a mailbox or a list, and a wait in it holds the refusal of its message. */
interface PastTry {
  readonly attempt: Attempt;
  readonly until: number;
}

export interface Session {
  readonly name: string;
  readonly capabilities: readonly string[];
  readonly limits: { readonly hostCalls: number };
  readonly up: boolean;
  readonly barred: boolean;
  readonly version: number;
  readonly follows: Follows;
  readonly mailbox: Mailbox;
  /** The ids that the session before has handled still come, and no list goes before them. */
  readonly awaitsHandled?: true;
  readonly row: Row<Queued>;
  readonly refusals: Refusals;
  readonly calls: number;
  readonly bound: CallBound;
  readonly attempts: readonly Attempt[];
  readonly past: ReadonlyMap<number, PastTry>;
  readonly lanes: Readonly<Record<Lane, Pace>>;
  readonly elsewhere: Elsewheres;
  readonly handledAnswered: SessionHandled | null;
  readonly listConfirmedAt?: number;
  readonly nothingMissingAt: ReadonlyMap<string, number>;
  readonly receipts: number;
  readonly lastHandledTold: boolean;
  readonly atHost: bigint;
  readonly counters: {
    readonly live: number;
    readonly page: number;
    readonly dropped: number;
    readonly reads: Readonly<Partial<Record<ReadReason, number>>>;
  };
  readonly movedAt?: number;
  readonly hostPause?: number;
  /** @internal When the host last put off each message. One whose five seconds are over leaves with the next put-off. */
  readonly putAside: ReadonlyMap<string, number>;
  readonly gapDemand?: number;
  readonly unknownSince?: number;
  readonly offSince?: number;
  readonly whole?: { readonly until?: number };
  readonly saving?: { readonly id: number; readonly until?: number };
  readonly changeSince: ReadonlyMap<string, number>;
  /** Since when the reads wait for a list. A silence of the list before that held up no mail. */
  readonly mailHeldSince?: number;
  readonly watched: SessionWatch;
  /** How many heartbeats have shown nothing new while no read was owed. */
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
  /**
   * @internal The answered lists in a row that named removals in `saved`, and the newest notice of the last of them. Their
   * pause holds back a list that goes for newer notices alone.
   */
  readonly confirming: { readonly tries: number; readonly newest: number; readonly pace?: Pace };
  readonly end?: {
    readonly forever: boolean;
    readonly last: number;
    readonly sendAt: number;
    readonly sent: boolean;
    readonly answered: boolean;
    readonly presence: boolean;
    readonly listId?: string;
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

export function send(
  turn: Turn,
  request: SessionRequest,
  attempt:
    | Omit<Extract<Attempt, { kind: "list" }>, "call" | "pages">
    | Omit<Extract<Attempt, { kind: "mail" }>, "call" | "pages">
    | Omit<Extract<Attempt, { kind: "receipt" }>, "call" | "pages">
    | Omit<Extract<Attempt, { kind: "refuse" }>, "call" | "pages">
    | Omit<Extract<Attempt, { kind: "end" }>, "call" | "pages">
): number {
  const call = turn.state.calls + 1;
  const { mailbox } = turn.state;
  const attempts = turn.state.attempts.map((open) =>
    open.kind === attempt.kind &&
    (attempt.kind !== "refuse" || (open.kind === "refuse" && open.messageId === attempt.messageId))
      ? { ...open, isRepeated: true as const }
      : open
  );
  update(turn, {
    calls: call,
    attempts: [...attempts, { ...attempt, call, pages: mailbox.pages }],
  });
  turn.acts.push({ kind: "call", call, request });
  return call;
}

export function waiting(turn: Turn, name: Lane, call: number, most = 30_000): void {
  const pace = sent(turn.state.lanes[name], call, turn.now, turn.random, most);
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
  if (kind === "refuse") return { kind, store: attempt.store };
  const { mailbox_id: store = undefined } =
    kind === "receipt" ? attempt.request : kind === "mail" ? attempt.read : {};
  return store === undefined || kind === "list" || kind === "end" ? undefined : { kind, store };
}

/** Whether a call that names this mailbox has to wait, because the last one heard of another mailbox. */
export function isHeldElsewhere(turn: Turn, naming: Naming): boolean {
  const until = elsewhereUntil(turn.state.elsewhere, naming);
  later(turn, until);
  return turn.now < until;
}

/** From now on only the mailbox or the list that they name counts in the answers to these tries. */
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
