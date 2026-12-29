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
  SessionMailGap,
  SessionMailPage,
  SessionMailRequest,
  SessionPlaces,
  SessionReceiptRequest,
  SessionRefuseReason,
  SessionRefuseRequest,
} from "@legion/contracts/envoy-native";
import {
  change,
  endSent,
  type Follows,
  firstPage,
  heartbeat as followsBeat,
  gapSaved,
  type ListCall,
  newFollows,
  reconnect,
  retryList,
  type SessionMailOptions,
  saveNews,
  signIn,
  startList,
  wholeList,
} from "./follows";
import { takeAnswer as listAnswered } from "./list-answer";
import { type SessionNews, type TopicChange } from "./session-news";
import type { RoleWord, SessionNotice } from "./host";
import {
  acknowledge,
  complete,
  cut,
  handled,
  isNext,
  isSafe,
  type Mailbox,
  newMailbox,
  otherMailbox,
  place,
  type ReadCall,
  readWanted,
  reread,
  saveGap,
  takePage,
} from "./mailbox";
import { readSessionCopy } from "./read-session-copy";
import {
  EMPTY_ROW,
  forget,
  forgetFrom,
  giveNext,
  HOST_CALLS_MAX,
  hostIsDone,
  hostSince,
  markFailed,
  put,
  type Row,
  takeWord,
} from "./row";
import { pause, type Wait } from "./wait";

export type SessionItem =
  | { readonly kind: "message"; readonly mail: SessionMailCopy; readonly envelope: Envelope }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "gap"; readonly gap: SessionMailGap; readonly followsSlept?: true };

export type SessionMailNotice =
  | SessionNotice
  | { readonly kind: "last-handled"; readonly messageId: string }
  | { readonly kind: "mail-silent"; readonly since: number }
  | { readonly kind: "mail-answers" }
  | { readonly kind: "changes-silent"; readonly since: number; readonly topics: readonly string[] }
  | { readonly kind: "changes-answered"; readonly topics: readonly string[] }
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
export type SessionEvent =
  | { readonly kind: "time"; readonly isStarting?: boolean }
  | { readonly kind: "up" | "down" | "rights" | "no-rights" }
  | { readonly kind: "live"; readonly own: boolean; readonly live: SessionLiveCopy }
  | { readonly kind: "answer"; readonly call: number; readonly answer: SessionAnswer }
  | { readonly kind: "malformed"; readonly call: number }
  | { readonly kind: "word"; readonly call: number; readonly word: RoleWord }
  | { readonly kind: "failure"; readonly call: number; readonly error: unknown }
  | { readonly kind: "changes"; readonly changes: readonly TopicChange[] }
  | { readonly kind: "whole"; readonly words: readonly TopicChange[] | "not-known" }
  | { readonly kind: "whole-failed" }
  | { readonly kind: "saved"; readonly id: number }
  | { readonly kind: "save-failed"; readonly id: number }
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
  | { readonly kind: "whole" }
  | { readonly kind: "ready" }
  | { readonly kind: "tell"; readonly notice: SessionMailNotice }
  | { readonly kind: "failed"; readonly error: unknown }
  | {
      readonly kind: "line";
      readonly what: string;
      readonly since: number;
      readonly messageId?: string;
      readonly moves?: boolean;
    }
  | { readonly kind: "end-presence" };

interface Queued {
  readonly store: string;
  readonly mail?: SessionMailCopy;
  readonly gap?: SessionMailGap;
  readonly followsSlept?: true;
}
interface Attempt {
  readonly call: number;
  readonly version: number;
  readonly request: SessionRequest;
  readonly list?: ListCall;
  readonly read?: ReadCall;
  readonly messageId?: string;
}
interface Lane {
  readonly wait?: Wait;
  readonly blockedAt?: number;
}
interface Refusal extends Lane {
  readonly mail: SessionMailCopy;
  readonly store: string;
  readonly reason: SessionRefuseReason;
}
export interface HeartbeatFence {
  readonly connection: number;
  readonly lists: number;
  readonly receipts: number;
}
export interface Session {
  readonly name: string;
  readonly capabilities: readonly string[];
  readonly limits: { readonly hostCalls: number; readonly pageCopies: number };
  readonly up: boolean;
  readonly version: number;
  readonly follows: Follows;
  readonly mailbox: Mailbox;
  readonly row: Row<Queued>;
  readonly refusals: ReadonlyMap<string, Refusal>;
  readonly reasons: ReadonlyMap<string, SessionRefuseReason>;
  readonly calls: number;
  readonly attempts: readonly Attempt[];
  readonly lanes: Readonly<Record<"list" | "mail" | "receipt" | "end", Lane>>;
  readonly handledAnswered: SessionHandled | null;
  readonly receipts: number;
  readonly lastHandledTold: boolean;
  readonly atHost: bigint;
  readonly counters: {
    readonly live: number;
    readonly page: number;
    readonly dropped: number;
    readonly reads: Readonly<Record<string, number>>;
  };
  readonly movedAt?: number;
  readonly hostPause?: number;
  readonly gapDemand?: number;
  readonly whole?: { readonly until?: number };
  readonly saving?: { readonly id: number; readonly until?: number };
  readonly changeSince: ReadonlyMap<string, number>;
  readonly changesTold: readonly string[];
  readonly mailWaitSince?: number;
  readonly mailTold?: number;
  readonly unfit: ReadonlySet<SessionRequest["verb"]>;
  readonly end?: {
    readonly forever: boolean;
    readonly host: number;
    readonly receipts: number;
    readonly last: number;
    readonly sent: boolean;
    readonly answered: boolean;
    readonly presence: boolean;
  };
  readonly ready: boolean;
}

export function newSession(inputs: {
  readonly session: string;
  readonly options: SessionMailOptions;
  readonly capabilities: readonly string[];
  readonly limits?: { readonly hostCalls: number; readonly pageCopies: number };
}): Session {
  return {
    name: inputs.session,
    capabilities: inputs.capabilities,
    limits: inputs.limits ?? { hostCalls: HOST_CALLS_MAX, pageCopies: 100 },
    up: false,
    version: 0,
    follows: newFollows(inputs.options),
    mailbox: newMailbox(inputs.session),
    row: EMPTY_ROW,
    refusals: new Map(),
    reasons: new Map(),
    calls: 0,
    attempts: [],
    lanes: { list: {}, mail: {}, receipt: {}, end: {} },
    handledAnswered: null,
    receipts: 0,
    lastHandledTold: false,
    atHost: 0n,
    counters: { live: 0, page: 0, dropped: 0, reads: {} },
    changeSince: new Map(inputs.options.changes.map((word) => [word.id, 0])),
    changesTold: [],
    unfit: new Set(),
    ready: false,
  };
}

export function heartbeatFence(state: Session): HeartbeatFence {
  return { connection: state.version, lists: state.follows.listAnswers, receipts: state.receipts };
}

export function heartbeatMail(state: Session): {
  readonly mailbox_id?: string;
  readonly at_host?: ReadonlyMap<string, bigint>;
} {
  return state.mailbox.store === undefined || state.atHost === 0n
    ? {}
    : { mailbox_id: state.mailbox.store, at_host: new Map([[state.name, state.atHost]]) };
}

export function openCalls(state: Session): ReadonlySet<number> {
  return new Set(state.attempts.map(({ call }) => call));
}

export function hasEnded(state: Session, now: number): boolean {
  return (
    state.end !== undefined &&
    (now >= state.end.last || (state.end.presence && (!state.end.forever || state.end.answered)))
  );
}

export function step(
  state: Session,
  event: SessionEvent,
  now: number,
  random: () => number
): { readonly state: Session; readonly acts: readonly SessionAct[]; readonly at?: number } {
  const move = new Move(state, now, random);
  move.take(event);
  return move.finish(event.kind === "time", event.kind === "time" && !!event.isStarting);
}

class Move {
  state: Session;
  readonly acts: SessionAct[] = [];
  readonly due: number[] = [];
  constructor(
    state: Session,
    readonly now: number,
    readonly random: () => number
  ) {
    this.state = state;
  }
  set(change: Partial<Session>): void {
    this.state = { ...this.state, ...change };
  }
  lane(name: keyof Session["lanes"], lane: Lane): void {
    this.set({ lanes: { ...this.state.lanes, [name]: lane } });
  }
  take(event: SessionEvent): void {
    switch (event.kind) {
      case "up":
        this.reset(false);
        this.set({ up: true });
        return;
      case "down":
      case "no-rights":
        this.reset(false);
        this.set({ up: false, mailWaitSince: this.state.mailWaitSince ?? this.now });
        return;
      case "rights":
        this.reset(true);
        this.set({ up: false });
        return;
      case "live":
        this.live(event.live, event.own);
        return;
      case "answer":
        this.answer(event.call, event.answer);
        return;
      case "malformed":
        this.malformed(event.call);
        return;
      case "word":
        this.word(event.call, event.word);
        return;
      case "failure": {
        const failed = markFailed(this.state.row, event.call);
        this.set({ row: failed.row });
        if (failed.isNews) this.acts.push({ kind: "failed", error: event.error });
        this.word(event.call, "not-now");
        return;
      }
      case "changes": {
        const times = new Map(this.state.changeSince);
        for (const word of event.changes) if (!times.has(word.id)) times.set(word.id, this.now);
        this.set({ follows: change(this.state.follows, event.changes), changeSince: times });
        return;
      }
      case "whole":
        this.set({ follows: wholeList(this.state.follows, event.words), whole: undefined });
        return;
      case "whole-failed":
        this.set({ whole: { until: this.now + 5000 } });
        return;
      case "saved":
        if (this.state.saving?.id === event.id)
          this.set({ follows: saveNews(this.state.follows, event.id), saving: undefined });
        return;
      case "save-failed":
        if (this.state.saving?.id === event.id)
          this.set({ saving: { id: event.id, until: this.now + 5000 } });
        return;
      case "heartbeat":
        this.beat(event);
        return;
      case "close":
      case "end": {
        const last = Math.min(this.state.end?.last ?? Infinity, this.now + event.withinMs);
        const receipts = last - Math.min(2000, event.withinMs * 0.4);
        this.set({
          end: {
            forever: event.kind === "end" || !!this.state.end?.forever,
            last,
            receipts,
            host: receipts - Math.min(1000, event.withinMs * 0.2),
            sent: false,
            answered: false,
            presence: false,
          },
        });
        return;
      }
      case "time":
        return;
    }
  }
  reset(rights: boolean): void {
    const recall = (lane: Lane): Lane => ({
      ...lane,
      wait: lane.wait?.call === undefined ? lane.wait : undefined,
    });
    this.set({
      version: this.state.version + 1,
      mailbox: cut(this.state.mailbox),
      follows: rights ? signIn(this.state.follows, "rights") : reconnect(this.state.follows),
      row: forget(this.state.row, (item) => item.gap === undefined),
      attempts: [],
      lanes: {
        list: recall(this.state.lanes.list),
        mail: recall(this.state.lanes.mail),
        receipt: recall(this.state.lanes.receipt),
        end: recall(this.state.lanes.end),
      },
      refusals: new Map(
        [...this.state.refusals].map(([id, refusal]) => [id, { ...refusal, ...recall(refusal) }])
      ),
    });
  }
  live(live: SessionLiveCopy, own: boolean): void {
    if (!this.state.up || this.state.end !== undefined) return;
    const known = "message_id" in live.copy && this.known(live.copy.message_id);
    const next = isNext(this.state.mailbox, live, {
      firstList: this.state.follows.firstList,
      isOwn: own,
      isFree: this.free(),
      isKnown: known,
      hasWaiting: this.waiting(),
    });
    const was = this.state.mailbox.store;
    this.set({ mailbox: next.state });
    if (was !== next.state.store) this.movedStore();
    if (next.kind === "give" && live.copy.kind !== "gap") {
      this.queue([{ store: live.mailbox_id, mail: live.copy }]);
      this.set({ counters: { ...this.state.counters, live: this.state.counters.live + 1 } });
    } else if (next.kind === "known" && "message_id" in live.copy) {
      this.reapply(live.copy, live.mailbox_id);
    } else if (next.kind === "list") {
      this.set({ follows: signIn(this.state.follows, "log"), mailbox: cut(this.state.mailbox) });
    } else if (next.kind !== "drop")
      this.set({ counters: { ...this.state.counters, dropped: this.state.counters.dropped + 1 } });
  }
  movedStore(): void {
    this.set({
      refusals: new Map(),
      row: forget(this.state.row, (item) => item.gap === undefined),
      atHost: 0n,
      handledAnswered: null,
    });
  }
  known(id: string): boolean {
    return (
      this.state.reasons.has(id) ||
      this.state.mailbox.done.has(id) ||
      this.state.row.entries.some(({ item }) => item.mail?.message_id === id)
    );
  }
  free(): boolean {
    return (
      this.state.row.entries.filter(({ place }) => place.kind === "open").length <
      this.state.limits.hostCalls
    );
  }
  waiting(): boolean {
    return (
      this.state.row.paused || this.state.row.entries.some(({ place }) => place.kind !== "open")
    );
  }
  queue(items: readonly Queued[]): void {
    const named = items.map((item) => ({
      key: item.gap === undefined ? (item.mail?.message_id ?? "") : gapKey(item.gap),
      item,
    }));
    this.set({
      row: put(this.state.row, named, (one, other) => {
        if (one.gap !== undefined) return other.gap === undefined;
        if (other.gap !== undefined) return false;
        return one.store === other.store && (one.mail?.seq ?? 0n) < (other.mail?.seq ?? 0n);
      }),
    });
  }
  reapply(mail: SessionMailCopy, store: string): void {
    const reason = this.state.reasons.get(mail.message_id);
    if (reason !== undefined && !this.state.mailbox.done.has(mail.message_id)) {
      const refusals = new Map(this.state.refusals);
      refusals.set(mail.message_id, { mail, store, reason });
      this.set({ refusals });
    }
  }
  word(call: number, word: RoleWord): void {
    const result = takeWord(
      this.state.row,
      call,
      word,
      this.now,
      (item) =>
        item.mail !== undefined &&
        readSessionCopy(
          this.state.name,
          item.mail as Exclude<SessionMailCopy, { kind: "project_removed" }>,
          this.state.capabilities
        ).kind === "message"
    );
    this.set({ row: result.row });
    if (result.taken === undefined) return;
    const { item, index, goes } = result.taken;
    if (goes === "ended") {
      if (item.gap !== undefined) {
        this.set({
          mailbox: saveGap(this.state.mailbox, item.gap),
          follows: item.followsSlept ? gapSaved(this.state.follows) : this.state.follows,
        });
      } else if (item.mail !== undefined) {
        const read = readSessionCopy(
          this.state.name,
          item.mail as Exclude<SessionMailCopy, { kind: "project_removed" }>,
          this.state.capabilities
        );
        if (read.kind === "unreadable") this.refuse(item.mail, item.store, read.reason);
        else if (word === "never" || typeof word === "object")
          this.refuse(
            item.mail,
            item.store,
            typeof word === "object"
              ? { kind: "agent_input_refused", case: word.never }
              : { kind: "host_refused" }
          );
        else this.set({ mailbox: complete(this.state.mailbox, item.mail.message_id, true) });
      }
    } else if (goes === "read again" || this.state.mailbox.reading !== "stands") {
      this.set({
        mailbox: reread(this.state.mailbox),
        hostPause: this.now + 5000,
        row: forgetFrom(this.state.row, index, (item) => item.gap === undefined),
      });
    }
  }
  refuse(mail: SessionMailCopy, store: string, reason: SessionRefuseReason): void {
    const reasons = new Map(this.state.reasons);
    reasons.set(mail.message_id, reason);
    const refusals = new Map(this.state.refusals);
    refusals.set(mail.message_id, { mail, store, reason });
    this.set({ reasons, refusals });
  }
  beat(event: Extract<SessionEvent, { kind: "heartbeat" }>): void {
    if (event.fence.connection !== this.state.version || this.state.end?.sent) return;
    if (event.regular) {
      const unblock = ({ wait }: Lane): Lane => ({ wait });
      this.set({
        lanes: {
          list: unblock(this.state.lanes.list),
          mail: unblock(this.state.lanes.mail),
          receipt: unblock(this.state.lanes.receipt),
          end: unblock(this.state.lanes.end),
        },
        refusals: new Map(
          [...this.state.refusals].map(([id, value]) => [id, { ...value, blockedAt: undefined }])
        ),
      });
    }
    if (event.mail === undefined) return;
    if (event.mail.state === "unknown") {
      this.set({ mailWaitSince: this.state.mailWaitSince ?? this.now });
      this.due.push(pause(event.mail.retry_after_ms, this.now, this.random).until);
      return;
    }
    const mail = event.mail;
    this.set({ follows: followsBeat(this.state.follows, event.fence.lists, mail) });
    const old = this.state.mailbox.store;
    this.set({ mailbox: otherMailbox(this.state.mailbox, mail.mailbox_id) });
    if (old !== this.state.mailbox.store) this.movedStore();
    const reach = mail.newest.get(this.state.name) ?? 0n;
    if (this.state.mailbox.store === mail.mailbox_id && reach > this.state.mailbox.reach)
      this.set({ mailbox: { ...this.state.mailbox, reach } });
    if (
      mail.gaps &&
      event.fence.receipts === this.state.receipts &&
      !this.state.row.entries.some(({ item }) => item.gap !== undefined) &&
      this.state.mailbox.savedGaps.length === 0
    )
      this.set({ gapDemand: this.state.receipts });
    if (this.state.mailbox.reach <= this.state.mailbox.number.seq && !mail.gaps)
      this.set({ mailWaitSince: undefined });
  }
  answer(call: number, answer: SessionAnswer): void {
    const attempt = this.state.attempts.find((entry) => entry.call === call);
    if (attempt === undefined || attempt.version !== this.state.version) return;
    if ("refusal" in answer) {
      this.refused(attempt, answer.refusal);
      return;
    }
    const { verb } = attempt.request;
    if (verb === "list") {
      if ("end" in attempt.request.request) {
        if (
          "status" in answer.result &&
          answer.result.status === "ended" &&
          this.state.end !== undefined
        )
          this.set({ end: { ...this.state.end, answered: true } });
        this.remove(attempt);
        this.lane("end", {});
        return;
      }
      if (attempt.list === undefined) return;
      const follows = listAnswered(
        this.state.follows,
        attempt.list,
        answer.result as SessionListResult,
        this.now,
        this.random
      );
      const accepted = follows.listAnswers !== this.state.follows.listAnswers;
      this.set({ follows });
      if (accepted) {
        this.removeThrough("list", call);
        this.lane("list", {});
        this.fit("list");
      }
      if (
        accepted &&
        (answer.result as SessionListResult).status === "stored" &&
        attempt.list.signIn &&
        !this.state.ready
      ) {
        this.set({ ready: true });
        this.acts.push({ kind: "ready" });
      }
      return;
    }
    if (verb === "mail" && attempt.read !== undefined) {
      const page = answer.result as SessionMailPage;
      const keep = new Set([
        ...this.state.row.entries
          .filter(({ place }) => place.kind === "open")
          .flatMap(({ item }) => (item.mail === undefined ? [] : [item.mail.message_id])),
        ...this.state.refusals.keys(),
      ]);
      const before = this.state.mailbox.store;
      const next = takePage(this.state.mailbox, attempt.read, page, keep, this.now, this.random);
      if (next.kind === "unreadable") {
        this.malformed(call);
        return;
      }
      this.removeThrough("mail", call);
      this.lane("mail", {});
      if (next.kind === "stale") return;
      this.set({
        mailbox: next.state,
        gapDemand: undefined,
        hostPause: undefined,
        mailWaitSince: undefined,
      });
      if (before !== next.state.store) this.movedStore();
      this.fit("mail");
      if (!this.state.lastHandledTold) {
        this.set({ lastHandledTold: true });
        if (page.host_handled !== undefined)
          this.acts.push({
            kind: "tell",
            notice: { kind: "last-handled", messageId: page.host_handled.message_id },
          });
      }
      const first = firstPage(this.state.follows, next.gaps.length > 0);
      this.set({ follows: first.state });
      const gaps = next.gaps
        .filter((gap) => !this.state.row.entries.some(({ key }) => key === gapKey(gap)))
        .map((gap) => ({
          store: page.mailbox_id,
          gap,
          ...(first.followsSlept ? { followsSlept: true as const } : {}),
        }));
      this.queue([...gaps, ...next.copies.map((mail) => ({ store: page.mailbox_id, mail }))]);
      for (const mail of page.copies) this.reapply(mail, page.mailbox_id);
      this.set({
        counters: { ...this.state.counters, page: this.state.counters.page + next.copies.length },
      });
      return;
    }
    if (verb === "receipt") {
      const result = answer.result as SessionPlaces;
      const request = attempt.request.request;
      if (result.mailbox_id !== request.mailbox_id) {
        this.restore(result.mailbox_id);
        return;
      }
      const answered = result.places.get(this.state.name) ??
        this.state.mailbox.answered ?? { seq: 0n, log_seq: 0n, log_id: result.log_id };
      const readOpen = this.state.attempts.some(({ request }) => request.verb === "mail");
      this.set({
        mailbox: acknowledge(
          this.state.mailbox,
          answered,
          request.gaps,
          readOpen,
          request.mailbox_id
        ),
        handledAnswered: newestHandled(this.state.handledAnswered, request.handled, result.log_id),
        receipts: this.state.receipts + 1,
        movedAt:
          answered.seq > (this.state.mailbox.answered?.seq ?? 0n) ? this.now : this.state.movedAt,
      });
      this.removeThrough("receipt", call);
      this.lane("receipt", {});
      this.fit("receipt");
      return;
    }
    if (verb === "refuse" && attempt.messageId !== undefined) {
      const refusal = this.state.refusals.get(attempt.messageId);
      if (refusal === undefined || refusal.store !== attempt.request.request.mailbox_id) return;
      const refusals = new Map(this.state.refusals);
      refusals.delete(attempt.messageId);
      this.set({ refusals, mailbox: complete(this.state.mailbox, attempt.messageId, false) });
      this.remove(attempt);
      this.fit("refuse");
    }
  }
  refused(
    attempt: Attempt,
    refusal: {
      readonly code: string;
      readonly retry_after_ms?: number;
      readonly mailbox_id?: string;
    }
  ): void {
    const verb = attempt.request.verb;
    if (refusal.code === "other_mailbox" && refusal.mailbox_id !== undefined) {
      this.restore(refusal.mailbox_id);
      return;
    }
    if (verb === "list" && attempt.list !== undefined && refusal.code === "list_too_large") {
      this.set({
        follows: listAnswered(
          this.state.follows,
          attempt.list,
          "list_too_large",
          this.now,
          this.random
        ),
      });
      this.removeThrough("list", attempt.call);
      this.lane("list", {});
      return;
    }
    if (refusal.code === "no_list" && verb === "mail") {
      this.set({ follows: signIn(this.state.follows, "start") });
      this.defer(attempt, undefined);
      return;
    }
    if (refusal.code === "unavailable") {
      this.defer(attempt, refusal.retry_after_ms ?? 1000);
      return;
    }
    const unfit = new Set(this.state.unfit);
    if (!unfit.has(verb))
      this.acts.push({ kind: "tell", notice: { kind: "call-unfit", call: verb } });
    unfit.add(verb);
    this.set({ unfit });
    this.remove(attempt);
    if (verb === "refuse" && attempt.messageId !== undefined) {
      const refusals = new Map(this.state.refusals);
      const value = refusals.get(attempt.messageId);
      if (value !== undefined)
        refusals.set(attempt.messageId, { ...value, wait: undefined, blockedAt: this.now });
      this.set({ refusals });
    } else this.lane(this.laneName(attempt), { blockedAt: this.now });
  }
  defer(attempt: Attempt, ms: number | undefined): void {
    const name = this.laneName(attempt);
    const previous =
      attempt.request.verb === "refuse"
        ? this.state.refusals.get(attempt.messageId ?? "")
        : this.state.lanes[name];
    const wait =
      ms === undefined
        ? retryWait(undefined, this.now, this.random, previous?.wait)
        : pause(ms, this.now, this.random, previous?.wait);
    this.remove(attempt);
    if (attempt.request.verb === "list") this.set({ follows: retryList(this.state.follows) });
    if (attempt.request.verb === "refuse" && attempt.messageId !== undefined) {
      const refusals = new Map(this.state.refusals);
      const value = refusals.get(attempt.messageId);
      if (value !== undefined) refusals.set(attempt.messageId, { ...value, wait });
      this.set({ refusals });
    } else this.lane(name, { wait });
  }
  malformed(call: number): void {
    const attempt = this.state.attempts.find((entry) => entry.call === call);
    if (attempt === undefined) return;
    this.defer(attempt, undefined);
  }
  restore(store: string): void {
    const before = this.state.mailbox.store;
    this.set({
      mailbox: otherMailbox(this.state.mailbox, store),
      attempts: this.state.attempts.filter(({ request }) => request.verb === "list"),
      lanes: { ...this.state.lanes, mail: {}, receipt: {} },
    });
    if (before !== this.state.mailbox.store) this.movedStore();
  }
  fit(verb: SessionRequest["verb"]): void {
    const unfit = new Set(this.state.unfit);
    unfit.delete(verb);
    this.set({ unfit });
  }
  laneName(attempt: Attempt): keyof Session["lanes"] {
    return attempt.request.verb === "list" && "end" in attempt.request.request
      ? "end"
      : attempt.request.verb === "refuse"
        ? "mail"
        : attempt.request.verb;
  }
  remove(attempt: Attempt): void {
    this.set({ attempts: this.state.attempts.filter(({ call }) => call !== attempt.call) });
  }
  removeThrough(verb: SessionRequest["verb"], call: number): void {
    this.set({
      attempts: this.state.attempts.filter(
        (attempt) => attempt.request.verb !== verb || attempt.call > call
      ),
    });
  }
  can(lane: Lane): boolean {
    if (lane.blockedAt !== undefined) return false;
    if (lane.wait !== undefined && this.now < lane.wait.until) {
      this.due.push(lane.wait.until);
      return false;
    }
    return true;
  }
  send(request: SessionRequest, extra: Omit<Attempt, "call" | "version" | "request"> = {}): number {
    const call = this.state.calls + 1;
    this.set({
      calls: call,
      attempts: [...this.state.attempts, { call, version: this.state.version, request, ...extra }],
    });
    this.acts.push({ kind: "call", call, request });
    return call;
  }
  finish(
    time: boolean,
    starting: boolean
  ): { readonly state: Session; readonly acts: readonly SessionAct[]; readonly at?: number } {
    if (time) {
      this.save();
      if (this.state.up) {
        this.ends();
        if (!this.state.end?.sent) {
          this.list();
          this.read();
          this.receipt();
          this.refusals();
        }
      }
      this.watch();
      if (this.acts.length === 0 && !starting) this.give();
    }
    if (!time || this.acts.length > 0) this.due.push(this.now);
    if (this.state.end !== undefined) {
      for (const at of [this.state.end.host, this.state.end.receipts, this.state.end.last])
        if (at > this.now) this.due.push(at);
    }
    return {
      state: this.state,
      acts: this.acts,
      ...(this.due.length === 0 ? {} : { at: Math.min(...this.due) }),
    };
  }
  save(): void {
    const first = this.state.follows.news[0];
    const saving = this.state.saving;
    if (
      first !== undefined &&
      (saving === undefined || (saving.until !== undefined && this.now >= saving.until))
    ) {
      this.set({ saving: { id: first.id } });
      this.acts.push({ kind: "save", id: first.id, news: first.news });
    } else if (saving?.until !== undefined) this.due.push(saving.until);
    if (this.state.follows.whole === "wanted") {
      if (
        this.state.whole === undefined ||
        (this.state.whole.until !== undefined && this.now >= this.state.whole.until)
      ) {
        this.set({ whole: {} });
        this.acts.push({ kind: "whole" });
      } else if (this.state.whole.until !== undefined) this.due.push(this.state.whole.until);
    }
  }
  list(): void {
    if (this.state.end !== undefined) return;
    const lane = this.state.lanes.list;
    if (!this.can(lane)) return;
    let follows = this.state.follows;
    if (follows.open !== undefined) follows = retryList(follows);
    const sent = startList(follows, this.now);
    if (sent === undefined) {
      for (const word of follows.changes.values())
        if (word.until !== undefined && word.until > this.now) this.due.push(word.until);
      return;
    }
    const { call, version, signIn: signing, topics, changes, ...request } = sent.call;
    this.set({ follows: sent.state });
    const number = this.send({ verb: "list", request }, { list: sent.call });
    const wait = retryWait(number, this.now, this.random, lane.wait);
    this.lane("list", { wait });
    this.due.push(wait.until);
  }
  read(): void {
    if (this.state.follows.due !== undefined || this.state.follows.firstList === undefined) return;
    if (
      this.state.end !== undefined &&
      (this.now >= this.state.end.receipts || this.state.mailbox.reading !== "none" || !this.owed())
    )
      return;
    if (!this.can(this.state.lanes.mail)) return;
    const demand = readWanted(this.state.mailbox, {
      now: this.now,
      isFree: this.free(),
      hasWaiting: this.waiting(),
      listDue: this.state.follows.due !== undefined,
      until: this.state.hostPause,
      gaps: this.state.gapDemand !== undefined,
    });
    if (demand === undefined) {
      if (this.state.hostPause !== undefined && this.state.hostPause > this.now)
        this.due.push(this.state.hostPause);
      if (typeof this.state.mailbox.rest === "object" && this.state.mailbox.rest.until > this.now)
        this.due.push(this.state.mailbox.rest.until);
      return;
    }
    const { version, otherStore, ...request } = demand;
    const call = this.send({ verb: "mail", request }, { read: demand });
    const wait = retryWait(call, this.now, this.random, this.state.lanes.mail.wait);
    this.lane("mail", { wait });
    this.due.push(wait.until);
    const reason =
      this.state.mailbox.reading !== "stands"
        ? "from-place"
        : this.state.gapDemand !== undefined
          ? "gaps"
          : this.state.mailbox.rest !== "none"
            ? "page"
            : "reach";
    this.set({
      mailWaitSince: this.state.mailWaitSince ?? this.now,
      counters: {
        ...this.state.counters,
        reads: {
          ...this.state.counters.reads,
          [reason]: (this.state.counters.reads[reason] ?? 0) + 1,
        },
      },
    });
  }
  receipt(): void {
    if (
      this.state.mailbox.reading === "none" ||
      this.state.follows.due !== undefined ||
      this.state.mailbox.store === undefined ||
      (this.state.end !== undefined && this.now >= this.state.end.receipts)
    )
      return;
    if (!this.can(this.state.lanes.receipt)) return;
    const spot = place(this.state.mailbox);
    const host = handled(this.state.mailbox, this.state.follows.base?.log_id ?? "");
    const freshHandled =
      host === null
        ? null
        : newestHandled(
            this.state.handledAnswered,
            { log_id: host.log_id, log_seq: host.log_seq, message_id: host.message_id },
            this.state.follows.base?.log_id ?? ""
          );
    const changedHandled = freshHandled !== this.state.handledAnswered ? freshHandled : null;
    const gaps = this.state.mailbox.savedGaps;
    if (spot === undefined && gaps.length === 0 && changedHandled === null) return;
    const row = this.state.row.entries.flatMap(({ item }) =>
      item.mail === undefined ? [] : [{ store: item.store, spot: item.mail }]
    );
    const refusals = new Map(
      [...this.state.refusals].map(([id, value]) => [id, { store: value.store, spot: value.mail }])
    );
    if (!isSafe(this.state.mailbox, row, refusals, spot)) {
      this.acts.push({ kind: "line", what: "unsafe-receipt", since: this.now });
      this.set({
        mailbox: reread(this.state.mailbox),
        row: forget(this.state.row, (item) => item.gap === undefined),
        hostPause: this.now + 5000,
      });
      this.due.push(this.now + 5000);
      return;
    }
    const call = this.send({
      verb: "receipt",
      request: {
        mailbox_id: this.state.mailbox.store,
        log_id: this.state.follows.base?.log_id ?? this.state.mailbox.number.log_id,
        places: new Map(spot === undefined ? [] : [[this.state.name, spot]]),
        handled: changedHandled,
        gaps,
        given_again: [],
      },
    });
    const wait = retryWait(call, this.now, this.random, this.state.lanes.receipt.wait);
    this.lane("receipt", { wait });
    this.due.push(wait.until);
  }
  refusals(): void {
    if (
      this.state.mailbox.reading === "none" ||
      this.state.follows.due !== undefined ||
      (this.state.end !== undefined && this.now >= this.state.end.receipts)
    )
      return;
    const refusals = new Map(this.state.refusals);
    for (const [messageId, value] of refusals) {
      if (!this.can(value)) continue;
      const call = this.send(
        {
          verb: "refuse",
          request: {
            mailbox_id: value.store,
            session: value.mail.session,
            seq: value.mail.seq,
            reason: value.reason,
          },
        },
        { messageId }
      );
      const wait = retryWait(call, this.now, this.random, value.wait);
      refusals.set(messageId, { ...value, wait });
      this.due.push(wait.until);
    }
    this.set({ refusals });
  }
  give(): void {
    if (
      !this.state.up ||
      this.state.follows.due !== undefined ||
      this.state.mailbox.reading === "none" ||
      this.state.end !== undefined ||
      !this.free()
    )
      return;
    const next = giveNext(this.state.row, this.now);
    this.set({ row: next.row });
    if (next.at !== undefined) this.due.push(next.at);
    if (next.give === undefined) return;
    const { item, call } = next.give;
    if (item.gap !== undefined)
      this.acts.push({
        kind: "give",
        call,
        item: { kind: "gap", gap: item.gap, ...(item.followsSlept ? { followsSlept: true } : {}) },
      });
    else if (item.mail !== undefined) {
      if (item.mail.kind === "project_removed") {
        this.word(call, "handled");
        return;
      }
      const read = readSessionCopy(this.state.name, item.mail, this.state.capabilities);
      if (read.kind === "refused") {
        this.set({
          row: {
            ...this.state.row,
            entries: this.state.row.entries.filter(
              (entry) => entry.place.kind !== "open" || entry.place.call !== call
            ),
          },
        });
        this.refuse(item.mail, item.store, read.reason);
        this.acts.push({
          kind: "line",
          what: read.reason.kind,
          since: this.now,
          messageId: item.mail.message_id,
        });
      } else {
        this.acts.push({ kind: "give", call, item: read });
        if (item.store === this.state.mailbox.store && item.mail.seq > this.state.atHost)
          this.set({ atHost: item.mail.seq });
      }
    }
    this.due.push(this.now);
  }
  owed(): boolean {
    return (
      this.state.mailbox.done.size > 0 ||
      this.state.refusals.size > 0 ||
      this.state.mailbox.savedGaps.length > 0
    );
  }
  ends(): void {
    const end = this.state.end;
    if (end === undefined || end.presence) return;
    const ready = hostIsDone(this.state.row) && !this.owed();
    if (!ready && this.now < end.receipts) return;
    if (!end.sent) {
      this.set({
        follows: end.forever ? endSent(this.state.follows) : this.state.follows,
        end: { ...end, sent: true, presence: true },
      });
      if (end.forever && this.state.follows.base?.list_id !== undefined) {
        const call = this.send({
          verb: "list",
          request: { end: true, list_id: this.state.follows.base.list_id },
        });
        const wait = retryWait(call, this.now, this.random);
        this.lane("end", { wait });
        this.due.push(wait.until);
      }
      this.acts.push({ kind: "end-presence" });
    }
  }
  watch(): void {
    const host = hostSince(this.state.row);
    const service = Math.min(
      ...Object.values(this.state.lanes).flatMap(({ wait, blockedAt }) =>
        wait === undefined ? (blockedAt === undefined ? [] : [blockedAt]) : [wait.since]
      ),
      ...[...this.state.refusals.values()].flatMap(({ wait }) =>
        wait === undefined ? [] : [wait.since]
      )
    );
    const since = Math.min(host ?? Infinity, this.state.mailWaitSince ?? Infinity, service);
    if (Number.isFinite(since)) {
      if (this.now < since + 120000) this.due.push(since + 120000);
      else if (this.state.mailTold === undefined) {
        this.set({ mailTold: since });
        this.acts.push(
          { kind: "tell", notice: { kind: "mail-silent", since } },
          { kind: "line", what: "mail-silent", since }
        );
      }
    } else if (this.state.mailTold !== undefined) {
      this.set({ mailTold: undefined });
      this.acts.push({ kind: "tell", notice: { kind: "mail-answers" } });
    }
    const pending = [...this.state.follows.changes.values()].filter(
      (word) => !this.state.follows.news.some(({ news }) => news.answered.includes(word.id))
    );
    const silent = pending.filter(
      (word) => this.now >= (this.state.changeSince.get(word.id) ?? this.now) + 120000
    );
    const newTopics = silent
      .filter((word) => !this.state.changesTold.includes(word.topic))
      .map(({ topic }) => topic);
    const answered = this.state.changesTold.filter(
      (topic) => !pending.some((word) => word.topic === topic)
    );
    if (newTopics.length > 0)
      this.acts.push({
        kind: "tell",
        notice: {
          kind: "changes-silent",
          topics: newTopics,
          since: Math.min(...silent.map(({ id }) => this.state.changeSince.get(id) ?? this.now)),
        },
      });
    if (answered.length > 0)
      this.acts.push({ kind: "tell", notice: { kind: "changes-answered", topics: answered } });
    this.set({
      changesTold: [
        ...this.state.changesTold.filter((topic) => !answered.includes(topic)),
        ...newTopics,
      ],
    });
    for (const word of pending) {
      const at = (this.state.changeSince.get(word.id) ?? this.now) + 120000;
      if (at > this.now) this.due.push(at);
    }
  }
}

function retryWait(
  call: number | undefined,
  now: number,
  random: () => number,
  before?: Wait
): Wait {
  const tries = (before?.tries ?? 0) + 1;
  const ms = Math.min(5000 * 2 ** (tries - 1), 30000);
  return {
    ...(call === undefined ? {} : { call }),
    since: before?.since ?? now,
    missingSince: before?.missingSince ?? now,
    tries,
    until: now + ms + Math.floor((ms * random()) / 4),
  };
}
function newestHandled(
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
function gapKey(gap: SessionMailGap): string {
  return `gap:${gap.kind}:${gap.session}:${gap.mailbox_id}:${gap.last_lost ?? ""}:${gap.since}:${gap.to ?? ""}`;
}
