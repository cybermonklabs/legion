import type { RoleNotice } from "../../../src/native/host";
import type { RoleAnswer } from "../../../src/native/role";
import { type Calls, epochOf, type Flight, SETTLES_AT_END_MS, SETTLES_MS } from "./calls";
import {
  type Answered,
  isOwnRefusal,
  type Knowledge,
  ownEpochIn,
  type RoleJudge,
  type Told,
} from "./judge";
import type { RoleService } from "./service";

const LONGEST_PAUSE_MS = 60_000;
const LONGEST_REPEAT_MS = 24_000;
const HOLDER_BY_MS = 5_000;
const MARGIN_MS = 3_000;
const SETTLE_MS = 1_000;
const RELEASED_WITHIN_MS = 11_000;
const STILL_MS = 2 * 60_000;
const LOOKS_MS = 12 * 60_000;
const HEARTBEAT_MS = 90_000;
const ARRIVES_WITHIN_MS = 610_000;

interface Since {
  readonly at: number;
  readonly call: number;
}

export class RoleChecks {
  heard: Told | undefined;
  denied: { readonly call: number } | undefined;
  owedLook: Since | undefined;
  turnAt: number | undefined;
  stillAt: number | undefined;
  givenUpAt: number | undefined;
  isLossUntold = false;
  isUnfounded = false;
  isSilent = false;
  overAt: number | undefined;
  claimOwedAt: number | undefined;
  shown: { readonly turn: number; readonly isKept: boolean } = { turn: 0, isKept: false };
  doubtedAt: number | undefined;
  isWon = false;
  isLeftOpen = false;
  isRefused = false;
  isLostToNobodyKnown = false;
  isLost = false;
  #word = 0;
  #held = 0;
  #ours = 0;
  readonly #calls: Calls;
  readonly #service: RoleService;
  readonly #judge: RoleJudge;
  readonly #isMailOn: () => boolean;

  constructor(calls: Calls, service: RoleService, judge: RoleJudge, isMailOn: () => boolean) {
    this.#calls = calls;
    this.#service = service;
    this.#judge = judge;
    this.#isMailOn = isMailOn;
  }

  get losses(): readonly boolean[] {
    return [this.#word, this.#held, this.#ours].map((since) => this.#service.hasHadOther(since));
  }

  get #isWanted(): boolean {
    const { isWanted, endedAt } = this.#judge;
    return isWanted && endedAt === undefined && this.#service.isAllowed;
  }

  get #stands(): boolean {
    return this.#isWanted && !this.#judge.knowsOurs;
  }

  says(now: number): void {
    if (this.#judge.isLetGo) this.#endsStandstill(now);
    this.#word = this.#service.changes;
    this.claimOwedAt = undefined;
    this.isWon = false;
    this.isLeftOpen = false;
    this.isRefused = false;
    this.isLostToNobodyKnown = false;
    this.isLost = false;
    this.isLossUntold = false;
    this.isUnfounded = false;
    if (this.#judge.isLetGo) this.heard = undefined;
    this.moves();
  }

  #endsStandstill(now: number): void {
    if (this.isSilent) this.overAt = now;
    this.isSilent = false;
  }

  moves(): void {
    this.turnAt = undefined;
    this.stillAt = undefined;
  }

  hears(notice: RoleNotice, now: number): void {
    const { kind } = notice;
    if (kind === "silent") this.isSilent = true;
    if (kind === "answers") {
      const { stillAt } = this;
      if (!this.isSilent && this.overAt !== now) {
        this.#judge.fail("the host hears later that a role moves again, which it no longer awaits");
      }
      this.isSilent = false;
      if (this.#stands && stillAt !== undefined && stillAt < this.#judge.silentAt) {
        this.#judge.fail("the host hears that its role moves again, and nothing has moved");
      }
      return;
    }
    if (kind === "silent" || kind === "newer") return;
    const holder = kind === "lost" || kind === "pending" ? notice.holder : undefined;
    const isNameless = kind === "lost" && holder === undefined && this.#judge.isLossOpen;
    if (this.denied !== undefined && (kind === "held" || kind === "pending")) {
      this.#judge.fail(`after a not_allowed the host hears ${kind} before an answer allows it`);
    }
    const since = Math.max(this.#word, this.#held);
    this.isUnfounded = kind === "lost" && !isNameless && !this.#service.hasHadOther(since);
    const { word } = this.#judge;
    if (kind === "lost" && !this.isUnfounded && word !== undefined) word.mustWin = false;
    if (kind === "held") this.#held = this.#ours;
    const endsNoHold = this.heard?.kind !== "held" && !this.#judge.isLossOpen;
    const isEarly = word?.isEnded === false && this.#judge.isClaimOut();
    if (kind === "lost" && endsNoHold && isEarly) {
      this.#judge.fail("the host hears lost, and its wish is still open");
    }
    this.heard = { kind, holder };
    this.isLostToNobodyKnown = kind === "lost" && this.#isUnknown(now);
    if (kind === "lost") this.#weighsLoss(now);
    else this.isLost = false;
    if (kind === "lost" || kind === "not-allowed") this.#endsStandstill(now);
    this.isLossUntold = false;
    this.stillAt = now;
  }

  sent(flight: Flight, now: number): void {
    const { verb } = flight.request;
    if (verb === "catchup" && this.heard?.kind !== "held") {
      this.#judge.fail("a page is read, and the host does not know the role as held");
    }
    if (verb === "claim" || (verb === "read" && this.#judge.isBlind)) this.turnAt = now;
    if (verb !== "claim") return;
    this.claimOwedAt = undefined;
    this.isRefused = false;
  }

  #learns(
    flight: Flight,
    answer: RoleAnswer,
    now: number,
    before: Knowledge,
    { saysWho, isLeftOver }: Answered
  ): void {
    const { request, turn = 0 } = flight;
    if (answer.result === "superseded") this.doubtedAt ??= now;
    const isRefused = answer.result === "refused" && answer.reason === "held_by_other";
    const isLook = answer.result === "lease" || answer.result === "no_lease";
    if (!isRefused && !isLook && answer.result !== "held") return;
    if (isOwnRefusal(answer)) return;
    const isLast = !this.#calls.of("claim").some(({ id }) => id > flight.id);
    const then = this.#judge.thenOf(flight);
    const isOfOurHold = isRefused && !isLast && then.who === "ours";
    if (isOfOurHold && before.epoch > then.epoch) return;
    const endsHold = isOfOurHold && before.who === "ours" && before.epoch === then.epoch;
    this.doubtedAt = endsHold ? now : undefined;
    const isKept = this.#judge.keepsFromUs(flight, answer);
    if (turn > this.shown.turn) this.shown = { turn, isKept };
    if (this.shown.isKept) this.claimOwedAt = undefined;
    if (flight.word !== this.#judge.words) return;
    const own = ownEpochIn(answer);
    const isOver = own !== undefined && this.#judge.over.has(own);
    if (own !== undefined && !isLeftOver) {
      this.isWon = true;
      if (!isOver) this.claimOwedAt = undefined;
    }
    if (request.verb !== "claim") return;
    this.isLeftOpen = isRefused && !isKept;
    if (isLast) this.isRefused = isRefused && isKept && request.request.mode === "soft";
    if (isLast && isOver && this.isLostToNobodyKnown) this.claimOwedAt = undefined;
    if (isLast && this.isRefused && saysWho) this.claimOwedAt = undefined;
    if (this.heard?.kind === "lost") this.#weighsLoss(now);
  }

  #isUnknown(now: number): boolean {
    const { heard, doubtedAt = now } = this;
    return heard?.holder === undefined && now - doubtedAt >= HOLDER_BY_MS;
  }

  #weighsLoss(now: number): void {
    const { shown, isWon, isLeftOpen, isRefused } = this;
    if (this.isLost) return;
    const isOver = isWon || isRefused || shown.isKept || (this.#isUnknown(now) && !isLeftOpen);
    if (!isOver) this.claimOwedAt ??= now;
    else this.isLost = !this.#judge.isClaimOut();
  }

  answered(
    flight: Flight,
    answer: RoleAnswer,
    now: number,
    before: Knowledge,
    after: Answered
  ): () => void {
    const { heard: last } = this;
    const { verb } = flight.request;
    const { isRefusal, isOfWord, saysWho, wasOpen, name, isOfProcess } = after;
    this.#learns(flight, answer, now, before, after);
    const judge = this.#judge;
    if (after.isOurs) this.#ours = Math.max(this.#ours, flight.servedAt ?? 0);
    if (isRefusal) this.denied = { call: this.#calls.all.length };
    else if (this.denied && (verb === "claim" || (verb === "read" && !isOfProcess))) {
      if (flight.isAllowed && flight.id > this.denied.call) this.denied = undefined;
    }
    if (verb !== "read" || saysWho) this.turnAt = undefined;
    const isPending = last?.kind === "pending";
    const isKnown = isOfProcess ? last?.holder === undefined : last?.holder === name;
    if (isPending && isKnown && name !== undefined) this.stillAt = now;
    const { owedLook } = this;
    const isLook = verb === "read" && flight.id > (owedLook?.call ?? 0);
    const { epoch } = judge.newest;
    const isAnswered = isLook || (verb === "claim" && saysWho);
    if (isAnswered || epoch > before.epoch) this.owedLook = undefined;
    const isOfHold = before.who === "ours" && epochOf(flight) === before.epoch;
    if (answer.result === "superseded" && isOfHold && epoch === before.epoch) {
      this.owedLook = { at: now, call: this.#calls.all.length };
    }
    const isNobody = verb === "read" && saysWho && judge.newest.who === "nobody";
    const isBetween = isNobody && before.who === "ours";
    if (isBetween && epoch > before.epoch && last?.kind === "held") this.isLossUntold = wasOpen;
    const isWaiting = judge.isNamed("claim", now);
    const isClaimOut = judge.isClaimOut(SETTLES_AT_END_MS);
    const isAskedSince = flight.id > judge.refusedBy;
    return () => {
      this.settled(now);
      if (judge.endedAt !== undefined) return;
      if (this.owedLook?.at === now && !this.#hasAsked(this.owedLook) && this.#canAsk(now)) {
        judge.fail("after a superseded nothing asks at once who has the role");
      }
      if (isRefusal || judge.isRefused || !flight.isAllowed || !judge.isWish) return;
      const isLost = this.heard?.kind === "lost" && this.heard !== last;
      const isOpen = judge.word?.isEnded === false && judge.contested === undefined;
      const isFirst = last?.kind !== "held" && last?.kind !== "lost";
      if (isLost && isOfWord && isOpen && isFirst && !judge.isLossOpen) {
        judge.fail("the host hears lost, and its wish is still open");
      }
      if (isBetween && wasOpen && isLost && !isWaiting) {
        judge.fail("the host hears lost, and its open claim still has to say who has the role");
      }
      const isWon = wasOpen && judge.word?.isEnded === true && judge.knowsOurs;
      if (isWon && this.denied === undefined && this.heard?.kind !== "held") {
        judge.fail("a wish ends with the session's own hold, and the host does not hear held");
      }
      if (isNobody && this.isLossUntold && isWaiting) {
        judge.fail("a hold is over, the claim waits for a named time, and the host hears nothing");
      }
      if (isOfWord && saysWho && name !== undefined)
        this.#judgeName(flight, after, last, isWaiting && !isClaimOut && isAskedSince);
    };
  }

  #judgeName(flight: Flight, after: Answered, last: Told | undefined, isWaiting: boolean): void {
    const { name, isOfProcess, wasOpen, epoch } = after;
    const judge = this.#judge;
    const { word, newest } = judge;
    const isLook = flight.request.verb === "read";
    const isForced = wasOpen && word?.seen !== undefined && word.kind === "take";
    if (isLook && isForced && (epoch ?? 0n) <= (word.seen ?? 0n)) return;
    if (isOfProcess) {
      const isDue = isLook && wasOpen && isWaiting && this.denied === undefined;
      if (isDue && this.heard?.kind !== "pending") {
        judge.fail("the claim waits, another process has the role, and the host does not hear it");
      }
      return;
    }
    const isOpen = word?.isEnded === false;
    if (last?.kind !== "held") {
      if (isLook && ((wasOpen && !isWaiting) || !newest.keeps)) return;
      if (!isLook && isOpen && !after.isHandedBack) return;
    }
    const { heard } = this;
    if (last?.kind === "lost" && last.holder === undefined && !wasOpen) return;
    if ((heard?.kind === "lost" || heard?.kind === "pending") && heard.holder === name) return;
    judge.fail("an answer names another holder, and the host does not hear that name");
  }

  settled(now: number): void {
    const judge = this.#judge;
    if (this.#stands) {
      this.turnAt ??= now;
      this.stillAt ??= now;
    } else {
      this.turnAt = undefined;
      this.stillAt = undefined;
    }
    if (this.isUnfounded && judge.word?.isEnded === true) {
      judge.fail("a wish ends with lost, and nobody else has had the role since");
    }
    if (judge.isWanted) this.givenUpAt = undefined;
    else this.givenUpAt ??= now;
    if (judge.endedAt !== undefined) return;
    const isHeld = this.heard?.kind === "held" && judge.knowsOurs && !judge.isRefused;
    if (isHeld && !judge.isReleasing && !this.#isMailOn()) {
      judge.fail("the host has heard held, and the mail of the role stands");
    }
    const isLookLeft = now - judge.claimedAt < LOOKS_MS || !judge.hasLookedLast;
    if (!isLookLeft) this.#judgeHidden(now);
  }

  #judgeHidden(now: number): void {
    const { ours } = this.#service;
    const judge = this.#judge;
    if (ours === undefined || ours.handedBack || ours.isLate) return;
    if (judge.known.has(ours.epoch) || judge.over.has(ours.epoch)) return;
    const isOut = this.#calls
      .of("claim")
      .some((claim) => !claim.isSettled && now - claim.sentAt < ARRIVES_WITHIN_MS);
    if (!isOut) judge.fail("the session has the role, and nothing finds it any more");
  }

  passes(now: number, next: number): void {
    const judge = this.#judge;
    this.settled(now);
    if (judge.endedAt !== undefined || judge.upAt === Number.POSITIVE_INFINITY) return;
    const busy = Math.max(this.#calls.busyUntil(), judge.upAt);
    const named = (verb: "claim" | "read" | "release") => judge.named.get(verb) ?? 0;
    const { turnAt, stillAt, owedLook, givenUpAt = now } = this;
    if (turnAt !== undefined && !judge.isReleasing) {
      const isLookFirst = judge.isBlind || judge.word?.isHeldOpen === true;
      const from = Math.max(turnAt, busy, named("claim"), isLookFirst ? named("read") : 0);
      if (from + LONGEST_PAUSE_MS + MARGIN_MS < next) {
        judge.fail("the host wants a role that the session does not hold, and no claim has a time");
      }
    }
    const { claimOwedAt } = this;
    if (claimOwedAt !== undefined && judge.isWish && !judge.isRefused && !judge.isReleasing) {
      const from = Math.max(claimOwedAt, busy, named("claim"));
      if (from + LONGEST_PAUSE_MS + MARGIN_MS < next) {
        judge.fail("the host hears lost, no other session keeps the role, and no claim goes");
      }
    }
    if (stillAt !== undefined && !this.isSilent) {
      if (stillAt + STILL_MS + MARGIN_MS < next) {
        judge.fail("a role stands still for more than two minutes, and the host does not hear it");
      }
    }
    if (owedLook !== undefined) {
      const { sentAt = owedLook.at } = this.#calls.of("read").at(-1) ?? {};
      const from = Math.max(sentAt + LONGEST_REPEAT_MS, busy, named("read"));
      if (from + MARGIN_MS < next) {
        judge.fail("the look after a superseded has no answer, and does not go again");
      }
    }
    const youngest = judge.word?.isHeldOpen ? this.#calls.claimsOut(SETTLES_MS).at(-1) : undefined;
    if (youngest !== undefined && !judge.isRefused && judge.isWish) {
      const isPast = ({ sentAt }: Flight) => sentAt - youngest.sentAt >= SETTLES_MS;
      const from = Math.max(youngest.sentAt + SETTLES_AT_END_MS, busy, named("read"));
      if (from + MARGIN_MS < next && !this.#calls.of("read").some(isPast)) {
        judge.fail(
          "the 5 seconds of a claim without an answer are over, and nothing asks who has the role"
        );
      }
    }
    const looksEndAt = Math.max(judge.claimedAt + LOOKS_MS, busy, named("read"));
    const lastLookBy = looksEndAt + HEARTBEAT_MS + LONGEST_REPEAT_MS + MARGIN_MS;
    if (lastLookBy < next) this.#judgeHidden(lastLookBy);
    const { ours } = this.#service;
    if (ours === undefined || ours.handedBack || judge.isWanted || !judge.isWish) return;
    const knownAt = judge.known.get(ours.epoch);
    const isOver = judge.over.has(ours.epoch) || ours.epoch < judge.newest.epoch;
    if (knownAt === undefined || isOver) return;
    const others = Math.max(busy, named("release"), named("read")) + SETTLE_MS;
    const from = Math.max(knownAt, givenUpAt, others) + RELEASED_WITHIN_MS;
    if (from < next && !this.#calls.hasGone("release", ours.epoch)) {
      judge.fail("a role that the host may not have is still held, and no release goes for it");
    }
  }

  #hasAsked({ call }: Since): boolean {
    return this.#calls.of("read").some(({ id }) => id > call);
  }

  #canAsk(now: number): boolean {
    return !this.#judge.isNamed("read", now) && this.#judge.upAt <= now;
  }
}
