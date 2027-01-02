import type { RoleReleaseMode } from "@legion/contracts/envoy-native";
import type { RoleNotice } from "../../../src/native/host";
import type { RoleAnswer } from "../../../src/native/role";
import {
  asksWho,
  type Calls,
  epochOf,
  type Flight,
  SETTLES_AT_END_MS,
  SETTLES_MS,
  type Verb,
} from "./calls";
import { isMine, ME, type RoleService } from "./service";

const CLAIM_WITHIN_MS = 3_000;
const LET_GO_MS = 11_000;
const RECEIPTS_FIRST_MS = 10_000;
const TOLD_AT_LAST_MS = 5 * 60_000;
const LOOKS_MS = 12 * 60_000;
const SLOW_LOOK_MS = 5 * 60_000;
const LONGEST_PAUSE_MS = 60_000;
const LONGEST_REPEAT_MS = 24_000;
const YOUNG_MS = 10_000;
const FIRST_PENDING_MS = 5_000;
const LOOK_COUNTS_MS = 5_000;
const LONGEST_PENDING_MS = 60_000;
const PENDING_MARGIN_MS = 1_000;
const OURS = "ours";
const NOBODY = "nobody";
const LOST_LEASES = "nobody since the leases were lost";
const UNKNOWN = "unknown";
const UNNAMED = "a session without a name";

export interface Word {
  kind: "want" | "take" | RoleReleaseMode;
  seen: bigint | undefined;
  readonly at: number;
  mustWin: boolean;
  isEnded: boolean;
  isLeftToKnown: boolean;
  isHeldOpen: boolean;
  wasGranted: boolean;
  goesOn: boolean;
  isByForce: boolean;
  isForced: boolean;
  mustLook: boolean;
  claims: number;
  looks: number;
  freeEpoch: bigint | undefined;
}

export interface Told {
  readonly kind: "held" | "pending" | "lost" | "not-allowed";
  readonly holder: string | undefined;
}

export interface Knowledge {
  readonly epoch: bigint;
  readonly who: string;
  readonly named: bigint;
  readonly keeps: boolean;
}

export interface Answered {
  readonly isRefusal: boolean;
  readonly isOfWord: boolean;
  readonly wasOpen: boolean;
  readonly saysWho: boolean;
  readonly isOurs: boolean;
  readonly name: string | undefined;
  readonly epoch: bigint | undefined;
  readonly isOfProcess: boolean;
  readonly isHandedBack: boolean;
  readonly isLeftOver: boolean;
  settled(): void;
}

interface Free {
  readonly at: number;
  readonly epoch: bigint | undefined;
}

interface Unnamed {
  readonly at: number;
  readonly flight: number;
}

interface LeftOver {
  readonly epoch: bigint;
  readonly at: number;
  readonly after: number;
  readonly isLate: boolean;
  hasGone: boolean;
}

interface Question {
  readonly ask: number;
  readonly reads: number;
  readonly wasDown: boolean;
  readonly isExcused: boolean;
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
  pendingUntil: number | undefined;
  pendingWaits = 0;
  isPending = false;
  isDoubled = false;
  hasLookedLast = false;
  lookedAt = Number.NEGATIVE_INFINITY;
  hasBeaten = false;
  beatAt = Number.NEGATIVE_INFINITY;
  isLastSlow = false;
  askedAfter: number | undefined;
  moves = 0;
  lastRead = 0;
  spoke = 0;
  refusedBy = 0;
  newest: Knowledge = { epoch: 0n, who: NOBODY, named: 0n, keeps: false };
  doubtedAt: number | undefined;
  againAt = Number.NEGATIVE_INFINITY;
  countedAt = Number.NEGATIVE_INFINITY;
  restsUntil: number | undefined;
  isLossOpen = false;
  givingBack: string | undefined;
  contested: { readonly at: number; readonly call: number } | undefined;
  mayAskOwn = false;
  isReadAnswered = false;
  askedInVain: Knowledge | undefined;
  isLeftAlone = false;
  isNameOwed = false;
  leftOver: LeftOver | undefined;
  letGoAt: number | undefined;
  rightsAt = Number.NEGATIVE_INFINITY;
  free: Free | undefined;
  unnamed: Unnamed | undefined;
  readonly readMoves = new Map<number, number>();
  look: { readonly at: number; readonly moves: number } | undefined;
  endedAt: number | undefined;
  claimedAt = Number.NEGATIVE_INFINITY;
  claimOwedAt: number | undefined;
  silentAt = Number.NEGATIVE_INFINITY;
  lastAsking = 0;
  upAt: number;
  reads = 0;
  readonly #then = new Map<number, Knowledge>();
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

  get isBlind(): boolean {
    return this.word?.kind === "take" && this.word.seen === undefined;
  }

  get #isHeldBack(): boolean {
    return this.leftOver !== undefined && !this.leftOver.isLate;
  }

  get isOver(): boolean {
    return this.told?.kind === "lost" && this.word?.isEnded === true;
  }

  get isWanted(): boolean {
    return this.isWish && !this.isOver && !this.isRefused;
  }

  get knowsOurs(): boolean {
    return this.newest.who === OURS;
  }

  #isWaiting(now: number): boolean {
    const isWished = this.word?.isEnded === false;
    if (!this.isWanted && !(this.isWish && isWished)) return false;
    const isOpen = isWished || !this.knowsOurs;
    const waits = this.isNamed("claim", now) || (this.isReleasing && this.isNamed("release", now));
    return this.#isHeldBack || (isOpen && waits);
  }

  get isReleasing(): boolean {
    const late = this.leftOver?.isLate ? this.leftOver.epoch : undefined;
    const isOpen = (release: Flight) => !release.isSettled && epochOf(release) !== late;
    return this.#isHeldBack || this.#calls.of("release").some(isOpen);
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

  get slowLookAt(): number {
    const isGivenUp = !this.isWanted && this.claimedAt > Number.NEGATIVE_INFINITY;
    const isAsking = this.askedAfter !== undefined || this.#isReading;
    const isQuiet = isGivenUp && this.hasLookedLast && !isAsking;
    return isQuiet ? this.lookedAt + SLOW_LOOK_MS : Number.POSITIVE_INFINITY;
  }

  get #isForNewRights(): boolean {
    const isLast = ({ sentAt }: Flight) => sentAt - this.rightsAt >= LOOKS_MS;
    return this.hasBeaten && !this.#calls.of("claim").some((one) => one.isSettled && isLast(one));
  }

  get #isReading(): boolean {
    const read = this.#calls.of("read").find(({ id }) => id === this.lastRead);
    return read !== undefined && !read.isSlowLook && this.#calls.isHere(read);
  }

  #isPausing(now: number): boolean {
    const read = this.#calls.of("read").find(({ id }) => id === this.lastRead);
    if (read === undefined || this.isReadAnswered) return false;
    return now <= read.sentAt + SETTLES_MS + LONGEST_PAUSE_MS;
  }

  #isSlowLookDue(now: number): boolean {
    return now >= this.slowLookAt;
  }

  #isFree(now: number): boolean {
    return this.#service.isFree(now, this.wasOurs ? undefined : this.previous);
  }

  #isHidden(now: number): boolean {
    const hold = this.#service.holdAt(now);
    return hold !== undefined && this.#service.hidden.has(hold.session);
  }

  rests(verb: Verb, until: number): void {
    this.named.set(verb, Math.max(this.named.get(verb) ?? 0, until));
  }

  isNamed(verb: Verb, now: number): boolean {
    return (this.named.get(verb) ?? 0) > now;
  }

  says(kind: Word["kind"], seen: bigint | undefined, now: number, previous?: string): void {
    this.previous = previous ?? this.previous;
    const { isAllowed } = this.#service;
    const canWin =
      seen !== undefined || this.#isFree(now) || (kind === "take" && this.#isHidden(now));
    this.words += 1;
    this.moves += 1;
    const isAsking = kind === "want" || kind === "take";
    this.isLossOpen &&= isAsking && this.told?.kind !== "lost";
    this.told = undefined;
    this.free = undefined;
    this.unnamed = undefined;
    this.askedInVain = undefined;
    this.isLeftAlone = false;
    this.isNameOwed = false;
    this.contested = undefined;
    this.letGoAt = undefined;
    const isOwn = this.newest.who === OURS && this.newest.epoch === seen;
    this.word = {
      kind: isOwn ? "want" : kind,
      seen,
      at: now,
      mustWin: isAllowed && canWin,
      isEnded: false,
      isLeftToKnown: false,
      isHeldOpen: false,
      wasGranted: false,
      goesOn: false,
      isByForce: kind === "take" && seen === undefined,
      isForced: false,
      mustLook: false,
      claims: 0,
      looks: 0,
      freeEpoch: undefined,
    };
    if (isAsking) {
      this.lastAsking = this.words;
      return;
    }
    this.mode = kind;
    this.handedOver = { mode: kind, word: this.words };
    this.isPending = false;
    this.isHeard = false;
    this.claimOwedAt = undefined;
    this.doubtedAt = undefined;
  }

  sent(flight: Flight, now: number, receiptsBy: number): void {
    const epoch = epochOf(flight);
    const { newest, leftOver, free, unnamed } = this;
    this.#then.set(flight.id, newest);
    const isOfLeftOver = flight.request.verb === "release" && epoch === leftOver?.epoch;
    if (epoch !== undefined && (this.over.has(epoch) || isOver(newest, epoch)) && !isOfLeftOver) {
      this.fail("a call goes out under an epoch that is over");
    }
    if (asksWho(flight)) {
      this.free = undefined;
      this.unnamed = undefined;
    }
    switch (flight.request.verb) {
      case "claim":
        this.#claimSent(flight, free?.at === now ? free : undefined, unnamed?.at === now);
        this.claimedAt = now;
        this.claimOwedAt ??= now;
        if (this.question?.wasDown && flight.request.request.mode === "hard") {
          this.question = { ...this.question, isExcused: true };
        }
        break;
      case "release":
        this.#releaseSent(flight, now, receiptsBy);
        break;
      case "read": {
        this.reads += 1;
        this.askedInVain = undefined;
        if (this.word !== undefined) this.word.looks += 1;
        const isKnown = this.isWanted && this.knowsOurs;
        const isOfRole = this.isHeard || isKnown || this.askedAfter !== undefined;
        const isOfWish = this.isBlind && !this.word?.isEnded;
        const isRepeat = this.lastRead > 0 && !this.isReadAnswered && !this.isLastSlow;
        this.isReadAnswered = false;
        const isOther = !isOfRole && !isOfWish && !isRepeat && !this.mayAskOwn;
        this.mayAskOwn = false;
        const isGivenUp = this.hasLookedLast && this.endedAt === undefined;
        flight.isSlowLook = isGivenUp && isOther && !this.#isWaiting(now);
        if (flight.isSlowLook && !(this.hasBeaten && this.#isSlowLookDue(now))) {
          this.fail("the looks go on after one that went out after the 12 minutes is answered");
        }
        this.isLastSlow = flight.isSlowLook;
        this.hasBeaten = false;
        const isAgain = this.look?.at === now && this.look.moves === this.moves;
        if (isAgain && !this.#canSettle(now)) {
          this.fail("the same look goes again at once, and nothing has moved");
        }
        this.lastRead = flight.id;
        this.readMoves.set(flight.id, this.moves);
        break;
      }
      case "receipt":
      case "refuse":
        if (this.isPassedOn)
          this.fail("a receipt goes for a message that is another holder's by now");
        break;
    }
  }

  #claimSent(flight: Flight, free: Free | undefined, isUnnamed: boolean): void {
    const { word, newest } = this;
    if (word !== undefined && word.claims > 0) {
      this.againAt = flight.sentAt;
      if (this.restsUntil !== undefined) this.countedAt = flight.sentAt;
    }
    this.restsUntil = undefined;
    if (this.endedAt !== undefined) this.fail("a claim goes after the end of the program");
    const { request } = flight.request;
    const named = "previous_session_id" in request ? request.previous_session_id : undefined;
    if (named !== (this.wasOurs ? undefined : this.previous)) {
      this.fail("a claim names the session before otherwise than until the first hold");
    }
    if (flight.request.verb === "claim" && flight.request.request.mode === "hard") {
      const seen = flight.request.request.if_epoch;
      const isOfHost = word?.seen !== undefined;
      if (seen === undefined && isUnnamed && word !== undefined) this.#forces(word);
      if (word?.kind !== "take" || (isOfHost && word.seen !== seen)) {
        this.fail("a claim by force goes against a newer word of the host");
      } else if (word.isEnded) this.fail("a claim by force goes for a wish that has ended");
      if (seen !== undefined && newest.who === OURS && newest.epoch === seen) {
        this.fail("a claim by force goes against the session's own hold");
      }
      if (seen !== undefined && !isOfHost && seen !== word?.freeEpoch) {
        this.fail("a claim by force names an epoch that neither the host nor its look has named");
      }
      if (seen === undefined && free?.epoch !== undefined) {
        this.fail("a claim by force goes without the epoch that its look has named");
      } else if (seen === undefined && !isUnnamed) {
        this.fail(
          "a claim by force without an epoch goes, and no refusal without a name asks for it"
        );
      }
    } else if (word?.kind === "take" && !word.isEnded) {
      const isNamed = word.seen !== undefined || free?.epoch !== undefined;
      if (isNamed && word.claims === 0) {
        this.fail("a soft claim goes for a claim by force that has an epoch to name");
      }
      if (word.mustLook) {
        this.fail("a soft claim follows one by force without an epoch, and no look has an answer");
      }
      if (!isNamed && free !== undefined) this.#goesSoftly(word);
    }
    if (this.#isHeldBack) {
      this.fail("a claim goes while the release of an epoch that is over still has to go");
    }
    if (this.isLeftAlone && !this.#isForNewRights) {
      this.fail("a claim follows a refusal in its own name beside a hold, and nothing asks for it");
    }
    this.isLeftAlone = false;
    if (word?.isLeftToKnown) {
      this.fail("a claim goes before the library has asked who took the role");
    }
    if (word?.isEnded && this.told?.kind === "lost") {
      if (word.goesOn) word.isEnded = false;
      else this.fail("a claim goes for a role that the host knows as lost");
    }
    if (word !== undefined) word.goesOn = false;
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
    this.contested = undefined;
    this.hasLookedLast = false;
    this.hasBeaten = false;
    if (this.isPending) this.pendingWaits += 1;
    this.pendingAt = undefined;
    this.doubtedAt = undefined;
    this.letGoAt = undefined;
  }

  #forces(word: Word): void {
    Object.assign(word, { kind: "take", isForced: false, mustLook: true });
  }

  #goesSoftly(word: Word): void {
    Object.assign(word, { kind: "want", isForced: true });
  }

  #releaseSent(flight: Flight, now: number, receiptsBy: number): void {
    const { word, leftOver } = this;
    const { ours } = this.#service;
    const isOfLeftOver = leftOver !== undefined && leftOver.epoch === epochOf(flight);
    if (isOfLeftOver) leftOver.hasGone = true;
    const isOfHold = !isOfLeftOver && ours !== undefined && ours.epoch === epochOf(flight);
    const isSame = (one: Flight) => one.id !== flight.id && epochOf(one) === epochOf(flight);
    const triesHere = this.#calls.of("release").filter((one) => this.#calls.isHere(one));
    const isOwedHere = isOfHold && this.isOwed && !this.isNamed("receipt", now);
    const waitsBy = Math.min(this.upAt + LOOK_COUNTS_MS, receiptsBy);
    if (isOwedHere && !triesHere.some(isSame) && now < waitsBy) {
      this.fail("a release goes out beside an open receipt of its epoch on a new connection");
    }
    if (this.isLetGo) {
      const mode = flight.request.verb === "release" ? flight.request.request.mode : this.mode;
      if (this.mode !== undefined && mode !== this.mode)
        this.fail(`the role goes by ${mode} and not by ${this.mode}`);
      const by = Math.min((word?.at ?? 0) + RECEIPTS_FIRST_MS, receiptsBy);
      const isEarly = now < by && !this.#isRepeatedRelease(flight);
      if (isOfHold && this.isOwed && !this.isNamed("receipt", now) && isEarly) {
        this.fail("the role is released before a handled message has its receipt");
      }
      const isOpen = this.isWithHost && !this.isRefused && this.endedAt === undefined;
      const { epoch } = ours ?? {};
      const isFirst = this.#calls.of("release").filter((one) => epochOf(one) === epoch).length < 2;
      if (isOfHold && isOpen && isFirst && now < by) {
        this.fail("the role is released while the host still has a message of it");
      }
      return;
    }
    if (isOfLeftOver) return;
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

  #isRepeatedRelease(flight: Flight): boolean {
    const isEarlier = (one: Flight) => one.id !== flight.id && one.word > this.lastAsking;
    return this.#calls
      .of("release")
      .some((one) => isEarlier(one) && epochOf(one) === epochOf(flight));
  }

  beats(now: number): void {
    this.hasBeaten = true;
    this.beatAt = now;
  }

  isPassedOver({ isSlowLook }: Flight, answer: RoleAnswer): boolean {
    return isSlowLook && ownEpochIn(answer) === undefined;
  }

  looked(flight: Flight, answer: RoleAnswer, now: number): void {
    const isDefinite = answer.result !== "unavailable";
    if (isDefinite && flight.id === this.lastRead) this.isReadAnswered = true;
    if (isDefinite && flight.sentAt - this.claimedAt >= LOOKS_MS) this.hasLookedLast = true;
    if (isDefinite) this.lookedAt = Math.max(this.lookedAt, flight.sentAt);
    if (isDefinite && flight.id > (this.askedAfter ?? flight.id)) this.askedAfter = undefined;
    this.look = isDefinite ? { at: now, moves: this.readMoves.get(flight.id) ?? 0 } : undefined;
  }

  putOffWith(flight: Flight, epoch: bigint, now: number): () => void {
    if (flight.id > (this.askedAfter ?? flight.id)) {
      this.askedAfter = undefined;
      this.isReadAnswered ||= this.hasLookedLast && !this.isWanted;
    }
    const { word, words, newest } = this;
    const isOpen = word?.isEnded === false && flight.word === words;
    const isOlder = epoch < newest.epoch;
    const then = this.#then.get(flight.id) ?? newest;
    const isAskedLast = flight.id > Math.max(this.spoke, this.refusedBy);
    const isBack = then.epoch === newest.epoch && isAskedLast;
    if (!isOpen || (isOlder && !isBack)) return () => {};
    word.isForced = false;
    const isOut = (claim: Flight) => claim.word === words && (claim.isPutOff || !claim.isSettled);
    const isOwn = newest.who === OURS && epoch <= newest.epoch;
    const { claims } = word;
    word.isByForce = false;
    if (!this.isBlind || word.isLeftToKnown || word.isHeldOpen) return () => {};
    word.mustLook = false;
    const isBeside = this.#calls.of("claim").some(isOut);
    if (isOwn || isBeside) word.kind = "want";
    else word.seen = epoch;
    return () => {
      if (this.endedAt !== undefined || isBeside) return;
      const isResting = this.restsUntil !== undefined && now < this.restsUntil;
      if (word.claims === claims && this.#canClaim(now) && !isResting)
        this.fail("a look names the epoch of a holder in doubt, and no claim goes at once");
    };
  }

  answered(flight: Flight, answer: RoleAnswer, now: number): Answered {
    const { word, told, words, reads, newest } = this;
    const wasOpen = word?.isEnded === false;
    const { verb } = flight.request;
    const then = this.#then.get(flight.id) ?? newest;
    const isOfWord = flight.word === words;
    const isRefusal =
      answer.result === "not_allowed" ||
      (answer.result === "refused" && answer.reason === "not_allowed");
    const isOwnName = isOwnRefusal(answer);
    const isTaken = answer.result === "refused" && !isRefusal && !isOwnName;
    const isFollowed = this.#calls.of("claim").some(({ id }) => id > flight.id);
    const isEarlierTry = (isTaken || isOwnName) && isFollowed;
    const { request } = flight;
    const isForced = request.verb === "claim" && request.request.mode === "hard";
    if (isForced && isOwnName && !isEarlierTry && isOfWord && word !== undefined) {
      word.mustWin &&= this.#isFree(now);
      if (request.request.if_epoch === undefined && word.isByForce) this.#goesSoftly(word);
    }
    const isOfHolder = (verb === "claim" || verb === "read") && !isRefusal;
    const own = ownEpochIn(answer);
    const isOld = own !== undefined && isOver(newest, own);
    const isLeftOver = isOld && isOver(then, own) && (verb === "claim" || newest.who !== OURS);
    const isLastTry = isTaken && !isEarlierTry;
    const isSoft = request.verb === "claim" && request.request.mode === "soft";
    const isOfForce = isSoft && isOfWord && wasOpen && word?.isForced === true;
    const isUnnamed = isOfForce && isLastTry && whoIn(answer) === UNNAMED;
    this.unnamed = isUnnamed ? { at: now, flight: flight.id } : undefined;
    const isSameHolder = whoIn(answer) === then.who;
    const hasLeft = newest.who === NOBODY && newest.named === then.named;
    const isOfBefore = isLastTry && isSameHolder && hasLeft;
    const isNew = newest.named < newest.epoch || !isSameHolder;
    const isNewcomer = isLastTry && then.epoch === newest.epoch && isNew;
    const said = "holder_epoch" in answer ? answer.holder_epoch : undefined;
    const about = said ?? then.epoch;
    const isAskedLast = flight.id > Math.max(this.spoke, this.refusedBy);
    const isBelow = verb === "read" && about < newest.epoch && then.epoch === newest.epoch;
    const isOlder = isBelow && isAskedLast;
    const isDoubt = isOlder && newest.who === OURS;
    const isSameEpoch = about === newest.epoch && flight.id > this.spoke;
    const isLater = (isOlder && !isDoubt) || about > newest.epoch || isSameEpoch;
    const isOfNobody = isEarlierTry || isOwnName || isOld || isOfBefore;
    const saysWho = isOfHolder && !isOfNobody && (isNewcomer || isLater);
    const wasOurs = then.who === OURS && then.epoch === newest.epoch;
    const endsHold = isTaken && newest.who === OURS && wasOurs;
    const isSuperseded =
      answer.result === "superseded" && verb !== "release" && this.believed === epochOf(flight);
    const isPassed =
      (isSuperseded || (endsHold && !saysWho)) &&
      this.isWish &&
      told?.kind === "held" &&
      !this.#calls.of("read").some((read) => this.#calls.isHere(read));
    const epoch = epochOf(flight);
    if (verb === "release") {
      for (const other of this.#calls.of("release")) {
        if (epochOf(other) === epoch) other.isSettled = true;
      }
    }
    const endsEpoch = ["superseded", "claim_again"].includes(answer.result) || verb === "release";
    if (endsEpoch && epoch !== undefined) this.over.add(epoch);
    const isOtherNow = saysWho && newest.who === OURS && own !== newest.epoch;
    if (endsHold || isOtherNow) this.over.add(newest.epoch);
    if (verb === "claim") this.claimOwedAt = undefined;
    const isAwaited = told?.kind === "pending" && nameOf(whoIn(answer)).session !== undefined;
    if (isAwaited && this.claimOwedAt !== undefined) this.claimOwedAt = now;
    const { leftOver } = this;
    const isOfOldRelease = verb === "release" && epoch === leftOver?.epoch;
    const isOfLeftOver = isOfOldRelease && leftOver !== undefined && flight.id > leftOver.after;
    if (verb === "read") this.looked(flight, answer, now);
    else {
      const isSecond = isRefusal && this.isRefused && flight.id < this.lastRead;
      if (!isSecond && !isOfOldRelease) this.moves += 1;
    }
    if (isRefusal) {
      this.isHeard = false;
      if (verb !== "read") this.refusedAt = words;
      if (verb !== "read") this.mode = this.isWish ? "release" : undefined;
      if (!this.isRefused && verb !== "read") this.mayAskOwn = true;
      this.isRefused = true;
      this.claimOwedAt = undefined;
      if (word !== undefined) word.isEnded = true;
    }
    if (saysWho || endsEpoch || endsHold) {
      this.spoke = Math.max(this.spoke, isNewcomer ? this.#calls.all.length : flight.id);
    }
    if (isTaken && (isEarlierTry || saysWho)) this.refusedBy = this.#calls.all.length;
    if (answer.result === "superseded" || endsHold) this.isLossOpen = true;
    if (answer.result === "superseded") this.mayAskOwn = true;
    if (saysWho) {
      const epoch = about < newest.epoch ? newest.epoch : about;
      this.newest = { epoch, who: whoIn(answer), named: about, keeps: this.#keeps(flight, answer) };
    } else if (endsHold) this.newest = { ...newest, who: UNKNOWN };
    else if (endsEpoch) this.#epochEnds(answer, epoch, isOfLeftOver);
    const isNewerGone =
      verb === "release" && leftOver?.isLate && epoch !== undefined && epoch > leftOver.epoch;
    const isLook = verb === "read" && isOfHolder && answer.result !== "unavailable";
    const isFoundGone = isLook && leftOver !== undefined && flight.id > leftOver.after;
    if (isLeftOver) {
      const isLate = newest.who === OURS && newest.epoch > then.epoch;
      const after = this.#calls.all.length;
      if (word !== undefined && verb === "read") word.isHeldOpen = false;
      this.leftOver = { epoch: own, at: now, after, isLate, hasGone: false };
    } else if (isFoundGone && own !== leftOver.epoch) {
      for (const release of this.#calls.of("release")) {
        if (epochOf(release) === leftOver.epoch) release.isSettled = true;
      }
      if (!leftOver.isLate) this.letGoAt = now;
      this.leftOver = undefined;
    } else if (isOfLeftOver || isNewerGone || (saysWho && own !== undefined)) {
      if (isOfLeftOver && !leftOver?.isLate) this.letGoAt = now;
      this.leftOver = undefined;
    }
    const holder = holderIn(answer);
    const isOther = holder !== undefined && holder.session !== ME.session;
    if (saysWho && holder !== undefined && !isMine(holder) && word !== undefined) {
      word.isByForce = false;
      word.isForced = false;
    }
    if (saysWho && (holder !== undefined || isTaken || answer.result === "held")) {
      this.isOfOther = isTaken || (holder !== undefined && !isMine(holder));
      if (this.isOfOther && this.isHandled) this.isPassedOn = true;
    }
    this.wasOurs ||= own !== undefined || (verb === "read" && !!holder && isMine(holder));
    const isGivingBack = isLastTry && saysWho && holder?.isLive && holder.handedBack;
    this.givingBack = isGivingBack && wasOpen && isOther ? holder.session : undefined;
    const isFree = verb === "read" && isOfHolder && whoIn(answer) === NOBODY;
    const freeEpoch = "holder_epoch" in answer ? answer.holder_epoch : undefined;
    this.free = isFree && isOfWord ? { at: now, epoch: freeEpoch } : undefined;
    if (word !== undefined && this.free !== undefined) word.freeEpoch = freeEpoch;
    if (isDoubt || own !== undefined || this.newest.who !== OURS) this.isLeftAlone = false;
    if (isOwnName && !isFollowed && this.newest.who === OURS && word?.isEnded) {
      this.isLeftAlone = this.isWish;
    }
    const isOwnFree = verb === "read" && freeEpoch !== undefined && this.known.has(freeEpoch);
    const isOverNow = isLeftOver || isOfLeftOver || isOwnFree;
    if (isOverNow || isOwnName || ["claim_again", "no_lease"].includes(answer.result)) {
      const isQuiet = now - this.countedAt >= LONGEST_PAUSE_MS;
      this.restsUntil ??= isQuiet ? now : now + LONGEST_PAUSE_MS;
    }
    const hasClaimed = this.#calls.of("claim").some(({ id }) => id > flight.id);
    const isLeft = told?.kind === "lost" && word?.isEnded;
    if (this.newest.who !== OURS || this.isRefused || this.#isHeldBack) this.doubtedAt = undefined;
    else if (isDoubt && this.isWish && !hasClaimed && !isLeft) {
      const isForced = word?.kind === "take" && !word.isEnded;
      const isPaused = now - this.againAt < LONGEST_PAUSE_MS;
      if (!isForced) this.doubtedAt ??= isPaused ? now + LONGEST_PAUSE_MS : now;
      else if (this.isBlind && isOfWord && !isFree) word.kind = "want";
    }
    const isClaimAnswered = verb === "claim" && (!isFollowed || own !== undefined);
    if (word !== undefined && isOfWord && (verb === "read" || isClaimAnswered)) {
      word.mustLook &&= answer.result === "unavailable";
    }
    const isCrossed = isLastTry && isOfWord && !saysWho && !isOfBefore;
    const [refused, last] = [whoIn(answer), newest.who].map((who) => nameOf(who).session);
    const isKept = refused === last && this.keepsFromUs(flight, answer) && this.#isKept;
    if (isUnnamed) {
      if (saysWho && word !== undefined) this.#forces(word);
    } else if (isCrossed && !isKept && word?.isEnded === false) {
      this.contested = { at: now, call: this.#calls.all.length };
      word.goesOn = true;
    } else if (word !== undefined && this.isWish && !word.isEnded) {
      word.wasGranted ||= answer.result === "held" && isOfWord && !isLeftOver;
      const isOfTry = !isEarlierTry && !isOwnName && !isLeftOver;
      const isClaimOfWish = verb === "claim" && isOfWord && isOfTry;
      const isReleasing = this.#calls
        .of("release")
        .some((release) => !release.isSettled && epochOf(release) === own);
      const isFound = verb === "read" && isOfWord && saysWho && own !== undefined && !isReleasing;
      const isAskedSince = isOfWord && flight.id > this.refusedBy;
      const isNamedWait = this.isNamed("claim", now);
      const isShown = verb === "read" && isAskedSince && saysWho && isAnother(this.newest.who);
      const isBeyond = word.seen === undefined || this.newest.named > word.seen;
      const isTaken = isShown && isBeyond && (this.isBlind || isNamedWait);
      const isSameKeeper = isOfWord && newest.who === this.newest.who && this.#isKept;
      const isOfOpen = verb === "read" && saysWho && word.isHeldOpen;
      const isSettling = isOfOpen && (isAskedSince || isSameKeeper);
      const isLossTold = word.isHeldOpen && told?.kind === "lost";
      const isLastOut = verb === "claim" && isLossTold && !this.isClaimOut();
      const { contested } = this;
      const isDecided = verb === "read" && contested !== undefined && flight.id > contested.call;
      if (isDecided) this.contested = undefined;
      word.isLeftToKnown ||= isClaimOfWish || isTaken || isFound || isSettling || isLastOut;
      this.#weighs(word);
    }
    const { claims } = word ?? { claims: 0 };
    const isHidden = answer.result === "no_lease" && isOfWord && !saysWho && this.#isKept;
    const isSettledByAge = isHidden && word?.isHeldOpen === true && !this.isClaimOut();
    if (isSettledByAge) {
      word.isHeldOpen = false;
      if (told?.kind === "lost") word.isEnded = true;
      else {
        word.kind = "want";
        this.newest = { ...this.newest, who: NOBODY };
      }
    }
    const isKnownFree = freeEpoch !== undefined || this.newest.who === NOBODY;
    const isFound =
      this.isBlind && isOfWord && word?.isEnded === false && isKnownFree && this.free?.at === now;
    const isFoundAgain = isFound && freeEpoch === undefined && claims > 0;
    const isSoftNow = word?.isByForce === true && word.kind === "want" && !word.isEnded;
    const isForcedAgain = isSoftNow && this.free?.at === now && freeEpoch === undefined;
    if (isFoundAgain || (isForcedAgain && this.newest.who === NOBODY)) this.#goesSoftly(word);
    if (word !== undefined && this.free?.at === now && freeEpoch !== undefined)
      word.isForced = false;
    return {
      isRefusal,
      isOfWord,
      wasOpen,
      saysWho,
      isOurs: saysWho && own !== undefined,
      name: nameOf(whoIn(answer)).session,
      epoch: "holder_epoch" in answer ? answer.holder_epoch : undefined,
      isOfProcess: holder?.session === ME.session,
      isHandedBack: holder?.handedBack === true && holder.isLive,
      isLeftOver,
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
        const isForced = word?.kind === "take" && wasOpen && about <= (word.seen ?? -1n);
        const isKeptOpen = word?.isEnded === false && (word.isHeldOpen || !this.#isKept);
        const isDue = isNews && !isForced && !isKeptOpen;
        if (isDue && verb === "read" && this.told?.holder !== holder.session) {
          this.fail("a look names another holder than the last lost, and the host is not told");
        }
        const { session } = nameOf(this.newest.who);
        const isOver = wasOpen && word?.isEnded && !isRefusal;
        const isLost = isOver && session !== undefined && session !== ME.session;
        if (isLost && (this.told?.kind !== "lost" || this.told.holder !== session)) {
          this.fail("a wish ends with another session, and the host does not hear its name");
        }
        const isOpen = this.isBlind && isOfWord && word?.isEnded === false;
        const isStanding = word?.isEnded === false && word.claims === claims && this.#canClaim(now);
        const isResting = this.restsUntil !== undefined && now < this.restsUntil;
        if (isStanding && isFound && !isFoundAgain && !isResting) {
          this.fail("a look finds nobody, and no claim goes at once");
        }
        if (isStanding && isUnnamed && saysWho) {
          this.fail("a refusal has no name, and no claim by force goes at once");
        }
        const isVain = isOpen && verb === "read" && this.free === undefined;
        if (isVain && this.reads === reads && answer.result !== "unavailable") {
          this.askedInVain = then;
        }
        const { askedInVain } = this;
        const isUndecided = this.word?.isEnded === false && !this.word.isHeldOpen;
        const isStill = this.isBlind && isUndecided && word?.claims === claims;
        const isStirred = askedInVain !== undefined && hasLearned(this.newest, askedInVain);
        const canAsk = this.#canClaim(now) && !this.isNamed("read", now);
        if (isStill && isStirred && canAsk && !isResting) {
          this.fail("a look waits, though the library has learned something since the last one");
        }
      },
    };
  }

  #keeps({ id, request }: Flight, answer: RoleAnswer): boolean {
    if (this.unnamed?.flight === id) return false;
    const holder = holderIn(answer);
    const isSoft = request.verb === "claim" && request.request.mode === "soft";
    if (isSoft) return !(holder?.isLive && holder.handedBack);
    if (holder === undefined) return false;
    const isLast = !this.wasOurs && holder.session === this.previous;
    const goesOn = isLast && holder.process === ME.process;
    return holder.isLive && !holder.handedBack && !goesOn;
  }

  thenOf(flight: Flight): Knowledge {
    return this.#then.get(flight.id) ?? this.newest;
  }

  keepsFromUs(flight: Flight, answer: RoleAnswer): boolean {
    const isOurs = holderIn(answer)?.session === ME.session || whoIn(answer) === NOBODY;
    return !isOurs && this.#keeps(flight, answer);
  }

  #canSettle(now: number): boolean {
    const isPast = ({ sentAt, isPutOff }: Flight) => isPutOff || now - sentAt >= SETTLES_MS;
    const claims = this.#calls.claimsOut(SETTLES_MS);
    const isWaiting = this.word?.isHeldOpen === true || (this.isLetGo && claims.length > 0);
    return isWaiting && claims.every(isPast);
  }

  isClaimOut(margin = SETTLES_MS): boolean {
    return this.word?.wasGranted !== true && this.#calls.claimsOut(margin).length > 0;
  }

  get #isKept(): boolean {
    const { who, keeps } = this.newest;
    return isAnother(who) && keeps && nameOf(who).session !== ME.session;
  }

  #canClaim(now: number): boolean {
    const isFree = this.#calls.busyUntil() <= now && !this.isNamed("claim", now);
    return isFree && !this.isReleasing && this.upAt <= now;
  }

  #epochEnds(answer: RoleAnswer, epoch: bigint | undefined, isOfLeftOver: boolean): void {
    const { newest } = this;
    if (isOfLeftOver && answer.result === "done") this.newest = { ...newest, who: NOBODY };
    if (newest.who !== OURS || newest.epoch !== epoch) return;
    if (answer.result === "done") this.newest = { ...newest, who: NOBODY };
    else this.newest = { ...newest, who: answer.result === "superseded" ? UNKNOWN : LOST_LEASES };
  }

  #weighs(word: Word): void {
    if (!word.isLeftToKnown) return;
    const { who } = this.newest;
    const isAsked = who === UNKNOWN;
    const isTold = this.told?.kind === "lost";
    if (isAsked && (!isTold || this.isClaimOut())) return;
    word.isLeftToKnown = false;
    word.isHeldOpen = this.#isKept && this.isClaimOut(isTold ? SETTLES_MS : SETTLES_AT_END_MS);
    if (word.isHeldOpen) return;
    const isOpen = isAnother(who) ? !this.#isKept : who !== OURS && who !== UNKNOWN;
    if (isOpen) word.kind = "want";
    else word.isEnded = true;
    if (word.isEnded && this.told?.kind === "lost") this.claimOwedAt = undefined;
  }

  reached(flight: Flight, answer: RoleAnswer, now: number): void {
    if (!this.#calls.isNewest(flight)) return;
    const holder = answer.result === "lease" ? holderIn(answer) : undefined;
    const isOurs = answer.result === "held" || (holder !== undefined && isMine(holder));
    const epoch = "holder_epoch" in answer ? answer.holder_epoch : undefined;
    if (!isOurs || epoch === undefined || this.known.has(epoch)) return;
    this.known.set(epoch, now);
  }

  hears(notice: RoleNotice, now: number): void {
    if (notice.kind === "silent") {
      this.silentAt = now;
      const isOver = (flight: Flight) => flight.isSettled || flight.isSlowLook || !asksWho(flight);
      const isAskedAgain = this.isRefused && this.isWish && this.word?.isEnded === false;
      const isNothingOwed = this.#calls.all.every(isOver) && !this.isNamed("release", now);
      const isDone = isNothingOwed && !isAskedAgain;
      if (this.isRefused && isDone) {
        this.fail("the host hears silent for a role that its rights do not reach");
      } else if (!this.isWanted && this.hasLookedLast && isDone && !this.isOwed) {
        this.fail("the host hears silent for a role that it has given up");
      }
    }
    if (notice.kind === "silent" || notice.kind === "answers" || notice.kind === "newer") return;
    const { kind } = notice;
    const holder = kind === "lost" || kind === "pending" ? notice.holder : undefined;
    if (!this.isWish) this.fail(`the host hears ${kind} after its release`);
    if (kind === "held" && this.told?.kind === "held") {
      this.fail("the host hears held twice for one wish");
    }
    if (kind === "lost" && this.told?.kind === "lost" && this.told.holder === holder) {
      this.fail("the host hears twice that the role is lost");
    }
    this.isHeard = kind === "held";
    if (kind === "pending" && !this.isPending) {
      const isAgain = now - (this.pendingUntil ?? Number.NEGATIVE_INFINITY) < LONGEST_PENDING_MS;
      this.pendingWaits = isAgain ? this.pendingWaits + 1 : 1;
      this.pendingAt = now;
    } else this.pendingAt = undefined;
    if (this.isPending) this.pendingUntil = now;
    this.isPending = kind === "pending";
    this.#names(kind, holder);
    const { word } = this;
    const isNamedLater = this.told?.kind === "lost" && this.told.holder === undefined;
    if (kind === "lost" && isNamedLater && !(this.isNameOwed && word?.isEnded)) {
      this.fail("the host hears a name after a lost without one, and that ends no wish");
    }
    this.told = { kind, holder };
    if (kind === "held") {
      this.isLossOpen = false;
      if (word !== undefined) word.mustWin = this.#isFree(now);
    }
    if (kind !== "lost" || word === undefined) return;
    if (holder === undefined && this.isLossOpen) word.mustWin = false;
    word.isLeftToKnown ||= word.isHeldOpen || (word.goesOn && holder !== undefined);
    this.#weighs(word);
    if (word.isEnded) this.claimOwedAt = undefined;
    this.isNameOwed = holder === undefined && !word.isEnded;
  }

  #names(kind: Told["kind"], holder: string | undefined): void {
    const { who } = this.newest;
    const { session } = nameOf(who);
    const isProcess = session === ME.session;
    if (kind === "held" && who !== OURS) {
      this.fail("the host hears held for a role that the library does not know as its own");
    }
    const isGivingBack = holder !== undefined && holder === this.givingBack;
    if (kind === "pending" && !isGivingBack && (!isProcess || holder !== undefined)) {
      this.fail("the host hears pending, and no process of its session is known to have the role");
    }
    if (kind !== "lost") return;
    const isOwn = isProcess && this.told?.kind !== "lost";
    if (isOwn || who === OURS) {
      this.fail("the host hears lost for a role that its own session is known to have");
    } else if (holder !== session) {
      this.fail("the host hears of another holder than the one that the library knows");
    }
  }

  asks(ask: number, now: number): void {
    this.moves += 1;
    const isExcused = this.#calls.busyUntil() > now || this.#isPausing(now);
    const wasDown = this.upAt === Number.POSITIVE_INFINITY;
    this.question = { ask, reads: this.reads, wasDown, isExcused };
    this.askedAfter = this.#calls.all.length;
  }

  isAnswered(ask: number, isKnown: boolean, now: number): void {
    const { question } = this;
    if (question?.ask !== ask) return;
    this.question = undefined;
    const isUnasked = this.reads === question.reads && !question.isExcused;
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
    if (this.word === undefined || waitsForMail) return false;
    if (now - this.claimedAt < LOOKS_MS || this.#isWaiting(now)) return isFree;
    const isBusy = this.#calls.busyUntil() > now || this.isNamed("read", now);
    return !isBusy && this.#isSlowLookDue(now);
  }

  isClaimDue(now: number): boolean {
    const isHeld = this.newest.who === OURS && this.told?.kind === "held" && !this.isRefused;
    const isStill = this.isWish && this.word?.isEnded === true && this.endedAt === undefined;
    return isHeld && isStill && now - this.rightsAt < LOOKS_MS && this.#canClaim(now);
  }

  passes(now: number, next: number): void {
    const { word, contested } = this;
    if (contested !== undefined && word !== undefined && contested.at + LOOK_COUNTS_MS <= next) {
      this.contested = undefined;
      word.kind = "want";
    }
    if (this.endedAt !== undefined || word === undefined) return;
    const busy = this.#calls.busyUntil();
    const named = (verb: Verb) => this.named.get(verb) ?? 0;
    const { leftOver } = this;
    if (leftOver !== undefined && !leftOver.hasGone) {
      const isTry = (one: Flight) => !one.isSettled && epochOf(one) === leftOver.epoch;
      const lastTry = this.#calls.of("release").filter(isTry).at(-1);
      const again = lastTry === undefined ? 0 : lastTry.sentAt + LONGEST_REPEAT_MS;
      const from = Math.max(leftOver.at, busy, this.upAt, named("release"), again);
      if (from + CLAIM_WITHIN_MS < next) {
        this.fail("an epoch that is over is still this session's, and no release goes for it");
      }
    }
    if (this.doubtedAt !== undefined && this.isWish && !this.isReleasing) {
      const from = Math.max(this.doubtedAt, busy, this.upAt, named("claim"));
      if (from + CLAIM_WITHIN_MS < next) {
        this.fail("a look names an older lease beside the hold, and no claim goes");
      }
    }
    const isGone = this.told?.kind === "lost" && word.isEnded;
    const isFreeToClaim = this.isWish && !this.isRefused && !this.isReleasing;
    if (this.letGoAt !== undefined && isFreeToClaim && !isGone) {
      const from = Math.max(this.letGoAt + LONGEST_PAUSE_MS, busy, this.upAt, named("claim"));
      if (from + CLAIM_WITHIN_MS < next) {
        this.fail("the release of an epoch that is over no longer has to go, and no claim goes");
      }
    }
    if (this.isWish) {
      const isReleasing = this.isReleasing;
      const from = Math.max(
        word.at,
        busy,
        this.upAt,
        named("claim"),
        this.isRefused ? named("release") + 1_000 : 0,
        this.isBlind ? named("read") : 0
      );
      const calls = word.claims + (this.isBlind ? word.looks : 0);
      const isUntold = this.told?.kind !== "pending";
      const isWaiting = !word.isEnded && isUntold && calls === 0 && !isReleasing;
      if (isWaiting && from + CLAIM_WITHIN_MS < next) {
        this.fail("the host's wish waits, and no call goes for it");
      }
      const { claimOwedAt, pendingAt } = this;
      const wait = Math.min(FIRST_PENDING_MS * 2 ** (this.pendingWaits - 1), LONGEST_PENDING_MS);
      const waited = (pendingAt ?? 0) + wait + PENDING_MARGIN_MS;
      const first = Math.max(waited, busy, this.upAt, named("claim"));
      if (pendingAt !== undefined && this.told?.kind === "pending" && first < next) {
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
    if (this.upAt > overAt || this.over.has(ours.epoch)) return;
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
    if (this.isDoubled || (ours.isLate && !this.#calls.canStillWin())) return;
    if (isEarly) this.fail("the program ends though a claim of its own can still have the role");
    else if (
      (this.named.get("read") ?? 0) < overAt &&
      !this.#calls.of("read").some(({ sentAt }) => sentAt >= endedAt)
    ) {
      this.fail("the end does not ask who has the role");
    }
  }

  rested(now: number): void {
    const { word, told } = this;
    const { ours, isAllowed, hasMessage } = this.#service;
    const isHeld = ours !== undefined && !ours.handedBack;
    if (!this.isWish || word === undefined) {
      if (isHeld) this.fail("a role that the host gave up is still held");
      return;
    }
    if (isHeld) {
      if (told !== undefined && told.kind !== "held") {
        this.fail(`the session holds the role, and the host has heard ${told.kind}`);
      } else if (!word.isEnded) this.fail("no call that carries the wish has its answer");
      if (hasMessage && this.isHandled) this.fail("a handled message has no receipt");
      else if (hasMessage && !this.isWithHost) {
        this.fail("the role is held, and its message does not come");
      }
      return;
    }
    const heard = told?.kind ?? "nothing";
    const hold = this.#service.holdAt(now);
    const isKept = hold !== undefined && !this.#isFree(now);
    const isOfProcess = isKept && hold.session === ME.session;
    if (isAllowed && isKept && !isOfProcess && heard !== "lost") {
      this.fail(`another session has the role, and the host last heard ${heard}`);
    } else if (isAllowed && isOfProcess && heard !== "pending" && heard !== "lost") {
      this.fail(`another process of the session has the role, and the host last heard ${heard}`);
    } else if (isAllowed && !isKept && heard !== "lost") {
      this.fail("nobody keeps the role from the session, and it does not hold it");
    }
    if (word.mustWin && isAllowed) this.fail("nobody came between, and the session has no role");
    else if (!word.isEnded && !(isOfProcess && heard === "pending")) {
      this.fail("the host's wish is still open, and nothing goes for it");
    } else if (told === undefined) this.fail("the wish has no end that the host has heard");
    else if (told.kind === "held") this.fail("the host has heard held, and the role is not ours");
    else if (told.kind === "pending" && !isAllowed) {
      this.fail("the host waits for a role that its rights do not reach");
    } else if (told.kind === "pending" && !isOfProcess) {
      this.fail("the role is pending for no process");
    } else if (told.kind === "not-allowed" && isAllowed) {
      this.fail("the role is allowed, and the host has heard not-allowed");
    }
  }

  breaks(): void {
    this.free = undefined;
    this.unnamed = undefined;
    this.isLeftAlone = false;
  }

  isYoung({ sentAt }: Flight, at: number): boolean {
    return at - sentAt < YOUNG_MS;
  }

  hasAskedSince(id: number): boolean {
    return this.#calls.all.some((flight) => flight.id > id && asksWho(flight));
  }
}

function isOver({ epoch: newest, who }: Knowledge, epoch: bigint): boolean {
  return epoch < newest || (epoch === newest && who !== OURS);
}

function isAnother(who: string): boolean {
  return ![OURS, NOBODY, LOST_LEASES, UNKNOWN].includes(who);
}

function hasLearned({ epoch, who }: Knowledge, then: Knowledge): boolean {
  const isOver = then.who === OURS && who !== OURS;
  return isOver || epoch > then.epoch || (isAnother(who) && who !== then.who);
}

function nameOf(who: string): { readonly session?: string } {
  const [session] = isAnother(who) && who !== UNNAMED ? who.split("/") : [];
  return session === undefined ? {} : { session };
}

export function isOwnRefusal(answer: RoleAnswer): boolean {
  return answer.result === "refused" && whoIn(answer) === OURS;
}

export function ownEpochIn(answer: RoleAnswer): bigint | undefined {
  if (answer.result === "held") return answer.holder_epoch;
  return answer.result === "lease" && whoIn(answer) === OURS ? answer.holder_epoch : undefined;
}

function whoIn(answer: RoleAnswer): string {
  if (answer.result === "held") return OURS;
  const holder = holderIn(answer);
  if (holder === undefined) return answer.result === "refused" ? UNNAMED : NOBODY;
  if (isMine(holder)) return holder.handedBack ? NOBODY : OURS;
  return `${holder.session}/${holder.process}`;
}

interface Holder {
  readonly session: string;
  readonly process: string;
  readonly isLive: boolean;
  readonly handedBack: boolean;
}

function holderIn(answer: RoleAnswer): Holder | undefined {
  const holder =
    answer.result === "lease" || (answer.result === "refused" && answer.reason === "held_by_other")
      ? answer.holder
      : undefined;
  if (!holder) return undefined;
  const { session, client_instance_id: process, handed_back: handedBack } = holder;
  return { session, process, isLive: holder.holder_state === "live", handedBack };
}
