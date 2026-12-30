import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import type { RoleNotice } from "../../../src/native/host";
import type { RoleAnswer } from "../../../src/native/role";
import { asksWho, type Calls, epochOf, type Flight, type Verb } from "./calls";
import { isMine, ME, type RoleService } from "./service";

const CLAIM_WITHIN_MS = 3_000;
const LET_GO_MS = 11_000;
const RECEIPTS_FIRST_MS = 10_000;
const TOLD_AT_LAST_MS = 5 * 60_000;
const LOOKS_MS = 12 * 60_000;
const YOUNG_MS = 10_000;
const FIRST_PENDING_MS = 6_000;

export interface Word {
  kind: "want" | "take" | RoleReleaseMode;
  readonly seen: bigint | undefined;
  readonly at: number;
  mustWin: boolean;
  isEnded: boolean;
  claims: number;
}

export interface Told {
  readonly kind: "held" | "pending" | "lost" | "not-allowed";
  readonly holder: string | undefined;
}

interface Question {
  readonly ask: number;
  readonly reads: number;
  readonly wasBusy: boolean;
}

export class RoleJudge {
  readonly faults: string[] = [];
  readonly named = new Map<Verb, number>();
  readonly known = new Map<bigint, number>();
  readonly over = new Set<bigint>();
  word: Word | undefined;
  words = 0;
  told: Told | undefined;
  mode: RoleReleaseMode | undefined = "release";
  question: Question | undefined;
  isHandled = false;
  isWithHost = false;
  isPassedOn = false;
  isOfOther = false;
  previous: string | undefined;
  wasOurs = false;
  isRefused = false;
  refusedAt: number | undefined;
  handedOver: { readonly mode: RoleReleaseMode; readonly word: number } | undefined;
  isHeard = false;
  pendingAt: number | undefined;
  isPending = false;
  isDoubled = false;
  hasLookedLast = false;
  moves = 0;
  lastRead = 0;
  spoke = 0;
  newest: { readonly epoch: bigint; readonly after: number; readonly isOurs: boolean } = {
    epoch: 0n,
    after: 0,
    isOurs: false,
  };
  readonly readMoves = new Map<number, number>();
  look: { readonly at: number; readonly moves: number } | undefined;
  endedAt: number | undefined;
  claimedAt = Number.NEGATIVE_INFINITY;
  claimOwedAt: number | undefined;
  silentAt = Number.NEGATIVE_INFINITY;
  upAt: number;
  reads = 0;
  readonly #calls: Calls;
  readonly #service: RoleService;

  constructor(calls: Calls, service: RoleService, now: number) {
    this.#calls = calls;
    this.#service = service;
    this.upAt = now;
  }

  fail(fault: string): void {
    if (!this.faults.includes(fault)) this.faults.push(fault);
  }

  get isWish(): boolean {
    return this.word?.kind === "want" || this.word?.kind === "take";
  }

  get isLetGo(): boolean {
    return this.word !== undefined && !this.isWish;
  }

  get #isBlind(): boolean {
    return this.word?.kind === "take" && this.word.seen === undefined;
  }

  get isOwed(): boolean {
    return this.isHandled && this.#service.hasMessage && !this.isPassedOn && !this.isRefused;
  }

  get believed(): bigint | undefined {
    return [...this.known.keys()].reduce<bigint | undefined>(
      (most, epoch) => (most === undefined || epoch > most ? epoch : most),
      undefined
    );
  }

  rests(verb: Verb, until: number): void {
    this.named.set(verb, Math.max(this.named.get(verb) ?? 0, until));
  }

  isNamed(verb: Verb, now: number): boolean {
    return (this.named.get(verb) ?? 0) > now;
  }

  says(kind: Word["kind"], seen: bigint | undefined, now: number, previous?: string): void {
    this.previous = previous ?? this.previous;
    const { isAllowed, isFree } = this.#service;
    const canWin = kind === "want" ? isFree : seen !== undefined;
    this.words += 1;
    this.moves += 1;
    this.told = undefined;
    this.word = {
      kind,
      seen,
      at: now,
      mustWin: isAllowed && canWin,
      isEnded: false,
      claims: 0,
    };
    if (kind === "want" || kind === "take") return;
    this.mode = kind;
    this.handedOver = { mode: kind, word: this.words };
    this.isPending = false;
    this.isHeard = false;
    this.claimOwedAt = undefined;
  }

  sent(flight: Flight, now: number, receiptsBy: number): void {
    const epoch = epochOf(flight);
    if (epoch !== undefined && this.over.has(epoch)) {
      this.fail("a call goes out under an epoch that is over");
    }
    switch (flight.request.verb) {
      case "claim":
        this.#claimSent(flight, now);
        break;
      case "release":
        this.#releaseSent(flight, now, receiptsBy);
        break;
      case "read":
        this.reads += 1;
        if (this.hasLookedLast && !this.isHeard && this.question === undefined) {
          this.fail("the looks go on after one that went out after the 12 minutes is answered");
        }
        if (this.look?.at === now && this.look.moves === this.moves) {
          this.fail("the same look goes again at once, and nothing has moved");
        }
        this.lastRead = flight.id;
        this.readMoves.set(flight.id, this.moves);
        break;
      case "receipt":
      case "refuse":
        if (this.isPassedOn)
          this.fail("a receipt goes for a message that is another holder's by now");
        break;
    }
  }

  #claimSent(flight: Flight, now: number): void {
    const { word } = this;
    if (this.endedAt !== undefined) this.fail("a claim goes after the end of the program");
    const { request } = flight.request;
    const named = "previous_session_id" in request ? request.previous_session_id : undefined;
    if (named !== (this.wasOurs ? undefined : this.previous)) {
      this.fail("a claim names the session before otherwise than until the first hold");
    }
    if (flight.request.verb === "claim" && flight.request.request.mode === "hard") {
      const seen = flight.request.request.if_epoch;
      if (word?.kind !== "take" || word.seen !== seen) {
        this.fail("a claim by force goes against a newer word of the host");
      } else if (word.isEnded) this.fail("a claim by force goes for a wish that has ended");
      if (seen !== undefined && this.known.has(seen) && !this.over.has(seen)) {
        this.fail("a claim by force goes against the session's own hold");
      }
      if (seen === undefined && word !== undefined && word.claims > 0) {
        this.fail("a claim by force without an epoch goes twice for one wish");
      }
    }
    if (word?.isEnded && this.told?.kind === "lost") {
      this.fail("a claim goes for a role that the host knows as lost");
    }
    const others = this.#calls.of("claim").filter(({ id }) => id !== flight.id);
    if (!this.isWish && !others.some(({ isSettled }) => !isSettled)) {
      this.fail("a claim goes for a role that the host has let go");
    }
    const { ours } = this.#service;
    const wouldFree = (release: Flight) =>
      this.#calls.isOnItsWay(release) && !release.isLost && epochOf(release) === ours?.epoch;
    if (this.#calls.of("release").some(wouldFree)) {
      this.fail("a claim goes while a release is on its way that would then free the role");
    }
    if (word !== undefined) word.claims += 1;
    this.claimedAt = now;
    this.hasLookedLast = false;
    this.pendingAt = undefined;
    this.claimOwedAt ??= now;
  }

  #releaseSent(flight: Flight, now: number, receiptsBy: number): void {
    const { word } = this;
    const { ours } = this.#service;
    const isOfHold = ours !== undefined && ours.epoch === epochOf(flight);
    if (this.isLetGo) {
      const mode = flight.request.verb === "release" ? flight.request.request.mode : this.mode;
      if (this.mode !== undefined && mode !== this.mode)
        this.fail(`the role goes by ${mode} and not by ${this.mode}`);
      const by = Math.min((word?.at ?? 0) + RECEIPTS_FIRST_MS, receiptsBy);
      if (isOfHold && this.isOwed && !this.isNamed("receipt", now) && now < by) {
        this.fail("the role is released before a handled message has its receipt");
      }
      return;
    }
    const { handedOver, refusedAt } = this;
    if (refusedAt !== undefined && flight.request.verb === "release") {
      const isLater = handedOver !== undefined && handedOver.word > refusedAt;
      const mode = isLater ? handedOver.mode : "release";
      const went = flight.request.request.mode;
      if (went !== mode) this.fail(`a refused role goes by ${went} and not by ${mode}`);
    }
    const isRepeat = this.#calls
      .of("release")
      .some((other) => other.id !== flight.id && epochOf(other) === epochOf(flight));
    const isEnding = this.endedAt !== undefined;
    if (isOfHold && !this.isRefused && this.told?.kind !== "lost" && (!isRepeat || isEnding)) {
      this.fail("a role that the host wants is released");
    }
  }

  answered(flight: Flight, answer: RoleAnswer, now: number): { settled(): void } {
    const { word, told, words, reads } = this;
    const { verb } = flight.request;
    const isOfWord = flight.word === words;
    const isRefusal =
      answer.result === "not_allowed" ||
      (answer.result === "refused" && answer.reason === "not_allowed");
    const isTaken = answer.result === "refused" && !isRefusal;
    const isEarlierTry = isTaken && this.#calls.of("claim").some(({ id }) => id > flight.id);
    const isOfHolder = (verb === "claim" || verb === "read") && !isRefusal;
    const saysWho = isOfHolder && !isEarlierTry && this.#saysWho(flight, answer);
    const { newest } = this;
    const isOfHold = newest.isOurs && flight.id > newest.after && !this.over.has(newest.epoch);
    const endsHold = isTaken && isOfHold;
    const isSuperseded =
      answer.result === "superseded" && verb !== "release" && this.believed === epochOf(flight);
    const isPassed =
      (isSuperseded || (endsHold && !saysWho)) &&
      this.isWish &&
      told?.kind === "held" &&
      !this.#calls.of("read").some((read) => this.#calls.isHere(read));
    if (verb === "release") {
      for (const other of this.#calls.of("release")) {
        if (epochOf(other) === epochOf(flight)) other.isSettled = true;
      }
    }
    const epoch = epochOf(flight);
    const isOver = ["superseded", "claim_again"].includes(answer.result) || verb === "release";
    if (isOver && epoch !== undefined) this.over.add(epoch);
    if (endsHold) this.over.add(newest.epoch);
    if (verb === "claim") this.claimOwedAt = undefined;
    const isStaleRefusal = isTaken && !saysWho;
    const isStaleGrant = answer.result === "held" && this.over.has(answer.holder_epoch);
    const counts = !isStaleRefusal && !isStaleGrant;
    if (verb === "claim" && isOfWord && word !== undefined && !isEarlierTry) {
      if (counts) word.isEnded = true;
      else word.kind = "want";
    }
    if (verb === "read") {
      const isDefinite = answer.result !== "unavailable";
      if (isDefinite && flight.sentAt - this.claimedAt >= LOOKS_MS) this.hasLookedLast = true;
      this.look = isDefinite ? { at: now, moves: this.readMoves.get(flight.id) ?? 0 } : undefined;
    } else {
      const isSecond = isRefusal && this.isRefused && flight.id < this.lastRead;
      if (!isSecond) this.moves += 1;
    }
    if (isRefusal) {
      this.isHeard = false;
      if (verb !== "read") this.refusedAt = words;
      if (verb !== "read") this.mode = this.isWish ? "release" : undefined;
      this.isRefused = true;
      this.claimOwedAt = undefined;
      if (word !== undefined) word.isEnded = true;
    }
    const holder = holderIn(answer);
    const isOther = holder !== undefined && holder.session !== ME.session;
    const isOld = "holder_epoch" in answer && answer.holder_epoch < (this.believed ?? 0n);
    const isMute = isStaleGrant || (isEarlierTry && !endsHold) || !(asksWho(flight) || isOver);
    if (!isMute) this.spoke = Math.max(this.spoke, flight.id);
    this.#learns(answer, saysWho);
    const isCounted = verb === "read" ? saysWho : !isOld && !isStaleRefusal;
    if (isCounted && (holder !== undefined || answer.result === "held")) {
      this.isOfOther = holder !== undefined && !isMine(holder);
      if (this.isOfOther && this.isHandled) this.isPassedOn = true;
    }
    if (isOther && answer.result === "lease" && this.#isBlind && word !== undefined) {
      word.isEnded ||= word.claims > 0;
      if (word.isEnded) this.claimOwedAt = undefined;
    }
    const isOurs = holder !== undefined && isMine(holder);
    this.wasOurs ||= isOurs || answer.result === "held";
    if (isOurs && this.#isBlind && word !== undefined && word.claims > 0) {
      word.isEnded = true;
      this.claimOwedAt = undefined;
    }
    return {
      settled: () => {
        if (this.words !== words || this.endedAt !== undefined || !this.isWish) return;
        if (isPassed && this.reads === reads && !this.isNamed("read", now)) {
          const what = isSuperseded ? "a superseded" : "a refusal that ends the hold";
          this.fail(`after ${what} nothing asks at once who has the role`);
        }
        const isLossNew = this.told !== told && this.told?.kind === "lost";
        if (isLossNew && isEarlierTry) {
          this.fail("the refusal of an earlier try is told as a loss");
        }
        if (isLossNew && verb === "read" && !saysWho) {
          this.fail("a look is told that is older than what the library knows of the holder");
        }
        const last = told?.kind === "lost" ? told.holder : undefined;
        const isNews = saysWho && isOther && last !== undefined && last !== holder.session;
        if (isNews && verb === "read" && this.told?.holder !== holder.session) {
          this.fail("a look names another holder than the last lost, and the host is not told");
        }
      },
    };
  }

  #saysWho({ id }: Flight, answer: RoleAnswer): boolean {
    const { epoch, after } = this.newest;
    if (!("holder_epoch" in answer)) return id > this.spoke && id > after;
    return answer.holder_epoch > epoch || (answer.holder_epoch === epoch && id > this.spoke);
  }

  #learns(answer: RoleAnswer, saysWho: boolean): void {
    const holder = holderIn(answer);
    const isMineNow = holder !== undefined && isMine(holder) && !holder.handedBack;
    const isOurs = answer.result === "held" || isMineNow;
    if ("holder_epoch" in answer && answer.holder_epoch > this.newest.epoch) {
      this.newest = { epoch: answer.holder_epoch, after: this.#calls.all.length, isOurs };
    } else if (saysWho && !isOurs) this.newest = { ...this.newest, isOurs };
  }

  reached(flight: Flight, answer: RoleAnswer, now: number): void {
    if (!this.#calls.isNewest(flight)) return;
    const holder = answer.result === "lease" ? holderIn(answer) : undefined;
    const isOurs = answer.result === "held" || (holder !== undefined && isMine(holder));
    if (!isOurs || !("holder_epoch" in answer) || this.known.has(answer.holder_epoch)) return;
    this.known.set(answer.holder_epoch, now);
  }

  hears(notice: RoleNotice, now: number): void {
    if (notice.kind === "silent") {
      this.silentAt = now;
      const isDone = this.#calls.all.every((flight) => flight.isSettled || !asksWho(flight));
      if (this.isRefused && isDone) {
        this.fail("the host hears silent for a role that its rights do not reach");
      }
    }
    if (
      notice.kind === "silent" ||
      notice.kind === "answers" ||
      notice.kind === "newer" ||
      notice.kind === "unreadable"
    )
      return;
    const { kind } = notice;
    const holder = kind === "lost" ? notice.holder : undefined;
    if (!this.isWish) this.fail(`the host hears ${kind} after its release`);
    if (kind === "held" && this.told?.kind === "held") {
      this.fail("the host hears held twice for one wish");
    }
    if (kind === "lost" && this.told?.kind === "lost" && this.told.holder === holder) {
      this.fail("the host hears twice that the role is lost");
    }
    this.isHeard = kind === "held";
    this.pendingAt = kind === "pending" && !this.isPending ? now : undefined;
    this.isPending = kind === "pending";
    this.told = { kind, holder };
    const { word } = this;
    if (kind !== "lost" || word === undefined) return;
    if (holder === undefined) word.mustWin = false;
    else if (this.#isBlind && word.claims > 0) word.isEnded = true;
    if (word.isEnded) this.claimOwedAt = undefined;
  }

  asks(ask: number, now: number): void {
    this.moves += 1;
    this.question = { ask, reads: this.reads, wasBusy: this.#calls.busyUntil() > now };
  }

  isAnswered(ask: number, isKnown: boolean, now: number): void {
    const { question } = this;
    if (question?.ask !== ask) return;
    this.question = undefined;
    const isUnasked = this.reads === question.reads && !question.wasBusy;
    const canAsk = this.upAt !== Number.POSITIVE_INFINITY && this.endedAt === undefined;
    if (!isKnown && isUnasked && canAsk && !this.isNamed("read", now)) {
      this.fail("the host's question gets no read");
    }
  }

  isLookDue(now: number): boolean {
    const isAsking = this.#calls.of("read").some((read) => this.#calls.isHere(read));
    const isFree = this.#calls.busyUntil() <= now && !isAsking && !this.isNamed("read", now);
    const { believed } = this;
    const isGoing = this.isLetGo && believed !== undefined && !this.over.has(believed);
    const waitsForMail = isGoing || this.isWithHost;
    return this.word !== undefined && now - this.claimedAt < LOOKS_MS && isFree && !waitsForMail;
  }

  passes(now: number, next: number): void {
    const { word } = this;
    if (this.endedAt !== undefined || word === undefined) return;
    const busy = this.#calls.busyUntil();
    const named = (verb: Verb) => this.named.get(verb) ?? 0;
    if (this.isWish) {
      const isReleasing = this.#calls.of("release").some(({ isSettled }) => !isSettled);
      const from = Math.max(
        word.at,
        busy,
        this.upAt,
        named("claim"),
        this.isRefused ? named("release") + 1_000 : 0,
        this.#isBlind ? named("read") : 0
      );
      const isWaiting = !word.isEnded && word.claims === 0 && !isReleasing;
      if (isWaiting && from + CLAIM_WITHIN_MS < next) {
        this.fail("the host's wish waits, and no claim goes for it");
      }
      const { claimOwedAt, pendingAt } = this;
      const first = Math.max((pendingAt ?? 0) + FIRST_PENDING_MS, busy, this.upAt, named("claim"));
      if (pendingAt !== undefined && word.isEnded && first < next) {
        this.fail("the first claim of a pending role waits too long");
      }
      const isUnsaid = claimOwedAt !== undefined && this.silentAt < claimOwedAt;
      if (isUnsaid && claimOwedAt + TOLD_AT_LAST_MS < next) {
        this.fail("a claim has had no answer for five minutes, and the host has not heard it");
      }
      return;
    }
    const { ours } = this.#service;
    if (ours === undefined || ours.handedBack || ours.isLate || ours.at > word.at) return;
    if (!this.known.has(ours.epoch) && this.#calls.areClaimsSettled()) return;
    const since = Math.max(word.at, this.upAt, this.known.get(ours.epoch) ?? 0) + LET_GO_MS;
    const from = Math.max(since, busy + 1_000, named("release") + 1_000, named("read") + 1_000);
    const isAsking = this.#calls.of("read").some(({ isOpen }) => isOpen);
    if (!isAsking && from < Math.max(now, next) && !this.#calls.hasGone("release", ours.epoch)) {
      this.fail("a role that the host let go is neither looked for nor released");
    }
  }

  ended(overAt: number, isEarly: boolean): void {
    const { ours } = this.#service;
    const { endedAt } = this;
    if (ours === undefined || ours.handedBack || endedAt === undefined) return;
    if (this.upAt > overAt) return;
    if (!this.isLetGo && !this.isOwed) return;
    const isMissing = (verb: Verb) =>
      !this.#calls.hasGone(verb, ours.epoch) && (this.named.get(verb) ?? 0) < overAt;
    if (this.known.has(ours.epoch)) {
      if (this.isLetGo && isMissing("release")) {
        this.fail("the end leaves a role that the host let go, and knows its epoch");
      }
      if (this.isOwed && isMissing("receipt")) {
        this.fail("the end leaves a handled message without its receipt, and knows the epoch");
      }
      return;
    }
    if (this.isDoubled) return;
    if (isEarly) this.fail("the program ends though a claim of its own can still have the role");
    else if (
      (this.named.get("read") ?? 0) < overAt &&
      !this.#calls.of("read").some(({ sentAt }) => sentAt >= endedAt)
    ) {
      this.fail("the end does not ask who has the role");
    }
  }

  rested(): void {
    const { word, told } = this;
    const { hold, ours, isAllowed, isEarlierProcessLive, hasMessage } = this.#service;
    const isHeld = ours !== undefined && !ours.handedBack;
    if (!this.isWish || word === undefined) {
      if (isHeld) this.fail("a role that the host gave up is still held");
      return;
    }
    if (isHeld) {
      if (told !== undefined && told.kind !== "held") {
        this.fail(`the session holds the role, and the host has heard ${told.kind}`);
      } else if (word.claims === 0) this.fail("no claim that carries the wish went out");
      if (hasMessage && this.isHandled) this.fail("a handled message has no receipt");
      else if (hasMessage && !this.isWithHost) {
        this.fail("the role is held, and its message does not come");
      }
      return;
    }
    if (word.mustWin) this.fail("nobody came between, and the session has no role");
    else if (told === undefined) this.fail("the wish has no end that the host has heard");
    else if (told.kind === "held") this.fail("the host has heard held, and the role is not ours");
    else if (told.kind === "pending" && !isAllowed) {
      this.fail("the host waits for a role that its rights do not reach");
    } else if (told.kind === "pending" && !(isEarlierProcessLive && hold?.session === ME.session)) {
      this.fail("the role is pending for no process");
    } else if (told.kind === "not-allowed" && isAllowed) {
      this.fail("the role is allowed, and the host has heard not-allowed");
    }
  }

  isYoung({ sentAt }: Flight, at: number): boolean {
    return at - sentAt < YOUNG_MS;
  }

  hasAskedSince(id: number): boolean {
    return this.#calls.all.some((flight) => flight.id > id && asksWho(flight));
  }
}

function holderIn(
  answer: RoleAnswer
): { session: string; process: string; handedBack: boolean } | undefined {
  const holder =
    answer.result === "lease" || (answer.result === "refused" && answer.reason === "held_by_other")
      ? answer.holder
      : undefined;
  if (!holder) return undefined;
  const { session, client_instance_id: process, handed_back: handedBack } = holder;
  return { session, process, handedBack };
}
